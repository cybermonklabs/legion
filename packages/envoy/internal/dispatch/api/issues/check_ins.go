package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MaxCheckInReminders is how many of an issue's newest reminders include=check_in_reminders gives.
const MaxCheckInReminders = 200

// CheckInView is an issue's check-in that is not removed, as the member check_in gives it.
type CheckInView struct {
	ID            string            `json:"id"`
	ThreadID      string            `json:"thread_id" description:"The first comment of the thread the check-in is in."`
	Owner         string            `json:"owner" description:"The login of the person who turned the check-in on."`
	SessionID     string            `json:"session_id"`
	SessionTitle  string            `json:"session_title" description:"The newest title the session stamped; empty where it stamped none and where the reader may not see the session."`
	State         string            `json:"state" enum:"active,paused"`
	IntervalHours int               `json:"interval_hours" enum:"[1,2,4,12,24]"`
	Prompt        string            `json:"prompt"`
	NextDueAt     *time.Time        `json:"next_due_at" description:"Null while the check-in is paused or its issue is closed. The session sends it back as it reads it, microseconds and all, as check_in_reminder.due_at."`
	Now           time.Time         `json:"now" description:"Dispatch's check-in clock at the read: wait next_due_at - now, not a time of your own clock."`
	Mark          model.CheckInMark `json:"mark"`
}

// CheckInReminderView is one reminder that Dispatch recorded for an issue, as the member
// check_in_reminders lists it.
type CheckInReminderView struct {
	ID           string    `json:"id" description:"The ID of the check_in.reminded event as decimal text."`
	ThreadID     string    `json:"thread_id" description:"The first comment of the thread the reminder is in: its check-in's thread, which a move does not change."`
	SessionID    string    `json:"session_id"`
	SessionTitle string    `json:"session_title" description:"The newest title the session stamped; empty where it stamped none and where the reader may not see the session."`
	DueAt        time.Time `json:"due_at"`
	RecordedAt   time.Time `json:"recorded_at"`
	Text         string    `json:"text" description:"The check-in's prompt when Dispatch recorded the reminder."`
}

// CheckInMemberText says what the member check_in holds, in the read of one issue, the issue lists
// and the answer of a check-in write.
const CheckInMemberText = "check_in, the issue's check-in that is not removed, null where it has none: its id, thread_id, owner, " +
	"session_id and session_title (empty where the reader may not see the session), state (active or paused), " +
	"interval_hours, prompt, next_due_at (null while it is paused or the issue is closed), mark, and now, " +
	"Dispatch's check-in clock at the read"

// CheckInRemindersText says what the member check_in_reminders holds.
const CheckInRemindersText = "check_in_reminders, the newest 200 reminders Dispatch recorded for the issue, oldest first, of " +
	"removed check-ins and former threads too, [] when none: each its id, thread_id, session_id, session_title, " +
	"due_at, recorded_at and text, the prompt of that time. The list is cut at 200: an older reminder is not read " +
	"here, and the event log keeps it as a check_in.reminded event"

type checkInRead struct {
	row    checkins.Row
	silent *time.Time
}

func readLiveCheckIns(ctx context.Context, q core.Queryer, where string, args ...any) ([]checkInRead, error) {
	rows, err := q.Query(ctx, `select `+checkins.RowColumns+`, `+checkins.SilentSinceSQL+` `+checkins.RowFrom+
		` where `+where+` and ci.state <> 'removed' order by ci.issue_key`, args...)
	if err != nil {
		return nil, fmt.Errorf("read check-ins: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkInRead, error) {
		var one checkInRead
		var err error
		one.row, err = checkins.ScanRow(row, &one.silent)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("read check-ins: %w", err)
	}
	return found, nil
}

// IssueCheckIns reads, in one statement, the check-in that is not removed of each issue of keys,
// each judged at Dispatch's check-in clock, with the titles of their sessions that the reader may
// see in q's snapshot. An issue with none has no entry.
func (s *Server) IssueCheckIns(ctx context.Context, q core.Queryer, keys []string) (map[string]CheckInView, error) {
	if len(keys) == 0 {
		return map[string]CheckInView{}, nil
	}
	ctx, _, err := core.SnapshotViewerOf(ctx, q)
	if err != nil {
		return nil, err
	}
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	found, err := readLiveCheckIns(ctx, q, `ci.issue_key = any($1::text[]) and `+access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2")),
		keys, credential)
	if err != nil {
		return nil, err
	}
	sessions := make([]string, 0, len(found))
	for _, one := range found {
		sessions = append(sessions, one.row.SessionID)
	}
	titles, err := s.SeenSessionTitles(ctx, q, sessions)
	if err != nil {
		return nil, err
	}
	now := s.CheckInClock().Now()
	views := make(map[string]CheckInView, len(found))
	for _, one := range found {
		row := one.row
		if _, twice := views[row.IssueKey]; twice {
			return nil, fmt.Errorf("%s holds more than one check-in that is not removed, and check_ins_one_per_issue allows one", row.IssueKey)
		}
		mark, next := checkins.Judge(row, one.silent, now)
		views[row.IssueKey] = CheckInView{
			ID: row.ID, ThreadID: row.ThreadID, Owner: row.OwnerLogin, SessionID: row.SessionID, SessionTitle: titles[row.SessionID],
			State: row.State, IntervalHours: row.IntervalHours, Prompt: row.Prompt, NextDueAt: next, Now: now, Mark: mark,
		}
	}
	return views, nil
}

// IssueCheckInParts reads the members check_in and check_in_reminders of the issue key that the
// issue read includes, both in one snapshot.
func (s *Server) IssueCheckInParts(ctx context.Context, key string, checkIn, reminders bool) (json.RawMessage, *[]CheckInReminderView, error) {
	var member json.RawMessage
	var history *[]CheckInReminderView
	err := pgx.BeginTxFunc(ctx, s.Deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if checkIn {
			if member, err = s.IssueCheckInMember(ctx, tx, key); err != nil {
				return err
			}
		}
		if reminders {
			read, err := s.IssueCheckInReminders(ctx, tx, key)
			if err != nil {
				return err
			}
			history = &read
		}
		return nil
	})
	return member, history, err
}

