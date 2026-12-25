package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// If this test fails because it is brittle, delete it.
func TestRigWorld(t *testing.T) {
	t.Parallel()
	request, answer := rigWorldFiles(t)
	if request != "" {
		writeRigWorldAnswer(t, answer, rigWorld(t, readRigWorldRequest(t, request)))
		return
	}

	t.Run("the task", func(t *testing.T) {
		const marker = "rig-marker-line-5d1e: the planted line of this task's text."
		world := rigOwnWorld()
		world.Plan = &rigWorldPlan{Task: "rig-marker-7f3", Steps: []string{"implementer", "reviewer"}, Text: "Build the rig's widget.\n" + marker}
		world.Role = string(claim.RoleImplementer)
		start := rigOneStart(t, rigWorld(t, world), claim.RoleImplementer)
		for _, want := range []string{" Task: rig-marker-7f3.", marker, world.Workspace} {
			if !strings.Contains(start, want) {
				t.Errorf("the implementer's start = %q, want it to hold %q", start, want)
			}
		}
	})

	t.Run("the reports", func(t *testing.T) {
		world := rigOwnWorld()
		world.Plan = &rigWorldPlan{Task: "rig-reports", Steps: []string{"implementer", "reviewer"}, Text: "Build the rig's widget."}
		world.Earlier = []rigWorldStep{{Role: string(claim.RoleImplementer), HandoffRecord: "rig-implement-record", HandoffVersion: 3, Commit: rigWorldHead}}
		world.Role = string(claim.RoleReviewer)
		const want = " Step 1 (implementer) reported: implement version 3."
		if start := rigOneStart(t, rigWorld(t, world), claim.RoleReviewer); !strings.Contains(start, want) {
			t.Errorf("the reviewer's start = %q, want it to hold %q", start, want)
		}
	})

	t.Run("the reviewer's approval", func(t *testing.T) {
		world := rigOwnWorld()
		world.Plan = &rigWorldPlan{Task: "rig-approval", Steps: []string{"implementer", "reviewer", "tester"}, Text: "Build the rig's widget."}
		world.Earlier = []rigWorldStep{
			{Role: string(claim.RoleImplementer), HandoffRecord: "rig-implement-record", HandoffVersion: 3, Commit: rigWorldHead},
			{Role: string(claim.RoleReviewer), HandoffRecord: "rig-review-record", HandoffVersion: 1, Commit: rigWorldHead},
		}
		world.Role = string(claim.RoleTester)
		const want = " Step 2 (reviewer) reported: review version 1."
		if start := rigOneStart(t, rigWorld(t, world), claim.RoleTester); !strings.Contains(start, want) {
			t.Errorf("the tester's start = %q, want it to hold %q", start, want)
		}
	})

	t.Run("the reviewer's recorded head", func(t *testing.T) {
		world := rigOwnWorld()
		world.Plan = &rigWorldPlan{Task: "rig-recorded-head", Steps: []string{"implementer", "reviewer"}, Text: "Build the rig's widget."}
		world.Earlier = []rigWorldStep{{Role: string(claim.RoleImplementer), HandoffRecord: "rig-implement-record", HandoffVersion: 3, Commit: rigWorldHead}}
		world.Role = string(claim.RoleReviewer)
		want := "\n\n" + reviewround.LaunchHeadLabel + ": " + rigWorldHead + "." + reviewround.RoundSentence("")
		if start := rigOneStart(t, rigWorld(t, world), claim.RoleReviewer); !strings.HasSuffix(start, want) {
			t.Errorf("the reviewer's start = %q, want it to end with %q", start, want)
		}
	})

	t.Run("the reviewer's second round", func(t *testing.T) {
		world := rigOwnWorld()
		world.Plan = &rigWorldPlan{Task: "rig-second-round", Steps: []string{"implementer", "reviewer"}, Text: "Build the rig's widget."}
		world.Earlier = []rigWorldStep{{Role: string(claim.RoleImplementer), HandoffRecord: "rig-implement-record", HandoffVersion: 4, Commit: rigWorldHead}}
		world.Role = string(claim.RoleReviewer)
		reviewed := rigWorldReviewed
		world.ReviewedAt = &reviewed
		start := rigOneStart(t, rigWorld(t, world), claim.RoleReviewer)
		end := "\n\n" + reviewround.LaunchHeadLabel + ": " + rigWorldHead + "." + reviewround.CommitSentence(rigWorldReviewed)
		if !strings.HasSuffix(start, end) {
			t.Errorf("the reviewer's start = %q, want it to end with %q", start, end)
		}
		if want := " Step 1 (implementer) reported: implement version 4."; !strings.Contains(start, want) {
			t.Errorf("the reviewer's start = %q, want it to hold %q", start, want)
		}
	})

	t.Run("the merger", func(t *testing.T) {
		world := rigPassedWorld("rig-merging", rigWorldHead)
		world.Moment, world.Role = "merging", string(claim.RoleMerger)
		start := rigOneStart(t, rigWorld(t, world), claim.RoleMerger)
		for _, want := range []string{" Task: rig-merging.", world.Workspace, rigWorldHead} {
			if !strings.Contains(start, want) {
				t.Errorf("the merger's start = %q, want it to hold %q", start, want)
			}
		}
	})

	t.Run("the retro", func(t *testing.T) {
		world := rigPassedWorld("rig-retro", rigWorldHead)
		world.Moment, world.Role = "retro", string(claim.RoleImplementer)
		start := rigOneStart(t, rigWorld(t, world), claim.RoleImplementer)
		for _, want := range []string{" Task: rig-retro.", openMergedFindingsClause} {
			if !strings.Contains(start, want) {
				t.Errorf("the implementer's start = %q, want it to hold %q", start, want)
			}
		}
	})

	t.Run("the reviewer asked to approve a merge", func(t *testing.T) {
		world := rigPassedWorld("rig-review-merge", rigWorldReviewed)
		world.Moment, world.Role = "review-merge", string(claim.RoleReviewer)
		request := "rig-request-5d1e: approve the merge of trunk into pull request 7."
		world.Request = &request
		want := request + "\n\n" + reviewround.LaunchHeadLabel + ": " + rigWorldHead + "."
		if start := rigOneStart(t, rigWorld(t, world), claim.RoleReviewer); start != want {
			t.Errorf("the reviewer's start = %q, want %q", start, want)
		}
	})

	t.Run("each moment takes its own role, request and reviewed commit", func(t *testing.T) {
		request, reviewed, short := "rig-request", rigWorldReviewed, "round-1"
		step := rigOwnWorld()
		step.Plan = &rigWorldPlan{Task: "rig-pairs", Steps: []string{"implementer", "reviewer"}, Text: "Build the rig's widget."}
		step.Earlier = []rigWorldStep{{Role: string(claim.RoleImplementer), HandoffRecord: "rig-implement-record", HandoffVersion: 3, Commit: rigWorldHead}}
		step.Role = string(claim.RoleReviewer)
		passed := rigPassedWorld("rig-pairs", rigWorldReviewed)
		with := func(world rigWorldRequest, change func(*rigWorldRequest)) rigWorldRequest {
			change(&world)
			return world
		}
		late := func(moment string, role claim.Role) func(*rigWorldRequest) {
			return func(world *rigWorldRequest) { world.Moment, world.Role = moment, string(role) }
		}
		reviewMerge := func(world *rigWorldRequest) {
			world.Moment, world.Role, world.Request = "review-merge", string(claim.RoleReviewer), &request
		}
		for name, world := range map[string]rigWorldRequest{
			"a reviewer's step":                      step,
			"a reviewer's step at a reviewed commit": with(step, func(world *rigWorldRequest) { world.ReviewedAt = &reviewed }),
			"the merger in merging":                  with(passed, late("merging", claim.RoleMerger)),
			"the implementer's retro":                with(passed, late("retro", claim.RoleImplementer)),
			"the reviewer asked to approve a merge":  with(passed, reviewMerge),
		} {
			if fault := rigWorldRequestFault(world); fault != "" {
				t.Errorf("%s: refused: %s", name, fault)
			}
		}
		for name, world := range map[string]rigWorldRequest{
			"merging, the implementer":     with(passed, late("merging", claim.RoleImplementer)),
			"retro, the merger":            with(passed, late("retro", claim.RoleMerger)),
			"review-merge, the merger":     with(passed, func(world *rigWorldRequest) { reviewMerge(world); world.Role = string(claim.RoleMerger) }),
			"review-merge with no request": with(passed, func(world *rigWorldRequest) { reviewMerge(world); world.Request = nil }),
			"review-merge with an empty request": with(passed, func(world *rigWorldRequest) {
				reviewMerge(world)
				world.Request = new(string)
			}),
			"review-merge at the head its steps passed at": with(passed, func(world *rigWorldRequest) {
				reviewMerge(world)
				world.PullRequest = &rigWorldPullRequest{Number: 7, Head: rigWorldReviewed}
			}),
			"review-merge with no pull request": with(passed, func(world *rigWorldRequest) { reviewMerge(world); world.PullRequest = nil }),
			"merging before every step passed":  with(step, late("merging", claim.RoleMerger)),
			"a reviewed commit on a tester's step": with(step, func(world *rigWorldRequest) {
				world.Plan = &rigWorldPlan{Task: "rig-pairs", Steps: []string{"implementer", "tester"}, Text: "Build the rig's widget."}
				world.Role, world.ReviewedAt = string(claim.RoleTester), &reviewed
			}),
			"a reviewed commit on review-merge": with(passed, func(world *rigWorldRequest) { reviewMerge(world); world.ReviewedAt = &reviewed }),
			"a reviewed commit on the owner": with(rigOwnWorld(), func(world *rigWorldRequest) {
				world.Moment, world.Role, world.ReviewedAt = "owner", string(claim.RoleArchitect), &reviewed
			}),
			"a reviewed commit that is no commit id": with(step, func(world *rigWorldRequest) { world.ReviewedAt = &short }),
			"a reviewed commit at the pull request's head": with(step, func(world *rigWorldRequest) {
				head := rigWorldHead
				world.ReviewedAt = &head
			}),
			"a request on a reviewer's step": with(step, func(world *rigWorldRequest) { world.Request = &request }),
			"a request in merging": with(passed, func(world *rigWorldRequest) {
				late("merging", claim.RoleMerger)(world)
				world.Request = &request
			}),
			"another moment": with(passed, late("accepting", claim.RoleArchitect)),
		} {
			if fault := rigWorldRequestFault(world); fault == "" {
				t.Errorf("%s: accepted, want it refused", name)
			}
		}
	})

	t.Run("the owner", func(t *testing.T) {
		world := rigOwnWorld()
		backlog := "LEGION-2"
		world.Issues = append(world.Issues, rigWorldIssue{Key: backlog, Title: "The rig's child", Parent: &world.Subject, Tree: world.Subject, Status: "backlog"})
		world.PullRequest = nil
		world.Moment, world.Role = "owner", string(claim.RoleArchitect)
		got := rigWorld(t, world)
		if start := rigOneStart(t, got, claim.RoleArchitect); !strings.Contains(start, world.Subject) {
			t.Errorf("the architect's start = %q, want a task naming %s", start, world.Subject)
		}
		notice := rigOneCatchUp(t, got)
		var keys []string
		for _, issue := range notice.CatchUp.Issues {
			keys = append(keys, issue.Key)
		}
		if !slices.Contains(keys, world.Subject) || !slices.Contains(keys, backlog) {
			t.Errorf("the catch-up names %v, want the root %s and its backlog child %s", keys, world.Subject, backlog)
		}
	})

	t.Run("the owner's generation", func(t *testing.T) {
		world := rigOwnWorld()
		world.PullRequest = nil
		world.Moment, world.Role = "owner", string(claim.RoleArchitect)
		generation := uint64(2)
		world.Generation = &generation
		notice := rigOneCatchUp(t, rigWorld(t, world))
		if notice.CatchUp.Generation != generation {
			t.Errorf("the catch-up's generation = %d, want %d", notice.CatchUp.Generation, generation)
		}
		if want := fmt.Sprintf("generation %d", generation); !strings.Contains(notice.Reason, want) {
			t.Errorf("the catch-up's reason = %q, want it to name %q", notice.Reason, want)
		}
	})

	t.Run("one owner request composes identical catch-up payloads", func(t *testing.T) {
		world := rigOwnWorld()
		world.PullRequest = nil
		world.Moment, world.Role = "owner", string(claim.RoleArchitect)
		generation := uint64(3)
		world.Generation = &generation
		first, second := rigWorld(t, world), rigWorld(t, world)
		left, right := rigCatchUpPayload(t, first), rigCatchUpPayload(t, second)
		if !bytes.Equal(left, right) {
			t.Fatalf("one owner request composed different catch-ups:\n%s\n%s", left, right)
		}
		if notice := rigOneCatchUp(t, first); notice.CatchUp.Generation != generation {
			t.Fatalf("the identical catch-ups state generation %d, want %d", notice.CatchUp.Generation, generation)
		}
	})

	t.Run("the owner's recorded gates", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			gates []record.CatchUpGate
		}{
			{"unregistered spec before criteria", []record.CatchUpGate{
				{Step: record.DesignStepSpec, Gated: true, Unregistered: true, Open: false},
				{Step: record.DesignStepCriteria, Gated: true, Unregistered: true, Open: false},
			}},
			{"unregistered criteria before spec", []record.CatchUpGate{
				{Step: record.DesignStepCriteria, Gated: true, Unregistered: true, Open: false},
				{Step: record.DesignStepSpec, Gated: true, Unregistered: true, Open: false},
			}},
			{"criteria beside spec", []record.CatchUpGate{
				{Step: record.DesignStepSpec, Gated: true, Artifact: "rig-spec", Version: 2, Approved: 2, Open: true},
				{Step: record.DesignStepCriteria, Gated: true, Artifact: "rig-criteria", Version: 4, Open: false},
			}},
			{"an earlier approved version", []record.CatchUpGate{
				{Step: record.DesignStepSpec, Gated: true, Artifact: "rig-spec", Version: 4, Approved: 2, Open: false},
			}},
			{"an approved basis", []record.CatchUpGate{
				{Step: record.DesignStepSpec, Gated: true, Artifact: "rig-spec", Version: 2, Open: true,
					Basis: &record.CatchUpBasis{Issue: "LEGION-9", Artifact: "rig-ancestor", Version: 3,
						Approver: "user:rig", ApprovedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}},
			}},
			{"a pending basis", []record.CatchUpGate{
				{Step: record.DesignStepSpec, Gated: true, Artifact: "rig-spec", Version: 4, Approved: 2, Open: false, Pending: true,
					Basis: &record.CatchUpBasis{Issue: "LEGION-9", Artifact: "rig-ancestor", Version: 3, Ask: "rig-ask"}},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				world := rigOwnWorld()
				world.Gates = tc.gates
				world.PullRequest = nil
				world.Moment, world.Role = "owner", string(claim.RoleArchitect)
				got := rigOneCatchUp(t, rigWorld(t, world)).CatchUp.Gates
				actual, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(tc.gates)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(actual, want) {
					t.Fatalf("the catch-up's gates = %s, want %s", actual, want)
				}
			})
		}
	})
}

