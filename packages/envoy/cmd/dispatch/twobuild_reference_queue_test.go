//go:build twobuild

package main

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lateQuestion = "q1"

type lateQuestionWorld struct {
	builds        *twoBuilds
	project       string
	target        string
	issue, spec   string
	texts         map[string]string
	question      string
	documentNamed bool
}

func newLateQuestionWorld(t *testing.T, builds *twoBuilds, writer *dispatchProcess, project, target string) *lateQuestionWorld {
	t.Helper()
	w := &lateQuestionWorld{builds: builds, project: project, target: target}
	w.issue, w.spec = createDocument(t, writer, project, "Texts that name a question before it stands", "Context\n")
	body := "Answered by #" + lateQuestion + ", as dispatch://" + target + " says."
	issue, actor := "/api/v1/issues/"+w.issue, seedSession("twobuild-late-question")
	ref := func(kind string, answer []byte) string {
		return "dispatch://" + w.issue + "/" + kind + "/" + seededID(t, "the "+kind, answer)
	}
	post := "message"
	if writer == builds.b {
		post = "comment"
	}
	w.texts = map[string]string{
		"comment": ref("comment", seedAgentCall(t, writer, http.MethodPost, issue+"/comments", map[string]any{"body": body, "actor": actor}, http.StatusCreated)),
		"message": ref(post, writer.call(t, http.MethodPost, issue+"/messages", jsonBody(t, map[string]any{"body": body}), http.StatusCreated)),
		"ask":     ref("ask", seedAgentCall(t, writer, http.MethodPost, issue+"/asks", map[string]any{"question": body, "actor": actor}, http.StatusCreated)),
	}
	return w
}

func (w *lateQuestionWorld) addQuestion(t *testing.T, writer *dispatchProcess) {
	t.Helper()
	writer.call(t, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits",
		jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + lateQuestion + "}\nWhich way?\n:::\n"}}}), http.StatusOK)
	w.question = blockAskOf(t, writer, w.issue, lateQuestion)
	waitForSettlementOwed(t, w.builds.database, w.spec, false)
}

func (w *lateQuestionWorld) nameTheTargetInTheDocument(t *testing.T, writer *dispatchProcess) {
	t.Helper()
	appendParagraph(t, writer, w.spec, "See dispatch://"+w.target+".")
	w.documentNamed = true
}

func (w *lateQuestionWorld) unlinked(t *testing.T, reader *dispatchProcess) []string {
	t.Helper()
	var missing []string
	require := func(what, ref string, wanted ...string) {
		var read model.GraphReferences
		getJSON(t, reader, "/api/v1/references?"+url.Values{"from": {ref}}.Encode(), &read)
		held := map[string]bool{}
		for _, edge := range read.Edges {
			if edge.Direction == "out" {
				held[edge.Node.Kind+" "+edge.Node.ID] = true
			}
		}
		for _, one := range wanted {
			if !held[one] {
				missing = append(missing, what+" to "+one)
			}
		}
	}
	for _, what := range slices.Sorted(maps.Keys(w.texts)) {
		require(what, w.texts[what], "ask "+w.question, "issue "+w.target)
	}
	if w.documentNamed {
		require("document", "dispatch://"+w.issue+"/spec", "issue "+w.target)
	}
	return missing
}

func (w *lateQuestionWorld) requireLinked(t *testing.T, when string, reader *dispatchProcess) {
	t.Helper()
	wakeTwoBuildBlockIndexUntil(t, w.builds.database, fmt.Sprintf("%s: the %s to read each text of %s with its links (the links it has not)",
		when, w.builds.buildName(reader), w.issue), func() (string, bool) {
		missing := w.unlinked(t, reader)
		return strings.Join(missing, ", "), len(missing) == 0
	})
}

func TestTextsThatNameAQuestionWrittenLaterKeepTheirLinksAcrossBuilds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{blockIndexWakeSetting: "1"}
	previous := builds.startPrevious(t, env)
	project := uniqueProjectKey(t, "LATE")
	previous.createProject(t, project, "Questions written after the texts that name them")
	target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
	before := newLateQuestionWorld(t, builds, previous, project, target)

	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, env)
	before.addQuestion(t, previous)
	before.requireLinked(t, "written by the previous build before this build started", current)

	worlds := []*lateQuestionWorld{before}
	for _, writer := range []*dispatchProcess{previous, current} {
		reader := current
		if writer == current {
			reader = previous
		}
		w := newLateQuestionWorld(t, builds, writer, project, target)
		w.addQuestion(t, writer)
		w.nameTheTargetInTheDocument(t, writer)
		w.requireLinked(t, "written by the "+builds.buildName(writer)+" beside the other", reader)
		worlds = append(worlds, w)
	}

	stop(t, current, previous)
	previous = builds.startPrevious(t, env)
	for _, w := range worlds {
		w.requireLinked(t, "after a return to the previous build", previous)
	}
	alone := newLateQuestionWorld(t, builds, previous, project, target)
	alone.addQuestion(t, previous)
	alone.nameTheTargetInTheDocument(t, previous)
	alone.requireLinked(t, "written after a return to the previous build", previous)
	for line := range strings.Lines(previous.Output.String()) {
		if !strings.Contains(line, "does not exist (SQLSTATE") {
			continue
		}
		if strings.Contains(line, "refs_") || strings.Contains(line, "block_grammar_") {
			t.Errorf("the previous build misses a thing of the queues of references: %s", line)
		}
	}
}

func TestTextsThatWaitInThePreviousBuildsQueueAreReadAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		kept bool
	}{
		{"its rows stand", true},
		{"control: its rows are gone", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			builds := newTwoBuildsOnThePreviousSchema(t)
			dispatchSlots.reserve(t, 1)
			env := map[string]string{blockIndexWakeSetting: "1"}
			previous := builds.startPrevious(t, env)
			project := uniqueProjectKey(t, "WAIT")
			previous.createProject(t, project, "Texts that wait in a queue of the previous build")
			target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
			w := newLateQuestionWorld(t, builds, previous, project, target)
			release := holdWorkerLeases(t, "before the question is written", builds.database, append([]string{docs.BlockIndexLease}, formsLeases...), previous)
			w.addQuestion(t, previous)
			stop(t, previous)
			if waiting := queryRows(t, builds, "read the document's scope in the previous build's queue",
				`select kind from refs_grammar_owed where kind = 'scope' and id = $1::uuid`, w.spec); len(waiting) != 1 {
				t.Fatalf("the previous build's queue holds %d scopes of the document, want 1: this row proves nothing", len(waiting))
			}
			if _, err := builds.database.Pool.Exec(testwait.Context(t), `
				with seeded as (delete from refs_one_source_seed_owed)
				update refs_one_source_seed_cursor set done_at = now() where done_at is null
			`); err != nil {
				t.Fatalf("end the previous build's seed, so that the scope alone owes the texts: %v", err)
			}
			if !row.kept {
				if _, err := builds.database.Pool.Exec(testwait.Context(t), `with grammar as (delete from refs_grammar_owed) delete from refs_forms_owed where kind = 'scope'`); err != nil {
					t.Fatalf("take the scope from each queue that holds it: %v", err)
				}
			}
			release()

			builds.migrateLane(t, builds.executable)
			current := builds.startCurrent(t, env)
			if row.kept {
				w.requireLinked(t, "owed by the previous build alone", current)
				return
			}
			awaitNothingOwed(t, builds.database)
			want := []string{"ask to ask " + w.question, "comment to ask " + w.question, "message to ask " + w.question}
			if missing := w.unlinked(t, current); !slices.Equal(missing, want) {
				t.Fatalf("with the scope in no queue, the texts miss the links %v, want %v", missing, want)
			}
		})
	}
}

