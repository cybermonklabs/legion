package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type factRecorder struct {
	mu      sync.Mutex
	facts   []intake.Fact
	refusal *intake.Refusal
	err     error
	told    []toldCompletion
}

type toldCompletion struct {
	issue, task string
}

func (r *factRecorder) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return intake.Result{}, r.err
	}
	r.facts = append(r.facts, fact)
	result := intake.Result{Refusal: r.refusal}
	if r.refusal == nil {
		switch fact.(type) {
		case intake.DefectReport:
			result.Defect = &intake.DefectAnswer{State: intake.DefectRecorded}
		case intake.DefectWithdrawal:
			result.Defect = &intake.DefectAnswer{State: intake.DefectWithdrawn}
		}
	}
	return result, nil
}

func (r *factRecorder) recorded() []intake.Fact {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]intake.Fact(nil), r.facts...)
}

func (r *factRecorder) completed(issue, task string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.told = append(r.told, toldCompletion{issue: issue, task: task})
}

func (r *factRecorder) completions() []toldCompletion {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]toldCompletion(nil), r.told...)
}

type statusWrite struct {
	issue  string
	status string
	seq    int64
}

type statusRecorder struct {
	err              error
	writes           []statusWrite
	lostStatusAnswer error
	writeBackErr     error
	keeps            string
	keys             map[string]keyedAnswer
	statusKeys       []string
	beforeRead       func(ctx context.Context, issue string)
	before           map[string]func()
	taken            []string
	documents        map[string]string
	approved         map[string]int
	approvals        map[string]dispatch.Approval
	issues           map[string]dispatch.Issue
	artifacts        map[string][]dispatch.Artifact
	reviews          map[string][]dispatch.Review
	artifactFails    map[string]error
	reviewFails      map[string]error
	reviewReads      map[string]int
	readFails        map[string]error
	listFails        error
	plans            map[string]dispatch.DocumentVersion
	planErr          error
	taskPlans        map[string]*dispatch.WorkflowPlan
	workflows        map[string]dispatch.WorkflowSnapshot
	credited         map[string][]dispatch.IssuePullRequest
	reads            []string
	t                testing.TB
	events           map[string][]statusEvent
	eventsErr        error
}

func planVersion(artifactID string, version int) string {
	return fmt.Sprintf("%s@%d", artifactID, version)
}

func (r *statusRecorder) versionRead(artifactID string, version int) (dispatch.DocumentVersion, error) {
	if r.planErr != nil {
		return dispatch.DocumentVersion{}, r.planErr
	}
	document, ok := r.plans[planVersion(artifactID, version)]
	if !ok {
		return dispatch.DocumentVersion{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "version not found"}
	}
	return document, nil
}

func (r *statusRecorder) VersionBlocks(_ context.Context, artifactID string, version int) ([]dispatch.DocumentBlock, error) {
	document, err := r.versionRead(artifactID, version)
	return document.Blocks, err
}

func (r *statusRecorder) PlanDocument(_ context.Context, artifactID string, version int) (dispatch.DocumentVersion, error) {
	r.reads = append(r.reads, "plan:"+planVersion(artifactID, version))
	return r.versionRead(artifactID, version)
}

func (r *statusRecorder) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	r.reads = append(r.reads, "listing")
	if r.listFails != nil {
		return nil, r.listFails
	}
	keys := make([]string, 0, len(r.issues))
	for key := range r.issues {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	summaries := make([]dispatch.IssueSummary, 0, len(keys))
	for _, key := range keys {
		issue := r.issues[key]
		summaries = append(summaries, dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.Status, Parent: issue.Parent, Rank: issue.Rank,
			HandedOver: issue.HandedOver, LastSeq: issue.LastSeq, ResolvedRepo: issue.ResolvedRepo, BlockedBy: issue.BlockedBy,
			ClaimedBy: issue.Claim.Holder(), ClaimUnread: issue.ClaimUnread})
	}
	return summaries, nil
}

func (r *statusRecorder) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	keys := make([]string, 0, len(r.issues))
	for key, issue := range r.issues {
		if issue.Parent != nil && *issue.Parent == parent {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	children := make([]dispatch.IssueSummary, 0, len(keys))
	for _, key := range keys {
		issue := r.issues[key]
		children = append(children, dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.Status, Parent: issue.Parent, Rank: issue.Rank,
			HandedOver: issue.HandedOver, LastSeq: issue.LastSeq, ResolvedRepo: issue.ResolvedRepo, BlockedBy: issue.BlockedBy,
			ClaimedBy: issue.Claim.Holder(), ClaimUnread: issue.ClaimUnread})
	}
	return children, nil
}

