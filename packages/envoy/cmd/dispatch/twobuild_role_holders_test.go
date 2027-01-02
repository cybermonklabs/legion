//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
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
	removedPerson    = "listed@example.com"
	checkedCommit    = "0123456789abcdef0123456789abcdef01234567"
	owedOfRemovedSQL = `select coalesce((select generation from machine_login_revocations where email = $1), 0)`
)

type privateProject struct{ key, issue string }

type removalWorld struct {
	builds   *twoBuilds
	projects []privateProject
}

func listPath(project string) string {
	return "/api/v2/projects/" + project + "/access/persons/" + removedPerson
}

func (w *removalWorld) readFaults(t *testing.T, when string, want int, readers []*dispatchProcess, projects ...privateProject) []string {
	t.Helper()
	var faults []string
	for _, reader := range readers {
		for _, project := range projects {
			if answer := reader.send(t, http.MethodGet, "/api/v2/issues/"+project.issue, "", asUser(removedPerson)); answer.status != want {
				faults = append(faults, fmt.Sprintf("%s the %s answers the person %d for %s, want %d", when, w.builds.buildName(reader), answer.status, project.issue, want))
			}
		}
	}
	return faults
}

func (w *removalWorld) removalFaults(t *testing.T, remover *dispatchProcess, readers []*dispatchProcess, project privateProject) []string {
	t.Helper()
	by := "the removal from " + project.key + " by the " + w.builds.buildName(remover)
	faults := w.readFaults(t, "before "+by, http.StatusOK, readers, project)
	if answer := remover.send(t, http.MethodDelete, listPath(project.key), "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		faults = append(faults, by+" is answered "+answer.String())
	}
	return append(faults, w.readFaults(t, "after "+by, http.StatusNotFound, readers, project)...)
}

func (w *removalWorld) owed(t *testing.T) int64 {
	t.Helper()
	var generation int64
	if err := w.builds.database.Pool.QueryRow(t.Context(), owedOfRemovedSQL, removedPerson).Scan(&generation); err != nil {
		t.Fatalf("read the person's row of machine_login_revocations: %v", err)
	}
	return generation
}

func (w *removalWorld) checkResults(t *testing.T, build *dispatchProcess) (results string, runReads []json.RawMessage) {
	t.Helper()
	var answer struct {
		Results  []map[string]any  `json:"results"`
		RunReads []json.RawMessage `json:"run_reads"`
	}
	body := build.call(t, http.MethodGet, "/api/v1/projects/"+w.projects[0].key+"/results?commit="+checkedCommit, "", http.StatusOK)
	if err := json.Unmarshal(body, &answer); err != nil || len(answer.Results) != 1 {
		t.Fatalf("the %s answers the results %s (%v), want one result", w.builds.buildName(build), body, err)
	}
	return jsonBody(t, map[string]any{"results": answer.Results}), answer.RunReads
}

func requireNoFaults(t *testing.T, faults []string) {
	t.Helper()
	if len(faults) > 0 {
		t.Fatalf("one build misses a write of the other:\n%s", strings.Join(faults, "\n"))
	}
}

