package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestProjectReleasePredictsOnlyTheCurrentProductionChecksWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		older, named bool
	}{
		{name: "current owner"},
		{name: "older generation", older: true},
		{name: "another worker of the same role", named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckRig(t)
			issue, check := lookBootChild(), lookBootCheck()
			seedAt(t, rig.pool, lookBootRoot(), phase.Implementing)
			at := phase.Done
			if tc.named {
				at = phase.Testing
			}
			seedAt(t, rig.pool, issue, at)
			check = lookBootOwnIDOf(check)
			check.Generation = issue.Generation
			if tc.older {
				check.Generation--
			}
			check.OpenedGeneration = check.Generation
			putProductionCheck(t, rig.pool, check)
			ordinary, err := claim.NewToken("legion", issue.Key, check.Role)
			if err != nil {
				t.Fatal(err)
			}
			owner := ordinary
			if tc.named {
				owner, err = claim.AgentToken("legion", issue.Key, "alternate-tester")
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if tc.named {
					runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
					if err != nil {
						return err
					}
					if len(runs) != 1 || runs[0].Role != check.Role || runs[0].Claim != ordinary {
						return fmt.Errorf("the fixture did not open the ordinary tester run: %+v", runs)
					}
					prior := runs[0]
					if _, ended, err := records.EndRun(ctx, tx, prior.Ref, ""); err != nil || !ended {
						return fmt.Errorf("end original tester run: ended %t: %v", ended, err)
					}
					kept := prior.Kept
					kept.ID += "-alternate"
					kept.Agent = string(owner)
					started := prior.StartedAt.Add(time.Second)
					kept.StartedAt = &started
					alternate, err := records.StartRun(ctx, tx, prior.Ref.Task(), prior.Ref.Place().TaskPlace(), record.RunStart{
						Claim: owner, StartedAt: started, Entry: prior.Entry,
						Record: func(record.StepRef) record.StepRecord { return kept },
					})
					if err != nil {
						return err
					}
					if _, ended, err := records.EndRun(ctx, tx, alternate.Ref, ""); err != nil || !ended {
						return fmt.Errorf("end alternate tester run: ended %t: %v", ended, err)
					}
					if _, err := tx.Exec(ctx, `update issues set phase = 'done', status = 'done', dispatch_status = 'done' where key = $1`, issue.Key); err != nil {
						return err
					}
					if got, err := record.CheckWorker(ctx, records, tx, issue.Key, issue.Project, check); err != nil || got != owner {
						return fmt.Errorf("the check reads owner %q, %v, want alternate %s", got, err, owner)
					}
				}
				forecast := func(token claim.Token, want bool) error {
					start, err := OutOfWorkflowStartOf(ctx, records, tx, issue, token, check.Role, rig.clock.Now())
					if err != nil {
						return err
					}
					if start.Starts() != want || (start.Look != nil) != want || want && start.Look.CurrentLookID() != check.CurrentLookID() {
						return fmt.Errorf("release forecast for %s: %+v, want current look %t", token, start, want)
					}
					return nil
				}
				if err := forecast(ordinary, !tc.older && !tc.named); err != nil {
					return err
				}
				if tc.named {
					return forecast(owner, true)
				}
				return nil
			})
		})
	}
}