func (r *statusRecorder) ParkedLabelled(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (r *statusRecorder) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if r.beforeRead != nil {
		r.beforeRead(ctx, key)
	}
	r.reads = append(r.reads, "issue:"+key)
	if err, fails := r.readFails[key]; fails {
		return dispatch.Issue{}, err
	}
	issue, ok := r.issues[key]
	if !ok {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "issue not found"}
	}
	return issue, nil
}

func (r *statusRecorder) SetStatusAt(_ context.Context, reading dispatch.Issue, status string) (dispatch.Issue, error) {
	r.actBefore(reading.Key)
	if r.writeBackErr != nil {
		return dispatch.Issue{}, r.writeBackErr
	}
	if kept, err := r.kept(reading, status); err != nil {
		return kept, err
	}
	if err := r.changedSince(reading); err != nil {
		return dispatch.Issue{}, err
	}
	return r.write(reading.Key, status), nil
}

func (r *statusRecorder) SetStatusAtKeyed(_ context.Context, reading dispatch.Issue, status, key string) (dispatch.Issue, error) {
	r.statusKeys = append(r.statusKeys, key)
	if held, ok := r.keys[key]; ok {
		var refusal *dispatch.Error
		if errors.As(held.err, &refusal) {
			replayed := *refusal
			replayed.Replayed = true
			return dispatch.Issue{}, &replayed
		}
		return held.issue, nil
	}
	r.actBefore(reading.Key)
	if r.writeBackErr != nil {
		return dispatch.Issue{}, r.writeBackErr
	}
	if kept, err := r.kept(reading, status); err != nil {
		return kept, err
	}
	store := func(written dispatch.Issue, err error) (dispatch.Issue, error) {
		if r.keys == nil {
			r.keys = map[string]keyedAnswer{}
		}
		var refusal *dispatch.Error
		if errors.As(err, &refusal) {
			echoed := *refusal
			echoed.Echoed = true
			err = &echoed
		}
		r.keys[key] = keyedAnswer{issue: written, err: err}
		return written, err
	}
	if r.err != nil {
		var refusal *dispatch.Error
		if errors.As(r.err, &refusal) && refusal.Code != "" && refusal.Status/100 == 4 {
			return store(dispatch.Issue{}, refusal)
		}
		return dispatch.Issue{}, r.err
	}
	if err := r.changedSince(reading); err != nil {
		return store(dispatch.Issue{}, err)
	}
	written, err := store(r.write(reading.Key, status), nil)
	if r.lostStatusAnswer != nil {
		return dispatch.Issue{}, r.lostStatusAnswer
	}
	return written, err
}

func (r *statusRecorder) kept(reading dispatch.Issue, status string) (dispatch.Issue, error) {
	if r.keeps == "" {
		return dispatch.Issue{}, nil
	}
	issue := dispatch.Issue{Key: reading.Key, Status: r.keeps, LastSeq: reading.LastSeq}
	return issue, &dispatch.StatusKept{Asked: status, Issue: issue}
}

func (r *statusRecorder) changedSince(reading dispatch.Issue) error {
	if r.err != nil {
		return r.err
	}
	if reading.LastSeq != r.issues[reading.Key].LastSeq {
		return &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "the issue changed since the sequence you read"}
	}
	return nil
}

func (r *statusRecorder) actBefore(key string) {
	if act, ok := r.before[key]; ok {
		delete(r.before, key)
		act()
	}
}

func (r *statusRecorder) write(key, status string) dispatch.Issue {
	written, ok := r.issues[key]
	if !ok {
		written = dispatch.Issue{Key: key}
	}
	r.writes = append(r.writes, statusWrite{issue: key, status: status, seq: written.LastSeq})
	written.Status = status
	written.LastSeq++
	if r.issues == nil {
		r.issues = map[string]dispatch.Issue{}
	}
	r.issues[key] = written
	return written
}

func (r *statusRecorder) moved(key, status string) {
	issue := r.issues[key]
	issue.Status, issue.LastSeq = status, issue.LastSeq+1
	r.issues[key] = issue
}

func (r *statusRecorder) eventWithoutStatus(key string) {
	issue := r.issues[key]
	issue.LastSeq++
	r.issues[key] = issue
}

type keyedAnswer struct {
	issue dispatch.Issue
	err   error
}

func (r *statusRecorder) HandOver(context.Context, dispatch.Issue, string) error {
	return errors.New("the architect routes hand nothing over")
}

func (r *statusRecorder) ReleaseClaim(context.Context, string) error {
	return errors.New("the architect routes release no claim")
}

