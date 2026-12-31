//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func NotifyChannel(t *testing.T, database *store.Store, channel, payload string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `select pg_notify($1, $2)`, channel, payload); err != nil {
		t.Fatalf("pg_notify(%q, %q): %v", channel, payload, err)
	}
}

type DeliveryFreshnessSnapshot struct {
	LastEventAt, LastReconcileAt, LastError string
	Unfetchable                             int
}

type SentFrame struct {
	Frame any
	At    time.Time
}

func SeedHubSettings(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := delivery.PutSettings(t.Context(), database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release / release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
}

func HubPR(n int, merged time.Time) delivery.DeliveryPullRequest {
	opened := merged.Add(-2 * time.Hour)
	return delivery.DeliveryPullRequest{
		Repo: "acme/widgets", Number: n, Title: "feat: change " + strconv.Itoa(n),
		URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(n), Author: "octocat",
		MergedAt: &merged, CreatedAt: &opened,
	}
}

func UpsertPR(t *testing.T, database *store.Store, pr delivery.DeliveryPullRequest) {
	t.Helper()
	if err := delivery.UpsertPullRequest(context.Background(), database.Pool, pr); err != nil {
		t.Fatalf("upsert %s#%d: %v", pr.Repo, pr.Number, err)
	}
}

func GetBody(t *testing.T, handler http.Handler, target string) json.RawMessage {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status = %d, body = %s", target, response.Code, response.Body.String())
	}
	return json.RawMessage(response.Body.Bytes())
}

func withoutComputedAt(t *testing.T, body json.RawMessage) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	delete(decoded, "computed_at")
	if measures, ok := decoded["measures"].(map[string]any); ok {
		delete(measures, "computed_at")
	}
	if numbers, ok := decoded["telemetry"].(map[string]any); ok {
		delete(numbers, "window")
	}
	return decoded
}

func RequireSameBody(t *testing.T, what string, got, want json.RawMessage) {
	t.Helper()
	if g, w := withoutComputedAt(t, got), withoutComputedAt(t, want); !reflect.DeepEqual(g, w) {
		t.Fatalf("%s: the live body differs from a fresh read's:\nlive:  %s\nfresh: %s", what, got, want)
	}
}

func TerminateListener(t *testing.T, database *store.Store, dials *ListenerDials) {
	t.Helper()
	round := 0
	testwait.Until(t, "a round that finds no backend of the listener's to end while no dial of it is under way (what the last round found)", func() (string, bool) {
		defer func() { round++ }()
		conns, settled := dials.settled()
		pids := pidsOf(conns)
		var ended []int32
		if err := database.Pool.QueryRow(context.Background(), `
			with listener as materialized (
				select pid from pg_stat_activity where pid = any($1) and datname = current_database()
			)
			select coalesce(array_agg(pid), '{}') from listener where pg_terminate_backend(pid)
		`, pids).Scan(&ended); err != nil {
			t.Fatalf("terminate the listener's backend: ended %v, err %v", ended, err)
		}
		if len(ended) == 0 {
			if round == 0 {
				t.Fatalf("terminate the listener's backend: none of the %d connections it dialed (%v) is connected", len(pids), pids)
			}
			return fmt.Sprintf("round %d ended no backend, a dial under way: %t", round, !settled), settled
		}
		testwait.Until(t, fmt.Sprintf("the listener's terminated backends %v to leave pg_stat_activity (how many are still there)", ended), func() (int, bool) {
			var left int
			if err := database.Pool.QueryRow(context.Background(),
				`select count(*) from pg_stat_activity where pid = any($1)`, ended).Scan(&left); err != nil {
				t.Fatalf("read whether the listener's backend has exited: %v", err)
			}
			return left, left == 0
		})
		return fmt.Sprintf("round %d ended backends %v", round, ended), false
	})
}

type ListenerDials struct {
	mu       sync.Mutex
	conns    []*pgx.Conn
	inFlight int
}

func (l *ListenerDials) Wrap(dial func(context.Context) (*pgx.Conn, error)) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		l.mu.Lock()
		l.inFlight++
		l.mu.Unlock()
		conn, err := dial(ctx)
		l.mu.Lock()
		defer l.mu.Unlock()
		l.inFlight--
		if err == nil {
			l.conns = append(l.conns, conn)
		}
		return conn, err
	}
}

func (l *ListenerDials) Dialed() []*pgx.Conn {
	conns, _ := l.settled()
	return conns
}

func (l *ListenerDials) settled() ([]*pgx.Conn, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.conns), l.inFlight == 0
}

func (l *ListenerDials) Pids() []int32 { return pidsOf(l.Dialed()) }

func pidsOf(conns []*pgx.Conn) []int32 {
	pids := make([]int32, 0, len(conns))
	for _, conn := range conns {
		pids = append(pids, int32(conn.PgConn().PID()))
	}
	return pids
}

func WaitListening(t *testing.T, database *store.Store, what string, dials *ListenerDials) {
	t.Helper()
	testwait.Until(t, what+" (how many of its backends hold one)", func() (int, bool) {
		pids := dials.Pids()
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from pg_stat_activity where pid = any($1) and (query like 'listen %' or query = '-- ping')`, pids,
		).Scan(&count); err != nil {
			t.Fatalf("count the backends of %s: %v", what, err)
		}
		return count, count > 0
	})
}

func Acquires(database *store.Store) int64 {
	var acquires int64
	for _, pool := range storetest.SharedPoolStats(database) {
		acquires += pool.AcquireCount()
	}
	return acquires
}

func LegionBodyProject(t *testing.T, body json.RawMessage) string {
	t.Helper()
	var shape struct {
		Project string `json:"project"`
	}
	if err := json.Unmarshal(body, &shape); err != nil {
		t.Fatalf("read the board body's project: %v", err)
	}
	return shape.Project
}
