package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) EventSeesUnknownReplySource(ctx context.Context, viewer model.Viewer) func() bool {
	return sync.OnceValue(func() bool {
		misses, err := MissesProject(asof.WithoutCut(ctx), s.Deps.Store.Pool, viewer)
		return err == nil && !misses
	})
}

func (s *Server) projectEventPage(ctx context.Context, events []model.Event, viewer, planViewer model.Viewer) error {
	if access.SeesEveryRow(viewer) && access.SeesEveryRow(planViewer) {
		return nil
	}
	rules, err := ReadReceiptRules(ctx, s.Database(), events, viewer)
	if err != nil {
		return err
	}
	var cuts []EventCut
	var plans []recordedPlan
	for i := range events {
		event, reader := &events[i], viewer
		isPlan := event.Type == model.PlanRecordedEventType
		if isPlan {
			reader = planViewer
		}
		if access.SeesEveryRow(reader) {
			continue
		}
		sees := func(project string) bool { return slices.Contains(reader.Sees, project) }
		hideWorkflowEventActor(event, reader)
		switch {
		case !rules.ReadsReceipt(reader, *event):
			withhold(event)
		case isPlan:
			plan, err := decodeRecordedPlan(event)
			if err != nil {
				return err
			}
			plans = append(plans, plan)
		case contracts.IsDispatchChildEvent(event.Type):
			withheld, err := withholdHiddenChild(event, sees)
			if err != nil {
				return err
			}
			if !withheld {
				projectChildEventParent(event, reader)
			}
		default:
			cut, cuttable, err := EventCutOf(event)
			if err != nil {
				return err
			}
			if cuttable {
				cuts = append(cuts, cut)
			}
		}
	}
	if err := s.cutEventPayloads(ctx, viewer, cuts); err != nil {
		return err
	}
	_, err = s.projectRecordedPlans(ctx, plans, planViewer)
	return err
}

func (s *Server) ProjectEventRelationships(ctx context.Context, event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool,
	names EventNames,
) (bool, error) {
	actorHidden := hideWorkflowEventActor(event, viewer)
	if event.Type == model.PlanRecordedEventType {
		payloadChanged, err := s.projectRecordedPlan(ctx, event, viewer)
		return actorHidden || payloadChanged, err
	}
	if contracts.IsDispatchChildEvent(event.Type) {
		return projectChildEventParent(event, viewer), nil
	}
	cut, cuttable, err := EventCutOf(event)
	if err != nil || !cuttable {
		return actorHidden, err
	}
	if err := cut.apply(viewer, seesUnknownReplySource, names); err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	shown, _ := event.Payload.(json.RawMessage)
	return actorHidden || !bytes.Equal(shown, cut.stored), nil
}

func dropIssueEligibility(events []model.Event) error {
	for index := range events {
		event := &events[index]
		if !contracts.IsDispatchIssueEvent(event.Type) || event.Type == model.IssueEligibilityChangedEventType {
			continue
		}
		payload, ok := event.Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("event %d has no JSON payload to project", event.ID)
		}
		kept, err := withoutIssueEligibility(payload)
		if err != nil {
			return fmt.Errorf("project event %d: %w", event.ID, err)
		}
		event.Payload = json.RawMessage(kept)
	}
	return nil
}

func (s *Server) projectRecordedPlan(ctx context.Context, event *model.Event, viewer model.Viewer) (bool, error) {
	plan, err := decodeRecordedPlan(event)
	if err != nil {
		return false, err
	}
	return s.projectRecordedPlans(ctx, []recordedPlan{plan}, viewer)
}

func (s *Server) projectRecordedPlans(ctx context.Context, plans []recordedPlan, viewer model.Viewer) (bool, error) {
	var tasks []*workflowstore.PlanTask
	for _, plan := range plans {
		tasks = append(tasks, plan.references()...)
	}
	changed, err := RedactVisiblePlanReferences(WithHeldViewer(asof.WithoutCut(ctx), viewer), s.Deps.Store.Pool, tasks)
	if err != nil || !changed {
		return false, err
	}
	for _, plan := range plans {
		projected, err := plan.projected()
		if err != nil {
			return false, err
		}
		plan.event.Payload = projected
	}
	return true, nil
}

type recordedPlan struct {
	event *model.Event
	storedPlan
}

func decodeRecordedPlan(event *model.Event) (recordedPlan, error) {
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return recordedPlan{}, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	plan, err := decodeStoredPlan(payload)
	if err != nil {
		return recordedPlan{}, &UndecodablePlanError{eventID: event.ID, err: err}
	}
	return recordedPlan{event: event, storedPlan: plan}, nil
}

