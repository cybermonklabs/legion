package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestRigDaemonCaseRepository: the label daemon of a rebuilt case runs over a GitHub stand-in of
// the case's own repository (rig_daemon_live_test.go, newRigDaemonLive: repository
// world.Repository), and the walk to the case's moment then reads the pull request the rig seeded.
// That record must name the same repository. Seeded as stepRecordsPullRequest's liveRepo
// (acme/widgets), the daemon's reads of the pull request go to GET /repos/acme/widgets/pulls/<n>,
// which the stand-in answers 404, so the walk cannot finish its review step.
func TestRigDaemonCaseRepository(t *testing.T) {
	t.Parallel()
	const repository = "example-org/case-repo"
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	standIn := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: doneByChecksBaseCommit, pullTitle: doneByChecksTitle, repositoryID: doneByChecksRepoNodeID,
		pullLabels: []any{map[string]any{"name": "non-task"}}, repository: repository,
	})
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: standIn.url})
	r := rigDaemonOver(t, proof, dispatch, standIn, rigDaemonWorld{
		issue: doneByChecksIssue, title: doneByChecksTitle, number: doneByChecksPull, head: stepRecordsHead, base: "main", steps: rigDaemonSteps,
	})
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Rig daemon"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": repository}, http.StatusOK, nil)
	handed, spec := r.seedRigDispatch(rigWorldFile{})
	r.built = &built{}
	o := fakeRuntime(r.rt, r.built)
	r.start(o, handed, spec)

	var seeded string
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		pull, err := r.records.PullRequestByNumber(ctx, tx, repository, r.number)
		if err != nil || pull == nil {
			return err
		}
		seeded = pull.Repo
		return nil
	}); err != nil {
		t.Fatalf("read the pull request of %s: %v", r.key, err)
	}
	if seeded != repository {
		t.Fatalf("the rig seeded the pull request of %s in %q, want the case's repository %q", r.key, seeded, repository)
	}

	r.passSteps(0, len(rigDaemonSteps))
	if got := r.issueRow(r.key).Phase; got != phase.Retro {
		t.Fatalf("after the walk %s stands in %q, want retro", r.key, got)
	}
}

