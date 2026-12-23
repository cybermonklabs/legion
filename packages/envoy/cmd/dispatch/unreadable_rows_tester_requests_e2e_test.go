//go:build e2e

package main

// The proof's requests and their answers: each sent as a caller straight to the process, the pair
// for a row a caller may not read and for an id no row holds held to one answer, and each answer
// to a reader recorded, with what differs between two runs made a placeholder.

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// requireUnreadablePair holds the answer for the row a caller may not read to the answer for an
// id no row holds, both with the body sent (a valid one, or one the decoder refuses), by status,
// code and body, the request's own id read as one placeholder, and the missing id's answer to the
// route's missing answer for that caller: its status and code, and for a token naming the project
// its message.
func requireUnreadablePair(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, id string) {
	t.Helper()
	requireUnreadableSame(t, route, caller, sent, missing, unseen, id)
	requireUnreadableMissing(t, route, caller, sent, missing)
}

// requireUnreadableSame holds unseen, the answer for the row id, to missing, the answer for an id
// no row holds, by status, code and body, the request's own id read as one placeholder.
func requireUnreadableSame(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, id string) {
	t.Helper()
	requireUnreadableSameBut(t, route, caller, sent, missing, unseen, map[string]string{unreadableMissingID: "{id}"}, map[string]string{id: "{id}"})
}

// requireUnreadableSameBut is requireUnreadableSame with what each body may differ by: each key of
// missingAs read in missing's body as its value, and each key of unseenAs in unseen's. A failure
// prints each body trimmed, so it stays on one line of the log.
func requireUnreadableSameBut(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, missingAs, unseenAs map[string]string) {
	t.Helper()
	replaced := func(body []byte, as map[string]string) string {
		text := string(body)
		for from, to := range as {
			if from != "" {
				text = strings.ReplaceAll(text, from, to)
			}
		}
		return strings.TrimSpace(text)
	}
	missingCode, unseenCode := errorCodeOf(string(missing.body)), errorCodeOf(string(unseen.body))
	missingBody, unseenBody := replaced(missing.body, missingAs), replaced(unseen.body, unseenAs)
	t.Logf("%s, %s, %s: missing id %d %s; unreadable row %d %s", route.name(), caller.name, sent, missing.status, missingCode, unseen.status, unseenCode)
	if missing.status != unseen.status || missingCode != unseenCode || missingBody != unseenBody {
		t.Errorf("%s as the %s with %s: an id no row holds answered %d %q %.512s; a row it may not read answered %d %q %.512s; want one answer",
			route.name(), caller.name, sent, missing.status, missingCode, missingBody, unseen.status, unseenCode, unseenBody)
	}
}

// requireUnreadableMissing holds missing, the answer for an id no row holds, to the route's missing
// answer for caller: its status and code, and for a token naming a project its message.
func requireUnreadableMissing(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing serviceDescReply) {
	t.Helper()
	missingCode := errorCodeOf(string(missing.body))
	if status, code := route.missingAnswer(caller); missing.status != status || missingCode != code {
		t.Errorf("%s as the %s with %s: an id no row holds answered %d %q, want %s's %d %q: %.512s",
			route.name(), caller.name, sent, missing.status, missingCode, route.version(), status, code, strings.TrimSpace(string(missing.body)))
	}
	if message := route.missingMessage(caller); message != "" {
		var refusal struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(missing.body, &refusal); err != nil || refusal.Error != message {
			t.Errorf("%s as the %s with %s: an id no row holds answered the message %q, want %q: %.512s",
				route.name(), caller.name, sent, refusal.Error, message, strings.TrimSpace(string(missing.body)))
		}
	}
}