func forEachOlderBuild(t *testing.T, check func(*testing.T, previousBuild)) {
	t.Helper()
	t.Run("previous-release", func(t *testing.T) { t.Parallel(); check(t, openPreviousBuild(t)) })
	t.Run("rollback-floor", func(t *testing.T) { t.Parallel(); check(t, openRollbackFloorBuild(t)) })
}

func onTheSchemaOf(t *testing.T, build previousBuild) *twoBuilds {
	t.Helper()
	b := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), previousOnlyDatabase(t, build))
	requireEarlierBuildAlone(t, b.database, build.commit)
	return b
}

func zzExec(t *testing.T, b *twoBuilds, what, sql string, args ...any) {
	t.Helper()
	if _, err := b.database.Pool.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

var zzScopeFunctions = []string{"refs_grammar_owe_version", "refs_grammar_owe_ask_scope"}

func TestZZEachBuildAloneReadsTheScopeThatTheOtherWrote(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		for _, row := range []struct {
			name             string
			writerIsPrevious bool
			both             bool
			returned         bool
		}{
			{"the older build wrote it, this one reads", true, true, false},
			{"the older build wrote it after a return, this one reads after a second upgrade", true, true, true},
			{"control: the older build wrote it, the trigger owes its queue alone", true, false, false},
			{"this build wrote it, the older one reads", false, true, false},
			{"control: this build wrote it, the trigger owes its queue alone", false, false, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				builds := onTheSchemaOf(t, older)
				dispatchSlots.reserve(t, 1)
				env := map[string]string{blockIndexWakeSetting: "1"}
				writer := builds.startPrevious(t, env)
				project := uniqueProjectKey(t, "SOLO")
				writer.createProject(t, project, "Scopes that one build writes and the other reads")
				target, _ := createDocument(t, writer, project, "The issue each text names", "Context\n")
				var before []string
				for _, name := range zzScopeFunctions {
					before = append(before, queryRows(t, builds, "read the function before the change", `select pg_get_functiondef(('public.' || $1)::regproc)`, name)...)
				}
				builds.migrateLane(t, builds.executable)
				if !row.writerIsPrevious {
					stop(t, writer)
					writer = builds.startCurrent(t, env)
				}
				if row.returned {
					stop(t, writer)
					stop(t, builds.startCurrent(t, env))
					writer = builds.startPrevious(t, env)
				}
				drained := func(p *dispatchProcess) func() (string, bool) {
					query := `select 'forms ' || kind || ' ' || id from refs_forms_owed where kind <> 'message'`
					if p == builds.a {
						query = `select 'forms ' || kind || ' ' || id from refs_forms_owed where kind <> 'scope'
							union all select 'grammar ' || kind || ' ' || id from refs_grammar_owed`
					}
					return func() (string, bool) {
						rows := queryRows(t, builds, "read what the build still owes", query)
						return strings.Join(rows, ", "), len(rows) == 0
					}
				}
				w, witness := newLateQuestionWorld(t, builds, writer, project, target), newLateQuestionWorld(t, builds, writer, project, target)
				waitForSettlementOwed(t, builds.database, w.spec, false)
				waitForSettlementOwed(t, builds.database, witness.spec, false)
				wakeTwoBuildBlockIndexUntil(t, builds.database, "the writer to read each text once", drained(writer))

				if !row.both {
					if row.writerIsPrevious {
						for _, definition := range before {
							zzExec(t, builds, "put the function of the older schema back", definition)
						}
					} else {
						for _, name := range zzScopeFunctions {
							definition := queryRows(t, builds, "read the function", `select pg_get_functiondef(('public.' || $1)::regproc)`, name)[0]
							cut := strings.ReplaceAll(definition, "insert into refs_grammar_owed (kind, id, enqueued_at)", "insert into zz_elsewhere (kind, id, enqueued_at)")
							if cut == definition {
								t.Fatalf("the function %s writes no refs_grammar_owed: this control proves nothing\n%s", name, definition)
							}
							zzExec(t, builds, "make the other table", `create table if not exists public.zz_elsewhere (like public.refs_grammar_owed including all)`)
							zzExec(t, builds, "let each role write it", `grant all on public.zz_elsewhere to public`)
							zzExec(t, builds, "let the function owe refs_forms_owed alone", cut)
						}
					}
				}
				release := holdWorkerLeases(t, "before the question is written", builds.database, append([]string{docs.BlockIndexLease}, formsLeases...), writer)
				zzExec(t, builds, "clear both queues, so that the question alone owes",
					`with a as (delete from refs_forms_owed), b as (delete from refs_grammar_owed), c as (delete from block_grammar_owed), d as (delete from refs_one_source_seed_owed), e as (delete from refs_one_source_owed)
					update refs_one_source_seed_cursor set done_at = now() where done_at is null`)
				w.addQuestion(t, writer)
				if !row.both {
					witness.addQuestion(t, writer)
				}
				stop(t, writer)
				rows := queryRows(t, builds, "read both queues", `select 'refs_forms_owed ' || kind || ' ' || case when id = $1::uuid then 'the document' when id = $2::uuid then 'the question' else id::text end from refs_forms_owed
					union all select 'refs_grammar_owed ' || kind || ' ' || case when id = $1::uuid then 'the document' when id = $2::uuid then 'the question' else id::text end from refs_grammar_owed order by 1`, w.spec, w.question)
				t.Logf("OWED %s: %s", row.name, strings.Join(rows, "; "))
				for what, ref := range w.texts {
					id := ref[strings.LastIndex(ref, "/")+1:]
					if strings.Contains(strings.Join(rows, ";"), id) {
						t.Fatalf("the %s is owed by itself: this row does not prove the scope: %v", what, rows)
					}
				}
				if !row.both {
					zzExec(t, builds, "owe the witness in each queue, after the document", `with a as (insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', $1::uuid, clock_timestamp()) on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at)
						insert into refs_forms_owed (kind, id, enqueued_at) values ('scope', $1::uuid, clock_timestamp()) on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at`, witness.spec)
				}
				release()

				var reader *dispatchProcess
				if row.writerIsPrevious {
					reader = builds.startCurrent(t, env)
				} else {
					reader = builds.startPrevious(t, env)
				}
				if row.both {
					w.requireLinked(t, "owed by the other build alone", reader)
					t.Logf("LINKED %s", row.name)
					return
				}
				witness.requireLinked(t, "the witness, owed after the document in each queue", reader)
				wakeTwoBuildBlockIndexUntil(t, builds.database, "the reader to drain what it reads", drained(reader))
				want := []string{"ask to ask " + w.question, "comment to ask " + w.question, "message to ask " + w.question}
				if missing := w.unlinked(t, reader); !slices.Equal(missing, want) {
					t.Fatalf("with the scope in the writer's queue alone, the texts miss the links %v, want %v", missing, want)
				}
				t.Logf("CONTROL misses the three links, and its witness has them: %s", row.name)
			})
		}
	})
}