const (
	rigWorldHead     = "5d1e5d1e5d1e5d1e5d1e5d1e5d1e5d1e5d1e5d1e"
	rigWorldReviewed = "4ead4ead4ead4ead4ead4ead4ead4ead4ead4ead"
)

func rigOwnWorld() rigWorldRequest {
	root, admitted := "LEGION-1", string(phase.Admitted)
	return rigWorldRequest{
		Project: "LEGION", Repository: "rig-owner/rig-repo", DefaultBranch: "trunk", Workspace: "/rig/workspaces/rig-owner/rig-repo/LEGION-1",
		Issues:      []rigWorldIssue{{Key: root, Title: "The rig's root", Tree: root, Status: "in_progress", Phase: &admitted}},
		Gates:       []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Version: 1, Approved: 1, Open: true, Artifact: "rig-spec-document-5d1e"}},
		Subject:     root,
		PullRequest: &rigWorldPullRequest{Number: 7, Head: rigWorldHead},
		Earlier:     []rigWorldStep{},
		Moment:      "step",
	}
}

func rigPassedWorld(task, head string) rigWorldRequest {
	world := rigOwnWorld()
	world.Plan = &rigWorldPlan{Task: task, Steps: []string{"implementer", "reviewer"}, Text: "Build the rig's widget."}
	world.Earlier = []rigWorldStep{
		{Role: string(claim.RoleImplementer), HandoffRecord: "rig-implement-record", HandoffVersion: 3, Commit: head},
		{Role: string(claim.RoleReviewer), HandoffRecord: "rig-review-record", HandoffVersion: 1, Commit: head},
	}
	return world
}

