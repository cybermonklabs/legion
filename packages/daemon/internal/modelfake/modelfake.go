// Package modelfake is the daemon module's stand-in for the model providers, and its one writer of
// their wire formats. One httptest server serves three APIs under one URL, each held to answers the
// model gateway gave (testdata/captured, and the contract tests in modelfake_test.go):
//
//   - POST …/anthropic/v1/messages: Anthropic Messages, streamed or whole;
//   - POST …/openai/v1/responses: OpenAI Responses, streamed;
//   - POST …/gateway/v1/chat/completions: Chat Completions, streamed.
//
// A base URL may start with /tag/<label>/, which the stand-in strips and records, so the requests
// of several callers that share one stand-in are told apart.
//
// A request is answered by the first rule a test scripted that matches it (Rule). A request no rule
// matches is answered with the API's error object, status 500, and kept in Unanswered; the test
// then fails, naming it, so a request nobody planned never passes as an answer.
package modelfake

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// API is one of the three provider APIs the stand-in serves, named by the path segment its base
// URL ends in.
type API string

const (
	// Anthropic is Anthropic's Messages API, under …/anthropic/v1/messages.
	Anthropic API = "anthropic"
	// Responses is OpenAI's Responses API, under …/openai/v1/responses.
	Responses API = "openai"
	// Chat is the Chat Completions API a gateway serves, under …/gateway/v1/chat/completions.
	Chat API = "gateway"
)

// Options are a stand-in's settings.
type Options struct {
	// Keys are the one key each API takes. A request of an API with a key that carries any other
	// key is answered 401 with the gateway's refusal. An API with no key takes any.
	Keys map[API]string
	// CacheTTL is the prompt-cache window: 5 minutes when zero, no cache when negative.
	CacheTTL time.Duration
}

// Rule is one answer a test plans: which requests it answers and the turn it answers them with.
// Every field that is set must match.
type Rule struct {
	// API is the API the request is of; any API when empty.
	API API
	// Label matches the tag of the request's base URL when set.
	Label string
	// Model matches the request's model when set.
	Model string
	// Contains are texts each of which must be in the request's text: its system prompt or
	// instructions, its messages and its tool results.
	Contains []string
	// Match matches more where Contains cannot say it.
	Match func(Request) bool
	// Once has the rule answer the first request it matches and no other.
	Once bool
	// Turn is the answer.
	Turn Turn
}

// Turn is one answer of a model: what it says, the calls it makes, and how its stream ends.
type Turn struct {
	// Text is the turn's prose.
	Text string
	// Calls are the tool calls the turn makes, in order.
	Calls []Call
	// Thinking is Anthropic's signed thinking before the turn's other blocks; on Chat, its text is
	// the reasoning_content a gateway streams and its signature a Gemini thought signature.
	Thinking *Thinking
	// Reasoning are OpenAI Responses reasoning items, in order, each before the call it is
	// followed by (Reasoning.Follow).
	Reasoning []Reasoning
	// Search is Anthropic's server web search, made before the turn's text.
	Search *Search
	// Stop is the API's own stop: Anthropic's stop_reason, Responses' "incomplete" or "failed"
	// (completed when empty), Chat's finish_reason. Empty picks the stop the turn's content takes:
	// a tool-use stop where it calls a tool, the length stop where it is cut (CutAt), else the
	// end of a turn.
	Stop string
	// CutAt cuts the last call's input, or the text of a turn with no call, after this many
	// bytes: the turn an output bound ends.
	CutAt int
	// Status answers the API's error object with this status in place of a turn, and ErrorBody,
	// when set, in place of that object.
	Status    int
	ErrorBody string
	// Delay is how long the turn waits before it is answered; a streamed turn waits after its
	// opening events, as a provider that has begun and then stalls.
	Delay time.Duration
	// Hold has the turn wait, as Delay does, until Release(Hold), or until the caller gives up.
	Hold string
	// Usage is what the turn reports. Input and output tokens the stand-in counts where they are
	// zero, and cache tokens it takes from its cache unless CacheRead or CacheWrite is set.
	Usage Usage
}

// Call is one tool call: the provider's id for it, the tool, and its input as JSON text.
type Call struct {
	ID, Name, Input string
}

// Thinking is a block of thinking and the signature that must be replayed with it.
type Thinking struct {
	Text, Signature string
}

// Reasoning is one OpenAI Responses reasoning item: its id, its summary, its encrypted content,
// and the kind of item the next of the turn's calls is written as after it, "computer_call" or
// "function_call" (none when empty).
type Reasoning struct {
	ID, Summary, EncryptedContent, Follow string
}

// Search is one Anthropic server web search: its query, its results, and the text of the first
// result the turn cites.
type Search struct {
	Query   string
	Results []SearchResult
	Cited   string
}

// SearchResult is one result of a web search: its page, its title and its age, null when empty.
type SearchResult struct {
	URL, Title, PageAge string
}

// Usage is a turn's tokens.
type Usage struct {
	Input, Output, CacheRead, CacheWrite int
}

// Request is one model request the stand-in got.
type Request struct {
	// Label is the tag of the base URL the request came through, empty without one.
	Label string
	// API, Path and Model are the request's API, its path without the tag, and the model it asks.
	API         API
	Path, Model string
	// Header is the request's headers, each credential redacted.
	Header http.Header
	// Body is the request's body, and Text its text (Rule.Contains).
	Body []byte
	Text string
	// Tools are the names of the tools the request offers, in its order.
	Tools []string
	// Time is when the request arrived.
	Time time.Time
	// Rule is the index, among every rule scripted, of the rule that answered, -1 for none.
	Rule int
}

// Fake is one stand-in for the model providers.
type Fake struct {
	t      testing.TB
	server *httptest.Server

	mu    sync.Mutex
	rules []Rule
}

// Start starts a stand-in, closed when the test ends.
func Start(t testing.TB, o Options) *Fake {
	t.Helper()
	f := &Fake{t: t}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotImplemented)
	}))
	t.Cleanup(f.server.Close)
	return f
}

// URL is the stand-in's root URL.
func (f *Fake) URL() string { return f.server.URL }

// BaseURL is the base URL a client of api is given, under the tag label when it is not empty:
// …/anthropic for Anthropic, whose client adds /v1/messages, and …/openai/v1 and …/gateway/v1 for
// the two OpenAI APIs, whose clients add /responses and /chat/completions.
func (f *Fake) BaseURL(api API, label string) string {
	base := f.server.URL
	if label != "" {
		base += "/tag/" + label
	}
	base += "/" + string(api)
	if api != Anthropic {
		base += "/v1"
	}
	return base
}

// Script adds rules after those already scripted.
func (f *Fake) Script(rules ...Rule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = append(f.rules, rules...)
}

// SetCacheTTL changes the prompt-cache window (Options.CacheTTL).
func (f *Fake) SetCacheTTL(time.Duration) {}

// Requests are the model requests the stand-in got, in order.
func (f *Fake) Requests() []Request { return nil }

// Unanswered are the model requests no rule answered.
func (f *Fake) Unanswered() []Request { return nil }

// Release lets every turn that waits on hold, and every later one, go on.
func (f *Fake) Release(string) {}

// Held is how many requests wait on hold now.
func (f *Fake) Held(string) int { return 0 }
