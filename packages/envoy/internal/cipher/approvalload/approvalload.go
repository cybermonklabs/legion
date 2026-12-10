// packages/envoy/internal/cipher/approvalload/approvalload.go

// Package approvalload counts the person decisions of a period, and the waits that asked for
// them, from the broker's grant-log lines (store.LogGrantEvent) as Cloud Logging keeps them: a
// JSON array of log entries as `gcloud logging read --format=json` writes them, each entry's
// jsonPayload one line. It reads each entry whose message is store.GrantLogMessage and no other.
// `envoy-broker approvals count` prints what Count answers.
//
// A wait is a request.created line that gives decision approval to at least one of its names: a
// request that waits for a person, or for the model judge, since a judge-held request is a wait
// too. A person decision is a request.granted or request.denied line whose decided_by is a
// person's login: the email address the broker's approval page signs a person in with
// (oidc.WorkspaceLogin), of oidc.EmailShape. The judge's verdict (judge:<model>), the broker's own
// answers (broker:policy, broker:signin-off), a session's (session:<enrollment>) and a line that
// names no decider are no person's: they stay in the request's history, which the class of a
// later wait reads, and count as no person decision. A per-key request's person decisions are its
// request.key-decided lines a person wrote (actor human:<login>), one for each key that person
// approved or denied; its own request.granted and request.denied lines (approver broker:per-key)
// count none, so the aggregate's grant (broker:aggregate) is no second decision and a person's
// denial, which writes their key's decision and the request's denial, counts once.
//
// A wait is keyed by its request.created line, which owns the enrollment, the names, the target
// and the GitHub narrowing, and to which the later lines of its request are joined by request id:
// a later line that names another enrollment (a moved session's) still counts under the key its
// request was created with. A complete key is the enrollment, the names sorted, the target
// normalized and the GitHub narrowing as its RFC 8785 form (policy.CanonicalJSON), so two
// narrowings that say the same thing are one key, a request with no target keyed by "" and one
// with no narrowing by null. A narrowing that names a member twice, which no line the broker
// writes does, is refused. A legacy line, one the broker wrote before it recorded the two, lacks
// one or both members: its request is keyed by enrollment and names alone, and a legacy key and a
// complete key are never one key. The class of a legacy wait is scope-unverified: it describes the
// lifetime coverage observed and does not say that a grant passed the target, narrowing or
// approval-chain checks. The count says how many waits had no recorded scope.
//
// Each wait is put in one of eight repeat classes by L, the latest earlier request of its key in
// the period, whatever decided L. L's grant is the one its request.granted line records, or, for a
// request the policy granted when it was created, the one its request.created line records:
//
//   - first ask: the key has no earlier request in the period.
//   - beside a covering live grant: L's grant is live at the wait and has no expiry, or expires no
//     earlier than the wait's asked lifetime from the wait. A wait that asks for no lifetime, a
//     grant until its session ends, is covered only by a grant with no expiry.
//   - beside a live grant that does not cover: L's grant is live at the wait and expires earlier.
//   - after expiry: L's grant expired before the wait, its expiry being its grant time plus its
//     request's lifetime; or L was never decided and expired before the wait, which a
//     request.expired line or the pending_expires_at of its request.created line shows.
//   - after the session's own revoke: the session that held L's grant revoked it before the wait
//     (a grant.revoked line whose actor is session:<the line's enrollment>).
//   - after another end: the broker or another actor ended L's grant before the wait.
//   - after a cancel: L was cancelled before the wait.
//   - after a denial: L was denied before the wait, by a person, by the broker, or by the policy
//     when it was created.
//
// An L that was never decided and shows neither expiry evidence puts its wait in no class: the
// count reports the wait as unclassified, naming L's request id and the evidence it lacks, and
// invents no ending.
//
// The period is the UTC days from and to, [from 00:00, the day after to 00:00) (Period). A line
// outside it is decoded, and refused when malformed, as any line is, and counts nothing, so L is
// in the period too. The lines are ordered by their entries' timestamps, the order of the input
// breaking a tie, and each wait is classified by what the lines before it say. A wait of several
// names counts once in the totals and once under each name.
package approvalload

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

