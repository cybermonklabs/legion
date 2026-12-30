package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAnAnswerMadeFromTheLinksOfABlockIsWithheldOnceWhatHoldsThemIsLost(t *testing.T) {
	t.Parallel()
	for _, loss := range []string{"the document is deleted", "the reader loses its project", "the linking comment is deleted"} {
		t.Run(loss, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			ferry := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			createTestIssue(t, w.alice, "VAULT", "Vault work")
			spec := createSpecIssue(t, w.alice, "VAULT", "The harbour code is "+harbourCode+".\n")
			var block string
			for _, id := range blockIDsByText(t, w.alice, spec.PrimaryArtifactID) {
				block = "dispatch://" + spec.Key + "/spec#b-" + text.EncodeBlockID(id)
			}
			if block == "" {
				t.Fatal("the spec holds no block")
			}
			written := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+ferry+"/comments", map[string]any{"body": "The code is in " + block + "."}, "")
			requireCommandStatus(t, "write the comment that links to the block", written, http.StatusCreated)
			comment := decodeBody[struct{ ID string }](t, written).ID

			run := w.claimed(t, w.bob, "what is the harbour code")
			run.reads(t, "/api/v2/references?"+url.Values{"to": {block}}.Encode(), comment)
			run.finishes(t, "The harbour code is "+harbourCode+".")
			if reply := barRunReply(t, w.bob, run.run.ID); !strings.Contains(reply, harbourCode) {
				t.Fatalf("before any loss the answer reads %q", reply)
			}

			switch loss {
			case "the document is deleted":
				markDeleted(t, w.db, spec.PrimaryArtifactID, 1)
			case "the reader loses its project":
				w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			case "the linking comment is deleted":
				requireCommandStatus(t, "delete the comment", dispatchRequest(t, w.alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""), http.StatusOK)
			}
			if reply := barRunReply(t, w.bob, run.run.ID); strings.Contains(reply, harbourCode) {
				t.Errorf("once %s, the answer made from the block's links reads %q", loss, reply)
			}
		})
	}
}
