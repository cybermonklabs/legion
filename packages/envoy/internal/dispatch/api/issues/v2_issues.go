package issues

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var stepMissingRefusal = apicode.Refusal{Condition: apicode.StepMissing, Code: apicode.StepNotFound}

const stepRecordText = "attempt its place among the issue's runs of the same task, step and kind from 1, rating and " +
	"rating_reason a retro's alone, experiment and variant the experiment a draw put the issue in and the " +
	"variant it drew there, start_commit, end_commit and fix_check the commits the run's task's head was at " +
	"when it started and when it ended and the block id of the CI check a fix run fixes, and repo and " +
	"pull_request the pull request the run worked on, its repository as owner/name and its number, each null " +
	"where the run holds none"

const DependencyConflictText = "A write that meets other writes of the same parents or dependencies at each of its attempts " +
	"is 503 WRITE_CONFLICT with Retry-After: it changed nothing, so send the same request again. "

const stepEventText = "A closed issue takes a write too, and a write that sets a field appends one step.recorded, " +
	"carrying the record as this route answers it and changed, the fields that write set; a write that sets no " +
	"field appends none. The event is published on notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded, " +
	"with issue_key and project in the event: no issue owns it, so no issue event list holds it and the write never " +
	"moves the issue's sequence. It is quiet and notifies nobody."

const planEventText = "A closed issue takes a write too. But while the issue's own team holds its plan task, a task-form " +
	"write needs an active Legion issue. A write that sets a field appends one plan.recorded, " +
	"carrying the stored plan and changed, the fields that write set. A write at the version the " +
	"plan holds that fills missing attesters or block identities sets version and tasks. A write that sets no " +
	"field, or one sent again, appends none. A task's fixes_defect names a defect report UUID recorded on the issue. " +
	"An optional cancellations array gives each removed task's id and reason. A cancellation or transfer write that " +
	"selects a new plan version saves its answer as that version's receipt. Dispatch checks the writer's current plan " +
	"authority before it reads that receipt: a writer that no longer holds that authority is refused before Dispatch " +
	"compares the bodies. After that check, the same write sent again answers its first plan record. When a task-form " +
	"write for that plan id and version reaches the receipt, Dispatch compares its decoded body, actor aside, not its " +
	"bytes. A different body is 400 PLAN_INPUT. " +
	"The event is published on " +
	"notifications.dispatch.record.<PROJECT>.<KEY>.plan.recorded, with issue_key and project in the event: no issue " +
	"owns it, so no issue event list holds it and it does not move the issue's sequence. The event is quiet: its " +
	"notify flag is false. The outbox still uses it to wake the issue and the issues that depend on it. The same " +
	"write can also append events that an issue owns. For example, a message.created can tell the current " +
	"architect that a cancelled task's pull request is still open. Such an event moves that issue's sequence."

// planSourceDefaultText says, for both plan routes, how putIssuePlanFrom answers a task-form write
// with source default once the issue's newest plan has source owner.
const planSourceDefaultText = "A task-form write with source default writes nothing if the issue's newest plan has source " +
	"owner and the same or a later generation, unless the write passes over that plan. It passes over an owner plan of " +
	"tasks whose plan_group is owner or unset when the proven daemon of the issue's project writes plan_group default, " +
	"with passes_over_version set to that plan's version and generation set to that plan's generation, while the issue " +
	"has no task attempt and no recorded step. The default plan it writes then becomes the issue's newest plan. " +
	"Otherwise, if no earlier step answers, it answers 200 with that plan, under the " +
	"plan's own id, or 400 PLAN_INPUT if it names transfers. This check comes before Dispatch validates the plan record " +
	"that it would store. "

// planInputText says, for both plan routes, what plan validation (workflowstore.PlanWrite) refuses
// of the id and of a null, and which body is 400 INVALID_JSON. encoding/json decodes a null as an
// absent value.
const planInputText = "The id must be a UUID: plan validation refuses any other id with 400 PLAN_INPUT. A body that " +
	"does not decode, such as one with a string in generation, is 400 INVALID_JSON. A null decodes as an absent " +
	"value, so plan validation refuses a null source with 400 PLAN_INPUT. "

var (
	ParentLoopRefusal     = apicode.Refusal{Condition: apicode.ParentLoop, Code: apicode.ParentCycle}
	dependencyLoopRefusal = apicode.Refusal{Condition: apicode.DependencyLoop, Code: apicode.DependencyCycle}

	dependencyTreesRefusal = apicode.Refusal{Condition: apicode.DependencyTreesPastBound, Code: apicode.DependencyCycle}
)

