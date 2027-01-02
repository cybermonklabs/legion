//go:build twobuild && testhooks

package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	tcDropSources = "../../internal/dispatch/store/messagedrop/"
	tcTablesGone  = "dispatch: the message tables are gone"
	tcDiffers     = "dispatch: a message differs from its comment"
	tcWaits       = "dispatch: the drop of the message tables waits"
	tcQuickLeases = "DISPATCH_TEST_LEASE_INTERVAL"
)

var (
	tcMessageTables = []string{"message_block_refs", "message_block_state", "message_blocks", "message_deliveries", "message_send_request_keys", "messages", "user_agent_thread_dismissed"}
	tcUUID          = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

func tcScript(t *testing.T, database *store.Store, script string) {
	t.Helper()
	if err := storetest.RunScript(t.Context(), database.Pool, script); err != nil {
		t.Fatalf("%.300s: %v", script, err)
	}
}

func tcByHand(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	tcScript(t, database, "begin; set local session_replication_role = replica; "+strings.Join(statements, "; ")+"; commit")
}

func tcReleased(t *testing.T, file string) *store.Store {
	t.Helper()
	source, err := os.ReadFile(tcDropSources + "main_test.go")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`beforeTheMigration\s*=\s*(\d+)`).FindSubmatch(source)
	if found == nil {
		t.Fatal("messagedrop/main_test.go names no last migration before the one that leaves the messages")
	}
	version, err := strconv.Atoi(string(found[1]))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := os.ReadFile(tcDropSources + "testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.OpenThrough(t, version)
	tcScript(t, database, string(rows))
	tcScript(t, database, `select setval(oid::regclass, 1000000) from pg_class where relkind = 'S' and relnamespace = 'public'::regnamespace`)
	tcScript(t, database, `update issues set last_seq = (select coalesce(max(seq), 0) from events where issue_key = key)`)
	tcScript(t, database, `update release_pass_receipts set completed_at = clock_timestamp()`)
	t.Logf("database: %s on the schema through %d, %s", file, version, tcCounts(t, database))
	return database
}

func tcCounts(t *testing.T, database *store.Store) string {
	t.Helper()
	return migrateRead[string](t, database, `select format('%s messages, %s attempts of messages, %s comments, %s events',
		(select count(*) from messages), (select count(*) from message_deliveries), (select count(*) from comments), (select count(*) from events))`)
}

func tcBuilds(t *testing.T, database *store.Store, current twoBuildExecutable) *twoBuilds {
	t.Helper()
	build := openReleaseBeforeBuild(t)
	t.Logf("the build before is %s, this build is %s%s", build.commit, current.stamp, current.input.Control)
	return &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: current}
}

func tcMutated(t *testing.T, name, old, replacement string) twoBuildExecutable {
	t.Helper()
	dir, commit := twoBuildCurrentSource(t)
	source, err := filepath.Abs(tcDropSources + "drop.go")
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(text), old); n != 1 {
		t.Fatalf("drop.go holds %q %d times, want once, so the control %q cannot be built", old, n, name)
	}
	tmp := t.TempDir()
	changed, overlay := filepath.Join(tmp, "drop.go"), filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(changed, []byte(strings.Replace(string(text), old, replacement, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, []byte(jsonBody(t, map[string]map[string]string{"Replace": {source: changed}})), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("control build: in drop.go %q became %q", old, replacement)
	path := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Flags: []string{"-tags", serverTag, "-overlay", overlay, "-ldflags", "-X main.buildCommit=" + commit}})
	return twoBuildExecutable{path: path, stamp: commit, input: twoBuildInput{Directory: dir, CheckoutCommit: commit, Control: " with " + name}}
}

func tcStanding(t *testing.T, database *store.Store) string {
	t.Helper()
	return migrateRead[string](t, database, `select count(*) || ' of 7: ' || coalesce(string_agg(name, ' ' order by name), 'none') from unnest($1::text[]) name where to_regclass('public.' || name) is not null`, tcMessageTables)
}

func tcRequireStanding(t *testing.T, database *store.Store, when string, want int) {
	t.Helper()
	standing := tcStanding(t, database)
	t.Logf("%s, message tables that stand: %s", when, standing)
	if !strings.HasPrefix(standing, strconv.Itoa(want)+" of 7") {
		t.Errorf("%s %s message tables stand, want %d", when, standing, want)
	}
}

func tcFill(t *testing.T, database *store.Store) string {
	t.Helper()
	return migrateRead[string](t, database, `select format('paused %s, stopped because: %s, steps left: %s', paused, coalesce(left(stopped_because, 90), '-'),
		(select count(*) from key_fills where done_at is null)) from key_fill_control`)
}

func tcLogged(t *testing.T, process *dispatchProcess, want lineWant) string {
	t.Helper()
	process.awaitLoggedLine(t, want)
	lines := process.linesMatching(want)
	t.Logf("the server logged: %s", lines[len(lines)-1].Raw)
	return lines[len(lines)-1].Raw
}

func tcPost(t *testing.T, database *store.Store, body string) string {
	t.Helper()
	return migrateRead[string](t, database, `select id::text from comments where body = $1`, body)
}

func tcWhere(t *testing.T, database *store.Store, words string) string {
	t.Helper()
	return migrateRead[string](t, database, `
		with counted as (
			select c.relname::text as name, (xpath('/row/n/text()', query_to_xml(format('select count(*) as n from public.%I t where strpos(t::text, %L) > 0', c.relname, $1::text), false, true, '')))[1]::text::bigint as n
			from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind = 'r')
		select coalesce(string_agg(name || ' ' || n, ', ' order by name), 'nowhere') from counted where n > 0`, words)
}