func (r *statusRecorder) PostComment(_ context.Context, key, _, _ string) error {
	r.taken = append(r.taken, "PostComment "+key)
	return nil
}
func (r *statusRecorder) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	return nil, nil
}

func (r *statusRecorder) EventsAfter(_ context.Context, key string, after int64) ([]json.RawMessage, error) {
	if r.eventsErr != nil {
		return nil, r.eventsErr
	}
	var events []json.RawMessage
	for _, event := range r.events[key] {
		if event.seq <= after {
			continue
		}
		encoded, err := json.Marshal(map[string]any{"issue_key": key, "seq": event.seq, "type": "issue.updated",
			"actor": map[string]string{"kind": event.kind, "id": event.id}, "payload": map[string]any{"changed": []string{"status"}}})
		if err != nil {
			return nil, err
		}
		events = append(events, encoded)
	}
	return events, nil
}

func (r *statusRecorder) EventsPage(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{Last: after}, nil
}

type statusEvent struct {
	seq      int64
	kind, id string
}

func (r *statusRecorder) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(r.t, "statusRecorder", key, id)
}
func (r *statusRecorder) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(r.t, "statusRecorder", project, id)
}

func (r *statusRecorder) Approval(_ context.Context, artifactID string) (dispatch.Approval, error) {
	r.reads = append(r.reads, "approval:"+artifactID)
	issue, ok := r.documents[artifactID]
	if !ok {
		return dispatch.Approval{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "artifact not found"}
	}
	primary := func(approval dispatch.Approval) dispatch.Approval {
		approval.IssueKey = issue
		return approval
	}
	if approval, shown := r.approvals[artifactID]; shown {
		return primary(approval), nil
	}
	if version, approved := r.approved[artifactID]; approved {
		return primary(dispatch.Approval{State: "approved", LatestVersion: version, Version: &version, By: dispatch.Actor{Kind: "user", ID: "alice"}}), nil
	}
	return primary(dispatch.Approval{State: "none", LatestVersion: 1}), nil
}

func (r *statusRecorder) Ask(context.Context, string) (dispatch.Ask, error) {
	return dispatch.Ask{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "ask not found"}
}

func (r *statusRecorder) Artifacts(_ context.Context, key string) ([]dispatch.Artifact, error) {
	if err, fails := r.artifactFails[key]; fails {
		return nil, err
	}
	return r.artifacts[key], nil
}

func (r *statusRecorder) Reviews(_ context.Context, artifactID string) ([]dispatch.Review, error) {
	if r.reviewReads == nil {
		r.reviewReads = map[string]int{}
	}
	r.reviewReads[artifactID]++
	if _, ok := r.documents[artifactID]; !ok {
		return nil, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "artifact not found"}
	}
	if err, fails := r.reviewFails[artifactID]; fails {
		return nil, err
	}
	return r.reviews[artifactID], nil
}

func (r *statusRecorder) WebhookAppInstalled(context.Context, string) (bool, error) {
	return true, nil
}
func (r *statusRecorder) DeliveryRank(context.Context, string, []string, []string, []string, []string) (dispatch.DeliveryRankAnswer, error) {
	return dispatch.DeliveryRankAnswer{}, dispatch.ErrNoDeliveryRankRoute
}
func (r *statusRecorder) ArtifactChanges(context.Context, string, int, int) (documents.ArtifactChanges, error) {
	return documents.ArtifactChanges{}, nil
}
func (r *statusRecorder) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}

func (r *statusRecorder) PutGatedSteps(_ context.Context, project string, _ []string) error {
	r.taken = append(r.taken, "PutGatedSteps "+project)
	return nil
}

func (r *statusRecorder) PutStep(_ context.Context, key, _ string, _ report.StepWrite) error {
	r.taken = append(r.taken, "PutStep "+key)
	return nil
}
func (r *statusRecorder) PutStepRating(_ context.Context, key, _ string, _ report.StepRatingWrite) error {
	r.taken = append(r.taken, "PutStepRating "+key)
	return nil
}
func (r *statusRecorder) PutStepExperiment(_ context.Context, key, _ string, _ report.StepExperimentWrite) error {
	r.taken = append(r.taken, "PutStepExperiment "+key)
	return nil
}
func (r *statusRecorder) PutStepCommits(_ context.Context, key, _ string, _ report.StepCommitsWrite) error {
	r.taken = append(r.taken, "PutStepCommits "+key)
	return nil
}
func (r *statusRecorder) PutPlan(_ context.Context, key, _ string, _ report.PlanWrite) error {
	r.taken = append(r.taken, "PutPlan "+key)
	return nil
}
func (r *statusRecorder) PutAttestation(_ context.Context, key string, _ dispatch.AttestationKey, _ report.AttestationWrite) error {
	r.taken = append(r.taken, "PutAttestation "+key)
	return nil
}
func (r *statusRecorder) PutDesignGates(_ context.Context, key string, _ []dispatch.DesignGateDocument, _ *bool) error {
	r.taken = append(r.taken, "PutDesignGates "+key)
	return nil
}