// Class is a wait's repeat class, in the order a report prints them.
type Class int

// The eight repeat classes, then Unclassified, the row of the waits that have none.
const (
	FirstAsk Class = iota
	AfterExpiry
	AfterOwnRevoke
	AfterAnotherEnd
	AfterCancel
	AfterDenial
	BesideNotCovering
	BesideCovering
	// Unclassified is no class: the wait's L was never decided and shows no expiry evidence.
	Unclassified
)

// Classes is every row a report prints, in its order: the eight classes, then Unclassified.
var Classes = []Class{FirstAsk, AfterExpiry, AfterOwnRevoke, AfterAnotherEnd, AfterCancel, AfterDenial, BesideNotCovering, BesideCovering, Unclassified}

var classNames = [...]string{
	FirstAsk:          "first ask",
	AfterExpiry:       "after expiry",
	AfterOwnRevoke:    "after the session's own revoke",
	AfterAnotherEnd:   "after another end",
	AfterCancel:       "after a cancel",
	AfterDenial:       "after a denial",
	BesideNotCovering: "beside a live grant that does not cover",
	BesideCovering:    "beside a covering live grant",
	Unclassified:      "unclassified",
}

// String is the class as a report names it.
func (c Class) String() string { return classNames[c] }

// Tally is a number of waits and the person decisions they took.
type Tally struct {
	Waits, PersonDecisions int
}

// Add adds other's waits and person decisions to t.
func (t *Tally) Add(other Tally) {
	t.Waits += other.Waits
	t.PersonDecisions += other.PersonDecisions
}

// ClassTally is one class's row: its waits and their person decisions, and the part of them
// whose keys are legacy, scope-unverified.
type ClassTally struct {
	All, ScopeUnverified Tally
}

// UnclassifiedWait is a wait Count puts in no class: its own request id, the request id of its
// key's latest earlier request, which was never decided, and the evidence that request lacks.
type UnclassifiedWait struct {
	Wait, Latest, Missing string
}

// Report is what Count answers for a period.
type Report struct {
	// From and Until are the period, [From, Until).
	From, Until time.Time
	// Total is every wait of the period and every person decision of the period.
	Total Tally
	// WithoutScope is how many of the waits are keyed by legacy lines, which record no target or
	// no GitHub narrowing.
	WithoutScope int
	// Classes is each class's row, Unclassified's among them, indexed by Class.
	Classes [len(classNames)]ClassTally
	// Names is each secret name's waits and their person decisions: a wait of several names is
	// under each of them.
	Names map[string]Tally
	// Unclassified is each wait of the Unclassified row, in the order of the lines.
	Unclassified []UnclassifiedWait
	// OutsideWaits is how many of the person decisions decided a request that is no wait of the
	// period, one whose request.created line is not in the period or gives no name decision
	// approval. Total counts them; no class and no name does.
	OutsideWaits int
}

// errPeriod is the refusal of a period that is not two days, from no later than to.
var errPeriod = errors.New("the period is two UTC days, YYYY-MM-DD, from no later than to")

// Period is the UTC days from and to as the half-open period Count reads: [from 00:00, the day
// after to 00:00). It refuses a day that is not a date, and a to before from (errPeriod).
func Period(from, to string) (time.Time, time.Time, error) {
	start, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: from %q is no date", errPeriod, from)
	}
	end, err := time.Parse(time.DateOnly, to)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: to %q is no date", errPeriod, to)
	}
	if end.Before(start) {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: to %s is before from %s", errPeriod, to, from)
	}
	return start, end.AddDate(0, 0, 1), nil
}

// The kinds of grant-log line the count reads. Every other kind (request.judged,
// request.key-handed-over, request.key-revoked, grant.withheld, grant.moved) is read and changes
// nothing: the judge's verdict is its request.granted or request.denied line, or for a per-key
// request no person decision at all, and none of the others ends a request or a grant.
const (
	kindCreated    = "request.created"
	kindGranted    = "request.granted"
	kindDenied     = "request.denied"
	kindKeyDecided = "request.key-decided"
	kindCancelled  = "request.cancelled"
	kindExpired    = "request.expired"
	kindRevoked    = "grant.revoked"
)

