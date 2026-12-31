//go:build unix

package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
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
	by         []string
}

// rollout is two copies that serve, and a new one whose release changes a table that each sign-in reads.
type rollout struct {
	*pathStand
	change laterChange
	// older is the settings of the copies that serve, and settings those of the new one.
	older    []string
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
	counted  map[string]float64
	asked    int
	askedAt  time.Time
	untold   []refusedSignIn
	was      bool
}

func newRollout(t *testing.T, change laterChange, ownDatabase bool, copies int, more ...func(*pathStand, *testing.T) []string) *rollout {
	t.Helper()
	r := &rollout{change: change, reads: &databaseReads{}, older: []string{offersNative, startsOnNative, "BROKER_SWEEP_SECONDS=60", "BROKER_NATS_PATH_POOL_SIZE=2", operatorAndDaemon}}
	r.tables = storetest.URL(t)
	databaseURL, setting := r.tables, "BROKER_DATABASE_URL"
	if ownDatabase {
		databaseURL, setting = storetest.URL(t), config.NATSLoginDatabaseVariable
	}
	r.pathStand = newPathStandOn(t, databaseURL, pathBuild("7s"))
	r.watch = connectTo(t, r.tables)
	if ownDatabase {
		r.older = append(r.older, setting+"="+r.tables)
	}
	for _, settings := range more {
		r.older = append(r.older, settings(r.pathStand, t)...)
	}
	if copies > 0 {
		r.serve(t, copies, r.older)
	}
	r.settings = append(slices.Clone(r.older), setting+"="+r.reads.relay(t, r.tables, 2), laterRelease(t, change))
	return r
}

// serve starts the copies that serve before the new one, and the sessions that sign in.
func (r *rollout) serve(t *testing.T, copies int, settings []string) {
	t.Helper()
	r.start(t, slices.Repeat([][]string{settings}, copies)...)
	r.awaitServing(t, copies)
	for i := range 6 {
		p := r.session(t, fmt.Sprintf("ses_%d", i))
		token, _, problem := p.token(t, r.brokers[0])
		if problem != "" {
			t.Fatalf("the token of %s names the problem %q, want none", p.name, problem)
		}
		r.sessions, r.tokens = append(r.sessions, p), append(r.tokens, token)
	}
}

func (r *rollout) startThird(t *testing.T) {
	t.Helper()
	r.began = time.Now()
	r.third = r.startWaiting(t, r.settings...)
}

func (r *rollout) thirdIsHealthy(t *testing.T) bool {
	t.Helper()
	return isHealthy(t, r.third)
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

// newRefusals names each copy and reason that counted a refusal since the last call.
func (r *rollout) newRefusals(t *testing.T) (by []string) {
	t.Helper()
	if r.counted == nil {
		r.counted = map[string]float64{}
	}
	for i, broker := range slices.DeleteFunc(append(slices.Clone(r.brokers), r.third), func(broker *brokerProcess) bool { return broker == nil }) {
		if len(recordsWith(broker.Log(), "broker metrics listening", nil)) == 0 {
			continue
		}
		for labels, value := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
			name := fmt.Sprintf("copy %d with %s", i+1, labels)
			if strings.Contains(labels, `outcome="refused"`) && value > r.counted[name] {
				by, r.counted[name] = append(by, name), value
			}
		}
	}
	return by
}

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
			r.untold = append(r.untold, refusedSignIn{p.name, began, time.Now(), fmt.Errorf("its token names the path %q", path), []string{fmt.Sprintf("the problem %q", problem)}})
		}
		began = time.Now()
	}
	in := testwait.Receive(t, "the hub's answer to "+p.name, p.signInMeanwhile(token))
	if in.err != nil {
		r.refused = append(r.refused, refusedSignIn{p.name, began, time.Now(), in.err, r.newRefusals(t)})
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

func sessionsAdmitted(t *testing.T, broker *brokerProcess) (count float64) {
	t.Helper()
	for labels, value := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
		if strings.Contains(labels, `kind="session"`) && strings.Contains(labels, `outcome="admitted"`) {
			count += value
		}
	}
	return count
}

