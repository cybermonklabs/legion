package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

type issueWorkers struct {
	Workers map[claim.Role]json.RawMessage `json:"workers"`
}

func workersInState(body []byte, issue string) (issueWorkers, error) {
	var state struct {
		Issues map[string]issueWorkers `json:"issues"`
	}
	err := json.Unmarshal(body, &state)
	return state.Issues[issue], err
}

func workersInRecord(body []byte, _ string) (issueWorkers, error) {
	var record issueWorkers
	err := json.Unmarshal(body, &record)
	return record, err
}

func seedOverTester(t *testing.T, cfg config.Config, issue string, lingerUntil time.Time, cutoff *time.Time) {
	t.Helper()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until)
		values ($1, $1, $2, 'lingering', 'done', 1, 'done', 'A', 1, $3)`, issue, cfg.Project, lingerUntil); err != nil {
		t.Fatalf("store the lingering issue: %v", err)
	}
	over, err := st.PutClaim(ctx, previousClaim(t, cfg, issue, issue, claim.RoleTester, supervise.StateQueued))
	if err != nil {
		t.Fatalf("store the tester's claim: %v", err)
	}
	if !over {
		t.Fatal("the tester's claim is not over, so its issue's linger does not decide whether a read shows it")
	}
	if _, err := st.Pool().Exec(ctx, `insert into state_publication (project, claims_visible_at) values ($1, $2)`, cfg.Project, cutoff); err != nil {
		t.Fatalf("store the publication cutoff: %v", err)
	}
}

func TestADaemonWithNoDispatchURLShowsOverClaimsByItsOwnClock(t *testing.T) {
	t.Parallel()
	lingerUntil := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	retained := lingerUntil.Add(-time.Minute)
	for _, tc := range []struct {
		name   string
		cutoff *time.Time
	}{
		{"the stored publication cutoff is null", nil},
		{"an earlier run left a publication cutoff", &retained},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			issue := cfg.Project + "-1"
			seedOverTester(t, cfg, issue, lingerUntil, tc.cutoff)
			clock := &heldClock{at: lingerUntil.Add(-time.Microsecond)}
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.clock = clock
			d := startDaemon(t, cfg, o)

			for _, moment := range []struct {
				name    string
				advance time.Duration
				shown   bool
			}{
				{"a microsecond before the linger's end", 0, true},
				{"at the linger's end", time.Microsecond, false},
			} {
				clock.advance(moment.advance)
				for _, read := range []struct {
					name, path string
					workers    func([]byte, string) (issueWorkers, error)
				}{
					{"State", "/legion/v1/state", workersInState},
					{"ObservedState", "/legion/v1/state?view=observed", workersInState},
					{"Record", "/legion/v1/issues/" + issue + "/record", workersInRecord},
				} {
					status, body := d.request(http.MethodGet, read.path, nil, true)
					if status != http.StatusOK {
						t.Fatalf("%s, %s: GET %s = %d %s, want 200", moment.name, read.name, read.path, status, body)
					}
					served, err := read.workers(body, issue)
					if err != nil {
						t.Fatalf("%s, %s: decode %s: %v", moment.name, read.name, body, err)
					}
					if _, shown := served.Workers[claim.RoleTester]; shown != moment.shown {
						t.Errorf("%s, %s shows the tester of the lingering issue: %t, want %t", moment.name, read.name, shown, moment.shown)
					}
				}
			}
		})
	}
}

func TestAPublishedStateReadFailsWithNoPublicationCutoff(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	if _, err := r.pool.Exec(t.Context(), `update state_publication set claims_visible_at = null where project = 'LEGION'`); err != nil {
		t.Fatalf("clear the publication cutoff: %v", err)
	}
	r.readOnly(t, func(ctx context.Context, tx pgx.Tx) {
		for _, read := range []struct {
			name string
			read func() error
		}{
			{"State", func() error {
				_, _, err := r.src.State(ctx, tx)
				return err
			}},
			{"ObservedState", func() error {
				_, err := r.src.ObservedState(ctx, tx)
				return err
			}},
			{"Record", func() error {
				_, err := r.src.Record(ctx, tx, "LEGION-300")
				return err
			}},
		} {
			if err := read.read(); err == nil {
				t.Errorf("%s answered with no publication cutoff, want an error", read.name)
			}
		}
	})
}
