package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	personWaitPrefix = "person/"
	// personWaitWritten marks each word of an ended wait that the daemon queued, so that it queues it once.
	personWaitWritten = "person-wait-reconciliation"
)

type personWait struct {
	dispatch.WorkflowWait
	kind   string
	source int64
}

func personWaits(snapshot dispatch.WorkflowSnapshot, now time.Time) []personWait {
	if snapshot.People == nil || len(snapshot.People.Waits) == 0 {
		return nil
	}
	asks := make(map[string]dispatch.WorkflowAsk, len(snapshot.People.Asks))
	for _, ask := range snapshot.People.Asks {
		asks[ask.ID] = ask
	}
	var result []personWait
	for _, w := range snapshot.People.Waits {
		ask, ok := asks[w.AskID]
		if !ok || !w.Current || w.ID == "" || w.AskID == "" || w.AskRevision <= 0 || ask.Revision != w.AskRevision ||
			w.Link != "dispatch://"+snapshot.Issue+"/ask/"+w.AskID || ask.Link != w.Link ||
			w.TaskWait != nil || w.TaskKey != nil || w.Attempt != nil || w.AcknowledgedEventID != nil ||
			w.Declared == nil || w.Declared.EventID <= 0 || w.Declared.Actor.Kind != "session" || w.Declared.Actor.ID == "" {
			continue
		}
		p := personWait{WorkflowWait: w}
		switch {
		case w.Answered != nil:
			if w.Answered.EventID <= 0 || w.Answered.Sequence <= w.AskRevision || w.Answered.Actor.Kind != "user" || w.Answered.Actor.ID == "" {
				continue
			}
			p.kind, p.source = "answer", w.Answered.EventID
		case w.Deadline != nil && !w.Deadline.After(now):
			p.kind, p.source = "deadline", w.Declared.EventID
		case ask.State != "open" || ask.WaitingOn != "human":
			continue
		}
		result = append(result, p)
	}
	return result
}

func awaitingIssueAnswer(snapshot dispatch.WorkflowSnapshot, now time.Time) bool {
	waits := personWaits(snapshot, now)
	for _, p := range waits {
		if p.source != 0 {
			return false
		}
	}
	return len(waits) != 0
}

func (p personWait) deliveryID() string {
	return fmt.Sprintf("%s%s/%d/%s/%d", personWaitPrefix, p.ID, p.Declared.EventID, p.kind, p.source)
}

func declaredAnswers(snapshot dispatch.WorkflowSnapshot, now time.Time) map[string]workflow.DeclaredAnswer {
	answers := map[string]workflow.DeclaredAnswer{}
	for _, p := range personWaits(snapshot, now) {
		if p.kind == "answer" {
			answers[p.AskID] = workflow.DeclaredAnswer{Revision: p.AskRevision, Answered: p.Answered.Sequence}
		}
	}
	return answers
}

func (w *workflowRuntime) declaredAnswersOf(ctx context.Context, issue string) (map[string]workflow.DeclaredAnswer, error) {
	if _, reads := w.dispatch.(interface {
		WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
	}); !reads {
		return nil, nil
	}
	snapshot, ok, err := currentPeopleSnapshot(ctx, w.dispatch, issue)
	if dispatch.NoRouteAtV2(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the declared waits of %s: %w", issue, err)
	}
	if !ok {
		return nil, nil
	}
	return declaredAnswers(snapshot, w.clockNow()), nil
}

type personAct struct {
	ask    dispatch.WorkflowAsk
	kind   string
	source dispatch.WorkflowPeopleSource
}

func (a personAct) id() string {
	return fmt.Sprintf("%sask/%s/%s/%d", personWaitPrefix, a.ask.ID, a.kind, a.source.EventID)
}

func toldActs(snapshot dispatch.WorkflowSnapshot) map[int64]bool {
	told := map[int64]bool{}
	if snapshot.People == nil {
		return told
	}
	for _, w := range snapshot.People.Waits {
		if w.Answered != nil && w.Answered.EventID > 0 {
			told[w.Answered.EventID] = true
		}
	}
	return told
}

func askedBySession(issue string, ask dispatch.WorkflowAsk) bool {
	return ask.ID != "" && ask.Kind == record.AskQuestion && ask.Link == "dispatch://"+issue+"/ask/"+ask.ID &&
		ask.Author.Kind == "session" && ask.Author.ID != ""
}