func rigOneStart(t *testing.T, answer rigWorldAnswer, role claim.Role) string {
	t.Helper()
	var tasks []string
	for _, start := range answer.Starts {
		if start.Role == string(role) {
			tasks = append(tasks, start.Task)
		}
	}
	if len(tasks) != 1 {
		t.Fatalf("the starts = %+v, want one of the %s", answer.Starts, role)
	}
	return tasks[0]
}

func rigCatchUpPayload(t *testing.T, answer rigWorldAnswer) json.RawMessage {
	t.Helper()
	var catchUps []rigWorldNotice
	for _, notice := range answer.Notices {
		if notice.Kind == "catch-up" {
			catchUps = append(catchUps, notice)
		}
	}
	if len(catchUps) != 1 {
		t.Fatalf("the notices = %+v, want one catch-up", answer.Notices)
	}
	return catchUps[0].Payload
}

func rigOneCatchUp(t *testing.T, answer rigWorldAnswer) record.Notice {
	t.Helper()
	payload := rigCatchUpPayload(t, answer)
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil || notice.CatchUp == nil {
		t.Fatalf("the catch-up's payload %s holds no catch-up: %v", payload, err)
	}
	return notice
}

type rigWorldRequest struct {
	Project       string               `json:"project"`
	Repository    string               `json:"repository"`
	DefaultBranch string               `json:"defaultBranch"`
	Workspace     string               `json:"workspace"`
	Issues        []rigWorldIssue      `json:"issues"`
	Gates         []record.CatchUpGate `json:"gates"`
	Subject       string               `json:"subject"`
	Plan          *rigWorldPlan        `json:"plan"`
	Earlier       []rigWorldStep       `json:"earlier"`
	PullRequest   *rigWorldPullRequest `json:"pullRequest"`
	Moment        string               `json:"moment"`
	Role          string               `json:"role"`
	Generation    *uint64              `json:"generation"`
	Request       *string              `json:"request"`
	ReviewedAt    *string              `json:"reviewedAt"`
}

