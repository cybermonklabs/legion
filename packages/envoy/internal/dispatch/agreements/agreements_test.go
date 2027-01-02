package agreements

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

const (
	question      = "a8000000-0000-4000-8000-000000000001"
	document      = "a9000000-0000-4000-8000-000000000001"
	otherDocument = "a9000000-0000-4000-8000-000000000002"
)

var (
	own     = Maker{}
	token   = Maker{TokenID: new("token-a")}
	session = Maker{Session: new("session-a")}

	anAnswer = Answer{AskID: question, EventID: 7, At: "2027-01-01T00:00:00Z"}
)

func decision(words string) Decision {
	return Decision{ArtifactID: document, BlockID: "d1", TextSHA256: words, ChangedVersion: 1}
}

func openThings(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PP', 'PP', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PP-1', 'PP', 1, 't', '{"kind":"user","id":"alice"}', 'U1')`,
		`insert into asks (id, issue_key, author, question) values ('` + question + `', 'PP-1', '{"kind":"user","id":"alice"}', 'Which lane?')`,
		`insert into artifacts (id, issue_key, project_key, name, slug, kind, is_primary, created_by) values
			('` + document + `', 'PP-1', 'PP', 'spec', 'spec', 'doc', true, '{"kind":"user","id":"alice"}'),
			('` + otherDocument + `', 'PP-1', 'PP', 'plan', 'plan', 'doc', false, '{"kind":"user","id":"alice"}')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func inOne(t *testing.T, database *store.Store, act func(pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, act); err != nil {
		t.Fatal(err)
	}
}

func agree(t *testing.T, database *store.Store, login string, thing Thing, maker Maker) (agreement Agreement, changed bool) {
	t.Helper()
	inOne(t, database, func(tx pgx.Tx) (err error) {
		agreement, changed, err = Agree(t.Context(), tx, login, thing, maker)
		return err
	})
	return agreement, changed
}

func takeBack(t *testing.T, database *store.Store, login string, thing Thing, maker Maker) (removed []Agreement, kept *time.Time) {
	t.Helper()
	inOne(t, database, func(tx pgx.Tx) (err error) {
		removed, kept, err = TakeBack(t.Context(), tx, login, thing, maker)
		return err
	})
	return removed, kept
}

func standing(t *testing.T, database *store.Store) []Agreement {
	t.Helper()
	var encoded []byte
	if err := database.Pool.QueryRow(t.Context(), `select `+Standing("$1::uuid", "$2::text"), document, "d1").Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	var agreements []Agreement
	if err := json.Unmarshal(encoded, &agreements); err != nil {
		t.Fatal(err)
	}
	if agreements == nil {
		t.Errorf("the agreements are %s, want a list", encoded)
	}
	return agreements
}

func maker(agreement Agreement) Maker {
	return Maker{TokenID: agreement.TokenID, Session: agreement.Session}
}