// requireUnreadableReused holds both answers of a repeat under a kept key with a body other than
// the one the key kept to 422 KEY_REUSED, the same but for the id and the key each request names.
func requireUnreadableReused(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, id, missingKey, unseenKey string) {
	t.Helper()
	for _, answer := range []serviceDescReply{missing, unseen} {
		if code := errorCodeOf(string(answer.body)); answer.status != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
			t.Errorf("%s as the %s with %s: %s answered %d %q, want 422 KEY_REUSED: %.512s",
				route.name(), caller.name, sent, answer.request, answer.status, code, strings.TrimSpace(string(answer.body)))
		}
	}
	requireUnreadableSameBut(t, route, caller, sent, missing, unseen,
		map[string]string{unreadableMissingID: "{id}", missingKey: "{key}"}, map[string]string{id: "{id}", unseenKey: "{key}"})
}

// requireUnreadableKeyHeaders holds unseen's key headers to missing's: each echoes the key its own
// request sent, or neither carries one, and both say alike whether they were replayed. A request
// sent with no key, and any request to a route that keeps none (keepsKeys), is answered with no
// key header at all, the one or the other.
func requireUnreadableKeyHeaders(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, missingKey, unseenKey string) {
	t.Helper()
	echo := func(answer serviceDescReply, key string) string {
		got := answer.header.Get("Idempotency-Key")
		switch {
		case got == "":
			return "no Idempotency-Key"
		case key != "" && (got == key || got == strconv.Quote(key)):
			return "the Idempotency-Key its request sent"
		}
		return "the Idempotency-Key " + got
	}
	if want, got := echo(missing, missingKey), echo(unseen, unseenKey); want != got {
		t.Errorf("%s as the %s with %s: an id no row holds answered with %s, a row it may not read with %s",
			route.name(), caller.name, sent, want, got)
	}
	for _, answered := range []struct {
		key    string
		answer serviceDescReply
	}{{missingKey, missing}, {unseenKey, unseen}} {
		if got := answered.answer.header.Get("Idempotency-Key"); got != "" && (answered.key == "" || !route.keepsKeys()) {
			t.Errorf("%s as the %s with %s: %s, sent with no key or to a route that keeps none, answered Idempotency-Key %q",
				route.name(), caller.name, sent, answered.answer.request, got)
		}
	}
	if want, got := missing.header.Get("Idempotency-Replayed"), unseen.header.Get("Idempotency-Replayed"); want != got {
		t.Errorf("%s as the %s with %s: an id no row holds answered Idempotency-Replayed %q, a row it may not read %q",
			route.name(), caller.name, sent, want, got)
	}
}

// unreadableKeyMode is when pair sends an Idempotency-Key.
type unreadableKeyMode int

const (
	// unreadableKeyAuto sends one on /api/v2 alone, as the hidden subtest does.
	unreadableKeyAuto unreadableKeyMode = iota
	unreadableKeyAlways
	unreadableKeyNever
	// unreadableKeyKept sends one where the route keeps keys (keepsKeys), on either version.
	unreadableKeyKept
)

// pair sends body as caller to the row id and to an id no row holds, each under a key of its own
// where mode sends one, and holds the two answers to one (requireUnreadableSame) with the same key
// headers (requireUnreadableKeyHeaders), and, where wantMissing is set, the missing id's answer to
// the route's missing answer (requireUnreadableMissing). Where the outer sight hold answers the
// pair (unreadableOuterSight), neither answer touches either key (requireUnreadableOuterRefusal).
// tag keeps the keys of one subtest's rows apart.
func (p *unreadableProof) pair(t *testing.T, tag, what string, route unreadableRoute, caller unreadableCaller, id, etag, body string, mode unreadableKeyMode, wantMissing bool) {
	t.Helper()
	p.pairAnswers(t, tag, what, route, caller, id, etag, body, mode, wantMissing)
}

// echoPair is pair, and where the outer sight hold does not answer the pair, each request sent
// under a key reaches the keyed layer and echoes it (requireUnreadableEchoes).
func (p *unreadableProof) echoPair(t *testing.T, tag, what string, route unreadableRoute, caller unreadableCaller, id, etag, body string, mode unreadableKeyMode, wantMissing bool) {
	t.Helper()
	missing, unseen, missingKey, unseenKey, outer := p.pairAnswers(t, tag, what, route, caller, id, etag, body, mode, wantMissing)
	if !outer {
		requireUnreadableEchoes(t, route, caller, what, missing, missingKey)
		requireUnreadableEchoes(t, route, caller, what, unseen, unseenKey)
	}
}

