//go:build e2e

package daemon

import (
	"slices"
	"strings"
)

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