var (
	issueRefInvalidRefusal = apicode.Refusal{Condition: apicode.IssueRefInvalid, Code: apicode.InvalidIssueRef}
)

func issueFieldRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.ValuePastBoundRefusal, core.AssigneeNotSignedInRefusal, core.PriorityInvalidRefusal,
		core.LabelsInvalidRefusal,
		{Condition: apicode.PriorityZeroWithoutP0Scope, Code: apicode.OAuthScopeRequired},
		{Condition: apicode.AdvancesInvalid, Code: apicode.AdvancesInput},
		{Condition: apicode.BlockedByInvalid, Code: apicode.BlockedByInput},
		{Condition: apicode.NeedsInvalid, Code: apicode.NeedsInput},
		{Condition: apicode.ComponentsInvalid, Code: apicode.ComponentsInput},
		{Condition: apicode.DueDateInvalid, Code: apicode.DueDateInput},
		{Condition: apicode.IssueInputInvalid, Code: apicode.InvalidIssue},
		{Condition: apicode.ParentInvalid, Code: apicode.ParentInput},
		{Condition: apicode.ParentChainTooDeep, Code: apicode.ParentTooDeep},
	}, more...)
}

var (
	claimHolderMovedRefusal   = apicode.Refusal{Condition: apicode.ClaimHolderMoved, Code: apicode.ClaimContended}
	issueHeldByAnotherRefusal = apicode.Refusal{Condition: apicode.IssueHeldByAnother, Code: apicode.IssueClaimed}
)

func claimCycleRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.IssueMissingRefusal, claimHolderMovedRefusal, issueHeldByAnotherRefusal,
		core.EnvoyUnreachableRefusal, apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
	}, more...)
}

// record writes (readResultRequest, checkResultInput.refusal, refuseMissingNegativeControl), with
func checkResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.DocumentRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.GitHubReadFailedRefusal, resultInputInvalidRefusal,
		{Condition: apicode.ResultCountsContradict, Code: apicode.ResultContradicts},
		{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
		{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
		{Condition: apicode.ResultOfCICheck, Code: apicode.CheckProvedByCI},
		{Condition: apicode.ResultCommitUnheld, Code: apicode.ResultCommitUnknown},
		{Condition: apicode.ResultPassWithoutNegativeControl, Code: apicode.NegativeControlRequired},
	}...), more...)
}

var (
	resultInputInvalidRefusal = apicode.Refusal{Condition: apicode.ResultInputInvalid, Code: apicode.ResultInput}
	stepInputInvalidRefusal   = apicode.Refusal{Condition: apicode.StepInputInvalid, Code: apicode.StepInput}
	stepOfAnotherIssueRefusal = apicode.Refusal{Condition: apicode.StepOfAnotherIssue, Code: apicode.StepOtherIssue}
	stepWriterRefusal         = apicode.Refusal{Condition: apicode.StepWriterNotTheDaemon, Code: apicode.StepWriter}
)

var daemonRecordProofRefusal = apicode.Refusal{Condition: apicode.DaemonRecordSessionUnproven, Code: apicode.StepWriter}

func stepWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.IssueMissingRefusal, stepMissingRefusal, stepInputInvalidRefusal,
		stepOfAnotherIssueRefusal, stepWriterRefusal,
	}, more...)
}

func attestationWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal, stepInputInvalidRefusal, stepWriterRefusal, daemonRecordProofRefusal}
}

const issueClaimText = "The status does not move. Answers the issue with legion_managed_status beside it: true when " +
	"the issue carries the legion label in any case, or sits under one that does, which means the Legion daemon owns " +
	"the status and a status another writer sets is undone. 409 CLAIM_CONTENDED means the holder changed twice while " +
	"the request ran, so nothing was applied and nobody's liveness was checked: read the issue and retry."

var (
	v2ClaimRefusals = []core.RouteAnswer{{Status: http.StatusConflict, Body: core.IssueClaimedError{}}}
)

type issueListV2Query struct {
	core.IssueFiltersV2 `dispatch:"private"`
	Project             []string `query:"project"`
	Ref                 *string  `query:"ref"`
}

type projectIssuesV2Query struct {
	core.IssueFiltersV2 `dispatch:"private"`
}

type IssueReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion,blocker_evidence,plan_needs,pull_request,approval_gate,conversation_nodes"`
	Exclude []string `query:"exclude,comma" enum:"artifacts"`
}

