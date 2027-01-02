//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type soakCase string

const (
	soakWaits   soakCase = "waits"
	soakLarge   soakCase = "large"
	soakApprove soakCase = "approve"
	soakFollow  soakCase = "follow"
	soakStop    soakCase = "stop"
	soakBound   soakCase = "bound"
	soakLease   soakCase = "lease"
	soakPanic   soakCase = "panic"
)

var soakSchedule = []soakCase{soakWaits, soakApprove, soakWaits, soakStop, soakWaits, soakBound, soakWaits, soakLarge,
	soakWaits, soakLease, soakWaits, soakPanic}

const soakMeasuredWaits = 5

var soakMeasured = func() []soakCase {
	var round []soakCase
	for _, kind := range soakSchedule {
		if kind == soakWaits {
			continue
		}
		round = append(round, kind)
		for range soakMeasuredWaits {
			round = append(round, soakWaits)
		}
	}
	return round
}()

var soakEnds = map[soakCase]struct{ state, reason string }{
	soakWaits: {"waiting", ""}, soakLarge: {"waiting", ""}, soakFollow: {"waiting", ""}, soakLease: {"waiting", ""},
	soakApprove: {"done", ""}, soakStop: {"stopped", "STOPPED"}, soakBound: {"stopped", "CALL_BUDGET"}, soakPanic: {"failed", ""},
}

const soakPanicWords = "(the soak's planned panic)"

const soakLargeSpec = 1<<20 - 64<<10

const soakCallsSpent = 1000

type soakRun struct {
	id, login string
	kind      soakCase
	token     string
	hold      *modelHold
	acted     bool
}

type soakDriver struct {
	s         *runServer
	approvals map[string]createdIssue
	large     createdIssue
	runs      map[string]*soakRun
	schedule  []soakCase
	next      map[string]int
	approving map[string]bool
	follows   []soakRun
	holds     int
	targets   int
	ended     map[soakCase]int
	reasons   map[soakCase]map[string]int
}

func newSoakDriver(t *testing.T, s *runServer) *soakDriver {
	t.Helper()
	d := &soakDriver{s: s, approvals: map[string]createdIssue{}, runs: map[string]*soakRun{}, schedule: soakSchedule,
		next: map[string]int{}, approving: map[string]bool{}, ended: map[soakCase]int{}, reasons: map[soakCase]map[string]int{}}
	titles, specs := []string{"Harbour large target"}, []string{runBoundsMarker + "0 " + runBoundsProse(soakLargeSpec)}
	for _, login := range runBoundsPeople {
		titles, specs = append(titles, "Harbour approval target of "+login), append(specs, s.spec())
	}
	issues := make([]createdIssue, len(titles))
	failures := make([]error, len(titles))
	ctx, name := testwait.Context(t), t.Name()
	var creating sync.WaitGroup
	for index := range titles {
		creating.Go(func() {
			issues[index], failures[index] = s.tryCreateIssue(titles[index], specs[index])
			if failures[index] == nil {
				failures[index] = s.memory.tryWaitForSettled(ctx, name, issues[index].PrimaryArtifactID)
			}
		})
	}
	creating.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	d.large = issues[0]
	for index, login := range runBoundsPeople {
		d.approvals[login] = issues[index+1]
	}
	return d
}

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
		case <-d.s.model.arrived:
		}
	}
}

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
	kind := d.schedule[d.next[login]%len(d.schedule)]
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

func (d *soakDriver) total() int {
	total := 0
	for _, count := range d.ended {
		total += count
	}
	return total
}

func (d *soakDriver) waiting() int {
	total := 0
	for kind, count := range d.ended {
		if soakEnds[kind].state == "waiting" {
			total += count
		}
	}
	return total
}

type soakTally struct {
	ended   map[soakCase]int
	reasons map[soakCase]map[string]int
}

func (d *soakDriver) tally() soakTally {
	tally := soakTally{ended: maps.Clone(d.ended), reasons: map[soakCase]map[string]int{}}
	for kind, reasons := range d.reasons {
		tally.reasons[kind] = maps.Clone(reasons)
	}
	return tally
}

func (t soakTally) words(since soakTally) string {
	var words []string
	for _, kind := range slices.Sorted(maps.Keys(t.ended)) {
		reasons := t.reasons[kind]
		var named []string
		for _, reason := range slices.Sorted(maps.Keys(reasons)) {
			if count := reasons[reason] - since.reasons[kind][reason]; reason != "" && count > 0 {
				named = append(named, fmt.Sprintf("%s %d", reason, count))
			}
		}
		words = append(words, fmt.Sprintf("%d %s %s%s", t.ended[kind]-since.ended[kind], kind, soakEnds[kind].state, strings.Join(append([]string{""}, named...), " ")))
	}
	return strings.Join(words, "; ")
}
