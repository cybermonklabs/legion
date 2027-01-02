//go:build twobuild

package main

import (
	"context"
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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func createLegionIssue(t *testing.T, p *dispatchProcess, project, title string) string {
	t.Helper()
	body := map[string]any{
		"project": project, "title": title, "spec": "The spec of " + title + ".\n",
		"force": true, "labels": []string{"legion"},
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, body), http.StatusCreated), &created); err != nil || created.Key == "" {
		t.Fatalf("create %q: %v", title, err)
	}
	return created.Key
}

const (
	t3Restricted = "restricted-reader@example.com"
	t3Full       = "full-reader@example.com"
	t3Commit     = "0123456789abcdef0123456789abcdef01234567"
	t3Store      = "system:serviceaccount:archive:archive"
	t3Unlisted   = "system:serviceaccount:archive:other"
	t3Audience   = "dispatch"
)

type t3Project struct{ key, issue string }

type t3World struct {
	builds   *twoBuilds
	both     []*dispatchProcess
	projects []t3Project
	open     string
	specs    string
	store    http.Header
	unlisted http.Header
}

func t3ListPath(project, person string) string {
	return "/api/v2/projects/" + project + "/access/persons/" + person
}

func (w *t3World) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := w.builds.database.Pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (w *t3World) reads(t *testing.T, when string, want int, person string, readers []*dispatchProcess, project t3Project) bool {
	t.Helper()
	good := true
	for _, reader := range readers {
		if answer := reader.send(t, http.MethodGet, "/api/v2/issues/"+project.issue, "", asUser(person)); answer.status != want {
			t.Errorf("%s: the %s answers %s %d for %s, want %d", when, w.builds.buildName(reader), person, answer.status, project.issue, want)
			good = false
		}
	}
	return good
}

func (w *t3World) put(t *testing.T, by *dispatchProcess, project, person string) {
	t.Helper()
	by.call(t, http.MethodPut, t3ListPath(project, person), "", http.StatusOK)
}

type t3Surfaces struct {
	removal, v1Results, v2Results, privacyState, privacyStateInternal, ack, ackInternal, runReads httpAnswer
}

func (w *t3World) surfaces(t *testing.T, p *dispatchProcess) t3Surfaces {
	t.Helper()
	first := w.projects[0].key
	w.put(t, p, first, t3Restricted)
	commit := "?commit=" + t3Commit
	return t3Surfaces{
		removal:              p.send(t, http.MethodDelete, t3ListPath(first, t3Restricted), "", asUser(dispatchTestLogin)),
		v1Results:            p.send(t, http.MethodGet, "/api/v1/projects/"+w.specs+"/results"+commit, "", asUser(dispatchTestLogin)),
		v2Results:            p.send(t, http.MethodGet, "/api/v2/projects/"+w.specs+"/spec-check-results"+commit, "", asUser(dispatchTestLogin)),
		runReads:             p.send(t, http.MethodGet, "/api/v2/projects/"+w.specs+"/spec-check-run-reads"+commit, "", asUser(dispatchTestLogin)),
		privacyState:         p.send(t, http.MethodGet, "/api/v2/projects/"+w.open+"/privacy-state", "", w.store),
		privacyStateInternal: p.send(t, http.MethodGet, "/api/internal/projects/"+w.open+"/privacy", "", w.store),
		ack:                  p.send(t, http.MethodPut, "/api/v2/projects/"+w.open+"/privacy-state/acks/archive", `{"revision":1,"held":"held"}`, w.store),
		ackInternal:          p.send(t, http.MethodPut, "/api/internal/projects/"+w.open+"/privacy/acks/archive", `{"revision":1,"held":"none"}`, w.store),
	}
}

func (s t3Surfaces) String() string {
	return fmt.Sprintf("\n  removal %s\n  v1 results %s\n  v2 results %s\n  run reads %s\n  privacy state %s\n  privacy state (internal) %s\n  ack %s\n  ack (internal) %s",
		s.removal, s.v1Results, s.v2Results, s.runReads, s.privacyState, s.privacyStateInternal, s.ack, s.ackInternal)
}

func t3Members(t *testing.T, answer httpAnswer) map[string]json.RawMessage {
	t.Helper()
	members := map[string]json.RawMessage{}
	if err := json.Unmarshal(answer.body, &members); err != nil {
		t.Fatalf("decode %s: %v", answer, err)
	}
	return members
}