func (req rigWorldRequest) generationOfSubject() uint64 {
	if req.Generation == nil {
		return 1
	}
	return *req.Generation
}

type rigWorldIssue struct {
	Key    string  `json:"key"`
	Title  string  `json:"title"`
	Parent *string `json:"parent"`
	Tree   string  `json:"tree"`
	Status string  `json:"status"`
	Phase  *string `json:"phase"`
}

type rigWorldPlan struct {
	Task  string   `json:"task"`
	Steps []string `json:"steps"`
	Text  string   `json:"text"`
}

type rigWorldStep struct {
	Role           string  `json:"role"`
	HandoffRecord  string  `json:"handoffRecord"`
	HandoffVersion int     `json:"handoffVersion"`
	Commit         string  `json:"commit"`
	Verdict        *string `json:"verdict"`
}

type rigWorldPullRequest struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

type rigWorldAnswer struct {
	Starts  []rigWorldStart  `json:"starts"`
	Notices []rigWorldNotice `json:"notices"`
}

type rigWorldStart struct {
	Role  string `json:"role"`
	Issue string `json:"issue"`
	Task  string `json:"task"`
}

type rigWorldNotice struct {
	Issue   string          `json:"issue"`
	Kind    string          `json:"kind"`
	Row     int64           `json:"row"`
	Payload json.RawMessage `json:"payload"`
}

