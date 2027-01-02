package inbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	markops "github.com/sjawhar/envoy/dispatchops/marks"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type markWrite struct {
	markTarget
	arm    any
	answer asks.NamedAnswer
}

func itemWrites(body markops.MarksPatchV2Input, types []string) ([]markWrite, error) {
	if len(body.Items) > 0 && (body.Filter != nil || body.Set != nil) {
		return nil, core.Errorf(apicode.InvalidInput, "name items, or a filter with set, not both")
	}
	if len(body.Items) > 0 && len(types) > 0 {
		return nil, core.Errorf(apicode.InvalidInput, "type narrows the threads that a set takes: name items, or type with set, not both")
	}
	writes := make([]markWrite, 0, len(body.Items))
	named := map[string]bool{}
	for index, item := range body.Items {
		write, err := markItemWrite(index, item)
		if err != nil {
			return nil, err
		}
		if named[write.kind+"/"+write.id] {
			return nil, core.Errorf(apicode.InvalidInput, "items names the %s mark on %s twice", write.kind, write.sent)
		}
		named[write.kind+"/"+write.id] = true
		writes = append(writes, write)
	}
	return writes, nil
}

func sendsItems(body []byte) bool {
	var sent struct {
		Items json.RawMessage `json:"items"`
	}
	return json.Unmarshal(body, &sent) == nil && sent.Items != nil
}

func markItemWrite(index int, item markops.MarkItemV2) (markWrite, error) {
	arm, known := markops.ItemArms[item.Kind]
	if !known {
		return markWrite{}, core.Errorf(apicode.InvalidInput, "kind must be one of %s", strings.Join(slices.Sorted(maps.Keys(markops.ItemArms)), ", "))
	}
	if item.ID == "" {
		return markWrite{}, core.Errorf(apicode.InvalidInput, "items[%d].id is required: the id of the %s that the mark is on", index, item.Kind)
	}
	value := reflect.New(arm)
	if err := json.Unmarshal(item.Members(), value.Interface()); err != nil {
		return markWrite{}, core.Errorf(apicode.InvalidInput, "the %s mark on %s: %s", item.Kind, item.ID, core.JSONFaultText(err))
	}
	if err := refuseMembersOfOtherKinds(item.Kind, item.ID, item.Members()); err != nil {
		return markWrite{}, err
	}
	return markWrite{
		markTarget: markTarget{kind: item.Kind, id: markTargetID(item.Kind, item.ID), sent: item.ID, listed: true},
		arm:        value.Elem().Interface(),
	}, nil
}

func refuseMembersOfOtherKinds(kind, id string, body json.RawMessage) error {
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(body, &sent); err != nil {
		return core.Errorf(apicode.InvalidJSON, "the %s mark on %s: %s", kind, id, core.JSONFaultText(err))
	}
	for _, member := range slices.Sorted(maps.Keys(markMemberKinds)) {
		kinds := markMemberKinds[member]
		if slices.Contains(kinds, kind) {
			continue
		}
		for name := range sent {
			if strings.EqualFold(name, member) {
				return core.Errorf(apicode.InvalidInput, "the %s mark on %s: %s is a member of %s marks alone", kind, id, member, strings.Join(kinds, " and "))
			}
		}
	}
	return nil
}

type markStep func(ctx context.Context, tx pgx.Tx, held markHeld) (markops.MarkUpdatesV2, []model.Event, error)

type markHeld map[string]string

func markEvents(event *model.Event) (markops.MarkUpdatesV2, []model.Event) {
	if event == nil {
		return markops.MarkUpdatesV2{}, nil
	}
	return markops.MarkUpdatesV2{Updated: 1}, []model.Event{*event}
}

type markDismissals struct {
	dismiss, restore inboxDismissRows
	read             []string
	issues, asks     []string
	answers          []asks.NamedAnswer
	cutoffs          []*string
}

type markPass struct {
	plan inboxDismissPlan
	read inboxReadThreads
}

type markStale struct {
	mark markops.MarkV2
}

func (stale *markStale) Error() string { return (&userStateStale{}).Error() }

func markOfPath(r *http.Request) ([]markWrite, error) {
	kind, id := r.PathValue("kind"), r.PathValue("id")
	return []markWrite{{markTarget: markTarget{kind: kind, id: id, sent: id}, arm: core.V2BodyArm(r)}},
		refuseMembersOfOtherKinds(kind, id, core.V2BodyBytes(r))
}

func (s *Server) marksOfItems(ctx context.Context, in *markops.WriteInput) (context.Context, []markWrite, error) {
	writes, err := itemWrites(in.Body, in.Type)
	if err != nil {
		return ctx, nil, err
	}
	ctx, err = s.markHiddenMarkTargets(ctx, writes)
	return ctx, writes, err
}

func (s *Server) requireMarks(ctx context.Context, writes []markWrite) error {
	if err := s.nameAnswers(ctx, writes); err != nil {
		return err
	}
	events := map[int64]bool{}
	for _, write := range writes {
		if write.kind != "answer" {
			if err := s.requireMarkTarget(ctx, write.markTarget); err != nil {
				return err
			}
			continue
		}
		switch event := write.answer.Event; {
		case event == 0:
			return missingAnswer(write.sent)
		case events[event]:
			return core.Errorf(apicode.InvalidInput, "items names the answer mark on %s twice", write.sent)
		}
		events[write.answer.Event] = true
	}
	return nil
}