func unwaitedAnswers(snapshot dispatch.WorkflowSnapshot) []personAct {
	if snapshot.People == nil {
		return nil
	}
	told := toldActs(snapshot)
	var result []personAct
	for _, ask := range snapshot.People.Asks {
		answered := ask.Answered
		if !askedBySession(snapshot.Issue, ask) || ask.State != "answered" || answered == nil || answered.EventID <= 0 ||
			answered.Actor.Kind != "user" || answered.Actor.ID == "" || told[answered.EventID] {
			continue
		}
		result = append(result, personAct{ask: ask, kind: "answer", source: *answered})
	}
	return result
}

func handedBackAsks(snapshot dispatch.WorkflowSnapshot) []dispatch.WorkflowAsk {
	if snapshot.People == nil {
		return nil
	}
	var result []dispatch.WorkflowAsk
	for _, ask := range snapshot.People.Asks {
		if askedBySession(snapshot.Issue, ask) && ask.State == "open" && ask.WaitingOn == "agent" {
			result = append(result, ask)
		}
	}
	return result
}

func (w *workflowRuntime) unwaitedReplies(ctx context.Context, snapshot dispatch.WorkflowSnapshot) ([]personAct, error) {
	asks := handedBackAsks(snapshot)
	if len(asks) == 0 || w.dispatch == nil {
		return nil, nil
	}
	project, err := claim.ProjectToken(snapshot.Project)
	if err != nil {
		return nil, err
	}
	token, err := claim.NewToken(project, snapshot.Issue, claim.RoleArchitect)
	if err != nil {
		return nil, err
	}
	var current string
	err = w.pool.QueryRow(ctx, `select session from claims where token = $1`, string(token)).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the architect's session of %s: %w", snapshot.Issue, err)
	}
	byID := map[string]dispatch.WorkflowAsk{}
	after := int64(math.MaxInt64)
	for _, ask := range asks {
		if ask.Author.ID == current {
			continue
		}
		byID[ask.ID] = ask
		opened := int64(0)
		if ask.Opened != nil {
			opened = ask.Opened.Sequence
		}
		after = min(after, opened)
	}
	if len(byID) == 0 {
		return nil, nil
	}
	told := toldActs(snapshot)
	latest := map[string]personAct{}
	err = dispatch.EachEventBetween(ctx, w.dispatch, snapshot.Issue, after, 0, func(_ int64, raw json.RawMessage) (bool, error) {
		var event dispatch.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			return false, fmt.Errorf("decode an event of %s: %w", snapshot.Issue, err)
		}
		if event.Type != "comment.created" || event.Actor.Kind != "user" || event.Actor.ID == "" || event.ID <= 0 {
			return true, nil
		}
		var reply struct {
			Ask       string `json:"ask_id"`
			WaitingOn string `json:"ask_waiting_on"`
		}
		if err := json.Unmarshal(event.Payload, &reply); err != nil {
			return false, fmt.Errorf("decode comment %d of %s: %w", event.ID, snapshot.Issue, err)
		}
		if ask, ok := byID[reply.Ask]; ok && reply.WaitingOn == "agent" {
			latest[reply.Ask] = personAct{ask: ask, kind: "reply",
				source: dispatch.WorkflowPeopleSource{EventID: event.ID, Sequence: event.Seq, At: event.CreatedAt, Actor: event.Actor.Actor}}
		}
		return true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the replies on the questions of %s: %w", snapshot.Issue, err)
	}
	var result []personAct
	for _, ask := range asks {
		if act, ok := latest[ask.ID]; ok && !told[act.source.EventID] {
			result = append(result, act)
		}
	}
	return result, nil
}