func rigWorldFiles(t *testing.T) (request, answer string) {
	t.Helper()
	request, answer = os.Getenv("RIG_TEXTS_REQUEST"), os.Getenv("RIG_TEXTS_ANSWER")
	if (request == "") != (answer == "") {
		t.Fatalf("RIG_TEXTS_REQUEST is %q and RIG_TEXTS_ANSWER is %q: give both or neither", request, answer)
	}
	return request, answer
}

func readRigWorldRequest(t *testing.T, path string) rigWorldRequest {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var req rigWorldRequest
	if err := decoder.Decode(&req); err != nil {
		t.Fatalf("the world request %s: %v", path, err)
	}
	if decoder.More() {
		t.Fatalf("the world request %s holds more than one JSON value", path)
	}
	return req
}

func writeRigWorldAnswer(t *testing.T, path string, answer rigWorldAnswer) {
	t.Helper()
	data, err := json.MarshalIndent(answer, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rigWorld(t *testing.T, req rigWorldRequest) rigWorldAnswer {
	t.Helper()
	if fault := rigWorldRequestFault(req); fault != "" {
		t.Fatal(fault)
	}
	pool := migratedPool(t)
	engine := returnEngine()
	engine.cfg.Project = req.Project
	engine.cfg.Steps = config.Gates{}.Steps()
	if len(req.Gates) > 0 {
		engine.cfg.Steps = nil
		for _, gate := range req.Gates {
			if gate.Gated && !slices.Contains(engine.cfg.Steps, gate.Step) {
				engine.cfg.Steps = append(engine.cfg.Steps, gate.Step)
			}
		}
	}
	engine.cfg.Repositories = fixedRepositories{served: map[string]string{req.Repository: req.DefaultBranch}}
	engine.cfg.WorkspaceDir = func(string, ghrepo.Repository) string { return req.Workspace }

	for i, issue := range req.Issues {
		at := phase.Admitted
		if issue.Phase != nil {
			at = phase.Phase(*issue.Phase)
		}
		generation := uint64(1)
		if issue.Key == req.Subject {
			generation = req.generationOfSubject()
		}
		seedAt(t, pool, record.Issue{Key: issue.Key, Tree: issue.Tree, Project: req.Project, Title: issue.Title, Parent: issue.Parent,
			Phase: at, Generation: generation, Status: issue.Status, DispatchStatus: issue.Status, Rank: fmt.Sprintf("R%04d", i),
			LastDispatchSeq: 1, HandedOver: claim.IsTreeRoot(issue.Key, issue.Tree),
			Repo: req.Repository, DefaultBranch: req.DefaultBranch, GitHubRepo: req.Repository}, at)
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			seedTreeLifecycle(t, pool, issue.Key)
		}
	}
	for _, gate := range req.Gates {
		if gate.Unregistered {
			continue
		}
		root := req.Subject
		for _, issue := range req.Issues {
			if issue.Key == req.Subject {
				root = issue.Tree
				break
			}
		}
		seeded := record.DesignGate{Issue: root, Step: gate.Step, ArtifactID: gate.Artifact,
			LatestVersion: gate.Version, EverOpened: gate.Open || gate.Approved > 0}
		if basis := gate.Basis; basis != nil {
			stored := record.GateBasis{Issue: basis.Issue, ArtifactID: basis.Artifact, Version: basis.Version,
				Approval: record.EventMark{Seq: 1, At: basis.ApprovedAt}, Approver: basis.Approver,
				RegisteredAt: engine.cfg.Clock()}
			if gate.Pending {
				seeded = record.PendOnBasis(seeded, stored, basis.Ask)
			} else {
				seeded = record.OpenOnBasis(seeded, stored)
			}
		}
		if gate.Approved > 0 && !seeded.OnBasis() {
			approved := gate.Approved
			seeded.ApprovedVersion = &approved
		}
		if record.ToldStanding(seeded) != gate.Open {
			open := gate.Open
			seeded.Verdict = &record.GateVerdict{Version: gate.Version, Current: open}
			seeded.ToldOpen = &open
		}
		seedGate(t, pool, seeded)
	}
	head := rigFirstHead(req)
	if pr := req.PullRequest; pr != nil {
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: req.Subject, Repo: req.Repository, Number: pr.Number,
			Branch: claim.IssueBranch(req.Subject), HeadSHA: head, Failing: []string{}})
	}

	walk := rigWalk{t: t, pool: pool, engine: engine, req: req}
	subject := issueOf(t, pool, engine, req.Subject)
	if req.Plan != nil {
		walk.givePlan(subject)
	}
	if subject.Phase == phase.Admitted && (req.Plan != nil || req.Moment == "step") {
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error { return engine.StartFirstPhase(ctx, tx, subject, nil) })
	}
	_, late := rigLateMoments[req.Moment]
	var from int64
	for i, step := range req.Earlier {
		if late && i == len(req.Earlier)-1 {
			from = lastOutboxID(t, pool)
		}
		walk.pass("rig", i+1, step, head)
	}
	switch {
	case req.ReviewedAt != nil:
		from = walk.secondRound(*req.ReviewedAt)
	case req.Moment == "review-merge":
		from = lastOutboxID(t, pool)
		walk.advance(head, req.PullRequest.Head)
	}
	if req.Moment == "owner" {
		walk.owner()
	}

	answer := walk.rows(from)
	switch req.Moment {
	case "owner":
		if !slices.ContainsFunc(answer.Notices, func(notice rigWorldNotice) bool { return notice.Kind == "catch-up" }) {
			t.Fatalf("the walk queued no catch-up on %s: the notices are %+v", req.Subject, answer.Notices)
		}
		return answer
	case "review-merge":
		if slices.ContainsFunc(answer.Starts, func(start rigWorldStart) bool {
			return start.Role == string(claim.RoleReviewer) || start.Role == string(claim.RoleImplementer)
		}) {
			t.Fatalf("the move of %s's pull request to the merge queued %+v: review-merge starts no review round and no implementation task", req.Subject, answer.Starts)
		}
		// The real daemon queues no start for the merger's request (roles/merger.md asks the reviewer
		// itself), and that request is no task of a review round, so it carries no round sentence.
		answer.Starts = append(answer.Starts, rigWorldStart{Role: string(claim.RoleReviewer), Issue: req.Subject,
			Task: rigRecordedHead(*req.Request, req.PullRequest.Head)})
	}
	if !slices.ContainsFunc(answer.Starts, func(start rigWorldStart) bool { return start.Role == req.Role }) {
		t.Fatalf("the walk queued no start of the %s on %s: the starts are %+v", req.Role, req.Subject, answer.Starts)
	}
	return answer
}