// countedKinds are the kinds above, each of which names its request: Count refuses one that does
// not.
var countedKinds = []string{kindCreated, kindGranted, kindDenied, kindKeyDecided, kindCancelled, kindExpired, kindRevoked}

// humanActor opens a person's actor (record.HumanActor), a request.key-decided line's.
const humanActor = "human:"

// sessionActor opens the actor of what a session did itself (session:<enrollment id>).
const sessionActor = "session:"

// personDecider reports whether decidedBy, a request.granted or request.denied line's
// decided_by, is a person's login: the email address the approval page signed the person in with,
// which is what the broker records as deciding for a person (oidc.WorkspaceLogin, oidc.EmailShape).
// The judge's actor (record.JudgeLogin), the broker's own actors, a session's actor and an empty
// decider are none. Actor prefixes stay excluded even when their suffix has an email address's
// shape.
func personDecider(decidedBy string) bool {
	if _, judged := record.JudgeLogin(decidedBy); judged || strings.HasPrefix(decidedBy, "broker:") || strings.HasPrefix(decidedBy, sessionActor) {
		return false
	}
	return oidc.EmailShape.MatchString(decidedBy)
}

// line is one grant-log line of the period: its entry's timestamp, its place in the input, and
// the line as store.LogGrantEvent wrote it, raw decoded.
type line struct {
	at    time.Time
	index int
	ev    store.GrantLogEvent
	raw   map[string]json.RawMessage
}

// grant is a request's grant: when it was granted and the lifetime it was given, zero for a grant
// that lasts until its session ends.
type grant struct {
	at       time.Time
	lifetime int
}

// revoke is a grant's end: when, and whether the session that held the grant ended it.
type revoke struct {
	at  time.Time
	own bool
}

// request is one request of the period, from its request.created line, and what the lines
// before the current one say became of it.
type request struct {
	id     string
	at     time.Time
	names  []string
	legacy bool
	wait   bool
	// asked is the lifetime the request asked for, zero for none (until its session ends).
	asked int
	// deadline is the pending_expires_at its request.created line names, nil for none.
	deadline *time.Time
	// deniedAtCreation is a request the policy denied when it was created.
	deniedAtCreation bool
	class            Class

	grant                      *grant
	revoked                    *revoke
	cancelled, denied, expired bool
}

// Count reads the log entries input holds and answers the period [from, until)'s waits and person
// decisions. It refuses input that is not a JSON array of entries, a grant-log entry with no
// timestamp, a grant-log line whose payload does not decode or whose raw is not a JSON object, a
// line of a kind the count reads that names no request, inside the period or outside it, and a
// request with two request.created lines.
func Count(input io.Reader, from, until time.Time) (Report, error) {
	lines, err := read(input, from, until)
	if err != nil {
		return Report{}, err
	}
	report := Report{From: from, Until: until, Names: map[string]Tally{}}
	requests := map[string]*request{}
	latest := map[string]*request{}
	for _, l := range lines {
		ev := l.ev
		switch ev.Kind {
		case kindCreated:
			if requests[ev.RequestID] != nil {
				return Report{}, fmt.Errorf("entry %d: request %s has a second %s line", l.index, ev.RequestID, kindCreated)
			}
			r, key, err := created(l)
			if err != nil {
				return Report{}, fmt.Errorf("entry %d: %w", l.index, err)
			}
			if r.wait {
				var missing string
				r.class, missing = classify(latest[key], r)
				report.count(r, Tally{Waits: 1})
				if r.class == Unclassified {
					report.Unclassified = append(report.Unclassified, UnclassifiedWait{Wait: r.id, Latest: latest[key].id, Missing: missing})
				}
			}
			requests[r.id], latest[key] = r, r
		case kindGranted, kindDenied:
			r := requests[ev.RequestID]
			if r != nil && ev.Kind == kindGranted {
				r.grant = &grant{at: l.at, lifetime: ev.LifetimeSeconds}
			}
			if r != nil && ev.Kind == kindDenied {
				r.denied = true
			}
			// A per-key request's grant and denial lines are no person's decision: each person's
			// decision of one of its keys is a request.key-decided line of its own.
			if ev.Approver == record.AggregateApprover || !personDecider(ev.DecidedBy) {
				continue
			}
			report.personDecision(r)
		case kindKeyDecided:
			if login, person := strings.CutPrefix(ev.Actor, humanActor); person && personDecider(login) {
				report.personDecision(requests[ev.RequestID])
			}
		case kindCancelled:
			if r := requests[ev.RequestID]; r != nil {
				r.cancelled = true
			}
		case kindExpired:
			if r := requests[ev.RequestID]; r != nil {
				r.expired = true
			}
		case kindRevoked:
			if r := requests[ev.RequestID]; r != nil && r.revoked == nil {
				r.revoked = &revoke{at: l.at, own: ev.Actor == sessionActor+ev.EnrollmentID}
			}
		}
	}
	return report, nil
}

