package approvalload

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

type Class int

const (
	FirstAsk Class = iota
	AfterExpiry
	AfterOwnRevoke
	AfterAnotherEnd
	AfterCancel
	AfterDenial
	BesideNotCovering
	BesideCovering
	Unclassified
)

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

func (c Class) String() string { return classNames[c] }

type Tally struct {
	Waits, PersonDecisions int
}

func (t *Tally) Add(other Tally) {
	t.Waits += other.Waits
	t.PersonDecisions += other.PersonDecisions
}

type ClassTally struct {
	All, ScopeUnverified Tally
}

type UnclassifiedWait struct {
	Wait, Latest, Missing string
}

type Report struct {
	From, Until  time.Time
	Total        Tally
	WithoutScope int
	Classes      [len(classNames)]ClassTally
	Names        map[string]Tally
	Unclassified []UnclassifiedWait
	OutsideWaits int
}

var errPeriod = errors.New("the period is two UTC days, YYYY-MM-DD, from no later than to")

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

const (
	kindCreated   = "request.created"
	kindGranted   = "request.granted"
	kindDenied    = "request.denied"
	kindCancelled = "request.cancelled"
	kindExpired   = "request.expired"
	kindRevoked   = "grant.revoked"
)

var countedKinds = []string{kindCreated, kindGranted, kindDenied, kindCancelled, kindExpired, kindRevoked}

const sessionActor = "session:"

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

type grant struct {
	at       time.Time
	lifetime int
}

type revoke struct {
	at  time.Time
	own bool
}

type request struct {
	id               string
	at               time.Time
	names            []string
	legacy           bool
	wait             bool
	asked            int
	deadline         *time.Time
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
			if !personDecider(ev.DecidedBy) {
				continue
			}
			if r == nil || !r.wait {
				report.Total.PersonDecisions++
				report.OutsideWaits++
				continue
			}
			report.count(r, Tally{PersonDecisions: 1})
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