// TestRigDaemonCaseStackedBase: a rebuilt merge-stacked case (W8) is a merger in merging whose pull
// request is based on the branch of another issue's open pull request. The label daemon reads a
// merge into that base as no merge of the issue only when its store records the branch as the
// head of another issue's pull request (workflow's Engine.OtherIssueBase), which is why
// TestAMergeIntoAStackedBaseClosesNothing seeds that issue and its pull request first. The rig
// seeded the case's own pull request alone, so a run could pass the scorer and still meet a daemon
// that reads the merge as the issue's own and moves the issue on to its close. world.json's case
// records the base: the other issue, its pull request's number and head, and the record each was
// read from. The test reads
// the world with readRigWorld, as TestRigDaemonLive does, and builds the rig from it as
// newRigDaemonLive does, over the fake runtime rather than a pane. Before any step, the store must
// record that pull request in the case's repository, its head branch the case's base branch and
// its head the commit the case records. The merge then leaves the issue in merging with no merge
// snapshot of its own, its pull request recorded merged into another issue's branch, and one
// notice to an architect.
func TestRigDaemonCaseStackedBase(t *testing.T) {
	t.Parallel()
	// The recorded base. Its head is a commit after the case's base commit: the case's pull request
	// took its base commit before the base issue's branch moved on.
	const (
		repository = "example-org/case-repo"
		baseIssue  = "ACME-0"
		baseBranch = "legion/ACME-0"
		baseNumber = 40
		baseHead   = "ba5e4ead00000000000000000000000000000000"
	)
	worldJSON := fmt.Sprintf(`{"daemon": "label", "scenario": "forward-only", "world": "merge-stacked",
	"role": "merger", "moment": "merging", "issue": %q, "title": %q, "parent": %q,
	"steps": ["implementer", "reviewer", "acceptance:owner"], "repository": %q, "pull": 42, "passes": [], "item": 1,
	"case": {"id": "W8-01-example", "source": "example", "commit": %q, "headCommit": %q,
		"baseCommit": %q, "baseBranch": %q, "headBranch": "legion/ACME-1", "capturedStatus": "retro",
		"baseIssue": %q, "baseNumber": %d, "baseHead": %q, "baseSource": %q}}`,
		doneByChecksIssue, doneByChecksTitle, baseIssue, repository, stepRecordsHead, stepRecordsHead,
		doneByChecksBaseCommit, baseBranch, baseIssue, baseNumber, baseHead, "gh pr list --head "+baseBranch)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "world.json"), []byte(worldJSON), 0o600); err != nil {
		t.Fatalf("write world.json: %v", err)
	}
	world, err := readRigWorld(dir)
	if err != nil {
		t.Fatalf("read the rebuilt merge-stacked world: %v", err)
	}

	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	standIn := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: world.Case.BaseCommit, pullTitle: world.Title, repositoryID: doneByChecksRepoNodeID,
		pullLabels: []any{map[string]any{"name": "non-task"}}, repository: world.Repository,
	})
	standIn.refs[world.Case.BaseBranch] = world.Case.BaseCommit
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: standIn.url})
	r := rigDaemonOver(t, proof, dispatch, standIn, rigDaemonWorld{
		issue: world.Issue, title: world.Title, number: world.Pull, head: world.Case.HeadCommit, base: world.Case.BaseBranch, steps: world.Steps,
	})
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Rig daemon"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": world.Repository}, http.StatusOK, nil)
	handed, spec := r.seedRigDispatch(world)
	r.built = &built{}
	o := fakeRuntime(r.rt, r.built)
	r.configureMoment(&o, world)
	r.start(o, handed, spec)

	var bases []record.PullRequest
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		bases, err = r.records.OpenPullRequestRowsOnBranch(ctx, tx, world.Repository, world.Case.BaseBranch)
		return err
	}); err != nil {
		t.Fatalf("read the open pull requests on %s of %s: %v", world.Case.BaseBranch, world.Repository, err)
	}
	if len(bases) != 1 {
		t.Fatalf("the daemon's store records %d open pull requests on %s of %s, want %s's #%d at %s alone, as world.json's case records it: "+
			"without it the merge of %s's #%d into %s reads as %s's own merge",
			len(bases), world.Case.BaseBranch, world.Repository, baseIssue, baseNumber, baseHead, r.key, r.number, world.Case.BaseBranch, r.key)
	}
	base := bases[0]
	if base.Issue != baseIssue || base.Number != baseNumber || base.HeadSHA != baseHead {
		t.Fatalf("the daemon's store records %s's #%d at %s on %s of %s, want %s's #%d at %s as world.json's case records it",
			base.Issue, base.Number, base.HeadSHA, world.Case.BaseBranch, world.Repository, baseIssue, baseNumber, baseHead)
	}

	r.transfer(world, nil)
	recordOutboxWrites(t, r.st.Pool())
	commit := r.merge()
	r.wantPhaseAfter("the stacked merge", phase.Merging)
	if got := outboxWrites(t, r.st.Pool(), r.key, record.OutboxKindDispatchStatus); got != 0 {
		t.Fatalf("the stacked merge wrote %d Dispatch status rows for %s, want none", got, r.key)
	}
	r.wantStackedMerge(commit)
	r.wantStackedMergeNotice()
}

