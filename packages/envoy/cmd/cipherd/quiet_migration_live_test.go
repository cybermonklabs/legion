//go:build unix

package main

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

type laterChange struct{ list, table, sql string }

func (c laterChange) made(t *testing.T, conn *pgx.Conn) bool {
	t.Helper()
	return countRows(t, conn, `select count(*) from pg_attribute where attrelid = to_regclass($1) and attname = 'example'`, c.table) == 1
}

var (
	loginChange = laterChange{"login", "session_path_changes", "alter table session_path_changes add column example text"}
	listChange  = laterChange{"login", "session_lists", "alter table session_lists add column example text"}
	tokenChange = laterChange{"broker", "oauth_access_tokens", "alter table oauth_access_tokens add column example text"}
)

func laterRelease(t *testing.T, changes ...laterChange) string {
	t.Helper()
	dir := t.TempDir()
	for _, change := range changes {
		if err := os.MkdirAll(filepath.Join(dir, change.list), 0o755); err != nil {
			t.Fatal(err)
		}
		text := change.sql
		if change.list == "broker" {
			text = pgmigrate.OneQueryMarker + "\n" + text
		}
		if err := os.WriteFile(filepath.Join(dir, change.list, "9001_example.up.sql"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return "CIPHER_TEST_LATER_MIGRATIONS=" + dir
}

type refusedSignIn struct {
	session    string
	began, end time.Time
	err        error
}

// rollout is two copies that serve, and a new one whose release changes a table that each sign-in reads.
type rollout struct {
	*pathStand
	change   laterChange
	settings []string
	tables   string
	watch    *pgx.Conn
	reads    *databaseReads
	third    *brokerProcess
	began    time.Time

	sessions []pathSession
	tokens   []string
	signIns  int
	refused  []refusedSignIn
	asked    int
	askedAt  time.Time
	untold   []refusedSignIn
	was      bool
}

func newRollout(t *testing.T, change laterChange, ownDatabase bool, copies int) *rollout {
	t.Helper()
	r := &rollout{change: change, reads: &databaseReads{}, settings: []string{offersNative, startsOnNative, "BROKER_SWEEP_SECONDS=60", "BROKER_NATS_PATH_POOL_SIZE=2", operatorAndDaemon}}
	r.tables = storetest.URL(t)
	databaseURL, setting := r.tables, "BROKER_DATABASE_URL"
	if ownDatabase {
		databaseURL, setting = storetest.URL(t), config.NATSLoginDatabaseVariable
	}
	r.pathStand = newPathStandOn(t, databaseURL, pathBuild("7s"))
	r.watch = connectTo(t, r.tables)
	if ownDatabase {
		r.settings = append(r.settings, setting+"="+r.tables)
	}
	if copies > 0 {
		r.start(t, slices.Repeat([][]string{r.settings}, copies)...)
		for i := range 6 {
			p := r.session(t, fmt.Sprintf("ses_%d", i))
			token, _, problem := p.token(t, r.brokers[0])
			if problem != "" {
				t.Fatalf("the token of %s names the problem %q, want none", p.name, problem)
			}
			r.sessions, r.tokens = append(r.sessions, p), append(r.tokens, token)
		}
	}
	r.settings = append(r.settings, setting+"="+r.reads.relay(t, r.tables, 2), laterRelease(t, change))
	return r
}

func (r *rollout) startThird(t *testing.T) {
	t.Helper()
	r.began = time.Now()
	r.third = startBroker(t, brokerOptions{Binary: r.binary, Env: slices.Concat(r.env, r.settings), NoWaitForListening: true})
}

func (r *rollout) thirdIsHealthy(t *testing.T) bool {
	t.Helper()
	select {
	case <-r.third.Exited:
		t.Fatalf("the third copy ended:\n%s", r.third.Log())
	default:
	}
	addr, _, listens := listeningIn(r.third.Log())
	return listens && statusOf(t, http.MethodGet, "http://"+addr+"/healthz") == http.StatusOK
}

func decisions(t *testing.T, broker *brokerProcess, outcome string) (count float64, reasons []string) {
	t.Helper()
	if len(recordsWith(broker.Log(), "broker metrics listening", nil)) == 0 {
		return 0, nil
	}
	for labels, value := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
		if value > 0 && strings.Contains(labels, `outcome="`+outcome+`"`) {
			count += value
			reasons = append(reasons, fmt.Sprintf("%s %v", labels, value))
		}
	}
	return count, reasons
}

// betweenTokens keeps the requests to each of two copies below the two a second of api.DefaultTokenLimit.
const betweenTokens = 300 * time.Millisecond

// signInOnce signs a session in as a new one: it has no stored path, so its sign-in reads the changes too.
// Where the lists of projects are changed, the sessions also ask for tokens, each of which reads a list.
func (r *rollout) signInOnce(t *testing.T) {
	t.Helper()
	p, token := r.sessions[r.signIns%len(r.sessions)], r.tokens[r.signIns%len(r.sessions)]
	r.signIns++
	if _, err := r.watch.Exec(t.Context(), `delete from session_paths where session = $1`, p.name); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if r.change == listChange && time.Since(r.askedAt) > betweenTokens {
		r.asked++
		r.askedAt = began
		if _, path, problem := p.token(t, r.brokers[r.asked%len(r.brokers)]); path != "native" || problem != "" {
			r.untold = append(r.untold, refusedSignIn{p.name, began, time.Now(), fmt.Errorf("its token names the path %q and the problem %q", path, problem)})
		}
		began = time.Now()
	}
	in := testwait.Receive(t, "the hub's answer to "+p.name, p.signInMeanwhile(token))
	if in.err != nil {
		r.refused = append(r.refused, refusedSignIn{p.name, began, time.Now(), in.err})
		return
	}
	in.conn.Close()
}

// betweenSignIns leaves the machine to the other cases, and is short beside each wait that refuses a sign-in.
const betweenSignIns = 20 * time.Millisecond

func (r *rollout) signInWhile(t *testing.T, goes func() bool) {
	t.Helper()
	for goes() {
		r.signInOnce(t)
		refused, _ := decisions(t, r.third, "refused")
		healthy := r.thirdIsHealthy(t)
		if !healthy && refused > 0 {
			t.Fatalf("the third copy refused %v sign-ins %s after its start, before it was ready", refused, time.Since(r.began))
		}
		if healthy && !r.was && !r.change.made(t, r.watch) {
			t.Fatalf("the third copy says that it is ready %s after its start, before %s is changed:\n%s", time.Since(r.began), r.change.table, r.third.Log())
		}
		r.was = r.was || healthy
		testwait.Pause(betweenSignIns)
	}
}

func (r *rollout) requireAllServe(t *testing.T) {
	t.Helper()
	copies := append(slices.Clone(r.brokers), r.third)
	before := make([]float64, len(copies))
	for i, broker := range copies {
		before[i], _ = decisions(t, broker, "admitted")
	}
	testwait.Eventually(t, "each of the three copies to let a session in", func() bool {
		r.signInOnce(t)
		for i, broker := range copies {
			if admitted, _ := decisions(t, broker, "admitted"); admitted == before[i] {
				return false
			}
		}
		return true
	})
}

// watchWaits records when a read of a sign-in has waited for a lock for 100 milliseconds, half of the time
// that it has. A sign-in that is refused without such a wait met a slow machine.
func (r *rollout) watchWaits(t *testing.T) (ended func() []time.Time) {
	t.Helper()
	conn := connectTo(t, r.tables)
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	seen := make(chan []time.Time, 1)
	go func() {
		var waits []time.Time
		defer func() { seen <- waits }()
		for ctx.Err() == nil {
			var waiting bool
			if conn.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'relation'
				and (query like '%session_path%' or query like '%session_lists%' or query like '%oauth_%') and query not like 'begin%' and query not like 'alter%'
				and clock_timestamp() - query_start > interval '100 milliseconds')`).Scan(&waiting) == nil && waiting {
				waits = append(waits, time.Now())
			}
			testwait.Pause(20 * time.Millisecond)
		}
	}()
	return func() []time.Time {
		stop()
		return testwait.Receive(t, "the watch of the locks to end", seen)
	}
}

func (r *rollout) requireNobodyKeptOut(t *testing.T, waits []time.Time) {
	t.Helper()
	behind := 0
	for _, refused := range slices.Concat(r.refused, r.untold) {
		if slices.ContainsFunc(waits, func(at time.Time) bool { return at.After(refused.began) && at.Before(refused.end) }) {
			behind++
			if behind == 1 {
				t.Errorf("%s was refused %s after the third copy's start, while a read of its sign-in waited for a lock: %v", refused.session, refused.began.Sub(r.began), refused.err)
			}
			continue
		}
		t.Logf("%s was refused after %s with no read behind a lock: %v", refused.session, refused.end.Sub(refused.began), refused.err)
	}
	const slowSignIns = 3
	byThird, reasons := decisions(t, r.third, "refused")
	t.Logf("%d sign-ins, %d of them refused, and %d requests for a token, %d of them refused, %d of all these behind a lock; the third copy refused %v; %s after its start all three served",
		r.signIns, len(r.refused), r.asked, len(r.untold), behind, reasons, time.Since(r.began))
	if byOthers := float64(len(r.refused)) - byThird; byThird > byOthers+slowSignIns {
		t.Errorf("the third copy refused %v sign-ins after it was ready, and the two others %v, so that is no slow machine: %q\n%s", byThird, byOthers, reasons, r.third.Log())
	}
}

func (r *rollout) keepsNobodyOut(t *testing.T, during func() (goes bool)) {
	t.Helper()
	waits := r.watchWaits(t)
	r.startThird(t)
	r.signInWhile(t, func() bool { return during() || !r.was })
	r.requireAllServe(t)
	r.requireNobodyKeptOut(t, waits())
	if !r.change.made(t, r.watch) {
		t.Errorf("all three copies serve, and %s is not changed", r.change.table)
	}
}

func (r *rollout) requireOperatorWhile(t *testing.T, goes func() bool) {
	t.Helper()
	for goes() {
		if !r.thirdIsHealthy(t) {
			t.Fatalf("the only copy stopped to be healthy %s after its start:\n%s", time.Since(r.began), r.third.Log())
		}
		if err := r.connectAccount(t, pathOperator); err != nil {
			t.Fatalf("the hub refused the operator %s after the only copy's start: %v", time.Since(r.began), err)
		}
		testwait.Pause(betweenSignIns)
	}
}

func (r *rollout) awaitHealthyAlone(t *testing.T) {
	t.Helper()
	testwait.WithinPolling(t, 25*time.Second, 50*time.Millisecond, "the only copy to be healthy before the tables are changed", func() bool { return r.thirdIsHealthy(t) })
	if r.change.made(t, r.watch) {
		t.Fatal("the tables were changed before the only copy was healthy, so this case saw nothing")
	}
}

func (r *rollout) requireSessionsGetIn(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the only copy to change the tables", func() bool { return r.change.made(t, r.watch) })
	r.third.AwaitListening(t)
	r.brokers = []*brokerProcess{r.third}
	p := r.session(t, "ses_after")
	testwait.Eventually(t, "a session to get in after the change", func() bool {
		token, _, problem := p.token(t, r.third)
		if problem != "" {
			return false
		}
		conn, err := p.signIn(token)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	})
}

// refusal says why the first copy does not let p in, and nothing where it does.
func (r *rollout) refusal(t *testing.T, p pathSession) string {
	t.Helper()
	token, path, problem := p.token(t, r.brokers[0])
	if path != "native" || problem != "" {
		return fmt.Sprintf("the problem %q: %v", problem, recordsWith(r.brokers[0].Log(), "broker: a token request could not be told its session's mail path", nil))
	}
	conn, err := p.signIn(token)
	if err != nil {
		return err.Error()
	}
	conn.Close()
	return ""
}

const silenceLasts = 16 * time.Second

func silentAt(change laterChange, ownDatabase, after bool) func(*testing.T) {
	return func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, change, ownDatabase, 2)
		silent := r.reads.goSilentAt(change.sql, after)
		var wentSilent time.Time
		spoke := false
		r.keepsNobodyOut(t, func() bool {
			select {
			case <-silent:
				wentSilent, silent = time.Now(), nil
			default:
			}
			if !spoke && !wentSilent.IsZero() && time.Since(r.began) > silenceLasts {
				r.reads.speak()
				spoke = true
			}
			return !spoke
		})
		if took := time.Since(wentSilent); took > 2*time.Minute {
			t.Errorf("all three copies served %s after the third one's connections went silent, want 2 minutes at most", took)
		}
	}
}

// heldBy changes a table that a transaction with statement keeps from the change for 10 seconds.
func heldBy(change laterChange, statement string) func(*testing.T) {
	return func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, change, true, 2)
		holder, err := connectTo(t, r.tables).Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := holder.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
		var due time.Time
		holds := true
		r.keepsNobodyOut(t, func() bool {
			if due.IsZero() && strings.Contains(r.third.Log(), `"state":"migrating"`) {
				due = time.Now()
			}
			if holds && !due.IsZero() && time.Since(due) > 10*time.Second {
				if err := holder.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				holds = false
			}
			return holds
		})
	}
}

func TestAChangeOfTheTablesKeepsNoSessionOutOnTheLoginsOwnDatabase(t *testing.T) {
	t.Parallel()
	t.Run("1-silent-before-the-change-is-sent", silentAt(loginChange, true, false))
	t.Run("1-silent-after-the-change-is-sent", silentAt(loginChange, true, true))
}

func TestAChangeThatHasToWaitKeepsNoSessionOutOnTheLoginsOwnDatabase(t *testing.T) {
	t.Parallel()
	t.Run("2-silent-before-it-says-whether-a-change-is-due", func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, loginChange, true, 2)
		first := r.reads.hold()
		r.keepsNobodyOut(t, func() bool { return false })
		testwait.Receive(t, "the third copy's first connection to go silent", first.process)
	})
	t.Run("4-another-transaction-has-read-the-table", heldBy(loginChange, `select from session_path_changes`))
	t.Run("4-another-transaction-has-written-to-the-lists", heldBy(listChange,
		`insert into session_lists (session, id, access, projects, identity, ends_at) values ('ses_elsewhere', 'a-list', 'all', '{}', 'nobody', clock_timestamp() + interval '1 hour')`))
}

func TestAChangeOfTheTablesKeepsNoSessionOutOnTheAuthServicesDatabase(t *testing.T) {
	t.Parallel()
	t.Run("3-the-auth-services-own-database-silent-before", silentAt(loginChange, false, false))
	t.Run("3-the-auth-services-own-database-silent-after", silentAt(loginChange, false, true))
}

func TestAChangeOfTheTokensKeepsNoSessionOutOnTheAuthServicesDatabase(t *testing.T) {
	t.Parallel()
	t.Run("3-the-tokens-silent-before", silentAt(tokenChange, false, false))
	t.Run("3-the-tokens-silent-after", silentAt(tokenChange, false, true))
}

func TestAChangeOfTheListsKeepsNoSessionOutOnTheAuthServicesDatabase(t *testing.T) {
	t.Parallel()
	t.Run("3-the-lists-silent-before", silentAt(listChange, false, false))
	t.Run("3-the-lists-silent-after", silentAt(listChange, false, true))
}

func TestAChangeOfTheTablesKeepsNoSessionOutOfALoneOrAnOlderCopy(t *testing.T) {
	t.Parallel()
	t.Run("5-the-database-gives-no-answer-and-nobody-else-serves", func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, loginChange, true, 2)
		for _, broker := range r.brokers {
			stopBroker(t, broker)
		}
		r.brokers = nil
		r.reads.goSilent()
		r.startThird(t)
		r.awaitHealthyAlone(t)
		away := time.Now()
		r.requireOperatorWhile(t, func() bool { return time.Since(away) < 3*time.Second })
		r.reads.speak()
		back := time.Now()
		r.requireOperatorWhile(t, func() bool { return !r.change.made(t, r.watch) && time.Since(back) < 20*time.Second })
		r.requireSessionsGetIn(t)
	})

	t.Run("6-nobody-else-serves-and-the-table-is-held", func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, loginChange, true, 0)
		holder, err := connectTo(t, r.tables).Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := holder.Exec(t.Context(), `lock table session_path_changes in access share mode`); err != nil {
			t.Fatal(err)
		}
		held := time.Now()
		r.startThird(t)
		r.awaitHealthyAlone(t)
		r.requireOperatorWhile(t, func() bool { return time.Since(held) < 30*time.Second })
		if r.change.made(t, r.watch) {
			t.Error("the table was changed while something else held it")
		}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		r.requireSessionsGetIn(t)
	})

	t.Run("7-the-release-before-serves-on-the-changed-tables", func(t *testing.T) {
		t.Parallel()
		before := releaseBefore(t)
		for name, change := range map[string]laterChange{"login": loginChange, "lists": listChange, "tokens": tokenChange} {
			r := newRollout(t, change, false, 0)
			r.startThird(t)
			testwait.Eventually(t, "the new release to change the tables and be healthy", func() bool { return r.change.made(t, r.watch) && r.thirdIsHealthy(t) })
			stopBroker(t, r.third)
			r.brokers, r.binary = nil, before
			r.start(t, r.settings)
			for i := range 4 {
				p := r.session(t, fmt.Sprintf("ses_%s_%d", name, i))
				for asked := time.Now(); ; testwait.Pause(2 * time.Second) {
					refusal := r.refusal(t, p)
					if refusal == "" {
						break
					}
					if time.Since(asked) > 10*time.Second {
						t.Fatalf("the release before keeps %s out on the changed tables: %s", p.name, refusal)
					}
				}
			}
		}
	})
}

func TestAStartWhoseReadOfItsOwnDatabaseGoesSilentGoesOn(t *testing.T) {
	t.Parallel()
	reads := &databaseReads{}
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	first := reads.hold("select", "connection_label_key")
	s.start(t, []string{offersNative, startsOnNative, "BROKER_DATABASE_URL=" + reads.relay(t, s.databaseURL, 0)})
	testwait.Receive(t, "the read of the labels' key to go silent", first.process)
	s.session(t, "ses_new").requireAdmittedOn(t, "native")
}

// releaseBeforeCommit is main's commit before a change of the login's tables was one query.
const releaseBeforeCommit = "f6c7bb2859f81f891d4209bfe5842c6e2fa7d580"

func releaseBefore(t *testing.T) string {
	t.Helper()
	build := pathBuild("7s")
	build.Name = "cipherd-" + releaseBeforeCommit
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared {
		into := t.TempDir()
		archive := filepath.Join(into, "source.tar")
		repository := cmp.Or(os.Getenv("ENVOY_TEST_REPOSITORY"), "../../../..")
		for _, command := range [][]string{
			{"git", "-C", repository, "archive", "--output=" + archive, releaseBeforeCommit + ":packages/envoy"},
			{"tar", "-xf", archive, "-C", into},
		} {
			if out, err := exec.CommandContext(testwait.Context(t), command[0], command[1:]...).CombinedOutput(); err != nil {
				t.Fatalf("%q: %v: %s; a checkout without that commit needs git fetch origin %s, and a copy of one ENVOY_TEST_REPOSITORY, the checkout", command, err, out, releaseBeforeCommit)
			}
		}
		build.Dir = filepath.Join(into, "cmd/cipherd")
	}
	return cmdtest.BuildCommand(t, build)
}

func TestASignInReadsNoOtherTableOfTheAuthServicesDatabase(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	loginURL := storetest.URL(t)
	s.start(t, []string{offersNative, startsOnNative, "BROKER_SWEEP_SECONDS=60", operatorAndDaemon, config.NATSLoginDatabaseVariable + "=" + loginURL})
	p := s.session(t, "ses_reads")
	token, _, _ := p.token(t, s.brokers[0])
	p.admitted(t, token, "native").Close()

	holder := connectTo(t, s.databaseURL)
	held, err := holder.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.WithoutCancel(t.Context())) }()
	var others string
	if err := held.QueryRow(t.Context(), `select string_agg(format('%I', tablename), ', ') from pg_tables where schemaname = current_schema() and tablename <> all ($1)`, storetest.SignInTables).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(t.Context(), `lock table `+others+` in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	watch := connectTo(t, s.databaseURL)
	if _, err := connectTo(t, loginURL).Exec(t.Context(), `delete from session_paths`); err != nil {
		t.Fatal(err)
	}
	in := p.signInMeanwhile(token)
	testwait.Pause(150 * time.Millisecond)
	var waiting string
	if err := watch.QueryRow(t.Context(), `select coalesce(string_agg(format('%s by %s', l.relation::regclass, a.query), '; '), '') from pg_locks l join pg_stat_activity a using (pid)
		where not l.granted and l.locktype = 'relation' and a.datname = current_database()`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	answer := testwait.Receive(t, "the hub's answer to a sign-in while each table that it does not read is locked", in)
	if answer.err != nil {
		t.Fatalf("a sign-in while each table that storetest.SignInTables does not name is locked = %v; these reads waited: %s", answer.err, waiting)
	}
	answer.conn.Close()
	for account, name := range map[string]string{pathOperator: "the operator", loginDaemon: "a daemon"} {
		if err := s.connectAccount(t, account); err != nil {
			t.Errorf("%s while each table that storetest.SignInTables does not name is locked = %v", name, err)
		}
	}
}
