// packages/envoy/internal/cipher/approvalload/classify_test.go
// Each wait for a person is put in its repeat class. The rows are built from real grant-log
// entries (testdata/README.md): each line is a copy of a scrubbed production entry or of a line
// the dev broker wrote, with the row's own ids, names, deciders, lifetimes, scope and timestamps
// set on it. Those timestamps are the test's, never production observations.
package approvalload

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// fixtures are the real entries the rows copy, each picked by its shape from testdata.
type fixtures struct {
	waitCreated, automaticCreated, deniedCreated, twoNameCreated   map[string]any
	granted, denied, cancelled                                     map[string]any
	revokedBySession, revokedByBroker, revokedByLauncher, released map[string]any
	newCreated, newExpired                                         map[string]any
}

// readEntries reads a testdata file of log entries.
func readEntries(t *testing.T, name string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return entries
}

// pick is the one entry of entries whose jsonPayload has every member want names, with that value.
func pick(t *testing.T, entries []map[string]any, want map[string]any) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, e := range entries {
		payload := e["jsonPayload"].(map[string]any)
		if !slices.ContainsFunc(slices.Collect(maps.Keys(want)), func(k string) bool { return !reflect.DeepEqual(payload[k], want[k]) }) {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		t.Fatalf("testdata holds %d entries of %v, want one", len(found), want)
	}
	return found[0]
}

// secretCount is how many secrets a payload names, for pick.
func secretCount(e map[string]any) int {
	secrets, _ := e["jsonPayload"].(map[string]any)["secrets"].([]any)
	return len(secrets)
}

func loadFixtures(t *testing.T) fixtures {
	t.Helper()
	week := readEntries(t, "week-entries.json")
	fresh := readEntries(t, "new-created-and-expired.json")
	f := fixtures{
		automaticCreated:  pick(t, week, map[string]any{"kind": "request.created", "state": "granted"}),
		deniedCreated:     pick(t, week, map[string]any{"kind": "request.created", "state": "denied"}),
		granted:           pick(t, week, map[string]any{"kind": "request.granted", "lifetime_seconds": 900.0, "claimed_service": "box"}),
		denied:            pick(t, week, map[string]any{"kind": "request.denied"}),
		cancelled:         pick(t, week, map[string]any{"kind": "request.cancelled"}),
		revokedByBroker:   pick(t, week, map[string]any{"kind": "grant.revoked", "actor": "broker:release-recheck"}),
		revokedByLauncher: pick(t, week, map[string]any{"kind": "grant.revoked", "person": "ada@example.com"}),
		released:          pick(t, week, map[string]any{"message": "broker: released a grant"}),
		newCreated:        pick(t, fresh, map[string]any{"kind": "request.created"}),
		newExpired:        pick(t, fresh, map[string]any{"kind": "request.expired"}),
	}
	for _, e := range week {
		payload := e["jsonPayload"].(map[string]any)
		switch {
		case payload["kind"] == "request.created" && payload["state"] == "pending" && secretCount(e) == 1:
			f.waitCreated = e
		case payload["kind"] == "request.created" && payload["state"] == "pending" && secretCount(e) == 2:
			f.twoNameCreated = e
		case payload["kind"] == "grant.revoked" && payload["actor"] == "session:"+payload["enrollment_id"].(string):
			f.revokedBySession = e
		}
	}
	if f.waitCreated == nil || f.twoNameCreated == nil || f.revokedBySession == nil {
		t.Fatal("testdata/week-entries.json lacks a one-name wait, a two-name wait or a session's own revoke")
	}
	return f
}

// clone is a deep copy of an entry.
func clone(t *testing.T, e map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var copied map[string]any
	if err := json.Unmarshal(data, &copied); err != nil {
		t.Fatal(err)
	}
	return copied
}