func missingAnswer(id string) error {
	return core.Errorf(apicode.AnswerNotFound, "no answer has the id %s", id)
}

func (s *Server) nameAnswers(ctx context.Context, writes []markWrite) error {
	var ids []string
	for _, write := range writes {
		if write.kind == "answer" {
			ids = append(ids, write.id)
		}
	}
	answers, err := s.namedAnswers(ctx, ids)
	if err != nil {
		return err
	}
	for index, write := range writes {
		if event, isEvent := answerEventID(write.id); write.kind == "answer" && isEvent {
			writes[index].answer = answers[event]
		}
	}
	return nil
}

// SeesMarked is whether a repeated mark passes what a first one is asked about each target that it names. If not, it
// answers as a first one does. Both read their targets through requireMarks: a check of the repeat's own would tell a
// hidden target from a missing one wherever the two differ.
func (s *Server) SeesMarked(w http.ResponseWriter, r *http.Request) bool {
	if !core.ViewerHidesRows(r.Context()) {
		return true
	}
	if _, ok := s.ActingPerson(w, r); !ok {
		return false
	}
	ctx := r.Context()
	var writes []markWrite
	var err error
	if r.PathValue("kind") != "" {
		writes, err = markOfPath(r)
	} else if sent, read := core.DecodedV2(r); read {
		ctx, writes, err = s.marksOfItems(ctx, markops.Write.Input(&routing.Request{
			Query: sent.Query, Values: sent.Values, Body: sent.Body, Members: sent.Members, Raw: sent.Raw,
		}))
	}
	if err == nil {
		err = s.requireMarks(ctx, writes)
	}
	for _, write := range writes {
		mark, marksAgent := write.arm.(markops.AgentMarkV2Input)
		if err != nil || !marksAgent {
			continue
		}
		var state userAgentStateWrite
		if state, err = parseUserAgentStateInput(s.Clock().Now(), write.id, userAgentStateInput(mark)); err == nil {
			err = requireMarkableAgent(ctx, s.Database(), write.id, state.readReplies)
		}
	}
	if err != nil {
		s.writeMarkError(w, r.WithContext(ctx), err)
	}
	return err == nil
}

func (s *Server) writeMarks(ctx context.Context, actor model.Actor, writes []markWrite) (markops.MarkUpdatesV2, error) {
	dismissals := markDismissals{
		dismiss: inboxDismissRows{seenVersions: map[string]int64{}, seenNewest: map[string]string{}},
	}
	var steps []markStep
	for _, write := range writes {
		step, err := s.planMarkWrite(ctx, actor, write, &dismissals)
		if err != nil {
			return markops.MarkUpdatesV2{}, err
		}
		if step != nil {
			steps = append(steps, step)
		}
	}
	updated, events, committed, err := s.writeMarksIn(ctx, actor, steps, dismissals)
	if err != nil {
		return markops.MarkUpdatesV2{}, err
	}
	s.PublishAt(ctx, committed, events...)
	return updated, nil
}

func (s *Server) markHiddenMarkTargets(ctx context.Context, writes []markWrite) (context.Context, error) {
	var documents, asks, issues []string
	for _, write := range writes {
		canonical, ok := access.CanonicalID(write.id)
		switch {
		case write.kind == "issue":
			issues = append(issues, write.id)
		case !ok:
		case write.kind == "artifact":
			documents = append(documents, canonical)
		case write.kind == "ask", write.kind == "thread":
			asks = append(asks, canonical)
		}
	}
	ctx, err := (&apiaccess.Server{Server: s.Server}).MarkHiddenTargets(ctx, documents, asks)
	if err != nil {
		return ctx, err
	}
	hidden, err := core.HiddenIssueKeys(ctx, s.Deps.Store.Pool, issues)
	if err != nil || len(hidden) == 0 {
		return ctx, err
	}
	return access.Hide(ctx, nil, slices.Sorted(maps.Keys(hidden))), nil
}

