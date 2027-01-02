//go:build e2e

package daemon

import (
	"fmt"
	"strings"
	"time"
)

// The case group verdict-provenance-carried: the decision Dispatch verification stores at a head
// that a clean merge of main reached names, for each attestation and acceptance it carries from
// the earlier head, that earlier record and the conflict worker's answer as its source, and counts
// neither as a new approval. Its document is
// scripts/e2e/docs/check-states/verdict-provenance-carried.md.
const statesProvenanceGroup = "verdict-provenance-carried"

func init() {
	registerStatesCase(statesCase{
		Name: statesProvenanceGroup, Order: 41, Bound: 30 * time.Minute, Project: "ACME", Repo: statesCarryRepo,
		Stack: []string{statesMergeWindowStack, statesWriterStack},
		Run:   (*statesProof).verdictProvenanceCarried,
	})
}

func (r *statesProof) verdictProvenanceCarried() {
	started := time.Now()
	fmt.Printf("== %s\n", statesProvenanceGroup)
	c := newStatesCarryRig(r)
	if !r.row("carried-disposition", c.carriedDisposition) {
		fmt.Printf("FAIL %s: the row carried-disposition failed\n", statesProvenanceGroup)
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesProvenanceGroup, int(time.Since(started).Seconds()))
}

// carriedDisposition reads, through the stored decision's exported read and the dispatch CLI, the
// decision whose revision the writer's run at H2 names, after a clean merge of main to H2.
func (c *statesCarryRig) carriedDisposition() {
	p := c.open("carried-disposition", "absent", nil)
	defer c.close(p)
	h1 := p.head()
	base := c.moveMain("carried-disposition "+p.issue, nil)
	c.advance(p, c.cleanMerge(h1, base, true))
	h2 := p.head()
	c.carry(p, "k1", h1, statesCarryNoChange)
	c.ci(p, "success")
	d := c.await("h2-pass", p, true, nil, c.carried(p, h1, "forward_merge_only"))
	run := c.awaitRun("h2-run", p, d)
	revision := statesCarryRevision(run.Summary, p.number)
	stored, status, answer := c.read(p, revision)
	if status != 200 || stored.Revision != revision || stored.Head != h2 || run.Head != h2 || stored.Issue == nil || *stored.Issue != p.issue {
		c.fail("exported-read", "the run %d at %.12s names revision %d, whose read is %d %s; want the decision of %s at H2 %.12s",
			run.ID, run.Head, revision, status, answer, p.issue, h2)
	}
	reviewer := fmt.Sprintf("session %s (step %s, plan generation 1)", p.session("reviewer"), p.reviewer)
	architect := fmt.Sprintf("session legion-daemon:%s, acting through %s (task accept, plan generation 1)", c.cfg.Project, p.session("architect"))
	want := []statesCarryRecord{
		{Kind: "attestation", ID: "a/r.1", Commit: h1, Source: reviewer, Detail: "task a, step 1 of task r, pass"},
		{Kind: "attestation", ID: "b/r.1", Commit: h1, Source: reviewer, Detail: "task b, step 1 of task r, pass"},
		{Kind: "acceptance", ID: p.acceptance, Commit: h1, Source: architect, Detail: "role acceptance, passed"},
	}
	for _, record := range want {
		if why := statesProvenanceOf(stored, record, h1); why != "" {
			c.fail("carried-source", "revision %d: %s; %s", revision, why, statesCarryWords(stored))
		}
	}
	for _, record := range stored.Counted {
		if (record.Kind == "attestation" || record.Kind == "acceptance") && record.Commit == h2 {
			c.fail("no-new-approval", "revision %d counts the %s %s at H2 %.12s as a new record: %s", revision, record.Kind, record.ID, h2, statesCarryWords(stored))
		}
	}
	out, code := c.dispatchCLI("verification", "--repo", statesCarryRepo, "--pr", fmt.Sprint(p.number), "--revision", fmt.Sprint(revision))
	lines := strings.Split(strings.TrimSpace(out), "\n")
	carried := fmt.Sprintf(" (carried from %.10s: forward_merge_only)", h1)
	wantLines := []string{
		fmt.Sprintf("counted attestation a/r.1 at %.10s by %s: task a, step 1 of task r, pass%s", h1, reviewer, carried),
		fmt.Sprintf("counted attestation b/r.1 at %.10s by %s: task b, step 1 of task r, pass%s", h1, reviewer, carried),
		fmt.Sprintf("counted acceptance %s at %.10s by %s: role acceptance, passed%s", p.acceptance, h1, architect, carried),
	}
	if code != 0 || len(lines) < 2 || lines[0] != fmt.Sprintf("revision %d", revision) || !strings.Contains(lines[1], fmt.Sprintf("at %.10s", h2)) {
		c.fail("cli-read", "dispatch verification --revision %d exited %d: %s; want revision %d at H2 %.10s first", revision, code, out, revision, h2)
	}
	for _, line := range wantLines {
		if !strings.Contains(out, line+"\n") && !strings.HasSuffix(out, line) {
			c.fail("cli-read", "dispatch verification --revision %d prints no line %q: %s", revision, line, out)
		}
	}
	c.note("carried-disposition: the run %d at H2 %.12s names revision %d, which carries the reviewer's attestations and the architect's acceptance from H1 %.12s by forward_merge_only", run.ID, h2, revision, h1)
}

// statesProvenanceOf answers "" where the decision counts want as a record at from that the worker's
// forward_merge_only answer carries from there.
func statesProvenanceOf(d statesCarryDecision, want statesCarryRecord, from string) string {
	for _, record := range d.Counted {
		if record.Kind != want.Kind || record.ID != want.ID {
			continue
		}
		if record.Commit != want.Commit || record.Source != want.Source || record.Detail != want.Detail ||
			record.Carried == nil || record.Carried.From != from || record.Carried.Answer != "forward_merge_only" {
			return fmt.Sprintf("the %s %s is counted at %.10s by %q: %q, carried %+v; want at %.10s by %q: %q, carried from %.10s by forward_merge_only",
				record.Kind, record.ID, record.Commit, record.Source, record.Detail, record.Carried, want.Commit, want.Source, want.Detail, from)
		}
		return ""
	}
	return fmt.Sprintf("no %s %s is counted", want.Kind, want.ID)
}