func (r *rollout) requireAllServe(t *testing.T) {
	t.Helper()
	copies := append(slices.Clone(r.brokers), r.third)
	before := make([]float64, len(copies))
	for i, broker := range copies {
		before[i] = sessionsAdmitted(t, broker)
	}
	testwait.Eventually(t, "each of the three copies to let a session in", func() bool {
		r.signInOnce(t)
		for i, broker := range copies {
			if sessionsAdmitted(t, broker) == before[i] {
				return false
			}
		}
		return true
	})
}

// askedMeanwhile is one question of watchWaits: its own time says how slow the machine was, and waits that a read of a
// sign-in waited for a lock.
type askedMeanwhile struct {
	began, end time.Time
	waits      bool
}

func (a askedMeanwhile) took() time.Duration { return a.end.Sub(a.began) }

const watchEvery = 20 * time.Millisecond

func (r *rollout) watchWaits(t *testing.T) (ended func() []askedMeanwhile) {
	t.Helper()
	conn := connectTo(t, r.tables)
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	seen := make(chan []askedMeanwhile, 1)
	go func() {
		var asked []askedMeanwhile
		defer func() { seen <- asked }()
		for ctx.Err() == nil {
			one := askedMeanwhile{began: time.Now()}
			testwait.Pause(watchEvery)
			if err := conn.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'relation'
				and (query like '%session_path%' or query like '%session_lists%' or query like '%oauth_%') and query not like 'begin%' and query not like 'alter%')`).Scan(&one.waits); err != nil {
				return
			}
			one.end = time.Now()
			asked = append(asked, one)
		}
	}()
	return func() []askedMeanwhile {
		stop()
		return testwait.Receive(t, "the watch of the locks to end", seen)
	}
}

// slowMachine is the time of one question of watchWaits, most of it a pause of watchEvery, that shows a machine on
// which a read of a sign-in can miss its limit of 200 milliseconds without a lock.
const slowMachine = 100 * time.Millisecond

// requireNobodyKeptOut lets a refusal pass only where a read ran out of its time on a slow machine: the reason says that
// it was a read, no read waited for a lock meanwhile, and the watch's own questions were slow.
func (r *rollout) requireNobodyKeptOut(t *testing.T, asked []askedMeanwhile) {
	t.Helper()
	took := make([]time.Duration, 0, len(asked))
	for _, one := range asked {
		took = append(took, one.took())
	}
	slices.Sort(took)
	if len(took) == 0 {
		t.Fatal("the watch of the locks asked nothing, so this case saw nothing")
	}
	t.Logf("%d sign-ins, %d of them refused, and %d requests for a token, %d of them refused; %s after the third copy's start all three served; the watch's questions took %s in the middle, %s at the 99th percentile and %s at most",
		r.signIns, len(r.refused), r.asked, len(r.untold), time.Since(r.began), took[len(took)/2], took[len(took)*99/100], took[len(took)-1])
	for _, refused := range slices.Concat(r.refused, r.untold) {
		var slowest time.Duration
		behindALock := false
		for _, one := range asked {
			if one.end.After(refused.began) && one.began.Before(refused.end) {
				slowest, behindALock = max(slowest, one.took()), behindALock || one.waits
			}
		}
		aRead := len(refused.by) > 0 && !slices.ContainsFunc(refused.by, func(by string) bool { return !strings.Contains(by, "try_again") })
		say := t.Errorf
		if aRead && !behindALock && slowest >= slowMachine {
			say = t.Logf
		}
		say("%s was refused %s after the third copy's start, after %s, by %q: %v; a read waited for a lock meanwhile: %t; the slowest question of the watch took %s",
			refused.session, refused.began.Sub(r.began), refused.end.Sub(refused.began), refused.by, refused.err, behindALock, slowest)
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
	testwait.WithinPolling(t, ninetySeconds, 50*time.Millisecond, "the only copy to be healthy before the tables are changed", func() bool { return r.thirdIsHealthy(t) })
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

// refusal says why the first copy does not let p in at its one try, and nothing where it does.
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

func silentAt(change laterChange, ownDatabase, after bool, more ...func(*pathStand, *testing.T) []string) func(*testing.T) {
	return func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, change, ownDatabase, 2, more...)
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

// heldBy changes a table that a transaction with statement keeps from the change for longer than a copy waits. The new copy has
// one connection to the login's database, which the change that waits keeps.
func heldBy(change laterChange, statement string) func(*testing.T) {
	return func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, change, true, 2)
		r.settings = append(r.settings, config.NATSLoginDatabaseVariable+"="+r.reads.relay(t, r.tables, 2)+"&pool_max_conns=1")
		release := holdTable(t, r.tables, statement)
		var due time.Time
		holds := true
		r.keepsNobodyOut(t, func() bool {
			if due.IsZero() && strings.Contains(r.third.Log(), `"state":"migrating"`) {
				due = time.Now()
			}
			if holds && !due.IsZero() && time.Since(due) > ninetySeconds {
				release()
				holds = false
			}
			return holds
		})
	}
}

func TestAChangeOfTheTablesKeepsNoSessionOutOnTheLoginsOwnDatabase(t *testing.T) {
	t.Parallel()
	t.Run("1-silent-before-the-change-is-sent", silentAt(loginChange, true, false, (*pathStand).cuts))
	t.Run("1-silent-after-the-change-is-sent", silentAt(loginChange, true, true, (*pathStand).cuts))
}

func TestAChangeThatHasToWaitKeepsNoSessionOutOnTheLoginsOwnDatabase(t *testing.T) {
	t.Parallel()
	t.Run("2-no-database-answers-at-its-address", func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, loginChange, true, 2)
		through, address, database := awayFrom(t, r.tables)
		r.settings = append(r.settings, config.NATSLoginDatabaseVariable+"="+address)
		r.keepsNobodyOut(t, func() bool {
			if time.Since(r.began) < ninetySeconds {
				return true
			}
			through.route(database)
			return false
		})
	})
	t.Run("4-another-transaction-has-read-the-table", heldBy(loginChange, `select from session_path_changes`))
	t.Run("4-another-transaction-has-written-to-the-lists", heldBy(listChange,
		`insert into session_lists (session, id, access, projects, identity, ends_at) values ('ses_elsewhere', 'a-list', 'all', '{}', 'nobody', clock_timestamp() + interval '1 hour')`))
}

func TestAChangeOfTheTablesKeepsNoSessionOutOnTheAuthServicesDatabase(t *testing.T) {
	t.Parallel()
	t.Run("3-the-auth-services-own-database-silent-before", silentAt(loginChange, false, false, (*pathStand).cuts))
	t.Run("3-the-auth-services-own-database-silent-after", silentAt(loginChange, false, true, (*pathStand).cuts))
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
	for name, dueFirst := range map[string]bool{
		"5-the-database-gives-no-answer-and-nobody-else-serves":                       false,
		"5-the-database-gives-no-answer-after-a-change-is-due-and-nobody-else-serves": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRollout(t, loginChange, true, 2)
			release := holdTable(t, r.tables, `select from session_path_changes`)
			if !dueFirst {
				r.reads.goSilent()
			}
			r.startThird(t)
			if dueFirst {
				testwait.Eventually(t, "the change to be due", func() bool { return strings.Contains(r.third.Log(), `"state":"migrating"`) })
				r.reads.goSilent()
			}
			for _, broker := range r.brokers {
				stopBroker(t, broker)
			}
			r.brokers = nil
			r.awaitHealthyAlone(t)
			away := time.Now()
			r.requireOperatorWhile(t, func() bool { return time.Since(away) < 3*time.Second })
			release()
			r.reads.speak()
			back := time.Now()
			r.requireOperatorWhile(t, func() bool { return !r.change.made(t, r.watch) && time.Since(back) < 25*time.Second })
			r.requireSessionsGetIn(t)
		})
	}

	t.Run("6-nobody-else-serves-and-the-table-is-held", func(t *testing.T) {
		t.Parallel()
		r := newRollout(t, loginChange, true, 0)
		release := holdTable(t, r.tables, `select from session_path_changes`)
		r.startThird(t)
		testwait.Pause(3 * time.Second)
		next := r.startWaiting(t, r.settings...)
		r.awaitHealthyAlone(t)
		joined := time.Now()
		r.requireOperatorWhile(t, func() bool { return time.Since(joined) < ninetySeconds })
		if r.change.made(t, r.watch) {
			t.Error("the table was changed while something else held it")
		}
		release()
		r.requireSessionsGetIn(t)
		testwait.Eventually(t, "the copy that started after it to be healthy too", func() bool { return isHealthy(t, next) })
	})
}

func TestTheReleaseBeforeLetsEachNewSessionInAtItsFirstTryOnTheChangedTables(t *testing.T) {
	t.Parallel()
	before := releaseBefore(t)
	for name, change := range map[string]laterChange{"login": loginChange, "lists": listChange, "tokens": tokenChange} {
		t.Run("7-the-release-before-serves-on-the-changed-"+name, func(t *testing.T) {
			r := newRollout(t, change, false, 0)
			r.startThird(t)
			testwait.Eventually(t, "the new release to change the tables and be healthy", func() bool { return r.change.made(t, r.watch) && r.thirdIsHealthy(t) })
			stopBroker(t, r.third)
			r.runs(t, before)
			r.start(t, r.settings)
			testwait.Until(t, "the older release to have prepared the statements of a sign-in, which its first one would else wait for on any table", func() (int, bool) {
				prepared := countRows(t, r.watch, `select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and query ~ 'session_(paths|lists)'`)
				return prepared, prepared >= 2
			})
			for i := range 4 {
				p := r.session(t, fmt.Sprintf("ses_%s_%d", name, i))
				if refusal := r.refusal(t, p); refusal != "" {
					t.Errorf("the release before refuses %s at its first try on the changed tables: %s", p.name, refusal)
				}
			}
		})
	}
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
	for _, stand := range []struct {
		name string
		asks func(t *testing.T, dispatch *projectaccesstest.Server, broker *pgx.Conn)
	}{
		{"without a Dispatch", nil},
		{"while Dispatch answers", func(t *testing.T, _ *projectaccesstest.Server, broker *pgx.Conn) {
			forgotten, err := broker.Exec(t.Context(), `delete from person_standing`)
			if err != nil || forgotten.RowsAffected() != 1 {
				t.Fatalf("%d kept answers were deleted (%v), want 1, since a kept one lets the session in", forgotten.RowsAffected(), err)
			}
		}},
		{"while Dispatch does not answer", func(_ *testing.T, dispatch *projectaccesstest.Server, _ *pgx.Conn) { dispatch.SetStall(time.Minute) }},
	} {
		t.Run(stand.name, func(t *testing.T) {
			t.Parallel()
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			loginURL := storetest.URL(t)
			settings := []string{offersNative, startsOnNative, "BROKER_SWEEP_SECONDS=60", operatorAndDaemon, config.NATSLoginDatabaseVariable + "=" + loginURL}
			dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{project: {Visibility: "public"}}, map[string]string{person: projectaccess.MemberFull})
			if stand.asks != nil {
				dispatch.SetNotHeldUntil(person, time.Now().Add(time.Hour))
				settings = append(settings, "BROKER_HOLD_REQUIRES_DEADLINE=true", "BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
					"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-access-token", []byte(dispatch.Token+"\n")))
			}
			s.start(t, settings)
			p := s.session(t, "ses_reads")
			token, _, _ := p.token(t, s.brokers[0])
			p.admitted(t, token, "native").Close()
			// A copy keeps the keys of the tokens and Dispatch's answer in its memory, so only a new one reads all that a sign-in can read.
			s.start(t, settings)
			if stand.asks != nil {
				stand.asks(t, dispatch, connectTo(t, s.databaseURL))
			}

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
			asked := dispatch.Calls()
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
			if asks := dispatch.Calls() > asked; asks != (stand.asks != nil) {
				t.Fatalf("the sign-in asked Dispatch: %t, want %t", asks, stand.asks != nil)
			}
			for account, name := range map[string]string{pathOperator: "the operator", loginDaemon: "a daemon"} {
				if err := s.connectAccount(t, account); err != nil {
					t.Errorf("%s while each table that storetest.SignInTables does not name is locked = %v", name, err)
				}
			}
		})
	}
}
