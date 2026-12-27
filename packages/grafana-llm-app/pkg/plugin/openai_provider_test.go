package plugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewOpenAIProvider_NilAPIPath(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}]}`))
	}))
	defer srv.Close()

	// APIPath is nil when settings are not built by loadSettings.
	var p LLMProvider
	var err error
	require.NotPanics(t, func() {
		p, err = NewOpenAIProvider(OpenAISettings{URL: srv.URL}, nil)
	})
	require.NoError(t, err)

	_, err = p.ChatCompletion(context.Background(), ChatCompletionRequest{Model: ModelBase})
	require.NoError(t, err)
	assert.Equal(t, "/v1/chat/completions", gotPath)
}

func TestOpenAIProvider_StripUnsupportedGPT6Params(t *testing.T) {
	tests := []struct {
		name            string
		model           string
		reasoningEffort string
		wantStripped    bool
	}{
		{
			name:         "gpt-6 default reasoning strips sampling params",
			model:        openai.GPT6Luna,
			wantStripped: true,
		},
		{
			name:            "gpt-6 medium reasoning strips sampling params",
			model:           openai.GPT6Luna,
			reasoningEffort: "medium",
			wantStripped:    true,
		},
		{
			name:            "gpt-6 none reasoning preserves sampling params",
			model:           openai.GPT6Luna,
			reasoningEffort: "none",
			wantStripped:    false,
		},
		{
			name:         "non-gpt-6 model preserves sampling params",
			model:        openai.GPT4Dot1Mini,
			wantStripped: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer r.Body.Close() //nolint:errcheck
				require.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}]}`))
			}))
			defer srv.Close()

			p, err := NewOpenAIProvider(OpenAISettings{URL: srv.URL}, &ModelSettings{
				Default: ModelBase,
				Mapping: map[Model]string{ModelBase: tt.model},
			})
			require.NoError(t, err)

			req := ChatCompletionRequest{
				ChatCompletionRequest: openai.ChatCompletionRequest{
					Temperature:     0.7,
					TopP:            0.9,
					TopLogProbs:     2,
					ReasoningEffort: tt.reasoningEffort,
					Messages:        []openai.ChatCompletionMessage{{Role: "user", Content: "hi"}},
				},
				Model: ModelBase,
			}
			_, err = p.ChatCompletion(context.Background(), req)
			require.NoError(t, err)

			if tt.wantStripped {
				assert.NotContains(t, gotBody, "temperature")
				assert.NotContains(t, gotBody, "top_p")
				assert.NotContains(t, gotBody, "top_logprobs")
			} else {
				assert.Contains(t, gotBody, "temperature")
				assert.Contains(t, gotBody, "top_p")
				assert.Contains(t, gotBody, "top_logprobs")
			}
		})
	}
}

func TestGrafanaProvider_StripUnsupportedGPT6Params(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close() //nolint:errcheck
		require.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}]}`))
	}))
	defer srv.Close()

	p, err := NewGrafanaProvider(Settings{
		Tenant:           "test-tenant",
		GrafanaComAPIKey: "test-key",
		LLMGateway:       LLMGatewaySettings{URL: srv.URL},
	})
	require.NoError(t, err)

	req := ChatCompletionRequest{
		ChatCompletionRequest: openai.ChatCompletionRequest{
			Temperature: 1,
			TopP:        0.9,
			TopLogProbs: 2,
			Messages:    []openai.ChatCompletionMessage{{Role: "user", Content: "hi"}},
		},
		Model: ModelBase,
	}
	_, err = p.ChatCompletion(context.Background(), req)
	require.NoError(t, err)

	assert.Equal(t, openai.GPT6Luna, gotBody["model"])
	assert.NotContains(t, gotBody, "temperature")
	assert.NotContains(t, gotBody, "top_p")
	assert.NotContains(t, gotBody, "top_logprobs")
}

func TestOpenAIProvider_ChatCompletionStream_StripUnsupportedGPT6Params(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close() //nolint:errcheck
		require.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	p, err := NewOpenAIProvider(OpenAISettings{URL: srv.URL}, &ModelSettings{
		Default: ModelBase,
		Mapping: map[Model]string{ModelBase: openai.GPT6Luna},
	})
	require.NoError(t, err)

	req := ChatCompletionRequest{
		ChatCompletionRequest: openai.ChatCompletionRequest{
			Temperature: 1,
			TopP:        0.9,
			TopLogProbs: 2,
			Messages:    []openai.ChatCompletionMessage{{Role: "user", Content: "hi"}},
		},
		Model: ModelBase,
	}
	stream, err := p.ChatCompletionStream(context.Background(), req)
	require.NoError(t, err)
	for range stream {
	}

	assert.Equal(t, true, gotBody["stream"])
	assert.Equal(t, openai.GPT6Luna, gotBody["model"])
	assert.NotContains(t, gotBody, "temperature")
	assert.NotContains(t, gotBody, "top_p")
	assert.NotContains(t, gotBody, "top_logprobs")
}