// UndecodablePlanError is a stored plan.recorded that no read can decode, unlike a read that failed and may
// succeed later.
type UndecodablePlanError struct {
	eventID int64
	err     error
}

func (e *UndecodablePlanError) Error() string {
	return fmt.Sprintf("decode plan event %d: %v", e.eventID, e.err)
}

func (e *UndecodablePlanError) Unwrap() error { return e.err }

// storedPlan is a plan as an event or a kept answer holds it: projected leaves every member that it doesn't cut as it
// was stored.
type storedPlan struct {
	payload             json.RawMessage
	record              map[string]json.RawMessage
	tasks               []json.RawMessage
	before, definitions []workflowstore.PlanTask
}

func decodeStoredPlan(payload json.RawMessage) (storedPlan, error) {
	plan := storedPlan{payload: payload}
	if err := json.Unmarshal(payload, &plan.record); err != nil {
		return storedPlan{}, err
	}
	if plan.record["tasks"] == nil {
		return plan, nil
	}
	if err := json.Unmarshal(plan.record["tasks"], &plan.tasks); err != nil {
		return storedPlan{}, fmt.Errorf("its tasks: %w", err)
	}
	plan.definitions = make([]workflowstore.PlanTask, len(plan.tasks))
	for i, raw := range plan.tasks {
		if err := json.Unmarshal(raw, &plan.definitions[i]); err != nil {
			return storedPlan{}, fmt.Errorf("one of its tasks: %w", err)
		}
	}
	plan.before = slices.Clone(plan.definitions)
	return plan, nil
}

func (plan storedPlan) references() []*workflowstore.PlanTask {
	tasks := make([]*workflowstore.PlanTask, len(plan.definitions))
	for i := range plan.definitions {
		tasks[i] = &plan.definitions[i]
	}
	return tasks
}

func (plan storedPlan) projected() (json.RawMessage, error) {
	changed := false
	for i, task := range plan.definitions {
		prior := plan.before[i]
		changedNeeds := task.Needs != nil && len(*task.Needs) != len(*prior.Needs)
		changedChild := prior.ChildIssue != task.ChildIssue
		changedQualified := len(prior.QualifiedNeeds) != len(task.QualifiedNeeds)
		changedInputs := len(prior.DependencyInputs) != len(task.DependencyInputs)
		if !changedNeeds && !changedChild && !changedQualified && !changedInputs {
			continue
		}
		changed = true
		var fields map[string]json.RawMessage
		err := json.Unmarshal(plan.tasks[i], &fields)
		if err != nil {
			return nil, err
		}
		if changedNeeds {
			if fields["needs"], err = contracts.RetainDispatchPlanList(fields["needs"], *task.Needs); err != nil {
				return nil, err
			}
		}
		if changedChild {
			delete(fields, "child_issue")
		}
		if changedQualified {
			if err := retainPlanEventList(fields, "qualified_needs", task.QualifiedNeeds); err != nil {
				return nil, err
			}
		}
		if changedInputs {
			if err := retainPlanEventList(fields, "dependency_inputs", task.DependencyInputs); err != nil {
				return nil, err
			}
		}
		if plan.tasks[i], err = contracts.EncodeInStoredOrder(plan.tasks[i], fields); err != nil {
			return nil, err
		}
	}
	if !changed {
		return plan.payload, nil
	}
	var err error
	if plan.record["tasks"], err = json.Marshal(plan.tasks); err != nil {
		return nil, err
	}
	return contracts.EncodeInStoredOrder(plan.payload, plan.record)
}

func retainPlanEventList[T comparable](fields map[string]json.RawMessage, key string, kept []T) error {
	if len(kept) == 0 {
		delete(fields, key)
		return nil
	}
	retained, err := contracts.RetainDispatchPlanList(fields[key], kept)
	if err != nil {
		return err
	}
	fields[key] = retained
	return nil
}

func hideWorkflowEventActor(event *model.Event, viewer model.Viewer) bool {
	if !EventActorHidden(event.Type, event.Actor, event.Project, viewer) {
		return false
	}
	event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	return true
}

// EventActorHidden is whether an event feed shows viewer, who does not see every row, the actor of an event of kind in the
// project source as Dispatch itself.
func EventActorHidden(kind string, actor model.Actor, source string, viewer model.Viewer) bool {
	return contracts.DispatchWorkflowActorScoped(kind) && HidesDispatchActor(actor, source, func(project string) bool {
		return slices.Contains(viewer.Sees, project)
	})
}

