import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { keptTab } from "../../__tests__/kept-sends-harness";
import { ApiError } from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import type { HeldSend } from "./held-sends";
import { request } from "./held-sends-fixture";
import { KeptEditUncheckedError, type SentEdit, saveCommentEdit } from "./send-request";
import { type AwayDraft, type UnsentDrafts, unsentDraftsOf } from "./unsent-drafts";
import { mountDraft } from "./useKeptDrafts";

function editOver(olderBuild: boolean): SentEdit {
  return olderBuild
    ? { base: "B", id: "comment-1", olderBuild: true, save: saveCommentEdit }
    : { base: "B", blocks: undefined, id: "comment-1", ifMatch: '"3"', save: saveCommentEdit };
}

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
    unsent: unsentDraftsOf(new QueryClient()),
  });
  return { body, changed: changed?.body, taken };
}

const changedUnderIt = new ApiError(409, {
  code: "PRECONDITION_FAILED",
  error: "the comment changed",
});

// If this test fails because it is brittle, delete it.
test("a refused edit is weighed by the text its reader wrote over the refusal, not by the text its save sent", () => {
  expect({
    stoppedThatLanded: opened(refusedEdit("T1", "T2", new SendStoppedError()), "T1"),
    refusedForAChangeToTheirText: opened(refusedEdit("T1", "T2", changedUnderIt), "T2"),
    keptByTheBuildBefore: opened(
      refusedEdit(" T1 ", "  T2 \n", changedUnderIt, { trimsBody: true }),
      "T2"
    ),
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

function openedOverKept(written: string, comment: string) {
  const unsent = unsentDraftsOf(new QueryClient());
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

test("a kept edit draft over a comment saved since as that draft trimmed goes in the field, and one of other words waits beside it", () => {
  expect({
    otherWords: openedOverKept("  newer", "new"),
    trimmedSaved: openedOverKept("  new \n", "new"),
  }).toEqual({
    otherWords: { body: "new", changed: "  newer", taken: false },
    trimmedSaved: { body: "  new \n", changed: undefined, taken: true },
  });
});

const EDIT_NAME = JSON.stringify(["comment-edit", "comment-1"]);
const FORMER_EDIT_NAME = JSON.stringify(["threads-comment-edit", "comment-1"]);

function keptEdit(body: string): AwayDraft {
  return {
    anchor: undefined,
    base: "B",
    draft: { body, replacement: "" },
    owner: request.owner,
    replyTo: null,
    statement: undefined,
  };
}

function openedEdit(unsent: UnsentDrafts) {
  const { away, body } = mountDraft({
    anchor: undefined,
    composerName: EDIT_NAME,
    edit: { body: "B", id: "comment-1" },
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
  unsent.forgetAway(EDIT_NAME, { anchor: undefined, replyTo: null });
  return { away, body };
}

test("an edit's draft that an older outline kept under its former name opens once the draft under the present name is gone", () => {
  const unsent = unsentDraftsOf(new QueryClient());
  unsent.keepAway(FORMER_EDIT_NAME, keptEdit("Outline words"));
  unsent.keepAway(EDIT_NAME, keptEdit("Card words"));
  expect([openedEdit(unsent), openedEdit(unsent), openedEdit(unsent)]).toEqual([
    { away: true, body: "Card words" },
    { away: true, body: "Outline words" },
    { away: false, body: "B" },
  ]);
});

test("the draft an older outline kept of an edit goes at sign-out, and another person does not read it", () => {
  const tab = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: keptTab().storage });
  try {
    const read = (login: string) => {
      const unsent = unsentDraftsOf(new QueryClient());
      unsent.signedIn(login);
      return unsent.readAway(EDIT_NAME, null)?.draft.body;
    };
    const alice = unsentDraftsOf(new QueryClient());
    alice.signedIn("alice");
    alice.keepAway(FORMER_EDIT_NAME, keptEdit("Outline words"));
    const before = { alice: read("alice"), bob: read("bob") };
    alice.signedOut("alice");
    expect({ ...before, afterSignOut: read("alice") }).toEqual({
      afterSignOut: undefined,
      alice: "Outline words",
      bob: undefined,
    });
  } finally {
    if (tab === undefined) Reflect.deleteProperty(window, "sessionStorage");
    else Object.defineProperty(window, "sessionStorage", tab);
  }
});
