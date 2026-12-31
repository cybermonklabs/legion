//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// soakCase is what one run of c21's soak does on its way to its end (version 85, E7).
type soakCase string

const (
	// soakWaits plans, and its plan waits for its person.
	soakWaits soakCase = "waits"
	// soakLarge names the issue whose spec is about 1 MiB, so its read of the spec answers about
	// as much as one read may (agentwire.CallBodyLimit), and its plan waits.
	soakLarge soakCase = "large"
	// soakApprove waits, its person approves its plan, and it writes the change and ends done.
	soakApprove soakCase = "approve"
	// soakFollow follows up a run that soakApprove ended, and its plan waits.
	soakFollow soakCase = "follow"
	// soakStop is stopped by its person while the fake model holds its first decision.
	soakStop soakCase = "stop"
	// soakBound has spent the model calls of its level once the fake model answers its first
	// decision, and stops at that bound of R10 (CALL_BUDGET).
	soakBound soakCase = "bound"
	// soakLease loses its lease while the fake model holds its first decision, is claimed again,
	// and its plan waits.
	soakLease soakCase = "lease"
	// soakPanic makes the agent panic at its first decision (runBoundsAgentPanicEnv), and fails.
	soakPanic soakCase = "panic"
)

// soakSchedule is the round of cases each person's runs go through. Each run soakApprove ended
// is followed up by a run of soakFollow besides.
var soakSchedule = []soakCase{soakWaits, soakApprove, soakWaits, soakStop, soakWaits, soakBound, soakWaits, soakLarge,
	soakWaits, soakLease, soakWaits, soakPanic}

// soakEnds is the state each case ends in, and the code its stop reason starts with where the
// case names one.
var soakEnds = map[soakCase]struct{ state, reason string }{
	soakWaits: {"waiting", ""}, soakLarge: {"waiting", ""}, soakFollow: {"waiting", ""}, soakLease: {"waiting", ""},
	soakApprove: {"done", ""}, soakStop: {"stopped", "STOPPED"}, soakBound: {"stopped", "CALL_BUDGET"}, soakPanic: {"failed", ""},
}

// soakPanicWords end the words of each run of soakPanic.
const soakPanicWords = "(the soak's planned panic)"

// soakLargeSpec is the length of the large issue's spec: under agentwire.CallBodyLimit by room
// for the JSON that carries it.
const soakLargeSpec = 1<<20 - 64<<10

// soakCallsSpent is the model calls a run of soakBound is charged with: more than any level allows.
const soakCallsSpent = 1000

// soakRun is one run the soak queued, until it ends as its case says.
type soakRun struct {
	id, login string
	kind      soakCase
	token     string
	hold      *modelHold
	acted     bool
}

// soakDriver queues the soak's runs and does what each case does with them.
type soakDriver struct {
	s         *runServer
	approvals map[string]createdIssue
	large     createdIssue
	runs      map[string]*soakRun
	next      map[string]int
	approving map[string]bool
	follows   []soakRun
	holds     int
	targets   int
	ended     map[soakCase]int
	reasons   map[soakCase]map[string]int
}

// newSoakDriver creates the issue each person's approved runs change and the large issue.
func newSoakDriver(t *testing.T, s *runServer) *soakDriver {
	t.Helper()
	d := &soakDriver{s: s, approvals: map[string]createdIssue{}, runs: map[string]*soakRun{}, next: map[string]int{},
		approving: map[string]bool{}, ended: map[soakCase]int{}, reasons: map[soakCase]map[string]int{}}
	for _, login := range runBoundsPeople {
		issue := s.createIssue(t, "Harbour approval target of "+login, s.spec())
		s.memory.waitForSettled(t, issue.PrimaryArtifactID)
		d.approvals[login] = issue
	}
	d.large = s.createIssue(t, "Harbour large target", runBoundsMarker+"0 "+runBoundsProse(soakLargeSpec))
	s.memory.waitForSettled(t, d.large.PrimaryArtifactID)
	return d
}

// drive queues runs until plans more of them are of a case whose plan waits, each person holding
// at most ahead queued or working, and waits for each to end as its case says. It answers the
// first run that did not.
func (d *soakDriver) drive(ctx context.Context, ahead, plans int) error {
	queued := 0
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if refusal := d.s.model.refusal.Load(); refusal != nil {
			return fmt.Errorf("the fake decision model refused a call: %s", *refusal)
		}
		if err := d.act(ctx); err != nil {
			return err
		}
		if queued >= plans && len(d.runs) == 0 {
			return nil
		}
		states, err := d.s.states(ctx)
		if err != nil {
			return err
		}
		for _, login := range runBoundsPeople {
			for queued < plans && states[login]["queued"]+states[login]["working"] < ahead {
				kind, err := d.queue(login)
				if err != nil {
					return err
				}
				if soakEnds[kind].state == "waiting" {
					queued++
				}
				if states[login] == nil {
					states[login] = map[string]int{}
				}
				states[login]["queued"]++
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the soak's runs did not end in time: %d of %d plans queued, %d runs not ended: %s", queued, plans, len(d.runs), d.left())
		case <-ticker.C:
		}
	}
}

