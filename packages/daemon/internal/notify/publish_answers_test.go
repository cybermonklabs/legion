package notify

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
)

// capturedAnswersDir holds the answers of the listener's publish route to a role publish request,
// one <id>.json each (testdata/publish/README.md says the layout and how each fixture was captured
// from a live listener).
const capturedAnswersDir = "testdata/publish"

// capturedAnswersDirVariable names a directory of fixtures that
// TestEveryAnswerOfThePublishRouteHasACapturedFixture judges in place of capturedAnswersDir, read
// only when it is set, with capturedListenerRevisionVariable beside it. capture.sh sets both to
// judge each fixture it writes by capturedAnswerRules, so the rules of an answer have one copy,
// this one; judgedFixtures says which values the test takes.
const capturedAnswersDirVariable = "LEGION_TEST_PUBLISH_FIXTURES"

// capturedListenerRevisionVariable names the commit of the listener every fixture of the
// directory capturedAnswersDirVariable names was captured from: capture.sh sets it to the listener
// commit it was given. The test reads it only with that directory, and refuses it without one, so
// it never changes the listener a fixture of capturedAnswersDir is held to.
const capturedListenerRevisionVariable = "LEGION_TEST_PUBLISH_LISTENER_REVISION"

// The listeners the answers were captured from: the confirming listener at capturedListener;
// the physical and relay-room size refusals at capturedSizeListener; and the receipt_timeout of
// the older listener at capturedReceiptListener, which waited for its holder's receipt and which
// Publish still reads (the 504 with ReasonReceiptTimeout), and the two 200s and the two
// lapsed-holder 404s of the listener at capturedEpochListener, which answers a role publish's first
// 200 with the forward it stored, that forward's holder epoch (holder_epoch) included, and a
// lapsed holder's 404 with the epoch of the claim it names and the moment of the grant that wrote
// that claim (claimed_at).
const (
	capturedListener        = "1917c68c619e8ead89046ff83011df4e392d5810"
	capturedSizeListener    = "69d535656cbbd4b0138e0e5fd0f265ccd727a8bf"
	capturedReceiptListener = "d05a4bb416e691aafc56df0016894fd367116e2a"
	capturedEpochListener   = "e4228bc5e7bbd16c7dbdedd3633f7f91f5b7acc7"
)

// capturedNamed is the value of a body member that holds some non-empty string, the session a
// holder's answer names.
const capturedNamed = "\x00named"

// capturedEpoch is the value of a body member that holds a holder epoch: a positive whole number,
// the epoch of the role claim the answer names.
const capturedEpoch = "\x00epoch"

// capturedMoment is the value of a body member that holds a moment in milliseconds since
// 1970-01-01T00:00:00Z: a positive whole number, the grant moment of the role claim the answer
// names (claimed_at).
const capturedMoment = "\x00moment"

// capturedAnswerRule is an answer of the route: the listener it was captured from; how it is told
// from every other answer the route gives, by its status, its Retry-After ("" for none), the
// members of its JSON body that name it (a nil value asks that the member be absent,
// capturedNamed that it hold some session, capturedEpoch that it hold a holder epoch,
// capturedMoment that it hold a moment in milliseconds), and the
// words its error holds; and how Publish reads it.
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
// tested against an answer a listener wrote (packages/envoy/cmd/listener: apiauth.go's apiAuth and
// refuseIdentityToken, starting_gate.go's refuse, body_limit.go's readAPIBody, api.go's
// publishHandler and writeBusUnavailable, confirmed.go's roleSend, role_holder.go's
// writeRoleHolderError and writeRoleClaimUnreadable). Each rule pins its answering listener,
// including the older 504 receipt_timeout. A change of the route's answers to this request is a
// change of this list and of its fixtures.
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
	"200-holder": {listener: capturedEpochListener, reading: readHolder,
		status: 200, fields: map[string]any{"holder": capturedNamed, "holder_state": "live", "duplicate": nil, "holder_epoch": capturedEpoch}},
	// The repeat names no session, as every request here does, so it may not read the stored
	// forward and is answered with the envelope it built itself (the listener's
	// requestSender.answer), which no stream stored and which carries no holder_epoch.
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
	"413-forward-too-large": {listener: capturedSizeListener, reading: readMessageRefused,
		status: 413, errorHas: "bytes, its headers included, against the server's max payload of"},
	"413-forward-relay-room": {listener: capturedSizeListener, reading: readMessageRefused,
		status: 413, errorHas: "bytes, which reaches a session in a relay frame of"},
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