func HidesDispatchActor(actor model.Actor, source string, sees func(string) bool) bool {
	return workflowActorOf(&actor).HiddenFrom(source, sees)
}

func workflowActorOf(actor *model.Actor) contracts.DispatchWorkflowActor {
	named := contracts.DispatchWorkflowActor{Kind: actor.Kind, ID: actor.ID}
	if actor.Project != nil {
		named.Project = *actor.Project
	}
	if actor.Act != nil {
		named.ActingSession = actor.Act.Session
	}
	return named
}

// RunSeen answers by the maker of a historical run whether the caller of ctx sees it, by the rule of the issue lists: one
// that an agent of a private project recorded is hidden from a caller who does not see that project.
func RunSeen(ctx context.Context) func(maker model.Actor) bool {
	hides, sees := ViewerHidesRows(ctx), ReferenceSeen(ctx)
	return func(maker model.Actor) bool { return !hides || !HidesDispatchActor(maker, "", sees) }
}

// VisibleActor is actor as the request's caller may see it in a row of the project source: an agent of a
// private project that the caller does not see is shown as Dispatch itself.
func VisibleActor(ctx context.Context, source string, actor model.Actor) model.Actor {
	if ViewerHidesRows(ctx) && HidesDispatchActor(actor, source, ReferenceSeen(ctx)) {
		return model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	}
	return actor
}

func VisibleVersionAuthors(ctx context.Context, source string, authors []model.Actor) []model.Actor {
	if !ViewerHidesRows(ctx) {
		return authors
	}
	sees := ReferenceSeen(ctx)
	hidden := func(actor model.Actor) bool { return HidesDispatchActor(actor, source, sees) }
	if !slices.ContainsFunc(authors, hidden) {
		return authors
	}
	// The decoder shares author backing arrays between versions.
	return slices.DeleteFunc(slices.Clone(authors), hidden)
}

func VisibleArtifactVersion(ctx context.Context, project string, version model.Version) model.Version {
	version.Authors = VisibleVersionAuthors(ctx, project, version.Authors)
	return version
}

func VisibleArtifactAttribution(ctx context.Context, artifact model.Artifact) model.Artifact {
	if !ViewerHidesRows(ctx) {
		return artifact
	}
	artifact.CreatedBy = VisibleActor(ctx, artifact.Project, artifact.CreatedBy)
	if artifact.DeletedBy != nil {
		if deletedBy := VisibleActor(ctx, artifact.Project, *artifact.DeletedBy); deletedBy != *artifact.DeletedBy {
			artifact.DeletedBy = &deletedBy
		}
	}
	artifact.Approval = visibleArtifactApproval(ctx, artifact.Project, artifact.Approval)
	var copied bool
	for i, version := range artifact.Versions {
		visible := VisibleArtifactVersion(ctx, artifact.Project, version)
		if len(visible.Authors) == len(version.Authors) {
			continue
		}
		if !copied {
			artifact.Versions = slices.Clone(artifact.Versions)
			copied = true
		}
		artifact.Versions[i] = visible
	}
	return artifact
}

func visibleArtifactApproval(ctx context.Context, source string, stored *model.ArtifactApproval) *model.ArtifactApproval {
	if stored == nil || !ViewerHidesRows(ctx) {
		return stored
	}
	approval := *stored
	changed := false
	if approval.By != nil {
		if by := VisibleActor(ctx, source, *approval.By); by != *approval.By {
			approval.By = &by
			changed = true
		}
	}
	if approval.RequestedBy != nil {
		if by := VisibleActor(ctx, source, *approval.RequestedBy); by != *approval.RequestedBy {
			approval.RequestedBy = &by
			changed = true
		}
	}
	if !changed {
		return stored
	}
	return &approval
}

// WithheldEventActor is the actor of every row that stands for an event its reader may not see.
var WithheldEventActor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}

func withholdHiddenChild(event *model.Event, sees func(project string) bool) (bool, error) {
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	var child struct {
		Key string `json:"child_key"`
	}
	if err := json.Unmarshal(payload, &child); err != nil {
		return false, fmt.Errorf("decode the child of event %d: %w", event.ID, err)
	}
	if project, named := contracts.IssueProject(child.Key); named && sees(project) {
		return false, nil
	}
	withhold(event)
	return true, nil
}

