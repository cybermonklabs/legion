package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
//     unchanged (its first statement `return aad`). The tag then opens for a sight it was not
//     sealed for and the read answers 304, failing "once the member's kind is written full".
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
	require304(t, srv, listed, "artifact", specID, memberTag, "the member's tag while its kind stands")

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
// over the revision tables that it sent before any sight was bound, for a full member and for a
// restricted one alike.
//
// Control: make questionMapSightAAD read no memory (drop its rememberedViewer call so it always
// resolves): both callers' 304s then send two statements, and "sent %d statements" fails for each.
func TestAQuestionMapConditionalReadCostsNoStatementOfItsOwn(t *testing.T) {
	t.Parallel()
	const listed = "costed-member@example.com"
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	issue := createInteractionIssue(t, srv.handler, "QMC", "A map read for its cost", "# Spec\n\n"+questionBlockText("q1", "First question?"))
	specID := issue.PrimaryArtifactID
	awaitIndexedAskBlock(t, srv.handler, specID, "q1", "First question?")
	seedMember(t, srv.database, srv.served.deps, listed, "restricted", "QMC")
	for _, login := range []string{"alice", listed} {
		tag, _ := requireFreshTag(t, srv, login, "artifact", specID, login+"'s first read")
		response, statements := srv.poll(t, login, "artifact", specID, tag)
		if response.Code != http.StatusNotModified {
			t.Fatalf("%s's tag: %d %s, want 304", login, response.Code, response.Body.String())
		}
		if len(statements) != 1 {
			sent := make([]string, 0, len(statements))
			for _, statement := range statements {
				sent = append(sent, statement.SQL)
			}
			t.Errorf("%s's 304 sent %d statements, want one over the revision tables: %q", login, len(statements), sent)
		}
		requireOnlyRevisionTablesSQL(t, statements, login+"'s 304")
	}
}