const (
	tcTextPost = "The first post."
	tcSendPost = "A message to a session on the issue."
	tcFactPost = "To an agent that changes its project."
)

type tcWhole struct {
	*twoBuilds
	text, send, fact string
	words            []string
}

func tcWholeScene(t *testing.T, current twoBuildExecutable) tcWhole {
	t.Helper()
	s := tcWhole{twoBuilds: tcBuilds(t, tcReleased(t, "release_one_rows.sql"), current)}
	old := s.startPrevious(t, startIntentListener(t).env())
	waitReadyz(t, old)
	edited, deleted, answered, again := tcPost(t, s.database, "An issue message."), tcPost(t, s.database, "A pinned message."), tcPost(t, s.database, "The thread's root."), tcPost(t, s.database, "A direct message.")
	old.call(t, http.MethodPatch, "/api/v2/comments/"+edited, `{"body":"Edited through release 1."}`, http.StatusOK)
	old.call(t, http.MethodDelete, "/api/v2/comments/"+deleted, "", http.StatusOK)
	old.call(t, http.MethodPost, "/api/v2/issues/MOVED-1/comments", jsonBody(t, map[string]string{"body": "Answered through release 1.", "reply_to": answered}), http.StatusCreated)
	old.call(t, http.MethodPost, "/api/v2/comments/"+again+"/deliveries", `{"delivery":"btw"}`, http.StatusCreated)
	stop(t, old)
	t.Logf("through the server of release 1 a person edited %s, deleted %s, answered %s and sent %s again; then it stopped", edited, deleted, answered, again)
	t.Logf("of the old messages: %s", migrateRead[string](t, s.database, `select format('%s edited, %s deleted, %s answers, %s sent more than once',
		count(*) filter (where edited_at is not null), count(*) filter (where deleted_at is not null), count(*) filter (where in_reply_to is not null),
		count(*) filter (where (select count(*) from message_deliveries d where d.message_id = m.id) > 1 or (select count(*) from comment_deliveries d where d.comment_id = m.id) > 1)) from messages m`))

	s.words = migrateRead[[]string](t, s.database, `select array_agg(distinct said) from (
		select body from messages union all select body from comments union all select body from post_body_history union all select error from message_deliveries
		union all select error from comment_deliveries union all select title from issues) words (said) where length(said) >= 6`)
	s.text, s.send, s.fact = tcPost(t, s.database, tcTextPost), tcPost(t, s.database, tcSendPost), tcPost(t, s.database, tcFactPost)
	tcByHand(t, s.database,
		`update comments set body = '' where id = '`+s.text+`'`,
		`create schema by_hand`,
		`create table by_hand.sends as select * from comment_deliveries where attempt = 3 and comment_id = '`+s.send+`'`,
		`delete from comment_deliveries where attempt = 3 and comment_id = '`+s.send+`'`,
		`update comments set recipient_project = null where id = '`+s.fact+`'`)
	t.Logf("by SQL the comment %s lacks its text, %s its attempt 3, %s the project of its recipient", s.text, s.send, s.fact)
	s.migrateLane(t, current)
	tcRequireStanding(t, s.database, "after the migrate step", len(tcMessageTables))
	return s
}

func TestTChecksWhole(t *testing.T) {
	t.Run("check", func(t *testing.T) {
		s := tcWholeScene(t, currentTwoBuildExecutable(t))
		rows := tcCounts(t, s.database)
		server := s.startCurrent(t, startIntentListener(t).env())
		raw := tcLogged(t, server, logLineStarting(tcDiffers))
		line := server.linesMatching(logLineStarting(tcDiffers))[0]
		named := tcUUID.FindAllString(fmt.Sprint(line.Attrs["messages"]), -1)
		slices.Sort(named)
		want := []string{s.text, s.send, s.fact}
		slices.Sort(want)
		t.Logf("it names %d messages: %v", len(named), line.Attrs["messages"])
		if !slices.Equal(named, want) || len(slices.Compact(tcUUID.FindAllString(raw, -1))) != len(want) {
			t.Errorf("the log names %v, want exactly %v", named, want)
		}
		held := 0
		for _, word := range s.words {
			if strings.Contains(server.Output.String(), word) {
				held++
				t.Errorf("the output of the server holds the words %q of a post", word)
			}
		}
		t.Logf("of %d texts, errors and titles, the whole output of the server (%d bytes) holds %d", len(s.words), len(server.Output.String()), held)
		tcRequireStanding(t, s.database, "beside three messages that differ", len(tcMessageTables))
		if after := tcCounts(t, s.database); after != rows {
			t.Errorf("a stopped drop left %s of %s", after, rows)
		} else {
			t.Logf("their rows are as before: %s", after)
		}
		stop(t, server)

		tcByHand(t, s.database,
			`update comments own set body = sent.body, recipient_project = coalesce(own.recipient_project, sent.recipient_project) from messages sent where sent.id = own.id and own.id in ('`+s.text+`', '`+s.fact+`')`,
			`insert into comment_deliveries select * from by_hand.sends`)
		t.Log("the three faults are undone, and the server starts again")
		server = s.startCurrent(t, startIntentListener(t).env())
		tcLogged(t, server, logLine(tcTablesGone, "dropped_now", "true"))
		if server.loggedLine(logLineStarting(tcDiffers)) {
			t.Error("the second start names a message that differs")
		}
		tcRequireStanding(t, s.database, "after the next try", 0)
		for id, body := range map[string]string{s.text: tcTextPost, s.send: tcSendPost, s.fact: tcFactPost} {
			var read struct{ Body string }
			getJSON(t, server, "/api/v2/comments/"+id, &read)
			t.Logf("the server reads %s as %q", id, read.Body)
			if read.Body != body {
				t.Errorf("the comment %s says %q, want %q", id, read.Body, body)
			}
		}
		t.Logf("where the words %q stand after the drop: %s", tcTextPost, tcWhere(t, s.database, tcTextPost))
	})
	t.Run("control, without the comparison", func(t *testing.T) {
		s := tcWholeScene(t, tcMutated(t, "no comparison", "compared, err := Compare(ctx, tx)", "compared, err := Comparison{}, error(nil)"))
		for held := range strings.SplitSeq(tcWhere(t, s.database, tcTextPost), ", ") {
			if table, _, _ := strings.Cut(held, " "); table != "messages" && table != "events" {
				tcByHand(t, s.database, "delete from public."+table+" where strpos("+table+"::text, '"+tcTextPost+"') > 0")
			}
		}
		t.Logf("what other tables had made from the text is gone too, as for a comment that never had it; where the words %q stand before the drop: %s", tcTextPost, tcWhere(t, s.database, tcTextPost))
		server := s.startCurrent(t, startIntentListener(t).env())
		tcLogged(t, server, logLine(tcTablesGone, "dropped_now", "true"))
		tcRequireStanding(t, s.database, "without the comparison", 0)
		left := tcWhere(t, s.database, tcTextPost)
		t.Logf("where the words %q stand after the drop: %s", tcTextPost, left)
		if !regexp.MustCompile(`^(nowhere|events \d+)$`).MatchString(left) {
			t.Errorf("without the comparison the text still stands in %s", left)
		}
		var read struct{ Body string }
		getJSON(t, server, "/api/v2/comments/"+s.text, &read)
		t.Logf("the server reads %s as %q", s.text, read.Body)
		if read.Body != "" {
			t.Errorf("the comment %s says %q, want its text lost", s.text, read.Body)
		}
		if lost := migrateRead[int](t, s.database, `select count(*)::int from comment_deliveries where attempt = 3 and comment_id = $1`, s.send); lost != 0 {
			t.Errorf("attempt 3 of %s stands", s.send)
		}
	})
}