// queue queues login's next run and answers its case: a follow-up the person owes first, else
// the next case of the person's round, where a run of soakApprove waits while the person's last
// one has not ended.
func (d *soakDriver) queue(login string) (soakCase, error) {
	for index, follow := range d.follows {
		if follow.login != login {
			continue
		}
		d.follows = slices.Delete(d.follows, index, index+1)
		id, err := d.s.queueRun(login, runBoundsWords(d.target()), follow.id)
		if err != nil {
			return "", err
		}
		d.runs[id] = &soakRun{id: id, login: login, kind: soakFollow}
		return soakFollow, nil
	}
	kind := soakSchedule[d.next[login]%len(soakSchedule)]
	d.next[login]++
	if kind == soakApprove && d.approving[login] {
		kind = soakWaits
	}
	run := &soakRun{login: login, kind: kind}
	words := runBoundsWords(d.target())
	switch kind {
	case soakLarge:
		words = runBoundsWords(d.large.Key)
	case soakApprove:
		words = runBoundsWords(d.approvals[login].Key)
		d.approving[login] = true
	case soakPanic:
		words += " " + soakPanicWords
	case soakStop, soakBound, soakLease:
		d.holds++
		run.token = fmt.Sprintf("(soak hold %d)", d.holds)
		run.hold = d.s.model.holdFirst(run.token)
		words += " " + run.token
	}
	id, err := d.s.queueRun(login, words, "")
	if err != nil {
		return "", err
	}
	run.id = id
	d.runs[id] = run
	return kind, nil
}

func (d *soakDriver) target() string {
	d.targets++
	return d.s.targets[d.targets%len(d.s.targets)].Key
}

// act does what each case does once its run's first decision came or its plan waits, and
// counts each run that ended as its case says.
func (d *soakDriver) act(ctx context.Context) error {
	if len(d.runs) == 0 {
		return nil
	}
	rows, err := d.s.memory.database.Pool.Query(ctx, `select id::text, state, coalesce(stop_reason, ''), kills
		from going_runs where id = any($1::uuid[])`, slices.Collect(maps.Keys(d.runs)))
	if err != nil {
		return err
	}
	type seen struct {
		state, reason string
		kills         int
	}
	states := map[string]seen{}
	for rows.Next() {
		var id string
		var one seen
		if err := rows.Scan(&id, &one.state, &one.reason, &one.kills); err != nil {
			rows.Close()
			return err
		}
		states[id] = one
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(d.runs)) {
		run, now := d.runs[id], states[id]
		ended := slices.Contains([]string{"waiting", "done", "stopped", "failed"}, now.state)
		if run.hold != nil && !run.acted {
			select {
			case <-run.hold.arrived:
			default:
				if ended {
					return fmt.Errorf("a run of the soak's case %s ended %s (%s) before its first decision: %s", run.kind, now.state, now.reason, d.s.failures(ctx))
				}
				continue
			}
			if err := d.held(ctx, run); err != nil {
				return err
			}
			run.acted = true
			d.s.model.forget(run.token)
			continue
		}
		if run.kind == soakApprove && now.state == "waiting" && !run.acted {
			if err := d.approve(run); err != nil {
				return err
			}
			run.acted = true
			continue
		}
		if !ended || run.kind == soakApprove && now.state == "waiting" {
			continue
		}
		want := soakEnds[run.kind]
		code, _, _ := strings.Cut(now.reason, ":")
		if now.state != want.state || want.reason != "" && code != want.reason {
			return fmt.Errorf("a run of the soak's case %s ended %s (%s), want %s %s: %s", run.kind, now.state, now.reason,
				want.state, want.reason, d.s.failures(ctx))
		}
		if run.kind == soakLease && now.kills < 1 {
			return fmt.Errorf("a run of the soak's case lease waits having lost no lease (kills %d)", now.kills)
		}
		if run.kind == soakApprove {
			if err := d.unapprove(run.login); err != nil {
				return err
			}
			d.approving[run.login] = false
			d.follows = append(d.follows, *run)
		}
		if d.reasons[run.kind] == nil {
			d.reasons[run.kind] = map[string]int{}
		}
		d.reasons[run.kind][code]++
		d.ended[run.kind]++
		delete(d.runs, id)
	}
	return nil
}

