package registrywrite

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

const (
	requestTimeout   = 10 * time.Second
	refusalBodyLimit = 4096
	listenerServer   = "the Envoy listener"
)

type Outcome int

const (
	Sent Outcome = iota
	NotFound
	Refused
	CredentialRefused
	Failed
)

const (
	batchRoute   = "PUT /v1/legion/agents"
	entryRoute   = "PUT /v1/legion/agents/sessions/{id}"
	projectRoute = "PUT /v1/legion/projects/{project}"
)

type Writer struct {
	baseURL, token   string
	client           *http.Client
	log              *slog.Logger
	logged404        map[string]bool
	loggedCredential map[string]bool
	loggedMalformed  map[string]bool
}

func New(baseURL, token string, transport http.RoundTripper, log *slog.Logger) *Writer {
	return &Writer{baseURL: strings.TrimRight(baseURL, "/"), token: token, client: &http.Client{Transport: transport, Timeout: requestTimeout},
		log: log, logged404: map[string]bool{}, loggedCredential: map[string]bool{}, loggedMalformed: map[string]bool{}}
}

func (w *Writer) Batch(ctx context.Context, batch listenerwire.LegionAgentBatch) Outcome {
	session := ""
	if len(batch.Entries) == 1 {
		session = batch.Entries[0].SessionID
	}
	return w.put(ctx, batchRoute, "/v1/legion/agents", session, batch)
}

func (w *Writer) Entry(ctx context.Context, entry listenerwire.LegionAgentEntry) Outcome {
	return w.put(ctx, entryRoute, "/v1/legion/agents/sessions/"+url.PathEscape(entry.SessionID), entry.SessionID, entry)
}

func (w *Writer) Answering(ctx context.Context, project string, beat listenerwire.LegionProjectRequest) Outcome {
	return w.put(ctx, projectRoute, "/v1/legion/projects/"+url.PathEscape(project), "", beat)
}

func (w *Writer) put(ctx context.Context, route, path, session string, body any) Outcome {
	encoded, err := json.Marshal(body)
	if err != nil {
		w.log.Error("legion daemon could not encode an agent registry write", "route", route, "error", err)
		return Refused
	}
	target := w.baseURL + path
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(encoded))
	if err != nil {
		w.log.Error("legion daemon could not build an agent registry write", "route", route, "error", redact.RequestError(listenerServer, target, err))
		return Refused
	}
	request.Header.Set("Content-Type", "application/json")
	if w.token != "" {
		request.Header.Set("Authorization", "Bearer "+w.token)
	}
	// arch: sends id=daemon-envoy-roles in="Legion daemon" to="Envoy listener" via="HTTP or HTTPS" crosses="Agent session and role registry writes, role holder and registration reads, project heartbeats, and conditional session removal" direction="two-way"
	response, err := w.client.Do(request)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("legion daemon could not write to the agent registry; trying again", "route", route, "error", redact.RequestError(listenerServer, target, err))
		}
		return Failed
	}
	defer response.Body.Close()
	answer, cut, _ := redact.ReadBounded(response.Body, refusalBodyLimit)
	status := response.StatusCode
	cause, malformed := malformedRecord(status, answer)
	switch {
	case status >= 200 && status < 300:
		return Sent
	case status == http.StatusNotFound:
		if !w.logged404[route] {
			w.logged404[route] = true
			w.log.Warn("the Envoy listener answers 404 on "+route+": it predates the Legion agent registry; the daemon tries again each minute",
				"route", route, "answer", strings.TrimSpace(redact.Read(string(answer), cut)))
		}
		return NotFound
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		if !w.loggedCredential[route] {
			w.loggedCredential[route] = true
			w.log.Error("the Envoy listener refuses the daemon's credential on "+route+"; the daemon tries again each minute, and the registry takes none of its writes until the credential or the listener's rule changes",
				"route", route, "status", status, "answer", strings.TrimSpace(redact.Read(string(answer), cut)))
		}
		return CredentialRefused
	case malformed && session != "":
		if !w.loggedMalformed[session] {
			w.loggedMalformed[session] = true
			w.log.Error("the Envoy listener holds an agent registry entry it cannot decode; the daemon does not send its write again and goes on with the rest of the mirror",
				"route", route, "path", path, "session", session, "key", "session."+session, "code", listenerwire.CodeMalformedRecord,
				"count", len(w.loggedMalformed), "cause", redact.URLCredentials(cause))
		}
		return Refused
	case status == http.StatusBadRequest || status == http.StatusConflict || malformed:
		w.log.Warn("the Envoy listener refused an agent registry write", "route", route, "path", path,
			"status", status, "answer", strings.TrimSpace(redact.Read(string(answer), cut)))
		return Refused
	default:
		w.log.Warn("the Envoy listener failed an agent registry write; trying again", "route", route, "path", path,
			"status", status, "answer", strings.TrimSpace(redact.Read(string(answer), cut)))
		return Failed
	}
}

func malformedRecord(status int, answer []byte) (string, bool) {
	if status != listenerwire.FaultStatus {
		return "", false
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer, &refusal); err != nil || refusal.Code != listenerwire.CodeMalformedRecord {
		return "", false
	}
	return refusal.Error, true
}