var errNoOutageRoute = errors.New("this fake Dispatch serves no outage route")

func (r *statusRecorder) OutageJoin(context.Context, dispatch.OutageJoin) (string, error) {
	return "", errNoOutageRoute
}
func (r *statusRecorder) OutageEnd(context.Context, string, int64, int64) error {
	return errNoOutageRoute
}

func (r *statusRecorder) UploadArtifact(_ context.Context, key, name, _, _ string) (string, error) {
	r.taken = append(r.taken, "UploadArtifact "+key)
	return name, nil
}

func (r *statusRecorder) PutRoleHolders(_ context.Context, key string, _ []dispatch.RoleHolder) error {
	r.taken = append(r.taken, "PutRoleHolders "+key)
	return nil
}

var _ dispatch.Client = (*statusRecorder)(nil)

func newArchitectHarness(t *testing.T, grants *credential.Grants, refusal *intake.Refusal) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	return newArchitectHarnessGating(t, nil, grants, refusal)
}

func newArchitectHarnessGating(t *testing.T, steps []record.DesignStep, grants *credential.Grants, refusal *intake.Refusal, adjust ...func(*Options)) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	if grants == nil {
		grants = credential.New(nil)
	}
	facts, statuses := &factRecorder{refusal: refusal}, &statusRecorder{issues: map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", LastSeq: 7}}}
	opts := Options{
		Supervisor:      h.supervisor,
		BootTokens:      h.tokens,
		Project:         testProject,
		DispatchProject: testDispatchProject,
		OperatorToken:   testOperatorToken,
		Controller:      h.store,
		Steps:           steps,
		Grants:          grants,
		Pool:            h.store.Pool(),
		Record:          record.NewStore(),
		Handlers:        []intake.Handler{facts},
		Dispatch:        statuses,
		Log:             slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}
	for _, change := range adjust {
		change(&opts)
	}
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	return h, facts, statuses
}

const treeGeneration = 1

func seedTree(t *testing.T, h *harness, root string, children ...string) {
	t.Helper()
	issues := []record.Issue{{
		Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root,
		Generation: treeGeneration, Status: "in_progress",
	}}
	for _, child := range children {
		parent := root
		issues = append(issues, record.Issue{
			Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent,
			Generation: treeGeneration, Status: "in_progress",
		})
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		for _, issue := range issues {
			if _, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Planning); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the tree of %s: %v", root, err)
	}
}

type liveClaim struct {
	h       *harness
	token   claim.Token
	session string
	tree    string
	issue   string
}

func newLiveClaim(t *testing.T, h *harness, issue string, role claim.Role) liveClaim {
	t.Helper()
	return newLiveClaimIn(t, h, issue, issue, role)
}

func newLiveClaimIn(t *testing.T, h *harness, tree, issue string, role claim.Role) liveClaim {
	t.Helper()
	token, boot := h.launchIn(tree, issue, role)
	session := "ses_" + string(role) + "_" + issue
	h.registered(boot, session)
	c := liveClaim{h: h, token: token, session: session, tree: tree, issue: issue}
	working(t, h, token)
	return c
}

func working(t *testing.T, h *harness, token claim.Token) {
	t.Helper()
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: machine.Claim().Session, Launcher: true}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: token, Generation: machine.Claim().Generation}); err != nil {
		t.Fatalf("start the turn on %s: %v", token, err)
	}
}

func issueGeneration(t *testing.T, h *harness, issue string) uint64 {
	t.Helper()
	var generation uint64
	err := h.store.Pool().QueryRow(context.Background(),
		"select generation from issues where key = $1", issue).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return 1
	}
	if err != nil {
		t.Fatalf("read the generation of %s: %v", issue, err)
	}
	return generation
}

func planTasksOf(t *testing.T, h *harness, key string) map[string]record.PlanTask {
	t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = record.NewStore().Plan(ctx, tx, key, 1)
		return err
	}); err != nil {
		t.Fatalf("read the plan of %s: %v", key, err)
	}
	byID := make(map[string]record.PlanTask, len(stored.Tasks))
	for _, row := range stored.Tasks {
		byID[row.Task] = row
	}
	return byID
}
