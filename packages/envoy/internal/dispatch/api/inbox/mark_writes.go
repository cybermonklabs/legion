package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type markWrite struct {
	kind, id string
	arm      any
}

func (body marksPatchV2Input) itemWrites() ([]markWrite, error) {
	if len(body.Items) > 0 && (body.Filter != nil || body.Set != nil) {
		return nil, core.Errorf(apicode.InvalidQuery, "name items, or a filter with set, not both")
	}
	writes := make([]markWrite, 0, len(body.Items))
	named := map[string]bool{}
	for _, item := range body.Items {
		write, err := markItemWrite(item)
		if err != nil {
			return nil, err
		}
		if named[write.kind+"/"+write.id] {
			return nil, core.Errorf(apicode.InvalidQuery, "items names the %s mark on %s twice", write.kind, write.id)
		}
		named[write.kind+"/"+write.id] = true
		writes = append(writes, write)
	}
	return writes, nil
}

func markItemWrite(item MarkItemV2) (markWrite, error) {
	arm, known := MarkArms[item.Kind]
	if !known {
		return markWrite{}, core.Errorf(apicode.InvalidKind, "kind must be one of %s", strings.Join(slices.Sorted(maps.Keys(MarkArms)), ", "))
	}
	value := reflect.New(arm)
	if err := json.Unmarshal(item.members, value.Interface()); err != nil {
		return markWrite{}, core.Errorf(apicode.InvalidJSON, "the %s mark on %s: %s", item.Kind, item.ID, core.JSONFaultText(err))
	}
	if err := refuseMutedElsewhere(item.Kind, item.ID, item.members); err != nil {
		return markWrite{}, err
	}
	return markWrite{kind: item.Kind, id: markTargetID(item.Kind, item.ID), arm: value.Elem().Interface()}, nil
}

func refuseMutedElsewhere(kind, id string, members []byte) error {
	if kind == "thread" || kind == "message" {
		return nil
	}
	var named map[string]json.RawMessage
	if json.Unmarshal(members, &named) != nil {
		return nil
	}
	for name := range named {
		if strings.EqualFold(name, "muted") {
			return core.Errorf(apicode.InvalidState, "muted is a member of a thread or a message mark alone: the %s mark on %s takes none", kind, id)
		}
	}
	return nil
}

type markStep func(ctx context.Context, tx pgx.Tx, held markHeld) (int, []model.Event, error)

type markHeld map[string]string

func markEvents(event *model.Event) (int, []model.Event) {
	if event == nil {
		return 0, nil
	}
	return 1, []model.Event{*event}
}

type markDismissals struct {
	dismiss, mute, restore inboxDismissRows
	read, unmute           []string
	unmuteRoots            []string
	readReplies            []string
	issues, asks           []string
	cutoffs                []*string
}

type markPass struct {
	plan inboxDismissPlan
	read inboxReadThreads
}

type markStale struct {
	mark MarkV2
}

func (stale *markStale) Error() string { return (&userStateStale{}).Error() }

func (s *Server) requestedMarks(w http.ResponseWriter, r *http.Request) (*http.Request, model.Actor, []markWrite, bool) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return r, actor, nil, false
	}
	var writes []markWrite
	var err error
	if kind := r.PathValue("kind"); kind != "" {
		writes = []markWrite{{kind: kind, id: r.PathValue("id"), arm: core.V2BodyArm(r)}}
		err = refuseMutedElsewhere(kind, r.PathValue("id"), core.V2BodyBytes(r))
	} else if writes, err = core.V2Body[marksPatchV2Input](r).itemWrites(); err == nil {
		r, err = s.markHiddenMarkTargets(r, writes)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return r, actor, nil, false
	}
	for _, write := range writes {
		if !s.requireMarkTarget(w, r, write.kind, write.id) {
			return r, actor, nil, false
		}
	}
	return r, actor, writes, true
}