func rigWorldRequestFault(req rigWorldRequest) string {
	for name, value := range map[string]string{"project": req.Project, "repository": req.Repository, "defaultBranch": req.DefaultBranch,
		"workspace": req.Workspace, "subject": req.Subject, "role": req.Role} {
		if value == "" {
			return fmt.Sprintf("the world request names no %s", name)
		}
	}
	lateRole, late := rigLateMoments[req.Moment]
	switch {
	case req.Moment != "step" && req.Moment != "owner" && !late:
		return fmt.Sprintf("the world request's moment is %q, want step, owner, merging, retro or review-merge", req.Moment)
	case req.Moment == "owner" && req.Role != string(claim.RoleArchitect):
		return fmt.Sprintf("the world request's moment is the owner's and its role is %s: an owner is the architect", req.Role)
	case late && req.Role != string(lateRole):
		return fmt.Sprintf("the world request's moment is %s and its role is %s: that moment starts the %s", req.Moment, req.Role, lateRole)
	case req.Moment == "review-merge" && (req.Request == nil || *req.Request == ""):
		return "the world request's moment is review-merge and it names no request: the reviewer starts on the merger's request"
	case req.Moment != "review-merge" && req.Request != nil:
		return fmt.Sprintf("the world request names a request at the %s moment: only review-merge takes the merger's request", req.Moment)
	}
	if reviewed := req.ReviewedAt; reviewed != nil {
		switch {
		case req.Moment != "step" || req.Role != string(claim.RoleReviewer):
			return fmt.Sprintf("the world request names reviewedAt for the %s at the %s moment: only a reviewer's step takes it", req.Role, req.Moment)
		case !commitid.Valid(*reviewed):
			return fmt.Sprintf("the world request's reviewedAt %q is no full commit id", *reviewed)
		case req.PullRequest == nil || req.PullRequest.Head == *reviewed:
			return "the world request's reviewedAt is no head before its pull request's: the second round reviews a later head than the first"
		case !slices.ContainsFunc(req.Earlier, func(step rigWorldStep) bool { return step.Role == string(claim.RoleImplementer) }):
			return "the world request names reviewedAt and no earlier implementer's step that the request for changes returns to"
		}
	}
	if !slices.ContainsFunc(req.Issues, func(issue rigWorldIssue) bool { return issue.Key == req.Subject }) {
		return fmt.Sprintf("the world request's subject %s is none of its issues", req.Subject)
	}
	if req.Generation != nil && *req.Generation == 0 {
		return "the world request's generation is 0: a generation is a positive integer"
	}
	for _, issue := range req.Issues {
		if issue.Phase != nil && !slices.Contains(phase.All, phase.Phase(*issue.Phase)) {
			return fmt.Sprintf("issue %s of the world request is in phase %q, which this label does not have", issue.Key, *issue.Phase)
		}
	}
	for _, gate := range req.Gates {
		if !gate.Unregistered && (gate.Artifact == "" || gate.Version <= 0) {
			return fmt.Sprintf("the world request's %s gate names no artifact or version", gate.Step)
		}
		if gate.Pending && (gate.Basis == nil || gate.Basis.Ask == "") {
			return fmt.Sprintf("the world request's %s gate is pending with no basis request", gate.Step)
		}
	}
	if req.Plan == nil && len(req.Earlier) > 0 {
		return "the world request names earlier steps and no plan they are steps of"
	}
	if late && req.Plan == nil {
		return fmt.Sprintf("the world request's moment is %s and it names no plan: that moment comes after every step of one passed", req.Moment)
	}
	if req.Plan != nil {
		switch {
		case late && len(req.Earlier) != len(req.Plan.Steps):
			return fmt.Sprintf("the world request's moment is %s, which comes after every step passed, and it names %d earlier steps of a task of %d",
				req.Moment, len(req.Earlier), len(req.Plan.Steps))
		case !late && len(req.Earlier) >= len(req.Plan.Steps):
			return fmt.Sprintf("the world request names %d earlier steps of a task of %d", len(req.Earlier), len(req.Plan.Steps))
		}
		for i, step := range req.Earlier {
			if role, _, _ := strings.Cut(req.Plan.Steps[i], ":"); role != step.Role {
				return fmt.Sprintf("earlier step %d of the world request is the %s's, and step %d of its plan is %s", i+1, step.Role, i+1, req.Plan.Steps[i])
			}
		}
		if req.Moment == "step" {
			if role, _, _ := strings.Cut(req.Plan.Steps[len(req.Earlier)], ":"); role != req.Role {
				return fmt.Sprintf("the world request starts the %s, and step %d of its plan is %s", req.Role, len(req.Earlier)+1, req.Plan.Steps[len(req.Earlier)])
			}
		}
	}
	if req.Moment == "review-merge" && (req.PullRequest == nil || len(req.Earlier) == 0 || req.PullRequest.Head == req.Earlier[len(req.Earlier)-1].Commit) {
		return "the world request's moment is review-merge and it names no pull request head after the one its steps passed at: that head is the merge"
	}
	return ""
}

