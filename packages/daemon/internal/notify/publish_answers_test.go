package notify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
)

// capturedAnswersDir holds the answers of the listener's publish route to a role publish request,
// one <id>.json each (testdata/publish/README.md says the layout and how each fixture was captured
// from a live listener).
const capturedAnswersDir = "testdata/publish"

// capturedAnswersDirVariable names a directory of fixtures that
// TestEveryAnswerOfThePublishRouteHasACapturedFixture judges in place of capturedAnswersDir, read
// only when it is set. capture.sh sets it to judge each fixture it writes by capturedAnswerRules,
// so the rules of an answer have one copy, this one.
const capturedAnswersDirVariable = "LEGION_TEST_PUBLISH_FIXTURES"

// The listeners the answers were captured from: every answer of the listener at
// capturedListener, which confirms a role message before it answers, but the two 413s of a
// message past the server's max payload; those two of the listener at capturedTooLargeListener,
// which refuses an envelope past that bound before it resolves the role, and answers the
// forward's own 413 only to an envelope within it; and the receipt_timeout of the older listener
// at capturedReceiptListener, which waited for its holder's receipt and which Publish still reads
// (the 504 with ReasonReceiptTimeout).
const (
	capturedListener         = "1917c68c619e8ead89046ff83011df4e392d5810"
	capturedTooLargeListener = "43f31250427b7084ac960d97b0d37d2947e3cfbb"
	capturedReceiptListener  = "d05a4bb416e691aafc56df0016894fd367116e2a"
)

// capturedPastMaxPayload is what the error of each 413 of a message past the server's max payload
// holds: the words of the listener's one size refusal (packages/envoy/internal/bus's
// pastMaxPayload, "a message of N bytes, its headers included, against the server's max payload
// of M bytes"), which an older listener's words ("an envelope of N bytes against ...") do not hold.
const capturedPastMaxPayload = "bytes, its headers included, against the server's max payload of"

// capturedNamed is the value of a body member that holds some non-empty string, the session a
// holder's answer names.
const capturedNamed = "\x00named"

// capturedAnswerRule is an answer of the route: the listener it was captured from; how it is told
// from every other answer the route gives, by its status, its Retry-After ("" for none), the
// members of its JSON body that name it (a nil value asks that the member be absent,
// capturedNamed that it hold some session), and the words its error holds; and how Publish reads
// it.
type capturedAnswerRule struct {
	listener   string
	status     int
	retryAfter string
	fields     map[string]any
	errorHas   string
	reading    capturedReading
}