// SeesMarked is whether a repeated mark passes what a first one is asked about each target that it names. If not, it
// answers as a first one does. Both read their targets through requestedMarks: a check of the repeat's own would tell a
// hidden target from a missing one wherever the two differ.
func (s *Server) SeesMarked(w http.ResponseWriter, r *http.Request) bool {
	if !core.ViewerHidesRows(r.Context()) {
		return true
	}
	r, _, writes, ok := s.requestedMarks(w, r)
	if !ok {
		return false
	}
	for _, write := range writes {
		mark, marksAgent := write.arm.(agentMarkV2Input)
		if !marksAgent {
			continue
		}
		state, err := parseUserAgentStateInput(s.Clock().Now(), write.id, userAgentStateInput(mark))
		if err == nil {
			err = requireMarkableAgent(r.Context(), s.Database(), write.id, state.readReplies)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
	}
	return true
}

func (s *Server) writeMarks(w http.ResponseWriter, r *http.Request, actor model.Actor, writes []markWrite) (int, bool) {
	dismissals := markDismissals{
		dismiss: inboxDismissRows{seenVersions: map[string]int64{}, seenNewest: map[string]string{}},
		mute:    inboxDismissRows{seenVersions: map[string]int64{}, seenNewest: map[string]string{}},
	}
	var steps []markStep
	for _, write := range writes {
		step, ok := s.planMarkWrite(w, r, actor, write, &dismissals)
		if !ok {
			return 0, false
		}
		if step != nil {
			steps = append(steps, step)
		}
	}
	updated, events, committed, err := s.writeMarksIn(r.Context(), actor, steps, dismissals)
	var stale *markStale
	if errors.As(err, &stale) {
		core.WriteBody(w, r, apicode.StateStale, 0, func(name string) any {
			return markStaleV2{Code: name, Error: stale.Error(), State: stale.mark}
		})
		return 0, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return 0, false
	}
	s.PublishAt(r.Context(), committed, events...)
	return updated, true
}

func (s *Server) markHiddenMarkTargets(r *http.Request, writes []markWrite) (*http.Request, error) {
	var documents, asks, issues []string
	for _, write := range writes {
		canonical, ok := access.CanonicalID(write.id)
		switch {
		case write.kind == "issue":
			issues = append(issues, write.id)
		case !ok:
		case write.kind == "document":
			documents = append(documents, canonical)
		case write.kind == "ask", write.kind == "thread":
			asks = append(asks, canonical)
		}
	}
	r, err := (&apiaccess.Server{Server: s.Server}).MarkHiddenTargets(r, documents, asks)
	if err != nil {
		return r, err
	}
	hidden, err := core.HiddenIssueKeys(r.Context(), s.Deps.Store.Pool, issues)
	if err != nil || len(hidden) == 0 {
		return r, err
	}
	return apiaccess.MarkHidden(r, nil, slices.Sorted(maps.Keys(hidden))), nil
}

func (s *Server) writeMarksIn(ctx context.Context, actor model.Actor, steps []markStep, dismissals markDismissals) (int, []model.Event, time.Time, error) {
	login := model.CanonicalLogin(actor.ID)
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.mute, &dismissals.restore} {
		slices.Sort(rows.threads)
		slices.Sort(rows.roots)
		slices.Sort(rows.seenUnread)
		rows.seenUnread = slices.Compact(rows.seenUnread)
	}
	asked := dismissals.dismiss.named() || dismissals.mute.named() || dismissals.restore.named()
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return 0, nil, time.Time{}, err
	}
	var found *markTargets
	tx, err := s.beginMarkInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
			return fmt.Errorf("bound the marks' statements: %w", err)
		}
		if err := capCutoffs(ctx, tx, dismissals.cutoffs...); err != nil {
			return err
		}
		if err := core.LockPersonMarks(ctx, tx, login); err != nil {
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
		return 0, nil, time.Time{}, err
	}
	defer tx.Rollback(ctx)
	updated := 0
	dismissed := 0
	var events []model.Event
	for _, pass := range []markPass{found.dismiss, found.mute, found.restore} {
		changed, newlyDismissed, announced, err := s.dismissInboxThreadsIn(ctx, tx, actor, pass.plan, pass.read, credential)
		if err != nil {
			return 0, nil, time.Time{}, err
		}
		dismissed += newlyDismissed
		updated += changed
		events = append(events, announced...)
	}
	for _, step := range steps {
		changed, announced, err := step(ctx, tx, found.threads.projects)
		if err != nil {
			return 0, nil, time.Time{}, err
		}
		updated += changed
		events = append(events, announced...)
	}
	appended := make([]model.Event, 0, len(events))
	for _, event := range events {
		written, err := s.AppendEvent(ctx, tx, event)
		if err != nil {
			return 0, nil, time.Time{}, err
		}
		appended = append(appended, written)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, time.Time{}, err
	}
	committed := s.Deps.Events.CommitReturned()
	if asked {
		accesslog.NoteInboxDismissed(ctx, dismissed)
	}
	return updated, appended, committed, nil
}