func TestZZTheCopyOfTheTextsThatWait(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		for _, copied := range []bool{true, false} {
			name := "the step copied the scope"
			if !copied {
				name = "control: the copy of one scope is taken back"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				builds := onTheSchemaOf(t, older)
				dispatchSlots.reserve(t, 1)
				env := map[string]string{blockIndexWakeSetting: "1"}
				previous := builds.startPrevious(t, env)
				project := uniqueProjectKey(t, "COPY")
				previous.createProject(t, project, "Scopes that wait when the step runs")
				target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
				w, witness := newLateQuestionWorld(t, builds, previous, project, target), newLateQuestionWorld(t, builds, previous, project, target)
				release := holdWorkerLeases(t, "before the questions are written", builds.database, append([]string{docs.BlockIndexLease}, formsLeases...), previous)
				w.addQuestion(t, previous)
				witness.addQuestion(t, previous)
				stop(t, previous)
				zzExec(t, builds, "end the older build's seed, so that the scopes alone owe the texts",
					`with seeded as (delete from refs_one_source_seed_owed) update refs_one_source_seed_cursor set done_at = now() where done_at is null`)
				scopes := `select id::text from %s where kind = 'scope' and id in ($1::uuid, $2::uuid)`
				if old, now := queryRows(t, builds, "read the old queue", fmt.Sprintf(scopes, "refs_grammar_owed"), w.spec, witness.spec),
					queryRows(t, builds, "read the queue that stays", fmt.Sprintf(scopes, "refs_forms_owed"), w.spec, witness.spec); len(old) != 2 || len(now) != 0 {
					t.Fatalf("before the step the old queue holds %v and refs_forms_owed %v, want both scopes and none", old, now)
				}
				release()
				builds.migrateLane(t, builds.executable)
				if got := queryRows(t, builds, "read the queue that stays", fmt.Sprintf(scopes, "refs_forms_owed"), w.spec, witness.spec); len(got) != 2 {
					t.Fatalf("the step copied the scopes %v, want both", got)
				}
				if !copied {
					if gone := queryRows(t, builds, "take the copy back", `delete from refs_forms_owed where kind = 'scope' and id = $1::uuid returning id::text`, w.spec); len(gone) != 1 {
						t.Fatalf("the control took back %v, want one row", gone)
					}
				}
				current := builds.startCurrent(t, env)
				witness.requireLinked(t, "the witness, whose scope the step copied", current)
				if copied {
					w.requireLinked(t, "owed by the older build alone", current)
					t.Logf("COPIED and linked: %s", builds.buildName(previous))
					return
				}
				wakeTwoBuildBlockIndexUntil(t, builds.database, "this build to drain its queue", func() (string, bool) {
					rows := queryRows(t, builds, "read what this build owes", `select kind || ' ' || id from refs_forms_owed where kind <> 'message'`)
					return strings.Join(rows, ", "), len(rows) == 0
				})
				if left := queryRows(t, builds, "read the old queue", fmt.Sprintf(scopes, "refs_grammar_owed"), w.spec, witness.spec); len(left) != 2 {
					t.Errorf("this build left the scopes %v in the old queue, want both", left)
				}
				want := []string{"ask to ask " + w.question, "comment to ask " + w.question, "message to ask " + w.question}
				if missing := w.unlinked(t, current); !slices.Equal(missing, want) {
					t.Fatalf("without the copy, the texts miss the links %v, want %v", missing, want)
				}
				t.Logf("CONTROL without the copy misses the three links, and its witness has them: %s", builds.buildName(previous))
			})
		}
	})
}

type zzWrite struct{ name, sql string }

