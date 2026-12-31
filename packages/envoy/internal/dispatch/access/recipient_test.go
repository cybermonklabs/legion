package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRecipientMayReadUsesTheReceivingCredentialAndEveryProject(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	for _, row := range []struct {
		name     string
		actor    model.Actor
		projects []string
		parties  []string
		want     bool
	}{
		{"visible private", RecipientActor("s1", carol, []string{"PRIV"}, true, ""), []string{"PRIV"}, nil, true},
		{"narrowed credential", RecipientActor("s1", carol, nil, true, ""), []string{"PRIV"}, nil, false},
		{"revoked person", RecipientActor("s1", alice, []string{"PRIV"}, true, ""), []string{"PRIV"}, nil, false},
		{"two projects visible", RecipientActor("s1", olga, []string{"PRIV", "OTHER"}, true, ""), []string{"PRIV", "OTHER"}, nil, true},
		{"hidden copied second project", RecipientActor("s1", carol, []string{"PRIV", "OTHER"}, true, ""), []string{"PRIV", "OTHER"}, nil, false},
		{"unknown project fails closed", RecipientActor("s1", carol, []string{"PRIV"}, true, ""), []string{"MISSING"}, nil, false},
		{"full member reads no-project item", RecipientActor("s1", alice, nil, true, ""), nil, nil, true},
		{"limited party reads no-project item", RecipientActor("s1", bob, []string{"PRIV"}, false, "PRIV"), nil, []string{"person:" + bob}, true},
		{"limited party case-normalized", RecipientActor("s1", bob, []string{"PRIV"}, false, "PRIV"), nil, []string{"person:BOB@OTHER.EXAMPLE"}, true},
		{"limited nonparty withheld on no-project item", RecipientActor("s1", bob, []string{"PRIV"}, false, "PRIV"), nil, []string{"person:" + carol}, false},
		{"session name is not a party", RecipientActor("shared", bob, []string{"PRIV"}, false, "PRIV"), nil, []string{"session:shared"}, false},
		{"limited member public project needs listing when listed", RecipientActor("s1", bob, []string{"PRIV"}, false, "PRIV"), []string{"PUB"}, nil, false},
		{"personless broker credential sees listed private", RecipientActor("s1", "", []string{"PRIV"}, true, "PRIV"), []string{"PRIV"}, nil, true},
		{"personless broker credential withheld on unlisted private", RecipientActor("s1", "", []string{"PUB"}, true, ""), []string{"PRIV"}, nil, false},
		{"broker unknown person defaults full on public", RecipientActor("s1", newbie, nil, true, ""), []string{"PUB"}, nil, true},
		{"empty project strings ignored when project present", RecipientActor("s1", carol, []string{"PRIV"}, true, ""), []string{"", "PRIV", ""}, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := RecipientMayRead(ctx, database.Pool, row.actor, row.projects, row.parties)
			if err != nil || got != row.want {
				t.Errorf("RecipientMayRead = %t, %v; want %t", got, err, row.want)
			}
		})
	}
	if allowed, err := RecipientMayRead(ctx, database.Pool, model.Actor{Kind: "session", ID: "recorded"}, []string{"PUB"}, nil); allowed || !errors.Is(err, ErrUnresolvedActor) {
		t.Errorf("recorded actor authorized=%t err=%v; want ErrUnresolvedActor", allowed, err)
	}
}

func TestRecipientAccessRequiredTracksCurrentDeployment(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	if required, err := RecipientAccessRequired(ctx, database.Pool); err != nil || !required {
		t.Fatalf("with private projects and restricted person: required=%t err=%v, want true", required, err)
	}
	if _, err := database.Pool.Exec(ctx, `update people set member_kind = 'full' where member_kind = 'restricted'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatal(err)
	}
	if required, err := RecipientAccessRequired(ctx, database.Pool); err != nil || required {
		t.Fatalf("all-public deployment with no restricted person: required=%t err=%v, want false", required, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		select key, 1, 'preparing', 'alice', now() from projects order by key limit 1`); err != nil {
		t.Fatal(err)
	}
	if required, err := RecipientAccessRequired(ctx, database.Pool); err != nil || !required {
		t.Fatalf("with a project being made private: required=%t err=%v, want true", required, err)
	}
}

const (
	waitReader        = "reader"
	waitOther         = "other-reader"
	waitKnownWriter   = "known-writer"
	waitUnsealed      = "0f000000-0000-4000-8000-000000000001"
	waitUnsealedPeer  = "0f000000-0000-4000-8000-000000000002"
	waitUnknownWriter = "0f000000-0000-4000-8000-000000000003"
	waitPrivateWriter = "0f000000-0000-4000-8000-000000000004"
	waitTokenID       = "7a000000-0000-4000-8000-000000000001"

	waitReads     = "reads it"
	waitRefused   = "is refused it"
	waitUndecided = "waits for it"
)

func waitReaderOf(session, person string, projects ...string) model.Actor {
	return RecipientActor(session, person, projects, true, "")
}

func waitProven(session string) string {
	return fmt.Sprintf(`{"kind":"session","id":%q,"proven":true}`, session)
}

