package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/asks/{id}", Auth: authAny, Versions: onlyV2,
		Description: "Change an open ask: reword question, options, multiple or urgency, or hand it to another " +
			"person via asked_of. On a reword, an asking session can edit its own question (recorded under the " +
			"session; a bearer names its session in actor when its credential proves none), and a credential with " +
			"the person scope can edit another author's open question, but not an approval ask (Dispatch records " +
			"the person and any acting agent; another session without the person scope gets 403 NOT_AUTHOR). The " +
			"response contains edited_at, and ask.edited contains the current ask, prior mutable fields and " +
			"edited_by. This route cannot change the anchor selected at creation. For a block ask, the `:::ask` " +
			"block and ask row update in one transaction: the row uses the block's parsed values when valid, " +
			"settlement does not restore the old wording, and settlement writes one version when the edit leaves " +
			"text differing from the latest version. An urgency or multiple edit updates attributes only, keeping " +
			"body, formatting, links, marks and inner block IDs unchanged. A changed question or option uses the " +
			"Markdown parser and replaces only changed text, applying normal document edit rules to anchors inside " +
			"that text. Resending unchanged values returns 200 and preserves document text, block IDs and anchors; " +
			"the ask row still records the edit, and the retry creates no document version. Text the block would " +
			"not preserve returns 400 ASK_BLOCK_TEXT naming the field (for example, an option label cannot contain " +
			"a colon followed by a space) and saves nothing. Dispatch checks submitted Markdown before and after " +
			"parsing: the pre-parse check counts each backslash, asterisk, underscore, tilde, backtick, square " +
			"bracket and less-than sign " + countAsFrequency(pmdoc.PlainTextEscapeWeight()) + " and each line feed " +
			countAsFrequency(pmdoc.PlainTextLineFeedWeight()) + ". Text above the weighted element limit returns " +
			"413 CAP_EXCEEDED. A block edit returns 413 CAP_EXCEEDED and leaves the ask unchanged if it makes the " +
			fmt.Sprintf("stored Markdown larger than before and larger than %d MiB, or heavier than before and heavier than %s ",
				pmdoc.MaxDocumentBytes>>20, routeDescriptionNumbers.Sprintf("%d", pmdoc.MaxDocumentElements)) +
			"weighted elements. A block ask in a retired document takes no new text and returns 409 DOCUMENT_RETIRED " +
			"(or 409 DECISIONS_ARE_NODES in an issue's retired decisions document: a decision is a `decision` block " +
			"in the spec), writing nothing. On a hand-on, asked_of names the email of somebody who has signed in " +
			"(400 ASSIGNEE_NOT_ALLOWED otherwise) and needs the person scope: the ask waits on them from now on, " +
			"wherever its issue goes, and naming the assignee of its own issue empties the field instead so the " +
			"ask follows its issue again; either way the row records asked_of_by and asked_of_at, and the act is " +
			"recorded as the person the credential acts for. A body naming both reword fields and asked_of, or " +
			"neither, is 400 INVALID_ASK. Answers the ask as GET /api/v2/asks/{id} reads it. An ask that is not " +
			"open is 409 ASK_NOT_OPEN, an approval request's wording 409 ASK_KIND_FIXED, an ask on a closed issue " +
			"409 ISSUE_CLOSED, 404 ASK_NOT_FOUND. " +
			specWriterDocumentText("a reword of a block ask in its spec or Verification document"),
		Handler:  s.editAskV2,
		Resource: "asks", Kind: kindItem, Key: "{id}",
		Body:        requestBody{Kind: bodyJSON, Type: editAskV2Input{}},
		Shape:       routeShape{Status: http.StatusOK, Response: askWriteV2{}},
		Authorities: []authorityRule{askAskedOfAuthority},
		Scope:       scopeProject, ProjectOf: projectPathAsk,
		IDs: v2AskIDs(),
		// A reword of a block ask rewrites its block (docs.SetAskBlockText).
		Refusals: documentRefusals(
			undeclaredKeyRefusal, askMissingRefusal, notAuthorRefusal, assigneeNotSignedInRefusal, valuePastBoundRefusal,
			issueClosedRefusal, askBlockMissingRefusal, documentPastSizeBoundRefusal, askInvalidRefusal,
			apicode.Refusal{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen},
			apicode.Refusal{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed},
			apicode.Refusal{Condition: apicode.AskBlockUnrepresentable, Code: apicode.AskBlockText},
			specWriterNotArchitectRefusal,
		),
	}
})