func zzOwedAfter(t *testing.T, b *twoBuilds, write zzWrite) (owed, changed map[string]bool, err error) {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, queue := range []string{"refs_forms_owed", "refs_grammar_owed", "block_grammar_owed"} {
		if _, err := tx.Exec(ctx, "delete from "+queue); err != nil {
			t.Fatal(err)
		}
	}
	texts := func() map[string]bool {
		held := map[string]bool{}
		rows, err := tx.Query(ctx, `select id || ' ' || md5(body) from comments union all select id || ' ' || md5(body) from messages union all select id || ' ' || md5(question) from asks`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var one string
			if err := rows.Scan(&one); err != nil {
				t.Fatal(err)
			}
			held[one] = true
		}
		return held
	}
	stood := texts()
	tag, err := tx.Exec(ctx, write.sql)
	if err != nil {
		return nil, nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, nil, fmt.Errorf("it wrote no row")
	}
	changed = map[string]bool{}
	for text := range texts() {
		if !stood[text] {
			id, _, _ := strings.Cut(text, " ")
			changed[id] = true
		}
	}
	rows, err := tx.Query(ctx, `select 'forms ' || kind || ' ' || id from refs_forms_owed union all select 'grammar ' || kind || ' ' || id from refs_grammar_owed
		union all select 'block ' || kind || ' ' || id from block_grammar_owed`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	owed = map[string]bool{}
	for rows.Next() {
		var one string
		if err := rows.Scan(&one); err != nil {
			t.Fatal(err)
		}
		owed[one] = true
	}
	return owed, changed, rows.Err()
}

func TestZZEachWriteOwesWhatItOwedBefore(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		builds := onTheSchemaOf(t, older)
		dispatchSlots.reserve(t, 1)
		previous := builds.startPrevious(t, map[string]string{blockIndexWakeSetting: "1"})
		project := uniqueProjectKey(t, "OWES")
		previous.createProject(t, project, "Writes on both schemas")
		target, targetSpec := createDocument(t, previous, project, "The issue each text names", "Context\n")
		w := newLateQuestionWorld(t, builds, previous, project, target)
		w.addQuestion(t, previous)
		actor := seedSession("zz-writes")
		post := func(path string, body map[string]any) string {
			body["actor"] = actor
			return seededID(t, path, seedAgentCall(t, previous, http.MethodPost, path, body, http.StatusCreated))
		}
		issue := "/api/v1/issues/" + w.issue
		block := "Text that names a block, dispatch://" + w.issue + "/spec#b-" + lateQuestion + "."
		root := post(issue+"/comments", map[string]any{"body": block})
		post(issue+"/comments", map[string]any{"body": block + " A reply.", "reply_to": root})
		asked := post(issue+"/asks", map[string]any{"question": block})
		inThread := seededID(t, "a comment in the thread of the question", seedAgentCall(t, previous, http.MethodPost, issue+"/comments", map[string]any{"body": block + " In the thread.", "ask_id": w.question, "actor": actor}, http.StatusCreated))
		message := seededID(t, "a message", previous.call(t, http.MethodPost, issue+"/messages", jsonBody(t, map[string]any{"body": block}), http.StatusCreated))
		stop(t, previous)
		if len(queryRows(t, builds, "look for the message", "select id::text from messages where id = $1::uuid", message)) == 0 {
			message = queryRows(t, builds, "write a message as the release before the move does",
				"insert into messages (issue_key, author, body) select issue_key, author, body from comments where id = $1::uuid returning id::text", message)[0]
			t.Logf("WRITTEN BY HAND: %s stores no message, so the row of messages is the one a build before it writes", builds.previousName())
		}

		special := map[string]string{
			"issue_key": "'" + target + "'", "artifact_id": "'" + targetSpec + "'", "block_artifact_id": "'" + targetSpec + "'",
			"anchor": `jsonb_set(coalesce(anchor, '{}'), '{artifact_id}', to_jsonb('` + targetSpec + `'::text))`,
			"ask_id": "'" + asked + "'", "reply_to": "'" + root + "'",
		}
		var writes []zzWrite
		fresh := func() string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", len(writes)+1) }
		for _, of := range []struct{ table, name, id string }{
			{"comments", "a comment", root}, {"comments", "a comment in a question's thread", inThread}, {"asks", "an ask", asked}, {"asks", "a block's question", w.question}, {"messages", "a message", message},
		} {
			var columns, values []string
			for _, column := range queryRows(t, builds, "read the columns", `select attname || ' ' || format_type(atttypid, null) from pg_attribute
				where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = '' and attidentity = '' and attname <> 'id' order by attnum`, of.table) {
				name, kind, _ := strings.Cut(column, " ")
				value, held := special[name]
				columns = append(columns, name)
				if name == "block_id" {
					values = append(values, "case when block_id is not null then 'q9' end")
				} else {
					values = append(values, name)
				}
				switch {
				case held:
				case kind == "text":
					value = "coalesce(" + name + ", '') || ' changed'"
				case kind == "jsonb":
					value = "case when jsonb_typeof(" + name + ") = 'array' then " + name + " || '[\"changed\"]' else coalesce(" + name + ", '{}') || '{\"changed\": true}' end"
				case kind == "boolean":
					value = "not coalesce(" + name + ", false)"
				case strings.HasPrefix(kind, "timestamp"):
					value = "now() + interval '1 day'"
				case kind == "integer" || kind == "bigint":
					value = "coalesce(" + name + ", 0) + 1"
				case kind == "uuid":
					value = "gen_random_uuid()"
				default:
					value = "null"
				}
				writes = append(writes, zzWrite{of.name + ": " + name + " changes", fmt.Sprintf("update %s set %s = %s where id = '%s'", of.table, name, value, of.id)},
					zzWrite{of.name + ": " + name + " is written as it was", fmt.Sprintf("update %s set %s = %s where id = '%s'", of.table, name, name, of.id)})
			}
			writes = append(writes, zzWrite{"new: " + of.name, fmt.Sprintf("insert into %s (id, %s) select '%s', %s from %s where id = '%s'",
				of.table, strings.Join(columns, ", "), fresh(), strings.Join(values, ", "), of.table, of.id)})
		}
		for _, post := range []struct{ name, table, columns, values, from string }{
			{"new: a comment on a document", "comments", "artifact_id", "'" + w.spec + "'::uuid", "comments where id = '" + root + "'"},
			{"new: a comment to a session", "comments", "direct_session_id", "'zz-direct'", "comments where id = '" + root + "'"},
			{"new: a message to a session", "messages", "target", "'session:zz-direct'", "messages where id = '" + message + "'"},
			{"new: a reply to a message", "messages", "issue_key, in_reply_to", "issue_key, id", "messages where id = '" + message + "'"},
		} {
			writes = append(writes, zzWrite{post.name, fmt.Sprintf("insert into %s (id, author, body, %s) select '%s', author, body, %s from %s",
				post.table, post.columns, fresh(), post.values, post.from)})
		}
		writes = append(writes, zzWrite{"a new version of the document", "insert into artifact_versions (artifact_id, number, markdown) select artifact_id, max(number) + 1, 'A new text' from artifact_versions where artifact_id = '" + w.spec + "' group by artifact_id"},
			zzWrite{"the links of a comment go", "delete from comment_block_refs"}, zzWrite{"the links of an ask go", "delete from ask_block_refs"},
			zzWrite{"the links of a message go", "delete from message_block_refs"}, zzWrite{"the links of a document go", "delete from block_refs"}, zzWrite{"every reference goes", "delete from refs"})

		before, refused := map[string]map[string]bool{}, map[string]string{}
		for _, write := range writes {
			owed, _, err := zzOwedAfter(t, builds, write)
			if err != nil {
				refused[write.name] = err.Error()
				continue
			}
			before[write.name] = owed
		}
		builds.migrateLane(t, builds.executable)
		for _, line := range queryRows(t, builds, "read the functions and the triggers of the queues", `
			select 'function ' || proname || ' ' || md5(pg_get_functiondef(oid)) from pg_proc
			where pronamespace = 'public'::regnamespace and prokind = 'f' and proname ~ '^(refs_.*(ow|relay)|block_grammar_|item_blocks_owe|message_comments_make|write_comment_of_message)'
			union all
			select 'trigger ' || tgrelid::regclass || ' ' || tgname || ' ' || md5(pg_get_triggerdef(oid)) from pg_trigger
			where not tgisinternal and (tgname ~ '(grammar|forms_owed)' or tgname = 'write_comment_of_message')
			order by 1`) {
			t.Logf("SCHEMA %s", line)
			for _, gone := range []string{"function refs_grammar_owe ", "function block_grammar_owe ", "_relay ", "_block_grammar_owed ", "_decisions_forms_owed_insert "} {
				if strings.Contains(line, gone) {
					t.Errorf("after the step the database still has %s", line)
				}
			}
		}
		var compared, owedOnce int
		for _, write := range writes {
			was, ran := before[write.name]
			if !ran {
				t.Logf("NOT RUN %s: %.200s", write.name, refused[write.name])
				continue
			}
			now, changed, err := zzOwedAfter(t, builds, write)
			if err != nil && strings.Contains(err.Error(), "comments_broadcast_id_fkey") {
				t.Logf("NOT COMPARED %s: refused by a key that #11493 adds, as the release with #11493 refuses it before the step: %v", write.name, err)
				continue
			}
			if err != nil {
				t.Errorf("%s: refused after the migration only: %v", write.name, err)
				continue
			}
			compared++
			if len(was) > 0 {
				owedOnce++
			}
			for row := range was {
				queue, text, _ := strings.Cut(row, " ")
				if !now["forms "+text] {
					t.Logf("DIFFERENCE %s: %s owed %s, and refs_forms_owed does not now", write.name, queue, text)
				}
				kind, id, _ := strings.Cut(text, " ")
				if !now["forms "+text] && (queue != "block" || changed[id]) {
					t.Errorf("%s: this build misses %s, which %s owed", write.name, text, queue)
				}
				if onMessage := strings.Contains(write.name, "message"); onMessage && kind == "message" && changed[id] && !now["forms comment "+id] {
					t.Errorf("%s: this build reads the message %s as a comment, and the comment is not owed: %v", write.name, id, slices.Sorted(maps.Keys(now)))
				}
			}
			for row := range now {
				queue, text, _ := strings.Cut(row, " ")
				if strings.HasPrefix(text, "scope ") && !(now["forms "+text] && now["grammar "+text]) {
					t.Errorf("%s: %s is in %s alone", write.name, text, queue)
				}
			}
			if len(was) > 0 || len(now) > 0 {
				t.Logf("WRITE %s: before %v, after %v", write.name, slices.Sorted(maps.Keys(was)), slices.Sorted(maps.Keys(now)))
			}
		}
		t.Logf("COMPARED %d writes, %d of which owed a text before; %d not run", compared, owedOnce, len(refused))
		if owedOnce < 10 {
			t.Errorf("only %d writes owed a text before the change: the comparison proves little", owedOnce)
		}
	})
}