// TestRigDaemonCaseStackedSiblingBase: the base of a real merge-stacked case is mostly the open
// pull request of a sibling, an issue that is neither the case's own nor any of its ancestors,
// which the run's Dispatch need not hold and the rig's seed holds no row of. pull_requests.issue
// references issues(key), so the seed records that issue before its pull request (seedAt): done,
// in a tree of its own, under no parent and handed to no one. Before any step the store must hold
// both, the pull request as world.json's case records it, and through the walk and the merge the
// daemon must launch nothing of that issue and leave it done. The merge into its branch is then no
// merge of the case's issue, as in TestRigDaemonCaseStackedBase.
func TestRigDaemonCaseStackedSiblingBase(t *testing.T) {
	t.Parallel()
	const (
		repository = "example-org/case-repo"
		parent     = "ACME-0"
		baseIssue  = "ACME-2"
		baseBranch = "legion/ACME-2"
		baseNumber = 43
	)
	baseHead := "51b1" + strings.Repeat("0", 36)
	worldJSON := fmt.Sprintf(`{"daemon": "label", "scenario": "forward-only", "world": "merge-stacked",
	"role": "merger", "moment": "merging", "issue": %q, "title": %q, "parent": %q,
	"steps": ["implementer", "reviewer", "acceptance:owner"], "repository": %q, "pull": 42, "passes": [], "item": 1,
	"case": {"id": "W8-02-example", "source": "example", "commit": %q, "headCommit": %q,
		"baseCommit": %q, "baseBranch": %q, "headBranch": "legion/ACME-1", "capturedStatus": "retro",
		"baseIssue": %q, "baseNumber": %d, "baseHead": %q, "baseSource": %q}}`,
		doneByChecksIssue, doneByChecksTitle, parent, repository, stepRecordsHead, stepRecordsHead,
		doneByChecksBaseCommit, baseBranch, baseIssue, baseNumber, baseHead,
		"gh pr view 43 at the cut: OPEN, its head "+baseBranch+", its body names "+baseIssue)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "world.json"), []byte(worldJSON), 0o600); err != nil {
		t.Fatalf("write world.json: %v", err)
	}
	world, err := readRigWorld(dir)
	if err != nil {
		t.Fatalf("read the rebuilt merge-stacked world: %v", err)
	}

	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	standIn := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: world.Case.BaseCommit, pullTitle: world.Title, repositoryID: doneByChecksRepoNodeID,
		pullLabels: []any{map[string]any{"name": "non-task"}}, repository: world.Repository,
	})
	standIn.refs[world.Case.BaseBranch] = world.Case.BaseCommit
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: standIn.url})
	r := rigDaemonOver(t, proof, dispatch, standIn, rigDaemonWorld{
		issue: world.Issue, title: world.Title, number: world.Pull, head: world.Case.HeadCommit, base: world.Case.BaseBranch, steps: world.Steps,
	})
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Rig daemon"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": world.Repository}, http.StatusOK, nil)
	handed, spec := r.seedRigDispatch(world)
	if len(r.world.ancestors) != 1 || r.world.ancestors[0].Key != parent {
		t.Fatalf("the rig filed the ancestors %+v of %s, want its parent %s alone, which is not the base's issue %s", r.world.ancestors, r.key, parent, baseIssue)
	}
	r.built = &built{}
	o := fakeRuntime(r.rt, r.built)
	r.configureMoment(&o, world)
	r.start(o, handed, spec)

	var bases []record.PullRequest
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		bases, err = r.records.OpenPullRequestRowsOnBranch(ctx, tx, world.Repository, baseBranch)
		return err
	}); err != nil {
		t.Fatalf("read the open pull requests on %s of %s: %v", baseBranch, world.Repository, err)
	}
	if len(bases) != 1 || bases[0].Issue != baseIssue || bases[0].Number != baseNumber || bases[0].HeadSHA != baseHead || bases[0].State != record.PullRequestOpen {
		t.Fatalf("the daemon's store records %+v open on %s of %s, want %s's #%d open at %s alone, as world.json's case records it",
			bases, baseBranch, world.Repository, baseIssue, baseNumber, baseHead)
	}
	sibling := func(when string) {
		t.Helper()
		row := r.issueRow(baseIssue)
		under := "none"
		if row.Parent != nil {
			under = *row.Parent
		}
		if row.Phase != phase.Done || row.Tree != baseIssue || row.Parent != nil || row.HandedOver {
			t.Fatalf("%s, the store holds %s in %s, in tree %s under parent %s, handed over %t; want it done in a tree of its own, under no parent, handed to no one",
				when, baseIssue, row.Phase, row.Tree, under, row.HandedOver)
		}
		for _, call := range r.rt.Calls() {
			if call.Spec.Issue == baseIssue {
				t.Fatalf("%s, the daemon made a %s of %s, an issue of a base pull request that Legion does not work", when, call.Method, call.Spec.Claim)
			}
		}
	}
	sibling("after the boot")

	r.transfer(world, nil)
	recordOutboxWrites(t, r.st.Pool())
	commit := r.merge()
	r.wantPhaseAfter("the stacked merge", phase.Merging)
	if got := outboxWrites(t, r.st.Pool(), r.key, record.OutboxKindDispatchStatus); got != 0 {
		t.Fatalf("the stacked merge wrote %d Dispatch status rows for %s, want none", got, r.key)
	}
	r.wantStackedMerge(commit)
	r.wantStackedMergeNotice()
	sibling("after the stacked merge")
}

