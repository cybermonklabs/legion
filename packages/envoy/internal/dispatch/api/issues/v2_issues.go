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
	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var stepMissingRefusal = apicode.Refusal{Condition: apicode.StepMissing, Code: apicode.StepNotFound}

const stepRecordText = "attempt its place from 1 among the issue's runs of the same task, step and kind that the caller sees, " + stepMembersText

const stepMembersText = "rating and " +
	"rating_reason a retro's alone, experiment and variant the experiment a draw put the issue in and the " +
	"variant it drew there, start_commit, end_commit and fix_check the commits the run's task's head was at " +
	"when it started and when it ended and the block id of the CI check a fix run fixes, and repo and " +
	"pull_request the pull request the run worked on, its repository as owner/name and its number, each null " +
	"where the run holds none"

const hiddenRunText = "A run that an agent of a private project recorded is left out for a caller who cannot see that " +
	"project, and attempt counts the runs that are left. "

const DependencyConflictText = "A write that meets other writes of the same parents or dependencies at each of its attempts " +
	"is 503 WRITE_CONFLICT with Retry-After: it changed nothing, so send the same request again. "

const stepEventText = "A closed issue takes a write too, and a write that sets a field appends one step.recorded, " +
	"carrying the record as this route answers it, but for attempt, which each read of the event counts for its own " +
	"reader, and changed, the fields that write set; a write that sets no field appends none. The event is published on notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded, " +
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
		core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ValuePastBoundRefusal, core.AssigneeNotSignedInRefusal, PriorityInvalidRefusal,
		LabelsInvalidRefusal,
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
		core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, claimHolderMovedRefusal, issueHeldByAnotherRefusal,
		core.EnvoyUnreachableRefusal, apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
	}, more...)
}

// record writes (readResultRequest, checkResultInput.refusal, refuseMissingNegativeControl), with
func checkResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.DocumentRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.GitHubReadFailedRefusal, resultInputInvalidRefusal,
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

func stepWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, stepMissingRefusal, stepInputInvalidRefusal,
		stepOfAnotherIssueRefusal, stepWriterRefusal,
	}
}

func attestationWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, stepInputInvalidRefusal, stepWriterRefusal}
}

const issueClaimText = "The status does not move. Answers the issue with legion_managed_status beside it: true when " +
	"the issue carries the legion label in any case, or sits under one that does, which means the Legion daemon owns " +
	"the status and a status another writer sets is undone. 409 CLAIM_CONTENDED means the holder changed twice while " +
	"the request ran, so nothing was applied and nobody's liveness was checked: read the issue and retry."

var (
	v2ClaimRefusals = []routing.StatusBody{{Status: http.StatusConflict, Body: core.IssueClaimedError{}}}
)

type issueListV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	IssueFiltersV2 `dispatch:"private"`
	Project        []string `query:"project"`
	Ref            *string  `query:"ref"`
}

type projectIssuesV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	IssueFiltersV2 `dispatch:"private"`
}

type IssueReadV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion,blocker_evidence,plan_needs,pull_request,approval_gate,conversation_nodes,check_in,check_in_reminders"`
	Exclude        []string `query:"exclude,comma" enum:"artifacts"`
}

type IssueReadV2 struct {
	model.Issue
	Blocks               *[]string                        `json:"blocks,omitempty"`
	PlanNeeds            *[]model.IssuePlanNeed           `json:"plan_needs,omitempty"`
	PlanNeededBy         *[]model.IssuePlanNeed           `json:"plan_needed_by,omitempty"`
	CommentCount         *int                             `json:"comment_count,omitempty"`
	Artifacts            []documentkit.ArtifactV2         `json:"artifacts,omitzero"`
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
	PullRequest          *IssuePullRequest                `json:"pull_request,omitempty"`
	ApprovalGate         *[]displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	ConversationNodes    *bool                            `json:"conversation_nodes,omitempty"`
	ComponentsReasonTree displaymodel.DisplayTree         `json:"components_reason_tree,omitempty"`
	CheckIn              json.RawMessage                  `json:"check_in,omitempty"`
	CheckInReminders     *[]CheckInReminderView           `json:"check_in_reminders,omitempty"`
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
	CheckIn               json.RawMessage         `json:"check_in,omitempty"`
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
	open, sent, err := gatesOpenSent(body.DesignGatesOpen)
	switch {
	case !sent:
		return nil, nil
	case body.DesignGates == nil:
		return nil, core.Errorf(apicode.InvalidIssue, "design_gates_open goes with design_gates, the set of documents whose gate it tells of")
	case err != nil:
		return nil, core.Errorf(apicode.InvalidIssue, "design_gates_open is true, false or null")
	}
	return &core.GatesOpen{Open: open}, nil
}