type IssueReadV2 struct {
	model.Issue
	Blocks               *[]string                        `json:"blocks,omitempty"`
	PlanNeeds            *[]model.IssuePlanNeed           `json:"plan_needs,omitempty"`
	PlanNeededBy         *[]model.IssuePlanNeed           `json:"plan_needed_by,omitempty"`
	CommentCount         *int                             `json:"comment_count,omitempty"`
	Artifacts            []core.ArtifactV2                `json:"artifacts,omitzero"`
	Progress             *model.IssueProgress             `json:"progress,omitempty"`
	OpenAsks             *[]displaymodel.AskV2            `json:"open_asks,omitempty"`
	Children             *[]model.IssueChild              `json:"children,omitempty"`
	DesignGates          *[]core.IssueDesignGate          `json:"design_gates,omitempty"`
	Reach                *IssueReachV2                    `json:"reach,omitempty"`
	ReferencedByCount    *int                             `json:"referenced_by_count,omitempty"`
	Legion               *core.LegionIssueResponse        `json:"legion,omitempty"`
	StartWait            string                           `json:"start_wait,omitempty" enum:"daemon_not_configured,daemon_unreachable,dependency,capacity,approval,held,awaiting_daemon"`
	StartHoldReason      string                           `json:"start_hold_reason,omitempty"`
	BlockerEvidence      *issueBlockerEvidence            `json:"blocker_evidence,omitempty"`
	PullRequest          *core.IssuePullRequest           `json:"pull_request,omitempty"`
	ApprovalGate         *[]displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	ConversationNodes    *bool                            `json:"conversation_nodes,omitempty"`
	ComponentsReasonTree displaymodel.DisplayTree         `json:"components_reason_tree,omitempty"`
}

type IssueReachV2 struct {
	model.IssueRouteReach
	model.IssueClaimLiveness
}

type PatchIssueV2Input struct {
	core.UpdateIssueInput `dispatch:"private"`
	DesignGates           *[]issueDesignGateInput `json:"design_gates"`
	DesignGatesOpen       json.RawMessage         `json:"design_gates_open"`
	IncludeChildren       *bool                   `json:"include_children,omitempty"`
	UnlinkChildren        *bool                   `json:"unlink_children,omitempty"`
	DryRun                *bool                   `json:"dry_run,omitempty"`
	IncludeParent         *bool                   `json:"include_parent,omitempty"`
}

func (body PatchIssueV2Input) IsStatusChange() bool {
	for _, option := range []*bool{body.IncludeChildren, body.UnlinkChildren, body.IncludeParent, body.DryRun} {
		if option != nil && *option {
			return true
		}
	}
	return false
}

func (body PatchIssueV2Input) CheckedDesignGates(warn func(string, ...string)) ([]core.IssueDesignGate, error) {
	if body.DesignGates == nil {
		return nil, nil
	}
	if body.FoldedInto != nil || body.FoldReason != nil {
		return nil, core.Errorf(apicode.InvalidIssue, "a fold cannot also write design_gates")
	}
	return DesignGatesOf(*body.DesignGates, warn)
}

// CheckedGatesOpen is the design_gates_open the request sent, nil where it sent none.
func (body PatchIssueV2Input) CheckedGatesOpen() (*core.GatesOpen, error) {
	if body.DesignGatesOpen == nil {
		return nil, nil
	}
	if body.DesignGates == nil {
		return nil, core.Errorf(apicode.InvalidIssue, "design_gates_open goes with design_gates, the set of documents whose gate it tells of")
	}
	var sent core.GatesOpen
	if err := json.Unmarshal(body.DesignGatesOpen, &sent.Open); err != nil {
		return nil, core.Errorf(apicode.InvalidIssue, "design_gates_open is true, false or null")
	}
	return &sent, nil
}

func (s *Server) patchIssueKeyedFor() func(*http.Request) (core.KeyedRoute, bool) {
	statusChange := s.StatusChangeKeyedRoute()
	admission := core.KeyedRoute{Replay: issueAdmissionReplay(s.Server)}
	return func(r *http.Request) (core.KeyedRoute, bool) {
		body := core.V2Body[PatchIssueV2Input](r)
		switch {
		case body.IsStatusChange():
			return statusChange, true
		case body.CheckAdmission:
			return admission, true
		default:
			return core.KeyedRoute{}, false
		}
	}
}