func waitNamed(session string) string {
	return fmt.Sprintf(`{"kind":"session","id":%q,"owner":%q,"act":{"token_id":%q}}`, session, alice, waitTokenID)
}

func waitPerson(login string) string {
	return fmt.Sprintf(`{"kind":"user","id":%q,"proven":true}`, login)
}

func waitExec(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func waitInsert(t *testing.T, database *store.Store, statement string, args ...any) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), statement+` returning id::text`, args...).Scan(&id); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return id
}

func waitInTx(t *testing.T, database *store.Store, step func(pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, step); err != nil {
		t.Fatal(err)
	}
}

func waitMessage(t *testing.T, database *store.Store, author, target string) string {
	t.Helper()
	return waitInsert(t, database, `insert into messages (author, body, target) values ($1, 'words', $2)`, author, target)
}

func waitFile(t *testing.T, database *store.Store, session string) string {
	t.Helper()
	return waitInsert(t, database, `insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'capture', 'capture', 'file', $2)`, session, waitProven(session))
}

func waitMention(t *testing.T, database *store.Store, file, target string) string {
	t.Helper()
	comment := waitInsert(t, database, `insert into comments (artifact_id, author, body) values ($1, $2, 'words')`, file, waitPerson(carol))
	waitExec(t, database, `insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, comment, target)
	return comment
}

func countWaitSessions(t *testing.T, database *store.Store) {
	t.Helper()
	waitExec(t, database, `update session_use_state set broker_configured = true`)
	for done := false; !done; {
		waitInTx(t, database, func(tx pgx.Tx) error {
			step, err := store.StepSessionUseCensus(t.Context(), tx)
			done = step.Done
			return err
		})
	}
}

func restoreClosing(t *testing.T, database *store.Store, all bool, sessions ...string) {
	t.Helper()
	countWaitSessions(t, database)
	state, err := store.ReadSessionUseState(t.Context(), database.Pool)
	if err != nil || state.RowRulesSince == nil {
		t.Fatalf("read the state before the restore: %+v, %v, want the row rules on", state, err)
	}
	waitInTx(t, database, func(tx pgx.Tx) error {
		if err := store.BeginSessionUseRestore(t.Context(), tx, oauthwire.SessionUseRestore{Restore: "restore", ID: "restore", Sessions: sessions, Projects: []string{},
			All: all, RowRulesSince: *state.RowRulesSince, BrokerNewest: state.Broker}, true); err != nil {
			return err
		}
		_, err := store.StepSessionUseRestore(t.Context(), tx, "restore")
		return err
	})
	for _, session := range sessions {
		if read, err := store.ReadSessionUseSession(t.Context(), database.Pool, session, true); err != nil || !read.Closed {
			t.Fatalf("the restore left session %s closed=%t (%v), want true", session, read.Closed, err)
		}
	}
}

func settleWaitSessions(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	countWaitSessions(t, database)
	state, err := store.ReadSessionUseState(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	batch := oauthwire.NumberedUses{KnewRowRulesSince: state.RowRulesSince, KnewEffectiveOn: new(true),
		NotHeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}}
	for _, session := range []string{waitReader, waitOther, waitKnownWriter} {
		waitInTx(t, database, func(tx pgx.Tx) error {
			number, err := store.RecordSessionOrigin(ctx, tx, session, "registration-of-"+session, 1, json.RawMessage(`{"kind":"none"}`), true)
			batch.HeldOwn, batch.OwnNewest = append(batch.HeldOwn, number), number
			return err
		})
	}
	record := func(kind, session string) *oauthwire.NumberedUse {
		batch.BrokerNewest++
		batch.Uses = append(batch.Uses, oauthwire.NumberedUse{Number: batch.BrokerNewest, Kind: kind, Session: session, Principals: []string{}, CoveredBy: []int64{}})
		return &batch.Uses[len(batch.Uses)-1]
	}
	record(oauthwire.UseRecord, waitPrivateWriter).TokenUse = oauthwire.TokenUse{Person: new(carol), ProjectScope: new("person"), Projects: &[]string{"PRIV"}}
	record(oauthwire.IssuedWithYes, waitPrivateWriter).UseNumber = new(int64(1))
	for _, session := range []string{waitReader, waitOther, waitKnownWriter, waitUnknownWriter, waitPrivateWriter} {
		record(oauthwire.SealedRecord, session)
	}
	waitInTx(t, database, func(tx pgx.Tx) error {
		_, err := store.IngestBrokerUses(ctx, tx, batch)
		return err
	})
	if state, err = store.ReadSessionUseState(ctx, database.Pool); err != nil || state.TakeoverEnd == nil {
		t.Fatalf("the broker's takeover ended at %v (%v), want a time", state.TakeoverEnd, err)
	}
}

func waitBrokerRow(t *testing.T, database *store.Store, row oauthwire.NumberedUse) int64 {
	t.Helper()
	state, err := store.ReadSessionUseState(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	row.Number, row.Principals, row.CoveredBy = state.Broker+1, []string{}, []int64{}
	waitInTx(t, database, func(tx pgx.Tx) error {
		_, err := store.IngestBrokerUses(t.Context(), tx, oauthwire.NumberedUses{After: state.Broker, BrokerNewest: row.Number, Uses: []oauthwire.NumberedUse{row},
			KnewRowRulesSince: state.RowRulesSince, KnewEffectiveOn: new(true), HeldOwn: []int64{}, NotHeldOwn: []int64{},
			OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}})
		return err
	})
	return row.Number
}

func waitUse(t *testing.T, database *store.Store, session, project string) {
	t.Helper()
	use := waitBrokerRow(t, database, oauthwire.NumberedUse{Kind: oauthwire.UseRecord, Session: session,
		TokenUse: oauthwire.TokenUse{Person: new(carol), ProjectScope: new("person"), Projects: &[]string{project}}})
	waitBrokerRow(t, database, oauthwire.NumberedUse{Kind: oauthwire.IssuedWithYes, Session: session, UseNumber: &use})
}

func openUseGap(t *testing.T, database *store.Store) {
	t.Helper()
	waitInTx(t, database, func(tx pgx.Tx) error {
		state, err := store.ReadSessionUseState(t.Context(), tx)
		if err != nil {
			return err
		}
		_, err = store.ObserveSessionUseFloor(t.Context(), tx, state.Broker+1, nil)
		return err
	})
}

func requireWaitCause(t *testing.T, database *store.Store, table, id, want string) {
	t.Helper()
	wait, err := store.SessionUseWaitSQL(table, "item")
	if err != nil {
		t.Fatal(err)
	}
	var cause string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(`+wait+`, '') from public.`+table+` item where item.id = $1::text::uuid`, id).Scan(&cause); err != nil {
		t.Fatal(err)
	}
	if cause != want {
		t.Fatalf("the entry of %s waits for %q, want %q", table, cause, want)
	}
}