// personDecision counts one person decision of request r: under r where r is a wait of the
// period, and otherwise in the totals alone, as a decision on no wait of the period.
func (report *Report) personDecision(r *request) {
	if r == nil || !r.wait {
		report.Total.PersonDecisions++
		report.OutsideWaits++
		return
	}
	report.count(r, Tally{PersonDecisions: 1})
}

// count adds tally to the wait r's rows: the totals, its class's, and each of its names'.
func (report *Report) count(r *request, tally Tally) {
	report.Total.Add(tally)
	report.Classes[r.class].All.Add(tally)
	if r.legacy {
		report.Classes[r.class].ScopeUnverified.Add(tally)
		report.WithoutScope += tally.Waits
	}
	for _, name := range r.names {
		t := report.Names[name]
		t.Add(tally)
		report.Names[name] = t
	}
}

// classify puts the wait w in its class by l, its key's latest earlier request (nil for none), as
// the lines before w say l stood at w's creation, and for Unclassified says what l lacks.
func classify(l, w *request) (Class, string) {
	if l == nil {
		return FirstAsk, ""
	}
	at := w.at
	if g := l.grant; g != nil {
		expires := g.lifetime > 0
		expiry := g.at.Add(time.Duration(g.lifetime) * time.Second)
		switch {
		case l.revoked == nil && (!expires || expiry.After(at)):
			if !expires || (w.asked > 0 && !expiry.Before(at.Add(time.Duration(w.asked)*time.Second))) {
				return BesideCovering, ""
			}
			return BesideNotCovering, ""
		case expires && !expiry.After(at) && (l.revoked == nil || !l.revoked.at.Before(expiry)):
			return AfterExpiry, ""
		case l.revoked.own:
			return AfterOwnRevoke, ""
		default:
			return AfterAnotherEnd, ""
		}
	}
	switch {
	case l.cancelled:
		return AfterCancel, ""
	case l.denied || l.deniedAtCreation:
		return AfterDenial, ""
	case l.expired, l.deadline != nil && !l.deadline.After(at):
		return AfterExpiry, ""
	case l.deadline == nil:
		return Unclassified, "no " + kindExpired + " line and no pending_expires_at"
	default:
		return Unclassified, "no " + kindExpired + " line, and its pending_expires_at " + l.deadline.UTC().Format(time.RFC3339Nano) + " had not passed"
	}
}

// created is the request a request.created line makes, and the key it is counted under. A request
// the policy granted when it was created has its grant from this line, the only line that records
// it.
func created(l line) (*request, string, error) {
	ev := l.ev
	r := &request{id: ev.RequestID, at: l.at, asked: ev.LifetimeSeconds, deniedAtCreation: ev.State == "denied"}
	if ev.State == "granted" {
		r.grant = &grant{at: l.at, lifetime: ev.LifetimeSeconds}
	}
	for _, s := range ev.Secrets {
		r.names = append(r.names, s.Name)
		r.wait = r.wait || s.Decision == policy.Approval
	}
	slices.Sort(r.names)
	r.names = slices.Compact(r.names)
	target, hasTarget := l.raw["target"]
	narrowing, hasNarrowing := l.raw["github_narrowing"]
	r.legacy = !hasTarget || !hasNarrowing
	key := []string{ev.EnrollmentID, strings.Join(r.names, ",")}
	if !r.legacy {
		var text string
		if err := json.Unmarshal(target, &text); err != nil {
			return nil, "", fmt.Errorf("request %s: target is no string: %w", ev.RequestID, err)
		}
		canonical, err := policy.CanonicalJSON(narrowing)
		if err != nil {
			return nil, "", fmt.Errorf("request %s: github_narrowing: %w", ev.RequestID, err)
		}
		key = append(key, normalTarget(text), string(canonical))
	}
	if deadline, ok := l.raw["pending_expires_at"]; ok {
		var at time.Time
		if err := json.Unmarshal(deadline, &at); err != nil {
			return nil, "", fmt.Errorf("request %s: pending_expires_at: %w", ev.RequestID, err)
		}
		r.deadline = &at
	}
	encoded, err := json.Marshal(key)
	if err != nil {
		return nil, "", err
	}
	return r, string(encoded), nil
}