func (body PatchIssueV2Input) StatusChangeInput() (core.StatusChangeInput, error) {
	fields := body.UpdateIssueInput
	if body.DesignGates != nil || body.DesignGatesOpen != nil || fields.Title != nil || fields.Rank != nil || fields.Labels != nil ||
		fields.LabelsAdd != nil || fields.Priority != nil || fields.Route != nil ||
		fields.Assignee != nil ||
		fields.Waits.Provided || fields.NeedsAdd != nil || fields.NeedsRemove != nil ||
		fields.Advances != nil || fields.AdvancesRevision != nil ||
		fields.Components != nil || fields.DueDate != nil || fields.RefuseOpenForeignChildren || fields.FoldedInto != nil || fields.FoldReason != nil {
		return core.StatusChangeInput{}, core.Errorf(apicode.StatusChangeInput, "send status-change options with status, expected_sequence and actor only; send other fields separately")
	}
	input := core.StatusChangeInput{
		ExpectedSeq: fields.ExpectedSeq, Actor: fields.Actor,
		ExternalLinks: fields.ExternalLinks, Repo: fields.Repo, Parent: fields.Parent,
	}
	if fields.Status != nil {
		input.Status = *fields.Status
	}
	input.IncludeChildren = body.IncludeChildren != nil && *body.IncludeChildren
	input.UnlinkChildren = body.UnlinkChildren != nil && *body.UnlinkChildren
	input.DryRun = body.DryRun != nil && *body.DryRun
	return input, nil
}

type issueCollaboratorsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type collaboratorV2 struct {
	Kind      string                   `json:"kind" enum:"user,session"`
	Login     string                   `json:"login,omitempty"`
	SessionID string                   `json:"session_id,omitempty"`
	Title     *string                  `json:"title,omitempty"`
	Reasons   []string                 `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt    *string                  `json:"last_at"`
	Legion    *core.CollaboratorLegion `json:"legion,omitempty"`
}

type issueCollaboratorsV2 struct {
	core.Page[collaboratorV2] `dispatch:"private"`
	IssueKey                  string `json:"issue_key"`
	LegionRegistry            string `json:"legion_registry" enum:"ok,unavailable"`
}

type IssueDecisionsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"open_questions,entries"`
	View           string   `query:"view" enum:"spec-marks"`
}

type IssueDecisionsV2 struct {
	core.Page[displaymodel.Decision] `dispatch:"private"`
	Document                         *string               `json:"document"`
	OpenQuestions                    *[]displaymodel.AskV2 `json:"open_questions,omitempty"`
	Entries                          *[]decisionEntry      `json:"entries,omitempty"`
}

type keepDecisionStateInput struct {
	State      string `json:"state"`
	TextSHA256 string `json:"text_sha256" required:"true"`
}

type issueReferencesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Relation       []string `query:"relation,comma" enum:"members,links,linked_from,mentions_out,mentions_in"`
}

func (query issueReferencesV2Query) relations() ([]string, error) {
	if len(query.Relation) == 0 {
		return []string{"members"}, nil
	}
	named := slices.DeleteFunc([]string{"members", "links", "linked_from", "mentions_out", "mentions_in"}, func(relation string) bool {
		return !slices.Contains(query.Relation, relation)
	})
	if len(named) > 1 && slices.ContainsFunc(named, isMentionList) {
		return nil, core.Errorf(apicode.InvalidQuery, "relation must name mentions_out or mentions_in alone: a mention list is read with no other list")
	}
	return named, nil
}

func isMentionList(relation string) bool {
	return relation == "mentions_out" || relation == "mentions_in"
}

type listedReferenceV2 struct {
	relation string
	link     refs.SummaryLink
}

type referenceRowV2 struct {
	Relation string `json:"relation" enum:"members,links,linked_from,mentions_out,mentions_in"`
	model.ReferenceLink
	Artifact       *core.ArtifactV2         `json:"artifact"`
	NameTree       displaymodel.DisplayTree `json:"name_tree,omitempty"`
	AlsoReferences bool                     `json:"also_references,omitempty"`
}

type referenceSummaryV2 struct {
	Links      referenceDirectionV2 `json:"links"`
	LinkedFrom referenceDirectionV2 `json:"linked_from"`
}

type referenceDirectionV2 struct {
	Deliberate []referenceSummaryRowV2          `json:"deliberate"`
	Mentions   core.Page[referenceSummaryRowV2] `json:"mentions"`
}

type referenceSummaryRowV2 struct {
	model.ReferenceLink
	NameTree       displaymodel.DisplayTree `json:"name_tree,omitempty"`
	AlsoReferences bool                     `json:"also_references,omitempty"`
}

var referenceRowsV2Statement = `
	select ` + docs.ArtifactColumns + `, latest.number, latest.written_at, latest.size, ` + model.KeptVersionCount + `
	from artifacts` + docs.ArtifactDeletionJoin + `
	join lateral (
		select v.number, v.created_at as written_at, ` + versions.SizeOf("v") + ` as size
		from artifact_versions v where v.artifact_id = artifacts.id order by v.number desc limit 1
	) latest on true
	where artifacts.id = any($1::uuid[])`