// capturedFixtures is the fixtures a run judges: dir, the directory that holds them, and listener,
// the commit every fixture there must name as its listener and in its command. listener is empty
// for capturedAnswersDir, whose fixtures are each held to the listener its rule pins
// (capturedAnswerRules), and is the commit capture.sh was given for a directory capture.sh wrote.
// judgedFixtures makes it.
type capturedFixtures struct {
	dir      string
	listener string
}

// judgedFixtures is the fixtures TestEveryAnswerOfThePublishRouteHasACapturedFixture judges, by
// the values of capturedAnswersDirVariable (dir) and capturedListenerRevisionVariable (revision):
// with neither, capturedAnswersDir, each fixture held to the listener its rule pins; with both,
// dir, every fixture held to revision, which must be a full commit. It refuses either alone: a
// revision is never the listener of the committed fixtures, and a directory of captures is never
// judged without the listener commit it was captured from.
func judgedFixtures(dir, revision string) (capturedFixtures, error) {
	switch {
	case dir == "" && revision == "":
		return capturedFixtures{dir: capturedAnswersDir}, nil
	case dir == "":
		return capturedFixtures{}, fmt.Errorf("%s names the listener %q, but %s names no directory: the fixtures of %s are each held to the listener its rule pins, which no revision changes",
			capturedListenerRevisionVariable, revision, capturedAnswersDirVariable, capturedAnswersDir)
	case !capturedCommit.MatchString(revision):
		return capturedFixtures{}, fmt.Errorf("%s names the directory %s, but %s names %q, not the full commit of the listener its fixtures were captured from",
			capturedAnswersDirVariable, dir, capturedListenerRevisionVariable, revision)
	}
	return capturedFixtures{dir: dir, listener: revision}, nil
}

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

// capturedFixtureProblems is every way the fixture of id in fixtures.dir is missing, or is not that
// answer to a role publish request, or does not say where it came from: a capture of the listener
// fixtures holds it to, or of the one its rule pins where fixtures names none.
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
// and a captured role publish request. With capturedAnswersDirVariable and
// capturedListenerRevisionVariable set it judges the directory the first names instead, each
// fixture held to the listener commit the second names (judgedFixtures); capture.sh runs the
// subtest of one id over a directory that holds that fixture alone.
func TestEveryAnswerOfThePublishRouteHasACapturedFixture(t *testing.T) {
	t.Parallel()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s/README.md describes the fixtures and how capture.sh makes them", capturedAnswersDir)
		}
	})
	fixtures, err := judgedFixtures(os.Getenv(capturedAnswersDirVariable), os.Getenv(capturedListenerRevisionVariable))
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range capturedUnlistedProblems(fixtures.dir) {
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
			for _, problem := range capturedFixtureProblems(fixtures, id) {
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

// Both size refusals have status 413 and name max_payload, but a physical refusal is not evidence
// of a forward that fits physically and exceeds only the relay room. Each rule must reject the
// other listener-written response, with its Content-Length and body kept together.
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

// capturedLaterListener stands for the listener commit of a capture made after the committed
// fixtures were: a full commit that no pin names.
const capturedLaterListener = "0123456789abcdef0123456789abcdef01234567"

// capturedRewritten writes the committed fixture of id, as change leaves it, with the bytes of its
// captured request body, into a directory of the test's own, and returns the directory and the
// fixture as written.
func capturedRewritten(t *testing.T, id string, change func(*publishfixture.Fixture)) (string, publishfixture.Fixture) {
	t.Helper()
	fixture, body, err := publishfixture.Read(capturedAnswersDir, id)
	if err != nil {
		t.Fatalf("read the fixture %s: %v", id, err)
	}
	change(&fixture)
	dir := t.TempDir()
	if err := publishfixture.Write(dir, fixture, body); err != nil {
		t.Fatalf("write the fixture %s: %v", id, err)
	}
	return dir, fixture
}

// The committed fixtures stay held to the listener each one's rule pins, whatever revision a run
// names. A revision named without a directory of captures is refused, not read as their listener.
// Judged as the committed fixtures are, a copy of 200-holder or of 504-receipt-timeout that names
// another commit, a later capture's or another answer's pin, as its listener or in its command
// is refused for that alone. The control: each copy as it was captured, of its own pin, passes.
func TestThePinnedFixturesRefuseAnotherListenerRevision(t *testing.T) {
	t.Parallel()
	if fixtures, err := judgedFixtures("", capturedLaterListener); err == nil {
		t.Errorf("judgedFixtures with the revision %s and no directory = %+v, want it refused", capturedLaterListener, fixtures)
	}
	pinned, err := judgedFixtures("", "")
	if err != nil {
		t.Fatal(err)
	}
	// judged is the problems of the committed fixture of id, as change leaves it, judged as the
	// committed fixtures are, and the fixture as written.
	judged := func(t *testing.T, id string, change func(*publishfixture.Fixture)) ([]string, publishfixture.Fixture) {
		t.Helper()
		dir, written := capturedRewritten(t, id, change)
		committed := pinned
		committed.dir = dir
		return capturedFixtureProblems(committed, id), written
	}
	for _, id := range []string{"200-holder", "504-receipt-timeout"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			pin := capturedAnswerRules[id].listener
			if got, _ := judged(t, id, func(*publishfixture.Fixture) {}); len(got) != 0 {
				t.Errorf("the fixture as captured, of %s: problems %q, want none", pin, got)
			}
			for _, other := range []string{capturedLaterListener, capturedListener, capturedSizeListener, capturedReceiptListener} {
				if other == pin {
					continue
				}
				got, _ := judged(t, id, func(fixture *publishfixture.Fixture) { fixture.Listener = other })
				want := []string{fmt.Sprintf("%s: was captured from the listener at %q, not at %s", id, other, pin)}
				if !slices.Equal(got, want) {
					t.Errorf("the listener %s: problems %q, want %q", other, got, want)
				}
				got, written := judged(t, id, func(fixture *publishfixture.Fixture) { fixture.Command = "capture.sh " + other })
				want = []string{fmt.Sprintf("%s: names no capture that made it: base %q, command %q, run %q", id, written.Base, written.Command, written.Run)}
				if !slices.Equal(got, want) {
					t.Errorf("the command %q: problems %q, want %q", written.Command, got, want)
				}
			}
		})
	}
}