// capturedAnswerRules are the answers of the publish route to a role publish request, by id: each
// answer the route's code can give that request, so that the daemon's reading of every one is
// tested against an answer a listener wrote, each as the listener at capturedListener writes it
// (packages/envoy/cmd/listener: apiauth.go's apiAuth and refuseIdentityToken, starting_gate.go's
// refuse, body_limit.go's readAPIBody, api.go's publishHandler and writeBusUnavailable,
// confirmed.go's roleSend, role_holder.go's writeRoleHolderError and writeRoleClaimUnreadable),
// the two 413s of a message past the server's max payload as the listener at
// capturedTooLargeListener writes them (api.go's refuseTooLargeToPublish, confirmed.go's
// roleSend.refused), and the 504 receipt_timeout of the listener at capturedReceiptListener. A
// change of the route's answers to this request is a change of this list and of its fixtures.
//
// 413-too-large-before-role and 413-forward-too-large are one answer from two places: the 413
// that writeBusUnavailable writes for bus.ErrTooLarge, in pastMaxPayload's words.
// refuseTooLargeToPublish refuses an envelope past the server's max payload as the route builds
// it, before the role is resolved; roleSend.refused answers the forward's own refusal of an
// envelope within that bound which the forward's dedupe key and Nats-Msg-Id header take past it.
// No member or word of the answer tells the two apart, only the size its error names against the
// request's own: capture.sh sends each a request on its own side of the bound
// (testdata/publish/README.md), and Publish reads both as ErrMessageRefused.
//
// The list holds no 400-forward-refused, the 400 that roleSend answers to a forward whose holder's
// agent subject NATS does not accept (bus.ErrInvalidSubject). No session can hold an id whose
// agent subject is invalid, so the route never gives that answer to this request: nats.go refuses
// such an id as a key ("nats: invalid key"), and the NATS server stores no record published to
// its subject ("no responders available"), as testdata/publish/README.md says.
var capturedAnswerRules = map[string]capturedAnswerRule{
	"503-starting": {listener: capturedListener, reading: readRetried,
		status: 503, fields: map[string]any{"error": "service starting"}},
	"401-unauthorized": {listener: capturedListener, reading: readRetried,
		status: 401, fields: map[string]any{"error": "unauthorized"}},
	"503-identity-unchecked": {listener: capturedListener, reading: readRetried,
		status: 503, retryAfter: "1", errorHas: "this identity token could not be checked"},
	"421-host": {listener: capturedListener, reading: readRetried,
		status: 421, errorHas: "is not a host this listener serves"},
	"413-body": {listener: capturedListener, reading: readMessageRefused,
		status: 413, errorHas: "body too large"},
	"200-holder": {listener: capturedListener, reading: readHolder,
		status: 200, fields: map[string]any{"holder": capturedNamed, "holder_state": "live", "duplicate": nil}},
	"200-duplicate": {listener: capturedListener, reading: readHolder,
		status: 200, fields: map[string]any{"holder": capturedNamed, "holder_state": "live", "duplicate": true}},
	"404-unclaimed": {listener: capturedListener, reading: readNoHolder,
		status: 404, fields: map[string]any{"reason": "unclaimed"}},
	"404-lapsed-unresponsive": {listener: capturedListener, reading: readUnresponsive,
		status: 404, fields: map[string]any{"reason": "holder_lapsed", "holder_state": "unresponsive", "holder": capturedNamed}},
	"404-lapsed-gone": {listener: capturedListener, reading: readNoHolder,
		status: 404, fields: map[string]any{"reason": "holder_lapsed", "holder_state": "gone", "holder": capturedNamed}},
	"403-capability": {listener: capturedListener, reading: readRefusedByHolder,
		status: 403, fields: map[string]any{"reason": "capability", "holder": capturedNamed}},
	"403-publish-denied": {listener: capturedListener, reading: readPublishDenied,
		status: 403, errorHas: publishDeniedPrefix},
	"413-too-large-before-role": {listener: capturedTooLargeListener, reading: readMessageRefused,
		status: 413, errorHas: capturedPastMaxPayload},
	"413-forward-too-large": {listener: capturedTooLargeListener, reading: readMessageRefused,
		status: 413, errorHas: capturedPastMaxPayload},
	"500-claim-unreadable": {listener: capturedListener, reading: readRetried,
		status: 500, errorHas: "malformed role claim"},
	"503-bus-unanswered": {listener: capturedListener, reading: readRetried,
		status: 503, retryAfter: "1", fields: map[string]any{"code": nil}, errorHas: "envoy: the message bus did not answer"},
	"503-maybe-stored-in-process": {listener: capturedListener, reading: readRetried,
		status: 503, retryAfter: "1", fields: map[string]any{"code": "maybe_stored"},
		errorHas: "envoy: an earlier attempt of this message is still being stored"},
	"503-stored-copy-unreadable": {listener: capturedListener, reading: readRetried,
		status: 503, retryAfter: "1", fields: map[string]any{"code": nil},
		errorHas: "envoy: the stream already knows this message's id, and no stored copy of it was read"},
	"503-stored-copy-unreadable-maybe-stored": {listener: capturedListener, reading: readRetried,
		status: 503, retryAfter: "1", fields: map[string]any{"code": "maybe_stored"},
		errorHas: "envoy: the stream already knows this message's id, and no stored copy of it was read"},
	"504-delivery-failed": {listener: capturedListener, reading: readNotDelivered,
		status: 504, fields: map[string]any{"reason": ReasonDeliveryFailed}},
	"504-receipt-timeout": {listener: capturedReceiptListener, reading: readNotDelivered,
		status: 504, fields: map[string]any{"reason": ReasonReceiptTimeout}},
}

var capturedCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// capturedUnlistedProblems is every file of dir that no answer of the list owns: a fixture that
// names no answer of the list, and a gzipped request body that no listed fixture's body_gzip
// names, such as one beside a fixture whose body is inline.
func capturedUnlistedProblems(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{fmt.Sprintf("read %s: %v", dir, err)}
	}
	var problems []string
	named := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if _, listed := capturedAnswerRules[id]; !listed {
			problems = append(problems, fmt.Sprintf("%s names no answer of the list", name))
			continue
		}
		// A fixture that does not decode names no body; capturedFixtureProblems reports it.
		if fixture, _, _ := publishfixture.Read(dir, id); fixture.Request.BodyGzip != "" {
			named[fixture.Request.BodyGzip] = true
		}
	}
	for _, entry := range entries {
		if name := entry.Name(); strings.HasSuffix(name, ".request.json.gz") && !named[name] {
			problems = append(problems, fmt.Sprintf("%s is the request body of no fixture", name))
		}
	}
	return problems
}

// capturedFixtureProblems is every way dir's fixture of id is missing, or is not that answer to a
// role publish request, or does not say where it came from.
func capturedFixtureProblems(dir, id string) []string {
	if _, err := os.Stat(filepath.Join(dir, id+".json")); errors.Is(err, fs.ErrNotExist) {
		return []string{fmt.Sprintf("%s has no captured fixture (%s.json)", id, id)}
	}
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, id+": "+fmt.Sprintf(format, args...))
	}
	fixture, body, err := publishfixture.Read(dir, id)
	if err != nil {
		fail("%v", err)
		return problems
	}
	rule := capturedAnswerRules[id]
	if fixture.Answer != id {
		fail("names the answer %q", fixture.Answer)
	}
	if fixture.Listener != rule.listener {
		fail("was captured from the listener at %q, not at %s", fixture.Listener, rule.listener)
	}
	if !capturedCommit.MatchString(fixture.Base) || !strings.HasPrefix(fixture.Command, "capture.sh "+rule.listener) || fixture.Run == "" {
		fail("names no capture that made it: base %q, command %q, run %q", fixture.Base, fixture.Command, fixture.Run)
	}
	problems = append(problems, capturedRequestProblems(id, fixture.Request, body)...)

	if fixture.Response.Status != rule.status {
		fail("answered %d, not %d: %s", fixture.Response.Status, rule.status, fixture.Response.Body)
	}
	if got := fixture.Response.Headers["Retry-After"]; got != rule.retryAfter {
		fail("answered Retry-After %q, not %q", got, rule.retryAfter)
	}
	if got, want := fixture.Response.Headers["Content-Length"], strconv.Itoa(len(fixture.Response.Body)); got != want {
		fail("answered Content-Length %q for a body of %s bytes", got, want)
	}
	var answered map[string]any
	if err := json.Unmarshal([]byte(fixture.Response.Body), &answered); err != nil {
		fail("answered a body that is no JSON object: %q", fixture.Response.Body)
		return problems
	}
	for member, want := range rule.fields {
		got, present := answered[member]
		switch {
		case want == nil:
			if present {
				fail("answered %s %v, where the answer names none", member, got)
			}
		case want == capturedNamed:
			if text, ok := got.(string); !ok || text == "" {
				fail("answered %s %v, where the answer names a session", member, got)
			}
		case got != want:
			fail("answered %s %v, not %v", member, got, want)
		}
	}
	if text, _ := answered["error"].(string); !strings.Contains(text, rule.errorHas) {
		fail("answered the error %q, which does not hold %q", text, rule.errorHas)
	}
	return problems
}