// CheckInMember is the member check_in of the issue key: its view in views, or null where views
// holds none.
func CheckInMember(views map[string]CheckInView, key string) (json.RawMessage, error) {
	view, found := views[key]
	if !found {
		return json.RawMessage("null"), nil
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		return nil, fmt.Errorf("write the check-in of %s: %w", key, err)
	}
	return encoded, nil
}

// IssueCheckInMember reads the member check_in of the issue key.
func (s *Server) IssueCheckInMember(ctx context.Context, q core.Queryer, key string) (json.RawMessage, error) {
	views, err := s.IssueCheckIns(ctx, q, []string{key})
	if err != nil {
		return nil, err
	}
	return CheckInMember(views, key)
}

// IssueCheckInReminders reads the newest MaxCheckInReminders reminders of the issue key, oldest
// first, with the titles of their sessions that the reader may see in q's snapshot.
func (s *Server) IssueCheckInReminders(ctx context.Context, q core.Queryer, key string) ([]CheckInReminderView, error) {
	ctx, _, err := core.SnapshotViewerOf(ctx, q)
	if err != nil {
		return nil, err
	}
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `select r.id::text, ci.thread_id::text, r.payload->>'session_id',
		(r.payload->>'due_at')::timestamptz, (r.payload->>'recorded_at')::timestamptz, r.payload->>'text'
		from check_ins ci join issues i on i.key = ci.issue_key cross join lateral (
			select id, payload, (payload->>'inserted_at') collate "C" as inserted_at from events
			where type = 'check_in.reminded' and payload->>'check_in_id' = ci.id::text
			  and id > ci.event_id_before_creation
			order by inserted_at desc, id desc limit $2
		) r where ci.issue_key = $1 and `+access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$3"))+`
		order by r.inserted_at desc, r.id desc limit $2`, key, MaxCheckInReminders, credential)
	if err != nil {
		return nil, fmt.Errorf("read the reminders of %s: %w", key, err)
	}
	reminders, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CheckInReminderView, error) {
		var one CheckInReminderView
		err := row.Scan(&one.ID, &one.ThreadID, &one.SessionID, &one.DueAt, &one.RecordedAt, &one.Text)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the reminders of %s: %w", key, err)
	}
	slices.Reverse(reminders)
	sessions := make([]string, 0, len(reminders))
	for _, one := range reminders {
		sessions = append(sessions, one.SessionID)
	}
	titles, err := s.SeenSessionTitles(ctx, q, sessions)
	if err != nil {
		return nil, err
	}
	for index := range reminders {
		reminders[index].SessionTitle = titles[reminders[index].SessionID]
	}
	return reminders, nil
}

// CheckInSessionKeys are the keys of the issues whose check-in that is not removed names session,
// of every project: the issue lists filter them by what their reader may read.
func CheckInSessionKeys(ctx context.Context, q core.Queryer, session string) ([]string, error) {
	rows, err := q.Query(ctx, `select ci.issue_key from check_ins ci where ci.session_id = $1 and ci.state <> 'removed'`, session)
	if err != nil {
		return nil, fmt.Errorf("read the check-ins of session %s: %w", session, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the check-ins of session %s: %w", session, err)
	}
	if keys == nil {
		keys = []string{}
	}
	return keys, nil
}

func checkInFilterRefusal(filters IssueFiltersV2) error {
	switch {
	case filters.CheckIn == nil:
		return nil
	case !native.ValidNativeSessionID(*filters.CheckIn):
		return core.Errorf(apicode.InvalidInput, "check_in %q is no session id that Envoy routes: 1 to %d bytes of letters, digits, -, /, _ and =",
			*filters.CheckIn, native.NativeSessionIDMaxBytes)
	case filters.ChangedAfter != nil:
		return core.Errorf(apicode.InvalidQuery, "check_in takes no changed_after: when an issue's check-in goes to another session, "+
			"the issue leaves the filter and such a list never says so, and a reminder moves next_due_at without an event of the issue; "+
			"read the list with check_in alone")
	}
	return nil
}

type issueListFiltered interface{ issueListFilters() IssueFiltersV2 }

func (filters IssueFiltersV2) issueListFilters() IssueFiltersV2 { return filters }

func listsCheckIns(ctx context.Context) bool {
	decoded, ok := ctx.Value(core.V2RequestKey{}).(*core.V2Request)
	if !ok {
		return false
	}
	listed, ok := decoded.Query.(issueListFiltered)
	return ok && slices.Contains(listed.issueListFilters().Include, "check_in")
}

func (s *Server) fillIssueListCheckIns(ctx context.Context, q core.Queryer, items []issueListItemV2) error {
	keys := make([]string, len(items))
	for index := range items {
		keys[index] = items[index].Key
	}
	views, err := s.IssueCheckIns(ctx, q, keys)
	if err != nil {
		return err
	}
	for index := range items {
		if items[index].CheckIn, err = CheckInMember(views, items[index].Key); err != nil {
			return err
		}
	}
	return nil
}