// pairAnswers is pair's work, with its two answers, the keys they were sent under, and whether
// the outer sight hold answers them.
func (p *unreadableProof) pairAnswers(t *testing.T, tag, what string, route unreadableRoute, caller unreadableCaller, id, etag, body string, mode unreadableKeyMode, wantMissing bool) (missing, unseen serviceDescReply, missingKey, unseenKey string, outer bool) {
	t.Helper()
	key := func(which string) string {
		if mode == unreadableKeyNever || (mode == unreadableKeyAuto && route.version() != "v2") || (mode == unreadableKeyKept && !route.keepsKeys()) {
			return ""
		}
		return "ur-" + tag + "-" + route.label + "-" + caller.name + "-" + which
	}
	missingKey, unseenKey = key("missing"), key("row")
	outer = unreadableOuterSight(t, route, caller)
	var before string
	if outer {
		before = p.unreadableKeyRows(t, missingKey, unseenKey)
	}
	missing = p.writeKeyed(t, route, caller, unreadableMissingID, etag, missingKey, body)
	unseen = p.writeKeyed(t, route, caller, id, etag, unseenKey, body)
	requireUnreadableSame(t, route, caller, what, missing, unseen, id)
	if wantMissing {
		requireUnreadableMissing(t, route, caller, what, missing)
	}
	requireUnreadableKeyHeaders(t, route, caller, what, missing, unseen, missingKey, unseenKey)
	if outer {
		p.requireUnreadableOuterRefusal(t, route, caller, what, missing, unseen, before, missingKey, unseenKey)
	}
	return missing, unseen, missingKey, unseenKey, outer
}

// requireFollowers holds each of callers to status on GET /api/v2/comments/{id}/followers, which
// answers a comment of a project its caller does not read as one that does not exist
// (readsProjectOf): 404 for a caller that may not read id's project, 200 for one that may.
func (p *unreadableProof) requireFollowers(t *testing.T, id string, status int, callers ...unreadableCaller) {
	t.Helper()
	for _, caller := range callers {
		read := p.send(t, caller, http.MethodGet, "/api/v2/comments/"+id+"/followers", nil, "")
		if read.status != status {
			t.Fatalf("the %s on comment %s: %s answered %d, want %d: %.512s", caller.name, id, read.request, read.status, status, strings.TrimSpace(string(read.body)))
		}
	}
}

// unreadableShortBody is body with every whole id, then the short id short, then every time made a
// placeholder: a short id's answer may name whole ids that start with it, which differ between runs.
func unreadableShortBody(body []byte, short string) string {
	text := unreadableUUID.ReplaceAllString(string(body), "{uuid}")
	text = strings.ReplaceAll(text, short, "{short}")
	return unreadableTime.ReplaceAllString(text, "{time}")
}

// unreadableLine is one line of the reader file: answer to caller on route, named name, with a
// /api/v1 refusal's body, id made a placeholder (unreadableNormalBody), as the reader subtest
// writes its own.
func unreadableLine(t *testing.T, name string, route unreadableRoute, caller unreadableCaller, answer serviceDescReply, id string) []byte {
	t.Helper()
	line := unreadableReaderLine{Route: name, Version: route.version(), Caller: caller.name, Status: answer.status}
	if answer.status >= http.StatusBadRequest {
		line.Code = errorCodeOf(string(answer.body))
		if route.version() == "v1" {
			line.Body = unreadableNormalBody(answer.body, id)
		}
	}
	if answer.status >= http.StatusInternalServerError {
		t.Errorf("%s as the %s answered %d: %.512s", answer.request, caller.name, answer.status, answer.body)
	}
	t.Logf("%s, %s: %d %s", line.Route, caller.name, line.Status, line.Code)
	return append(unreadableEncode(t, line), '\n')
}

