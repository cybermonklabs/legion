//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

type rosterTemplate struct{ corpus listseed.Corpus }

var RosterTemplate = &rosterTemplate{}

func rosterSizes() listseed.Sizes {
	few := listseed.Person{Threads: 4, ThreadSessions: 2, IssueMarks: 2, DocumentMarks: 2, ThreadMarks: 2, MessageMarks: 1, AskMarks: 2}
	return listseed.Sizes{
		Sessions: 300, SessionEvents: 100, Asks: 20, IssueComments: 50, IssueEvents: 50, DocumentComments: 50,
		People: []listseed.Person{few, few, few},
	}
}

func (r *rosterTemplate) Open(t *testing.T) (*store.Store, listseed.Corpus) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{Key: "the kept values' roster corpus (rosterSizes)", Fill: r.fill})
	return database, r.corpus
}

func (r *rosterTemplate) fill(ctx context.Context, database *store.Store) error {
	corpus, err := listseed.Seed(ctx, database.Pool, rosterSizes())
	if err != nil {
		return err
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		return fmt.Errorf("analyze the template: %w", err)
	}
	r.corpus = corpus
	return nil
}

func ListenerAnswer(t *testing.T, roster []envoy.Session) string {
	t.Helper()
	encoded, err := json.Marshal(roster)
	if err != nil {
		t.Fatalf("encode the listener's answer: %v", err)
	}
	return string(encoded)
}

const (
	AgentActivityTable = "agent_activity"
	AgentUnreadTable   = "user_agent_unread"
)

const FrozenStoreRoster = `
	insert into route_roster (answered, sessions, sent_at, expires_at, reason, retry_after, reason_sent_at)
	values ($1::boolean, $2::jsonb, $3::timestamptz,
	        case when $1::boolean then $3::timestamptz + make_interval(secs => $4::float8)
	             else now() + make_interval(secs => $5::float8) end,
	        $6::text, $7::text, $3::timestamptz)
	on conflict (id) do update
	set answered = excluded.answered, sessions = excluded.sessions,
	    sent_at = excluded.sent_at, expires_at = excluded.expires_at,
	    reason = excluded.reason, retry_after = excluded.retry_after,
	    reason_sent_at = excluded.reason_sent_at
	where route_roster.sent_at < excluded.sent_at
	returning true`

func ChangedRoster(roster []envoy.Session, label string) []envoy.Session {
	changed := slices.Clone(roster[:len(roster)-7])
	newest := int64(0)
	for index := range changed {
		if index%5 == 0 {
			changed[index].LastSeen += int64(time.Hour / time.Millisecond)
		}
		newest = max(newest, changed[index].LastSeen)
	}
	for k := range 3 {
		changed = append(changed, envoy.Session{
			SessionID: fmt.Sprintf("ses-%s-%d", label, k), Title: "New " + label, Dir: "/work/new", MachineID: "machine-new",
			Host: "host-new", Roles: []string{}, Capabilities: []string{}, LastSeen: newest - int64(k)*1000, State: envoy.StateLive,
		})
	}
	return changed
}

func RequireFillCursorEmpty(t *testing.T, database *store.Store, table string) {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+table).Scan(&rows); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	if rows != 0 {
		t.Fatalf("%s holds %d cursor row(s), want 0 once its fill has ended", table, rows)
	}
}
