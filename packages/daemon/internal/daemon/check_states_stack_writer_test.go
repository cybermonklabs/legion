//go:build e2e

package daemon

import (
	"slices"
	"strings"
)

// statesWriterStack turns on Dispatch's verification writer for both repositories of the merge
// window's stack part, which must start before it in a case's Stack: DISPATCH_VERIFICATION=on and
// one DISPATCH_VERIFICATION_REPOS entry for each repository, owned by the run's project. The
// window's GitHub stand-in then takes the writer's `Dispatch verification` runs and keeps each write
// (rankWindowGitHub.writes).
const statesWriterStack = "verification-writer"

const statesVerificationCheck = "Dispatch verification"

func init() {
	registerStatesStack(statesWriterStack, startStatesWriter)
}

func startStatesWriter(r *statesProof) {
	if r.windows == nil {
		r.t.Fatalf("the stack part %s needs the stack part %s to start before it", statesWriterStack, statesMergeWindowStack)
	}
	repos := make([]string, 0, len(r.windows))
	for repo := range r.windows {
		repos = append(repos, repo)
	}
	slices.Sort(repos)
	entries := make([]string, 0, len(repos))
	for _, repo := range repos {
		entries = append(entries, repo+"="+r.cfg.Project)
		g := r.windows[repo].github
		g.mu.Lock()
		g.verification = true
		g.mu.Unlock()
	}
	r.dispatchEnv = append(r.dispatchEnv, "DISPATCH_VERIFICATION=on", "DISPATCH_VERIFICATION_REPOS="+strings.Join(entries, ","))
}

// verificationWrites is every create and update of a `Dispatch verification` run at head in repo,
// in the order the stand-in took them.
func (r *statesProof) verificationWrites(repo, head string) []rankCheckWrite {
	g := r.windows[repo].github
	g.mu.Lock()
	defer g.mu.Unlock()
	var writes []rankCheckWrite
	for _, write := range g.writes {
		if write.Name == statesVerificationCheck && write.Head == head {
			writes = append(writes, write)
		}
	}
	return writes
}

// verificationRun is the `Dispatch verification` run GitHub shows at head in repo, the newest one,
// and whether one exists.
func (r *statesProof) verificationRun(repo, head string) (rankCheckRun, bool) {
	g := r.windows[repo].github
	g.mu.Lock()
	defer g.mu.Unlock()
	var newest rankCheckRun
	found := false
	for _, run := range g.verificationRuns {
		if run.Head == head && (!found || run.ID > newest.ID) {
			newest, found = run, true
		}
	}
	return newest, found
}
