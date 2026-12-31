package notify

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/publishfixture"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const capturedAnswersDir = "testdata/publish"

const (
	capturedListener            = "1917c68c619e8ead89046ff83011df4e392d5810"
	capturedSizeListener        = "69d535656cbbd4b0138e0e5fd0f265ccd727a8bf"
	capturedReceiptListener     = "d05a4bb416e691aafc56df0016894fd367116e2a"
	capturedEpochListener       = "e4228bc5e7bbd16c7dbdedd3633f7f91f5b7acc7"
	capturedReservedKeyListener = "10d13cdd8dd93f97f7c9299f9e5ff9dc8a4f865b"
)

const capturedNamed = "\x00named"

const capturedEpoch = "\x00epoch"

const capturedMoment = "\x00moment"

type capturedAnswerRule struct {
	listener   string
	status     int
	retryAfter string
	fields     map[string]any
	errorHas   string
	reading    capturedReading
}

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
	"200-holder": {listener: capturedEpochListener, reading: readHolder,
		status: 200, fields: map[string]any{"holder": capturedNamed, "holder_state": "live", "duplicate": nil, "holder_epoch": capturedEpoch}},
	"200-duplicate": {listener: capturedEpochListener, reading: readHolder,
		status: 200, fields: map[string]any{"holder": capturedNamed, "holder_state": "live", "duplicate": true, "holder_epoch": nil}},
	"404-unclaimed": {listener: capturedListener, reading: readNoHolder,
		status: 404, fields: map[string]any{"reason": "unclaimed"}},
	"404-lapsed-unresponsive": {listener: capturedEpochListener, reading: readUnresponsive,
		status: 404, fields: map[string]any{"reason": "holder_lapsed", "holder_state": "unresponsive", "holder": capturedNamed, "holder_epoch": capturedEpoch, "claimed_at": capturedMoment}},
	"404-lapsed-gone": {listener: capturedEpochListener, reading: readNoHolder,
		status: 404, fields: map[string]any{"reason": "holder_lapsed", "holder_state": "gone", "holder": capturedNamed, "holder_epoch": capturedEpoch, "claimed_at": capturedMoment}},
	"403-capability": {listener: capturedListener, reading: readRefusedByHolder,
		status: 403, fields: map[string]any{"reason": "capability", "holder": capturedNamed}},
	"403-publish-denied": {listener: capturedListener, reading: readPublishDenied,
		status: 403, errorHas: listenerwire.PublishDeniedPrefix},
	"403-reserved-key": {listener: capturedReservedKeyListener, reading: readRetried,
		status: 403, fields: map[string]any{"reason": nil, "code": nil},
		errorHas: "only the Legion daemon's own broker token may publish under"},
	"413-forward-too-large": {listener: capturedSizeListener, reading: readMessageRefused,
		status: 413, errorHas: "bytes, its headers included, against the server's max payload of"},
	"413-forward-relay-room": {listener: capturedSizeListener, reading: readMessageRefused,
		status: 413, errorHas: "bytes, which reaches a session in a relay frame of"},
	"500-claim-unreadable": {listener: capturedListener, reading: readRetried,
		status: 500, errorHas: "malformed role claim"},
	// The listener wrote no code for these two causes when the fixtures were captured. It now writes
	// bus_unanswered and stored_copy_unread, so a recapture records those and these rows move with it.
	// The reading is the same either way: the daemon reads the status, not the code.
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

type capturedFixtures struct {
	dir      string
	listener string
}

func capturedFixtureProblems(fixtures capturedFixtures, id string) []string {
	if _, err := os.Stat(filepath.Join(fixtures.dir, id+".json")); errors.Is(err, fs.ErrNotExist) {
		return []string{fmt.Sprintf("%s has no captured fixture (%s.json)", id, id)}
	}
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, id+": "+fmt.Sprintf(format, args...))
	}
	fixture, body, err := publishfixture.Read(fixtures.dir, id)
	if err != nil {
		fail("%v", err)
		return problems
	}
	rule := capturedAnswerRules[id]
	listener := cmp.Or(fixtures.listener, rule.listener)
	if fixture.Answer != id {
		fail("names the answer %q", fixture.Answer)
	}
	if fixture.Listener != listener {
		fail("was captured from the listener at %q, not at %s", fixture.Listener, listener)
	}
	if !capturedCommit.MatchString(fixture.Base) || !strings.HasPrefix(fixture.Command, "capture.sh "+listener) || fixture.Run == "" {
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
		case want == capturedEpoch:
			if epoch, ok := got.(float64); !ok || epoch < 1 || epoch != math.Trunc(epoch) {
				fail("answered %s %v, where the answer names a holder epoch", member, got)
			}
		case want == capturedMoment:
			if moment, ok := got.(float64); !ok || moment < 1 || moment != math.Trunc(moment) {
				fail("answered %s %v, where the answer names a moment in milliseconds", member, got)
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

func TestTheSizeAnswerFixturesCannotStandInForEachOther(t *testing.T) {
	t.Parallel()
	ids := []string{"413-forward-too-large", "413-forward-relay-room"}
	for i, id := range ids {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			fixture, body, err := publishfixture.Read(capturedAnswersDir, id)
			if err != nil {
				t.Fatal(err)
			}
			other, _, err := publishfixture.Read(capturedAnswersDir, ids[1-i])
			if err != nil {
				t.Fatal(err)
			}
			fixture.Response = other.Response
			dir := t.TempDir()
			if err := publishfixture.Write(dir, fixture, body); err != nil {
				t.Fatal(err)
			}
			want := capturedAnswerRules[id].errorHas
			problems := capturedFixtureProblems(capturedFixtures{dir: dir}, id)
			if !slices.ContainsFunc(problems, func(problem string) bool {
				return strings.Contains(problem, "which does not hold") && strings.Contains(problem, want)
			}) {
				t.Errorf("%s accepted %s's size diagnostic: %q", id, other.Answer, problems)
			}
		})
	}
}
