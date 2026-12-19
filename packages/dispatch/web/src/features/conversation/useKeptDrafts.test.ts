import { expect, test } from "bun:test";

import { ApiError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { SendStoppedError } from "../writes/keyed-write";
import type { HeldSend } from "./held-sends";
import { request } from "./held-sends-fixture";
import { KeptEditUncheckedError, type SentEdit, saveCommentEdit } from "./send-request";
import { unsentDraftsOf } from "./unsent-drafts";
import { mountDraft } from "./useKeptDrafts";

/** An edit of `comment-1`, written over "B": one this build saves held to the body its editor
 *  read, or one an older build kept, which is never saved again (`olderBuild`). */
function editOver(olderBuild: boolean): SentEdit {
  return olderBuild
    ? { base: "B", id: "comment-1", olderBuild: true, save: saveCommentEdit }
    : { base: "B", blocks: undefined, id: "comment-1", ifMatch: '"3"', save: saveCommentEdit };
}

/** A refused edit whose save sent `sent` and whose reader wrote `written` over the refusal, as
 *  `HeldSends.keep` holds the two: the request's text as it went out, and the reader's in its
 *  draft. `trimsBody` marks a record the build before this one kept. */
function refusedEdit(
  sent: string,
  written: string,
  refusal: Error,
  options: { readonly olderBuild?: boolean; readonly trimsBody?: true } = {}
): HeldSend {
  return {
    draft: { ask: request.ask, draft: { body: written, replacement: "" } },
    id: 1,
    mutationKey: ["comment-composer", "comment-1"],
    pressedAt: 0,
    refusal,
    request: {
      ...request,
      draft: { body: sent, replacement: "" },
      edit: editOver(options.olderBuild === true),
      ...(options.trimsBody === undefined ? {} : { trimsBody: options.trimsBody }),
    },
    rowKey: "send-0",
    signingOutElsewhere: false,
    status: "refused",
  };
}

/** What the composer of `comment-1`'s edit opens with over `held`, now that the comment reads
 *  `comment`. */
function opened(held: HeldSend, comment: string) {
  const { body, changed, taken } = mountDraft({
    anchor: undefined,
    composerName: undefined,
    edit: { body: comment, id: "comment-1" },
    held,
    inline: false,
    kind: "comment",
    owner: request.owner,
    replyTo: null,
    seedMentions: [],
    standing: false,
    statement: undefined,
    unsent: unsentDraftsOf(new DispatchQueryClient()),
  });
  return { body, changed: changed?.body, taken };
}

const changedUnderIt = new ApiError(409, {
  code: "PRECONDITION_FAILED",
  error: "the comment changed",
});

// A refused edit is decided by the text the reader holds - what the field would take, or offer
// beside the comment - never by the text its refused save sent: once the reader writes over the
// refusal, the two differ. A record the build before this one kept reads that text trimmed, as
// that build read it.
test("a refused edit is weighed by the text its reader wrote over the refusal, not by the text its save sent", () => {
  expect({
    // The save of T1 landed and its answer was lost: the comment holds T1, so T2 is a change of
    // it, and waits beside it, as the open page offers it (`changedUnder`).
    stoppedThatLanded: opened(refusedEdit("T1", "T2", new SendStoppedError()), "T1"),
    // Another save already wrote the reader's T2: nothing to offer beside it.
    refusedForAChangeToTheirText: opened(refusedEdit("T1", "T2", changedUnderIt), "T2"),
    // The build before kept it, and reads the reader's text trimmed.
    keptByTheBuildBefore: opened(
      refusedEdit(" T1 ", "  T2 \n", changedUnderIt, { trimsBody: true }),
      "T2"
    ),
    // An edit an older build kept, whose save the comment holds: the reader's later text is not
    // held, and waits beside the comment (`checkKeptEdit`).
    keptByAnOlderBuild: opened(
      refusedEdit("T1", "T2", new KeptEditUncheckedError(new Error("down")), {
        olderBuild: true,
        trimsBody: true,
      }),
      "T1"
    ),
  }).toEqual({
    keptByAnOlderBuild: { body: "T1", changed: "T2", taken: false },
    keptByTheBuildBefore: { body: "  T2 \n", changed: undefined, taken: true },
    refusedForAChangeToTheirText: { body: "T2", changed: undefined, taken: true },
    stoppedThatLanded: { body: "T1", changed: "T2", taken: false },
  });
});

/** What the composer of `comment-1`'s edit opens with over the draft `written` it kept when it
 *  went away, written over "B", now that the comment reads `comment`. */
function openedOverKept(written: string, comment: string) {
  const unsent = unsentDraftsOf(new DispatchQueryClient());
  const composerName = "comment-edit:comment-1";
  unsent.keepAway(composerName, {
    anchor: undefined,
    base: "B",
    draft: { body: written, replacement: "" },
    owner: request.owner,
    replyTo: null,
    statement: undefined,
  });
  const { body, changed, taken } = mountDraft({
    anchor: undefined,
    composerName,
    edit: { body: comment, id: "comment-1" },
    held: undefined,
    inline: false,
    kind: "comment",
    owner: request.owner,
    replyTo: null,
    seedMentions: [],
    standing: false,
    statement: undefined,
    unsent,
  });
  return { body, changed: changed?.body, taken };
}

// This build saves an edit trimmed (`composeRequest`), so a draft kept for an edit over a comment
// saved since as that draft trimmed is the text a save of it would save: it goes back in the field
// with nothing beside the comment. A draft whose words differ waits beside the comment.
test("a kept edit draft over a comment saved since as that draft trimmed goes in the field, and one of other words waits beside it", () => {
  expect({
    otherWords: openedOverKept("  newer", "new"),
    trimmedSaved: openedOverKept("  new \n", "new"),
  }).toEqual({
    otherWords: { body: "new", changed: "  newer", taken: false },
    trimmedSaved: { body: "  new \n", changed: undefined, taken: true },
  });
});