func requireRecipientReads(t *testing.T, database *store.Store, reader model.Actor, table, id, target, want string) {
	t.Helper()
	tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	got := waitRefused
	switch allowed, err := RecipientMayReadStored(t.Context(), tx, reader, table, id, target); {
	case errors.Is(err, envoybus.ErrItemUndecided) && !allowed:
		got = waitUndecided
	case err != nil:
		t.Fatalf("RecipientMayReadStored = %t, %v", allowed, err)
	case allowed:
		got = waitReads
	}
	if got != want {
		t.Errorf("the receiver %s, want: %s", got, want)
	}
}

func requireListed(t *testing.T, database *store.Store, reader model.Actor, table, id string, want bool) {
	t.Helper()
	viewer, err := Resolve(t.Context(), database.Pool, reader)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := CredentialArgument(reader)
	if err != nil {
		t.Fatal(err)
	}
	read := `select exists(select from public.` + table + ` item where item.id = $1::text::uuid and (`
	for form, bound := range map[string]struct {
		viewer   string
		argument []byte
	}{"VisibilityArgument": {"$2", VisibilityArgument(viewer)}, "ResolveArgumentSQL": {ResolveArgumentSQL("$2"), credential}} {
		var got bool
		if err := database.Pool.QueryRow(t.Context(), read+StoredRowReadable(table, "item", bound.viewer)+`))`, id, bound.argument).Scan(&got); err != nil || got != want {
			t.Errorf("StoredRowReadable over %s = %t, %v; want %t", form, got, err, want)
		}
	}
}

func TestAnUndecidedMessageIsListedForItsWriterAndWhoSeesEveryProject(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	naming := func(session, person string) model.Actor { return RecipientActor(session, person, nil, false, "") }
	for _, entry := range []struct {
		name, author, target, cause string
		writer, posing              model.Actor
		posingReads                 bool
	}{
		{"an unsealed writer", waitProven(waitUnsealed), "session:" + waitReader, "uses", waitReaderOf(waitUnsealed, dave), naming(waitUnsealed, dave), false},
		{"a sealed writer of unknown origin", waitProven(waitUnknownWriter), "session:" + waitReader, "origin", waitReaderOf(waitUnknownWriter, dave), naming(waitUnknownWriter, dave), false},
		{"a sealed writer to an unsealed session", waitProven(waitKnownWriter), "session:" + waitUnsealed, "origin", waitReaderOf(waitKnownWriter, dave), naming(waitKnownWriter, dave), false},
		{"a person to an unsealed session", waitPerson(alice), "session:" + waitUnsealed, "origin", cookie(alice), naming(waitUnsealed, carol), false},
		{"a personal token that names an unsealed session", waitNamed(waitUnsealed), "session:" + waitReader, "uses", cookie(alice), naming(waitUnsealed, alice), true},
	} {
		message := waitMessage(t, database, entry.author, entry.target)
		requireWaitCause(t, database, "messages", message, entry.cause)
		for _, reader := range []struct {
			name  string
			actor model.Actor
			want  bool
		}{
			{"its writer", entry.writer, true},
			{"a personal token that names a session", entry.posing, entry.posingReads},
			{"a full member outside", cookie(carol), false},
			{"who sees every project", cookie(olga), true},
		} {
			t.Run(entry.name+"/"+reader.name, func(t *testing.T) {
				requireListed(t, database, reader.actor, "messages", message, reader.want)
			})
		}
	}
}