func (body PatchIssueV2Input) StatusChangeInput() (issuekit.StatusChangeInput, error) {
	fields := body.UpdateIssueInput
	if body.CheckIn != nil {
		return issuekit.StatusChangeInput{}, core.Errorf(apicode.StatusChangeInput, "send check_in alone, with actor at most, never beside status-change options")
	}
	if body.DesignGates != nil || body.DesignGatesOpen != nil || fields.Title != nil || fields.Rank != nil || fields.Labels != nil ||
		fields.LabelsAdd != nil || fields.Priority != nil || fields.Route != nil ||
		fields.Assignee != nil ||
		fields.Waits.Provided || fields.NeedsAdd != nil || fields.NeedsRemove != nil ||
		fields.Advances != nil || fields.AdvancesRevision != nil ||
		fields.Components != nil || fields.DueDate != nil || fields.RefuseOpenForeignChildren || fields.FoldedInto != nil || fields.FoldReason != nil {
		return issuekit.StatusChangeInput{}, core.Errorf(apicode.StatusChangeInput, "send status-change options with status, expected_sequence and actor only; send other fields separately")
	}
	input := issuekit.StatusChangeInput{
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
	Kind      string              `json:"kind" enum:"user,session"`
	Login     string              `json:"login,omitempty"`
	SessionID string              `json:"session_id,omitempty"`
	Title     *string             `json:"title,omitempty"`
	Reasons   []string            `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt    *string             `json:"last_at"`
	Legion    *CollaboratorLegion `json:"legion,omitempty"`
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
	Document                         *string                 `json:"document"`
	OpenQuestions                    *[]displaymodel.AskV2   `json:"open_questions,omitempty"`
	Entries                          *[]decisionEntry        `json:"entries,omitempty"`
	IndexOwed                        *displaymodel.IndexOwed `json:"index_owed,omitempty"`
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
	Artifact       *documentkit.ArtifactV2  `json:"artifact"`
	NameTree       displaymodel.DisplayTree `json:"name_tree,omitempty"`
	AlsoReferences bool                     `json:"also_references,omitempty"`
}

type referenceSummaryV2Query struct {
	Mentions bool `query:"mentions" default:"true"`
}

type referenceSummaryV2 struct {
	Links      referenceDirectionV2 `json:"links"`
	LinkedFrom referenceDirectionV2 `json:"linked_from"`
}

type referenceDirectionV2 struct {
	Deliberate []referenceSummaryRowV2           `json:"deliberate"`
	Mentions   *core.Page[referenceSummaryRowV2] `json:"mentions"`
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

func loadReferenceRowsV2(ctx context.Context, q core.Queryer, ids []string) (map[string]documentkit.ArtifactV2, error) {
	documents := make(map[string]documentkit.ArtifactV2, len(ids))
	if len(ids) == 0 {
		return documents, nil
	}
	rows, err := q.Query(ctx, referenceRowsV2Statement, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var head documentkit.ArtifactHead
		artifact, err := docs.ScanArtifact(rows, &head.Number, &head.WrittenAt, &head.Size, &head.Count)
		if err != nil {
			return nil, err
		}
		documents[artifact.ID] = documentkit.NewArtifactV2(ctx, artifact, head)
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
			reader.TextIn(graphkit.GraphTextMode(rows[index].Node), &rows[index].NameTree, rows[index].Name)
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
	core.DeclareReadBoundAtCut(w, r, issueListingAtCutReadBound)
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[issueListV2Query](r)
	if RefuseIssueListAtCut(w, r, query.IssueFiltersV2) || issueListContinuationRefused(w, r, query.IssueFiltersV2) {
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
	core.DeclareReadBoundAtCut(w, r, issueListingAtCutReadBound)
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
	if RefuseIssueListAtCut(w, r, filters) || issueListContinuationRefused(w, r, filters) {
		return
	}
	s.AnswerIssueListV2(w, r, viewer, []string{key}, nil, filters, core.RequestKeyLogin(caller, human))
}

func (s *Server) createIssueV2(w http.ResponseWriter, r *http.Request) {
	issuekit.Of(s.Server).CreateIssueFrom(w, r, core.V2Body[issuekit.CreateIssueInput](r), nil)
}

func (s *Server) patchIssueV2(statusChange, fields core.RecoveryRoute) (http.HandlerFunc, func(*http.Request) (core.KeyedRoute, bool)) {
	pick := func(r *http.Request) core.RecoveryRoute {
		if core.V2Body[PatchIssueV2Input](r).IsStatusChange() {
			return statusChange
		}
		return fields
	}
	write := func(w http.ResponseWriter, r *http.Request) {
		if !s.RequireIssueV2(w, r, r.PathValue("key")) {
			return
		}
		if raw, ok := checkInPartOf(r); ok {
			s.patchCheckIn(w, r, raw)
			return
		}
		pick(r).Handler(w, r)
	}
	keyedFor := func(r *http.Request) (core.KeyedRoute, bool) {
		if _, ok := checkInPartOf(r); ok {
			return s.keyedCheckIn(), true
		}
		if body := core.V2Body[PatchIssueV2Input](r); !body.IsStatusChange() && !body.CheckAdmission {
			return core.KeyedRoute{}, false
		}
		return pick(r).Keyed, true
	}
	return write, keyedFor
}

func (s *Server) patchIssueStatusV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.StatusChangeRecovery]) {
	input, err := core.V2Body[PatchIssueV2Input](r).StatusChangeInput()
	if err != nil {
		s.WriteStatusChangeRefusal(w, r, err, nil)
		return
	}
	s.changeIssueStatusFrom(w, r, input, recovery)
}

func (s *Server) patchIssueFieldsV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.IssueAdmissionRecovery]) {
	body := core.V2Body[PatchIssueV2Input](r)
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
	s.answerIssueWrite(w, r, core.IssueWriteCall{Fields: body.UpdateIssueInput, Gates: gates, GatesOpen: open, Admission: recovery})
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
	routing.WriteJSON(w, http.StatusOK, issueCollaboratorsV2{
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
	coverage, err := documentkit.Of(s.Server).IssueCoverage(r.Context(), s.Deps.Store.Pool, s.RequestReader(r), key, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	routing.WriteJSON(w, http.StatusOK, coverage)
}

func (s *Server) putDecisionStateV2(w http.ResponseWriter, r *http.Request) {
	if s.AnsweredUnderWriteSchema(w, r, s.putDecisionStateV2) {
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
	document, decision, err := s.issueDecisionOf(r.Context(), actor, key, blockID)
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
	stands := func(kept *model.DecisionKeep) bool {
		if kept == nil {
			return false
		}
		present := body
		present.TextSHA256 = kept.TextSHA256
		keeper := apiform.SetBy(apiform.IdentityOf(model.Actor{Kind: "user", ID: kept.KeptBy}))
		return apiform.ChangesNothing(body, present, keeper, apiform.IdentityOf(actor))
	}
	if stands(decision.Kept) {
		routing.WriteJSON(w, http.StatusOK, *decision.Kept)
		return
	}
	keep, err := issuekit.Of(s.Server).WriteDecisionKeep(r.Context(), actor, document, decision, stands)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, keep)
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
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) getIssueReferenceSummaryV2(w http.ResponseWriter, r *http.Request) {
	mentions := core.V2Query[referenceSummaryV2Query](r).Mentions
	shape := core.ReadShape{Members: []core.ReadShapeMember{{Name: "relation", Value: "summary"}}}
	if !mentions {
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "mentions", Value: "false"})
	}
	core.NoteReadShape(r.Context(), shape)
	answer, err := s.readReferenceSummaryV2(r.Context(), s.RequestReader(r), r.PathValue("key"), mentions)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	texttrees.ShapeBuilt(texttrees.Wanted(r), func(reader *texttrees.Reader) {
		for _, direction := range [...]referenceDirectionV2{answer.Links, answer.LinkedFrom} {
			shapeSummaryNames(reader, direction.Deliberate)
			if direction.Mentions != nil {
				shapeSummaryNames(reader, direction.Mentions.Items)
			}
		}
	})
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) readReferenceSummaryV2(ctx context.Context, who model.Actor, issueKey string, mentions bool) (referenceSummaryV2, error) {
	if !mentions {
		out, in, err := s.closureDeliberate(ctx, who, issueKey)
		return referenceSummaryV2{
			Links:      referenceDirectionV2{Deliberate: newReferenceSummaryRowsV2(out)},
			LinkedFrom: referenceDirectionV2{Deliberate: newReferenceSummaryRowsV2(in)},
		}, err
	}
	out, in, err := s.closureSummary(ctx, who, issueKey)
	return referenceSummaryV2{Links: newReferenceDirectionV2(out), LinkedFrom: newReferenceDirectionV2(in)}, err
}

func shapeSummaryNames(reader *texttrees.Reader, rows []referenceSummaryRowV2) {
	for index := range rows {
		reader.TextIn(graphkit.GraphTextMode(rows[index].Node), &rows[index].NameTree, rows[index].Name)
	}
}

func newReferenceDirectionV2(links refs.DirectionSummary) referenceDirectionV2 {
	return referenceDirectionV2{
		Deliberate: newReferenceSummaryRowsV2(links.Deliberate),
		Mentions: &core.Page[referenceSummaryRowV2]{
			Items: newReferenceSummaryRowsV2(links.Mentions), Total: links.MentionCount, Limit: summaryMentions,
		},
	}
}

func newReferenceSummaryRowsV2(links []refs.SummaryLink) []referenceSummaryRowV2 {
	listed := make([]referenceSummaryRowV2, len(links))
	for index, link := range links {
		listed[index] = referenceSummaryRowV2{ReferenceLink: link.ReferenceLink, AlsoReferences: link.AlsoReferences}
	}
	return listed
}

func (s *Server) recordIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := core.V2Body[checkkit.CheckResultInput](r)
	if s.RefuseResultRole(w, r, core.V2BodyBytes(r), input.Actor, "issue") {
		return
	}
	s.recordCheckResultFrom(w, r, checkkit.ResultWrite{CheckResultInput: input})
}

func (s *Server) dryRunIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := core.V2Body[checkkit.CheckResultInput](r)
	if s.RefuseResultRole(w, r, core.V2BodyBytes(r), input.Actor, "issue") {
		return
	}
	s.dryRunCheckResultFrom(w, r, checkkit.ResultWrite{CheckResultInput: input})
}

func (s *Server) listIssueSubscribersV2(w http.ResponseWriter, r *http.Request) {
	position, err := core.V2Query[issueSubscribersV2Query](r).Position(apicode.InvalidQuery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	project, ok := s.RequireSeenIssue(w, r, key)
	if !ok {
		return
	}
	subscribers, ok := conversationkit.Of(s.Server).OwnerSubscribersForAPI(w, r, core.IssueOwner(key), issueSubjects(project, key)...)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.SessionPage(subscribers, position, func(row conversationkit.Subscriber) string { return row.SessionID }))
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
	actor, ok := conversationkit.Of(s.Server).SubscriptionRemover(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	conversationkit.Of(s.Server).UnsubscribeSession(w, r, actor, core.IssueOwner(key), issueSubjects(project, key)...)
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
	routing.WriteJSON(w, http.StatusOK, core.PageOf(StepRecordsOf(tasks), query.PageQuery))
}

func (s *Server) listIssueStepTasksV2(w http.ResponseWriter, r *http.Request) {
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(tasks, core.V2Query[issueStepTasksV2Query](r).PageQuery))
}

func (s *Server) putIssueStepV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepWriteInput](r)
	s.putIssueStepFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		held := body
		held.StepRun = stepHeld(body.StepRun, stored)
		if body.StartOrdinal != nil {
			held.StartOrdinal = stored.StartOrdinal
		}
		return apiform.ChangesNothing(body, held, apiform.NoSetterRecorded, "")
	})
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
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepExperimentInput](r)
	s.putIssueStepExperimentFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, experimentHeld(body, stored), apiform.NoSetterRecorded, "")
	})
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

var (
	PriorityInvalidRefusal = apicode.Refusal{Condition: apicode.PriorityInvalid, Code: apicode.InvalidPriority}
	LabelsInvalidRefusal   = apicode.Refusal{Condition: apicode.LabelsInvalid, Code: apicode.LabelsInput}
)

func IssueListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return core.ListRefusals(slices.Concat(core.EnvoyListenerRefusals(
		PriorityInvalidRefusal, LabelsInvalidRefusal, core.ActingSessionMismatchRefusal,
		apicode.Refusal{Condition: apicode.AdvancesFilterInvalid, Code: apicode.InvalidAdvances},
		apicode.Refusal{Condition: apicode.ClosedWindowInverted, Code: apicode.InvalidClosedWindow},
		apicode.Refusal{Condition: apicode.IssueListTextTooLong, Code: apicode.InvalidQuery},
		core.ValueInvalidRefusal,
		apicode.Refusal{Condition: apicode.CheckInBesideChangedAfter, Code: apicode.InvalidQuery},
	), continuationRefusals, more)...)
}

var continuationRefusals = []apicode.Refusal{
	{Condition: apicode.OffsetBesideContinuation, Code: apicode.PageTokenOffset},
	{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
	{Condition: apicode.ContinuationExpired, Code: apicode.PageTokenExpired},
	{Condition: apicode.ContinuationOfAnotherCaller, Code: apicode.PageTokenCaller},
	{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
}

var IssuePinnedAuthority = routing.AuthorityRule{
	Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "pinned"}, Value: "true", Scopes: routing.Scopes{model.ScopePerson},
}

var IssueUnreadAuthority = routing.AuthorityRule{
	Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "unread"}, Value: "true", Scopes: routing.Scopes{model.ScopePerson},
}

var IssueListText = fmt.Sprintf("Only issues of projects the reader may see are listed or counted, and no row names or "+
	"counts an issue the reader may not see. ancestor=<key> keeps every issue below the named issue on its parent "+
	"chain that the reader reaches through issues it may see, up to %d links across projects, excluding the named "+
	"issue itself: the walk stops at the first issue the reader may not see and keeps neither it nor anything below "+
	"it there (a leaf, an unknown key or a key of an issue the reader may not see answers an empty page). key=<key>, repeatable, "+
	"keeps those issues alone, at most %d occurrences counted before deduplication (more is 400 INVALID_QUERY "+
	"naming %d); an unknown or unreadable key adds no item, and no key matching answers an empty page. "+
	"changed_after=<event id>, an integer of 0 or more, keeps the issues whose last_event_id is above it and not "+
	"above the commit-safe horizon, in the order of last_event_id, then key, in place of the lifecycle order; each "+
	"such read examines at most %d issues after the cursor in that order, each of a project the reader may see (a "+
	"project= the reader may not see is left out, and one naming only such projects answers no item, complete at the "+
	"horizon), whatever filters it combines, and answers "+
	"beside items changed_through, the caller's next cursor (the last item's last_event_id where the page filled, "+
	"else the largest last_event_id it examined, or the horizon where it examined every issue up to the horizon), "+
	"and changed_complete, true where it examined every issue up to the horizon; total is null, changed_after=0 "+
	"reads every issue that has an event, an offset other than 0 beside it is 400 INVALID_QUERY, and the largest "+
	"last_event_id of a page changed_after did not order is no cursor. "+
	"status=, repeatable, keeps the issues standing in any of those statuses (a "+
	"blank value names none, and a value is matched as written, so a status the lifecycle does not hold matches no "+
	"issue); parent=<key> an issue's children, where the reader may see that issue (a key of an issue it may not see "+
	"answers what a key of no issue answers); label=, repeatable, the issues carrying every label named; priority=, "+
	"repeatable, 0 to 3 or none, a value matching the priority each issue resolves to, its resolved_priority, so a "+
	"child with no priority of its own under a P0 issue is listed under 0, and none listing the issues that resolve "+
	"none; advances=, repeatable, a priority id, none for the work that advances no "+
	"live priority or any for the work that advances one, own or inherited, several a union; own=true keeps, of the "+
	"issues the advances values answer, those whose own row names a priority a value matches and no issue above them "+
	"carries it, so a child that only inherits a priority or restates one an issue above it carries is left out and "+
	"none keeps nothing, and without an advances value it filters nothing (advances=any&own=true over backlog and "+
	"icebox is the second fault of GET /api/v2/priorities); open=true the open "+
	"issues; updated_from and updated_to window updated_at, and closed_from and closed_to closed_at, RFC3339, each "+
	"from inclusive and to exclusive, so an open issue matches no closed window (a closed_to at or before closed_from "+
	"is 400 INVALID_CLOSED_WINDOW, an updated_to at or before updated_from 400 INVALID_QUERY); route_status=live, "+
	"holder_unresponsive, no_holder or unknown keeps the open issues whose route stands so (503 ENVOY_UNAVAILABLE or "+
	"ENVOY_REFILLING where the listener cannot judge a route); pinned=true the issues the caller pinned, which needs "+
	"the person scope; q is a case-insensitive literal substring of the issue key or title (up to 200 characters); "+
	"roots=true keeps the rows that read as roots to their reader: no parent, or one the reader may not see; "+
	"open_asks=true keeps open issues with an open ask; unread=true compares "+
	"the issue's last sequence with the caller's read mark and needs the person scope; claim=takeable keeps "+
	"issues whose claims are empty or can be taken from their current session, with the same listener refusals; "+
	"claim=unclaimed keeps only issues with no claim and needs no listener. "+
	"moved=true adds moved_at and moved_by to each issue standing in backlog or icebox, when it was "+
	"moved there and by whom. sort=status (the default) lists issues in lifecycle order of their status, then by rank, "+
	"creation time and key; sort=rank lists them in the one board order across every project: rank in byte order, "+
	"then creation time, then key in byte order; sort=created lists them by creation time, then key in byte order; "+
	"sort=closed_at lists them by closed_at, the oldest close first, then key in byte order. A - before the name reverses "+
	"every term of its order, but an open issue, which has no close, comes after every closed one in sort=closed_at and "+
	"sort=-closed_at alike. created is fixed: an issue that matches the filters, and that "+
	"the reader may see, from the first page to the last comes exactly once. status, rank and closed_at are moving: an issue whose "+
	"status, rank, close or place in the board order changes during the read can come twice or not at all. "+
	"Each is one row: its own fields (%s), last_event_id (the id of the issue's newest event, null with none), "+
	"its route's reach (route_status, route_holder, "+
	"route_status_reason), closed_at, null while it is open, open_asks, how many open asks it has, and progress "+
	"{tasks, children}, tasks and children each null when it has none. To its reader a row's parent is null where "+
	"the reader may not see it, so the row reads as a root; its route reads no_holder where the reader may not see "+
	"the session that it reaches, which route_status= reads alike; of such a session that holds its claim, last_seen "+
	"is null, holder_state is gone and takeable_at is now if the claim can be taken now, and else holder_state is "+
	"unknown; blocked_by and needs list only the blockers the reader may "+
	"see; progress counts only the children it may see; resolved_priority is the priority the row resolves to "+
	"whatever project the issue it comes from, or any issue between, is in, which priority= reads alike, and "+
	"priority_from is null where the reader may not see the project of the issue it names; and advances lists no "+
	"entry inherited from, or through, an issue the reader may not see, which advances= and own= read alike (none "+
	"answers a row whose every entry is dropped so, and own=true counts a priority as carried from above only where "+
	"the reader may see the issue that states it and each issue between), while what a row takes from the issues "+
	"the reader may see below the first one it may not stays. To a limited member advances is empty and "+
	"advances_revision 0 on every row, so advances=none keeps every issue and any other advances value none. "+
	"include=steps adds steps and step_count to "+
	"each row: steps holds the issue's runs as GET /api/v2/issues/{key}/steps?limit=%d answers them, the first "+
	"%d in that route's order, [] for an issue no step ran on, and step_count counts every run of the issue, as "+
	"that route's total does. Where step_count is more than steps holds, read the rest from that route a page "+
	"of %d at a time: offset=%d&limit=%d, then offset=%d&limit=%d, and so on until step_count runs are read (a "+
	"page read without limit holds %d). The runs of the page's issues are read together. include=steps beside "+
	"changed_after is 400 INVALID_QUERY: a step write appends no event of its issue, so it does not move the "+
	"issue's last_event_id, and a changed_after poll would miss an issue whose steps alone changed; "+
	"GET /api/v2/issues/{key}/steps reads an issue's steps. "+
	"include=plan_facts adds plan_facts to each row, the facts of the issue's plans and runs: plans, ratings, "+
	"started_at, ended_at, attempts, failures, experiment, variant, set_model_steps and fixes, each as "+
	"GET /api/v2/projects/{key}/plans answers it of a done issue. The first of plans is the newest. An issue that is "+
	"not done has what its runs hold so far, and one that Legion never ran has no plan, no rating, null times and "+
	"counts of 0. No count holds a run that was recorded by an agent of a project the reader may not see. The facts "+
	"of the page's issues are read together. With Dispatch-Trees: 1, text_tree and role_prompt_tree stand beside a "+
	"plan task's text and role_prompt. include=plan_facts beside changed_after is 400 INVALID_QUERY, as "+
	"include=steps is: a plan write and a step write append no event of their issue. "+
	"check_in=<session id> keeps the issues whose check-in that is not removed names that session, paused "+
	"check-ins and those of closed issues too, with the other filters; a value that is no session id Envoy "+
	"routes is 400 INVALID_INPUT, and check_in beside changed_after is 400 INVALID_QUERY: when an issue's check-in goes to "+
	"another session, the issue leaves the filter and such a list never says so, and a reminder moves "+
	"next_due_at without an event of the issue. The filter is read before the page, so a row can have check_in "+
	"null, or one that names another session, by the time the page is read: skip such a row. include=check_in "+
	"adds to each row "+CheckInMemberText+"; the check-ins of a page are read together, in the page's snapshot. "+
	"Beside changed_after, include=check_in lists an issue again only for an event of the issue, and a reminder "+
	"appends none, so next_due_at and mark can be old there. "+
	"include=billing_owner_email adds the assignee's email or the project default for an unassigned issue. "+
	"The billing owner is null for private issues or when there is no assignee or default.",
	refs.IssueDepthCap, contracts.MaxIssuePageLimit, contracts.MaxIssuePageLimit, changedAfterExamined,
	issuekit.IssuePriorityFields, routing.MaxListLimit, routing.MaxListLimit, routing.MaxListLimit, routing.MaxListLimit, routing.MaxListLimit, 2*routing.MaxListLimit,
	routing.MaxListLimit, routing.DefaultListLimit)

const IssueListTotalText = " total counting every readable issue the filters match (null under changed_after); limit=0 counts them " +
	"and lists none, and is refused with changed_after and on a continued list."

const IssueListContinuationText = " next is the address of the next page, to be sent as it stands, and null on the last page. " +
	"Its page_token holds the place of the page's last issue, and the page after it starts behind that place: " +
	"it takes another limit, and no offset (400 PAGE_TOKEN_OFFSET), and with other filters, another sort or another " +
	"include it is 400 PAGE_TOKEN_FILTERS. The server keeps nothing for it, and it does not expire. " +
	"A continued list is read otherwise, and next then names the address that its Link header names. " +
	"continuation=true on a first page keeps the keys of the whole filtered list in its order for 15 minutes and " +
	`answers Link: <...>; rel="next" where rows stay after the page; a first page without it, or one that holds ` +
	`the whole list, keeps nothing and sends no rel="next". Each later page sent with the link's page_token reads ` +
	"the next part of that kept list, each issue, with the members include= names, as it stands now, and answers " +
	`Link: <...>; rel="next" while rows stay after it; a later page may send another limit. ` +
	`Follow the rel="next" link as it is and read no part of page_token. ` +
	"An offset beside continuation=true or page_token, whatever its value, is 400 PAGE_TOKEN_OFFSET; a page_token " +
	"that does not decode, names no continuation, names another route or project path, or names a place outside " +
	"its list is 400 PAGE_TOKEN_INVALID; a token another filter set, moved or include made is 400 PAGE_TOKEN_FILTERS; " +
	"a token another caller made is 400 PAGE_TOKEN_CALLER; and a token whose list expired 15 minutes after its " +
	"first page, was first read with access to a project the caller may not read now, or holds an issue the caller " +
	"may no longer read is 410 PAGE_TOKEN_EXPIRED, after which the reader starts again from the first page. " +
	"While a changed_after read has changed_complete false, its answer carries " +
	`Link: <...>; rel="next" with changed_after set to changed_through; continuation=true or page_token beside ` +
	"changed_after is 400 INVALID_QUERY. A continued list keeps the order its first page's sort names; a later " +
	"page that sends another sort is 400 PAGE_TOKEN_FILTERS."

var ParentStatusConflictRefusal = apicode.Refusal{Condition: apicode.ParentStatusRuleBroken, Code: apicode.ParentStatusConflict}

var (
	V2IssueList  = routing.ListBounds{Default: contracts.DefaultIssuePageLimit, Max: contracts.MaxIssuePageLimit, Counts: true}
	V2IssueTimes = []string{"updated_at", "closed_at"}
)

type issueContinuationV2 struct {
	Continuation bool    `query:"continuation"`
	PageToken    *string `query:"page_token"`
}

type IssueFiltersV2 struct {
	core.PageQuery `dispatch:"private"`
	issueContinuationV2
	issuelist.BoardFilters
	Sort         routing.QuerySort `query:"sort" enum:"status,rank,created,closed_at" default:"status"`
	Status       []string          `query:"status"`
	Parent       string            `query:"parent"`
	Label        []string          `query:"label"`
	Priority     []string          `query:"priority"`
	Advances     []string          `query:"advances"`
	Own          bool              `query:"own"`
	RouteStatus  string            `query:"route_status" enum:"live,holder_unresponsive,no_holder,unknown"`
	Open         bool              `query:"open"`
	Moved        bool              `query:"moved"`
	Pinned       bool              `query:"pinned"`
	UpdatedFrom  *time.Time        `query:"updated_from"`
	UpdatedTo    *time.Time        `query:"updated_to"`
	ClosedFrom   *time.Time        `query:"closed_from"`
	ClosedTo     *time.Time        `query:"closed_to"`
	Ancestor     *string           `query:"ancestor"`
	Key          []string          `query:"key"`
	ChangedAfter *int64            `query:"changed_after" min:"0"`
	CheckIn      *string           `query:"check_in"`
	Include      []string          `query:"include,comma" enum:"billing_owner_email,steps,plan_facts,check_in" renders:"steps"`
}

func (s *Server) issueListLoginV2(w http.ResponseWriter, r *http.Request, filters IssueFiltersV2) (login string, ok bool) {
	if !filters.Pinned && !filters.Unread {
		return "", true
	}
	actor, ok := s.ActingPersonWithCredential(w, r)
	return actor.ID, ok
}

func (s *Server) AnswerIssueListV2(w http.ResponseWriter, r *http.Request, viewer model.Viewer, projects []string, ref *string, filters IssueFiltersV2, owner string) {
	var window keyset.Page
	if page := core.V2Page(r); page != nil {
		window = *page
	} else if filters.PageToken != nil {
		if _, ok := s.issueListLoginV2(w, r, filters); !ok {
			return
		}
		if advances, noAdvances, anyAdvances, err := ParseAdvancesFilter(filters.Advances); err == nil {
			accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
		}
		s.answerLaterIssueListV2(w, r, viewer, filters, owner)
		return
	}
	include := issueListIncludesOf(filters.Include)
	var refKeys []string
	if ref != nil && !include.inSnapshot() {
		named, err := s.IssueRefKeys(r.Context(), *ref)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		refKeys, ref = named, nil
	} else if ref != nil {
		if err := validateIssueRef(*ref); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	q, fits := filters.Text()
	if !fits {
		core.WriteError(w, r, apicode.InvalidQuery, "q must be at most 200 characters")
		return
	}
	login, ok := s.issueListLoginV2(w, r, filters)
	if !ok {
		return
	}
	if err := checkV2KeyBound(filters.Key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if filters.ChangedAfter != nil && filters.Offset != 0 {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after reads a cursor page, which takes no offset: read the next page from the page's changed_through")
		return
	}
	order := v2OrderOf(filters.Sort)
	if filters.ChangedAfter != nil && order != v2OrderStatus {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after reads its page in the order of last_event_id, which takes no other sort")
		return
	}
	if filters.ChangedAfter != nil && include.steps {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after tracks issue events; step writes do not move it, so include=steps cannot be polled with changed_after; read GET /api/v2/issues/{key}/steps")
		return
	}
	if filters.ChangedAfter != nil && include.planFacts {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after tracks issue events; plan writes and step writes do not move it, so include=plan_facts cannot be polled with changed_after; name the issues with key= and no changed_after to read their plan facts again")
		return
	}
	if err := checkInFilterRefusal(filters); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	apiform.WarnLoneCR(r.Context(), "label", filters.Label...)
	labels, err := issuekit.NormalizeLabels(filters.Label, LabelFilterLimit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for index, label := range labels {
		labels[index] = issuekit.LabelKey(label)
	}
	labelsFrom, labelsTo := LabelFoldMap(labels)
	if filters.UpdatedFrom != nil && filters.UpdatedTo != nil && !filters.UpdatedFrom.Before(*filters.UpdatedTo) {
		core.WriteError(w, r, apicode.InvalidQuery, "updated_from must be before updated_to")
		return
	}
	if filters.ClosedFrom != nil && filters.ClosedTo != nil && !filters.ClosedFrom.Before(*filters.ClosedTo) {
		core.WriteError(w, r, apicode.InvalidClosedWindow, "closed_from must be before closed_to")
		return
	}
	priorities, unsetPriority, err := ParsePriorityFilter(filters.Priority)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	advances, noAdvances, anyAdvances, err := ParseAdvancesFilter(filters.Advances)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
	if !viewer.Open {
		advances, noAdvances, anyAdvances = AdvancesFilterWithoutPriorities(advances, noAdvances, anyAdvances, filters.Own), false, false
	}
	routeStatus := filters.RouteStatus
	takeable := filters.Claim == "takeable"
	unclaimed := filters.Claim == "unclaimed"
	var claimRoster *core.RouteRoster
	var blockingClaimHolders []string
	if takeable {
		roster, ok := s.boardClaimRoster(w, r)
		if !ok {
			return
		}
		claimRoster = &roster
		blockingClaimHolders = roster.BlockingClaimHolders(time.Now())
	}
	var unreadLogin *string
	if filters.Unread {
		unreadLogin = &login
	}
	board := q != "" || filters.OpenAsks || filters.Unread || filters.Roots || takeable || unclaimed
	open := filters.Open || routeStatus != ""
	statuses := ParseStatusFilter(filters.Status)
	parent := strings.TrimSpace(filters.Parent)
	viewerArg := access.VisibilityArgument(viewer)

	var filterSet v2IssueFilterSet
	anchor := ""
	if filters.Ancestor != nil {
		filterSet.Ancestor = true
		anchor = strings.TrimSpace(*filters.Ancestor)
	}
	var keySet []string
	switch {
	case filters.Key != nil && refKeys != nil:
		filterSet.Key = true
		keySet = intersectKeySlices(dedupeTrimmedKeys(filters.Key), refKeys)
	case filters.Key != nil:
		filterSet.Key = true
		keySet = append([]string{}, dedupeTrimmedKeys(filters.Key)...)
	case refKeys != nil:
		filterSet.Key = true
		keySet = refKeys
	case ref != nil:
		filterSet.Key = true
	}
	if filters.CheckIn != nil {
		checkIns, err := CheckInSessionKeys(r.Context(), s.Deps.Store.Pool, *filters.CheckIn)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		filterSet.Key = true
		if keySet != nil {
			checkIns = append([]string{}, intersectKeySlices(keySet, checkIns)...)
		}
		keySet = checkIns
	}
	filterSet.ChangedAfter = filters.ChangedAfter != nil
	if !include.inSnapshot() && filterSet.Key && len(keySet) == 0 && !filterSet.ChangedAfter {
		routing.WriteJSON(w, http.StatusOK, newIssueListPageV2(nil, 0, filters.PageQuery, nil))
		return
	}
	shared := func() []any {
		return []any{
			projects, statuses, parent,
			store.MicrosecondCeiling(filters.UpdatedFrom), labels, open,
			priorities, unsetPriority,
			store.MicrosecondCeiling(filters.ClosedFrom), store.MicrosecondCeiling(filters.ClosedTo),
			advances, noAdvances, anyAdvances,
			filters.Moved, filters.Own, labelsFrom, labelsTo,
			store.MicrosecondCeiling(filters.UpdatedTo),
			viewerArg,
		}
	}
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		s.answerIssueListV2AtCut(w, r, cut, order, shared(), keySet, filters.PageQuery, window)
		return
	}
	noProjectSeen := false
	if filterSet.ChangedAfter && len(projects) > 0 && !viewer.All {
		projects = slices.DeleteFunc(projects, func(project string) bool { return !slices.Contains(viewer.Sees, project) })
		noProjectSeen = len(projects) == 0
	}
	if filters.Continuation {
		if noAdvances && anyAdvances && !filters.Own {
			advances, noAdvances, anyAdvances = []string{}, false, false
		}
		if unsetPriority && namesEveryPriorityLevel(priorities) {
			priorities, unsetPriority = []int16{}, false
		}
	}
	common := append(shared(), q, filters.OpenAsks, unreadLogin, filters.Roots, blockingClaimHolders, unclaimed)
	namesAdvances := len(advances) > 0 || noAdvances || anyAdvances
	namesPriority := len(priorities) > 0 || unsetPriority
	boardIndex := board && !filters.OpenAsks && !order.ofColumns()
	index := (!board || boardIndex) && !filters.Pinned && !open && parent == "" && len(labels) == 0 && !namesPriority && !namesAdvances &&
		filters.UpdatedFrom == nil && filters.UpdatedTo == nil && filters.ClosedFrom == nil && filters.ClosedTo == nil
	plainPage := !filters.Pinned && routeStatus == ""
	read := v2IssueListRead{
		filters: filterSet, order: order, common: common,
		anchor: anchor, keys: keySet, ref: ref, projects: projects, statuses: statuses, viewer: viewerArg,
		moved: filters.Moved, pinned: filters.Pinned, login: login,
		routeStatus: routeStatus, page: filters.PageQuery, noProjectSeen: noProjectSeen,
		known: claimRoster, include: include, window: window,
	}
	switch {
	case filterSet.ChangedAfter:
		s.answerChangedAfterIssueListV2(w, r, read, *filters.ChangedAfter)
		return
	case filters.Continuation:
		read.continued = v2IssueListTextKey{filters: filterSet, order: order, pinned: filters.Pinned, routes: routeStatus != "", continued: true}
		if filterSet.hasFilter() {
			read.continued.terms = v2IssueFilterTerms{Priority: namesPriority, Advances: namesAdvances}
		} else {
			read.continued.filters.ProjectScan = len(projects) == 1
			read.continued.index = index && !board
			read.continued.stored = namesPriority || namesAdvances
			read.continued.drops = namesPriority && s.prioritySideDrops(r.Context(), priorities, unsetPriority)
		}
		s.answerContinuedIssueListV2(w, r, read, newIssueContinuationRow(r, owner, viewer.Sees))
		return
	case filterSet.hasFilter():
		s.answerFilteredIssueListV2(w, r, read)
		return
	}
	stored := plainPage && (namesAdvances || namesPriority)
	drops := stored && namesPriority && s.prioritySideDrops(r.Context(), priorities, unsetPriority)
	if !include.inSnapshot() && len(projects) == 0 && !viewer.All && len(viewer.Sees) == 1 {
		projects = slices.Clone(viewer.Sees)
		common[0] = projects
	}
	walkCounted := index && (q != "" || filters.Roots)
	counted := plainPage && parent == "" && (walkCounted || !index && q == "") && (stored || !namesPriority && !namesAdvances) && order == v2OrderStatus
	plain := v2PlainRead{
		texts: v2IssueListTextKey{
			filters: v2IssueFilterSet{ProjectScan: len(projects) == 1}, order: order, pinned: filters.Pinned, index: index, board: index && board,
			stored: stored, drops: drops, counted: counted, everyProject: order.ofColumns() && !filters.Pinned && len(projects) == 0,
		},
		common: common, projects: projects, statuses: statuses, viewer: viewerArg,
		login: login, moved: filters.Moved, routeStatus: routeStatus, page: filters.PageQuery, window: read.window,
		listed: claimRoster, include: include,
	}
	if plain.texts.board {
		plain.board = []any{filters.Roots, blockingClaimHolders, unclaimed, unreadLogin, q}
	}
	if !filters.Pinned && routeStatus != "" {
		var roster core.RouteRoster
		var rosterErr error
		if claimRoster != nil {
			roster = *claimRoster
		} else {
			roster, rosterErr = s.ReadListingRoster(r.Context(), routeStatus)
		}
		plain.fetched, plain.fetchErr = &roster, rosterErr
		if ListingRosterJudges(roster, rosterErr, routeStatus) {
			argument, err := RouteStatusArgumentOf(roster, routeStatus)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			plain.texts.routed, plain.listed, plain.roster = true, &roster, argument
			if order.ofColumns() {
				plain.routeStatus = ""
			}
		}
	}
	s.answerPlainIssueListV2(w, r, plain)
}

var (
	GraphMovedRefusal = apicode.Refusal{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict}
)
