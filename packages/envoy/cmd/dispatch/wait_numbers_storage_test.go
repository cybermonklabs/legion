//go:build twobuild

package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const waitDrainEvery = 250 * time.Millisecond

const waitStatusRepeated = "status repeated"

const (
	waitStoredOnce   = "stored once"
	waitStoredAgain  = "stored more than once"
	waitStoredAstray = "stored an effect of another kind or issue"
	waitUnfinished   = "unfinished after the drain"
	waitRefused      = "refused with EDIT_QUEUE_FULL and not stored"
	waitMissing      = "answered as a success and not stored"
	waitUnresolved   = "not stored, with no definitive refusal"
)

var waitVerdicts = []string{waitStoredOnce, waitStoredAgain, waitStoredAstray, waitUnfinished, waitRefused, waitMissing, waitUnresolved}

func installWaitAudit(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create table if not exists public.wait_numbers_marks (
			xact xid8 not null,
			key text not null,
			login text not null,
			path text not null,
			marked_at timestamptz not null default clock_timestamp()
		);
		create table if not exists public.wait_numbers_effects (
			xact xid8 not null,
			effect text not null,
			issue_key text,
			target text not null
		);
		truncate public.wait_numbers_marks, public.wait_numbers_effects;
		grant select, insert on public.wait_numbers_marks, public.wait_numbers_effects to public;
		create or replace function public.wait_numbers_mark() returns trigger language plpgsql as $mark$
		begin
			insert into public.wait_numbers_marks (xact, key, login, path)
			values (pg_current_xact_id(), new.idempotency_key, new.login, new.path);
			return null;
		end
		$mark$;
		create or replace function public.wait_numbers_effect() returns trigger language plpgsql as $effect$
		declare
			effect_name text := tg_argv[0];
			owner_key text;
			written text;
		begin
			if effect_name = 'edit' then
				select a.issue_key into owner_key from public.artifacts a where a.id = new.artifact_id;
				written := format('%s v%s', new.artifact_id, new.version);
			elsif effect_name = 'status' then
				owner_key := new.key;
				written := format('%s to %s', old.status, new.status);
				if old.status = new.status then
					effect_name := '`+waitStatusRepeated+`';
				end if;
			else
				owner_key := new.issue_key;
				written := new.id::text;
			end if;
			insert into public.wait_numbers_effects (xact, effect, issue_key, target)
			values (pg_current_xact_id(), effect_name, owner_key, written);
			return null;
		end
		$effect$;
		create or replace trigger wait_numbers_mark after update of committed_at on public.request_keys
			for each row when (new.committed_at is not null) execute function public.wait_numbers_mark();
		create or replace trigger wait_numbers_effect after insert on public.comments
			for each row execute function public.wait_numbers_effect('comment');
		create or replace trigger wait_numbers_effect after insert on public.asks
			for each row execute function public.wait_numbers_effect('ask');
		create or replace trigger wait_numbers_effect after insert on public.doc_updates
			for each row when (new.content_changed) execute function public.wait_numbers_effect('edit');
		create or replace trigger wait_numbers_effect after update of status on public.issues
			for each row execute function public.wait_numbers_effect('status');
	`); err != nil {
		t.Fatalf("install the storage audit: %v", err)
	}
}

type waitClaim struct {
	key, login string
	inFlight   bool
}

func readWaitClaims(ctx context.Context, database *store.Store, keys []string) ([]waitClaim, error) {
	rows, err := database.Pool.Query(ctx, `
		select idempotency_key, login, status is null and leased_at is not null
		from public.request_keys where idempotency_key = any($1::text[])`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the claims of the recorded keys: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (waitClaim, error) {
		var claim waitClaim
		err := row.Scan(&claim.key, &claim.login, &claim.inFlight)
		return claim, err
	})
}

func drainWaitClaims(ctx, drain context.Context, database *store.Store, keys []string) ([]waitClaim, error) {
	for idle := 0; ; {
		claims, err := readWaitClaims(ctx, database, keys)
		if err != nil {
			return nil, err
		}
		idle++
		if slices.ContainsFunc(claims, func(claim waitClaim) bool { return claim.inFlight }) {
			idle = 0
		}
		if idle == 2 || clock.Real().Sleep(drain, waitDrainEvery) != nil {
			return claims, nil
		}
	}
}

type waitEffect struct {
	xact, key, path       string
	logins                []string
	markedAt              time.Time
	effect, issue, target string
}

func (e waitEffect) String() string {
	return fmt.Sprintf("%s %s on %s in transaction %s", e.effect, e.target, e.issue, e.xact)
}

func (e waitEffect) stores() bool { return e.effect != "" && e.effect != waitStatusRepeated }

func readWaitEffects(ctx context.Context, database *store.Store) ([]waitEffect, error) {
	rows, err := database.Pool.Query(ctx, `
		with marks as (
			select xact, key, min(path) as path, array_agg(distinct login) as logins, max(marked_at) as marked_at
			from public.wait_numbers_marks group by xact, key
		)
		select coalesce(m.xact, e.xact)::text, coalesce(m.key, ''), coalesce(m.path, ''),
			coalesce(m.logins, '{}'), coalesce(m.marked_at, 'epoch'),
			coalesce(e.effect, ''), coalesce(e.issue_key, ''), coalesce(e.target, '')
		from marks m full join public.wait_numbers_effects e on e.xact = m.xact
		order by m.marked_at, e.target`)
	if err != nil {
		return nil, fmt.Errorf("read the storage audit: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (waitEffect, error) {
		var one waitEffect
		err := row.Scan(&one.xact, &one.key, &one.path, &one.logins, &one.markedAt, &one.effect, &one.issue, &one.target)
		return one, err
	})
}

type waitKey struct {
	logins   map[string]bool
	marks    map[string]time.Time
	effects  []waitEffect
	inFlight bool
}

func (k *waitKey) verdict(write waitWrite) string {
	stored, astray := 0, 0
	edited := map[string]bool{}
	for _, one := range k.effects {
		switch {
		case !one.stores():
		case one.effect != write.effect || one.issue != write.issue:
			astray++
		case one.effect == "edit" && edited[one.xact]:
		default:
			edited[one.xact] = true
			stored++
		}
	}
	switch {
	case stored > 1:
		return waitStoredAgain
	case astray > 0:
		return waitStoredAstray
	case k.inFlight:
		return waitUnfinished
	case stored == 1:
		return waitStoredOnce
	case len(k.marks) == 0 && write.definitiveRefusal:
		return waitRefused
	case write.clientOK:
		return waitMissing
	}
	return waitUnresolved
}

type waitTally struct {
	verdicts                                       map[string]int
	submitted, attempts, timeouts, refusals        int
	failed, failedButStored, stopped, severalMarks int
	longestBetweenMarks                            time.Duration
}

func (y *waitTally) add(write waitWrite, verdict string, marks []time.Time) {
	y.verdicts[verdict]++
	y.submitted++
	y.attempts += write.attempts
	y.timeouts += write.timeouts
	y.refusals += write.refusals
	switch {
	case write.stopped:
		y.stopped++
	case !write.clientOK:
		y.failed++
		if verdict == waitStoredOnce {
			y.failedButStored++
		}
	}
	if len(marks) > 1 {
		y.severalMarks++
	}
	for i := 1; i < len(marks); i++ {
		y.longestBetweenMarks = max(y.longestBetweenMarks, marks[i].Sub(marks[i-1]))
	}
}

func (y *waitTally) String() string {
	counts := make([]string, len(waitVerdicts))
	for i, verdict := range waitVerdicts {
		counts[i] = fmt.Sprintf("%d %s", y.verdicts[verdict], verdict)
	}
	return fmt.Sprintf("%d submitted: %s; %d attempts, %d ended by the client's timeout, %d refused; %d failed after the last attempt, %d of them stored once; %d stopped by the end of the run; %d keys committed in more than one transaction, longest from one commit of a key to its next about %.2fs (each read just before its COMMIT)",
		y.submitted, strings.Join(counts, ", "), y.attempts, y.timeouts, y.refusals, y.failed, y.failedButStored, y.stopped, y.severalMarks, y.longestBetweenMarks.Seconds())
}

type waitTallyOf struct{ server, group, kind string }

type waitAudit struct{ lines, problems []string }

func (a *waitAudit) line(format string, args ...any) {
	a.lines = append(a.lines, fmt.Sprintf(format, args...))
}

func (a *waitAudit) problem(format string, args ...any) {
	a.problems = append(a.problems, fmt.Sprintf(format, args...))
}

func auditWaitWrites(ctx, drain context.Context, database *store.Store, servers []*waitServer, writes []waitWrite, strict bool) (*waitAudit, error) {
	recorded := map[string]int{}
	for _, write := range writes {
		recorded[write.key]++
	}
	claims, err := drainWaitClaims(ctx, drain, database, slices.Sorted(maps.Keys(recorded)))
	if err != nil {
		return nil, err
	}
	effects, err := readWaitEffects(ctx, database)
	if err != nil {
		return nil, err
	}

	audit := &waitAudit{}
	keys := map[string]*waitKey{}
	for key, times := range recorded {
		keys[key] = &waitKey{logins: map[string]bool{}, marks: map[string]time.Time{}}
		if key == "" {
			audit.problem("%d writes recorded no key", times)
		} else if times > 1 {
			audit.problem("key %s was recorded by %d writes, want one", key, times)
		}
	}
	for _, claim := range claims {
		key := keys[claim.key]
		key.logins[claim.login] = true
		key.inFlight = key.inFlight || claim.inFlight
	}
	for _, one := range effects {
		key := keys[one.key]
		switch {
		case one.key == "":
			if one.stores() {
				audit.problem("no key marks a stored %s", one)
			}
			continue
		case key == nil:
			if one.stores() {
				audit.problem("no write recorded key %s (%s), which stored %s", one.key, one.path, one)
			}
			continue
		}
		key.marks[one.xact] = one.markedAt
		for _, login := range one.logins {
			key.logins[login] = true
		}
		if one.effect != "" {
			key.effects = append(key.effects, one)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(keys)) {
		if logins := keys[name].logins; len(logins) > 1 {
			audit.problem("key %s belongs to %d logins, want one: %q", name, len(logins), slices.Sorted(maps.Keys(logins)))
		}
	}

	every := waitTallyOf{"every server", "all", "all"}
	tallies := map[waitTallyOf]*waitTally{every: {verdicts: map[string]int{}}}
	for _, write := range writes {
		key := keys[write.key]
		verdict := key.verdict(write)
		marks := slices.SortedFunc(maps.Values(key.marks), time.Time.Compare)
		for _, of := range []waitTallyOf{every, {write.server, "all", "all"}, {write.server, write.group, "all"}, {write.server, write.group, write.kind}} {
			if tallies[of] == nil {
				tallies[of] = &waitTally{verdicts: map[string]int{}}
			}
			tallies[of].add(write, verdict, marks)
		}
		if write.keyError != "" {
			audit.problem("key %q of a %s to %s: %s", write.key, write.kind, write.server, write.keyError)
		}
		if verdict != waitStoredOnce {
			audit.line("key %s %s: %s %s, %s on %s, said %q after %d attempts, %d timeouts and %d refusals; logins %q; marked in %d transactions; stored %v",
				write.key, verdict, write.server, write.group, write.kind, write.issue, write.outcome, write.attempts, write.timeouts, write.refusals,
				slices.Sorted(maps.Keys(key.logins)), len(marks), key.effects)
		}
	}

	builds := map[string]string{every.server: "every build"}
	for _, server := range servers {
		builds[server.name] = server.build
		if tallies[waitTallyOf{server.name, "all", "all"}] == nil {
			audit.problem("%s (%s) was sent no write", server.name, server.build)
		}
	}
	for _, of := range slices.SortedFunc(maps.Keys(tallies), func(a, b waitTallyOf) int {
		return cmp.Or(cmp.Compare(a.server, b.server), cmp.Compare(a.group, b.group), cmp.Compare(a.kind, b.kind))
	}) {
		audit.line("%s (%s) %s, %s: %s", of.server, builds[of.server], of.group, of.kind, tallies[of])
	}
	for _, verdict := range waitVerdicts {
		n := tallies[every].verdicts[verdict]
		if n > 0 && verdict != waitStoredOnce && (strict || verdict != waitRefused) {
			audit.problem("%d of %d writes with a key: %s", n, len(writes), verdict)
		}
	}
	return audit, nil
}

func (d *waitDrive) verifyStorage(t *testing.T, database *store.Store, servers []*waitServer, strict bool, ctx context.Context) {
	t.Helper()
	d.mu.Lock()
	writes := slices.Clone(d.writes)
	d.mu.Unlock()
	audit, err := auditWaitWrites(t.Context(), ctx, database, servers, writes, strict)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range audit.lines {
		t.Logf("NUMBERS storage %s", line)
	}
	for _, problem := range audit.problems {
		t.Errorf("storage: %s", problem)
	}
}

func TestWaitStorageAuditJudgesStoredEffects(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	execute := func(t *testing.T, statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	execute(t, `
		insert into projects (key, name, default_assignee) values ('AUD', 'Audit', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('AUD-1', 'AUD', 1, 'Audited', 'todo', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('AUD-1', 'AUD', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')`)

	const (
		comment = `insert into comments (issue_key, author, body) values ('AUD-1', '{"kind":"user","id":"alice"}', 'Stored.')`
		ask     = `insert into asks (issue_key, author, question, state) values ('AUD-1', '{"kind":"user","id":"alice"}', 'Stored?', 'open')`
		edit    = `
			insert into doc_updates (artifact_id, version, update, content_changed)
			select a.id, (select coalesce(max(version), 0) from doc_updates) + n, '\x00'::bytea, true
			from artifacts a, generate_series(1, 2) n where a.issue_key = 'AUD-1'`
		status = `update issues set status = case status when 'todo' then 'in_progress' else 'todo' end where key = 'AUD-1'`
	)
	claim := func(key string) string {
		return `insert into request_keys (login, idempotency_key, request_digest, method, path) values ('alice', '` + key + `', 'digest', 'POST', '/fixture')`
	}
	marked := func(key, statement string) string {
		return statement + `; update request_keys set committed_at = coalesce(committed_at, now()) where idempotency_key = '` + key + `'`
	}
	unanswered := waitWrite{server: "fixture", group: "fixture", kind: "comment", key: "key-more", issue: "AUD-1", effect: "comment", outcome: "no answer"}
	refused, refusedBefore := unanswered, unanswered
	refused.outcome, refused.refusals, refused.definitiveRefusal = "429 EDIT_QUEUE_FULL", 1, true
	refusedBefore.outcome, refusedBefore.refusals = "no answer after 429 EDIT_QUEUE_FULL", 1

	for _, test := range []struct {
		name          string
		commentsTwice bool
		then          string
		more          []waitWrite
		keyError      string
		strict        bool
		want          string
	}{
		{name: "each key stored once", strict: true},
		{name: "a stored effect is gone", then: `delete from wait_numbers_effects where effect = 'comment'`, want: waitMissing},
		{name: "one transaction stored two comments", commentsTwice: true, want: waitStoredAgain},
		{name: "a second transaction stored the edit again", then: marked("key-edit", edit), want: waitStoredAgain},
		{name: "a comment carries no key", then: comment, want: "no key marks a stored comment"},
		{name: "a request still runs", then: claim("key-more"), more: []waitWrite{unanswered}, want: waitUnfinished},
		{name: "a write got no answer and stored nothing", more: []waitWrite{unanswered}, want: waitUnresolved},
		{name: "a refused write", more: []waitWrite{refused}},
		{name: "a refused write where each must be stored", more: []waitWrite{refused}, strict: true, want: waitRefused},
		{name: "a refused write whose next attempt got no answer", more: []waitWrite{refusedBefore}, want: waitUnresolved},
		{name: "a client used two keys", keyError: "the command used two keys", want: "the command used two keys"},
	} {
		t.Run(test.name, func(t *testing.T) {
			execute(t, `delete from request_keys; delete from doc_updates`)
			installWaitAudit(t, database)
			writes := slices.Clone(test.more)
			for _, one := range []struct{ effect, statement string }{{"comment", comment}, {"ask", ask}, {"edit", edit}, {"status", status}} {
				key, statement := "key-"+one.effect, one.statement
				if one.effect == "comment" && test.commentsTwice {
					statement += "; " + comment
				}
				execute(t, claim(key), marked(key, statement), `update request_keys set status = 200, leased_at = null where idempotency_key = '`+key+`'`)
				writes = append(writes, waitWrite{server: "fixture", group: "fixture", kind: one.effect, key: key, issue: "AUD-1", effect: one.effect, outcome: "200", clientOK: true})
			}
			writes[len(writes)-1].keyError = test.keyError
			if test.then != "" {
				execute(t, test.then)
			}
			drain, stop := context.WithTimeout(t.Context(), time.Second)
			defer stop()
			audit, err := auditWaitWrites(t.Context(), drain, database, []*waitServer{{name: "fixture", build: "this build"}}, writes, test.strict)
			if err != nil {
				t.Fatal(err)
			}
			found := len(audit.problems) == 0
			if test.want != "" {
				found = len(audit.problems) == 1 && strings.Contains(audit.problems[0], test.want)
			}
			if !found {
				t.Errorf("problems %q, want only %q; the report:\n%s", audit.problems, test.want, strings.Join(audit.lines, "\n"))
			}
		})
	}
}