func (w *t3World) requireOlder(t *testing.T, what string, s t3Surfaces) {
	t.Helper()
	for name, answer := range map[string]httpAnswer{"removal": s.removal, "v1 results": s.v1Results, "v2 results": s.v2Results,
		"run reads": s.runReads, "privacy state": s.privacyState, "ack": s.ack, "ack (internal)": s.ackInternal} {
		if answer.status != http.StatusOK {
			t.Errorf("%s: the earlier build answers %s %s, want 200", what, name, answer)
		}
	}
	internal := http.StatusOK
	if w.builds.build.commit == rollbackFloorRelease {
		internal = http.StatusNotFound
	}
	if s.privacyStateInternal.status != internal {
		t.Errorf("%s: the earlier build answers the internal privacy state %s, want %d", what, s.privacyStateInternal, internal)
	}
}

func (w *t3World) requireHead(t *testing.T, what string, s t3Surfaces) {
	t.Helper()
	for name, answer := range map[string]httpAnswer{"removal": s.removal, "v1 results": s.v1Results, "v2 results": s.v2Results,
		"privacy state": s.privacyState, "privacy state (internal)": s.privacyStateInternal, "ack": s.ack, "ack (internal)": s.ackInternal} {
		if answer.status != http.StatusOK {
			t.Errorf("%s: the head answers %s %s, want 200", what, name, answer)
		}
	}
	if s.runReads.status != http.StatusGone || s.runReads.code() != "API_ROUTE_ENDED" {
		t.Errorf("%s: the head answers run reads %s, want 410 API_ROUTE_ENDED", what, s.runReads)
	}
}

