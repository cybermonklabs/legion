package reviewer

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// standInToken is the credential every call to the stand-in model presents, which reads none.
func standInToken(context.Context) (string, error) { return "stand-in", nil }

// chatModel is a model group of kind azure at url: a Chat Completions deployment.
func chatModel(url, deployment string) Model {
	return Model{
		Model:   agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: url, Token: standInToken}, ID: deployment, Effort: "off"},
		Timeout: 20 * time.Second,
	}
}

// anthropicModel is a model group of kind anthropic at url: an Anthropic Messages service.
func anthropicModel(url, id string) Model {
	return Model{
		Model:   agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: url, Token: standInToken}, ID: id, Effort: "off"},
		Timeout: 20 * time.Second,
	}
}

// asJSON is v as the JSON text a stand-in model answers with.
func asJSON(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// sentSchema is the reply schema a request to the stand-in carried, where its protocol carries
// one: output_config.format.schema on Anthropic Messages, response_format.json_schema.schema on
// Chat Completions.
func sentSchema(t *testing.T, request modeltest.Request) json.RawMessage {
	t.Helper()
	var body struct {
		OutputConfig struct {
			Format struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
		ResponseFormat struct {
			JSONSchema struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal(request.Body, &body); err != nil {
		t.Fatal(err)
	}
	if request.Protocol == modeltest.Anthropic {
		return body.OutputConfig.Format.Schema
	}
	return body.ResponseFormat.JSONSchema.Schema
}

// propertyOrder is the names of the properties of the object schema that path leads to in schema,
// in the order schema writes them, which is the order a structured reply writes them in. Each
// step of path is the name of a property, or "items" for an array's items.
func propertyOrder(t *testing.T, schema json.RawMessage, path ...string) []string {
	t.Helper()
	for _, step := range path {
		var node struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Items      json.RawMessage            `json:"items"`
		}
		if err := json.Unmarshal(schema, &node); err != nil {
			t.Fatalf("%s: %v", schema, err)
		}
		if step == "items" {
			schema = node.Items
		} else {
			schema = node.Properties[step]
		}
	}
	var object struct {
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &object); err != nil {
		t.Fatalf("%s: %v", schema, err)
	}
	decoder := jsontext.NewDecoder(bytes.NewReader(object.Properties))
	if token, err := decoder.ReadToken(); err != nil || token.Kind() != '{' {
		t.Fatalf("the schema %s has no object of properties: %v", schema, err)
	}
	var names []string
	for decoder.PeekKind() == '"' {
		name, err := decoder.ReadToken()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name.String())
		if err := decoder.SkipValue(); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// The markers of the prompts' own text, by which a stand-in's rule tells the calls apart.
const (
	rewriteMarker = "You write a text again for its reader."
	defineMarker  = "You define words for a reader."
)

// askRecord is the record of an ask with two options, a thread, the document it stands in, the
// issue's decisions document, the writer's texts and the words its reader asked about before. Its
// options carry no id, as the ask's row holds them (AskSubject).
func askRecord() Record {
	return Record{
		Text: Text{
			Kind: KindAsk,
			Body: "Finding from tester\nWe spin up the node. This names the problem.\nRef: dispatch://PRJ-1/comment/c1",
			Options: []model.AskOption{
				{Label: "Ship", Description: "Release it today"},
				{Label: "Hold", Description: "Wait for the store"},
			},
		},
		Thread: []Entry{{Kind: KindComment, Author: "person sami", At: time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC), Text: "What is a store?"}},
		Document: &Document{
			Name: "spec", Holds: true, BlockID: "blk",
			Markdown: "# Spec\n\nThe store keeps rows.\n\n:::ask{#blk urgency=\"med\" multiple=\"false\"}\nWhich store?\n\n- A: one\n:::\n",
		},
		IssueKey: "PRJ-1", IssueTitle: "Ship the reviewer",
		Decisions:   "1. We keep one store.",
		WriterTexts: []Entry{{Kind: KindComment, Author: authorWriter, At: time.Date(2026, 11, 14, 8, 0, 0, 0, time.UTC), Text: "I moved the store."}},
		Reader:      "sami",
		ReaderWords: []string{"store"},
	}
}

// keptRewrite is a rewrite of askRecord's ask that keeps every rule of what a rewrite keeps, as
// the schema has a reply write it: options with no id.
func keptRewrite() Text {
	return Text{
		Kind: KindAsk,
		Body: "Finding from tester\nWe start the node. The test fails on the node's first call.\nRef: dispatch://PRJ-1/comment/c1",
		Options: []model.AskOption{
			{Label: "Ship", Description: "Release it today, with the failing test"},
			{Label: "Hold", Description: "Wait until the test passes"},
		},
	}
}

// servedAs is a proxy in front of the stand-in that answers each reply as served by served: it
// writes served in place of the model the request named, as an Azure deployment or a gateway
// alias answers with the model behind it.
func servedAs(t *testing.T, stand *modeltest.Model, named, served string) string {
	t.Helper()
	target, err := url.Parse(stand.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		request, _ := http.NewRequestWithContext(r.Context(), r.Method, target.JoinPath(r.URL.Path).String()+"?"+r.URL.RawQuery, bytes.NewReader(body))
		request.Header = r.Header.Clone()
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		answer, _ := io.ReadAll(response.Body)
		for key, values := range response.Header {
			if key != "Content-Length" {
				w.Header()[key] = values
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(bytes.ReplaceAll(answer, []byte(`"model":"`+named+`"`), []byte(`"model":"`+served+`"`)))
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL
}