// normalTarget is a target as one key reads it: its entries (an account, or the account's
// repositories as account/name) trimmed, sorted and each once, joined as record.Target.String
// joins them; "" for no target.
func normalTarget(target string) string {
	var entries []string
	for entry := range strings.SplitSeq(target, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries = append(entries, entry)
		}
	}
	slices.Sort(entries)
	return strings.Join(slices.Compact(entries), ", ")
}

// entry is one log entry as gcloud logging read --format=json writes it, as much of it as the
// count reads: its timestamp and its jsonPayload.
type entry struct {
	Timestamp   *time.Time      `json:"timestamp"`
	JSONPayload json.RawMessage `json:"jsonPayload"`
}

// read decodes input, a JSON array of log entries, and answers the grant-log lines of the period
// [from, until), ordered by their timestamps and, for one timestamp, by their order in input. It
// decodes and checks every grant-log line, one outside the period too, before it drops a line
// outside the period, so a malformed line is refused wherever it is. JSON null is not an array; an
// empty array holds no lines.
func read(input io.Reader, from, until time.Time) ([]line, error) {
	var entries []json.RawMessage
	decoder := json.NewDecoder(input)
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("the input is no JSON array of log entries: %w", err)
	}
	if entries == nil {
		return nil, errors.New("the input is no JSON array of log entries: got null")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the input holds more than one JSON array of log entries")
	}
	var lines []line
	for i, raw := range entries {
		var e entry
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, fmt.Errorf("entry %d is no log entry: %w", i, err)
		}
		var head struct {
			Message string `json:"message"`
		}
		if len(e.JSONPayload) > 0 {
			if err := json.Unmarshal(e.JSONPayload, &head); err != nil {
				return nil, fmt.Errorf("entry %d: its jsonPayload is no JSON object: %w", i, err)
			}
		}
		if head.Message != store.GrantLogMessage {
			continue
		}
		if e.Timestamp == nil {
			return nil, fmt.Errorf("entry %d: a %q line with no timestamp", i, store.GrantLogMessage)
		}
		l := line{at: *e.Timestamp, index: i}
		if err := json.Unmarshal(e.JSONPayload, &l.ev); err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, err)
		}
		if err := decodeRaw(&l); err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, err)
		}
		if l.ev.RequestID == "" && slices.Contains(countedKinds, l.ev.Kind) {
			return nil, fmt.Errorf("entry %d: a %s line names no request", i, l.ev.Kind)
		}
		if l.at.Before(from) || !l.at.Before(until) {
			continue
		}
		lines = append(lines, l)
	}
	slices.SortStableFunc(lines, func(a, b line) int { return a.at.Compare(b.at) })
	return lines, nil
}

// decodeRaw decodes l's raw, which the line carries as a JSON string (store.LogGrantEvent writes
// the detail object's text), into its members: a line with no raw has none.
func decodeRaw(l *line) error {
	if len(l.ev.Raw) == 0 {
		return nil
	}
	var text string
	if err := json.Unmarshal(l.ev.Raw, &text); err != nil {
		return fmt.Errorf("a %s line's raw is no JSON string: %w", l.ev.Kind, err)
	}
	if err := json.Unmarshal([]byte(text), &l.raw); err != nil || l.raw == nil {
		return fmt.Errorf("a %s line's raw %q is no JSON object", l.ev.Kind, text)
	}
	return nil
}
