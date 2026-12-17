package record

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestRunPermitContinuationRequiresTheCurrentRunInTheWorkflow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	for _, source := range []RunPermitSource{RunPermitAdmission, RunPermitForce} {
		for _, standing := range []phase.Phase{phase.Admitted, phase.Planning, phase.Implementing, phase.Testing,
			phase.Reviewing, phase.Step, phase.Accepting, phase.Retro, phase.Merging, phase.Verifying,
			phase.Held, phase.AwaitingPerson, phase.AwaitingChildren} {
			issue := issueFixture("LEGION-1")
			issue.Phase = standing
			if Continues(issue) {
				t.Fatalf("%s without a permit continues", standing)
			}
			issue.RunPermit = &RunPermit{Generation: issue.Generation, GrantedAt: at, Source: source}
			if !Continues(issue) {
				t.Fatalf("%s with a current %s permit does not continue", standing, source)
			}
			issue.Generation++
			if Continues(issue) {
				t.Fatalf("%s with an earlier generation's permit continues", standing)
			}
		}
	}
	for _, status := range OutOfWorkflowStatuses {
		issue := issueFixture("LEGION-1")
		issue.RunPermit = &RunPermit{Generation: issue.Generation, GrantedAt: at, Source: RunPermitAdmission}
		issue.Status = status
		if Continues(issue) {
			t.Fatalf("status %s continues", status)
		}
	}
	issue := issueFixture("LEGION-1")
	issue.Phase = phase.Done
	issue.RunPermit = &RunPermit{Generation: issue.Generation, GrantedAt: at, Source: RunPermitAdmission}
	if Continues(issue) {
		t.Fatal("phase done continues")
	}
}

func TestRunPermitFirstSlotGrantSurvivesWaitReleaseAndFreshReaders(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-1")
	issue.Phase = phase.Admitted
	at := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	// A whole issue write cannot manufacture permission, even on its first insert.
	issue.RunPermit = &RunPermit{Generation: issue.Generation, GrantedAt: at, Source: RunPermitForce, Owner: "owner", Session: "session"}
	inTx(t, st, func(tx pgx.Tx) { must(t, putIssue(ctx, tx, records, issue)) })
	stale := *readIssue(t, st, records, issue.Key)
	if stale.RunPermit != nil || Continues(stale) {
		t.Fatal("a never-started admitted issue received permission from PutIssue")
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: 0, AdmittedAt: at}))
	})
	want := RunPermit{Generation: issue.Generation, GrantedAt: at, Source: RunPermitAdmission}
	assertPermit := func() {
		t.Helper()
		// NewStore has no state from the writer, and this is a new transaction after commit.
		got := readIssue(t, st, NewStore(), issue.Key)
		if got.RunPermit == nil || *got.RunPermit != want || !Continues(*got) {
			t.Fatalf("the persisted permission = %+v, want %+v and continuation", got.RunPermit, want)
		}
	}
	assertPermit()
	stale.Title = "a copy from before the first grant"
	inTx(t, st, func(tx pgx.Tx) { must(t, putIssue(ctx, tx, records, stale)) })
	assertPermit()
	unlabelled := *readIssue(t, st, records, issue.Key)
	unlabelled.HandedOver = false
	inTx(t, st, func(tx pgx.Tx) { must(t, putIssue(ctx, tx, records, unlabelled)) })
	assertPermit()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ReleaseSlotForWait(ctx, tx, issue.Key, at.Add(time.Hour)))
	})
	assertPermit()
	if got := readIssue(t, st, records, issue.Key); got.ReleasedForWaitAt == nil || !got.ReleasedForWaitAt.Equal(at.Add(time.Hour)) {
		t.Fatalf("the wait release mark = %v, want %s", got.ReleasedForWaitAt, at.Add(time.Hour))
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: 1, AdmittedAt: at.Add(2 * time.Hour)}))
		must(t, records.ClearReleasedForWait(ctx, tx, issue.Key))
		must(t, records.ReleaseSlot(ctx, tx, issue.Key))
	})
	assertPermit()
	// Phase changes, a wait on a person or children, a hold and a send-back all
	// keep the run's permission, with no slot remaining in the database.
	for _, standing := range []phase.Phase{phase.Planning, phase.Implementing, phase.AwaitingPerson, phase.AwaitingChildren,
		phase.Held, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging, phase.Verifying, phase.Implementing} {
		written := *readIssue(t, st, records, issue.Key)
		written.Phase = standing
		written.Hold, written.Awaiting, written.ChildrenWait = nil, nil, nil
		switch standing {
		case phase.Held:
			written.Hold = &Hold{From: phase.Implementing}
		case phase.AwaitingPerson:
			written.Awaiting = &Awaiting{Ask: "ask-person"}
		case phase.AwaitingChildren:
			written.ChildrenWait = &ChildrenWait{Start: phase.Implementing, Task: "continue the work", Reason: "open child", Since: at}
		}
		inTx(t, st, func(tx pgx.Tx) { must(t, putIssue(ctx, tx, records, written)) })
		assertPermit()
	}
	inTx(t, st, func(tx pgx.Tx) {
		slots, err := records.Slots(ctx, tx)
		must(t, err)
		if len(slots) != 0 {
			t.Fatalf("the released run holds slots %v", slots)
		}
	})
}