// TestRigWorldCaseBase: world.json's case records a merge-stacked case's base pull request whole,
// or the rig refuses the world before anything starts (readRigWorld), as forward-world.ts's
// caseBaseProblem refuses a staged case; and the pull request the daemon seeds (caseBasePull)
// comes from those fields alone, never from the branch's name, with no field missing given a value
// of the rig's. readRigWorld refuses as well world.json's sessions where they name a role that is
// no worker role of the issue or an empty session, as forward-world.ts's CaseSessions does.
func TestRigWorldCaseBase(t *testing.T) {
	t.Parallel()
	const repository = "example-org/case-repo"
	head, baseHead := strings.Repeat("a", 40), strings.Repeat("b", 40)
	recorded := rigWorldCase{ID: "W8-01-example", Commit: head, HeadCommit: head, BaseCommit: head, BaseBranch: "legion/ACME-2",
		HeadBranch: "legion/ACME-1", BaseIssue: "ACME-2", BaseNumber: 43, BaseHead: baseHead, BaseSource: "gh pr view 43 at the cut: OPEN, owned by ACME-2"}
	world := func(name string, edit func(*rigWorldCase)) rigWorldFile {
		kase := recorded
		if edit != nil {
			edit(&kase)
		}
		return rigWorldFile{World: name, Daemon: "label", Issue: "ACME-1", Role: string(rigMomentRoles["merging"]), Moment: "merging",
			Steps: []string{"implementer"}, Title: "Stack the widgets", Repository: repository, Pull: 42, Case: &kase}
	}
	none := func(c *rigWorldCase) { c.BaseIssue, c.BaseNumber, c.BaseHead, c.BaseSource = "", 0, "", "" }

	got, err := caseBasePull(world("merge-stacked", nil))
	if err != nil || got == nil || got.Issue != "ACME-2" || got.Repo != repository || got.Number != 43 || got.Branch != "legion/ACME-2" ||
		got.HeadSHA != baseHead || got.Base != "main" || got.State != record.PullRequestOpen {
		t.Fatalf("the base pull request of a whole record = %+v, %v; want ACME-2's #43 of %s open from legion/ACME-2 at %s into main", got, err, repository, baseHead)
	}
	for _, tc := range []struct {
		name  string
		world rigWorldFile
	}{
		{"a world other than merge-stacked with no record", world("merge-defect", none)},
		{"a world with no case", rigWorldFile{}},
	} {
		if got, err := caseBasePull(tc.world); got != nil || err != nil {
			t.Errorf("%s: the base pull request = %+v, %v; want none", tc.name, got, err)
		}
	}
	for _, tc := range []struct {
		name, refusal string
		world         rigWorldFile
	}{
		{"no record", "merge-stacked needs the open pull request of another issue", world("merge-stacked", none)},
		{"the case's own issue", "case.baseIssue ACME-1 is the case's own issue", world("merge-stacked", func(c *rigWorldCase) { c.BaseIssue = "ACME-1" })},
		{"a partial record", "the record lacks baseSource", world("merge-stacked", func(c *rigWorldCase) { c.BaseSource = "" })},
		{"a partial record of another world", "the record lacks baseNumber, baseHead, baseSource",
			world("merge-defect", func(c *rigWorldCase) { c.BaseNumber, c.BaseHead, c.BaseSource = 0, "", "" })},
		{"no issue key", `case.baseIssue "acme-2" is no issue key`, world("merge-stacked", func(c *rigWorldCase) { c.BaseIssue = "acme-2" })},
		{"a number below 1", "case.baseNumber -3 is no pull request number", world("merge-stacked", func(c *rigWorldCase) { c.BaseNumber = -3 })},
		{"the case's own pull request", "case.baseNumber 42 is the case's own pull request", world("merge-stacked", func(c *rigWorldCase) { c.BaseNumber = 42 })},
		{"a short head", `case.baseHead "b4se" is no full commit id`, world("merge-stacked", func(c *rigWorldCase) { c.BaseHead = "b4se" })},
		{"an upper-case head", "is no full commit id", world("merge-stacked", func(c *rigWorldCase) { c.BaseHead = strings.ToUpper(baseHead) })},
		{"a blank source", "case.baseSource names no record", world("merge-stacked", func(c *rigWorldCase) { c.BaseSource = " " })},
		{"the default branch", `the base branch "main"`, world("merge-stacked", func(c *rigWorldCase) { c.BaseBranch = "main" })},
		{"no base branch", `the base branch ""`, world("merge-stacked", func(c *rigWorldCase) { c.BaseBranch = "" })},
	} {
		if got, err := caseBasePull(tc.world); got != nil || err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Errorf("%s: the base pull request = %+v, %v; want a refusal naming %q", tc.name, got, err, tc.refusal)
		}
	}

	// The rig reads world.json with readRigWorld before it starts anything.
	dir := t.TempDir()
	withSessions := func(sessions map[string]string) rigWorldFile {
		given := world("merge-stacked", nil)
		given.Sessions = sessions
		return given
	}
	for _, tc := range []struct {
		name, refusal string
		world         rigWorldFile
	}{
		{"a whole record", "", world("merge-stacked", nil)},
		{"no record", "merge-stacked needs the open pull request of another issue", world("merge-stacked", none)},
		{"each worker role's session", "", withSessions(map[string]string{"planner": "ses_p", "implementer": "ses_i", "tester": "ses_t", "reviewer": "ses_r", "merger": "ses_m"})},
		{"the architect's session", `sessions names "architect", which is no worker role of the issue`, withSessions(map[string]string{"architect": "ses_a"})},
		{"a step's name that names no role", `sessions names "acceptance", which is no worker role of the issue`, withSessions(map[string]string{"acceptance": "ses_a"})},
		{"an empty session", "sessions gives the reviewer an empty session", withSessions(map[string]string{"reviewer": ""})},
	} {
		data, err := json.Marshal(tc.world)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "world.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = readRigWorld(dir)
		if (tc.refusal == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.refusal)) {
			t.Errorf("%s: readRigWorld = %v, want a refusal naming %q (none when empty)", tc.name, err, tc.refusal)
		}
	}
}