func TestAPersonalTokenUnderAnUnsealedSessionReachesNoOtherSessionOfItsPerson(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	waitExec(t, database, `insert into agent_tokens (id, owner, name, token_hash, prefix) values ($1, $2, 'laptop', '\x01', 'probe')`, waitTokenID, alice)
	receiver, target := waitReaderOf(waitReader, alice), "session:"+waitReader
	message := waitMessage(t, database, waitNamed(waitUnsealed), target)
	requireWaitCause(t, database, "messages", message, "uses")
	requireListed(t, database, receiver, "messages", message, true)
	requireRecipientReads(t, database, receiver, "messages", message, "", waitUndecided)
	requireRecipientReads(t, database, receiver, "messages", message, target, waitUndecided)
}

func TestOnlyACredentialThatProvesItsSessionResolvesAsProven(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	for _, row := range []struct {
		name  string
		actor model.Actor
		want  bool
	}{
		{"a broker credential of the session", waitReaderOf(waitReader, alice), true},
		{"a personal token that names the session", RecipientActor(waitReader, alice, nil, false, ""), false},
		{"a broker credential of another session", model.Actor{Kind: "session", ID: waitReader, Credential: &model.Credential{Session: waitOther}}, false},
		{"a person", cookie(alice), false},
	} {
		if viewer, err := Resolve(t.Context(), database.Pool, row.actor); err != nil || viewer.SessionProven != row.want {
			t.Errorf("%s: SessionProven = %t, %v; want %t", row.name, viewer.SessionProven, err, row.want)
		}
	}
	recorded := model.Actor{Kind: "session", ID: waitReader, Owner: new(alice), Proven: true}
	if viewer, err := RecordedViewer(t.Context(), database.Pool, recorded); err != nil || viewer.Session != waitReader || viewer.SessionProven {
		t.Errorf("RecordedViewer = %+v, %v; want the session and no proof", viewer, err)
	}
}

func TestAnUndecidedNewMessageIsReadAtOnceOnlyByItsReceiver(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	reader := waitReaderOf(waitReader, alice)
	for _, row := range []struct {
		name, author, target, cause string
		reader                      model.Actor
		want                        string
	}{
		{"the session that a writer of unknown origin names", waitProven(waitUnknownWriter), "session:" + waitReader, "origin", reader, waitReads},
		{"an unsealed session that a sealed writer names", waitProven(waitKnownWriter), "session:" + waitUnsealed, "origin", waitReaderOf(waitUnsealed, alice), waitReads},
		{"an unsealed session that a person names", waitPerson(carol), "session:" + waitUnsealed, "origin", waitReaderOf(waitUnsealed, alice), waitReads},
		{"another session of the same person", waitProven(waitUnknownWriter), "session:" + waitReader, "origin", waitReaderOf(waitOther, alice), waitUndecided},
		{"a credential that names the session and does not prove it", waitProven(waitUnknownWriter), "session:" + waitReader, "origin", RecipientActor(waitReader, alice, nil, false, ""), waitUndecided},
		{"a session that got it through a role", waitProven(waitUnknownWriter), "role:reviewer", "origin", reader, waitUndecided},
		{"a member of the writer's private project", waitProven(waitPrivateWriter), "session:" + waitReader, "origin", waitReaderOf(waitReader, carol, "PRIV"), waitReads},
		{"a person outside the writer's private project", waitProven(waitPrivateWriter), "session:" + waitReader, "origin", reader, waitRefused},
		{"a limited person who is no party to it", waitProven(waitUnknownWriter), "session:" + waitReader, "origin", waitReaderOf(waitReader, bob, "PRIV"), waitRefused},
		{"the session that an unsealed writer names", waitProven(waitUnsealed), "session:" + waitReader, "uses", reader, waitUndecided},
		{"a limited person whom an unsealed writer names", waitProven(waitUnsealed), "session:" + waitReader, "uses", waitReaderOf(waitReader, bob, "PRIV"), waitRefused},
		{"an unsealed session that an unsealed writer names", waitProven(waitUnsealed), "session:" + waitUnsealedPeer, "uses", waitReaderOf(waitUnsealedPeer, alice), waitUndecided},
		{"the session that a personal token names under an unsealed session", waitNamed(waitUnsealed), "session:" + waitReader, "uses", reader, waitUndecided},
	} {
		t.Run(row.name, func(t *testing.T) {
			message := waitMessage(t, database, row.author, row.target)
			requireWaitCause(t, database, "messages", message, row.cause)
			requireRecipientReads(t, database, row.reader, "messages", message, "", row.want)
		})
	}
}

func TestAWaitingMessageIsKeptFromWhoMayNotSeeWhatItsWriterHadUsedByThen(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	write := func() string { return waitMessage(t, database, waitProven(waitUnknownWriter), "session:"+waitReader) }
	before, edited := write(), write()
	waitUse(t, database, waitUnknownWriter, "PRIV")
	after := write()
	waitExec(t, database, `update messages set body = 'new words', edited_at = now() where id = $1`, edited)
	for _, row := range []struct{ name, message, outsider string }{
		{"written before the use", before, waitReads},
		{"edited after the use", edited, waitRefused},
		{"written after the use", after, waitRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireWaitCause(t, database, "messages", row.message, "origin")
			requireRecipientReads(t, database, waitReaderOf(waitReader, alice), "messages", row.message, "", row.outsider)
			requireRecipientReads(t, database, waitReaderOf(waitReader, carol, "PRIV"), "messages", row.message, "", waitReads)
		})
	}
}