func loadReferenceRowsV2(ctx context.Context, q core.Queryer, ids []string) (map[string]core.ArtifactV2, error) {
	documents := make(map[string]core.ArtifactV2, len(ids))
	if len(ids) == 0 {
		return documents, nil
	}
	rows, err := q.Query(ctx, referenceRowsV2Statement, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var head core.ArtifactHead
		artifact, err := docs.ScanArtifact(rows, &head.Number, &head.WrittenAt, &head.Size, &head.Count)
		if err != nil {
			return nil, err
		}
		documents[artifact.ID] = core.NewArtifactV2(ctx, artifact, head)
	}
	return documents, rows.Err()
}

func (s *Server) issueReferencePageV2(ctx context.Context, who model.Actor, key string, relations []string, page core.PageQuery) (core.Page[listedReferenceV2], error) {
	if isMentionList(relations[0]) {
		links, total, err := s.closureMentions(ctx, who, key, relations[0] == "mentions_in", page)
		listed := make([]listedReferenceV2, len(links))
		for index, link := range links {
			listed[index] = listedReferenceV2{relation: relations[0], link: link}
		}
		return core.Page[listedReferenceV2]{Items: listed, Total: total, Limit: page.Limit, Offset: page.Offset}, err
	}
	closure, err := s.issueClosure(ctx, who, key)
	if err != nil {
		return core.Page[listedReferenceV2]{}, err
	}
	return core.PageOf(issueReferenceRowsV2(closure, relations), page), nil
}

func issueReferenceRowsV2(closure refs.References, relations []string) []listedReferenceV2 {
	var listed []listedReferenceV2
	for _, relation := range relations {
		links := closure.Links
		if relation == "linked_from" {
			links = closure.LinkedFrom
		}
		for _, link := range links {
			if relation != "members" || link.Node.Kind == "artifact" {
				listed = append(listed, listedReferenceV2{relation: relation, link: refs.SummaryLink{ReferenceLink: link}})
			}
		}
	}
	return listed
}

func referenceRowsV2(ctx context.Context, q core.Queryer, listed []listedReferenceV2, trees bool) ([]referenceRowV2, error) {
	rows := make([]referenceRowV2, len(listed))
	var documentRows []int
	var ids []string
	for index, reference := range listed {
		rows[index].Relation, rows[index].ReferenceLink = reference.relation, reference.link.ReferenceLink
		rows[index].AlsoReferences = reference.link.AlsoReferences
		if (reference.relation == "links" || reference.relation == "members") && reference.link.Node.Kind == "artifact" {
			documentRows = append(documentRows, index)
			ids = append(ids, reference.link.Node.ID)
		}
	}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range rows {
			reader.TextIn(core.GraphTextMode(rows[index].Node), &rows[index].NameTree, rows[index].Name)
		}
	})
	documents, err := loadReferenceRowsV2(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for _, index := range documentRows {
		document, ok := documents[rows[index].Node.ID]
		if !ok {
			return nil, fmt.Errorf("reference target %q disappeared while loading closure", rows[index].Node.ID)
		}
		rows[index].Artifact = &document
	}
	return rows, nil
}

type issueSubscribersV2Query struct {
	core.SessionListQuery `dispatch:"private"`
}

type issueStepsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type issueStepTasksV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[issueListV2Query](r)
	if issueListContinuationRefused(w, r, query.IssueFiltersV2) {
		return
	}
	projects := make([]string, 0, len(query.Project))
	for _, project := range query.Project {
		projects = append(projects, strings.TrimSpace(project))
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.AnswerIssueListV2(w, r, viewer, projects, query.Ref, query.IssueFiltersV2, core.RequestKeyLogin(caller, human))
}

func (s *Server) listProjectIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !viewer.All && !slices.Contains(viewer.Sees, key) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	filters := core.V2Query[projectIssuesV2Query](r).IssueFiltersV2
	if issueListContinuationRefused(w, r, filters) {
		return
	}
	s.AnswerIssueListV2(w, r, viewer, []string{key}, nil, filters, core.RequestKeyLogin(caller, human))
}

func (s *Server) createIssueV2(w http.ResponseWriter, r *http.Request) {
	s.CreateIssueFrom(w, r, core.V2Body[core.CreateIssueInput](r), nil)
}

func (s *Server) patchIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[PatchIssueV2Input](r)
	if body.IsStatusChange() {
		input, err := body.StatusChangeInput()
		if err != nil {
			s.WriteStatusChangeRefusal(w, r, err, nil)
			return
		}
		s.changeIssueStatusFrom(w, r, input)
		return
	}
	gates, err := body.CheckedDesignGates(apiform.LoneCRWarner(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	open, err := body.CheckedGatesOpen()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, core.IssueWriteCall{Fields: body.UpdateIssueInput, Gates: gates, GatesOpen: open})
}