// A directory of captures is held to the listener revision named beside it, as capture.sh names
// the commit it was given. A capture of that revision passes every rule of its answer. One that
// names another commit as its listener or in its command is refused for that, the committed
// capture of capturedListener among them, and one of that revision whose answer is not the one its
// rules hold is refused as a committed fixture would be. A directory named with no revision, or
// with one that is no full lowercase commit, is refused.
func TestACaptureIsHeldToItsExpectedListenerRevision(t *testing.T) {
	t.Parallel()
	for _, revision := range []string{"", capturedLaterListener[:12], strings.ToUpper(capturedLaterListener)} {
		if fixtures, err := judgedFixtures("captures", revision); err == nil {
			t.Errorf("judgedFixtures with a directory and the revision %q = %+v, want it refused", revision, fixtures)
		}
	}
	const id = "200-holder"
	ofRevision := func(fixture *publishfixture.Fixture) {
		fixture.Listener, fixture.Command = capturedLaterListener, "capture.sh "+capturedLaterListener
	}
	ofAnotherListener := func(fixture *publishfixture.Fixture) {
		ofRevision(fixture)
		fixture.Listener = capturedListener
	}
	ofAnotherCommand := func(fixture *publishfixture.Fixture) {
		ofRevision(fixture)
		fixture.Command = "capture.sh " + capturedListener
	}
	ofAnotherAnswer := func(fixture *publishfixture.Fixture) {
		ofRevision(fixture)
		fixture.Response.Status = 500
	}
	asCommitted := func(*publishfixture.Fixture) {}
	// A problem is one that capturedFixtureProblems names of the fixture as written, held to the
	// revision.
	type problem func(publishfixture.Fixture) string
	wrongListener := func(written publishfixture.Fixture) string {
		return fmt.Sprintf("%s: was captured from the listener at %q, not at %s", id, written.Listener, capturedLaterListener)
	}
	wrongCommand := func(written publishfixture.Fixture) string {
		return fmt.Sprintf("%s: names no capture that made it: base %q, command %q, run %q", id, written.Base, written.Command, written.Run)
	}
	wrongAnswer := func(written publishfixture.Fixture) string {
		return fmt.Sprintf("%s: answered %d, not 200: %s", id, written.Response.Status, written.Response.Body)
	}
	for _, row := range []struct {
		name   string
		change func(*publishfixture.Fixture)
		want   []problem
	}{
		{"of the revision", ofRevision, nil},
		{"of another listener", ofAnotherListener, []problem{wrongListener}},
		{"of another command", ofAnotherCommand, []problem{wrongCommand}},
		{"as committed", asCommitted, []problem{wrongListener, wrongCommand}},
		{"of the revision with another answer", ofAnotherAnswer, []problem{wrongAnswer}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir, written := capturedRewritten(t, id, row.change)
			fixtures, err := judgedFixtures(dir, capturedLaterListener)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, wrong := range row.want {
				want = append(want, wrong(written))
			}
			if got := capturedFixtureProblems(fixtures, id); !slices.Equal(got, want) {
				t.Errorf("capturedFixtureProblems = %q, want %q", got, want)
			}
		})
	}
}