type markTargets struct {
	threads                inboxReadThreads
	places                 markPlaces
	dismiss, mute, restore markPass
	conversations          []string
	ownersAlone            bool
}

func readMarkTargets(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string, dismissals markDismissals, credential []byte,
) (markTargets, error) {
	named := slices.Concat(dismissals.read, dismissals.unmute, dismissals.dismiss.threads, dismissals.mute.threads, dismissals.restore.threads)
	slices.Sort(named)
	threads := newInboxReadThreads()
	if err := readInboxNamedThreads(ctx, tx, &threads, login, slices.Compact(named)); err != nil {
		return markTargets{}, err
	}
	dismiss := markPass{plan: inboxDismissPlanOf(inboxDismissRequest{}), read: threads.only(dismissals.dismiss.threads)}
	if err := readInboxNamedRoots(ctx, tx, actor, dismiss.plan, dismissals.dismiss, &dismiss.read, credential); err != nil {
		return markTargets{}, err
	}
	mute := markPass{plan: inboxMutePlan(), read: threads.only(dismissals.mute.threads)}
	if err := readInboxNamedRoots(ctx, tx, actor, mute.plan, dismissals.mute, &mute.read, credential); err != nil {
		return markTargets{}, err
	}
	restore := markPass{plan: inboxDismissPlanOf(inboxDismissRequest{Restore: true}), read: threads.only(dismissals.restore.threads)}
	if err := readInboxNamedRoots(ctx, tx, actor, restore.plan, dismissals.restore, &restore.read, credential); err != nil {
		return markTargets{}, err
	}
	places, err := readMarkPlaces(ctx, tx, dismissals.issues, dismissals.asks)
	if err != nil {
		return markTargets{}, err
	}
	places.projects = append(places.projects, threads.threadProjects()...)
	places.documents = append(places.documents, threads.documents...)
	places.issues = append(places.issues, threads.issues...)
	answered, err := conversationsOfReplies(ctx, tx, login, dismissals.readReplies)
	if err != nil {
		return markTargets{}, err
	}
	return markTargets{
		threads: threads, places: places, dismiss: dismiss, mute: mute, restore: restore, ownersAlone: len(dismissals.read) > 0,
		conversations: slices.Concat(dismiss.read.agentRoots, mute.read.agentRoots, restore.read.agentRoots, answered, seenByCaller(ctx, dismissals.unmuteRoots)),
	}, nil
}

func lockMarkTargets(ctx context.Context, tx pgx.Tx, login string, found markTargets) error {
	owners := store.LockOwnersShared
	if found.ownersAlone {
		owners = store.LockOwners
	}
	if err := lockInboxReadOwners(ctx, tx, found.places.documents, found.places.issues, owners); err != nil {
		return err
	}
	if err := lockInboxProjects(ctx, tx, found.places.projects); err != nil {
		return err
	}
	if err := lockInboxAgentRoots(ctx, tx, found.conversations); err != nil {
		return err
	}
	return lockInboxThreads(ctx, tx, login, found.threads)
}

type markPlaces struct{ projects, documents, issues []string }

var markPlacesQuery = `
	select project_key, null, null from issues where key = any($1::text[])
	union
	select a.project_key, a.issue_key, case when a.issue_key is null then a.artifact_id::text end
	from ` + askrows.Unchecked(askrows.ID, askrows.ProjectKey, askrows.IssueKey, askrows.ArtifactID) + ` a
	where a.id = any($2::uuid[]) and a.project_key is not null`

func readMarkPlaces(ctx context.Context, tx pgx.Tx, issues, asks []string) (markPlaces, error) {
	if len(issues) == 0 && len(asks) == 0 {
		return markPlaces{}, nil
	}
	rows, err := tx.Query(ctx, markPlacesQuery, issues, asks)
	if err != nil {
		return markPlaces{}, fmt.Errorf("read where the marks stand: %w", err)
	}
	var places markPlaces
	var project string
	var issue, document *string
	if _, err := pgx.ForEachRow(rows, []any{&project, &issue, &document}, func() error {
		places.projects = append(places.projects, project)
		if issue != nil {
			places.issues = append(places.issues, *issue)
		}
		if document != nil {
			places.documents = append(places.documents, *document)
		}
		return nil
	}); err != nil {
		return markPlaces{}, fmt.Errorf("read where the marks stand: %w", err)
	}
	return places, nil
}