func TestAWaitingMessageReachesALimitedReceiverWhoseWriterUsedAPublicProject(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	const receiver = "limited-reader"
	waitExec(t, database, `insert into session_history_complete (complete_from) values ('-infinity')`)
	waitExec(t, database, `insert into agent_sessions (id, person) values ($1, $2)`, receiver, bob)
	waitUse(t, database, waitUnknownWriter, "PUB")
	message := waitMessage(t, database, waitProven(waitUnknownWriter), "session:"+receiver)
	requireWaitCause(t, database, "messages", message, "origin")
	requireRecipientReads(t, database, waitReaderOf(receiver, bob, "PRIV"), "messages", message, "", waitReads)
}

func TestAWriterOfUnknownOriginReachesNoReceiverInARestoreGap(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	openUseGap(t, database)
	message := waitMessage(t, database, waitProven(waitUnknownWriter), "session:"+waitReader)
	requireWaitCause(t, database, "messages", message, "uses")
	requireRecipientReads(t, database, waitReaderOf(waitReader, alice), "messages", message, "", waitUndecided)
}

func TestARestoreThatClosesASessionEndsTheItemsThatStillWaitForIt(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	reader := waitReaderOf(waitReader, alice)
	entries := []struct {
		name, author, target string
		receiver             model.Actor
		before, after        string
	}{
		{"an unsealed writer", waitProven(waitUnsealed), "session:" + waitReader, reader, waitUndecided, waitRefused},
		{"a personal token that names an unsealed session", waitNamed(waitUnsealed), "session:" + waitReader, reader, waitUndecided, waitRefused},
		{"a writer of unknown origin", waitProven(waitUnknownWriter), "session:" + waitReader, reader, waitReads, waitRefused},
		{"a person to an unsealed session", waitPerson(carol), "session:" + waitUnsealedPeer, waitReaderOf(waitUnsealedPeer, alice), waitReads, waitRefused},
		{"a writer whose message is decided", waitProven(waitKnownWriter), "session:" + waitReader, reader, waitReads, waitReads},
		{"the unsealed writer itself", waitProven(waitUnsealed), "session:" + waitReader, waitReaderOf(waitUnsealed, dave), waitReads, waitReads},
	}
	messages := make([]string, len(entries))
	for index, entry := range entries {
		messages[index] = waitMessage(t, database, entry.author, entry.target)
		t.Run(entry.name+"/before", func(t *testing.T) {
			requireRecipientReads(t, database, entry.receiver, "messages", messages[index], "", entry.before)
		})
	}
	restoreClosing(t, database, true, waitUnsealed, waitUnsealedPeer, waitUnknownWriter, waitKnownWriter)
	for index, entry := range entries {
		t.Run(entry.name+"/after", func(t *testing.T) {
			requireRecipientReads(t, database, entry.receiver, "messages", messages[index], "", entry.after)
		})
	}
	requireListed(t, database, cookie(carol), "messages", messages[0], false)
	requireListed(t, database, cookie(olga), "messages", messages[0], true)

	for session, want := range map[string]string{waitUnknownWriter: waitRefused, waitUnsealedPeer: waitReads} {
		received := waitMessage(t, database, waitPerson(carol), "session:"+session)
		requireWaitCause(t, database, "messages", received, "origin")
		requireRecipientReads(t, database, waitReaderOf(session, alice), "messages", received, "", want)
	}
}

func TestAProjectOfAWritersClosureHoldsForItsReceiverAlsoInAGap(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	waitBrokerRow(t, database, oauthwire.NumberedUse{Kind: oauthwire.RestoreClosedRecord, Session: waitUnknownWriter, TokenUse: oauthwire.TokenUse{Projects: &[]string{"PRIV"}}})
	message := waitMessage(t, database, waitProven(waitUnknownWriter), "session:"+waitReader)
	require := func() {
		t.Helper()
		requireWaitCause(t, database, "messages", message, "origin")
		requireRecipientReads(t, database, waitReaderOf(waitReader, alice), "messages", message, "", waitRefused)
		requireRecipientReads(t, database, waitReaderOf(waitReader, carol, "PRIV"), "messages", message, "", waitReads)
	}
	require()
	openUseGap(t, database)
	require()
}

func TestARestoreLeavesTheItemsOfASessionThatItDidNotClose(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	reader := waitReaderOf(waitReader, alice)
	addressed := waitMessage(t, database, waitProven(waitUnknownWriter), "session:"+waitReader)
	throughRole := waitMessage(t, database, waitProven(waitUnknownWriter), "role:reviewer")
	restoreClosing(t, database, false, waitUnsealed)
	requireRecipientReads(t, database, reader, "messages", addressed, "", waitReads)
	requireRecipientReads(t, database, reader, "messages", throughRole, "", waitUndecided)
}