// rawText is members as a grant-log line's raw, the JSON text store.LogGrantEvent writes.
func rawText(t *testing.T, members map[string]any) string {
	t.Helper()
	data, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// absent leaves a raw member out, as a legacy line does.
type absent struct{}

// scope is a new-format request's scope: its target and GitHub narrowing as its request.created
// raw writes them, either one absent{} to leave it out, and its pending deadline.
type scope struct {
	target, narrowing any
	deadline          time.Time
}

// none is a scope of no target and no narrowing, with a deadline twelve hours after at, the
// broker's PendingTTL.
func none(at time.Time) scope {
	return scope{target: "", narrowing: nil, deadline: at.Add(12 * time.Hour)}
}

// scene builds one row's entries from the fixtures, in the order its calls make them.
type scene struct {
	t       *testing.T
	f       fixtures
	entries []map[string]any
}

// add appends a copy of template as an entry at at, with each of set's members set on its payload
// and each member set gives nil left out.
func (s *scene) add(template map[string]any, at time.Time, set map[string]any) {
	s.t.Helper()
	e := clone(s.t, template)
	e["timestamp"] = at.Format(time.RFC3339Nano)
	payload := e["jsonPayload"].(map[string]any)
	payload["time"] = e["timestamp"]
	for member, value := range set {
		if value == nil {
			delete(payload, member)
			continue
		}
		payload[member] = value
	}
	s.entries = append(s.entries, e)
}

func secretsOf(decision string, names []string) []any {
	secrets := make([]any, len(names))
	for i, name := range names {
		secrets[i] = map[string]any{"name": name, "decision": decision}
	}
	return secrets
}

func namesOf(names []string) []any {
	out := make([]any, len(names))
	for i, name := range names {
		out[i] = name
	}
	return out
}

// created appends a legacy request.created line of template: request id, enrollment enr, the
// lifetime asked (0 leaves it out, a grant until the session ends), and names, each decided
// decision.
func (s *scene) created(template map[string]any, id, enr string, at time.Time, lifetime int, decision, state string, names ...string) {
	s.t.Helper()
	set := map[string]any{
		"request_id": id, "enrollment_id": enr, "actor": "session:" + enr, "state": state,
		"secrets": secretsOf(decision, names),
		"raw":     rawText(s.t, map[string]any{"person": "ada@example.com", "secrets": namesOf(names), "state": state}),
	}
	if lifetime > 0 {
		set["lifetime_seconds"] = lifetime
	}
	s.add(template, at, set)
	if lifetime == 0 {
		delete(s.entries[len(s.entries)-1]["jsonPayload"].(map[string]any), "lifetime_seconds")
	}
}

// wait is a legacy request.created line that waits for a person: approval on each name.
func (s *scene) wait(id, enr string, at time.Time, lifetime int, names ...string) {
	s.t.Helper()
	template := s.f.waitCreated
	if len(names) == 2 {
		template = s.f.twoNameCreated
	}
	s.created(template, id, enr, at, lifetime, "approval", "pending", names...)
}

// newWait is a request.created line that records its scope, as the broker writes it, pending for
// a person, with sc's scope.
func (s *scene) newWait(id, enr string, at time.Time, lifetime int, sc scope, names ...string) {
	s.t.Helper()
	raw := map[string]any{
		"secrets": namesOf(names), "service": "legion-daemon", "state": "pending",
		"pending_expires_at": sc.deadline.UTC().Format(time.RFC3339Nano),
		"target":             sc.target, "github_narrowing": sc.narrowing,
	}
	for member, value := range raw {
		if value == (absent{}) {
			delete(raw, member)
		}
	}
	s.add(s.f.newCreated, at, map[string]any{
		"request_id": id, "enrollment_id": enr, "actor": "session:" + enr, "lifetime_seconds": lifetime,
		"secrets": secretsOf("approval", names), "raw": rawText(s.t, raw),
	})
}

// granted is a request.granted line for request id: decidedBy, and the lifetime its grant got.
// A person decides as human:<login>; any other decider is its own actor.
func (s *scene) granted(id, enr string, at time.Time, decidedBy string, lifetime int) {
	s.t.Helper()
	actor := decidedBy
	if personDecider(decidedBy) {
		actor = "human:" + decidedBy
	}
	s.add(s.f.granted, at, map[string]any{"request_id": id, "enrollment_id": enr, "decided_by": decidedBy, "actor": actor, "lifetime_seconds": lifetime})
}

// deniedBy is a request.denied line for request id, decided as granted says.
func (s *scene) deniedBy(id, enr string, at time.Time, decidedBy string) {
	s.t.Helper()
	actor := decidedBy
	if personDecider(decidedBy) {
		actor = "human:" + decidedBy
	}
	s.add(s.f.denied, at, map[string]any{"request_id": id, "enrollment_id": enr, "decided_by": decidedBy, "actor": actor})
}

func (s *scene) cancelled(id, enr string, at time.Time) {
	s.t.Helper()
	s.add(s.f.cancelled, at, map[string]any{"request_id": id, "enrollment_id": enr, "actor": "session:" + enr, "decided_by": "session:" + enr})
}

func (s *scene) expired(id, enr string, at time.Time) {
	s.t.Helper()
	s.add(s.f.newExpired, at, map[string]any{"request_id": id, "enrollment_id": enr})
}

// revoked is a grant.revoked line of template for request id's grant, held by enr: the session's
// own (actor session:<enr>), or the broker's or a launcher's as the template's actor says.
func (s *scene) revoked(template map[string]any, id, enr string, at time.Time) {
	s.t.Helper()
	set := map[string]any{"request_id": id, "enrollment_id": enr}
	if template["jsonPayload"].(map[string]any)["actor"] == "session:"+template["jsonPayload"].(map[string]any)["enrollment_id"].(string) {
		set["actor"] = "session:" + enr
	}
	s.add(template, at, set)
}

// judged is a request.judged line for the judge's verdict on request id, as a broker before the
// per-key decisions logged one (derived: no capture holds a judge's line, so the line is the
// captured request.granted shape with the judge's actor and its verdict and no other members).
func (s *scene) judged(id, enr string, at time.Time, verdict string) {
	s.t.Helper()
	s.add(s.f.granted, at, map[string]any{
		"kind": "request.judged", "request_id": id, "enrollment_id": enr, "actor": record.JudgeActor("claude-opus-5"),
		"raw":        rawText(s.t, map[string]any{"verdict": verdict, "applied": verdict == "granted"}),
		"decided_by": nil, "state": nil, "approver": nil, "lifetime_seconds": nil, "reason": nil, "grant_id": nil,
	})
}

// The row's ids and its base time, a Wednesday of the period the rows count.
const (
	enrollment      = "00000000-0000-4000-8000-0000000000e1"
	otherEnrollment = "00000000-0000-4000-8000-0000000000e2"
	key             = "EXAMPLE_KEY_B"
	ada             = "ada@example.com"
	l, w, x         = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b", "00000000-0000-4000-8000-00000000000c"
)

var t0 = time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

func after(d time.Duration) time.Time { return t0.Add(d) }

// tallies is a row's expected class rows, by class; a class it does not name is zero.
type tallies map[Class]Tally

// TestEachWaitIsPutInItsClass counts one scene for each row, and the whole report must be the
// row's: every class's waits and person decisions, the part of each that is scope-unverified, the
// totals, the waits without recorded scope, the names and the unclassified waits. A legacy row's
// every wait is scope-unverified; a new-format row's none, unless the row says otherwise.
//
// The named reverts: take the class from any live grant of the key and
// an_older_live_grant_covers_while_the_latest_requests_grant_does_not lands in the covering class;
// take only pending requests as earlier requests and after_a_denial_by_the_policy_at_creation is a
// first ask; treat an explicit empty target as legacy and
// an_explicit_empty_target_and_null_narrowing_is_not_legacy fails; remove the unanswered-expiry
// branch and the request.expired and deadline-only rows fail; count a broker: actor as a person and
// the broker:policy and broker:signin-off rows' person totals rise; take no grant from a
// request.created line the policy granted, and the two rows of a grant the policy made at creation
// report their waits unclassified.
func TestEachWaitIsPutInItsClass(t *testing.T) {
	t.Parallel()
	f := loadFixtures(t)
	for _, row := range []struct {
		name    string
		from    string
		to      string
		scene   func(s *scene)
		reverse bool
		classes tallies
		// unverified is the scope-unverified part of classes where it is neither all of them
		// (legacy) nor none (newFormat).
		unverified tallies
		newFormat  bool
		total      Tally
		// names is the report's waits and person decisions by name, for a row whose waits are not
		// all of key's: a row that names none has every wait under key, so key holds its total.
		names        map[string]Tally
		unclassified []UnclassifiedWait
	}{
		{
			name: "first_ask",
			scene: func(s *scene) {
				s.wait(w, enrollment, t0, 900, key)
				s.add(s.f.released, after(30*time.Second), nil)
				s.granted(w, enrollment, after(time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 1}}, total: Tally{1, 1},
		},
		{
			name: "after_expiry_of_a_granted_credential",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.granted(l, enrollment, after(time.Minute), ada, 900)
				s.wait(w, enrollment, after(20*time.Minute), 900, key)
				s.granted(w, enrollment, after(21*time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 1}, AfterExpiry: {1, 1}}, total: Tally{2, 2},
		},
		{
			name: "after_expiry_of_an_undecided_request_with_a_request_expired_line",
			scene: func(s *scene) {
				s.newWait(l, enrollment, t0, 900, none(t0), "DEMO_API_KEY")
				s.expired(l, enrollment, after(5*time.Minute))
				s.newWait(w, enrollment, after(6*time.Minute), 900, none(after(6*time.Minute)), "DEMO_API_KEY")
			},
			newFormat: true, classes: tallies{FirstAsk: {1, 0}, AfterExpiry: {1, 0}}, total: Tally{2, 0},
			names: map[string]Tally{"DEMO_API_KEY": {2, 0}},
		},
		{
			// Derived timing: the captured creation shape, its expiry event left out, and the
			// wait placed after the deadline its line names.
			name: "after_expiry_of_an_undecided_request_by_its_deadline_alone",
			scene: func(s *scene) {
				s.newWait(l, enrollment, t0, 900, scope{target: "", narrowing: nil, deadline: after(10 * time.Minute)}, "DEMO_API_KEY")
				s.newWait(w, enrollment, after(11*time.Minute), 900, none(after(11*time.Minute)), "DEMO_API_KEY")
			},
			newFormat: true, classes: tallies{FirstAsk: {1, 0}, AfterExpiry: {1, 0}}, total: Tally{2, 0},
			names: map[string]Tally{"DEMO_API_KEY": {2, 0}},
		},
		{
			name: "a_legacy_undecided_request_with_neither_is_unclassified_by_id",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.wait(w, enrollment, after(30*time.Minute), 900, key)
			},
			classes: tallies{FirstAsk: {1, 0}, Unclassified: {1, 0}}, total: Tally{2, 0},
			unclassified: []UnclassifiedWait{{Wait: w, Latest: l, Missing: "no request.expired line and no pending_expires_at"}},
		},
		{
			name: "after_the_sessions_own_revoke",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 3600, key)
				s.granted(l, enrollment, after(time.Minute), ada, 3600)
				s.revoked(s.f.revokedBySession, l, enrollment, after(10*time.Minute))
				s.wait(w, enrollment, after(20*time.Minute), 3600, key)
			},
			classes: tallies{FirstAsk: {1, 1}, AfterOwnRevoke: {1, 0}}, total: Tally{2, 1},
		},
		{
			name: "after_another_end_by_the_broker",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 3600, key)
				s.granted(l, enrollment, after(time.Minute), ada, 3600)
				s.revoked(s.f.revokedByBroker, l, enrollment, after(10*time.Minute))
				s.wait(w, enrollment, after(20*time.Minute), 3600, key)
			},
			classes: tallies{FirstAsk: {1, 1}, AfterAnotherEnd: {1, 0}}, total: Tally{2, 1},
		},
		{
			name: "after_another_end_by_a_launcher",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 3600, key)
				s.granted(l, enrollment, after(time.Minute), ada, 3600)
				s.revoked(s.f.revokedByLauncher, l, enrollment, after(10*time.Minute))
				s.wait(w, enrollment, after(20*time.Minute), 3600, key)
			},
			classes: tallies{FirstAsk: {1, 1}, AfterAnotherEnd: {1, 0}}, total: Tally{2, 1},
		},
		{
			name: "after_a_cancel",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.cancelled(l, enrollment, after(2*time.Minute))
				s.wait(w, enrollment, after(3*time.Minute), 900, key)
				s.granted(w, enrollment, after(4*time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 0}, AfterCancel: {1, 1}}, total: Tally{2, 1},
		},
		{
			name: "after_a_denial_by_a_person",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.deniedBy(l, enrollment, after(2*time.Minute), ada)
				s.wait(w, enrollment, after(3*time.Minute), 900, key)
				s.granted(w, enrollment, after(4*time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 1}, AfterDenial: {1, 1}}, total: Tally{2, 2},
		},
		{
			name: "after_a_denial_by_the_policy_at_creation",
			scene: func(s *scene) {
				s.created(s.f.deniedCreated, l, enrollment, t0, 900, "deny", "denied", key)
				s.wait(w, enrollment, after(3*time.Minute), 900, key)
				s.granted(w, enrollment, after(4*time.Minute), ada, 900)
			},
			classes: tallies{AfterDenial: {1, 1}}, total: Tally{1, 1},
		},
		{
			name: "beside_a_live_grant_that_does_not_cover",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.granted(l, enrollment, after(time.Minute), ada, 900)
				s.wait(w, enrollment, after(5*time.Minute), 900, key)
				s.granted(w, enrollment, after(6*time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 1}, BesideNotCovering: {1, 1}}, total: Tally{2, 2},
		},
		{
			name: "a_wait_asking_for_no_lifetime_beside_a_grant_that_expires_is_not_covered",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 32400, key)
				s.granted(l, enrollment, after(time.Minute), ada, 32400)
				s.wait(w, enrollment, after(5*time.Minute), 0, key)
			},
			classes: tallies{FirstAsk: {1, 1}, BesideNotCovering: {1, 0}}, total: Tally{2, 1},
		},
		{
			name: "beside_a_covering_live_grant",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 32400, key)
				s.granted(l, enrollment, after(time.Minute), ada, 32400)
				s.wait(w, enrollment, after(5*time.Minute), 900, key)
				s.granted(w, enrollment, after(6*time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 1}, BesideCovering: {1, 1}}, total: Tally{2, 2},
		},
		{
			name: "beside_a_covering_live_grant_the_policy_made_at_creation",
			scene: func(s *scene) {
				s.created(s.f.automaticCreated, l, enrollment, t0, 32400, "automatic", "granted", key)
				s.wait(w, enrollment, after(5*time.Minute), 900, key)
				s.granted(w, enrollment, after(6*time.Minute), ada, 900)
			},
			classes: tallies{BesideCovering: {1, 1}}, total: Tally{1, 1},
		},
		{
			name: "after_the_sessions_own_revoke_of_a_grant_the_policy_made_at_creation",
			scene: func(s *scene) {
				s.created(s.f.automaticCreated, l, enrollment, t0, 32400, "automatic", "granted", key)
				s.revoked(s.f.revokedBySession, l, enrollment, after(2*time.Minute))
				s.wait(w, enrollment, after(5*time.Minute), 900, key)
			},
			classes: tallies{AfterOwnRevoke: {1, 0}}, total: Tally{1, 0},
		},
		{
			name: "an_older_live_grant_covers_while_the_latest_requests_grant_does_not",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 32400, key)
				s.granted(l, enrollment, after(time.Minute), ada, 32400)
				s.wait(x, enrollment, after(60*time.Minute), 900, key)
				s.granted(x, enrollment, after(61*time.Minute), ada, 900)
				s.wait(w, enrollment, after(70*time.Minute), 900, key)
			},
			classes: tallies{FirstAsk: {1, 1}, BesideCovering: {1, 1}, BesideNotCovering: {1, 0}}, total: Tally{3, 2},
		},
		{
			name: "a_judge_held_wait_whose_judge_verdict_is_no_person_decision",
			scene: func(s *scene) {
				s.wait(w, enrollment, t0, 600, key)
				s.judged(w, enrollment, after(time.Minute), "granted")
				s.granted(w, enrollment, after(time.Minute), record.JudgeActor("claude-opus-5"), 600)
			},
			classes: tallies{FirstAsk: {1, 0}}, total: Tally{1, 0},
		},
		{
			name: "a_judge_held_wait_with_a_person_decision",
			scene: func(s *scene) {
				s.wait(w, enrollment, t0, 600, key)
				s.judged(w, enrollment, after(time.Minute), "handed to the person")
				s.granted(w, enrollment, after(2*time.Minute), ada, 600)
			},
			classes: tallies{FirstAsk: {1, 1}}, total: Tally{1, 1},
		},
		{
			name: "a_decision_line_naming_another_enrollment_than_its_request_created_line",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.granted(l, otherEnrollment, after(time.Minute), ada, 900)
				s.wait(w, enrollment, after(20*time.Minute), 900, key)
			},
			classes: tallies{FirstAsk: {1, 1}, AfterExpiry: {1, 0}}, total: Tally{2, 1},
		},
		{
			name: "a_wait_of_two_names_counts_once_in_the_totals_and_once_under_each_name",
			scene: func(s *scene) {
				s.wait(w, enrollment, t0, 900, "EXAMPLE_KEY_E", "EXAMPLE_KEY_F")
				s.granted(w, enrollment, after(time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 1}}, total: Tally{1, 1},
			names: map[string]Tally{"EXAMPLE_KEY_E": {1, 1}, "EXAMPLE_KEY_F": {1, 1}},
		},
		{
			name: "a_row_keyed_with_a_target_and_a_narrowing",
			scene: func(s *scene) {
				narrowing := map[string]any{"owner": "acme", "repositories": []any{"widgets"}, "read_only": true}
				s.newWait(l, enrollment, t0, 900, scope{target: "acme/widgets", narrowing: narrowing, deadline: after(12 * time.Hour)}, "APP_KEY")
				s.granted(l, enrollment, after(time.Minute), ada, 900)
				s.newWait(x, enrollment, after(2*time.Minute), 900, scope{target: "acme/gadgets", narrowing: narrowing, deadline: after(12 * time.Hour)}, "APP_KEY")
				// The same narrowing, its members written in another order, is the same key.
				reordered := json.RawMessage(`{"read_only":true,"repositories":["widgets"],"owner":"acme"}`)
				s.newWait(w, enrollment, after(20*time.Minute), 900, scope{target: "acme/widgets", narrowing: reordered, deadline: after(32 * time.Hour)}, "APP_KEY")
			},
			newFormat: true, classes: tallies{FirstAsk: {2, 1}, AfterExpiry: {1, 0}}, total: Tally{3, 1},
			names: map[string]Tally{"APP_KEY": {3, 1}},
		},
		{
			name: "a_narrowing_that_differs_is_another_key",
			scene: func(s *scene) {
				s.newWait(l, enrollment, t0, 900, scope{target: "acme", narrowing: map[string]any{"owner": "acme", "repositories": nil, "read_only": false}, deadline: after(12 * time.Hour)}, "APP_KEY")
				s.granted(l, enrollment, after(time.Minute), ada, 32400)
				s.newWait(w, enrollment, after(5*time.Minute), 900, scope{target: "acme", narrowing: map[string]any{"owner": "acme", "repositories": nil, "read_only": true}, deadline: after(12 * time.Hour)}, "APP_KEY")
			},
			newFormat: true, classes: tallies{FirstAsk: {2, 1}}, total: Tally{2, 1},
			names: map[string]Tally{"APP_KEY": {2, 1}},
		},
		{
			name: "an_explicit_empty_target_and_null_narrowing_is_not_legacy",
			scene: func(s *scene) {
				s.newWait(w, enrollment, t0, 900, none(t0), "DEMO_API_KEY")
			},
			newFormat: true, classes: tallies{FirstAsk: {1, 0}}, total: Tally{1, 0},
			names: map[string]Tally{"DEMO_API_KEY": {1, 0}},
		},
		{
			name: "a_line_lacking_one_scope_member_is_legacy",
			scene: func(s *scene) {
				s.newWait(l, enrollment, t0, 32400, scope{target: "", narrowing: absent{}, deadline: after(12 * time.Hour)}, "DEMO_API_KEY")
				s.granted(l, enrollment, after(time.Minute), ada, 32400)
				s.newWait(w, enrollment, after(5*time.Minute), 900, scope{target: absent{}, narrowing: nil, deadline: after(12 * time.Hour)}, "DEMO_API_KEY")
			},
			classes: tallies{FirstAsk: {1, 1}, BesideCovering: {1, 0}}, total: Tally{2, 1},
			names: map[string]Tally{"DEMO_API_KEY": {2, 1}},
		},
		{
			name: "a_legacy_request_and_a_complete_one_are_never_one_key",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 32400, "DEMO_API_KEY")
				s.granted(l, enrollment, after(time.Minute), ada, 32400)
				s.newWait(w, enrollment, after(5*time.Minute), 900, none(after(5*time.Minute)), "DEMO_API_KEY")
			},
			classes: tallies{FirstAsk: {2, 1}}, total: Tally{2, 1},
			unverified: tallies{FirstAsk: {1, 1}},
			names:      map[string]Tally{"DEMO_API_KEY": {2, 1}},
		},
		{
			name: "unordered_input",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 3600, key)
				s.granted(l, enrollment, after(time.Minute), ada, 3600)
				s.revoked(s.f.revokedBySession, l, enrollment, after(10*time.Minute))
				s.wait(w, enrollment, after(20*time.Minute), 3600, key)
				s.granted(w, enrollment, after(21*time.Minute), ada, 3600)
			},
			reverse: true,
			classes: tallies{FirstAsk: {1, 1}, AfterOwnRevoke: {1, 1}}, total: Tally{2, 2},
		},
		{
			name: "the_last_UTC_days_boundary",
			from: "2026-11-25", to: "2026-11-25",
			scene: func(s *scene) {
				// The day before the period: its grant would cover the wait, but L is in the
				// period or there is none.
				s.wait(l, enrollment, time.Date(2026, 11, 24, 23, 59, 59, 999999999, time.UTC), 32400, key)
				s.granted(l, enrollment, time.Date(2026, 11, 24, 23, 59, 59, 999999999, time.UTC), ada, 32400)
				s.wait(w, enrollment, time.Date(2026, 11, 25, 23, 59, 59, 999999999, time.UTC), 900, key)
				// The first instant after the period: neither the decision nor the wait is read.
				s.granted(w, enrollment, time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC), ada, 900)
				s.wait(x, otherEnrollment, time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC), 900, key)
			},
			classes: tallies{FirstAsk: {1, 0}}, total: Tally{1, 0},
		},
		{
			name: "a_denial_by_the_policy_under_an_approval_is_no_person_decision",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.deniedBy(l, enrollment, after(2*time.Minute), requests.PolicyDeniedActor)
				s.wait(w, enrollment, after(3*time.Minute), 900, key)
				s.granted(w, enrollment, after(4*time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 0}, AfterDenial: {1, 1}}, total: Tally{2, 1},
		},
		{
			name: "a_denial_by_a_broker_with_sign_in_off_is_no_person_decision",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.deniedBy(l, enrollment, after(2*time.Minute), requests.SignInOffActor)
				s.wait(w, enrollment, after(3*time.Minute), 900, key)
				s.granted(w, enrollment, after(4*time.Minute), ada, 900)
			},
			classes: tallies{FirstAsk: {1, 0}, AfterDenial: {1, 1}}, total: Tally{2, 1},
		},
		{
			name: "a_broker_prefixed_email_denial_is_history_but_no_person_decision",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.deniedBy(l, enrollment, after(2*time.Minute), "broker:policy@example.com")
				s.wait(w, enrollment, after(3*time.Minute), 900, key)
			},
			classes: tallies{FirstAsk: {1, 0}, AfterDenial: {1, 0}}, total: Tally{2, 0},
		},
		{
			name: "a_judge_prefixed_email_grant_is_history_but_no_person_decision",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 32400, key)
				s.granted(l, enrollment, after(time.Minute), "judge:model@example.com", 32400)
				s.wait(w, enrollment, after(5*time.Minute), 900, key)
			},
			classes: tallies{FirstAsk: {1, 0}, BesideCovering: {1, 0}}, total: Tally{2, 0},
		},
		{
			name: "a_session_prefixed_email_grant_is_history_but_no_person_decision",
			scene: func(s *scene) {
				s.wait(l, enrollment, t0, 900, key)
				s.granted(l, enrollment, after(time.Minute), "session:enrollment@example.com", 900)
				s.wait(w, enrollment, after(20*time.Minute), 900, key)
			},
			classes: tallies{FirstAsk: {1, 0}, AfterExpiry: {1, 0}}, total: Tally{2, 0},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := &scene{t: t, f: f}
			row.scene(s)
			if row.reverse {
				slices.Reverse(s.entries)
			}
			input, err := json.Marshal(s.entries)
			if err != nil {
				t.Fatal(err)
			}
			from, until, err := Period(cmp.Or(row.from, "2026-11-24"), cmp.Or(row.to, "2026-11-30"))
			if err != nil {
				t.Fatal(err)
			}
			got, err := Count(bytes.NewReader(input), from, until)
			if err != nil {
				t.Fatalf("Count: %v", err)
			}

			want := Report{From: from, Until: until, Total: row.total, Names: row.names, Unclassified: row.unclassified}
			unverified := row.unverified
			if unverified == nil && !row.newFormat {
				unverified = row.classes
			}
			for class, tally := range row.classes {
				want.Classes[class].All = tally
			}
			for class, tally := range unverified {
				want.Classes[class].ScopeUnverified = tally
				want.WithoutScope += tally.Waits
			}
			if want.Names == nil {
				want.Names = map[string]Tally{key: row.total}
			}
			for _, class := range Classes {
				if got.Classes[class] != want.Classes[class] {
					t.Errorf("%s: %+v; want %+v", class, got.Classes[class], want.Classes[class])
				}
			}
			if got.Total != want.Total || got.WithoutScope != want.WithoutScope || got.OutsideWaits != 0 {
				t.Errorf("total %+v, %d waits without recorded scope, %d person decisions outside the waits; want %+v, %d and 0",
					got.Total, got.WithoutScope, got.OutsideWaits, want.Total, want.WithoutScope)
			}
			if len(got.Names) != len(want.Names) || !maps.Equal(got.Names, want.Names) {
				t.Errorf("by name %v; want %v", got.Names, want.Names)
			}
			if !slices.Equal(got.Unclassified, want.Unclassified) {
				t.Errorf("unclassified %+v; want %+v", got.Unclassified, want.Unclassified)
			}
		})
	}
}

