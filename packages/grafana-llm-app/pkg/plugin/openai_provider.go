package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/sashabaranov/go-openai"
)

type openAI struct {
	settings OpenAISettings
	models   *ModelSettings
	oc       *openai.Client
}

func NewOpenAIProvider(settings OpenAISettings, models *ModelSettings) (LLMProvider, error) {
	client := &http.Client{
		Timeout: requestTimeout(settings.requestTimeout),
	}
	cfg := openai.DefaultConfig(settings.apiKey)

	// Defensively check that APIPath is not nil to avoid potential panics
	// if settings aren't loaded using loadSettings.
	apiPath := defaultOpenAIAPIPath
	if settings.APIPath != nil {
		apiPath = *settings.APIPath
	}

	base, err := url.JoinPath(settings.URL, apiPath)
	if err != nil {
		return nil, fmt.Errorf("join url: %w", err)
	}
	cfg.BaseURL = base
	cfg.HTTPClient = client
	cfg.OrgID = settings.OrganizationID
	return &openAI{
		settings: settings,
		models:   models,
		oc:       openai.NewClientWithConfig(cfg),
	}, nil
}

func (p *openAI) Models(ctx context.Context) (ModelResponse, error) {
	return ModelResponse{
		Data: []ModelInfo{
			{ID: ModelBase},
			{ID: ModelLarge},
		},
	}, nil
}

func (p *openAI) ChatCompletion(ctx context.Context, req ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	r := req.ChatCompletionRequest
	r.Model = req.Model.toOpenAI(p.models)

	stripUnsupportedGPT6Params(&r)
	ForceUserMessage(&r)

	resp, err := p.oc.CreateChatCompletion(ctx, r)
	if err != nil {
		log.DefaultLogger.Error("error creating openai chat completion", "err", err)
		return openai.ChatCompletionResponse{}, err
	}
	return resp, nil
}

func (p *openAI) ChatCompletionStream(ctx context.Context, req ChatCompletionRequest) (<-chan ChatCompletionStreamResponse, error) {
	r := req.ChatCompletionRequest
	r.Model = req.Model.toOpenAI(p.models)

	stripUnsupportedGPT6Params(&r)
	ForceUserMessage(&r)

	return streamOpenAIRequest(ctx, r, p.oc)
}

// stripUnsupportedGPT6Params removes sampling parameters that GPT-6 rejects
// when reasoning effort is not explicitly set to "none".
func stripUnsupportedGPT6Params(r *openai.ChatCompletionRequest) {
	if !strings.HasPrefix(r.Model, "gpt-6") || r.ReasoningEffort == "none" {
		return
	}
	r.Temperature = 0
	r.TopP = 0
	r.TopLogProbs = 0
}

func streamOpenAIRequest(ctx context.Context, r openai.ChatCompletionRequest, oc *openai.Client) (<-chan ChatCompletionStreamResponse, error) {
	r.Stream = true

	stripUnsupportedGPT6Params(&r)
	ForceUserMessage(&r)

	stream, err := oc.CreateChatCompletionStream(ctx, r)
	if err != nil {
		log.DefaultLogger.Error("error establishing stream", "err", err)
		return nil, err
	}
	c := make(chan ChatCompletionStreamResponse)

	go func() {
		defer stream.Close() //nolint:errcheck
		defer close(c)
		for {
			resp, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				log.DefaultLogger.Error("openai stream error", "err", err)
				c <- ChatCompletionStreamResponse{Error: err}
				return
			}

			c <- ChatCompletionStreamResponse{ChatCompletionStreamResponse: resp}
		}
	}()
	return c, nil
}
