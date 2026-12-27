package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWorkerSessionPublication(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"first_project", "roster", "person", "group", "join", "owner", "fill", "private"} {
		t.Run(change, func(t *testing.T) {
			workerSessionRace(t, change, "full")
		})
	}
}

func workerSessionRace(t *testing.T, change, membership string) {
	t.Helper()
	for _, order := range []string{"writer_first", "publication_first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			w := newCommandWitness(t)
			client := workerTLSClientFor(t, w.server)
			const tied = "crew@d.example"
			const session = "ses_ferry"
			const group = "ferry-crew"
			by := model.BrowserActor(commandWitnessBob)
			seedMember(t, w.db, w.server.deps, tied, membership, "")
			s7Exec(t, w.db, `insert into projects (key, name, default_assignee, owner)
				values ('PIER', 'Pier', $1, $1), ('COVE', 'Cove', $1, $1)`, commandWitnessBob)
			if change != "private" {
				s7Exec(t, w.db, `update projects set visibility = 'private' where key = 'COVE'`)
			}
			s7Exec(t, w.db, `insert into session_projects_filled default values on conflict do nothing`)
			if change == "roster" || change == "first_project" {
				s7Exec(t, w.db, `insert into route_roster (answered, sessions, sent_at, expires_at)
					values (true, '[{"session_id":"ses_ferry","projects":["PIER"]}]', now(), now()+interval '1 hour')
					on conflict (id) do update set sessions=excluded.sessions, expires_at=excluded.expires_at`)
			} else if change != "private" {
				s7Exec(t, w.db, `insert into session_projects (session_id, project_key) values ($1, 'PIER')`, session)
			}
			put := func(tx pgx.Tx, people ...string) error {
				_, _, err := access.PutGroup(ctx, tx, w.server.deps.Events, group, commandWitnessBob, people, by)
				return err
			}
			grant := func(tx pgx.Tx, kind, name string) error {
				lockGroup := ""
				if kind == access.PrincipalGroup {
					lockGroup = name
				}
				if _, err := access.LockForAccessWrite(ctx, tx, "COVE", lockGroup, ""); err != nil {
					return err
				}
				_, _, err := access.AddPrincipal(ctx, tx, w.server.deps.Events, "COVE", kind, name, by)
				return err
			}
			if change == "group" {
				accessWrite(t, w.db, "make the group", func(tx pgx.Tx) error { return put(tx, tied) })
			}
			if change == "join" {
				accessWrite(t, w.db, "make the group", func(tx pgx.Tx) error { return put(tx) })
				accessWrite(t, w.db, "grant the empty group", func(tx pgx.Tx) error { return grant(tx, access.PrincipalGroup, group) })
			}
			if change == "owner" {
				accessWrite(t, w.db, "grant the new owner", func(tx pgx.Tx) error { return grant(tx, access.PrincipalPerson, tied) })
			}
			mutate := func(tx pgx.Tx) error {
				switch change {
				case "person":
					return grant(tx, access.PrincipalPerson, tied)
				case "group":
					return grant(tx, access.PrincipalGroup, group)
				case "join":
					return put(tx, tied)
				case "owner":
					return access.TieSession(ctx, tx, session, tied)
				case "first_project":
					_, err := tx.Exec(ctx, `insert into session_projects (session_id, project_key) values ($1, 'COVE')`, session)
					return err
				case "roster":
					_, err := tx.Exec(ctx, `update route_roster set sessions = '[]'`)
					return err
				case "fill":
					_, err := tx.Exec(ctx, `delete from session_projects_filled`)
					return err
				default:
					_, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = 'COVE'`)
					return err
				}
			}
			queue := func(person http.Handler, words string) *agentwire.ClaimedRun {
				id := s7CreatedRun(t, dispatchRequest(t, person, http.MethodPost, commandBarRuns, goingRunInput{Words: words}, ""))
				return s7Claim(t, client, id, "ferry")
			}
			run := queue(w.alice, "Read the ferry schedule")
			tool, path := agentwire.ReadRoster, "/api/v1/agents/"+session
			if change == "person" || change == "group" || change == "join" || change == "owner" {
				login := tied
				if change == "owner" {
					login = commandWitnessAlice
				}
				if err := access.TieSession(ctx, w.db.Pool, session, login); err != nil {
					t.Fatal(err)
				}
				var ask string
				if err := w.db.Pool.QueryRow(ctx, `with file as (
					insert into artifacts (session_id, slug, name, kind, created_by)
					values ($1, 'tide', 'tide.md', 'doc', '{"kind":"session","id":"ses_ferry"}') returning id)
					insert into asks (artifact_id, author, question)
					select id, '{"kind":"session","id":"ses_ferry"}', 'Tide times?' from file returning id::text`, session).Scan(&ask); err != nil {
					t.Fatal(err)
				}
				tool, path = agentwire.KindPlan, "/api/v2/asks/"+ask
			}
			if err := recordGoingSources(ctx, w.db.Pool, run.ID, tool, []string{path}, nil); err != nil {
				t.Fatal(err)
			}
			if err := workerTLSText(ctx, client, run, "Accessible before the change"); err != nil {
				t.Fatal(err)
			}
			live := dispatchRequest(t, w.alice, http.MethodGet, commandBarRuns+"/"+run.ID, nil, "")
			requireCommandStatus(t, "read the run while the source is visible", live, http.StatusOK)
			const marker = "Tide times at the pier"
			writer, err := w.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.WithoutCancel(ctx))
			want := 0
			if order == "writer_first" {
				workerTLSRequireWriter(t, change, mutate(writer))
				err = workerTLSPublishWhileLocked(t, ctx, writer, 1, client, run, marker)
			} else {
				s7Exec(t, w.db, `create function hold_ferry_publication() returns trigger language plpgsql as $$
					begin perform pg_advisory_xact_lock(158809); return new; end $$`)
				s7Exec(t, w.db, `create trigger hold_ferry_publication before insert on going_run_events
					for each row when (new.data->>'text' = 'Tide times at the pier') execute function hold_ferry_publication()`)
				gate, err := w.db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback(context.WithoutCancel(ctx))
				if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(158809)`); err != nil {
					t.Fatal(err)
				}
				published := make(chan error, 1)
				go func() { published <- workerTLSText(ctx, client, run, marker) }()
				if early := workerTLSWaitWhileLocked(t, ctx, gate, 1, published); early.answered {
					t.Fatalf("publication bypassed the append barrier: %v", early.err)
				}
				other := queue(w.bob, "Check a different session")
				if err := recordGoingSources(ctx, w.db.Pool, other.ID, agentwire.ReadRoster, []string{"/api/v1/agents/ses_boat"}, nil); err != nil {
					t.Fatal(err)
				}
				s7Exec(t, w.db, `insert into session_projects (session_id, project_key) values ('ses_boat', 'COVE')`)
				if err := workerTLSText(ctx, client, other, "Unrelated publication"); err != nil {
					t.Fatalf("unrelated run was blocked: %v", err)
				}
				pid := writer.Conn().PgConn().PID()
				written := make(chan error, 1)
				go func() {
					if err := mutate(writer); err != nil {
						written <- err
						return
					}
					written <- writer.Commit(ctx)
				}()
				testwait.Until(t, "writer behind publication, not behind test gate", func() (bool, bool) {
					select {
					case err := <-written:
						t.Fatalf("writer crossed the visibility check before publication committed: %v", err)
					default:
					}
					var blocked bool
					if err := gate.QueryRow(ctx, `select exists (select from unnest(pg_blocking_pids($1)) p
						where pg_backend_pid() = any(pg_blocking_pids(p)))`, int64(pid)).Scan(&blocked); err != nil {
						t.Fatal(err)
					}
					return blocked, blocked
				})
				workerTLSRequireWriter(t, "release barrier", gate.Commit(ctx))
				workerTLSRequireWriter(t, "publish", <-published)
				workerTLSRequireWriter(t, change, <-written)
				want = 1
			}
			if want == 1 {
				err = workerTLSText(ctx, client, run, "Post-change private reply")
			}
			workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
			workerTLSRequireRefusalEnd(t, w.db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
			for _, suffix := range []string{"", "/events"} {
				response := dispatchRequest(t, w.alice, http.MethodGet, commandBarRuns+"/"+run.ID+suffix, nil, "")
				body := response.Body.String()
				denied := response.Code == http.StatusNotFound
				if suffix == "/events" {
					denied = response.Code == http.StatusOK && strings.Count(body, "event: ") == 1 && strings.Contains(body, "event: end\n") &&
						strings.Contains(body, agentwire.CodeCallRefused)
				}
				if !denied || strings.Contains(body, marker) || strings.Contains(body, "Accessible before the change") {
					t.Errorf("replay of a withdrawn source at %q returned %d: %s", suffix, response.Code, response.Body)
				}
			}
			var frames string
			if err := w.db.Pool.QueryRow(ctx, `select string_agg(data::text, ' ') from going_run_events where run_id=$1`, run.ID).Scan(&frames); err != nil ||
				!strings.Contains(frames, "Accessible before the change") || strings.Count(frames, marker) != want || strings.Contains(frames, "Post-change private reply") {
				t.Fatalf("published content after access change: %s, error: %v", frames, err)
			}
		})
	}
}