type rigWalk struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	req    rigWorldRequest
}

func (w rigWalk) token(issue string, role claim.Role) claim.Token {
	w.t.Helper()
	project, err := claim.ProjectToken(w.req.Project)
	if err == nil {
		var token claim.Token
		if token, err = claim.NewToken(project, issue, role); err == nil {
			return token
		}
	}
	w.t.Fatalf("the %s's claim on %s: %v", role, issue, err)
	return ""
}

func (w rigWalk) apply(id string, fact intake.Fact) {
	w.t.Helper()
	if result := applyFacts(w.t, w.pool, w.engine)(id, fact); result.Refusal != nil {
		w.t.Fatalf("this label refused %s: %d %s: %s", id, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
	}
}

func (w rigWalk) givePlan(subject record.Issue) {
	w.t.Helper()
	steps, err := plan.ParseSteps(strings.Join(w.req.Plan.Steps, " "))
	if err != nil {
		w.t.Fatalf("the world request's steps %q: %v", w.req.Plan.Steps, err)
	}
	w.apply("rig-plan", intake.PlanGiven{Issue: subject.Key, Generation: subject.Generation, GivenBy: w.token(subject.Tree, claim.RoleArchitect),
		Plan: plan.Plan{ArtifactID: "rig-plan-" + subject.Key, Version: 2, Tasks: []plan.Task{{ID: w.req.Plan.Task, Steps: steps, Text: w.req.Plan.Text}}}})
}

// rigLateMoments are the moments after every step of the plan passed, each with the role it starts.
var rigLateMoments = map[string]claim.Role{"merging": claim.RoleMerger, "retro": claim.RoleImplementer, "review-merge": claim.RoleReviewer}

// rigFirstHead is the head of the pull request while the earlier steps pass: the commit the first
// round reviewed where a second round follows, the approved head the merge moves from at
// review-merge, and otherwise the request's head.
func rigFirstHead(req rigWorldRequest) string {
	switch {
	case req.PullRequest == nil:
		return ""
	case req.ReviewedAt != nil:
		return *req.ReviewedAt
	case req.Moment == "review-merge":
		return req.Earlier[len(req.Earlier)-1].Commit
	}
	return req.PullRequest.Head
}

func (w rigWalk) pass(round string, position int, step rigWorldStep, head string) {
	w.t.Helper()
	subject := issueOf(w.t, w.pool, w.engine, w.req.Subject)
	role := claim.Role(step.Role)
	verdict := ""
	if step.Verdict != nil {
		verdict = *step.Verdict
	}
	reviewed, entry := role == claim.RoleReviewer, int64(0)
	if reviewed {
		if w.req.PullRequest == nil {
			w.t.Fatalf("earlier step %d is a review, and the world request names no pull request", position)
		}
		if verdict != "" && verdict != "approved" {
			w.t.Fatalf("earlier step %d is a review with the verdict %q: this test passes a review by an approval alone", position, verdict)
		}
		verdict = ""
		entry = roleEntryOf(w.t, w.pool, w.engine, subject.Key, role).Entry.Entry
	}
	w.apply(fmt.Sprintf("%s-step-%d", round, position), intake.HandoffComplete{Issue: subject.Key, Role: role, Claim: w.token(subject.Key, role),
		Generation: subject.Generation, Summary: fmt.Sprintf("Step %d (%s) is done: see its handoff record.", position, role), Verdict: verdict,
		Commit: step.Commit, HandoffRecord: step.HandoffRecord, HandoffVersion: step.HandoffVersion})
	if reviewed {
		w.review(fmt.Sprintf("%s-review-%d", round, position), position, "approved", "Approved.", head, entry)
	}
}

func (w rigWalk) review(id string, position int, state, body, head string, entry int64) {
	w.t.Helper()
	pr := w.req.PullRequest
	w.apply(id, intake.PullRequestReview{Repo: w.req.Repository, Number: pr.Number, ID: int64(position),
		State: state, CommitID: head, HeadSHA: head, Author: w.engine.cfg.ReviewAppLogin,
		Body: body, Submitted: submittedAt(w.token(w.req.Subject, claim.RoleReviewer), head, entry),
		SubmittedAt: w.engine.cfg.Clock().Add(5 * time.Second)})
}

// secondRound ends the first review round with the reviewer's request for changes at reviewed,
// moves the pull request to its head, and passes each earlier step from the last implementer's on
// again at that head, so the reviewer's start is its second round's. It answers the newest outbox
// row before the last pass.
func (w rigWalk) secondRound(reviewed string) int64 {
	w.t.Helper()
	head := w.req.PullRequest.Head
	entry := roleEntryOf(w.t, w.pool, w.engine, w.req.Subject, claim.RoleReviewer).Entry.Entry
	w.review("rig-changes", len(w.req.Earlier)+1, "changes_requested", "Changes requested.", reviewed, entry)
	w.advance(reviewed, head)
	back := len(w.req.Earlier) - 1
	for w.req.Earlier[back].Role != string(claim.RoleImplementer) {
		back--
	}
	var from int64
	for i := back; i < len(w.req.Earlier); i++ {
		if i == len(w.req.Earlier)-1 {
			from = lastOutboxID(w.t, w.pool)
		}
		step := w.req.Earlier[i]
		step.Commit = head
		w.pass("rig-round-2", i+1, step, head)
	}
	return from
}

func (w rigWalk) advance(before, head string) {
	w.t.Helper()
	w.apply("rig-push-"+head, intake.PullRequestSynchronized{Repo: w.req.Repository, Number: w.req.PullRequest.Number,
		Branch: claim.IssueBranch(w.req.Subject), Base: w.req.DefaultBranch, Before: before, HeadSHA: head})
}

func (w rigWalk) owner() {
	w.t.Helper()
	subject := issueOf(w.t, w.pool, w.engine, w.req.Subject)
	if claim.IsTreeRoot(subject.Key, subject.Tree) && subject.Phase == phase.Admitted {
		applyInTx(w.t, w.pool, w.engine, func(ctx context.Context, tx pgx.Tx) error { return w.engine.StartArchitect(ctx, tx, subject) })
	}
	applyInTx(w.t, w.pool, w.engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.engine.store.Issue(ctx, tx, w.req.Subject)
		if err != nil {
			return err
		}
		return QueueCatchUp(ctx, tx, w.engine.store, w.engine.cfg.Steps, *issue, 1, "", w.engine.cfg.Clock())
	})
}