// capturedRequestProblems is every way the request saved with the fixture of id is not a captured
// role publish request: POST /v1/messages/publish with the bearer and a JSON body naming a role's
// topic, keep: false and handoff: false, and no source_session, whose bytes (body, as
// publishfixture.Read gives them: the inline body compacted, or the bytes of the gzipped file) are
// the ones body_sha256 names. A body that body_gzip names is <id>.request.json.gz, and the fixture
// holds no inline body beside it.
func capturedRequestProblems(id string, request publishfixture.Request, body []byte) []string {
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, id+": the request "+fmt.Sprintf(format, args...))
	}
	if request.Method != "POST" || request.Path != "/v1/messages/publish" {
		fail("is %s %s", request.Method, request.Path)
	}
	if request.Headers["Content-Type"] != "application/json" || !strings.HasPrefix(request.Headers["Authorization"], "Bearer ") {
		fail("carries Content-Type %q and Authorization %q", request.Headers["Content-Type"], request.Headers["Authorization"])
	}
	if request.BodyGzip != "" && (request.BodyGzip != id+".request.json.gz" || len(request.Body) != 0) {
		fail("names its body %q beside an inline one of %d bytes", request.BodyGzip, len(request.Body))
		return problems
	}
	digest := sha256.Sum256(body)
	if got := hex.EncodeToString(digest[:]); got != request.BodySHA256 {
		fail("body is not the bytes body_sha256 names: sha256 %s, not %s", got, request.BodySHA256)
	}
	var sent map[string]any
	if err := json.Unmarshal(body, &sent); err != nil {
		fail("body is no JSON object: %v", err)
		return problems
	}
	topic, _ := sent["topic"].(string)
	payload, _ := sent["payload"].(string)
	key, _ := sent["dedupe_key"].(string)
	if !strings.HasPrefix(topic, RoleTopicPrefix) || key == "" || !json.Valid([]byte(payload)) {
		fail("names topic %q, dedupe_key %q and a payload that is JSON %t", topic, key, json.Valid([]byte(payload)))
	}
	if sent["keep"] != false || sent["handoff"] != false {
		fail("carries keep %v and handoff %v, not false and false", sent["keep"], sent["handoff"])
	}
	if _, named := sent["source_session"]; named {
		fail("names a source_session")
	}
	return problems
}

// TestEveryAnswerOfThePublishRouteHasACapturedFixture holds the fixtures of testdata/publish to
// the list of the answers the listener's publish route gives a role publish request
// (capturedAnswerRules): no fixture names an answer the list does not hold, and each answer, in a
// subtest of its id, has a fixture captured from the listener the list names, holding that answer
// and a captured role publish request. With capturedAnswersDirVariable set it judges the
// directory that names instead; capture.sh runs the subtest of one id over a directory that holds
// that fixture alone.
func TestEveryAnswerOfThePublishRouteHasACapturedFixture(t *testing.T) {
	t.Parallel()
	dir := capturedAnswersDir
	if judged := os.Getenv(capturedAnswersDirVariable); judged != "" {
		dir = judged
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s/README.md describes the fixtures and how capture.sh makes them", capturedAnswersDir)
		}
	})
	for _, problem := range capturedUnlistedProblems(dir) {
		t.Error(problem)
	}
	// Every id names its answer's status first, so a fixture is never filed under another status.
	for id, rule := range capturedAnswerRules {
		if status, _, _ := strings.Cut(id, "-"); status != strconv.Itoa(rule.status) {
			t.Errorf("the answer %s is listed as a %d", id, rule.status)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(capturedAnswerRules)) {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			for _, problem := range capturedFixtureProblems(dir, id) {
				t.Error(problem)
			}
		})
	}
}

// A gzipped request body that no fixture's body_gzip names is a file no answer of the list owns,
// though a fixture of its id stands beside it: here 200-holder.json, whose body is inline, beside
// a 200-holder.request.json.gz. The gzipped body 413-body.json names is owned, and is no problem.
func TestAGzippedBodyNoFixtureNamesIsUnlisted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copied := func(from, to string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(capturedAnswersDir, from))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, to), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copied("200-holder.json", "200-holder.json")
	copied("413-body.json", "413-body.json")
	copied("413-body.request.json.gz", "413-body.request.json.gz")
	copied("413-body.request.json.gz", "200-holder.request.json.gz")
	want := []string{"200-holder.request.json.gz is the request body of no fixture"}
	if got := capturedUnlistedProblems(dir); !slices.Equal(got, want) {
		t.Errorf("capturedUnlistedProblems = %q, want %q", got, want)
	}
}
