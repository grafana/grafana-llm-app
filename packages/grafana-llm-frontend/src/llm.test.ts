import {
  accumulateToolCalls,
  enabled,
  extractContent,
  streamChatCompletions,
  ChatCompletionsResponse,
  ChatCompletionsChunk,
} from "./llm";
import { LLM_PLUGIN_ID, LLM_PLUGIN_ROUTE } from "./constants";
import { LiveChannelEventType } from "@grafana/data";
import { getBackendSrv, getGrafanaLiveSrv } from "@grafana/runtime";
import { of } from "rxjs";

jest.mock("@grafana/runtime", () => ({
  getBackendSrv: jest.fn(),
  getGrafanaLiveSrv: jest.fn(),
}));

describe("enabled", () => {
  it("should return false if not configured", async () => {
    (getBackendSrv as jest.Mock).mockImplementation(() => ({
      get: jest.fn().mockReturnValue(Promise.resolve({ enabled: false })),
    }));

    // Call the enabled function
    const result = await enabled();
    expect(result).toBe(false);
  });

  it("should return true if configured", async () => {
    (getBackendSrv as jest.Mock).mockImplementation(() => ({
      get: jest.fn().mockImplementation((url: string) => {
        if (url === `${LLM_PLUGIN_ROUTE}/settings`) {
          return Promise.resolve({ enabled: true });
        } else if (url === `${LLM_PLUGIN_ROUTE}/health`) {
          return Promise.resolve({
            details: { llmProvider: { configured: true, ok: true } },
          });
        }
        // raise an error if we get here
        throw new Error("unexpected url");
      }),
    }));

    // Call the enabled function
    const result = await enabled();
    expect(result).toBe(true);
  });
});

describe("streamChatCompletions", () => {
  it("subscribes via a channel carrying both stream and namespace", () => {
    const getStream = jest.fn().mockReturnValue(of());
    (getGrafanaLiveSrv as jest.Mock).mockReturnValue({ getStream });

    streamChatCompletions({ model: "large", messages: [] });

    // Grafana >= 12.4 builds the channel id from `stream`; older versions use
    // `namespace`. Both must be set so the subscribe routes on every version.
    const channel = getStream.mock.calls[0][0];
    expect(channel.stream).toBe(LLM_PLUGIN_ID);
    expect(channel.namespace).toBe(LLM_PLUGIN_ID);
    expect(channel.path).toMatch(/^llm\/v1\/chat\/completions\//);
  });

  it("ignores chunks with an empty choices array without throwing", (done) => {
    const emptyUsage = {
      prompt_tokens: 0,
      completion_tokens: 0,
      total_tokens: 0,
    };
    const emptyChoicesChunk: ChatCompletionsResponse<ChatCompletionsChunk> = {
      id: "",
      object: "",
      created: 0,
      model: "",
      choices: [],
      usage: emptyUsage,
    };
    const contentChunk: ChatCompletionsResponse<ChatCompletionsChunk> = {
      id: "test-id",
      object: "chat.completion.chunk",
      created: Date.now(),
      model: "test-model",
      choices: [
        {
          delta: {
            content: "Hello",
            role: "assistant" as const,
          },
        },
      ],
      usage: emptyUsage,
    };
    const stopChunk: ChatCompletionsResponse<ChatCompletionsChunk> = {
      id: "test-id",
      object: "chat.completion.chunk",
      created: Date.now(),
      model: "test-model",
      choices: [
        {
          delta: {
            done: true,
          },
        },
      ],
      usage: emptyUsage,
    };

    const getStream = jest
      .fn()
      .mockReturnValue(
        of(
          { type: LiveChannelEventType.Message, message: emptyChoicesChunk },
          { type: LiveChannelEventType.Message, message: contentChunk },
          { type: LiveChannelEventType.Message, message: stopChunk },
        ),
      );
    (getGrafanaLiveSrv as jest.Mock).mockReturnValue({ getStream });

    const results: Array<ChatCompletionsResponse<ChatCompletionsChunk>> = [];
    streamChatCompletions({ model: "large", messages: [] }).subscribe({
      next: (value) => results.push(value),
      error: (err) => done(err),
      complete: () => {
        expect(results).toEqual([emptyChoicesChunk, contentChunk]);
        done();
      },
    });
  });
});

describe("accumulateToolCalls", () => {
  it("should ignore chunks with an empty choices array without throwing", (done) => {
    const emptyUsage = {
      prompt_tokens: 0,
      completion_tokens: 0,
      total_tokens: 0,
    };
    const emptyChoicesChunk: ChatCompletionsResponse<ChatCompletionsChunk> = {
      id: "",
      object: "",
      created: 0,
      model: "",
      choices: [],
      usage: emptyUsage,
    };
    const toolCallChunk: ChatCompletionsResponse<ChatCompletionsChunk> = {
      id: "test-id",
      object: "chat.completion.chunk",
      created: Date.now(),
      model: "test-model",
      choices: [
        {
          delta: {
            role: "assistant" as const,
            tool_calls: [
              {
                index: 0,
                id: "call_1",
                type: "function",
                function: { name: "get_weather", arguments: '{"city":"NYC"}' },
              },
            ],
          },
        },
      ],
      usage: emptyUsage,
    };

    const results: unknown[] = [];
    of(emptyChoicesChunk, toolCallChunk)
      .pipe(accumulateToolCalls())
      .subscribe({
        next: (value) => results.push(value),
        error: (err) => done(err),
        complete: () => {
          expect(results).toEqual([
            {
              role: "assistant",
              tool_calls: [
                {
                  index: 0,
                  id: "call_1",
                  type: "function",
                  function: {
                    name: "get_weather",
                    arguments: '{"city":"NYC"}',
                  },
                },
              ],
            },
          ]);
          done();
        },
      });
  });
});

describe("extractContent", () => {
  it("should handle empty choices array without throwing", (done) => {
    const emptyResponse: ChatCompletionsResponse<ChatCompletionsChunk> = {
      id: "test-id",
      object: "chat.completion.chunk",
      created: Date.now(),
      model: "test-model",
      choices: [], // Empty choices array
      usage: {
        prompt_tokens: 0,
        completion_tokens: 0,
        total_tokens: 0,
      },
    };

    const source$ = of(emptyResponse);
    const result$ = source$.pipe(extractContent());

    const results: string[] = [];
    result$.subscribe({
      next: (value) => results.push(value),
      error: (err) => {
        // Should not error
        done(err);
      },
      complete: () => {
        // Should complete successfully with no emitted values
        expect(results).toEqual([]);
        done();
      },
    });
  });

  it("should extract content from valid content messages", (done) => {
    const validResponse: ChatCompletionsResponse<ChatCompletionsChunk> = {
      id: "test-id",
      object: "chat.completion.chunk",
      created: Date.now(),
      model: "test-model",
      choices: [
        {
          delta: {
            content: "Hello, world!",
            role: "assistant" as const,
          },
        },
      ],
      usage: {
        prompt_tokens: 10,
        completion_tokens: 5,
        total_tokens: 15,
      },
    };

    const source$ = of(validResponse);
    const result$ = source$.pipe(extractContent());

    const results: string[] = [];
    result$.subscribe({
      next: (value) => results.push(value),
      error: (err) => {
        done(err);
      },
      complete: () => {
        expect(results).toEqual(["Hello, world!"]);
        done();
      },
    });
  });
});