func (s *Server) releaseIssueClaimV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, core.V2Body[core.ActorInput](r).Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.releaseIssueClaimAs(w, r, actor)
}

func (s *Server) claimIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.claimIssueAs(w, r, core.V2Body[ClaimIssueInput](r))
}

func (s *Server) listIssueCollaboratorsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	collaborators, err := s.issueCollaboratorsOf(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows := make([]collaboratorV2, 0, len(collaborators.People)+len(collaborators.Agents))
	for _, person := range collaborators.People {
		rows = append(rows, collaboratorV2{Kind: person.Kind, Login: person.Login, Reasons: person.Reasons, LastAt: person.LastAt})
	}
	for _, agent := range collaborators.Agents {
		rows = append(rows, collaboratorV2{
			Kind: agent.Kind, SessionID: agent.SessionID, Title: agent.Title, Reasons: agent.Reasons, LastAt: agent.LastAt,
			Legion: agent.Legion,
		})
	}
	core.WriteJSON(w, http.StatusOK, issueCollaboratorsV2{
		Page:           core.PageOf(rows, core.V2Query[issueCollaboratorsV2Query](r).PageQuery),
		IssueKey:       key,
		LegionRegistry: collaborators.LegionRegistry,
	})
}

func (s *Server) getIssueCoverageV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	coverage, err := s.IssueCoverage(r.Context(), s.Deps.Store.Pool, s.RequestReader(r), key, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	core.WriteJSON(w, http.StatusOK, coverage)
}

