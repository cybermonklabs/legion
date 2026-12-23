package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (h *mergeBotRuntime) seedEngineAcceptanceTwin(oldSecondHead string) {
	h.t.Helper()
	if _, err := h.database.Pool.Exec(h.t.Context(), `insert into work_records(issue_key,record_revision) values ('ACME-1',1)`); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.database.Pool.Exec(h.t.Context(), `insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests)
		values ('ACME-1',1,1,'Two original tasks',jsonb_build_array(
		    jsonb_build_object('repo',$1::text,'number',1,'task_id','first','carrier_issue','ACME-1'),
		    jsonb_build_object('repo',$1::text,'number',2,'task_id','second','carrier_issue','ACME-1')))`, runtimeRepo); err != nil {
		h.t.Fatal(err)
	}
	for _, row := range []struct {
		number         int
		task, accepted string
	}{{1, "first", h.pulls[0].Head}, {2, "second", oldSecondHead}} {
		if _, err := h.database.Pool.Exec(h.t.Context(), `insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue)
			values ($1,$2,'ACME-1',$3,'ACME-1')`, runtimeRepo, row.number, row.task); err != nil {
			h.t.Fatal(err)
		}
		if _, err := h.database.Pool.Exec(h.t.Context(), `insert into work_acceptance_receipts(evidence_id,issue_key,task_id,repo,number,
			accepted_commit,work_round,run_epoch,mode_epoch,author) values ($1,'ACME-1',$2,$3,$4,$5,1,1,1,'{"kind":"session","id":"architect"}')`,
			uuid.NewString(), row.task, runtimeRepo, row.number, row.accepted); err != nil {
			h.t.Fatal(err)
		}
	}
}

func TestMergeBotStagesAndLandsOnlyTheCurrentEngineAcceptance(t *testing.T) {
	for _, mode := range []string{"stage", "land"} {
		t.Run(mode, func(t *testing.T) {
			h := startMergeBotRuntime(t, mode, runtimeScenario{Name: "engine-acceptance-" + mode, OneIssue: true, Pulls: 2, Members: 2, EngineAcceptanceTwin: true})
			var group mergebot.Group
			testwait.Until(t, "both engine-bound pull requests to be judged", func() (withOutput[string], bool) {
				g, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), runtimeRepo)
				group = g
				return readWith(fmt.Sprintf("%+v %v", g, err), h.process.Output), err == nil && found && len(g.Members)+len(g.LeftOut) == 2
			})
			if len(group.Members) != 1 || group.Members[0].Number != 1 || len(group.LeftOut) != 1 ||
				group.LeftOut[0].Number != 2 || group.LeftOut[0].Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
				t.Fatalf("the bot did not separate the two acceptances: %+v", group)
			}
			staging := h.awaitStagingMembers("only the current task's accepted head to pass staging", 1, func(s mergebot.Staging) bool { return s.Verdict == mergebot.StagingPassed })
			if len(staging.Members) != 1 || staging.Members[0].Number != 1 || staging.Members[0].Head != h.pulls[0].Head {
				t.Fatalf("staging was not restricted to original accepted work: %+v", staging.Members)
			}
			if mode == "land" {
				landed := h.awaitLanded(staging)
				if len(landed) != 1 || landed[0].Number != 1 || landed[0].Head != h.pulls[0].Head {
					t.Fatalf("landing was not restricted to original accepted work: %+v", landed)
				}
			}
			for _, call := range h.recorder.all() {
				path, _, _ := strings.Cut(call.URL, "?")
				if call.Method == http.MethodPut && runtimeMergePath.MatchString(path) && (mode == "stage" || !strings.HasSuffix(path, "/1/merge")) {
					t.Fatalf("unexpected merge request in %s mode: %s", mode, path)
				}
			}
		})
	}
}