func TestRoleHoldersAcrossBuilds(t *testing.T) {
	t.Parallel()
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		began := time.Now()
		issuer := oidctest.New(t)
		key := issuer.PublishKey(t, "store-key")
		bearer := func(subject string) http.Header {
			return http.Header{"Authorization": {"Bearer " + issuer.Mint(t, key, issuer.Claims(subject, t3Audience))}}
		}
		env := map[string]string{
			"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": t3Audience,
			"DISPATCH_PRIVACY_STORES": "archive/" + t3Store,
		}
		builds := newTwoBuildsOf(t, earlier)
		dispatchSlots.reserve(t, 2)
		previous := builds.startPrevious(t, env)
		current := builds.startCurrent(t, env)
		w := &t3World{builds: builds, both: []*dispatchProcess{previous, current}, store: bearer(t3Store), unlisted: bearer(t3Unlisted)}
		t.Logf("pair: %s beside %s", builds.previousName(), builds.currentName())
		migrateSQL(t, builds.database, `insert into people (email, member_kind) values ($1, 'restricted'), ($2, 'full')`, t3Restricted, t3Full)
		for range 2 {
			key := uniqueProjectKey(t, "RMV")
			current.createProject(t, key, "A private project that a person is taken off")
			w.projects = append(w.projects, t3Project{key, createLegionIssue(t, current, key, "What only its members see")})
			migrateSQL(t, builds.database, `update projects set owner = $2, visibility = 'private' where key = $1`, key, dispatchTestLogin)
		}
		first, second := w.projects[0], w.projects[1]

		for _, person := range []string{t3Restricted, t3Full} {
			wrote := map[int][3]int{}
			for at, remover := range w.both {
				w.reads(t, "before the person is on the list", http.StatusNotFound, person, w.both, first)
				w.put(t, w.both[1-at], first.key, person)
				w.reads(t, "listed by the other build", http.StatusOK, person, w.both, first)
				counts := func() [3]int {
					return [3]int{
						w.count(t, `select count(*) from access_losses where person = $1 and project = $2`, person, first.key),
						w.count(t, `select count(*) from events where project_key = $1`, first.key),
						w.count(t, `select coalesce(sum(generation), 0) from machine_login_revocations where email = $1`, person),
					}
				}
				before := counts()
				if answer := remover.send(t, http.MethodDelete, t3ListPath(first.key, person), "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
					t.Errorf("the %s answers the removal of %s %s, want 200", builds.buildName(remover), person, answer)
				}
				w.reads(t, "after the removal by the "+builds.buildName(remover), http.StatusNotFound, person, w.both, first)
				after := counts()
				wrote[at] = [3]int{after[0] - before[0], after[1] - before[1], after[2] - before[2]}
				t.Logf("A %s, removed by the %s: 200 before and 404 after in both builds; access_losses +%d, events +%d, machine_login_revocations +%d",
					person, builds.buildName(remover), wrote[at][0], wrote[at][1], wrote[at][2])
			}
			if wrote[0][0] != 1 || wrote[1][0] != 1 || wrote[0][1] != 1 || wrote[1][1] != 1 {
				t.Errorf("A %s: each build's removal must write one access loss and one event, the earlier wrote %v and the head %v", person, wrote[0], wrote[1])
			}
			owes := 0
			if person == t3Restricted {
				owes = 1
			}
			if wrote[0][2] != owes || wrote[1][2] != 0 {
				t.Errorf("A %s: machine_login_revocations moved by %d through the earlier build and %d through the head, want %d and 0", person, wrote[0][2], wrote[1][2], owes)
			}
		}

		w.put(t, previous, first.key, t3Restricted)
		held, err := builds.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Rollback(context.Background())
		if _, err := held.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended('machine_login_approvals:' || $1::text, 0))`, t3Restricted); err != nil {
			t.Fatal(err)
		}
		removeWithin := func(p *dispatchProcess, bound time.Duration) (httpAnswer, time.Duration, error) {
			ctx, cancel := context.WithTimeout(t.Context(), bound)
			defer cancel()
			start := time.Now()
			answer, err := p.trySendWithin(ctx, http.MethodDelete, t3ListPath(first.key, t3Restricted), "", asUser(dispatchTestLogin))
			return answer, time.Since(start), err
		}
		answer, took, err := removeWithin(current, 2*time.Second)
		if err != nil || answer.status != http.StatusOK {
			t.Errorf("B the head's removal while another transaction holds the earlier lock: %s (%v), want 200", answer, err)
		}
		t.Logf("B while a transaction holds the earlier release's lock of the person, the head removes them in %s: %d", took, answer.status)
		w.reads(t, "B after the head's removal", http.StatusNotFound, t3Restricted, w.both, first)
		w.put(t, current, first.key, t3Restricted)
		answer, took, err = removeWithin(previous, 2*time.Second)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("B control: the earlier build's removal under the held lock answered %s (%v) after %s, want no answer in 2 s", answer, err, took)
		}
		t.Logf("B control: under the same lock the %s gives no answer in %s (%v)", builds.previousName(), took, err)
		w.reads(t, "B while the earlier build waits", http.StatusOK, t3Restricted, w.both, first)
		if err := held.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if answer := previous.send(t, http.MethodDelete, t3ListPath(first.key, t3Restricted), "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
			t.Errorf("B the earlier build's removal once the lock is free: %s, want 200", answer)
		}
		w.reads(t, "B after the earlier build's removal", http.StatusNotFound, t3Restricted, w.both, first)

		answers := map[string]int{}
		race := func(kind string, calls ...func() (httpAnswer, error)) {
			got, errs := make([]httpAnswer, len(calls)), make([]error, len(calls))
			start := make(chan struct{})
			var running sync.WaitGroup
			for at, call := range calls {
				running.Go(func() {
					<-start
					got[at], errs[at] = call()
				})
			}
			close(start)
			running.Wait()
			for at := range calls {
				answers[fmt.Sprintf("%s: %s %d %s", kind, builds.buildName(w.both[at%2]), got[at].status, got[at].code())]++
				if errs[at] != nil || got[at].status >= http.StatusInternalServerError {
					t.Errorf("C %s: the %s answers %s (%v)", kind, builds.buildName(w.both[at%2]), got[at], errs[at])
				}
			}
		}
		write := func(at int, method string, project t3Project) func() (httpAnswer, error) {
			return func() (httpAnswer, error) {
				return w.both[at].trySend(method, t3ListPath(project.key, t3Restricted), "", asUser(dispatchTestLogin))
			}
		}
		agree := func(kind string, projects ...t3Project) {
			for _, project := range projects {
				want := http.StatusNotFound
				if w.count(t, `select count(*) from project_access where project_key = $1 and principal = $2`, project.key, t3Restricted) == 1 {
					want = http.StatusOK
				}
				w.reads(t, "C "+kind, want, t3Restricted, w.both, project)
			}
		}
		const rounds = 12
		for round := range rounds {
			race("both list one person on one project", write(0, http.MethodPut, first), write(1, http.MethodPut, first))
			agree("after both listed", first)
			race("both remove one person from one project", write(0, http.MethodDelete, first), write(1, http.MethodDelete, first))
			agree("after both removed", first)
			w.reads(t, "C after both removed", http.StatusNotFound, t3Restricted, w.both, first)
			race("one lists, one removes", write(0, []string{http.MethodPut, http.MethodDelete}[round%2], first), write(1, []string{http.MethodDelete, http.MethodPut}[round%2], first))
			agree("after a list beside a removal", first)
			race("one person on two projects", write(0, http.MethodPut, first), write(1, http.MethodPut, second))
			race("one person off two projects", write(0, http.MethodDelete, first), write(1, http.MethodDelete, second))
			w.reads(t, "C off two projects", http.StatusNotFound, t3Restricted, w.both, first)
			w.reads(t, "C off two projects", http.StatusNotFound, t3Restricted, w.both, second)
		}
		for _, line := range slices.Sorted(maps.Keys(answers)) {
			t.Logf("C %d times of %d rounds: %s", answers[line], rounds, line)
		}

		w.open = uniqueProjectKey(t, "ACK")
		current.createProject(t, w.open, "A project whose stores acknowledge")
		w.specs = uniqueProjectKey(t, "SPC")
		current.createProject(t, w.specs, "A project with results of spec checks")
		migrateSQL(t, builds.database, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ($1, 1, 'preparing', $2, now())`, w.open, dispatchTestLogin)
		migrateSQL(t, builds.database, `insert into spec_check_results
			(project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
			values ($1, 'legion/arch', 'k1', $2, 'digest', 'spec', 'leg', 1, 1, 1, 'pass', $3, 'ses-1')`, w.specs, t3Commit, jsonBody(t, model.SpecCheckAttestation{
			Type: "https://in-toto.io/Statement/v1", Subject: []model.AttestationSubject{{Name: "git+https://github.com/legion/arch", Digest: map[string]string{"gitCommit": t3Commit}}},
			Predicate: model.SpecCheckPredicate{Project: w.specs, Check: "k1", ProcedureDigest: "digest", Verdict: "pass", Job: "spec", Leg: "leg"},
		}))
		migrateSQL(t, builds.database, `insert into spec_check_run_reads
			(repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, results)
			values ('legion/arch', 1, 1, $1, '.github/workflows/spec.yaml', 'push', $2, 'recorded', 1)`, w.specs, t3Commit)
		acks := func() string {
			var rows string
			if err := builds.database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(store || ' ' || revision || ' ' || held, ', '), 'none') from project_privacy_acks where project_key = $1`, w.open).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		head := w.surfaces(t, current)
		w.requireHead(t, "D beside the earlier build", head)
		t.Logf("D the head's surfaces:%s", head)
		if rows := acks(); rows != "archive 1 none" {
			t.Errorf("D the head's acknowledgements left %s, want archive 1 none", rows)
		}
		old := w.surfaces(t, previous)
		w.requireOlder(t, "D beside the head", old)
		t.Logf("D the earlier build's surfaces:%s", old)
		if rows := acks(); rows != "archive 1 none" {
			t.Errorf("D the earlier build's acknowledgements left %s, want archive 1 none", rows)
		}
		again := w.surfaces(t, current)
		w.requireHead(t, "D after the earlier build acknowledged", again)
		for _, address := range []string{"/api/v2/projects/" + w.open + "/privacy-state/acks/archive", "/api/internal/projects/" + w.open + "/privacy/acks/archive"} {
			for _, turn := range []struct {
				by   *dispatchProcess
				held string
			}{{previous, "held"}, {current, "none"}, {previous, "none"}, {current, "held"}, {previous, "none"}} {
				answer := turn.by.send(t, http.MethodPut, address, `{"revision":1,"held":"`+turn.held+`"}`, w.store)
				if rows := acks(); answer.status != http.StatusOK || rows != "archive 1 "+turn.held {
					t.Errorf("D the %s writes %s at %s: %s, and the store holds %s", builds.buildName(turn.by), turn.held, address, answer, rows)
				}
			}
			then := previous.send(t, http.MethodPut, address, `{"revision":2,"held":"held"}`, w.store)
			now := current.send(t, http.MethodPut, address, `{"revision":2,"held":"held"}`, w.store)
			if then.status != http.StatusConflict || now.status != then.status || now.code() != then.code() || acks() != "archive 1 none" {
				t.Errorf("D an acknowledgement of another revision at %s: head %s, earlier %s, want the same 409 and no row", address, now, then)
			}
			t.Logf("D at %s each build's acknowledgement replaces the other's; another revision is refused %d %s by both", address, now.status, now.code())
		}
		if string(head.ack.body) != string(old.ack.body) || string(head.ackInternal.body) != string(old.ackInternal.body) {
			t.Errorf("D the builds answer an acknowledgement otherwise: head %s and %s, earlier %s and %s", head.ack, head.ackInternal, old.ack, old.ackInternal)
		}
		if string(head.privacyState.body) != string(old.privacyState.body) || string(head.privacyStateInternal.body) != string(head.privacyState.body) ||
			string(again.privacyState.body) != string(old.privacyState.body) {
			t.Errorf("D the builds answer another privacy state: head %s, earlier %s", head.privacyState, old.privacyState)
		}
		oldV1, headV1 := t3Members(t, old.v1Results), t3Members(t, head.v1Results)
		if string(oldV1["results"]) != string(headV1["results"]) || !strings.Contains(string(headV1["results"]), `"k1"`) {
			t.Errorf("D the builds answer other results: head %s, earlier %s", head.v1Results, old.v1Results)
		}
		if _, held := headV1["run_reads"]; held || len(oldV1["run_reads"]) < 10 {
			t.Errorf("D run_reads: the head holds it: %t; the earlier build answers %s", held, oldV1["run_reads"])
		}
		if string(t3Members(t, head.v2Results)["items"]) != string(t3Members(t, old.v2Results)["items"]) {
			t.Errorf("D the builds answer other v2 results: head %s, earlier %s", head.v2Results, old.v2Results)
		}
		for name, header := range map[string]http.Header{"an unlisted account": w.unlisted, "a person": asUser(t3Full)} {
			path := "/api/v2/projects/" + w.open + "/privacy-state"
			then, now := previous.send(t, http.MethodGet, path, "", header), current.send(t, http.MethodGet, path, "", header)
			if then.status != now.status || then.code() != now.code() || now.status == http.StatusOK {
				t.Errorf("D %s reads the privacy state: head %s, earlier %s, want the same refusal", name, now, then)
			}
			t.Logf("D %s reads the privacy state: %d %s in both builds", name, now.status, now.code())
		}

		home := t.TempDir()
		now, then := builds.currentCLI(t), builds.previousCLI()
		list := []string{"results", "--project", w.specs, "--commit", t3Commit}
		for _, server := range w.both {
			if run := now.run(t, server, home, list...); run.code != 0 || !strings.Contains(run.stdout, "k1") {
				t.Errorf("E the head's command against the %s lists %s", builds.buildName(server), run)
			}
			if run := then.run(t, server, home, list...); run.code != 0 || !strings.Contains(run.stdout, "k1") {
				t.Errorf("E the earlier command against the %s lists %s", builds.buildName(server), run)
			}
			t.Logf("E both commands list the result from the %s", builds.buildName(server))
			reads, want := then.run(t, server, home, append(slices.Clone(list), "--reads")...), 2
			if builds.build.commit == rollbackFloorRelease {
				want = 0
			}
			if reads.code != want {
				t.Errorf("E the earlier command with --reads against the %s: %s, want exit %d", builds.buildName(server), reads, want)
			}
			t.Logf("E the earlier command with --reads against the %s: %s", builds.buildName(server), reads)
		}

		minted := struct {
			Token string `json:"token"`
		}{}
		if err := json.Unmarshal(current.call(t, http.MethodPost, "/api/v1/me/agent-tokens",
			jsonBody(t, map[string]any{"name": "t3-reader", "scopes": []string{model.ScopeRead, model.ScopePerson}}), http.StatusCreated), &minted); err != nil {
			t.Fatal(err)
		}
		w.put(t, current, second.key, t3Full)
		for _, server := range w.both {
			answer := server.send(t, http.MethodDelete, t3ListPath(second.key, t3Full), "", http.Header{"Authorization": {"Bearer " + minted.Token}})
			if answer.status != http.StatusForbidden && answer.status != http.StatusUnauthorized {
				t.Errorf("F the %s answers a removal under a read-only token %s, want a refusal", builds.buildName(server), answer)
			}
			t.Logf("F a removal under a read-only token through the %s: %d %s", builds.buildName(server), answer.status, answer.code())
			if answer := server.send(t, http.MethodDelete, t3ListPath(second.key, t3Full), "", asUser(t3Full)); answer.status < 400 || answer.status >= 500 {
				t.Errorf("F the %s answers a removal by a person who does not own the project %s, want a refusal", builds.buildName(server), answer)
			}
			w.reads(t, "F after a refused removal", http.StatusOK, t3Full, w.both, second)
		}

		stop(t, previous, current)
		for _, args := range [][]string{
			append(slices.Clone(list), "--reads"), append(slices.Clone(list), "--no-reads"),
			{"results", "--reads", "--project", w.specs, "--commit", t3Commit}, append(slices.Clone(list), "--reads=true"), {"results", "--reads"},
			append(slices.Clone(list), "--json", "--reads"),
		} {
			run := now.run(t, current, home, args...)
			said := run.stdout + run.stderr
			if run.code != 2 || !strings.Contains(said, "is no flag of dispatch results any more") || !strings.Contains(said, "dispatch results --project KEY --commit SHA lists the results") {
				t.Errorf("E the head's command with %v and no server running: %s", args[1:], run)
			}
			t.Logf("E with no server running, dispatch %s: exit %d, %q", strings.Join(args, " "), run.code, said)
		}
		alone := builds.startPrevious(t, env)
		only := []*dispatchProcess{alone}
		w.reads(t, "G the earlier build alone", http.StatusNotFound, t3Restricted, only, first)
		w.reads(t, "G the earlier build alone", http.StatusNotFound, t3Restricted, only, second)
		w.reads(t, "G the earlier build alone", http.StatusOK, t3Full, only, second)
		if rows := acks(); rows != "archive 1 none" {
			t.Errorf("G the acknowledgements read %s, want archive 1 none", rows)
		}
		back := w.surfaces(t, alone)
		w.requireOlder(t, "G alone, as after a rollback", back)
		if string(back.v1Results.body) != string(old.v1Results.body) || string(back.runReads.body) != string(old.runReads.body) {
			t.Errorf("G alone, the earlier build answers results %s and run reads %s, want those of before the head ran alone", back.v1Results, back.runReads)
		}
		t.Logf("G the %s alone, as after a rollback:%s", builds.previousName(), back)

		beside := builds.startCurrent(t, env)
		for _, table := range []string{"machine_login_revocations", "spec_check_run_reads"} {
			migrateSQL(t, builds.database, `drop table `+table+` cascade`)
		}
		w.both = []*dispatchProcess{alone, beside}
		bare := w.surfaces(t, beside)
		w.requireHead(t, "H without the two tables", bare)
		t.Logf("H without the two tables the head answers all its surfaces:%s", bare)
		broken := w.surfaces(t, alone)
		for name, answer := range map[string]httpAnswer{"removal": broken.removal, "v1 results": broken.v1Results, "run reads": broken.runReads} {
			if answer.status < http.StatusInternalServerError {
				t.Errorf("H control: without the two tables the earlier build answers %s %s, want a failure", name, answer)
			}
		}
		t.Logf("H control: without the two tables the earlier build answers:%s", broken)
		w.reads(t, "H control: after the earlier build's failed removal", http.StatusOK, t3Restricted, w.both, first)
		t.Logf("the case took %s", time.Since(began))
		before := time.Now()
		run := now.run(t, current, home, list...)
		if run.code == 0 || run.code == 2 {
			t.Errorf("E control: without --reads the command must fail at the stopped server, got %s", run)
		}
		t.Logf("E control: without --reads the command fails at the stopped server after %s: exit %d, %q", time.Since(before), run.code, run.stdout+run.stderr)
	})
}