// Each build takes a restricted member off private projects beside the other, and both stop showing
// them at once. The earlier build alone then reads every write, and removes again. Without the table
// that only the earlier build writes, the same check reports the earlier build's removal.
func TestRoleHoldersAcrossBuilds(t *testing.T) {
	t.Parallel()
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		builds := newTwoBuildsOf(t, earlier)
		dispatchSlots.reserve(t, 2)
		previous := builds.startPrevious(t, nil)
		current := builds.startCurrent(t, nil)
		both := []*dispatchProcess{previous, current}
		w := &removalWorld{builds: builds}
		migrateSQL(t, builds.database, `insert into people (email, member_kind) values ($1, 'restricted')`, removedPerson)
		for range 2 {
			key := uniqueProjectKey(t, "RMV")
			current.createProject(t, key, "A private project that a person is taken off")
			w.projects = append(w.projects, privateProject{key, createLegionIssue(t, current, key, "What only its members see")})
			migrateSQL(t, builds.database, `update projects set owner = $2, visibility = 'private' where key = $1`, key, dispatchTestLogin)
		}
		first, second := w.projects[0], w.projects[1]

		for round := range 3 {
			for at, remover := range both {
				both[1-at].call(t, http.MethodPut, listPath(first.key), "", http.StatusOK)
				before := w.owed(t)
				requireNoFaults(t, w.removalFaults(t, remover, both, first))
				wrote := w.owed(t) - before
				t.Logf("round %d: the %s took the person off; both builds answered 200 before and 404 after; machine_login_revocations moved by %d", round, builds.buildName(remover), wrote)
				if want := int64(1 - at); wrote != want {
					t.Errorf("the removal by the %s moved the person's row of machine_login_revocations by %d, want %d", builds.buildName(remover), wrote, want)
				}
			}
		}

		for round := range 10 {
			for at, build := range both {
				build.call(t, http.MethodPut, listPath(w.projects[1-at].key), "", http.StatusOK)
			}
			requireNoFaults(t, w.readFaults(t, "before the two removals at one time", http.StatusOK, both, first, second))
			answers, errs := make([]httpAnswer, 2), make([]error, 2)
			start := make(chan struct{})
			var removals sync.WaitGroup
			for at, build := range both {
				removals.Go(func() {
					<-start
					answers[at], errs[at] = build.trySend(http.MethodDelete, listPath(w.projects[at].key), "", asUser(dispatchTestLogin))
				})
			}
			close(start)
			removals.Wait()
			for at, build := range both {
				if errs[at] != nil || answers[at].status != http.StatusOK {
					t.Errorf("round %d: the %s answers its removal beside the other's %s (%v), want 200", round, builds.buildName(build), answers[at], errs[at])
				}
			}
			requireNoFaults(t, w.readFaults(t, "after the two removals at one time", http.StatusNotFound, both, first, second))
		}
		t.Logf("10 times: each build took the person off one of two projects at the same time; both answered 200, and both builds answer 404 for both projects")

		migrateSQL(t, builds.database, `insert into spec_check_results
			(project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
			values ($1, 'legion/arch', 'k1', $2, 'digest', 'spec', 'leg', 1, 1, 1, 'pass', '{"_type": "result"}', 'ses-1')`, first.key, checkedCommit)
		migrateSQL(t, builds.database, `insert into spec_check_run_reads
			(repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, results)
			values ('legion/arch', 1, 1, $1, '.github/workflows/spec.yaml', 'push', $2, 'recorded', 1)`, first.key, checkedCommit)
		results, olderReads := w.checkResults(t, previous)
		if now, reads := w.checkResults(t, current); now != results || len(olderReads) != 1 || len(reads) != 0 {
			t.Errorf("the %s answers %s and %d run reads, the current build %s and %d, want the same results, 1 read and none", builds.previousName(), results, len(olderReads), now, len(reads))
		}
		t.Logf("both builds answer the same results: %s", results)

		owedBefore := w.owed(t)
		stop(t, previous, current)
		alone := builds.startPrevious(t, nil)
		only := []*dispatchProcess{alone}
		requireNoFaults(t, w.readFaults(t, "started alone at the end,", http.StatusNotFound, only, first, second))
		if again, reads := w.checkResults(t, alone); again != results || len(reads) != 1 {
			t.Errorf("started alone, the %s answers %s and %d run reads, want %s and 1", builds.previousName(), again, len(reads), results)
		}
		if owed := w.owed(t); owed != owedBefore {
			t.Errorf("the person's row of machine_login_revocations moved from %d to %d while the %s started", owedBefore, owed, builds.previousName())
		}
		alone.call(t, http.MethodPut, listPath(first.key), "", http.StatusOK)
		requireNoFaults(t, w.removalFaults(t, alone, only, first))
		t.Logf("the %s started alone, read every write again and took the person off once more", builds.previousName())

		alone.call(t, http.MethodPut, listPath(first.key), "", http.StatusOK)
		migrateSQL(t, builds.database, `drop table machine_login_revocations cascade`)
		faults := w.removalFaults(t, alone, only, first)
		if len(faults) != 2 {
			t.Errorf("without machine_login_revocations the check reports %d faults, want the refused removal and the read that still answers:\n%s", len(faults), strings.Join(faults, "\n"))
		}
		t.Logf("negative control, without machine_login_revocations, the same check reports:\n%s", strings.Join(faults, "\n"))
		migrateSQL(t, builds.database, `drop table spec_check_run_reads cascade`)
		answer := alone.send(t, http.MethodGet, "/api/v1/projects/"+first.key+"/results?commit="+checkedCommit, "", asUser(dispatchTestLogin))
		if answer.status == http.StatusOK {
			t.Errorf("without spec_check_run_reads the %s still answers %s", builds.previousName(), answer)
		}
		t.Logf("negative control, without spec_check_run_reads, the %s answers the results %s", builds.previousName(), answer)
	})
}