func TestZZTheLongestWriteWhileTheStepRuns(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		builds := onTheSchemaOf(t, older)
		dispatchSlots.reserve(t, 1)
		previous := builds.startPrevious(t, map[string]string{blockIndexWakeSetting: "1"})
		project := uniqueProjectKey(t, "LOAD")
		previous.createProject(t, project, "Writes while the step runs")
		target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
		w := newLateQuestionWorld(t, builds, previous, project, target)
		issue := "/api/v1/issues/" + w.issue
		text := func(n int) string { return fmt.Sprintf("Text %d names dispatch://%s.", n, target) }
		agent := http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
		loads := map[string]*agreementLoad{}
		for name, write := range map[string]func(n int) error{
			"comments": func(n int) error {
				_, err := previous.tryCall(http.MethodPost, issue+"/comments", jsonBody(t, map[string]any{"body": text(n)}), http.StatusCreated)
				return err
			},
			"messages": func(n int) error {
				_, err := previous.tryCall(http.MethodPost, issue+"/messages", jsonBody(t, map[string]any{"body": text(n)}), http.StatusCreated)
				return err
			},
			"asks": func(n int) error {
				answer, err := previous.trySend(http.MethodPost, issue+"/asks", jsonBody(t, map[string]any{"question": text(n), "actor": seedSession("zz-load")}), agent)
				if err == nil && answer.status != http.StatusCreated {
					err = fmt.Errorf("%s", answer)
				}
				return err
			},
			"document edits": func(n int) error {
				_, err := previous.tryCall(http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits",
					jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text(n) + "\n"}}}), http.StatusOK)
				return err
			},
		} {
			loads[name] = startAgreementLoad(t, write)
		}
		for name, load := range loads {
			load.awaitMore(t, "before the step: "+name)
		}
		builds.migrateLane(t, builds.executable)
		for name, load := range loads {
			load.awaitMore(t, "after the step: "+name)
		}
		for name, load := range loads {
			load.finish(t, "MEASURED "+name)
			if load.longest > 3*time.Second {
				t.Errorf("%s: a write took %s, over 3 s", name, load.longest)
			}
		}
	})
}

type zzText struct{ kind, id, queue, issue string }