type tcReader struct {
	login, who, sees string
	full, reads      bool
}

// A full member is judged by the agents of a conversation alone (access.DirectProjectClause), so nora reads as she did. The
// project that is stored at the post decides for a limited person who is a party of the conversation, as carol is. bob is none:
// release 1 refuses him a post without a project too. The row policies ask for the stored project alone, whoever reads.
var tcReaders = []tcReader{
	{"rita", "a full member who has HIDDEN", "HIDDEN,MOVED", true, true},
	{"carol", "a limited person of the agent's new project MOVED, who wrote the post", "MOVED", false, false},
	{"bob", "a limited person of the agent's new project MOVED, whose agent got the post", "MOVED", false, false},
	{"otto", "an outsider: a limited person without a project", "", false, false},
	{"nora", "a full member without HIDDEN, whom the rule judges by the agent alone", "MOVED", true, true},
}

type tcConversation struct {
	name, session, post, answer string
	words                       map[string]string
	waits                       bool
}

var tcRoutes = []struct{ name, path string }{
	{"post", "/api/v2/comments/{post}"},
	{"post v1", "/api/v1/comments/{post}"},
	{"body", "/api/v2/comments/{post}/body"},
	{"answer", "/api/v2/comments/{answer}"},
	{"thread", "/api/v2/agents/{session}/comments"},
	{"thread v1", "/api/v1/agents/{session}/messages"},
	{"message", "/api/v2/messages/{post}"},
	{"events", "/api/v2/events?limit=1000"},
}

func (c tcConversation) read(t *testing.T, process *dispatchProcess, login string) map[string]string {
	t.Helper()
	cells := map[string]string{}
	for _, route := range tcRoutes {
		path := strings.NewReplacer("{post}", c.post, "{answer}", c.answer, "{session}", c.session).Replace(route.path)
		answer := process.send(t, http.MethodGet, path, "", asUser(login))
		body := string(answer.body)
		cell := []string{strconv.Itoa(answer.status)}
		if route.name == "events" && answer.status == http.StatusOK {
			var page struct{ Items []json.RawMessage }
			if err := json.Unmarshal(answer.body, &page); err != nil {
				t.Fatalf("read the events: %v", err)
			}
			if len(page.Items) == 1000 {
				t.Fatal("the page of the events is full, so a later event could be missed")
			}
			var own []string
			for _, item := range page.Items {
				if strings.Contains(string(item), c.post) || strings.Contains(string(item), c.answer) {
					own = append(own, string(item))
				}
			}
			cell = append(cell, fmt.Sprintf("%d events", len(own)))
			body = strings.Join(own, "\n")
		}
		for _, part := range []string{"post", "answer", "error"} {
			if strings.Contains(body, c.words[part]) {
				cell = append(cell, part)
			}
		}
		if attempts := strings.Count(body, `"attempt":`); attempts > 0 && route.name != "events" {
			cell = append(cell, fmt.Sprintf("%d attempts", attempts))
		}
		cells[route.name] = strings.Join(cell, " ")
	}
	return cells
}

func tcCells(cells map[string]string) string {
	line := make([]string, len(tcRoutes))
	for i, route := range tcRoutes {
		line[i] = route.name + ": " + cells[route.name]
	}
	return strings.Join(line, " | ")
}

type tcReadersScene struct {
	*twoBuilds
	conversations []tcConversation
}

