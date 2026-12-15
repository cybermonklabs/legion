package api

import (
	"net/http"
	"strings"
	"testing"
)

// TestAQuestionMapTagStandsOnlyForTheSightItWasSealedFor drives what a question-map validator
// binds of its caller (questionMapSightAAD). The document and its questions are untouched
// throughout, so the three revision stamps a tag names stand: only what the caller sees moves.
//
//   - A restricted member listed on the project polls the map, is answered a tag, and polls again
//     with it: 304. It is then taken off the project's list, which moves no stamp of the document
//     or its owner, and its tag answers 200 - and the map it is answered then holds no question of
//     a document it no longer sees.
//   - A full member's tag binds no sight, so it is the tag this route answered before any of this,
//     and its 304 reads one statement over the revision tables alone (requireOnlyRevisionTablesSQL).
//   - The same document polled by a restricted member and by a full member answers two tags, since
//     one binds its caller's sight and the other binds none.
//
// Controls:
//   - the member's 304 after its access changed: make questionMapSightAAD answer aad unchanged
//     (its first statement `return aad`). The tag then opens for a sight it was not sealed for and
//     the read answers 304, failing "once the member is off the project's list".
//   - the full member's one statement: make questionMapSightAAD bind the sight of every caller
//     (`return fmt.Appendf(aad, "sight=%q\n", listAnswerSight(ctx))`). The full member's tag then
//     binds `sight=""` and differs from the one this route answered before, failing "a full
//     member's tag".
//   - two tags for two callers: the same `return aad` as the first control. Both callers then seal
//     under one AAD and the tags compare equal, failing "the two callers' tags".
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
	require304(t, srv, listed, "artifact", specID, memberTag, "the member's tag while it is listed")

	fullTag, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "a full member's first read")
	if memberTag == fullTag {
		t.Errorf("the two callers' tags are both %s, want a tag of its own for the caller whose sight is bound", memberTag)
	}
	t.Run("a full member's tag binds no sight and its 304 reads one statement", func(t *testing.T) {
		response, statements := srv.poll(t, "alice", "artifact", specID, fullTag)
		if response.Code != http.StatusNotModified {
			t.Fatalf("a full member's tag: %d %s, want 304", response.Code, response.Body.String())
		}
		requireOnlyRevisionTablesSQL(t, statements, "a full member's 304")
	})

	seedExec(t, database, "take the member off the project's list",
		`delete from project_access where project_key = 'QMS' and principal_kind = 'person' and principal = $1`, listed)
	answered, _ := srv.poll(t, listed, "artifact", specID, memberTag)
	if answered.Code != http.StatusOK {
		t.Fatalf("once the member is off the project's list its tag answers %d %s, want 200: the map is read again for the sight it has now",
			answered.Code, answered.Body.String())
	}
	if body := answered.Body.String(); strings.Contains(body, "First question?") {
		t.Errorf("the map answered to a member off the project's list is %s, want no question of a document it no longer sees", body)
	}
	if again, _ := srv.poll(t, "alice", "artifact", specID, fullTag); again.Code != http.StatusNotModified {
		t.Errorf("the full member's tag answers %d after another caller's access changed, want 304: nothing of its own moved", again.Code)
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
	names, stop := runningAnswerNames(t, srv.database)
	defer stop()
	srv.served.deps.AnswerNames = names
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