// unreadableAppendOut adds content to the file setting names, where it names one, after what an
// earlier subtest wrote there.
func unreadableAppendOut(t *testing.T, setting string, content []byte) {
	t.Helper()
	path := os.Getenv(setting)
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("%s: %v", setting, err)
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		t.Fatalf("%s: %v", setting, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("%s: %v", setting, err)
	}
	t.Logf("added %d bytes to %s (%s)", len(content), path, setting)
}

// write sends route's body to the row id as caller (writeBody).
func (p *unreadableProof) write(t *testing.T, route unreadableRoute, caller unreadableCaller, id, etag, key string) serviceDescReply {
	t.Helper()
	return p.writeBody(t, route, caller, id, etag, key, route.bodyFor(t, caller))
}

// writeBody sends body to route's row id as caller: a /api/v2 write with an Idempotency-Key of its
// own, and the body PUT with the If-Match of etag.
func (p *unreadableProof) writeBody(t *testing.T, route unreadableRoute, caller unreadableCaller, id, etag, key, body string) serviceDescReply {
	t.Helper()
	if route.version() != "v2" {
		key = ""
	}
	return p.writeKeyed(t, route, caller, id, etag, key, body)
}

// writeKeyed sends body to route's row id as caller, under the Idempotency-Key key where it is
// not empty, on either version, and the body PUT with the If-Match of etag.
func (p *unreadableProof) writeKeyed(t *testing.T, route unreadableRoute, caller unreadableCaller, id, etag, key, body string) serviceDescReply {
	t.Helper()
	extra := http.Header{}
	if key != "" {
		extra.Set("Idempotency-Key", strconv.Quote(key))
	}
	if route.ifMatch {
		extra.Set("If-Match", etag)
	}
	return p.send(t, caller, route.method, route.path(id), extra, body)
}

// send sends one request as caller straight to the process under the canonical Host, with the
// Origin a browser's write carries.
func (p *unreadableProof) send(t *testing.T, caller unreadableCaller, method, path string, extra http.Header, body string) serviceDescReply {
	t.Helper()
	headers := caller.headers(t, method, path)
	if headers.Get("Cookie") != "" {
		headers.Set("Origin", e2eCanonical)
	}
	for name, values := range extra {
		headers[name] = values
	}
	return readOpenAPILive(t, p.client, method, p.server.process.url(path), strings.TrimPrefix(e2eCanonical, "https://"), headers, body)
}

// create posts fields to path as the owner and requires 201.
func (p *unreadableProof) create(t *testing.T, path string, fields map[string]any) serviceDescReply {
	t.Helper()
	answer := p.send(t, p.owner, http.MethodPost, path, nil, unreadableJSON(t, fields))
	answer.require(t, http.StatusCreated, "")
	return answer
}

func unreadableID(t *testing.T, answer serviceDescReply) string {
	t.Helper()
	type created struct {
		ID string `json:"id"`
	}
	id := openAPILiveJSON[created](t, answer).ID
	if id == "" {
		t.Fatalf("%s answered no id: %.512s", answer.request, answer.body)
	}
	return id
}

func unreadableJSON(t *testing.T, value any) string {
	t.Helper()
	return string(unreadableEncode(t, value))
}

func unreadableEncode(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

var (
	unreadableUUID = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	unreadableTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
)

// unreadableNormalBody is body with what differs between two runs of one build made a placeholder:
// the row's own id, every other uuid, and every time.
func unreadableNormalBody(body []byte, id string) string {
	text := strings.ReplaceAll(string(body), id, "{id}")
	text = unreadableUUID.ReplaceAllString(text, "{uuid}")
	return unreadableTime.ReplaceAllString(text, "{time}")
}

// unreadableWriteOut writes content to the file setting names, where it names one.
func unreadableWriteOut(t *testing.T, setting string, content []byte) {
	t.Helper()
	path := os.Getenv(setting)
	if path == "" {
		return
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("%s: %v", setting, err)
	}
	t.Logf("wrote %d bytes to %s (%s)", len(content), path, setting)
}