func TestRunPermitForceAttributionAndGenerationFencedWriters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	for n, grant := range []struct {
		name    string
		session string
	}{
		{"owner only", ""},
		{"proved session", "request-session"},
	} {
		t.Run(grant.name, func(t *testing.T) {
			issue := issueFixture(fmt.Sprintf("LEGION-%d", n+1))
			force := RunPermit{Generation: issue.Generation, GrantedAt: at, Source: RunPermitForce, Owner: "credential-owner", Session: grant.session}
			inTx(t, st, func(tx pgx.Tx) {
				must(t, putIssue(ctx, tx, records, issue))
				written, err := records.GrantRunPermit(ctx, tx, issue.Key, force)
				must(t, err)
				if !written {
					t.Fatal("the force permission was not granted")
				}
			})
			stale := *readIssue(t, st, NewStore(), issue.Key)
			if got := stale.RunPermit; got == nil || *got != force || !Continues(stale) {
				t.Fatalf("the persisted force permission = %+v, want %+v and continuation", got, force)
			}
			admission := RunPermit{Generation: issue.Generation, GrantedAt: at.Add(time.Hour), Source: RunPermitAdmission}
			inTx(t, st, func(tx pgx.Tx) {
				for _, permit := range []RunPermit{admission, force} {
					written, err := records.GrantRunPermit(ctx, tx, issue.Key, permit)
					must(t, err)
					if written {
						t.Fatalf("duplicate grant %+v replaced a live force permission", permit)
					}
				}
				must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: n, AdmittedAt: at.Add(2 * time.Hour)}))
				must(t, records.ClearRunPermit(ctx, tx, issue.Key, issue.Generation-1))
				wrongRun := force
				wrongRun.Generation++
				written, err := records.GrantRunPermit(ctx, tx, issue.Key, wrongRun)
				must(t, err)
				if written {
					t.Fatal("a future generation received permission")
				}
				written, err = records.GrantRunPermit(ctx, tx, "LEGION-999", force)
				must(t, err)
				if written {
					t.Fatal("an absent issue received permission")
				}
			})
			if got := readIssue(t, st, NewStore(), issue.Key).RunPermit; got == nil || *got != force {
				t.Fatalf("the force permission after admission and a stale clear = %+v, want %+v", got, force)
			}
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.ClearRunPermit(ctx, tx, issue.Key, issue.Generation))
				must(t, putIssue(ctx, tx, records, stale))
			})
			if got := readIssue(t, st, records, issue.Key); got.RunPermit != nil || Continues(*got) {
				t.Fatalf("a stale whole issue write restored a cleared permission: %+v", got.RunPermit)
			}
			issue.Generation++
			force.Generation = issue.Generation
			if force.Session != "" {
				force.Session = "next-session"
			}
			inTx(t, st, func(tx pgx.Tx) {
				must(t, putIssue(ctx, tx, records, issue))
				written, err := records.GrantRunPermit(ctx, tx, issue.Key, force)
				must(t, err)
				if !written {
					t.Fatal("the next run received no permission")
				}
				must(t, records.ClearRunPermit(ctx, tx, issue.Key, issue.Generation-1))
			})
			if got := readIssue(t, st, records, issue.Key).RunPermit; got == nil || *got != force {
				t.Fatalf("a late clear changed the next run's permission: %+v", got)
			}
		})
	}
}

func TestRunPermitGrantRequiresCompleteAttribution(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-1")
	at := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, putIssue(ctx, tx, records, issue))
		for _, permit := range []RunPermit{
			{Generation: issue.Generation, Source: RunPermitAdmission},
			{Generation: issue.Generation, GrantedAt: at, Source: "other"},
			{Generation: issue.Generation, GrantedAt: at, Source: RunPermitAdmission, Owner: "owner"},
			{Generation: issue.Generation, GrantedAt: at, Source: RunPermitAdmission, Session: "session"},
			{Generation: issue.Generation, GrantedAt: at, Source: RunPermitForce},
			{Generation: issue.Generation, GrantedAt: at, Source: RunPermitForce, Session: "session"},
			{Generation: ^uint64(0), GrantedAt: at, Source: RunPermitAdmission},
		} {
			if written, err := records.GrantRunPermit(ctx, tx, issue.Key, permit); err == nil || written {
				t.Fatalf("invalid grant %+v = %t, %v, want false and an error", permit, written, err)
			}
		}
	})
	if got := readIssue(t, st, records, issue.Key).RunPermit; got != nil {
		t.Fatalf("invalid grants left permission %+v", got)
	}
}