func (s tcReadersScene) readAll(t *testing.T, when string, process *dispatchProcess) map[string]map[string]string {
	t.Helper()
	read := map[string]map[string]string{}
	for _, c := range s.conversations {
		for _, reader := range tcReaders {
			cells := c.read(t, process, reader.login)
			read[c.name+", "+reader.login] = cells
			t.Logf("%s, %s, %s (%s): %s", when, c.name, reader.login, reader.who, tcCells(cells))
		}
		t.Logf("%s, %s has the keys %s", when, c.name, migrateRead[string](t, s.database, `select string_agg(format('%s: project %s, owner %s, people %s', case id when $1::uuid then 'post' else 'answer' end, coalesce(project_key, '-'), coalesce(owner, '-'), coalesce(parties::text, '-')), '; ' order by created_at)
			from comments where id in ($1::uuid, $2::uuid)`, c.post, c.answer))
	}
	return read
}

const (
	tcAllRows = "2 comments, 1 attempts, 3 events"
	tcNoRows  = "0 comments, 0 attempts, 0 events"
)

// rows says what the row policies alone let each reader read of a conversation, as the role of a request.
func (s tcReadersScene) rows(t *testing.T, when string) map[string]string {
	t.Helper()
	read := map[string]string{}
	for _, c := range s.conversations {
		var line []string
		for _, reader := range tcReaders {
			var rows string
			if err := pgx.BeginFunc(t.Context(), s.database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_person', $2, true), set_config('dispatch.viewer_open', $3, true), set_config('role', public.dispatch_role_for_build(1), true)`,
					reader.sees, reader.login, strconv.FormatBool(reader.full)); err != nil {
					return err
				}
				return tx.QueryRow(t.Context(), `select format('%s comments, %s attempts, %s events', (select count(*) from comments where id in ($1::uuid, $2::uuid)), (select count(*) from comment_deliveries where comment_id in ($1::uuid, $2::uuid)),
					(select count(*) from events where strpos(payload::text, $1::text) > 0))`, c.post, c.answer).Scan(&rows)
			}); err != nil {
				t.Fatalf("read as %s under the row policies: %v", reader.login, err)
			}
			read[c.name+", "+reader.login] = rows
			line = append(line, reader.login+" "+rows)
		}
		t.Logf("%s, %s, the row policies alone let read: %s", when, c.name, strings.Join(line, " | "))
	}
	return read
}

func tcReadsWords(cells map[string]string) bool {
	return slices.ContainsFunc(tcRoutes, func(route struct{ name, path string }) bool {
		return strings.Contains(cells[route.name], "post") || strings.Contains(cells[route.name], "answer") || strings.Contains(cells[route.name], "error")
	})
}

func tcReadersSceneOn(t *testing.T, file string, current twoBuildExecutable) (s tcReadersScene, before map[string]map[string]string) {
	t.Helper()
	database := tcReleased(t, file)
	tcScript(t, database, `
		insert into people (email, member_kind, signed_in_at) values ('rita', 'full', now()), ('nora', 'full', now()), ('otto', 'restricted', now());
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('HIDDEN', 'person', 'rita', '{"kind":"user","id":"alice"}'), ('MOVED', 'person', 'bob', '{"kind":"user","id":"alice"}'), ('MOVED', 'person', 'carol', '{"kind":"user","id":"alice"}')`)
	storetest.TurnRowSecurityOn(t, database)
	tcByHand(t, database, `update agent_sessions set project_key = 'MOVED', target_project_keys = '{MOVED}' where id in ('s-changes', 's-moved-two')`)
	running := !migrateRead[bool](t, database, `select paused from key_fill_control`)
	begun := migrateRead[bool](t, database, `select exists (select from key_fills where table_name = 'events' and started_at is not null and done_at is null)`)
	t.Logf("row security is on; the agents s-changes and s-moved-two are in %s now; key fill: %s; it stands in its step events: %t, runs: %t",
		migrateRead[string](t, database, `select string_agg(distinct project_key, ',') from agent_sessions where id in ('s-changes', 's-moved-two')`), tcFill(t, database), begun, running)
	s = tcReadersScene{twoBuilds: tcBuilds(t, database, current)}
	for _, c := range []struct{ name, session, post, answer string }{
		{"the post with keys", "s-changes", tcFactPost, "Its answer."},
		{"the post that waited for its keys", "s-moved-two", "Waits for its keys.", "Waits, and quotes a post that waits."},
	} {
		s.conversations = append(s.conversations, tcConversation{name: c.name, session: c.session, post: tcPost(t, database, c.post), answer: tcPost(t, database, c.answer),
			words: map[string]string{"post": c.post, "answer": c.answer, "error": "Words of an error."},
			waits: migrateRead[bool](t, database, `select project_key is null and owner is null from comments where body = $1`, c.post)})
	}
	tcScript(t, database, `update key_fill_control set paused = true`)
	old := s.startPrevious(t, nil)
	waitReadyz(t, old)
	before = s.readAll(t, "before the migration, by release 1", old)
	for name, rows := range s.rows(t, "before the migration") {
		if strings.HasPrefix(name, "the post with keys") && (rows == tcAllRows) != strings.HasSuffix(name, ", rita") {
			t.Errorf("before the migration %s has %s under the row policies", name, rows)
		}
	}
	stop(t, old)
	if begun {
		tcScript(t, database, `update key_fill_control set paused = false`)
	}
	s.migrateLane(t, current)
	tcRequireStanding(t, database, "after the migrate step", len(tcMessageTables))
	t.Logf("after the migrate step, key fill: %s", tcFill(t, database))
	return s, before
}

func (s tcReadersScene) fillAndRead(t *testing.T, server *dispatchProcess) map[string]map[string]string {
	t.Helper()
	if migrateRead[bool](t, s.database, `select paused from key_fill_control`) {
		t.Logf("somebody starts the fill, which was: %s", tcFill(t, s.database))
		tcScript(t, s.database, `update key_fill_control set paused = false`)
	}
	testwait.Until(t, "the server's key fill to end", func() (string, bool) {
		state := tcFill(t, s.database)
		return state, strings.HasSuffix(state, "steps left: 0")
	})
	t.Logf("the server's key fill has ended: %s", tcFill(t, s.database))
	return s.readAll(t, "after the drop and the fill", server)
}