// keyDecided is a request.key-decided line for key name of per-key request id, which actor
// decided result (derived: no capture holds one, so the line is the captured request.granted
// shape with the key's actor and its row's raw and no request-wide member).
func (s *scene) keyDecided(id, enr string, at time.Time, actor, name, result string) {
	s.t.Helper()
	s.add(s.f.granted, at, map[string]any{
		"kind": "request.key-decided", "request_id": id, "enrollment_id": enr, "actor": actor,
		"raw":        rawText(s.t, map[string]any{"key": name, "result": result}),
		"decided_by": nil, "state": nil, "approver": nil, "lifetime_seconds": nil, "reason": nil, "grant_id": nil,
	})
}

// perKeyDecision is the request.granted or request.denied line, of template, of per-key request
// id, decided by decidedBy, its actor too: its approver is broker:per-key.
func (s *scene) perKeyDecision(template map[string]any, id, enr string, at time.Time, decidedBy string) {
	s.t.Helper()
	s.add(template, at, map[string]any{"request_id": id, "enrollment_id": enr, "decided_by": decidedBy, "actor": decidedBy, "approver": record.AggregateApprover})
}

// TestAPerKeyRequestCountsEachPersonsKeyDecisionOnce: a per-key request's person decisions are
// its request.key-decided lines a person wrote (actor human:<login>), one for each key that person
// approved or denied. Its request.granted line, the aggregate's (broker:aggregate), counts none,
// nor does its request.denied line (approver broker:per-key), so a person's denial, which writes
// the key's decision and the request's denial, counts once; the judge's verdict on a key
// (request.judged) and the policy's denial count none. Three per-key waits: one whose first key a
// person approves and whose second the judge grants, which the aggregate then grants; one a
// person denies; one the policy denies. A count that read no key decision counted the person's
// approval nowhere.
func TestAPerKeyRequestCountsEachPersonsKeyDecisionOnce(t *testing.T) {
	t.Parallel()
	f := loadFixtures(t)
	s := &scene{t: t, f: f}
	const second = "EXAMPLE_KEY_C"
	s.newWait(l, enrollment, t0, 600, none(t0), key, second)
	s.judged(l, enrollment, after(time.Minute), "granted")
	s.keyDecided(l, enrollment, after(2*time.Minute), record.HumanActor(ada), key, "granted")
	s.perKeyDecision(f.granted, l, enrollment, after(2*time.Minute), record.AggregateActor)
	s.newWait(w, otherEnrollment, after(3*time.Minute), 600, none(after(3*time.Minute)), key)
	s.keyDecided(w, otherEnrollment, after(4*time.Minute), record.HumanActor(ada), key, "denied")
	s.perKeyDecision(f.denied, w, otherEnrollment, after(4*time.Minute), record.HumanActor(ada))
	s.newWait(x, enrollment, after(5*time.Minute), 600, none(after(5*time.Minute)), second)
	s.perKeyDecision(f.denied, x, enrollment, after(6*time.Minute), "broker:policy")
	input, err := json.Marshal(s.entries)
	if err != nil {
		t.Fatal(err)
	}
	from, until, err := Period("2026-11-24", "2026-11-30")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Count(bytes.NewReader(input), from, until)
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	wantNames := map[string]Tally{key: {Waits: 2, PersonDecisions: 2}, second: {Waits: 2, PersonDecisions: 1}}
	if got.Total != (Tally{Waits: 3, PersonDecisions: 2}) || got.OutsideWaits != 0 || !maps.Equal(got.Names, wantNames) {
		t.Fatalf("total %+v, %d outside the waits, by name %v; want %+v, 0 and %v", got.Total, got.OutsideWaits, got.Names, Tally{Waits: 3, PersonDecisions: 2}, wantNames)
	}
}
