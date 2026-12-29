package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const rigWorldHead = "5d1e5d1e5d1e5d1e5d1e5d1e5d1e5d1e5d1e5d1e"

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

func checkRigWorldRequest(t *testing.T, req rigWorldRequest) {
	t.Helper()
	for name, value := range map[string]string{"project": req.Project, "repository": req.Repository, "defaultBranch": req.DefaultBranch,
		"workspace": req.Workspace, "subject": req.Subject, "role": req.Role} {
		if value == "" {
			t.Fatalf("the world request names no %s", name)
		}
	}
	if req.Moment != "step" && req.Moment != "owner" {
		t.Fatalf("the world request's moment is %q, want step or owner", req.Moment)
	}
	if req.Moment == "owner" && req.Role != string(claim.RoleArchitect) {
		t.Fatalf("the world request's moment is the owner's and its role is %s: an owner is the architect", req.Role)
	}
	if !slices.ContainsFunc(req.Issues, func(issue rigWorldIssue) bool { return issue.Key == req.Subject }) {
		t.Fatalf("the world request's subject %s is none of its issues", req.Subject)
	}
	if req.Generation != nil && *req.Generation == 0 {
		t.Fatal("the world request's generation is 0: a generation is a positive integer")
	}
	for _, issue := range req.Issues {
		if issue.Phase != nil && !slices.Contains(phase.All, phase.Phase(*issue.Phase)) {
			t.Fatalf("issue %s of the world request is in phase %q, which this label does not have", issue.Key, *issue.Phase)
		}
	}
	for _, gate := range req.Gates {
		if !gate.Unregistered && (gate.Artifact == "" || gate.Version <= 0) {
			t.Fatalf("the world request's %s gate names no artifact or version", gate.Step)
		}
		if gate.Pending && (gate.Basis == nil || gate.Basis.Ask == "") {
			t.Fatalf("the world request's %s gate is pending with no basis request", gate.Step)
		}
	}
	if req.Plan == nil && len(req.Earlier) > 0 {
		t.Fatal("the world request names earlier steps and no plan they are steps of")
	}
	if req.Plan != nil {
		if len(req.Earlier) >= len(req.Plan.Steps) {
			t.Fatalf("the world request names %d earlier steps of a task of %d", len(req.Earlier), len(req.Plan.Steps))
		}
		for i, step := range req.Earlier {
			if role, _, _ := strings.Cut(req.Plan.Steps[i], ":"); role != step.Role {
				t.Fatalf("earlier step %d of the world request is the %s's, and step %d of its plan is %s", i+1, step.Role, i+1, req.Plan.Steps[i])
			}
		}
		if role, _, _ := strings.Cut(req.Plan.Steps[len(req.Earlier)], ":"); req.Moment == "step" && role != req.Role {
			t.Fatalf("the world request starts the %s, and step %d of its plan is %s", req.Role, len(req.Earlier)+1, req.Plan.Steps[len(req.Earlier)])
		}
	}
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

func (w rigWalk) rows() rigWorldAnswer {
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
			if string(value.Op) == "start" && value.Task != "" {
				answer.Starts = append(answer.Starts, rigWorldStart{Role: string(value.Role), Issue: w.req.Subject, Task: value.Task})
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
