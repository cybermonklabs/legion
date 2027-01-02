//go:build e2e && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func requireUnreadablePair(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, id string) {
	t.Helper()
	requireUnreadableSame(t, route, caller, sent, missing, unseen, id)
	requireUnreadableMissing(t, route, caller, sent, missing)
}

func requireUnreadableSame(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, id string) {
	t.Helper()
	requireUnreadableSameBut(t, route, caller, sent, missing, unseen, map[string]string{unreadableMissingID: "{id}"}, map[string]string{id: "{id}"})
}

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

type unreadableKeyMode int

const (
	unreadableKeyAuto unreadableKeyMode = iota
	unreadableKeyAlways
	unreadableKeyNever
	unreadableKeyKept
)

type unreadableCaseID struct {
	method, pattern, arm string
	caller, relationship string
	rowKind, bodyForm    string
	idForm, comparison   string
	keyMode              unreadableKeyMode
}

func (id unreadableCaseID) String() string {
	return fmt.Sprintf("method=%q path=%q arm=%q caller=%q relationship=%q row=%q body=%q id=%q key=%d comparison=%q",
		id.method, id.pattern, id.arm, id.caller, id.relationship, id.rowKind, id.bodyForm, id.idForm, id.keyMode, id.comparison)
}

func unreadableCasesComplete(required []unreadableCaseID, observed map[unreadableCaseID]int) error {
	if len(required) == 0 {
		return fmt.Errorf("unreadable rows: no required cases")
	}
	expected := make(map[unreadableCaseID]struct{}, len(required))
	for _, id := range required {
		if _, duplicate := expected[id]; duplicate {
			return fmt.Errorf("unreadable rows: duplicate required case %s", id)
		}
		expected[id] = struct{}{}
	}
	for _, id := range required {
		count := observed[id]
		if count <= 0 {
			return fmt.Errorf("unreadable rows: required case %s has no terminal observation (count %d)", id, count)
		}
		if count > 1 {
			return fmt.Errorf("unreadable rows: duplicate terminal observations for case %s (count %d, want 1)", id, count)
		}
	}
	for id, count := range observed {
		if _, required := expected[id]; !required {
			return fmt.Errorf("unreadable rows: unexpected observed case %s (terminal count %d)", id, count)
		}
	}
	return nil
}

func (p *unreadableProof) pair(t *testing.T, tag, what string, route unreadableRoute, caller unreadableCaller, id, etag, body string, mode unreadableKeyMode, wantMissing bool) {
	t.Helper()
	p.pairAnswers(t, tag, what, route, caller, id, etag, body, mode, wantMissing)
}

func (p *unreadableProof) echoPair(t *testing.T, tag, what string, route unreadableRoute, caller unreadableCaller, id, etag, body string, mode unreadableKeyMode, wantMissing bool) (missing, unseen serviceDescReply, outer bool) {
	t.Helper()
	missing, unseen, missingKey, unseenKey, outer := p.pairAnswers(t, tag, what, route, caller, id, etag, body, mode, wantMissing)
	if !outer {
		requireUnreadableEchoes(t, route, caller, what, missing, missingKey)
		requireUnreadableEchoes(t, route, caller, what, unseen, unseenKey)
	}
	return missing, unseen, outer
}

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

func (p *unreadableProof) requireFollowers(t *testing.T, id string, status int, callers ...unreadableCaller) {
	t.Helper()
	for _, caller := range callers {
		read := p.send(t, caller, http.MethodGet, "/api/v2/comments/"+id+"/followers", nil, "")
		if read.status != status {
			t.Fatalf("the %s on comment %s: %s answered %d, want %d: %.512s", caller.name, id, read.request, read.status, status, strings.TrimSpace(string(read.body)))
		}
	}
}

func unreadableShortBody(body []byte, short string) string {
	text := unreadableUUID.ReplaceAllString(string(body), "{uuid}")
	text = strings.ReplaceAll(text, short, "{short}")
	return unreadableTime.ReplaceAllString(text, "{time}")
}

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

func (p *unreadableProof) write(t *testing.T, route unreadableRoute, caller unreadableCaller, id, etag, key string) serviceDescReply {
	t.Helper()
	return p.writeBody(t, route, caller, id, etag, key, route.bodyFor(t, caller))
}

func (p *unreadableProof) writeBody(t *testing.T, route unreadableRoute, caller unreadableCaller, id, etag, key, body string) serviceDescReply {
	t.Helper()
	if route.version() != "v2" {
		key = ""
	}
	return p.writeKeyed(t, route, caller, id, etag, key, body)
}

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

func unreadableNormalBody(body []byte, id string) string {
	text := strings.ReplaceAll(string(body), id, "{id}")
	text = unreadableUUID.ReplaceAllString(text, "{uuid}")
	return unreadableTime.ReplaceAllString(text, "{time}")
}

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