func (s *Server) writeMarksIn(ctx context.Context, actor model.Actor, steps []markStep, dismissals markDismissals) (markops.MarkUpdatesV2, []model.Event, time.Time, error) {
	login := model.CanonicalLogin(actor.ID)
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.restore} {
		slices.Sort(rows.threads)
		slices.Sort(rows.roots)
		slices.Sort(rows.seenUnread)
		rows.seenUnread = slices.Compact(rows.seenUnread)
	}
	asked := dismissals.dismiss.named() || dismissals.restore.named()
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return markops.MarkUpdatesV2{}, nil, time.Time{}, err
	}
	var found *markTargets
	tx, err := s.beginMarkInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
			return fmt.Errorf("bound the marks' statements: %w", err)
		}
		if err := capCutoffs(ctx, tx, dismissals.cutoffs...); err != nil {
			return err
		}
		if err := core.LockPersonMarks(ctx, tx, login, core.MarksAlone); err != nil {
			return err
		}
		if found == nil {
			read, err := readMarkTargets(ctx, tx, actor, login, dismissals, credential)
			if err != nil {
				return err
			}
			found = &read
		}
		return lockMarkTargets(ctx, tx, login, *found)
	})
	if err != nil {
		return markops.MarkUpdatesV2{}, nil, time.Time{}, err
	}
	defer tx.Rollback(ctx)
	var updated markops.MarkUpdatesV2
	dismissed := 0
	var events []model.Event
	for _, pass := range []markPass{found.dismiss, found.restore} {
		changed, newlyDismissed, announced, err := s.dismissInboxThreadsIn(ctx, tx, actor, pass.plan, pass.read, credential)
		if err != nil {
			return markops.MarkUpdatesV2{}, nil, time.Time{}, err
		}
		dismissed += newlyDismissed
		updated.Updated += changed
		events = append(events, announced...)
	}
	for _, step := range steps {
		changed, announced, err := step(ctx, tx, found.threads.projects)
		if err != nil {
			return markops.MarkUpdatesV2{}, nil, time.Time{}, err
		}
		updated.Updated += changed.Updated
		updated.Kept = append(updated.Kept, changed.Kept...)
		events = append(events, announced...)
	}
	appended := make([]model.Event, 0, len(events))
	for _, event := range events {
		written, err := s.AppendEvent(ctx, tx, event)
		if err != nil {
			return markops.MarkUpdatesV2{}, nil, time.Time{}, err
		}
		appended = append(appended, written)
	}
	if err := tx.Commit(ctx); err != nil {
		return markops.MarkUpdatesV2{}, nil, time.Time{}, err
	}
	committed := s.Deps.Events.CommitReturned()
	if asked {
		accesslog.NoteInboxDismissed(ctx, dismissed)
	}
	return updated, appended, committed, nil
}

type markTargets struct {
	threads          inboxReadThreads
	projects         []string
	dismiss, restore markPass
	ownersAlone      bool
}

func readMarkTargets(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string, dismissals markDismissals, credential []byte,
) (markTargets, error) {
	named := slices.Concat(dismissals.read, dismissals.dismiss.threads, dismissals.restore.threads)
	slices.Sort(named)
	threads := newInboxReadThreads()
	if err := readInboxNamedThreads(ctx, tx, &threads, login, slices.Compact(named)); err != nil {
		return markTargets{}, err
	}
	dismiss := markPass{plan: inboxDismissPlanOf(inboxDismissRequest{}), read: threads.only(dismissals.dismiss.threads)}
	if err := readInboxNamedRoots(ctx, tx, actor, dismiss.plan, dismissals.dismiss, &dismiss.read, credential); err != nil {
		return markTargets{}, err
	}
	restore := markPass{plan: inboxDismissPlanOf(inboxDismissRequest{Restore: true}), read: threads.only(dismissals.restore.threads)}
	if err := readInboxNamedRoots(ctx, tx, actor, restore.plan, dismissals.restore, &restore.read, credential); err != nil {
		return markTargets{}, err
	}
	projects, err := readMarkProjects(ctx, tx, dismissals.issues, dismissals.asks)
	if err != nil {
		return markTargets{}, err
	}
	for _, answer := range dismissals.answers {
		if answer.IssueKey != nil {
			threads.issues = append(threads.issues, *answer.IssueKey)
		} else if answer.ArtifactID != nil {
			threads.documents = append(threads.documents, *answer.ArtifactID)
		}
	}
	return markTargets{
		threads: threads, projects: append(projects, threads.threadProjects()...),
		dismiss: dismiss, restore: restore, ownersAlone: len(dismissals.read) > 0,
	}, nil
}

func lockMarkTargets(ctx context.Context, tx pgx.Tx, login string, found markTargets) error {
	owners := store.LockOwnersShared
	if found.ownersAlone {
		owners = store.LockOwners
	}
	if err := lockInboxReadOwners(ctx, tx, found.threads, owners); err != nil {
		return err
	}
	if err := lockInboxProjects(ctx, tx, found.projects); err != nil {
		return err
	}
	if err := lockInboxAgentRoots(ctx, tx, found.dismiss.read.agentRoots); err != nil {
		return err
	}
	if err := lockInboxThreads(ctx, tx, login, found.threads); err != nil {
		return err
	}
	return lockInboxAgentThreads(ctx, tx, login, slices.Concat(found.dismiss.read.agentRoots, found.restore.read.agentRoots))
}

var markProjects = `
	select project_key from (
		select project_key from issues where key = any($1::text[])
		union
		select a.project_key from ` + askrows.Unchecked(askrows.ID, askrows.ProjectKey) + ` a
		where a.id = any($2::uuid[])
	) named
	where project_key is not null`

func readMarkProjects(ctx context.Context, tx pgx.Tx, issues, asks []string) ([]string, error) {
	if len(issues) == 0 && len(asks) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, markProjects, issues, asks)
	if err != nil {
		return nil, fmt.Errorf("read the marks' projects: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the marks' projects: %w", err)
	}
	return projects, nil
}