func (w *workflowRuntime) reconcilePersonWaits(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if !snapshot.Open || snapshot.Project != w.dispatchProject || dispatch.Parked(snapshot.Status) {
		return nil
	}
	now := w.clockNow()
	waits := personWaits(snapshot, now)
	replies, err := w.unwaitedReplies(ctx, snapshot)
	if err != nil {
		return err
	}
	acts := unwaitedAnswers(snapshot)
	acts = append(acts, replies...)
	if len(waits) == 0 && len(acts) == 0 {
		return nil
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, snapshot.Issue)
		if err != nil || issue == nil || issue.StoppedBy != "" || !record.InWorkflow(*issue) {
			return err
		}
		// The read after the lift of a person's stop queues the word of a wait that ended under it (readIssueAgain).
		project, err := claim.ProjectToken(snapshot.Project)
		if err != nil {
			return err
		}
		architect, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
		if err != nil {
			return err
		}
		stopped, err := store.ClaimStopHolds(ctx, tx, architect)
		if err != nil {
			return err
		}
		var admitted bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue=$1)`, issue.Tree).Scan(&admitted); err != nil || !admitted {
			return err
		}
		for _, p := range waits {
			var payload record.OutboxPayload
			at, source, identity := now, personWaitWritten, p.deliveryID()
			if p.source == 0 {
				if p.Deadline == nil {
					continue
				}
				at, source, identity = *p.Deadline, "person-wait-deadline", p.ID
				payload = record.WaitDue{ID: p.ID, DeclarationEvent: p.Declared.EventID}
			} else if stopped {
				continue
			} else {
				text := fmt.Sprintf("Your wait %s on %s revision %d ended by %s. Read the ask. "+
					"Call legion acknowledge_wait with wait_id=%s and %s_event_id=%d. Continue the work.",
					p.ID, p.Link, p.AskRevision, p.kind, p.ID, p.kind, p.source)
				payload = record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
					Generation: issue.GenerationOf("start", claim.RoleArchitect), WaitID: identity, Task: text}
			}
			fresh, err := w.records.MarkProcessed(ctx, tx, source, issue.Key+"/"+identity)
			if err != nil {
				return err
			}
			if !fresh {
				continue
			}
			row, err := record.NewOutboxRow(issue.Key, payload, at)
			if err != nil {
				return err
			}
			if err := w.records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		if stopped {
			return nil
		}
		return w.tellUnwaitedActs(ctx, tx, *issue, acts, now)
	})
}

func (w *workflowRuntime) tellUnwaitedActs(ctx context.Context, tx pgx.Tx, issue record.Issue, acts []personAct, now time.Time) error {
	if len(acts) == 0 {
		return nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return err
	}
	var current string
	var left, departures []byte
	err = tx.QueryRow(ctx, `select session, abandoned_session, left_sessions from claims where token = $1`, string(token)).Scan(&current, &left, &departures)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the architect's session of %s: %w", issue.Key, err)
	}
	var abandoned supervise.AbandonedSession
	if len(left) > 0 {
		if err := json.Unmarshal(left, &abandoned); err != nil {
			return fmt.Errorf("read the session the architect's claim of %s left: %w", issue.Key, err)
		}
	}
	departed := map[string]time.Time{}
	if len(departures) > 0 {
		if err := json.Unmarshal(departures, &departed); err != nil {
			return fmt.Errorf("read the sessions the architect's claim of %s left: %w", issue.Key, err)
		}
	}
	acts = slices.DeleteFunc(slices.Clone(acts), func(act personAct) bool { return act.ask.Author.ID == current })
	if len(acts) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `select s.name, s.recorded_at from claim_sessions s join claims c on c.project = s.project and c.token = s.claim
		where c.token = $1 and s.kind = 'session'`, string(token))
	if err != nil {
		return fmt.Errorf("read the sessions of the architect's claim of %s: %w", issue.Key, err)
	}
	recorded := map[string]time.Time{}
	for rows.Next() {
		var name string
		var at time.Time
		if err := rows.Scan(&name, &at); err != nil {
			rows.Close()
			return err
		}
		recorded[name] = at
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the sessions of the architect's claim of %s: %w", issue.Key, err)
	}
	for _, act := range acts {
		gone, ok := sessionLeft(act.ask.Author.ID, departed, recorded, abandoned)
		if !ok || !act.source.At.After(gone) {
			continue
		}
		identity := act.id()
		fresh, err := w.records.MarkProcessed(ctx, tx, personWaitWritten, issue.Key+"/"+identity)
		if err != nil {
			return err
		}
		if !fresh {
			continue
		}
		what := "answered"
		if act.kind == "reply" {
			what = "replied in, and handed back to the agent,"
		}
		text := fmt.Sprintf("Person %s %s ask %s at %s (event %d). Session %s asked it before your session took the architect's role, "+
			"and no wait declared on it took this %s. Read the ask and its thread, then continue the work.",
			act.source.Actor.ID, what, act.ask.Link, act.source.At.UTC().Format(time.RFC3339), act.source.EventID, act.ask.Author.ID, act.kind)
		row, err := record.NewOutboxRow(issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
			Generation: issue.GenerationOf("start", claim.RoleArchitect), WaitID: identity, Task: text}, now)
		if err != nil {
			return err
		}
		if err := w.records.Enqueue(ctx, tx, row); err != nil {
			return err
		}
	}
	return nil
}

func sessionLeft(asker string, departed, recorded map[string]time.Time, abandoned supervise.AbandonedSession) (time.Time, bool) {
	if at := departed[asker]; !at.IsZero() {
		return at, true
	}
	if abandoned.Session == asker && !abandoned.At.IsZero() {
		return abandoned.At, true
	}
	asked, ok := recorded[asker]
	if !ok {
		return time.Time{}, false
	}
	var replaced time.Time
	for name, at := range recorded {
		if name != asker && at.After(asked) && (replaced.IsZero() || at.Before(replaced)) {
			replaced = at
		}
	}
	return replaced, !replaced.IsZero()
}

func forgetPersonWord(ctx context.Context, pool store.TxPool, issue, id string) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ForgetProcessed(ctx, tx, personWaitWritten, issue+"/"+id)
	})
}

// readIssueAgain asks for a read of the issue after the stop of its architect was lifted: that read queues the word of a
// wait that ended under the stop.
func (w *workflowRuntime) readIssueAgain(issue string) {
	if w.taskIssues != nil {
		w.taskIssues.wakeLifecycleIssue(context.Background(), issue)
	}
}

// carriesPersonWait says whether start is the word of a wait on a person that ended. Such a start lifts no stop.
func carriesPersonWait(start record.SuperviseRequest) bool {
	return start.Role == claim.RoleArchitect && strings.HasPrefix(start.WaitID, personWaitPrefix)
}

func currentPeopleSnapshot(ctx context.Context, client any, issue string) (dispatch.WorkflowSnapshot, bool, error) {
	reader, ok := client.(interface {
		WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
	})
	if !ok {
		return dispatch.WorkflowSnapshot{}, false, fmt.Errorf("cannot read person waits for %s from Dispatch", issue)
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, issue)
	if dispatch.Missing(err) {
		return dispatch.WorkflowSnapshot{}, false, nil
	}
	if err != nil || snapshot.Issue != issue || !snapshot.Open || dispatch.Parked(snapshot.Status) {
		return dispatch.WorkflowSnapshot{}, false, err
	}
	return snapshot, true, nil
}

func currentPersonWaits(ctx context.Context, client any, issue string, now time.Time) ([]personWait, error) {
	snapshot, ok, err := currentPeopleSnapshot(ctx, client, issue)
	if !ok {
		return nil, err
	}
	return personWaits(snapshot, now), nil
}

func currentPersonDelivery(ctx context.Context, client any, issue, id string, now time.Time) (bool, error) {
	snapshot, ok, err := currentPeopleSnapshot(ctx, client, issue)
	if !ok {
		return false, err
	}
	for _, p := range personWaits(snapshot, now) {
		if p.source != 0 && p.deliveryID() == id {
			return true, nil
		}
	}
	for _, act := range unwaitedAnswers(snapshot) {
		if act.id() == id {
			return true, nil
		}
	}
	told := toldActs(snapshot)
	for _, ask := range handedBackAsks(snapshot) {
		event, found := strings.CutPrefix(id, fmt.Sprintf("%sask/%s/reply/", personWaitPrefix, ask.ID))
		if source, err := strconv.ParseInt(event, 10, 64); found && err == nil && source > 0 && !told[source] {
			return true, nil
		}
	}
	return false, nil
}

func (r *outbox) personWaitDue(ctx context.Context, issue string, due record.WaitDue) error {
	waits, err := currentPersonWaits(ctx, r.dispatch, issue, r.now())
	if err != nil {
		return err
	}
	for _, p := range waits {
		if p.ID != due.ID || p.Declared.EventID != due.DeclarationEvent || p.Deadline == nil {
			continue
		}
		if p.source == 0 {
			return wait.Until(*p.Deadline, "the person wait deadline has not arrived")
		}
		if r.readAffectedIssue == nil {
			return fmt.Errorf("cannot reconcile the person wait %s of %s", due.ID, issue)
		}
		return r.readAffectedIssue(ctx, issue)
	}
	return nil
}