func stored(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select concat_ws(' ', login, coalesce(token_id, session, 'own'), coalesce(text_sha256, 'answer'), block_id,
		case when artifact_id = $1 then 'elsewhere' end) from agreements order by 1`, otherDocument)
	if err != nil {
		t.Fatal(err)
	}
	agreements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return agreements
}

func TestAgreeKeepsThePersonsOwn(t *testing.T) {
	t.Parallel()
	for name, thing := range map[string]Thing{"an answer": anAnswer, "a decision": decision("A")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openThings(t)
			written := func() (version string) {
				if err := database.Pool.QueryRow(t.Context(), `select xmin::text from agreements`).Scan(&version); err != nil {
					t.Fatal(err)
				}
				return version
			}
			var before Agreement
			var version string
			for _, step := range []struct {
				name           string
				by, want       Maker
				changed, moves bool
			}{
				{"an agent", token, token, true, true},
				{"the same agent", token, token, false, false},
				{"another agent over an agent", session, session, true, false},
				{"the person over an agent", own, own, true, true},
				{"the person again", own, own, false, false},
				{"an agent over the person", token, own, false, false},
			} {
				var opened time.Time
				var after Agreement
				var changed bool
				inOne(t, database, func(tx pgx.Tx) error {
					err := tx.QueryRow(t.Context(), `select now() from pg_sleep(0.002)`).Scan(&opened)
					if err != nil {
						return err
					}
					after, changed, err = Agree(t.Context(), tx, "alice", thing, step.by)
					return err
				})
				if !reflect.DeepEqual(maker(after), step.want) || after.Login != "alice" {
					t.Errorf("%s: %s agrees through %+v, want alice through %+v", step.name, after.Login, maker(after), step.want)
				}
				if changed != step.changed {
					t.Errorf("%s: changed is %t, want %t", step.name, changed, step.changed)
				}
				if moved := !after.At.Equal(before.At); moved != step.moves {
					t.Errorf("%s: the time goes from %s to %s, want a new one: %t", step.name, before.At, after.At, step.moves)
				}
				if step.moves && !after.At.After(opened) {
					t.Errorf("%s: the time %s is the start of the transaction, %s", step.name, after.At, opened)
				}
				now := written()
				if wrote := now != version; wrote != step.changed {
					t.Errorf("%s: writes the row: %t, want %t", step.name, wrote, step.changed)
				}
				before, version = after, now
			}
		})
	}
	t.Run("a decision without words", func(t *testing.T) {
		t.Parallel()
		database := openThings(t)
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, _, err := Agree(t.Context(), tx, "alice", decision(""), own)
			return err
		}); err == nil {
			t.Error("an agreement with a decision is taken without the words")
		}
		if rows := stored(t, database); len(rows) != 0 {
			t.Errorf("the refused agreement leaves %q", rows)
		}
	})
}

func begin(t *testing.T, ctx context.Context, database *store.Store) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

func TestTwoWritesOfOneAgreementEndOneAfterTheOther(t *testing.T) {
	t.Parallel()
	sql := func(statement string, arguments ...any) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, statement, arguments...)
			return err
		}
	}
	keyWrite := sql(`update artifacts set name = name where id = $1`, document)
	remove := sql(`delete from artifacts where id = $1`, document)
	agreeAgain := func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := Agree(ctx, tx, "alice", decision("A"), own)
		return err
	}
	back := func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := TakeBack(ctx, tx, "alice", decision("A"), own)
		return err
	}
	for _, test := range []struct {
		name          string
		first, second func(context.Context, pgx.Tx) error
		left          []string
	}{
		{"the person agrees while the document passes its keys on", keyWrite, agreeAgain, []string{"alice own A d1", "bob own A d1"}},
		{"the document passes its keys on while the person agrees", agreeAgain, keyWrite, []string{"alice own A d1", "bob own A d1"}},
		{"a take-back while the document passes its keys on", keyWrite, back, []string{"bob own A d1"}},
		{"the document passes its keys on during a take-back", back, keyWrite, []string{"bob own A d1"}},
		{"a take-back during the removal of the document", remove, back, nil},
		{"the removal of the document during a take-back", back, remove, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openThings(t)
			agree(t, database, "alice", decision("A"), token)
			agree(t, database, "bob", decision("A"), own)
			storetest.TakeKeysAway(t, database)
			ctx := testwait.Context(t)
			if _, err := database.Pool.Exec(ctx, `insert into key_fills (table_name, started_at) select unnest(array['agent_sessions', 'artifacts', 'agreements']), now()
				on conflict (table_name) do update set done_at = null`); err != nil {
				t.Fatal(err)
			}
			first, _ := begin(t, ctx, database)
			second, pid := begin(t, ctx, database)
			if err := test.first(ctx, first); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { ended <- test.second(ctx, second) }()
			err, early := storetest.WaitForQueuedBehind(t, first, pid, ended)
			if early {
				t.Fatalf("the second write ends with %v before the first has committed, so the two do not meet", err)
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second write to end after the first committed", ended); err != nil {
				t.Fatal(err)
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if left := stored(t, database); !slices.Equal(left, test.left) {
				t.Errorf("the two leave %q, want %q", left, test.left)
			}
			var unkeyed int
			if err := database.Pool.QueryRow(ctx, `select count(*) from agreements where project_key is distinct from 'PP'`).Scan(&unkeyed); err != nil {
				t.Fatal(err)
			}
			if unkeyed != 0 {
				t.Errorf("%d agreements are without the key of the document's project", unkeyed)
			}
		})
	}
}

func TestManyPeopleAgreeAndTakeBackAtOnce(t *testing.T) {
	t.Parallel()
	const people, actsOfAPerson = 8, 60
	type act struct {
		thing Decision
		maker Maker
		back  bool
	}
	seed := uint64(time.Now().UnixNano())
	random := rand.New(rand.NewPCG(seed, 0))
	acts := make([][]act, people)
	for person := range acts {
		for range actsOfAPerson {
			thing := decision([]string{"A", "B", "C"}[random.IntN(3)])
			thing.BlockID = []string{"d1", "d2"}[random.IntN(2)]
			acts[person] = append(acts[person], act{thing, []Maker{own, token, session}[random.IntN(3)], random.IntN(3) == 0})
		}
	}
	together, alone := openThings(t), openThings(t)
	actAs := func(ctx context.Context, database *store.Store, person int) error {
		login := fmt.Sprintf("p%d", person)
		for _, next := range acts[person] {
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) (err error) {
				if next.back {
					_, _, err = TakeBack(ctx, tx, login, next.thing, next.maker)
				} else {
					_, _, err = Agree(ctx, tx, login, next.thing, next.maker)
				}
				return err
			}); err != nil {
				return fmt.Errorf("%s, take-back %t of %s: %w", login, next.back, next.thing.BlockID, err)
			}
		}
		return nil
	}
	ctx := testwait.Context(t)
	group, groupContext := errgroup.WithContext(ctx)
	for person := range people {
		group.Go(func() error { return actAs(groupContext, together, person) })
	}
	if err := group.Wait(); err != nil {
		t.Fatalf("the acts of the seed %d at once: %v", seed, err)
	}
	for person := range people {
		if err := actAs(ctx, alone, person); err != nil {
			t.Fatal(err)
		}
	}
	got, want := stored(t, together), stored(t, alone)
	if len(want) < people {
		t.Errorf("the acts of the seed %d leave %q, too few to show anything", seed, want)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the acts of the seed %d at once leave %q, and one person after the other %q", seed, got, want)
	}
}

func TestATakeBackLocksTheDocumentBeforeTheAgreements(t *testing.T) {
	t.Parallel()
	database := openThings(t)
	agree(t, database, "alice", decision("A"), own)
	agree(t, database, "alice", decision("B"), own)
	ctx := testwait.Context(t)
	first, _ := begin(t, ctx, database)
	second, pid := begin(t, ctx, database)
	if _, err := first.Exec(ctx, `select from artifacts where id = $1 for update`, document); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, _, err := TakeBack(ctx, second, "alice", decision("B"), own)
		ended <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, first, pid, ended); early {
		t.Fatalf("the take-back ends with %v while another write holds the document", err)
	}
	if _, err := first.Exec(ctx, `select from agreements where login = 'alice' for update nowait`); err != nil {
		t.Errorf("the take-back holds an agreement while it waits for the document: %v", err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the take-back to end after the document is free", ended); err != nil {
		t.Fatal(err)
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if left := stored(t, database); len(left) != 0 {
		t.Errorf("the take-back leaves %q", left)
	}
}

func TestTakeBackTakesThePersonsAgreements(t *testing.T) {
	t.Parallel()
	type made struct {
		login string
		thing Thing
		by    Maker
	}
	answered := Answer{AskID: question, EventID: 8, At: "2027-01-02T00:00:00Z"}
	elsewhere := Decision{ArtifactID: otherDocument, BlockID: "d1", TextSHA256: "A", ChangedVersion: 1}
	for _, test := range []struct {
		name    string
		made    []made
		thing   Thing
		by      Maker
		removed int
		kept    int
		left    []string
	}{
		{"the person's own with an answer", []made{{"alice", anAnswer, own}, {"bob", anAnswer, own}, {"alice", answered, own}}, anAnswer, own, 1, -1, []string{"alice own answer", "bob own answer"}},
		{"the person takes back an agent's with an answer", []made{{"alice", anAnswer, token}}, anAnswer, own, 1, -1, nil},
		{"another agent takes back an agent's with an answer", []made{{"alice", anAnswer, token}}, anAnswer, session, 1, -1, nil},
		{"an agent against the person's own with an answer", []made{{"alice", anAnswer, own}}, anAnswer, token, 0, 0, []string{"alice own answer"}},
		{"nobody agreed with the answer", []made{{"bob", anAnswer, own}}, anAnswer, own, 0, -1, []string{"bob own answer"}},
		{"the person's own with a decision", []made{{"alice", decision("A"), own}, {"bob", decision("A"), own}, {"alice", elsewhere, own}}, decision("A"), own, 1, -1, []string{"alice own A d1 elsewhere", "bob own A d1"}},
		{"the person takes back an agent's with a decision", []made{{"alice", decision("A"), token}}, decision("A"), own, 1, -1, nil},
		{"an agent against the person's own with a decision", []made{{"alice", decision("A"), own}}, decision("A"), session, 0, 0, []string{"alice own A d1"}},
		{"nobody agreed with the decision", []made{{"bob", decision("A"), own}}, decision("A"), own, 0, -1, []string{"bob own A d1"}},
		{"two texts of the person", []made{{"alice", decision("A"), own}, {"alice", decision("B"), token}}, decision("B"), own, 2, -1, nil},
		{"an agent against the person's own earlier text", []made{{"alice", decision("A"), own}, {"alice", decision("B"), token}}, decision("B"), token, 1, -1, []string{"alice own A d1"}},
		{"an agent against two texts of the person's own", []made{{"alice", decision("A"), own}, {"alice", decision("B"), own}}, decision("B"), token, 0, 1, []string{"alice own A d1", "alice own B d1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openThings(t)
			agreements := make([]Agreement, len(test.made))
			for index, one := range test.made {
				agreements[index], _ = agree(t, database, one.login, one.thing, one.by)
			}
			removed, kept := takeBack(t, database, "alice", test.thing, test.by)
			if len(removed) != test.removed {
				t.Errorf("removes %+v, want %d agreements", removed, test.removed)
			}
			for _, one := range removed {
				if !slices.ContainsFunc(agreements, func(made Agreement) bool {
					return made.Login == "alice" && one.At.Equal(made.At) && one.TextSHA256 == made.TextSHA256 && one.ChangedVersion == made.ChangedVersion && reflect.DeepEqual(maker(one), maker(made))
				}) {
					t.Errorf("names the removed agreement %+v, which alice did not make: %+v", one, agreements)
				}
			}
			switch {
			case test.kept < 0 && kept != nil:
				t.Errorf("names an own agreement of %s, want none", kept)
			case test.kept >= 0 && (kept == nil || !kept.Equal(agreements[test.kept].At)):
				t.Errorf("names an own agreement of %v, want that of %s", kept, agreements[test.kept].At)
			}
			if left := stored(t, database); !slices.Equal(left, test.left) {
				t.Errorf("leaves %q, want %q", left, test.left)
			}
		})
	}
}

func TestKeptPicksThePresentWords(t *testing.T) {
	t.Parallel()
	agreements := []Agreement{{Login: "carol", TextSHA256: "B"}, {Login: "bob", TextSHA256: "A"}, {Login: "alice", TextSHA256: "A"}, {Login: "dave"}}
	for _, test := range []struct {
		name     string
		standing []Agreement
		words    string
		want     string
	}{
		{"no agreement", nil, "A", ""},
		{"one agreement with the words", agreements[1:2], "A", "bob"},
		{"one agreement with other words", agreements[:1], "A", "carol"},
		{"the newest has other words", agreements, "A", "bob"},
		{"nobody has the words", agreements, "C", "carol"},
		{"an agreement whose words nobody knows", agreements[2:], "C", "alice"},
		{"no present words", slices.Concat(agreements[:1], agreements[3:]), "", "carol"},
	} {
		got := ""
		if kept := Kept(test.standing, test.words); kept != nil {
			got = kept.Login
		}
		if got != test.want {
			t.Errorf("%s: keeps the agreement of %q, want that of %q", test.name, got, test.want)
		}
	}
}

func TestStandingListsEachAgreementOfADecision(t *testing.T) {
	t.Parallel()
	database := openThings(t)
	if agreements := standing(t, database); len(agreements) != 0 {
		t.Errorf("a decision that nobody agreed with has %+v", agreements)
	}
	first, _ := agree(t, database, "alice", decision("A"), own)
	second, _ := agree(t, database, "bob", decision("A"), token)
	third, _ := agree(t, database, "alice", Decision{ArtifactID: document, BlockID: "d1", TextSHA256: "B", ChangedVersion: 2}, session)
	agree(t, database, "carol", Decision{ArtifactID: document, BlockID: "d2", TextSHA256: "A", ChangedVersion: 1}, own)
	agree(t, database, "carol", Decision{ArtifactID: otherDocument, BlockID: "d1", TextSHA256: "A", ChangedVersion: 1}, own)
	agree(t, database, "carol", anAnswer, own)

	written := func(agreements ...Agreement) string {
		lines := make([]string, len(agreements))
		for index, one := range agreements {
			one.At = one.At.UTC()
			encoded, err := json.Marshal(one)
			if err != nil {
				t.Fatal(err)
			}
			lines[index] = string(encoded)
		}
		return strings.Join(lines, "\n")
	}
	if got, want := written(standing(t, database)...), written(third, second, first); got != want {
		t.Errorf("the decision has\n%s\nwant\n%s", got, want)
	}
}

func TestMakerOfNamesTheAgentOfAnAct(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		act  *model.ActorAct
		want Maker
	}{
		{"the person", nil, own},
		{"a token", &model.ActorAct{TokenID: "token-a"}, token},
		{"a session", &model.ActorAct{Session: "session-a"}, session},
		{"a token and a session", &model.ActorAct{TokenID: "token-a", Session: "session-a"}, Maker{TokenID: token.TokenID, Session: session.Session}},
		{"the command bar without a token", &model.ActorAct{Agent: model.ActAgentCommandBar}, own},
	} {
		if got := MakerOf(model.Actor{Kind: "user", ID: "alice", Act: test.act}); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: the maker is %+v, want %+v", test.name, got, test.want)
		}
	}
}

func TestTheListOfOnePersonUsesItsIndex(t *testing.T) {
	t.Parallel()
	database := openThings(t)
	plan := explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool,
		`select g.ask_id from `+OnAnswers+` g where g.login = $1 order by g.agreed_at desc, g.answer_event_id desc limit 50`,
		[]string{"set local enable_seqscan = off"}, "alice")
	if scans := explaintest.IndexScans(t, plan); len(scans) != 1 || scans[0].Index != "agreements_login_agreed" {
		t.Errorf("the list reads %v, want one scan of agreements_login_agreed", scans)
	}
}
