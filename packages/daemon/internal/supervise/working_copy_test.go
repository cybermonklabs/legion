package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func workingCopyTask(dir string) string {
	return "Working copy: branch legion/LEGION-209, directory " + dir +
		".\nContinue Workflow. Issue: LEGION-209. Phase: implementing. Implement the plan."
}

const (
	leftDirectory  = "/workspace/acme/widgets/LEGION-209"
	movedDirectory = "/workspace/zeta/tools/LEGION-209"
)

func TestTheTextOfAStartNamesTheWorkingCopyAsItIsNow(t *testing.T) {
	t.Parallel()
	ordered := workingCopyTask(leftDirectory)
	step := StartTask{Task: ordered, Phase: phase.Implementing, Generation: 1}
	for name, tc := range map[string]struct {
		task  StartTask
		fails bool
		asked int
		want  string
	}{
		"the task of a phase": {task: step, asked: 1, want: workingCopyTask(movedDirectory)},
		"the task of a retro after a close, which names no phase": {
			task: StartTask{Task: ordered, Generation: 1, RetroRun: 1}, asked: 1, want: workingCopyTask(movedDirectory)},
		"a task of no phase":                 {task: StartTask{Task: ordered}, want: ordered},
		"news alone":                         {task: StartTask{Task: ordered, Phase: phase.Implementing, Generation: 1, NewsOnly: true}, want: ordered},
		"a working copy that cannot be read": {task: step, fails: true, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			var asked []string
			h.deps.WorkingCopy = func(_ context.Context, _ Claim, text string) (string, error) {
				asked = append(asked, text)
				if tc.fails {
					return "", errBoom
				}
				return workingCopyTask(movedDirectory), nil
			}
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)

			task, why, err := h.m.StartTaskHolds(h.ctx, tc.task, true)

			if len(asked) != tc.asked || (tc.asked == 1 && asked[0] != ordered) {
				t.Fatalf("the working copy was asked for with %q, want %d times with the ordered text", asked, tc.asked)
			}
			if (err != nil) != tc.fails || why != "" || task.Task != tc.want {
				t.Fatalf("the start answered %q, %q, %v; want %q and an error: %t", task.Task, why, err, tc.want, tc.fails)
			}
		})
	}
}
func repositoryText(repository *ghrepo.Repository) string {
	switch {
	case repository == nil:
		return "none recorded"
	case repository.IsZero():
		return "the zero Repository"
	}
	return repository.String()
}

func TestALaunchRecordsTheRepositoryItsProcessWorks(t *testing.T) {
	t.Parallel()
	acme, zeta := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("zeta/tools")
	launched := func(t *testing.T, repository ghrepo.Repository, place func(h *harness)) *harness {
		t.Helper()
		h := newBareHarness(t)
		h.specs.names(repository)
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		place(h)
		h.start(queuedClaim())
		h.launch()
		return h
	}
	wantWorking := func(t *testing.T, h *harness, want *ghrepo.Repository) {
		t.Helper()
		for _, read := range []struct {
			what string
			c    Claim
		}{{"the claim", h.claim()}, {"the claim the store holds", h.store.load(h.token)}} {
			got := read.c.WorkingRepository
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("%s records the working repository %s, want %s", read.what, repositoryText(got), repositoryText(want))
			}
		}
	}
	nothing := func(*harness) {}

	t.Run("a runtime whose processes share no place records the spec's repository", func(t *testing.T) {
		h := launched(t, acme, nothing)
		wantWorking(t, h, &acme)
	})

	t.Run("the place's own repository comes before the spec's", func(t *testing.T) {
		h := launched(t, zeta, func(h *harness) { h.rt.ScriptPodRepository(h.token, acme.String()) })
		wantWorking(t, h, &acme)
		if asked := h.wantCalls("PodRepository", 1)[0].Pod; asked.Locator == nil || asked.Locator.Incarnation != h.locator().Incarnation {
			t.Fatalf("the launch asked the runtime about %+v, want the process it launched, %s", asked, h.locator().Incarnation)
		}
	})

	t.Run("a runtime that cannot answer leaves the spec's repository, said at Warn", func(t *testing.T) {
		h := launched(t, zeta, func(h *harness) { h.rt.FailPodRepository(errors.New("the cluster did not answer")) })
		wantWorking(t, h, &zeta)
		if lines := h.logs.lines("level=WARN", "did not say which repository", "specRepository=zeta/tools", "the cluster did not answer"); len(lines) != 1 {
			t.Fatalf("logged %v, want one warning naming the spec's repository and the runtime's error", lines)
		}
	})

	t.Run("a launch that names no repository records the zero Repository", func(t *testing.T) {
		h := launched(t, ghrepo.Repository{}, nothing)
		wantWorking(t, h, &ghrepo.Repository{})
	})

	t.Run("the let-go that clears the locator clears it, and the next launch records its own", func(t *testing.T) {
		h := launched(t, acme, nothing)
		h.reach(StateReady)
		wantWorking(t, h, &acme)

		h.must(RequestEnd{Claim: h.token})
		h.wantState(StateQueued)
		if loc := h.claim().Locator; loc != nil {
			t.Fatalf("the suspended claim records the process %+v, want none: the case's own premise", loc)
		}
		wantWorking(t, h, nil)

		h.specs.names(zeta)
		h.must(RequestSpawn{Claim: h.token, Exempt: true})
		h.wantState(StateLaunching)
		wantWorking(t, h, &zeta)
	})
}