// rows reads the starts queued after the outbox row from and every notice. The rig sends each start
// of the launched role as a prompt, so a walk that gives a role a later start than its first (the
// retro's implementer, a second round's reviewer) answers only the starts its last act queued.
func (w rigWalk) rows(from int64) rigWorldAnswer {
	w.t.Helper()
	answer := rigWorldAnswer{Starts: []rigWorldStart{}, Notices: []rigWorldNotice{}}
	supervise, notice := string(record.SuperviseRequest{}.OutboxKind()), string(record.Notice{}.OutboxKind())
	rows, err := w.pool.Query(context.Background(), "select id, kind, payload from outbox where issue = $1 and kind in ($2, $3) order by id",
		w.req.Subject, supervise, notice)
	if err != nil {
		w.t.Fatalf("read the outbox of %s: %v", w.req.Subject, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind string
		var payload []byte
		if err := rows.Scan(&id, &kind, &payload); err != nil {
			w.t.Fatalf("read the outbox of %s: %v", w.req.Subject, err)
		}
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKind(kind), Issue: w.req.Subject, Payload: payload})
		if err != nil {
			w.t.Fatalf("decode outbox row %d of %s: %v", id, w.req.Subject, err)
		}
		switch value := decoded.(type) {
		case record.SuperviseRequest:
			if string(value.Op) == "start" && value.Task != "" && id > from {
				task := value.Task
				if value.Role == claim.RoleReviewer {
					if !value.RoundNamed {
						task += reviewround.RoundSentence("")
					}
					task = rigRecordedHead(task, w.reviewHead())
				}
				answer.Starts = append(answer.Starts, rigWorldStart{Role: string(value.Role), Issue: w.req.Subject, Task: task})
			}
		case record.Notice:
			answer.Notices = append(answer.Notices, rigWorldNotice{Issue: w.req.Subject, Kind: string(value.Kind), Row: id, Payload: payload})
		}
	}
	if err := rows.Err(); err != nil {
		w.t.Fatalf("read the outbox of %s: %v", w.req.Subject, err)
	}
	return answer
}

func (w rigWalk) reviewHead() string {
	if w.req.PullRequest == nil {
		return ""
	}
	return w.req.PullRequest.Head
}

// rigRecordedHead is task as supervise's Delivery.message sends it to a review process launched at
// head: the recorded head goes just before the sentence that ends a reviewer's task, or at the end
// of a task that has no such sentence.
func rigRecordedHead(task, head string) string {
	if !commitid.Valid(head) {
		return task
	}
	body, round, _ := reviewround.Split(task)
	return body + "\n\n" + reviewround.LaunchHeadLabel + ": " + head + "." + round
}