func TestZZATextInEachQueueIsReadAfterTheStep(t *testing.T) {
	t.Parallel()
	const none = "no queue"
	queues := []string{
		"refs_forms_owed", "refs_grammar_owed", "block_grammar_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
		"refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed", "refs_one_source_seed_owed",
	}
	play := func(t *testing.T, older previousBuild, step, alone bool) {
		builds := onTheSchemaOf(t, older)
		dispatchSlots.reserve(t, 1)
		env := map[string]string{blockIndexWakeSetting: "1"}
		previous := builds.startPrevious(t, env)
		project := uniqueProjectKey(t, "EACH")
		previous.createProject(t, project, "Texts that wait in one queue each")
		w := &lateQuestionWorld{builds: builds, project: project}
		w.issue, w.spec = createDocument(t, previous, project, "Texts that name a question before it stands", "Context\n")
		path, actor := "/api/v1/issues/"+w.issue, seedSession("zz-each-queue")
		var texts []zzText
		for _, queue := range append(slices.Clone(queues), none) {
			body := "Waits in " + queue + ", answered by #" + lateQuestion + "."
			texts = append(texts,
				zzText{"comment", seededID(t, "a comment", seedAgentCall(t, previous, http.MethodPost, path+"/comments", map[string]any{"body": body, "actor": actor}, http.StatusCreated)), queue, w.issue},
				zzText{"ask", seededID(t, "an ask", seedAgentCall(t, previous, http.MethodPost, path+"/asks", map[string]any{"question": body, "actor": actor}, http.StatusCreated)), queue, w.issue},
				zzText{"message", seededID(t, "a message", previous.call(t, http.MethodPost, path+"/messages", jsonBody(t, map[string]any{"body": body}), http.StatusCreated)), queue, w.issue})
			if queue != "block_grammar_owed" {
				issue, document := createDocument(t, previous, project, "A document that waits in "+queue, "See dispatch://"+w.issue+".\n")
				texts = append(texts, zzText{"artifact", document, queue, issue})
			}
		}
		for _, text := range texts {
			if text.kind == "artifact" {
				waitForSettlementOwed(t, builds.database, text.id, false)
			}
		}
		linked := func(reader *dispatchProcess, text zzText, at string) bool {
			from, kind, id := "dispatch://"+text.issue+"/"+at+"/"+text.id, "ask", w.question
			if text.kind == "artifact" {
				from, kind, id = "dispatch://"+text.issue+"/spec", "issue", w.issue
			}
			var read model.GraphReferences
			getJSON(t, reader, "/api/v1/references?"+url.Values{"from": {from}}.Encode(), &read)
			return slices.ContainsFunc(read.Edges, func(edge model.GraphEdge) bool {
				return edge.Direction == "out" && edge.Node.Kind == kind && edge.Node.ID == id
			})
		}
		wakeTwoBuildBlockIndexUntil(t, builds.database, "the writer to index the blocks of each text", func() (string, bool) {
			rows := queryRows(t, builds, "read whose blocks are owed", `select 'comment ' || comment_id from comment_block_state where owed_at is not null
				union all select 'ask ' || ask_id from ask_block_state where owed_at is not null
				union all select 'message ' || message_id from message_block_state where owed_at is not null`)
			for _, text := range texts {
				if text.kind == "artifact" && !linked(previous, text, "") {
					rows = append(rows, "the link of document "+text.id)
				}
			}
			return strings.Join(rows, ", "), len(rows) == 0
		})
		release := holdWorkerLeases(t, "before the question is written", builds.database, append([]string{docs.BlockIndexLease}, formsLeases...), previous)
		w.addQuestion(t, previous)
		stop(t, previous)
		for _, text := range texts {
			if text.kind == "artifact" {
				zzExec(t, builds, "take a document's links away", "delete from refs where from_kind = 'artifact' and from_id = $1", text.id)
				zzExec(t, builds, "take its blocks' links away", "delete from block_refs where artifact_id = $1::uuid", text.id)
			}
		}
		var all, want []string
		for _, queue := range queues {
			zzExec(t, builds, "empty "+queue, "delete from "+queue)
			all = append(all, fmt.Sprintf("select '%s ' || kind || ' ' || id from %s", queue, queue))
		}
		zzExec(t, builds, "end the older build's seed", "update refs_one_source_seed_cursor set done_at = now() where done_at is null")
		for _, text := range texts {
			if text.queue != none {
				zzExec(t, builds, "owe a text in "+text.queue, "insert into "+text.queue+" (kind, id) values ($1, $2::uuid)", text.kind, text.id)
				want = append(want, text.queue+" "+text.kind+" "+text.id)
			}
		}
		slices.Sort(want)
		got := queryRows(t, builds, "read every queue", strings.Join(all, " union all "))
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("before the step the queues hold\n%s\nwant each text in its own queue alone\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		release()

		knowsTheMove := hasTable(t, builds.database, "moved_posts_copy")
		var reader *dispatchProcess
		owes := "select kind || ' ' || id from refs_forms_owed where kind <> 'message'"
		if step {
			builds.migrateLane(t, builds.executable)
		}
		if alone {
			reader = builds.startPrevious(t, env)
			owes = "select q from (" + strings.Join(all, " union all ") + ") waits(q)"
			if knowsTheMove {
				owes += " where q not like '% message %'"
			}
		} else {
			reader = builds.startCurrent(t, env)
		}
		moved := knowsTheMove || !alone
		var unread []string
		for _, text := range texts {
			if knowsTheMove && text.kind == "message" && text.queue != none && (!step || text.queue == "refs_forms_owed") {
				unread = append(unread, "the message of "+text.queue)
			}
		}
		missing := func(control bool) []string {
			var out []string
			for _, text := range texts {
				if (text.queue == none) != control {
					continue
				}
				at := text.kind
				if moved && at == "message" {
					at = "comment"
				}
				if !linked(reader, text, at) {
					out = append(out, "the "+text.kind+" of "+text.queue)
				}
			}
			return out
		}
		wakeTwoBuildBlockIndexUntil(t, builds.database, "each text that waited in one queue to have its link (those without)", func() (string, bool) {
			left := missing(false)
			return strings.Join(left, ", "), !slices.ContainsFunc(left, func(one string) bool { return !slices.Contains(unread, one) })
		})
		wakeTwoBuildBlockIndexUntil(t, builds.database, "the reader to drain what it reads", func() (string, bool) {
			rows := queryRows(t, builds, "read what the reader owes", owes)
			return strings.Join(rows, ", "), len(rows) == 0
		})
		if left := missing(true); !slices.Equal(left, []string{"the comment of " + none, "the ask of " + none, "the message of " + none, "the artifact of " + none}) {
			t.Errorf("the texts of no queue miss their links: %v; want both, or the rows prove nothing", left)
		}
		if left := missing(false); !slices.Equal(left, unread) {
			t.Errorf("the reader left unread %v, want %v", left, unread)
		}
		t.Logf("EACH QUEUE of %s, after the step: %v, read by %s: %d of %d texts linked, not read: %v; messages are read as comments: %v; CONTROL: the four texts of no queue have no link",
			builds.previousName(), step, builds.buildName(reader), len(want)-len(unread), len(want), unread, moved)
	}
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		t.Run("this build reads after the step", func(t *testing.T) { t.Parallel(); play(t, older, true, false) })
		t.Run("the older build alone reads, with no step", func(t *testing.T) { t.Parallel(); play(t, older, false, true) })
		t.Run("the older build alone reads after the step", func(t *testing.T) { t.Parallel(); play(t, older, true, true) })
	})
}