func TestAnUndecidedMessageKeepsEveryOtherMarkerFromItsReceiver(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	for name, marker := range map[string]*string{
		"every project": new(store.EveryProjectTarget), "nobody": new(store.NobodyTarget), "a project that is not known": nil,
	} {
		t.Run(name, func(t *testing.T) {
			message := waitMessage(t, database, waitProven(waitUnknownWriter), "session:"+waitReader)
			requireRecipientReads(t, database, waitReaderOf(waitReader, alice), "messages", message, "", waitReads)
			waitInTx(t, database, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `update messages set target_project_keys = array_append(target_project_keys, $2::text) where id = $1`, message, marker)
				return err
			})
			requireWaitCause(t, database, "messages", message, "origin")
			requireRecipientReads(t, database, waitReaderOf(waitReader, alice), "messages", message, "", waitRefused)
		})
	}
}

func TestTheWriterOfAnUndecidedMessageMustStillSeeItsReceiver(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	reader, target := waitReaderOf(waitReader, alice), "session:"+waitReader
	message := waitMessage(t, database, waitProven(waitUnknownWriter), target)
	requireRecipientReads(t, database, reader, "messages", message, target, waitReads)
	waitExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values ($1, 'OTHER', true, $2, array['OTHER'])
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = true, target_project_keys = excluded.target_project_keys`, waitReader, alice)
	requireWaitCause(t, database, "messages", message, "origin")
	requireRecipientReads(t, database, reader, "messages", message, "", waitReads)
	requireRecipientReads(t, database, reader, "messages", message, target, waitRefused)
	unsealed := waitMessage(t, database, waitProven(waitUnsealed), target)
	requireWaitCause(t, database, "messages", unsealed, "uses")
	requireRecipientReads(t, database, reader, "messages", unsealed, target, waitRefused)
}

func TestANewPostOnAFileOfUnknownOriginIsReadAtOnceOnlyByItsReceiver(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	settleWaitSessions(t, database)
	unknown, unsealed := waitFile(t, database, waitUnknownWriter), waitFile(t, database, waitUnsealed)
	question := func(file, session string) string {
		return waitInsert(t, database, `insert into definitions (id, person, artifact_id, words, writer, agent_question)
			values (gen_random_uuid(), $1, $2, array['word'], $3, 'What is it?')`, carol, file, session)
	}
	for _, row := range []struct {
		name, table, id, cause string
		reader                 string
		want                   string
	}{
		{"a comment to the session that it mentions", "comments", waitMention(t, database, unknown, "session:"+waitReader), "origin", waitReader, waitReads},
		{"a comment to a session that it does not mention", "comments", waitMention(t, database, unknown, "session:"+waitReader), "origin", waitOther, waitUndecided},
		{"a comment on the file of an unsealed session", "comments", waitMention(t, database, unsealed, "session:"+waitReader), "uses", waitReader, waitUndecided},
		{"a side question to the session that it asks", "definitions", question(unknown, waitReader), "origin", waitReader, waitReads},
		{"a side question to a session that it does not ask", "definitions", question(unknown, waitReader), "origin", waitOther, waitUndecided},
		{"a side question on the file of an unsealed session", "definitions", question(unsealed, waitReader), "uses", waitReader, waitUndecided},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireWaitCause(t, database, row.table, row.id, row.cause)
			requireRecipientReads(t, database, waitReaderOf(row.reader, alice), row.table, row.id, "", row.want)
		})
	}
}

func openBeforeAnyPrivateProject(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	waitExec(t, database, `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full'), ($3, 'full')`, alice, carol, olga)
	waitExec(t, database, `insert into projects (key, name, default_assignee) values ('PUB', 'Public', $1), ('PRIV', 'Private', $1)`, olga)
	return database
}

