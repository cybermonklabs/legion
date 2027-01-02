package supervise

import (
	"errors"
	"regexp"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type workingCopyAnswer struct {
	mu    sync.Mutex
	dir   string
	err   error
	asked []string
}

var directoryClause = regexp.MustCompile(`, directory [^ \n]+\.`)

func (r *workingCopyAnswer) moves(dir string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dir, r.err = dir, err
}

func (r *workingCopyAnswer) askedAbout() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asked...)
}

func workingCopyTask(dir string) string {
	return "Working copy: branch legion/LEGION-209, directory " + dir +
		".\nContinue Workflow. Issue: LEGION-209. Phase: implementing. Implement the plan."
}

const (
	leftDirectory  = "/workspace/acme/widgets/LEGION-209"
	movedDirectory = "/workspace/zeta/tools/LEGION-209"
)

func TestEverySendOfAPhaseTaskNamesTheWorkingCopyTheAnswerGivesAtThatSend(t *testing.T) {
	t.Parallel()
	ready := func(t *testing.T, answer *workingCopyAnswer) *harness {
		h := newBareHarness(t)
		h.deps.WorkingCopy = answer.answer
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		return h
	}
	_ = func(t *testing.T, h *harness, sent string) {
		t.Helper()
		if want := workingCopyTask(movedDirectory); sent != want {
			t.Fatalf("the worker was sent %q, naming the directory the task was composed for; want %q", sent, want)
		}
	}

	t.Run("a task composed for another directory is sent naming the directory the answer names at its send", func(t *testing.T) {
		answer := &workingCopyAnswer{dir: movedDirectory}
		_ = ready(t, answer)
	})

	t.Run("a task sent before the answer moved is sent again naming the directory it names then", func(t *testing.T) {
		answer := &workingCopyAnswer{dir: leftDirectory}
		h := ready(t, answer)
		h.conn.FailPrompt(errors.New("the stream to the shim closed"))
		h.wantBudgets(Budgets{})

		answer.moves(movedDirectory, nil)
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive)
	})

	t.Run("an answer that fails sends nothing and drops nothing", func(t *testing.T) {
		answer := &workingCopyAnswer{err: errors.New("the news the task held does not decode")}
		h := ready(t, answer)
		h.wantBudgets(Budgets{})

		answer.moves(movedDirectory, nil)
		h.observe(runtime.Alive)
	})

	t.Run("the task of a retro after a close, which names no phase, is sent naming the directory the answer names at its send", func(t *testing.T) {
		answer := &workingCopyAnswer{dir: movedDirectory}
		_ = ready(t, answer)
	})

	t.Run("a task of no phase is sent as it was queued", func(t *testing.T) {
		answer := &workingCopyAnswer{dir: movedDirectory}
		_ = ready(t, answer)
		if asked := answer.askedAbout(); len(asked) != 0 {
			t.Fatalf("the send asked about %v, want nothing asked of a task of no phase", asked)
		}
	})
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