// held does what run's case does while the fake model holds its first decision: its person
// stops it, it is charged with every model call of its level, or its lease ends.
func (d *soakDriver) held(ctx context.Context, run *soakRun) error {
	pool := d.s.memory.database.Pool
	switch run.kind {
	case soakStop:
		answer, err := d.s.trySend(http.MethodPut, "/api/v2/going-runs/"+run.id+"/state", "application/json",
			strings.NewReader(`{"state":"stopped"}`), asUser(run.login))
		if err != nil {
			return err
		}
		if answer.status != http.StatusOK {
			return fmt.Errorf("stop run %s: status %d body %.300s", run.id, answer.status, answer.body)
		}
	case soakBound:
		if _, err := pool.Exec(ctx, `update going_runs set budget_used = jsonb_set(budget_used, '{calls}', to_jsonb($2::int))
			where id = $1::uuid`, run.id, soakCallsSpent); err != nil {
			return fmt.Errorf("charge run %s with its level's model calls: %w", run.id, err)
		}
	case soakLease:
		if _, err := pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second'
			where id = $1::uuid and state = 'working'`, run.id); err != nil {
			return fmt.Errorf("end the lease of run %s: %w", run.id, err)
		}
	}
	return nil
}

// approve approves the first row of run's plan as its person.
func (d *soakDriver) approve(run *soakRun) error {
	shown, err := d.s.trySend(http.MethodGet, "/api/v2/going-runs/"+run.id+"/plan", "", nil, asUser(run.login))
	if err != nil {
		return err
	}
	var plan struct {
		Plan    int    `json:"plan"`
		Version string `json:"version"`
	}
	if shown.status != http.StatusOK || json.Unmarshal(shown.body, &plan) != nil || plan.Plan < 1 {
		return fmt.Errorf("read the plan of run %s: status %d body %.300s", run.id, shown.status, shown.body)
	}
	body, err := json.Marshal(map[string]any{"decision": "approve", "plan": plan.Plan, "version": plan.Version,
		"rows": []map[string]any{{"row": 0, "tick": true}}})
	if err != nil {
		return err
	}
	nonce := make([]byte, 8)
	_, _ = rand.Read(nonce)
	answer, err := d.s.trySend(http.MethodPut, "/api/v2/going-runs/"+run.id+"/plan-review", "application/json",
		bytes.NewReader(body), asKeyed(run.login, "soak-review-"+hex.EncodeToString(nonce)))
	if err != nil {
		return err
	}
	if answer.status != http.StatusOK {
		return fmt.Errorf("approve the plan of run %s: status %d body %.300s", run.id, answer.status, answer.body)
	}
	return nil
}

// unapprove takes back the priority login's approved run wrote, so the person's next approved
// run has a change to write.
func (d *soakDriver) unapprove(login string) error {
	key := d.approvals[login].Key
	answer, err := d.s.trySend(http.MethodPatch, "/api/v1/issues/"+key, "application/json",
		strings.NewReader(`{"priority":null}`), asUser("alice"))
	if err != nil {
		return err
	}
	if answer.status != http.StatusOK {
		return fmt.Errorf("take back the priority of %s: status %d body %.300s", key, answer.status, answer.body)
	}
	return nil
}

// left words the runs that have not ended as their case says: how many of each case, in which
// state the driver last acted on them.
func (d *soakDriver) left() string {
	counts := map[soakCase]int{}
	for _, run := range d.runs {
		counts[run.kind]++
	}
	var words []string
	for _, kind := range slices.Sorted(maps.Keys(counts)) {
		words = append(words, fmt.Sprintf("%d %s", counts[kind], kind))
	}
	return strings.Join(words, ", ")
}

// total is the runs that ended as their case says.
func (d *soakDriver) total() int {
	total := 0
	for _, count := range d.ended {
		total += count
	}
	return total
}

// waiting is the runs that ended with a plan that waits.
func (d *soakDriver) waiting() int {
	total := 0
	for kind, count := range d.ended {
		if soakEnds[kind].state == "waiting" {
			total += count
		}
	}
	return total
}

// words words how many runs of each case ended, and the reasons they named.
func (d *soakDriver) words() string {
	var words []string
	for _, kind := range slices.Sorted(maps.Keys(d.ended)) {
		reasons := d.reasons[kind]
		var named []string
		for _, reason := range slices.Sorted(maps.Keys(reasons)) {
			if reason != "" {
				named = append(named, fmt.Sprintf("%s %d", reason, reasons[reason]))
			}
		}
		words = append(words, fmt.Sprintf("%d %s %s%s", d.ended[kind], kind, soakEnds[kind].state, strings.Join(append([]string{""}, named...), " ")))
	}
	return strings.Join(words, "; ")
}
