package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAQuestionMapTagStandsOnlyForTheSightItWasSealedFor drives what a question-map validator
// binds of its caller (questionMapSightAAD). The document and its questions are untouched
// throughout, and the write that moves what one caller sees is a write of that person's member
// kind, which moves no revision stamp the tag names: `people` carries none of the question-map
// revision triggers (store/migrations/20261203165018_question_map_revisions.up.sql:519-523 names
// project_access, and the file's head lists the nine tables that carry one; people is not among
// them). So only the sight the tag binds can move, which is what this reads.
//
//   - A restricted member listed on the project polls the map, is answered a tag, and polls again
//     with it: 304. Its member kind is then written full, which moves what it sees - a full member
//     sees every row while no project is private - and its tag answers 200 once this process has
//     read that write. Until then its memory (AnswerNames, which the rig runs) still holds the
//     member's restricted viewer, under which the tag opens: the one window questionMapSightAAD
//     documents. So the poll is repeated until a notification drops that viewer, and fails if
//     none ever does.
//   - A full member's tag binds no sight, so it is the tag this route answered before any of this,
//     and its 304 reads one statement over the revision tables alone (requireOnlyRevisionTablesSQL).
//     It still answers 304 after the other person's member kind is written, since nothing its own
//     tag binds moved.
//
// It does not read that two callers' tags differ: a tag binds the acting credential as well
// (questionMapAAD, through graphstore.ActingCredential, whose JSON names the person), so two
// people's tags differ whatever either sees, and a line reading that would pass with no sight
// bound at all.
//
// Controls:
//   - the member's 304 after its own standing changed: make questionMapSightAAD answer aad
//     unchanged (its first statement `return r, aad, nil`). The tag then opens for a sight it was
//     not sealed for and the read answers 304, failing "once the member's kind is written full".
//   - a full member's tag is today's: delete questionMapSightAAD's viewerSeesEveryRow arm. Alice's
//     tag then binds her sight, and the AAD the route bound before any sight was bound
//     (questionMapAAD alone, as the conditional test opens a tag) no longer opens it, failing "a
//     full member's tag does not open under the AAD it was sealed under before sights were bound".
func TestAQuestionMapTagStandsOnlyForTheSightItWasSealedFor(t *testing.T) {
	t.Parallel()
	const listed = "listed-member@example.com"
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	handler, database := srv.handler, srv.database
	issue := createInteractionIssue(t, handler, "QMS", "A map read by two callers", "# Spec\n\n"+questionBlockText("q1", "First question?"))
	specID := issue.PrimaryArtifactID
	awaitIndexedAskBlock(t, handler, specID, "q1", "First question?")
	seedMember(t, database, srv.served.deps, listed, "restricted", "QMS")

	memberTag, _ := requireFreshTag(t, srv, listed, "artifact", specID, "the member's first read")
	// A notification of the seeds above (seedMember writes people and project_access) can reach
	// this process between that read and the one below, dropping the viewer it remembered, which
	// the next read resolves again: one statement more than the revision tables' (the window
	// questionMapSightAAD documents). So the read is repeated until it costs that one statement,
	// and the arm fails where it never does; its control, which binds no sight, answers 304 with
	// the resolve every time and so fails on the last try.
	for attempt := range 50 {
		res, stmts := srv.poll(t, listed, "artifact", specID, memberTag)
		if res.Code != http.StatusNotModified {
			t.Fatalf("the member's tag while its kind stands: %d %s, want 304", res.Code, res.Body.String())
		}
		if len(stmts) == 1 || attempt == 49 {
			require304(t, srv, listed, "artifact", specID, memberTag, "the member's tag while its kind stands")
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	fullTag, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "a full member's first read")
	t.Run("a full member's tag binds no sight and its 304 reads one statement", func(t *testing.T) {
		plain := srv.served.questionMapAAD(false, "artifact", specID, model.Actor{Kind: "user", ID: "alice"})
		if _, err := srv.seal.open(plain, fullTag); err != nil {
			t.Errorf("a full member's tag does not open under the AAD it was sealed under before sights were bound: %v", err)
		}
		response, statements := srv.poll(t, "alice", "artifact", specID, fullTag)
		if response.Code != http.StatusNotModified {
			t.Fatalf("a full member's tag: %d %s, want 304", response.Code, response.Body.String())
		}
		requireOnlyRevisionTablesSQL(t, statements, "a full member's 304")
	})

	seedExec(t, database, "write the member's kind full",
		`update people set member_kind = 'full' where email = $1`, listed)
	answered, _ := srv.poll(t, listed, "artifact", specID, memberTag)
	for attempt := 1; answered.Code == http.StatusNotModified && attempt < 50; attempt++ {
		time.Sleep(20 * time.Millisecond)
		answered, _ = srv.poll(t, listed, "artifact", specID, memberTag)
	}
	if answered.Code != http.StatusOK {
		t.Fatalf("once the member's kind is written full its tag answers %d %s, want 200: the map is read again for the sight it has now",
			answered.Code, answered.Body.String())
	}
	if again, _ := srv.poll(t, "alice", "artifact", specID, fullTag); again.Code != http.StatusNotModified {
		t.Errorf("the full member's tag answers %d after another person's kind was written, want 304: nothing its own tag binds moved", again.Code)
	}
}

// TestAQuestionMapConditionalReadCostsNoStatementOfItsOwn records what a conditional read of the
// question map costs each caller in a process whose memory of its callers is live, which is every
// deployed one: the sight a tag binds is read off that memory, so a 304 sends the one statement
// over the revision tables that it sent before any sight was bound, for a full member, for a
// restricted one, and for an agent's session presenting a broker token. The route looks its
// caller up under the credential that caller presented, the key resolveViewer kept its viewer
// under (callerCredential): a broker token always names its session, which a recorded actor
// (model.Actor.Recorded) drops, so a lookup by the recorded actor would miss for every agent and
// resolve its viewer again on each of its conditional reads.
//
// Each write that sets the callers up notifies the memory, and one that reached it after a
// caller's first read would drop the viewer that read kept; so a marker sent after them is waited
// for first, which Postgres delivers after them. The broker's verifier keeps its proofs' replay
// rows on the untraced pool, as the rig's sign-in reads its people there: what proving a
// credential costs is the same on every route, and none of it is the map's.
//
// Controls, each a scratch change that fails the test:
//   - make questionMapSightAAD read no memory (drop its rememberedViewer call so it always
//     resolves): every caller's 304 then sends two statements, and "sent %d statements" fails for
//     the first caller, alice, before requireOnlyRevisionTablesSQL ends the test;
//   - make getReferenceQuestions hand questionMapSightAAD the recorded caller (who) in place of
//     actor: the browsers' lookups still find their slots, the agent's misses, its 304 resolves
//     its viewer again, and "sent %d statements" fails for the agent alone.
func TestAQuestionMapConditionalReadCostsNoStatementOfItsOwn(t *testing.T) {
	t.Parallel()
	const listed, token, marker = "costed-member@example.com", "a-token-of-an-agents-session", "s:ses-cost-test-marker"
	database := storetest.Open(t)
	broker := ciphertokentest.NewStubBroker(t)
	srv := newConditionalQuestionMapServer(t, testServerOptions{
		store:        database,
		brokerTokens: func(*store.Store) *ciphertoken.Verifier { return stubBrokerTokens(t, broker)(database) },
	})
	issue := createInteractionIssue(t, srv.handler, "QMC", "A map read for its cost", "# Spec\n\n"+questionBlockText("q1", "First question?"))
	specID := issue.PrimaryArtifactID
	awaitIndexedAskBlock(t, srv.handler, specID, "q1", "First question?")
	seedMember(t, srv.database, srv.served.deps, listed, "restricted", "QMC")
	agent := newBrokerCaller(t)
	broker.Says(token, personScopedTokenAnswer(agent.jkt))
	seedExec(t, srv.database, "send a marker after the callers' writes", `select pg_notify($1, $2)`, answerNamesChannel, marker)
	srv.heard(t, marker)
	target := "/api/v1/references/questions?kind=artifact&id=" + url.QueryEscape(specID)
	browser := func(login string) func() *http.Request {
		return func() *http.Request {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("X-Dispatch-User", login)
			return request
		}
	}
	for _, caller := range []struct {
		name    string
		request func() *http.Request
	}{
		{"alice", browser("alice")},
		{listed, browser(listed)},
		{"an agent's session", func() *http.Request { return agent.presenting(t, http.MethodGet, target, token, nil) }},
	} {
		fresh, _ := srv.pollRequest(t, caller.request())
		tag := fresh.Header().Get("ETag")
		if fresh.Code != http.StatusOK || !strings.HasPrefix(tag, `"qm3.`) {
			t.Fatalf("%s's first read: %d ETag=%q %s, want 200 and a tag", caller.name, fresh.Code, tag, fresh.Body.String())
		}
		response, statements := srv.pollRequest(t, caller.request(), tag)
		if response.Code != http.StatusNotModified {
			t.Fatalf("%s's tag: %d %s, want 304", caller.name, response.Code, response.Body.String())
		}
		if len(statements) != 1 {
			sent := make([]string, 0, len(statements))
			for _, statement := range statements {
				sent = append(sent, statement.SQL)
			}
			t.Errorf("%s's 304 sent %d statements, want one over the revision tables: %q", caller.name, len(statements), sent)
		}
		requireOnlyRevisionTablesSQL(t, statements, caller.name+"'s 304")
	}
}

// TestAQuestionMapWhoseCallersSightCannotBeReadAnswersTheServersError drives the failure of the
// promise the question map's gate carries in place of a resolved viewer (sight.go's viewerCell).
// The promise is read first inside a transaction the request holds, where the pool refuses the
// resolve a second connection (store.ErrNestedAcquire), as a resolve that failed for any other
// reason - the statement refused, the connection lost - leaves it: the cell then holds that error
// beside the empty viewer, which sees nothing. A failure to look the caller up never reaches the
// promise: the gate refuses it first, 401 or 503 as every login check does
// (TestTheGateRefusesACallerWhoseLookupFails walks this row too), so what is left for the
// promise is the server's own failure, which is the server's error.
//
// Every read of the map behind it answers that error as the server's error, whichever reader of
// the promise the request reaches first: the sight its validator binds (questionMapSightAAD), for
// a read by a whole id, and the hold of its reads to the caller (readsHeldToCaller, through
// viewerOf), for a read by an id written short, which binds no validator. Before this each
// answered as a caller who sees no row: kind=artifact 200 with no question, since a whole-uuid
// artifact is its own scope whether or not its document is seen, and kind=ask 404, the ask's text
// belonging to no document anyone can see.
//
// Control: in viewerOf (graph_reader.go), drop the promise's error (`if viewer, held :=
// viewerFrom(r.Context()); held { return viewer, nil }`). The read by an id written short binds no
// validator, so viewerOf is the one reader of the failed promise on its way, and its line "want
// the server's error" fails with 404: that arm proves this control. The two reads by a whole id
// meet questionMapSightAAD first. Where this process remembers no viewer of alice's credential
// (AnswerNames.rememberedViewer), it reads the promise and answers its error through its own `case
// err != nil` arm, and those two lines still pass; where it remembers one, it reads no promise,
// and they fail with 200 and 404. Nothing here fixes which, so only the short id's failure is
// certain. Dropping questionMapSightAAD's `case err != nil` arm alone leaves this test green:
// viewerOf, behind it, answers the error either way.
func TestAQuestionMapWhoseCallersSightCannotBeReadAnswersTheServersError(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	issue := createInteractionIssue(t, srv.handler, "QMU", "A map whose caller's sight cannot be read",
		"# Spec\n\n"+questionBlockText("q1", "First question?"))
	specID := issue.PrimaryArtifactID
	awaitIndexedAskBlock(t, srv.handler, specID, "q1", "First question?")
	var askID string
	if err := srv.database.Pool.QueryRow(context.Background(),
		`select id::text from asks where block_artifact_id = $1`, specID).Scan(&askID); err != nil {
		t.Fatalf("read the ask of the spec's question block: %v", err)
	}
	served := srv.served
	row := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: questionMapRoute, Sight: sightFiltered}}
	refused := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			tx, err := served.deps.Store.Pool.BeginTx(r.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Errorf("begin the transaction the resolve is refused under: %v", err)
				return
			}
			_, _, _, resolveErr := served.requestViewer(r)
			if err := tx.Rollback(r.Context()); err != nil {
				t.Errorf("roll that transaction back: %v", err)
				return
			}
			if !errors.Is(resolveErr, store.ErrNestedAcquire) {
				t.Errorf("the promise read inside the transaction answered %v, want store.ErrNestedAcquire: this test states nothing", resolveErr)
				return
			}
			next(w, r)
		}
	}
	mounted := served.holdToSight(row, served.holdAnswers(refused(served.getReferenceQuestions)))
	read := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		// The caller as every layer outside the gate leaves it, so nothing here resolves a
		// credential: what the test drives is the resolve of what that caller sees.
		caller := context.WithValue(context.Background(), resolvedCallerKey{},
			resolvedCaller{actor: model.BrowserActor("alice"), human: true})
		request := httptest.NewRequest(http.MethodGet, questionMapRoute+"?"+query, nil).
			WithContext(store.WithTransactionTracking(caller))
		recorder := httptest.NewRecorder()
		mounted(recorder, request)
		return recorder
	}
	for _, source := range []struct{ what, query string }{
		{"kind=artifact, which answered 200 with no question", "kind=artifact&id=" + url.QueryEscape(specID)},
		{"kind=ask, which answered 404", "kind=ask&id=" + url.QueryEscape(askID)},
		{"kind=ask by an id written short, which binds no validator", "kind=ask&id=" + askID[:8]},
	} {
		answer := read(source.query)
		if answer.Code != http.StatusInternalServerError {
			t.Errorf("the question map of %s, whose caller's sight could not be read: %d %s, want the server's error",
				source.what, answer.Code, answer.Body.String())
		}
		if tag := answer.Header().Get("ETag"); tag != "" {
			t.Errorf("the question map of %s answered the validator %q, want none: no sight was read to bind it to", source.what, tag)
		}
	}
}