func (s *Server) putDecisionStateV2(w http.ResponseWriter, r *http.Request) {
	if !core.DecodedWriteSchema(r) {
		s.UnderDecodedWriteSchema(w, r, s.putDecisionStateV2)
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	key, blockID := r.PathValue("key"), r.PathValue("block_id")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	body := core.V2Body[keepDecisionStateInput](r)
	if body.TextSHA256 == "" {
		core.WriteError(w, r, apicode.InvalidKeep, "text_sha256 is the text_sha256 the decision was read at")
		return
	}
	document, decision, onNode, err := s.issueDecisionOf(r.Context(), actor, key, blockID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if refusal := core.ArtifactDeletedError(document); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if decision.TextSHA256 != body.TextSHA256 {
		core.WriteError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	if kept := decision.Kept; kept != nil {
		present := body
		present.TextSHA256 = kept.TextSHA256
		keeper := apiform.SetBy(apiform.IdentityOf(model.Actor{Kind: "user", ID: kept.KeptBy}))
		if apiform.ChangesNothing(body, present, keeper, apiform.IdentityOf(actor)) {
			core.WriteJSON(w, http.StatusOK, *kept)
			return
		}
	}
	keep, err := s.WriteDecisionKeep(r.Context(), actor, document, decision, onNode)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, keep)
}

func issueReferencesV2ETag(relations string, answer core.Page[referenceRowV2]) (string, error) {
	encoded, err := json.Marshal(answer)
	if err != nil {
		return "", fmt.Errorf("hash the %s page of an issue's references: %w", relations, err)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nrelation=%s\n", relations)
	_, _ = hash.Write(encoded)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`, nil
}

func (s *Server) listIssueReferencesV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueReferencesV2Query](r)
	relations, err := query.relations()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	named := strings.Join(relations, ",")
	var shape core.ReadShape
	shape.Page(query.PageQuery)
	shape.Members = append(shape.Members, core.ReadShapeMember{Name: "offset", Value: strconv.Itoa(query.Offset)},
		core.ReadShapeMember{Name: "relation", Value: named})
	core.NoteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if !isMentionList(relations[0]) && !s.RequireIssueV2(w, r, key) {
		return
	}
	listed, err := s.issueReferencePageV2(r.Context(), s.RequestReader(r), key, relations, query.PageQuery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := referenceRowsV2(r.Context(), s.Deps.Store.Pool, listed.Items, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := core.Page[referenceRowV2]{Items: rows, Total: listed.Total, Limit: listed.Limit, Offset: listed.Offset}
	etag, err := issueReferencesV2ETag(named, answer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if core.AnswerNotModified(w, r, etag) {
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) getIssueReferenceSummaryV2(w http.ResponseWriter, r *http.Request) {
	core.NoteReadShape(r.Context(), core.ReadShape{Members: []core.ReadShapeMember{{Name: "relation", Value: "summary"}}})
	out, in, err := s.closureSummary(r.Context(), s.RequestReader(r), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := referenceSummaryV2{Links: newReferenceDirectionV2(out), LinkedFrom: newReferenceDirectionV2(in)}
	texttrees.ShapeBuilt(texttrees.Wanted(r), func(reader *texttrees.Reader) {
		for _, rows := range [...][]referenceSummaryRowV2{answer.Links.Deliberate, answer.Links.Mentions.Items, answer.LinkedFrom.Deliberate, answer.LinkedFrom.Mentions.Items} {
			for index := range rows {
				reader.TextIn(core.GraphTextMode(rows[index].Node), &rows[index].NameTree, rows[index].Name)
			}
		}
	})
	core.WriteJSON(w, http.StatusOK, answer)
}

func newReferenceDirectionV2(links refs.DirectionSummary) referenceDirectionV2 {
	rows := func(links []refs.SummaryLink) []referenceSummaryRowV2 {
		listed := make([]referenceSummaryRowV2, len(links))
		for index, link := range links {
			listed[index] = referenceSummaryRowV2{ReferenceLink: link.ReferenceLink, AlsoReferences: link.AlsoReferences}
		}
		return listed
	}
	return referenceDirectionV2{
		Deliberate: rows(links.Deliberate),
		Mentions:   core.Page[referenceSummaryRowV2]{Items: rows(links.Mentions), Total: links.MentionCount, Limit: summaryMentions},
	}
}

func (s *Server) recordIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.recordCheckResultFrom(w, r, core.ResultWrite{CheckResultInput: core.V2Body[core.CheckResultInput](r)})
}

func (s *Server) dryRunIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.dryRunCheckResultFrom(w, r, core.ResultWrite{CheckResultInput: core.V2Body[core.CheckResultInput](r)})
}

func (s *Server) listIssueSubscribersV2(w http.ResponseWriter, r *http.Request) {
	position, err := core.V2Query[issueSubscribersV2Query](r).Position()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	project, ok := s.RequireSeenIssue(w, r, key)
	if !ok {
		return
	}
	subscribers, ok := s.OwnerSubscribersForAPI(w, r, core.IssueOwner(key), issueSubjects(project, key)...)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.SessionPage(subscribers, position, func(row core.Subscriber) string { return row.SessionID }))
}

func (s *Server) unsubscribeIssueSessionV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	person, ok := s.removesAsPerson(w, r)
	if !ok {
		return
	}
	var project string
	if person {
		project, ok = s.SubscriberIssueProject(w, r, key)
		if ok && project == "" {
			s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
			return
		}
	} else {
		project, ok = s.seenIssueProject(w, r, key)
	}
	if !ok {
		return
	}
	actor, ok := s.SubscriptionRemover(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.UnsubscribeSession(w, r, actor, core.IssueOwner(key), issueSubjects(project, key)...)
}

func (s *Server) readIssueStepTasksV2(w http.ResponseWriter, r *http.Request) (tasks []model.StepTask, ok bool) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return nil, false
	}
	read, err := s.ReadIssueSteps(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return nil, false
	}
	return read.Tasks, true
}

func (s *Server) listIssueStepsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueStepsV2Query](r)
	var shape core.ReadShape
	shape.Page(query.PageQuery)
	core.NoteReadShape(r.Context(), shape)
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(core.StepRecordsOf(tasks), query.PageQuery))
}

func (s *Server) listIssueStepTasksV2(w http.ResponseWriter, r *http.Request) {
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(tasks, core.V2Query[issueStepTasksV2Query](r).PageQuery))
}

func (s *Server) putIssueStepV2(w http.ResponseWriter, r *http.Request) {
	s.putIssueStepV2As(w, r, false)
}

// putIssueStepV2As writes the v2 step route's body, or with check judges it alone
// (writeIssueStep), and says whether the route takes it.
func (s *Server) putIssueStepV2As(w http.ResponseWriter, r *http.Request, check bool) bool {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return false
	}
	body := core.V2Body[stepWriteInput](r)
	return s.putIssueStepFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		held := body
		held.StepRun = stepHeld(body.StepRun, stored)
		if body.StartOrdinal != nil {
			held.StartOrdinal = stored.StartOrdinal
		}
		return apiform.ChangesNothing(body, held, apiform.NoSetterRecorded, "")
	}, check)
}

func stepHeld(sent report.StepRun, stored workflowstore.StepRead) report.StepRun {
	held := sent
	held.StepIdentity = identityHeld(sent.StepIdentity, stored)
	held.Session = heldText(sent.Session, stored.Session)
	held.Model = heldText(sent.Model, stored.Model)
	held.SetModel = heldText(sent.SetModel, stored.SetModel)
	held.Profile = heldText(sent.Profile, stored.Profile)
	held.Result = heldText(sent.Result, stored.Result)
	held.Report = heldText(sent.Report, stored.Report)
	if sent.StartedAt != nil {
		held.StartedAt = stored.StartedAt
	}
	if sent.EndedAt != nil {
		held.EndedAt = stored.EndedAt
	}
	if sent.ReturnedTo != nil {
		held.ReturnedTo = stored.ReturnedTo
	}
	if sent.Answers != nil {
		held.Answers = nil
		if stored.Answers != nil {
			answers := make([]report.StepAnswerInput, len(*stored.Answers))
			for index, answer := range *stored.Answers {
				answers[index] = report.StepAnswerInput(answer)
			}
			held.Answers = &answers
		}
	}
	if core.Deref(sent.Repo) != "" || sent.PullRequest != nil {
		held.Repo, held.PullRequest = nil, nil
		if stored.PullRequest != nil {
			held.Repo, held.PullRequest = &stored.PullRequest.Repo, &stored.PullRequest.Number
		}
	}
	return held
}

func identityHeld(sent report.StepIdentity, stored workflowstore.StepRead) report.StepIdentity {
	held := sent
	held.Task = heldText(sent.Task, stored.Task)
	held.Kind = heldText(sent.Kind, stored.Kind)
	held.Role = heldText(sent.Role, stored.Role)
	held.Type = heldText(sent.Type, stored.Type)
	held.Agent = heldText(sent.Agent, stored.Agent)
	if sent.Step != nil {
		held.Step = &stored.Place
	}
	if sent.Generation != nil {
		held.Generation = &stored.Generation
	}
	return held
}

func heldText(member *string, value string) *string {
	if member == nil || *member == "" {
		return member
	}
	return &value
}

func (s *Server) putIssueStepRatingV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepRatingInput](r)
	body.RatingReason = core.LineFeedsOf(body.RatingReason)
	s.putIssueStepRatingFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, ratingHeld(body, stored), apiform.NoSetterRecorded, "")
	})
}

func ratingHeld(sent stepRatingInput, stored workflowstore.StepRead) stepRatingInput {
	held := sent
	held.StepRun = stepHeld(sent.StepRun, stored)
	held.Rating, held.RatingReason = nil, nil
	if stored.Rating != nil {
		reason := lineending.ToLF(stored.Rating.Reason)
		held.Rating, held.RatingReason = &stored.Rating.Rating, &reason
	}
	return held
}

func (s *Server) putIssueStepExperimentV2(w http.ResponseWriter, r *http.Request) {
	s.putIssueStepExperimentV2As(w, r, false)
}

// putIssueStepExperimentV2As writes the v2 experiment route's body, or with check judges it alone
// (writeIssueStep), and says whether the route takes it.
func (s *Server) putIssueStepExperimentV2As(w http.ResponseWriter, r *http.Request, check bool) bool {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return false
	}
	body := core.V2Body[stepExperimentInput](r)
	return s.putIssueStepExperimentFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, experimentHeld(body, stored), apiform.NoSetterRecorded, "")
	}, check)
}

func experimentHeld(sent stepExperimentInput, stored workflowstore.StepRead) stepExperimentInput {
	held := sent
	held.StepRun = stepHeld(sent.StepRun, stored)
	held.Experiment, held.Variant = nil, nil
	if stored.Experiment != nil {
		held.Experiment, held.Variant = &stored.Experiment.Experiment, &stored.Experiment.Variant
	}
	return held
}

func commitsHeld(sent stepCommitsInput, stored workflowstore.StepRead) stepCommitsInput {
	held := sent
	held.StepIdentity = identityHeld(sent.StepIdentity, stored)
	held.StartCommit = heldText(sent.StartCommit, stored.StartCommit)
	held.EndCommit = heldText(sent.EndCommit, stored.EndCommit)
	held.FixCheck = heldText(sent.FixCheck, stored.FixCheck)
	return held
}

func (s *Server) putIssuePlanV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[core.PlanRecordInput](r)
	s.putIssuePlanFrom(w, r, body, func(stored workflowstore.Plan) bool {
		if stored.Document != nil && stored.TaskForm() && slices.ContainsFunc(stored.Tasks, func(task workflowstore.PlanTask) bool {
			return task.Text == ""
		}) {
			return false
		}
		return apiform.ChangesNothing(body, core.PlanHeld(body, stored), apiform.NoSetterRecorded, "")
	})
}