func TestZZTheLastBatchOfASeedThatEndsDuringTheCopyIsRead(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		builds := onTheSchemaOf(t, older)
		dispatchSlots.reserve(t, 1)
		env := map[string]string{blockIndexWakeSetting: "1"}
		previous := builds.startPrevious(t, env)
		project := uniqueProjectKey(t, "LAST")
		previous.createProject(t, project, "A seed that ends while the step copies")
		target, _ := createDocument(t, previous, project, "The issue that each document names", "Context\n")
		names := []string{"the document of the last batch", "the document that waits in refs_store_forms_owed"}
		issues, documents := make([]string, len(names)), make([]string, len(names))
		for at, name := range names {
			issues[at], documents[at] = createDocument(t, previous, project, name, "See dispatch://"+target+".\n")
		}
		for _, document := range documents {
			waitForSettlementOwed(t, builds.database, document, false)
		}
		unlinked := func(reader *dispatchProcess) []string {
			var out []string
			for at, issue := range issues {
				var read model.GraphReferences
				getJSON(t, reader, "/api/v1/references?"+url.Values{"from": {"dispatch://" + issue + "/spec"}}.Encode(), &read)
				if !slices.ContainsFunc(read.Edges, func(edge model.GraphEdge) bool {
					return edge.Direction == "out" && edge.Node.Kind == "issue" && edge.Node.ID == target
				}) {
					out = append(out, names[at])
				}
			}
			return out
		}
		wakeTwoBuildBlockIndexUntil(t, builds.database, "the writer to link both documents (those without)", func() (string, bool) {
			left := unlinked(previous)
			return strings.Join(left, ", "), len(left) == 0
		})
		stop(t, previous)
		for _, document := range documents {
			zzExec(t, builds, "take a document's links away", "delete from refs where from_kind = 'artifact' and from_id = $1", document)
			zzExec(t, builds, "take its blocks' links away", "delete from block_refs where artifact_id = $1::uuid", document)
		}
		for _, queue := range []string{
			"refs_forms_owed", "refs_grammar_owed", "block_grammar_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
			"refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed", "refs_one_source_seed_owed",
		} {
			zzExec(t, builds, "empty "+queue, "delete from "+queue)
		}
		zzExec(t, builds, "owe the witness", "insert into refs_store_forms_owed (kind, id) values ('artifact', $1::uuid)", documents[1])
		zzExec(t, builds, "end the seed of each other kind", "update refs_one_source_seed_cursor set done_at = coalesce(done_at, now()) where kind <> 'artifact'")
		zzExec(t, builds, "leave the seed of documents unfinished", "update refs_one_source_seed_cursor set done_at = null where kind = 'artifact'")
		if rows := queryRows(t, builds, "read the seed", "select kind from refs_one_source_seed_cursor where done_at is null"); !slices.Equal(rows, []string{"artifact"}) {
			t.Fatalf("the kinds with an unfinished seed are %v, want artifact alone", rows)
		}
		zzExec(t, builds, "make the last batch", `create function zz_last_batch() returns trigger language plpgsql as $f$
			begin
				if current_query() like '%v_unseeded%' then
					insert into public.refs_one_source_seed_owed (kind, id) values ('artifact', '`+documents[0]+`') on conflict do nothing;
					update public.refs_one_source_seed_cursor set done_at = now() where kind = 'artifact' and done_at is null;
				end if;
				return null;
			end;
			$f$`)
		zzExec(t, builds, "end the seed once the copy has read the queues", "create trigger zz_last_batch before insert on refs_forms_owed for each statement execute function zz_last_batch()")

		builds.migrateLane(t, builds.executable)
		if rows := queryRows(t, builds, "read the last batch", "select id::text from refs_one_source_seed_owed"); !slices.Equal(rows, documents[:1]) {
			t.Fatalf("the seed's queue holds %v after the step, want the last batch %s: the batch did not run during the copy", rows, documents[0])
		}
		zzExec(t, builds, "take the last batch's trigger away", "drop trigger zz_last_batch on refs_forms_owed")
		zzExec(t, builds, "take its function away", "drop function zz_last_batch()")
		owed := queryRows(t, builds, "read what this build owes", "select kind || ' ' || id from refs_forms_owed order by 1")
		current := builds.startCurrent(t, env)
		wakeTwoBuildBlockIndexUntil(t, builds.database, "this build to read what it owes", func() (string, bool) {
			rows := queryRows(t, builds, "read what this build owes", "select kind || ' ' || id from refs_forms_owed where kind <> 'message'")
			return strings.Join(rows, ", "), len(rows) == 0
		})
		left := unlinked(current)
		if len(left) != 0 {
			t.Errorf("LAST BATCH of %s: this build read all it owes, and these have no link: %v", builds.previousName(), left)
			return
		}
		t.Logf("LAST BATCH of %s: the seed of documents ended during the copy; the step owed %d texts, and both documents have their link", builds.previousName(), len(owed))
	})
}

func TestZZQuestionsWrittenWhileTheStepRunsAreReadByThisBuildAlone(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		builds := onTheSchemaOf(t, older)
		dispatchSlots.reserve(t, 1)
		env := map[string]string{blockIndexWakeSetting: "1"}
		previous := builds.startPrevious(t, env)
		project := uniqueProjectKey(t, "STEP")
		previous.createProject(t, project, "Questions written while the step runs")
		target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
		const beforeTheRule = 6
		worlds := make([]*lateQuestionWorld, 18)
		for at := range worlds {
			worlds[at] = newLateQuestionWorld(t, builds, previous, project, target)
		}
		wakeTwoBuildBlockIndexUntil(t, builds.database, "the writer to index the blocks of each text", func() (string, bool) {
			rows := queryRows(t, builds, "read whose blocks are owed", `select 'comment ' || comment_id from comment_block_state where owed_at is not null
				union all select 'ask ' || ask_id from ask_block_state where owed_at is not null
				union all select 'message ' || message_id from message_block_state where owed_at is not null`)
			return strings.Join(rows, ", "), len(rows) == 0
		})
		release := holdWorkerLeases(t, "while the step runs", builds.database, append([]string{docs.BlockIndexLease}, formsLeases...), previous)
		pool, reading := builds.database.Pool, testwait.Context(t)
		ended, wrote := make(chan struct{}), make(chan error, 1)
		during, afterTheRule := 0, 0
		go func() {
			for at, w := range worlds {
				for waits := at >= beforeTheRule; waits; {
					var stands bool
					if err := pool.QueryRow(reading, `select exists (select from pg_attribute where attrelid = 'refs_forms_owed'::regclass and attname = 'rule')`).Scan(&stands); err != nil {
						wrote <- err
						return
					}
					if waits = !stands; waits {
						time.Sleep(2 * time.Millisecond)
					}
				}
				select {
				case <-ended:
				default:
					during++
					if at >= beforeTheRule {
						afterTheRule++
					}
				}
				if _, err := previous.tryCall(http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits",
					jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + lateQuestion + "}\nWhich way?\n:::\n"}}}), http.StatusOK); err != nil {
					wrote <- fmt.Errorf("question %d: %w", at, err)
					return
				}
			}
			wrote <- nil
		}()
		builds.migrateLane(t, builds.executable)
		close(ended)
		if err := <-wrote; err != nil {
			t.Fatalf("a write while the step runs: %v", err)
		}
		for _, w := range worlds {
			w.question = blockAskOf(t, previous, w.issue, lateQuestion)
			waitForSettlementOwed(t, builds.database, w.spec, false)
			if missing := w.unlinked(t, previous); len(missing) < len(w.texts) {
				t.Fatalf("CONTROL: before this build starts, %s lacks only these links: %v", w.issue, missing)
			}
		}
		stop(t, previous)
		release()
		current := builds.startCurrent(t, env)
		for _, w := range worlds {
			w.requireLinked(t, "a question written by the older build while the step ran", current)
		}
		t.Logf("DURING THE STEP of %s: %d questions written, %d of them started before the step ended and %d of these after refs_forms_owed had its rule; this build alone linked each of their %d texts",
			builds.previousName(), len(worlds), during, afterTheRule, 3*len(worlds))
		if during < beforeTheRule || afterTheRule == 0 {
			t.Errorf("only %d questions were written while the step ran, %d of them between its files", during, afterTheRule)
		}
	})
}