func (s tcReadersScene) requireReaders(t *testing.T, before, after map[string]map[string]string) {
	t.Helper()
	same := 0
	for _, c := range s.conversations {
		for _, reader := range tcReaders {
			name := c.name + ", " + reader.login
			if reads := tcReadsWords(after[name]); reads != reader.reads {
				t.Errorf("%s (%s) reads it after the fill: %t, want %t", name, reader.who, reads, reader.reads)
			}
			for _, route := range tcRoutes {
				was, is := before[name][route.name], after[name][route.name]
				switch {
				case was == is:
					same++
				case c.waits && !reader.reads:
					t.Logf("%s, %s: %q while the post had no keys, %q with them", name, route.name, was, is)
				default:
					t.Errorf("%s, %s: %q before and %q after", name, route.name, was, is)
				}
			}
		}
	}
	for name, rows := range s.rows(t, "after the drop and the fill") {
		want := tcNoRows
		if strings.HasSuffix(name, ", rita") {
			want = tcAllRows
		}
		if rows != want {
			t.Errorf("after the fill %s has %s under the row policies, want %s", name, rows, want)
		}
	}
	t.Logf("%d of %d reads are the same as before the migration", same, len(s.conversations)*len(tcReaders)*len(tcRoutes))
}

func TestTChecksReaders(t *testing.T) {
	quick := map[string]string{tcQuickLeases: "2s"}
	for _, file := range []string{"release_one_rows.sql", "fill_in_events.sql"} {
		t.Run("check, "+file, func(t *testing.T) {
			s, before := tcReadersSceneOn(t, file, currentTwoBuildExecutable(t))
			server := s.startCurrent(t, quick)
			tcLogged(t, server, logLine(tcTablesGone, "dropped_now", "true"))
			tcRequireStanding(t, s.database, "after the drop", 0)
			s.requireReaders(t, before, s.fillAndRead(t, server))
		})
	}
	const (
		againFromTheStart = `update key_fill_control set paused = true;
			update key_fills set next_block = 0, stale = 0, done_at = null where table_name in ('comments', 'direct_posts', 'broadcasts', 'events', 'comment_deliveries',
				'comment_deliveries_error_author', 'comment_deliveries_error_receipts', 'delivery_intents', 'post_body_history', 'request_keys')`
		ofPosts     = `select id from comments where direct_session_id in ('s-changes', 's-moved-two')`
		withoutKeys = `update comments set project_key = null, owner = null, parties = null, target_project_keys = null, target_owner_required = null, target_parties = null where id in (` + ofPosts + `);
			update comment_deliveries set project_key = null, owner = null, parties = null, target_project_keys = null, target_owner_required = null, target_parties = null where comment_id in (` + ofPosts + `);
			update events set subject_project = null, owner = null, parties = null, target_project_keys = null, target_owner_required = null, target_parties = null
				where coalesce(payload ->> 'message_id', payload ->> 'comment_id', payload ->> 'id') in (select id::text from (` + ofPosts + `) post)`
		withoutFacts = `update comments set writer_project = null, writer_person = null, writer_recorded = null, writer_decides = null, writer_project_known = null, writer_origin = null,
			recipient_project = null, recipient_person = null, recipient_decided = null where id in (` + ofPosts + `)`
	)
	for _, control := range []struct {
		name  string
		takes []string
		reads bool
	}{
		{"control, the keys taken away and the stored facts left", []string{withoutKeys}, false},
		{"control, the keys and the stored facts taken away", []string{withoutKeys, withoutFacts}, true},
	} {
		t.Run(control.name, func(t *testing.T) {
			s, _ := tcReadersSceneOn(t, "release_one_rows.sql", currentTwoBuildExecutable(t))
			server := s.startCurrent(t, quick)
			tcLogged(t, server, logLine(tcTablesGone, "dropped_now", "true"))
			tcByHand(t, s.database, append([]string{againFromTheStart}, control.takes...)...)
			t.Logf("by SQL the two conversations lost what the control takes, and the fill begins again: %s", tcFill(t, s.database))
			after := s.fillAndRead(t, server)
			rows := s.rows(t, control.name)
			for _, c := range s.conversations {
				for _, login := range []string{"carol", "bob", "nora"} {
					if open := rows[c.name+", "+login] != tcNoRows; open != control.reads {
						t.Errorf("the row policies let %s read %s: %s, want rows: %t", login, c.name, rows[c.name+", "+login], control.reads)
					}
				}
				reads := strings.Contains(after[c.name+", carol"]["post"], "post")
				t.Logf("%s: carol of the new project reads %s through the API: %t", control.name, c.name, reads)
				if reads != control.reads {
					t.Errorf("carol reads %s: %t, want %t", c.name, reads, control.reads)
				}
			}
		})
	}
}

var tcLoadClient = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}, Timeout: 2 * time.Minute}

type tcCall struct {
	kind  string
	write bool
	at    time.Time
	took  time.Duration
	fault string
}

type tcLoad struct {
	mu      sync.Mutex
	calls   []tcCall
	stopped chan struct{}
	workers sync.WaitGroup
}

type tcKind struct {
	name, method string
	path         string
	body         func(n int) string
	status       int
}