func sweepOldEntries(t *testing.T, database *store.Store) {
	t.Helper()
	waitExec(t, database, `update session_use_state set broker_configured = true`)
	storetest.TurnRowSecurityOn(t, database)
	waitExec(t, database, `update projects set visibility = 'private' where key = 'PRIV'`)
	waitExec(t, database, `insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', $1, $2)`, carol, waitPerson(olga))
	waitExec(t, database, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('PRIV', 1, 'preparing', $1, now())`, olga)
	since := time.Now()
	for progressed := true; progressed; {
		waitInTx(t, database, func(tx pgx.Tx) error {
			step, err := store.StepSessionUseWork(t.Context(), tx, "PRIV", 1, since, true)
			progressed = step.Progressed
			return err
		})
	}
}

func TestAnUndecidedOldMessageStaysReadableToTheSessionThatItReached(t *testing.T) {
	t.Parallel()
	database := openBeforeAnyPrivateProject(t)
	deliver := func(state, session string) func(string) {
		return func(message string) {
			waitExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'steer', $2, $3)`, message, session, state)
		}
	}
	accept := func(session, receiptActor, receiptSession string, receiptAttempt int) func(string) {
		return func(message string) {
			waitExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, accepted_at, accepted_as)
				values ($1, 1, 'steer', $2, 'sent', now(), 'user_turn')`, message, session)
			waitExec(t, database, `insert into events (seq, type, actor, payload, notify) values (1, 'message.accepted', $1,
				jsonb_build_object('message_id', $2::text, 'attempt', $3::int, 'session_id', $4::text, 'accepted_as', 'user_turn', 'target', 'session:' || $4::text), false)`,
				receiptActor, message, receiptAttempt, receiptSession)
		}
	}
	reply := func(session, author string) func(string) {
		return func(message string) {
			answer := waitInsert(t, database, `insert into messages (author, body, target, in_reply_to) values ($1, 'answer', $2, $3)`, author, "session:"+waitUnsealedPeer, message)
			waitExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, reply_id) values ($1, 1, 'steer', $2, 'sent', $3)`, message, session, answer)
		}
	}
	report := func(session, author string) func(string) {
		return func(message string) {
			waitExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, error_author)
				values ($1, 1, 'steer', $2, 'failed', 'broken', $3)`, message, session, author)
		}
	}
	intent := func(message string) {
		waitExec(t, database, `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state)
			values ('message', $1::text::uuid, $2, 1, 'somebody', 'direct', 'steer', 'intent-' || $1::text, 'sent')`, message, "session:"+waitUnsealed)
	}
	fromPeer, fromPerson := waitProven(waitUnsealedPeer), waitPerson(carol)
	direct, reader := "session:"+waitUnsealed, waitReaderOf(waitUnsealed, alice)
	rows := []struct {
		name, author, target string
		evidence             func(message string)
		reader               model.Actor
		want                 string
	}{
		{"it accepted the message", fromPerson, direct, accept(waitUnsealed, waitProven(waitUnsealed), waitUnsealed, 1), reader, waitReads},
		{"another session of its person", fromPerson, direct, accept(waitUnsealed, waitProven(waitUnsealed), waitUnsealed, 1), waitReaderOf(waitOther, alice), waitUndecided},
		{"a credential that names it and does not prove it", fromPerson, direct, accept(waitUnsealed, waitProven(waitUnsealed), waitUnsealed, 1), RecipientActor(waitUnsealed, alice, nil, false, ""), waitUndecided},
		{"a personal token accepted under its name", fromPerson, direct, accept(waitUnsealed, waitNamed(waitUnsealed), waitUnsealed, 1), reader, waitUndecided},
		{"the receipt is of another attempt", fromPerson, direct, accept(waitUnsealed, waitProven(waitUnsealed), waitUnsealed, 2), reader, waitUndecided},
		{"another session accepted the message", fromPerson, direct, accept(waitOther, waitProven(waitOther), waitOther, 1), reader, waitUndecided},
		{"it answered", fromPeer, direct, reply(waitUnsealed, waitProven(waitUnsealed)), reader, waitReads},
		{"it answered for a role that another session held", fromPeer, "role:reviewer", reply(waitOther, waitProven(waitUnsealed)), reader, waitReads},
		{"another session answered its attempt", fromPeer, direct, reply(waitUnsealed, waitProven(waitOther)), reader, waitUndecided},
		{"a personal token answered under its name", fromPeer, direct, reply(waitUnsealed, waitNamed(waitUnsealed)), reader, waitUndecided},
		{"it reported an error", fromPeer, direct, report(waitUnsealed, waitProven(waitUnsealed)), reader, waitReads},
		{"another session reported an error on its attempt", fromPeer, direct, report(waitUnsealed, waitProven(waitOther)), reader, waitUndecided},
		{"a personal token reported an error under its name", fromPeer, direct, report(waitUnsealed, waitNamed(waitUnsealed)), reader, waitUndecided},
		{"it was only sent", fromPeer, direct, deliver(model.DeliveryStateSent, waitUnsealed), reader, waitUndecided},
		{"it was only queued", fromPeer, direct, deliver(model.DeliveryStateQueued, waitUnsealed), reader, waitUndecided},
		{"it is only pending", fromPeer, direct, deliver(model.DeliveryStatePending, waitUnsealed), reader, waitUndecided},
		{"it was only meant to be sent", fromPeer, direct, intent, reader, waitUndecided},
		{"nothing was tried", fromPeer, direct, func(string) {}, reader, waitUndecided},
		{"a person outside a private project of its writer", waitProven(waitPrivateWriter), direct, reply(waitUnsealed, waitProven(waitUnsealed)), reader, waitRefused},
		{"a member of a private project of its writer", waitProven(waitPrivateWriter), direct, reply(waitUnsealed, waitProven(waitUnsealed)), waitReaderOf(waitUnsealed, carol, "PRIV"), waitReads},
	}
	messages := make([]string, len(rows))
	for index, row := range rows {
		messages[index] = waitMessage(t, database, row.author, row.target)
		row.evidence(messages[index])
	}
	waitInTx(t, database, func(tx pgx.Tx) error {
		_, _, err := store.RecordOwnSessionUse(t.Context(), tx, oauthwire.OwnSessionUse{Kind: oauthwire.OwnUseRecord, Session: waitPrivateWriter,
			Person: new(carol), Projects: &[]string{"PRIV"}, TranscriptSources: json.RawMessage("null")}, "", true)
		return err
	})
	sweepOldEntries(t, database)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			requireWaitCause(t, database, "messages", messages[index], "old")
			requireRecipientReads(t, database, row.reader, "messages", messages[index], "", row.want)
		})
	}
}

func TestARestoreLeavesAnOldMessageToTheSessionThatAnsweredIt(t *testing.T) {
	t.Parallel()
	database := openBeforeAnyPrivateProject(t)
	reader, target := waitReaderOf(waitUnsealed, alice), "session:"+waitUnsealed
	answered := waitMessage(t, database, waitProven(waitUnsealedPeer), target)
	unanswered := waitMessage(t, database, waitProven(waitUnsealedPeer), target)
	answer := waitInsert(t, database, `insert into messages (author, body, target, in_reply_to) values ($1, 'answer', $2, $3)`,
		waitProven(waitUnsealed), "session:"+waitUnsealedPeer, answered)
	waitExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, reply_id) values ($1, 1, 'steer', $2, 'sent', $3)`,
		answered, waitUnsealed, answer)
	sweepOldEntries(t, database)
	for _, message := range []string{answered, unanswered} {
		requireWaitCause(t, database, "messages", message, "old")
	}
	requireRecipientReads(t, database, reader, "messages", answered, "", waitReads)
	requireRecipientReads(t, database, reader, "messages", unanswered, "", waitUndecided)
	restoreClosing(t, database, false, waitUnsealedPeer)
	requireRecipientReads(t, database, reader, "messages", answered, "", waitReads)
	requireRecipientReads(t, database, reader, "messages", unanswered, "", waitRefused)
}