func TestRunPermitEndsOnWorkflowExitAndGenerationChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	changes := []struct {
		name   string
		change func(*Issue)
	}{
		{"phase done", func(issue *Issue) { issue.Phase = phase.Done }},
		{"generation", func(issue *Issue) { issue.Generation++ }},
	}
	for _, status := range OutOfWorkflowStatuses {
		changes = append(changes, struct {
			name   string
			change func(*Issue)
		}{status, func(issue *Issue) { issue.Status = status }})
	}
	for n, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			issue := issueFixture(fmt.Sprintf("LEGION-%d", n+1))
			inTx(t, st, func(tx pgx.Tx) {
				must(t, putIssue(ctx, tx, records, issue))
				must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: n, AdmittedAt: at}))
			})
			stale := *readIssue(t, st, records, issue.Key)
			ended := stale
			change.change(&ended)
			inTx(t, st, func(tx pgx.Tx) { must(t, putIssue(ctx, tx, records, ended)) })
			if got := readIssue(t, st, records, issue.Key); got.RunPermit != nil || Continues(*got) {
				t.Fatalf("ended run retains permission %+v", got.RunPermit)
			}
			if change.name != "generation" {
				inTx(t, st, func(tx pgx.Tx) {
					written, err := records.GrantRunPermit(ctx, tx, issue.Key, *stale.RunPermit)
					must(t, err)
					if written {
						t.Fatal("an ended run received a new permission")
					}
					must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: n, AdmittedAt: at.Add(time.Hour)}))
				})
				if got := readIssue(t, st, records, issue.Key).RunPermit; got != nil {
					t.Fatalf("a slot grant permitted an ended run: %+v", got)
				}
			}
			inTx(t, st, func(tx pgx.Tx) { must(t, putIssue(ctx, tx, records, stale)) })
			if got := readIssue(t, st, records, issue.Key); got.RunPermit != nil || Continues(*got) {
				t.Fatalf("a stale pre-exit copy restored permission %+v", got.RunPermit)
			}
		})
	}
}

func TestRunPermitGenerationClearsIncludeUnchangedTreeMembers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	for n, kind := range []string{"issue", "tree", "change"} {
		t.Run(kind, func(t *testing.T) {
			root := issueFixture(fmt.Sprintf("LEGION-%d", 10*n+1))
			child := issueFixture(fmt.Sprintf("LEGION-%d", 10*n+2))
			child.Tree, child.Parent = root.Key, &root.Key
			inTx(t, st, func(tx pgx.Tx) {
				for _, issue := range []Issue{root, child} {
					must(t, putIssue(ctx, tx, records, issue))
					written, err := records.GrantRunPermit(ctx, tx, issue.Key, RunPermit{Generation: issue.Generation, GrantedAt: at, Source: RunPermitAdmission})
					must(t, err)
					if !written {
						t.Fatal("the fixture's permission was not written")
					}
				}
			})
			stale := *readIssue(t, st, records, child.Key)
			inTx(t, st, func(tx pgx.Tx) {
				switch kind {
				case "issue":
					_, err := records.ClearGeneration(ctx, tx, child, forgetNothing)
					must(t, err)
				case "tree":
					root.Generation++
					must(t, putIssue(ctx, tx, records, root))
					_, err := records.ClearTreeGeneration(ctx, tx, root.Key, root.Generation-1, forgetNothing)
					must(t, err)
				case "change":
					must(t, records.ClearChangeGeneration(ctx, tx, child.Key, child.Generation))
				}
				must(t, putIssue(ctx, tx, records, stale))
			})
			if got := readIssue(t, st, records, child.Key); got.Generation != child.Generation || got.RunPermit != nil || Continues(*got) {
				t.Fatalf("the cleared member = generation %d, permission %+v; want unchanged generation %d and no permission", got.Generation, got.RunPermit, child.Generation)
			}
			rootAfter := readIssue(t, st, records, root.Key)
			if kind == "tree" && rootAfter.RunPermit != nil || kind != "tree" && !Continues(*rootAfter) {
				t.Fatalf("%s clear left the root's permission %+v", kind, rootAfter.RunPermit)
			}
		})
	}
}