func (p *dispatchProcess) tcStartLoad(t *testing.T, issue, old string) *tcLoad {
	t.Helper()
	var own struct{ ID string }
	if err := json.Unmarshal(p.call(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", `{"body":"The comment that the load edits."}`, http.StatusCreated), &own); err != nil || own.ID == "" {
		t.Fatalf("the comment that the load edits: %v", err)
	}
	text := func(form string) func(int) string {
		return func(n int) string { return `{"body":` + strconv.Quote(fmt.Sprintf(form, n)) + `}` }
	}
	load := &tcLoad{stopped: make(chan struct{})}
	for _, kind := range []tcKind{
		{"write a comment", http.MethodPost, "/api/v2/issues/" + issue + "/comments", text("Load %d."), http.StatusCreated},
		{"write a comment that names a person", http.MethodPost, "/api/v2/issues/" + issue + "/comments", text("@alice, load %d."), http.StatusCreated},
		{"edit a comment", http.MethodPatch, "/api/v2/comments/" + own.ID, text("Edited %d times."), http.StatusOK},
		{"write a post to an agent", http.MethodPost, "/api/v2/agents/s-serves/comments", func(n int) string { return fmt.Sprintf(`{"body":"Post %d.","delivery":"btw"}`, n) }, http.StatusCreated},
		{"read a list", http.MethodGet, "/api/v2/issues/" + issue + "/comments?limit=20", nil, http.StatusOK},
		{"read an old post", http.MethodGet, "/api/v2/comments/" + old, nil, http.StatusOK},
		{"read an agent's posts", http.MethodGet, "/api/v2/agents/s-serves/comments?limit=20", nil, http.StatusOK},
	} {
		load.workers.Add(1)
		go func() {
			defer load.workers.Done()
			for n := 1; ; n++ {
				select {
				case <-load.stopped:
					return
				case <-time.After(5 * time.Millisecond):
				}
				load.add(p.tcCall(kind, n))
			}
		}()
	}
	return load
}

func (p *dispatchProcess) tcCall(kind tcKind, n int) tcCall {
	body := ""
	if kind.body != nil {
		body = kind.body(n)
	}
	call := tcCall{kind: kind.name, write: kind.method != http.MethodGet, at: time.Now()}
	request, err := http.NewRequest(kind.method, p.url(kind.path), strings.NewReader(body))
	if err == nil {
		request.Header = asUser(dispatchTestLogin)
		request.Header.Set("Content-Type", "application/json")
		var response *http.Response
		if response, err = tcLoadClient.Do(request); err == nil {
			var answer []byte
			answer, err = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil && response.StatusCode != kind.status {
				call.fault = fmt.Sprintf("%d %.300s", response.StatusCode, answer)
			}
		}
	}
	call.took = time.Since(call.at)
	if err != nil {
		call.fault = err.Error()
	}
	return call
}

func (l *tcLoad) add(call tcCall) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *tcLoad) end() []tcCall {
	close(l.stopped)
	l.workers.Wait()
	return l.calls
}

type tcWaitsOf struct{ read, write time.Duration }

func tcReport(t *testing.T, phase string, calls []tcCall, from, to time.Time) (longest tcWaitsOf) {
	t.Helper()
	took, faults := map[string][]time.Duration{}, 0
	for _, call := range calls {
		if call.at.After(to) || call.at.Add(call.took).Before(from) {
			continue
		}
		took[call.kind] = append(took[call.kind], call.took)
		if call.fault != "" {
			if faults++; faults <= 5 {
				t.Errorf("%s: %s failed after %v: %s", phase, call.kind, call.took.Round(time.Millisecond), call.fault)
			}
		}
		if call.write {
			longest.write = max(longest.write, call.took)
		} else {
			longest.read = max(longest.read, call.took)
		}
	}
	var kinds []string
	all := 0
	for kind, each := range took {
		slices.Sort(each)
		all += len(each)
		kinds = append(kinds, fmt.Sprintf("%s: %d, median %v, 99%% %v, longest %v", kind, len(each), each[len(each)/2].Round(time.Millisecond), each[len(each)*99/100].Round(time.Millisecond), each[len(each)-1].Round(time.Millisecond)))
	}
	slices.Sort(kinds)
	t.Logf("%s (%v): %d calls, %d failed, longest read %v, longest write %v [%s]", phase, to.Sub(from).Round(time.Millisecond), all, faults,
		longest.read.Round(time.Millisecond), longest.write.Round(time.Millisecond), strings.Join(kinds, "; "))
	if all == 0 {
		t.Errorf("%s: no call", phase)
	}
	return longest
}

func tcOverTheLimit(t *testing.T, server string, calls []tcCall, goneAt time.Time) {
	t.Helper()
	first := slices.MinFunc(calls, func(a, b tcCall) int { return a.at.Compare(b.at) }).at
	var over []string
	for _, call := range calls {
		if call.took > store.BackgroundLockBound {
			over = append(over, fmt.Sprintf("%s %v, begun %v after the first call to this process and %v before the tables were gone", call.kind, call.took.Round(time.Millisecond),
				call.at.Sub(first).Round(time.Millisecond), goneAt.Sub(call.at).Round(time.Millisecond)))
		}
	}
	t.Logf("%s, calls over %v: %d of %d %s", server, store.BackgroundLockBound, len(over), len(calls), strings.Join(over, "; "))
}