func TestAnOldMessageThatItsUnsealedWriterEditsWaitsAgainForTheSessionThatItReached(t *testing.T) {
	t.Parallel()
	database := openBeforeAnyPrivateProject(t)
	reader := waitReaderOf(waitUnsealed, alice)
	message := waitMessage(t, database, waitProven(waitUnsealedPeer), "session:"+waitUnsealed)
	waitExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, error_author)
		values ($1, 1, 'steer', $2, 'failed', 'broken', $3)`, message, waitUnsealed, waitProven(waitUnsealed))
	sweepOldEntries(t, database)
	requireWaitCause(t, database, "messages", message, "old")
	requireRecipientReads(t, database, reader, "messages", message, "", waitReads)
	waitExec(t, database, `update messages set body = 'new words' where id = $1`, message)
	requireWaitCause(t, database, "messages", message, "uses")
	requireRecipientReads(t, database, reader, "messages", message, "", waitUndecided)
}

func TestAnUndecidedOldCommentStaysReadableToTheSessionThatItReached(t *testing.T) {
	t.Parallel()
	database := openBeforeAnyPrivateProject(t)
	file := waitFile(t, database, waitUnsealedPeer)
	target := "session:" + waitReader
	answer := func(comment, author string) string {
		return waitInsert(t, database, `insert into comments (artifact_id, author, body, reply_to) values ($1, $2, 'answer', $3)`, file, author, comment)
	}
	rows := []struct {
		name, state, replier, reporter string
		want                           string
	}{
		{"it answered", model.DeliveryStateSent, waitProven(waitReader), "", waitReads},
		{"another session answered its attempt", model.DeliveryStateSent, waitProven(waitOther), "", waitUndecided},
		{"a personal token answered under its name", model.DeliveryStateSent, waitNamed(waitReader), "", waitUndecided},
		{"it reported an error", model.DeliveryStateFailed, "", waitProven(waitReader), waitReads},
		{"another session reported an error on its attempt", model.DeliveryStateFailed, "", waitProven(waitOther), waitUndecided},
		{"it was only sent", model.DeliveryStateSent, "", "", waitUndecided},
		{"it was only queued", model.DeliveryStateQueued, "", "", waitUndecided},
	}
	comments := make([]string, len(rows))
	for index, row := range rows {
		comments[index] = waitMention(t, database, file, target)
		var reply, reporter, problem *string
		if row.replier != "" {
			reply = new(answer(comments[index], row.replier))
		}
		if row.reporter != "" {
			reporter, problem = new(row.reporter), new("broken")
		}
		waitExec(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, reply_id, error, error_author)
			values ($1, $2, 1, 'steer', $3, $4, $5, $6, $7)`, comments[index], target, waitReader, row.state, reply, problem, reporter)
	}
	sweepOldEntries(t, database)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			requireWaitCause(t, database, "comments", comments[index], "old")
			requireRecipientReads(t, database, waitReaderOf(waitReader, alice), "comments", comments[index], "", row.want)
		})
	}
}

func TestAStoredEntryThatIsMissingIsRefusedAndAFailedReadIsAnError(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	reader := waitReaderOf(waitReader, alice)
	for _, table := range []string{"messages", "comments", "definitions"} {
		requireRecipientReads(t, database, reader, table, "00000000-0000-4000-8000-000000000000", "", waitRefused)
		if allowed, err := RecipientMayReadStored(t.Context(), database.Pool, reader, table, "no-id", ""); allowed || err == nil || errors.Is(err, envoybus.ErrItemUndecided) {
			t.Errorf("a failed read of %s = %t, %v; want false and an error", table, allowed, err)
		}
	}
}