func withhold(event *model.Event) {
	*event = model.Event{
		ID: event.ID, IssueKey: event.IssueKey, Project: event.Project, Seq: event.Seq, Type: contracts.DispatchWithheldEvent,
		Actor: WithheldEventActor, CreatedAt: event.CreatedAt, Payload: json.RawMessage(`{}`),
	}
}

// AttemptRules is what decides how much a reader reads of the attempts to deliver posts: what the agents that they were for are to the
// reader, which of the attempts are at a message (access.SentAsMessageSQL), and whom a post was for whose event does not tell. The
// zero value knows no agent, and takes each attempt for one at a message.
type AttemptRules struct {
	Agents     access.AddressedAgents
	messages   map[access.PostRecipient]bool
	recipients map[string]string
}

// ReadAttemptRules reads the rules for viewer of the attempts to reach agents with posts.
func ReadAttemptRules(ctx context.Context, q Queryer, agents, posts []string, viewer model.Viewer) (rules AttemptRules, err error) {
	ctx = asof.WithoutCut(ctx)
	if rules.Agents, err = access.ReadAddressedAgents(ctx, q, agents, viewer); err != nil || viewer.Open || viewer.All || len(agents) == 0 {
		return rules, err
	}
	rules.messages, err = access.ReadSentAsMessage(ctx, q, posts)
	return rules, err
}

// ReadReceiptRules is ReadAttemptRules for the attempts of which events tell what became. An old event of a message does not tell whom
// the message was for. Its post does.
func ReadReceiptRules(ctx context.Context, q Queryer, events []model.Event, viewer model.Viewer) (AttemptRules, error) {
	var told []receipt
	var untold []string
	for _, event := range events {
		if !contracts.IsDispatchReceiptEvent(event.Type) {
			continue
		}
		receipt, err := receiptOf(event)
		if err != nil {
			continue
		}
		told = append(told, receipt)
		if _, err := uuid.Parse(receipt.post()); err == nil && receipt.Target == "" {
			untold = append(untold, receipt.post())
		}
	}
	recipients := map[string]string{}
	if len(untold) > 0 && !viewer.Open && !viewer.All {
		var err error
		if recipients, err = MessageMentions(asof.WithoutCut(ctx), q, untold); err != nil {
			return AttemptRules{}, err
		}
	}
	var agents, posts []string
	for _, receipt := range told {
		if agent, direct := strings.CutPrefix(cmp.Or(receipt.Target, recipients[receipt.post()]), "session:"); direct {
			agents, posts = append(agents, agent), append(posts, receipt.post())
		}
	}
	rules, err := ReadAttemptRules(ctx, q, agents, posts, viewer)
	rules.recipients = recipients
	return rules, err
}

func (rules AttemptRules) isMessage(eventType, post, target string) bool {
	return rules.messages == nil || strings.HasPrefix(eventType, "message.") || rules.messages[access.PostRecipient{Post: post, Target: target}]
}

// ReadsReceipt says that viewer may read event where it tells what became of an attempt (access.ReadsDelivery, or for a message
// access.ReadsMessageDelivery). It is true of every other event.
func (rules AttemptRules) ReadsReceipt(viewer model.Viewer, event model.Event) bool {
	if !contracts.IsDispatchReceiptEvent(event.Type) {
		return true
	}
	told, err := receiptOf(event)
	if err != nil {
		return false
	}
	target := cmp.Or(told.Target, rules.recipients[told.post()])
	if target == "" || rules.isMessage(event.Type, told.post(), target) {
		return access.ReadsMessageDelivery(viewer, target, Deref(told.Session), told.State, rules.Agents)
	}
	return access.ReadsDelivery(viewer, target, Deref(told.Session))
}

type receipt struct {
	Comment string  `json:"comment_id"`
	Message string  `json:"message_id"`
	Target  string  `json:"target"`
	Session *string `json:"session_id"`
	State   string  `json:"state"`
}

func (told receipt) post() string { return cmp.Or(told.Comment, told.Message) }

func receiptOf(event model.Event) (told receipt, err error) {
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		return told, err
	}
	return told, json.Unmarshal(payload, &told)
}

func projectChildEventParent(event *model.Event, viewer model.Viewer) bool {
	project := event.Project
	if project == "" {
		if event.IssueKey == nil {
			return false
		}
		project, _ = contracts.IssueProject(*event.IssueKey)
	}
	if slices.Contains(viewer.Sees, project) {
		return false
	}
	event.IssueKey, event.Project = nil, ""
	return true
}