func tcProductionSize(t *testing.T, database *store.Store) {
	t.Helper()
	began := time.Now()
	load := exec.CommandContext(t.Context(), "psql", databaseURLOf(t, database), "-XAt", "-F", " ", "-v", "ON_ERROR_STOP=1", "-v", "events=300000", "-f", tcDropSources+"testdata/production_size.sql")
	load.Env = append(os.Environ(), "PGOPTIONS=-c client_min_messages=warning")
	out, err := load.CombinedOutput()
	if err != nil {
		t.Fatalf("make the database large: %v\n%s", err, out)
	}
	t.Logf("production_size.sql ran for %v: %s", time.Since(began).Round(time.Second), strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", ", ")), " "))
}

type tcServed struct {
	*twoBuilds
	server *dispatchProcess
	inDrop tcWaitsOf
	took   time.Duration
}

func tcServesScene(t *testing.T, current twoBuildExecutable) tcServed {
	t.Helper()
	database := tcReleased(t, "release_one_rows.sql")
	tcProductionSize(t, database)
	s := tcServed{twoBuilds: tcBuilds(t, database, current)}
	oldPost := tcPost(t, database, "An issue message.")
	earlier := s.startPrevious(t, startIntentListener(t).env())
	waitReadyz(t, earlier)
	earlier.createProject(t, "SERVE", "Served while the tables go")
	issue, _ := earlier.createIssueIn(t, "SERVE", "The issue of the load of the build before", "# Load\n")
	issueOfThis, _ := earlier.createIssueIn(t, "SERVE", "The issue of the load of this server", "# Load\n")
	began := time.Now()
	ofEarlier := earlier.tcStartLoad(t, issue, oldPost)
	s.migrateLane(t, current)
	migratedAt := time.Now()
	s.server = s.startCurrent(t, startIntentListener(t).env())
	readyAt := time.Now()
	tcRequireStanding(t, database, "when this server is ready beside the build before", len(tcMessageTables))
	ofThis := s.server.tcStartLoad(t, issueOfThis, oldPost)
	tcLogged(t, s.server, logLineStarting(tcWaits))
	time.Sleep(5 * time.Second)
	tcRequireStanding(t, database, "after 5 s of both servers", len(tcMessageTables))
	leaves := time.Now()
	calls := ofEarlier.end()
	stop(t, earlier)
	t.Log("the build before has stopped, and its load with it")
	tcLogged(t, s.server, logLine(tcTablesGone, "dropped_now", "true"))
	goneAt := s.server.loggedLineAt(t, logLine(tcTablesGone, "dropped_now", "true"))
	tcRequireStanding(t, database, "after the drop", 0)
	time.Sleep(3 * time.Second)
	after := time.Now()
	own := ofThis.end()
	for _, line := range s.server.linesMatching(logLineStarting("dispatch: the drop of the message tables met its limit")) {
		t.Logf("a round met the limit: %s", line.Raw)
	}
	tcReport(t, "the build before, during the migrate step", calls, began, migratedAt)
	tcReport(t, "the build before, beside this server", calls, migratedAt, leaves)
	tcReport(t, "this server, beside the build before", own, readyAt, leaves)
	s.took = goneAt.Sub(leaves)
	s.inDrop = tcReport(t, "this server, from the stop of the build before until the tables were gone", own, leaves, goneAt)
	tcReport(t, "this server, after the drop", own, goneAt, after)
	tcOverTheLimit(t, "the build before", calls, goneAt)
	tcOverTheLimit(t, "this server", own, goneAt)
	slowest := slices.MaxFunc(own, func(a, b tcCall) int { return cmp.Compare(a.took, b.took) })
	t.Logf("the longest call of all to this server: %s, %v, begun %v before the tables were gone", slowest.kind, slowest.took.Round(time.Millisecond), goneAt.Sub(slowest.at).Round(time.Millisecond))
	return s
}

func TestTChecksServes(t *testing.T) {
	t.Run("check", func(t *testing.T) {
		s := tcServesScene(t, currentTwoBuildExecutable(t))
		t.Logf("the limit of the step (store.BackgroundLockBound) is %v; the longest read took %v and the longest write %v in the %v that the drop took with its two comparisons",
			store.BackgroundLockBound, s.inDrop.read.Round(time.Millisecond), s.inDrop.write.Round(time.Millisecond), s.took.Round(time.Millisecond))
		if s.inDrop.read > store.BackgroundLockBound || s.inDrop.write > store.BackgroundLockBound {
			t.Errorf("a call waited longer than %v", store.BackgroundLockBound)
		}

		earlier := s.startPrevious(t, startIntentListener(t).env())
		waitReadyz(t, earlier)
		t.Log("the build before is ready again on the database without the tables")
		stored := func(what string, answer []byte) {
			t.Helper()
			var made struct{ ID string }
			if err := json.Unmarshal(answer, &made); err != nil || made.ID == "" {
				t.Errorf("%s: the answer names nothing: %v %.300s", what, err, answer)
				return
			}
			held := migrateRead[string](t, s.database, `select coalesce((select 'comment ' || id from comments where id = $1::uuid), (select 'broadcast ' || b.id || ' with ' || count(c.id) || ' posts' from broadcasts b left join comments c on c.broadcast_id = b.id where b.id = $1::uuid group by b.id), 'nothing')`, made.ID)
			t.Logf("the build before stored %s: %s", what, held)
			if held == "nothing" {
				t.Errorf("%s is not stored", what)
			}
		}
		stored("a comment", earlier.call(t, http.MethodPost, "/api/v2/issues/MOVED-1/comments", `{"body":"Written after the drop."}`, http.StatusCreated))
		sent := earlier.call(t, http.MethodPost, "/api/v2/broadcasts", `{"body":"To one agent, after the drop.","delivery":"aside","session_ids":["s-moved-one"]}`, http.StatusCreated)
		if broadcast := migrateRead[string](t, s.database, `select coalesce(string_agg(b.id || ' with ' || (select count(*) from comments c where c.broadcast_id = b.id) || ' post', ', '), '') from broadcasts b where body = 'To one agent, after the drop.'`); broadcast == "" {
			t.Errorf("the broadcast is not stored: %.300s", sent)
		} else {
			t.Logf("the build before stored a broadcast: %s", broadcast)
		}
		post := migrateRead[string](t, s.database, `select id::text from comments where body = 'A broadcast.' and direct_session_id = 's-moved-one' order by created_at limit 1`)
		answer := earlier.send(t, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies",
			`{"actor":{"kind":"session","id":"s-moved-one"},"attempt":1,"body":"Answered after the drop."}`, agentBearer())
		if answer.status != http.StatusCreated {
			t.Errorf("the agent's answer: %s", answer)
		} else {
			stored("an answer", answer.body)
		}
		if !s.server.listening() {
			t.Error("this server does not listen")
		}
		s.server.call(t, http.MethodGet, "/api/v2/comments/"+post, "", http.StatusOK)
	})
	t.Run("control, the locks held during the comparison", func(t *testing.T) {
		s := tcServesScene(t, tcMutated(t, "the locks held during the comparison", "for _, table := range tables {", "for _, table := range append(append([]string{}, tables...), holders...) {"))
		t.Logf("with the locks held during the comparison the longest read took %v and the longest write %v, of %v until the tables were gone; the limit is %v",
			s.inDrop.read.Round(time.Millisecond), s.inDrop.write.Round(time.Millisecond), s.took.Round(time.Millisecond), store.BackgroundLockBound)
		if s.inDrop.write <= store.BackgroundLockBound {
			t.Errorf("the longest write took %v, want more than %v, or this check cannot see a held lock", s.inDrop.write, store.BackgroundLockBound)
		}
	})
}

func tcFingerprint(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select 'rows of ' || c.relname, (xpath('/row/n/text()', query_to_xml(format('select count(*) || '' rows, sum '' || coalesce(sum(hashtextextended(t::text, 0)), 0) as n from public.%I t', c.relname), false, true, '')))[1]::text
			from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
		union all select 'functions', count(*) || ' ' || md5(string_agg(p.oid::regprocedure::text || coalesce(p.prosrc, '') || coalesce(pg_get_function_sqlbody(p.oid), ''), '|' order by p.oid::regprocedure::text)) from pg_proc p where p.pronamespace = 'public'::regnamespace
		union all select 'triggers', count(*) || ' ' || md5(string_agg(tgrelid::regclass::text || pg_get_triggerdef(oid) || tgenabled::text, '|' order by tgrelid::regclass::text, tgname)) from pg_trigger where not tgisinternal
		union all select 'policies', count(*) || ' ' || md5(string_agg(polrelid::regclass::text || polname || coalesce(pg_get_expr(polqual, polrelid), '') || coalesce(pg_get_expr(polwithcheck, polrelid), ''), '|' order by polrelid::regclass::text, polname)) from pg_policy
		union all select 'columns', count(*) || ' ' || md5(string_agg(table_name || column_name || data_type || coalesce(column_default, ''), '|' order by table_name, column_name)) from information_schema.columns where table_schema = 'public'
		union all select 'constraints', count(*) || ' ' || md5(string_agg(conrelid::regclass::text || conname || pg_get_constraintdef(oid), '|' order by conrelid::regclass::text, conname)) from pg_constraint where connamespace = 'public'::regnamespace
		union all select 'indexes', count(*) || ' ' || md5(string_agg(indexdef, '|' order by indexname)) from pg_indexes where schemaname = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]string{}
	var name, value string
	if _, err := pgx.ForEachRow(rows, []any{&name, &value}, func() error { held[name] = value; return nil }); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestTChecksRefusal(t *testing.T) {
	current := currentTwoBuildExecutable(t)
	database := tcReleased(t, "release_one_rows.sql")
	page := lanePage(t)
	declared := migrateRead[int](t, database, `select count(*)::int from index_build_declarations`)
	requireLaneMigrate(t, database, page, startLaneMigrate(t, openReleaseBeforeBuild(t).executable(), databaseURLOf(t, database), page, nil))
	t.Logf("the migrate of release 1 ran on the database, as in its deploy; it took index_build_declarations from %d rows to %d", declared, migrateRead[int](t, database, `select count(*)::int from index_build_declarations`))
	tcScript(t, database, `update moved_posts_copy set done = false`)
	before := tcFingerprint(t, database)
	step := startLaneMigrate(t, current, databaseURLOf(t, database), page, nil)
	finishLaneMigrate(t, step, 1)
	const state = "the copy of the messages into comments has not ended"
	for line := range strings.Lines(step.Output.String()) {
		if strings.Contains(line, state) {
			t.Logf("envoy-dispatch migrate exits 1 and says: %s", strings.TrimSpace(line))
		}
	}
	if !strings.Contains(step.Output.String(), state) {
		t.Errorf("the refusal does not name the state:\n%s", step.Output)
	}
	after, changed := tcFingerprint(t, database), 0
	for name, was := range before {
		if is := after[name]; is != was {
			changed++
			t.Errorf("the refused migrate changed %s: %s, was %s", name, is, was)
		}
	}
	for name := range after {
		if _, held := before[name]; !held {
			changed++
			t.Errorf("the refused migrate made %s", name)
		}
	}
	t.Logf("of %d things compared (the rows of each table, functions, triggers, policies, columns, constraints, indexes) %d changed", len(before), changed)
	tcScript(t, database, `update moved_posts_copy set done = true`)
	commit := requireLaneMigrate(t, database, page, startLaneMigrate(t, current, databaseURLOf(t, database), page, nil))
	differ := 0
	for name, is := range tcFingerprint(t, database) {
		if before[name] != is {
			differ++
		}
	}
	t.Logf("control: once the copy has ended the same command exits 0 as build %s, and %d of these things differ", commit, differ)
	if differ == 0 {
		t.Error("the fingerprint does not see a migration that ran")
	}
}