func TestZZALinkToARetiredDecisionsDocumentIsReadAlike(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		builds := onTheSchemaOf(t, older)
		dispatchSlots.reserve(t, 1)
		env := map[string]string{blockIndexWakeSetting: "1"}
		previous := builds.startPrevious(t, env)
		project := uniqueProjectKey(t, "RETD")
		previous.createProject(t, project, "Links to a decisions document")
		target, _ := createDocument(t, previous, project, "The issue whose decisions are named", "Context\n")
		issue, _ := createDocument(t, previous, project, "The issue that holds the texts", "Context\n")
		previous.call(t, http.MethodPost, "/api/v1/issues/"+target+"/artifacts", jsonBody(t, map[string]any{"name": "scratch.md", "content": "We chose HTTP.\n"}), http.StatusCreated)
		if made, err := builds.database.Pool.Exec(t.Context(), `update artifacts set slug = 'decisions-md', name = 'decisions.md' where issue_key = $1 and not is_primary`, target); err != nil || made.RowsAffected() != 1 {
			t.Fatalf("make the document one of decisions, as an older build made it: %v, %d rows", err, made.RowsAffected())
		}
		body := "See dispatch://" + target + "/artifact/decisions-md and dispatch://" + target + "/decisions."
		write := func(p *dispatchProcess) string {
			return seededID(t, "a comment", seedAgentCall(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body, "actor": seedSession("zz-retired")}, http.StatusCreated))
		}
		settled := func(what string, queues ...string) {
			wakeTwoBuildBlockIndexUntil(t, builds.database, what, func() (string, bool) {
				rows := queryRows(t, builds, "read whose blocks are owed", "select 'blocks of ' || comment_id from comment_block_state where owed_at is not null")
				for _, queue := range queues {
					rows = append(rows, queryRows(t, builds, "read "+queue, "select '"+queue+" ' || kind || ' ' || id from "+queue+" where kind = 'comment'")...)
				}
				return strings.Join(rows, ", "), len(rows) == 0
			})
		}
		edges := func(p *dispatchProcess, comment string) []string {
			var read model.GraphReferences
			getJSON(t, p, "/api/v1/references?"+url.Values{"from": {"dispatch://" + issue + "/comment/" + comment}}.Encode(), &read)
			var out []string
			for _, edge := range read.Edges {
				if edge.Direction == "out" {
					out = append(out, edge.Node.Kind+" "+edge.Node.ID)
				}
			}
			slices.Sort(out)
			return slices.Compact(out)
		}
		release := holdWorkerLeases(t, "before the older build reads its queues", builds.database, formsLeases, previous)
		olderText := write(previous)
		settled("the older build to index its comment")
		fired := queryRows(t, builds, "read what the decisions trigger owed", "select kind || ' ' || id from refs_decisions_forms_owed")
		release()
		settled("the older build to read its queues", "refs_forms_owed", "refs_grammar_owed", "block_grammar_owed", "refs_decisions_forms_owed")
		want := edges(previous, olderText)
		if len(want) == 0 {
			t.Fatal("the older build gives its own comment no link, so the test compares nothing")
		}
		stop(t, previous)
		builds.migrateLane(t, builds.executable)
		current := builds.startCurrent(t, env)
		thisText := write(current)
		settled("this build to read its queue", "refs_forms_owed")
		requireAlike := func(reader *dispatchProcess) {
			for writer, comment := range map[string]string{"the older build": olderText, "this build": thisText} {
				if got := edges(reader, comment); !slices.Equal(got, want) {
					t.Errorf("RETIRED DECISIONS: %s reads %v from the comment of %s, want %v", builds.buildName(reader), got, writer, want)
				}
			}
		}
		requireAlike(current)
		stop(t, current)
		previous = builds.startPrevious(t, env)
		requireAlike(previous)
		t.Logf("RETIRED DECISIONS of %s: both builds read %v from the comment of each; the trigger had owed %v", builds.previousName(), want, fired)
	})
}
func TestZZAMessageKeepsItsLinkWhicheverBuildReadsTheQuestionFirst(t *testing.T) {
	t.Parallel()
	forEachOlderBuild(t, func(t *testing.T, older previousBuild) {
		for _, row := range []struct {
			name       string
			olderFirst bool
		}{
			{"this build reads the question first", false},
			{"control: the older build reads the question first", true},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				builds := onTheSchemaOf(t, older)
				dispatchSlots.reserve(t, 1)
				env := map[string]string{blockIndexWakeSetting: "1"}
				previous := builds.startPrevious(t, env)
				project := uniqueProjectKey(t, "FIRST")
				previous.createProject(t, project, "A message that names a later question")
				target, _ := createDocument(t, previous, project, "The issue each text names", "Context\n")
				w, witness := newLateQuestionWorld(t, builds, previous, project, target), newLateQuestionWorld(t, builds, previous, project, target)
				owes := func(what string, tables ...string) {
					wakeTwoBuildBlockIndexUntil(t, builds.database, what, func() (string, bool) {
						var left []string
						for _, table := range tables {
							left = append(left, queryRows(t, builds, "read "+table, `select '`+table+` ' || kind || ' ' || id from `+table)...)
						}
						return strings.Join(left, ", "), len(left) == 0
					})
				}
				owes("the older build to read each text once", "refs_grammar_owed", "refs_one_source_owed", "refs_one_source_seed_owed")
				builds.migrateLane(t, builds.executable)
				if row.olderFirst {
					w.addQuestion(t, previous)
					w.requireLinked(t, "the older build alone, before this build starts", previous)
				}
				stop(t, previous)
				current := builds.startCurrent(t, env)
				if !row.olderFirst {
					w.addQuestion(t, current)
				}
				w.requireLinked(t, "this build alone", current)
				wakeTwoBuildBlockIndexUntil(t, builds.database, "this build to keep the questions it settled the document against", func() (string, bool) {
					kept := queryRows(t, builds, "read the questions kept", `select questions::text from document_scope_questions where artifact_id = $1::uuid`, w.spec)
					return strings.Join(kept, ", "), strings.Contains(strings.Join(kept, ","), lateQuestion)
				})
				stop(t, current)
				t.Logf("OWED to the older build as it starts again: %v", queryRows(t, builds, "read its queue", `select kind || ' ' || case when id = $1::uuid then 'the document' else id::text end from refs_grammar_owed`, w.spec))
				previous = builds.startPrevious(t, env)
				witness.addQuestion(t, previous)
				witness.requireLinked(t, "the witness, whose question the older build alone read", previous)
				owes("the older build to read all it is owed", "refs_grammar_owed")
				missing := w.unlinked(t, previous)
				t.Logf("MISSING %s, back on %s: %v", row.name, builds.previousName(), missing)
				if len(missing) > 0 {
					t.Errorf("the older build has read all it is owed, and its texts miss the links %v", missing)
				}
			})
		}
	})
}
