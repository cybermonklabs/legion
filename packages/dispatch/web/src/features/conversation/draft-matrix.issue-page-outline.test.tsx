import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn } from "bun:test";
import type { MutationKey, QueryClient } from "@tanstack/react-query";
import { act, cleanup, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import {
  BODY,
  endAsAReload,
  expectedBack,
  HELD,
  type Held,
  newQueryClient,
  REFUSAL,
  STOPPED_NOTES,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { nextFrame } from "../../__tests__/frames";
import { installRefusingCloses } from "../../__tests__/refusing-closes-storage";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import {
  ALICE,
  answerBoxReads,
  askRecord,
  BOB,
  type BoxReads,
  commentRecord,
  composerBox,
  drawBoxPage,
  KEPT_FOR_ISSUE,
  KEPT_FOR_STATEMENT,
  KEY,
  keptLines,
  keptReplyLine,
  outlineRewritten,
  outlineWithout,
  type Place,
  READER,
  rowOf,
  STATEMENT_QUOTE,
  STATEMENT_REWRITTEN,
  STOPPED_IN_BOX,
  writeField,
} from "../issue-page/composer-fixture";
import type { TreeNode } from "../issue-page/issue-tree";
import type { OutlineWriter } from "../issue-page/outline-writer";
import { COMPOSER_ANSWER_WORDS, CONTROL_LABELS } from "../issue-page/page-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { EARLIER_TRY_KEPT_TEXT } from "../writes/write-words";
import type { ReplyTarget } from "./composer-model";
import { composerNameOf } from "./composer-names";
import { heldSends } from "./held-sends";
import { type SentRequest, saveCommentEdit } from "./send-request";
import { unsentDraftsOf } from "./unsent-drafts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const HOST = "box";
const EDITING = "box editing a comment";

const SEND_KEY: MutationKey = ["issue-composer", KEY];
const EDIT_KEY: MutationKey = [...SEND_KEY, "edit", "comment-2"];

const OWN_WORDS = "My own words";
const OTHER_OWN_WORDS = "Another word of mine";

const STATEMENT_ROW = "spec#b-r1";

const { elsewhere } = COMPOSER_ANSWER_WORDS;
const WRITTEN_FOR_ISSUE = `${elsewhere.address.before}${COMPOSER_ANSWER_WORDS.address.prepositions[0]} ${KEY}${elsewhere.address.after}`;
const WRITTEN_AS_REPLY = elsewhere.reply;

const { moved } = COMPOSER_ANSWER_WORDS.stopped;
const MOVED_REPLY_NOTE = `${moved.comment.before}${COMPOSER_ANSWER_WORDS.address.reply}${moved.comment.after}`;

const REFUSED_NOTE = COMPOSER_ANSWER_WORDS.refused.other;

function noteIn(place: HTMLElement): Held | "none" {
  const shown = within(place);
  if (shown.queryByText(REFUSED_NOTE) !== null) return "refused";
  return [STOPPED_IN_BOX, STOPPED_NOTES.edit].some((note) => shown.queryByText(note) !== null)
    ? "stopped"
    : "none";
}

const KEPT_FOR_BOB = keptReplyLine("bob");

const BOBS_REPLY: ReplyTarget = {
  actor: BOB,
  excerpt: "Earlier words",
  id: "comment-1",
  parentKind: "comment",
};

const STOPPED_ON_ISSUE = { key: SEND_KEY, request: sentRequest(BODY, null) };
const STOPPED_REPLY = { key: SEND_KEY, request: sentRequest(BODY, BOBS_REPLY) };
const STOPPED_ON_STATEMENT = {
  key: SEND_KEY,
  request: sentRequest(BODY, null, {
    statement: { artifact: "spec", quote: STATEMENT_QUOTE, row: STATEMENT_ROW },
  }),
};
const STOPPED_EDIT = {
  key: EDIT_KEY,
  request: sentRequest(BODY, null, {
    edit: {
      base: OWN_WORDS,
      blocks: undefined,
      id: "comment-2",
      ifMatch: '"0"',
      save: saveCommentEdit,
    },
  }),
};

const BOX_READS: BoxReads = {
  asks: [
    askRecord("ask-1"),
    askRecord("ask-2", {
      answer: { at: "2026-11-06T00:00:00Z", selected: ["No"], text: "Old reason", user: READER },
      state: "answered",
    }),
  ],
  comments: [
    commentRecord("comment-1", BOB, "Earlier words"),
    commentRecord("comment-2", ALICE, OWN_WORDS),
    commentRecord("comment-4", ALICE, OTHER_OWN_WORDS),
  ],
};

interface Box {
  readonly client: () => QueryClient;
  readonly comeBack: () => void;
  readonly reload: () => void;
  readonly leave: () => void;
  readonly press: (nodeId: string, key: string) => Promise<void>;
  readonly redraw: (at: Place) => void;
  readonly redrawOutline: (drawn: TreeNode) => void;
  readonly user: UserEvent;
  readonly writer: () => OutlineWriter;
}

const restores: (() => void)[] = [];

let createComment: Mock<typeof api.createComment>;
let editComment: Mock<typeof api.saveCommentBody>;

beforeEach(() => {
  const reads = answerBoxReads(BOX_READS);
  createComment = spyOn(api, "createComment").mockRejectedValue(REFUSAL);
  editComment = spyOn(api, "saveCommentBody").mockRejectedValue(REFUSAL);
  restores.push(() => {
    reads.restore();
    createComment.mockRestore();
    editComment.mockRestore();
  });
});

afterEach(() => {
  cleanup();
  for (const restore of restores.splice(0)) restore();
});

async function openBox(
  stopped?: { readonly key: MutationKey; readonly request: SentRequest },
  keptOnIssue?: string
): Promise<Box> {
  const user = userEvent.setup();
  let client = signedInAsReader(newQueryClient());
  if (stopped !== undefined) {
    const write = stopped.request.edit === undefined ? createComment : editComment;
    await stopSend(client, stopped.key, stopped.request, [write]);
    write.mockRejectedValue(REFUSAL);
  }
  if (keptOnIssue !== undefined) {
    unsentDraftsOf(client).keepAway(composerNameOf(SEND_KEY), {
      draft: { body: keptOnIssue, replacement: "" },
      owner: { issueKey: KEY, kind: "issue" },
      replyTo: null,
    });
  }
  let page = drawBoxPage(client, BOX_READS);
  return {
    client: () => client,
    comeBack: () => {
      page = drawBoxPage(client, BOX_READS);
    },
    leave: () => page.view.unmount(),
    press: async (nodeId, key) => {
      await page.press(user, nodeId, key);
      await writerFocused();
    },
    redraw: (at) => page.redraw(at),
    redrawOutline: (drawn) => page.redrawOutline(drawn),
    reload: () => {
      endAsAReload(() => page.view.unmount());
      client = signedInAsReader(newQueryClient());
      page = drawBoxPage(client, BOX_READS);
    },
    user,
    writer: () => page.writer(),
  };
}

async function writerFocused(): Promise<void> {
  await act(() => nextFrame());
}

function editField(): HTMLTextAreaElement {
  return within(composerBox()).getByRole<HTMLTextAreaElement>("textbox", {
    name: CONTROL_LABELS.composer_edit,
  });
}

function aimedAt(box: Box): string | null {
  const writer = box.writer();
  return writer.reply?.id ?? writer.statement?.row ?? null;
}

function retryOffered(): boolean {
  return within(composerBox()).queryByRole("button", { name: CONTROL_LABELS.retry }) !== null;
}

function writeHeld(): { note: Held | "none"; text: string } {
  return { note: noteIn(composerBox()), text: writeField().value };
}

function editHeld(): { note: Held | "none"; text: string } {
  return { note: noteIn(composerBox()), text: editField().value };
}

async function write(box: Box, field: () => HTMLTextAreaElement, held: Held): Promise<void> {
  await box.user.click(field());
  await box.user.keyboard("{Control>}a{/Control}");
  await box.user.paste(BODY);
  if (held === "refused") {
    await box.user.keyboard("{Enter}");
    await within(composerBox()).findByText(REFUSED_NOTE);
  }
}

async function holdOnIssue(box: Box, held: Held): Promise<void> {
  if (held === "stopped") {
    await waitFor(() => expect(noteIn(composerBox())).toBe("stopped"));
    return;
  }
  await write(box, writeField, held);
}

async function holdAimedAt(box: Box, nodeId: string, held: Held): Promise<void> {
  if (held === "stopped") {
    await waitFor(() => expect(noteIn(composerBox())).toBe("stopped"));
    expect(aimedAt(box)).toBe(nodeId);
    return;
  }
  await box.press(nodeId, "r");
  await waitFor(() => expect(writeField()).toHaveFocus());
  await write(box, writeField, held);
}

async function openEdit(box: Box, id = "comment-2", words = OWN_WORDS): Promise<void> {
  await act(async () => box.writer().edit(id, words));
  await writerFocused();
  await waitFor(() => expect(box.writer().editing?.id).toBe(id));
  editField();
}

async function holdInEdit(box: Box, held: Held): Promise<void> {
  await openEdit(box);
  if (held === "stopped") {
    await waitFor(() => expect(noteIn(composerBox())).toBe("stopped"));
    return;
  }
  await write(box, editField, held);
}

const seeded = (
  held: Held,
  stopped: { readonly key: MutationKey; readonly request: SentRequest }
): typeof stopped | undefined => (held === "stopped" ? stopped : undefined);

for (const held of HELD) {
  test(`${HOST} · Reply on another row, then back · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_REPLY));
    await holdAimedAt(box, "comment-1", held);
    await box.press("ask-2", "r");
    await waitFor(() => expect(writeField()).toHaveFocus());
    const away = { aimed: aimedAt(box), kept: keptLines(), ...writeHeld() };
    await box.press("comment-1", "r");
    await waitFor(() => expect(aimedAt(box)).toBe("comment-1"));
    expect({ away, back: writeHeld() }).toEqual({
      away:
        held === "typed"
          ? { aimed: "ask-2", kept: [KEPT_FOR_BOB], note: "none", text: "" }
          : { aimed: "comment-1", kept: [], ...expectedBack(held) },
      back: expectedBack(held),
    });
  });
}

for (const held of ["refused", "stopped"] as const) {
  test(`${HOST} · host moves it over a refusal (elsewhere), then back · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_ON_ISSUE));
    await holdOnIssue(box, held);
    await box.press("comment-1", "r");
    await waitFor(() => expect(aimedAt(box)).toBe("comment-1"));
    const send = within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });
    expect(send).toHaveAccessibleDescription(WRITTEN_FOR_ISSUE);
    const away = {
      refused: send.getAttribute("aria-disabled") === "true",
      retry: retryOffered(),
      text: writeField().value,
    };
    await act(async () => box.writer().writeOnIssue());
    await writerFocused();
    await waitFor(() => expect(aimedAt(box)).toBeNull());
    expect({ away, back: { ...writeHeld(), retry: retryOffered() } }).toEqual({
      away: { refused: true, retry: false, text: BODY },
      back: { ...expectedBack(held), retry: true },
    });
  });
}

for (const held of HELD) {
  test(`${HOST} · a comment on a statement, Reply on another row, then back · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_ON_STATEMENT));
    await holdAimedAt(box, STATEMENT_ROW, held);
    await box.press("comment-1", "r");
    await waitFor(() => expect(writeField()).toHaveFocus());
    const away = { aimed: aimedAt(box), kept: keptLines(), ...writeHeld() };
    await box.press(STATEMENT_ROW, "r");
    await waitFor(() => expect(aimedAt(box)).toBe(STATEMENT_ROW));
    expect({ away, back: { ...writeHeld(), retry: retryOffered() } }).toEqual({
      away:
        held === "typed"
          ? { aimed: "comment-1", kept: [KEPT_FOR_STATEMENT], note: "none", text: "" }
          : { aimed: STATEMENT_ROW, kept: [], ...expectedBack(held) },
      back: { ...expectedBack(held), retry: held !== "typed" },
    });
  });
}

test(`${HOST} · a reply kept for a row, then a read drops that row · typed`, async () => {
  const box = await openBox();
  await holdAimedAt(box, "comment-1", "typed");
  await act(async () => box.writer().writeOnIssue());
  await writerFocused();
  await waitFor(() => expect(aimedAt(box)).toBeNull());
  const away = { kept: keptLines(), ...writeHeld() };
  box.redrawOutline(outlineWithout("comment-1"));
  const take = await within(composerBox()).findByRole("button", { name: "Use it here" });
  await box.user.click(take);
  await waitFor(() => expect(writeField().value).toBe(BODY));
  expect({ away, back: { kept: keptLines(), ...writeHeld() } }).toEqual({
    away: { kept: [KEPT_FOR_BOB], note: "none", text: "" },
    back: { kept: [], ...expectedBack("typed") },
  });
});

test(`${HOST} · a statement's comment kept, then a new version rewrites it · typed`, async () => {
  const box = await openBox();
  await holdAimedAt(box, STATEMENT_ROW, "typed");
  await act(async () => box.writer().writeOnIssue());
  await writerFocused();
  await waitFor(() => expect(aimedAt(box)).toBeNull());
  const away = { kept: keptLines(), ...writeHeld() };
  box.redrawOutline(outlineRewritten(STATEMENT_REWRITTEN));
  const take = await within(composerBox()).findByRole("button", { name: "Use it here" });
  await box.user.click(take);
  await waitFor(() => expect(writeField().value).toBe(BODY));
  expect({ away, back: { kept: keptLines(), ...writeHeld() } }).toEqual({
    away: { kept: [KEPT_FOR_STATEMENT], note: "none", text: "" },
    back: { kept: [], ...expectedBack("typed") },
  });
});

const OWN_ENDS = [
  { end: "control", name: "Write on the issue instead" },
  { end: "Escape", name: "Escape over a reply" },
] as const;

async function endTarget(box: Box, end: "control" | "Escape"): Promise<void> {
  if (end === "Escape") {
    await box.user.click(writeField());
    await box.user.keyboard("{Escape}");
  } else {
    await box.user.click(
      within(composerBox()).getByRole("button", { name: CONTROL_LABELS.write_on_issue })
    );
  }
  await writerFocused();
  await waitFor(() => expect(aimedAt(box)).toBeNull());
}

function noteOf(): Held | "moved" | "none" {
  return within(composerBox()).queryByText(MOVED_REPLY_NOTE) === null
    ? noteIn(composerBox())
    : "moved";
}

for (const { end, name } of OWN_ENDS) {
  for (const held of HELD) {
    test(`${HOST} · ${name} · ${held}`, async () => {
      const box = await openBox(seeded(held, STOPPED_REPLY));
      await holdAimedAt(box, "comment-1", held);
      await endTarget(box, end);
      expect({
        kept: keptLines(),
        note: noteOf(),
        retry: retryOffered(),
        text: writeField().value,
      }).toEqual({
        kept: [],
        note: held === "stopped" ? "moved" : held === "typed" ? "none" : held,
        retry: held !== "typed",
        text: BODY,
      });
      if (held !== "stopped") return;
      const tried = createComment.mock.calls.length;
      await box.user.click(
        within(composerBox()).getByRole("button", { name: CONTROL_LABELS.retry })
      );
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(tried + 1));
      const keys = createComment.mock.calls.map(([, , bounds]) => bounds?.key);
      expect({ before: [...new Set(keys.slice(0, tried))], retry: keys[tried] }).toEqual({
        before: [STOPPED_REPLY.request.sendKey],
        retry: expect.not.stringMatching(`^${STOPPED_REPLY.request.sendKey}$`),
      });
      expect(createComment.mock.calls[tried]?.[1]).toEqual({ body: BODY });
    });
  }
}

const ISSUE_WORDS = "A comment kept for the issue";

for (const held of HELD) {
  test(`${HOST} · Write on the issue instead, the issue keeping a comment of its own · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_REPLY), ISSUE_WORDS);
    await holdAimedAt(box, "comment-1", held);
    expect(keptLines()).toEqual([KEPT_FOR_ISSUE]);
    await endTarget(box, "control");
    const send = within(composerBox()).getByRole("button", { name: CONTROL_LABELS.send });
    const away = {
      kept: keptLines(),
      note: noteOf(),
      reply: heldSends(box.client()).get(SEND_KEY)?.request.replyTo?.id ?? null,
      retry: retryOffered(),
      said: within(composerBox())
        .queryAllByText(WRITTEN_AS_REPLY)
        .some((line) => line.closest(".sr-only") === null),
      sendRefused: send.getAttribute("aria-disabled") === "true",
      text: writeField().value,
    };
    await box.press("comment-1", "r");
    await waitFor(() => expect(aimedAt(box)).toBe("comment-1"));
    await waitFor(() => expect(writeField().value).toBe(BODY));
    expect({
      away,
      back: { kept: keptLines(), note: noteOf(), retry: retryOffered(), text: writeField().value },
    }).toEqual({
      away:
        held === "typed"
          ? {
              kept: [KEPT_FOR_BOB],
              note: "none",
              reply: null,
              retry: false,
              said: false,
              sendRefused: false,
              text: ISSUE_WORDS,
            }
          : {
              kept: [],
              note: held,
              reply: "comment-1",
              retry: false,
              said: true,
              sendRefused: true,
              text: ISSUE_WORDS,
            },
      back: {
        kept: [KEPT_FOR_ISSUE],
        note: held === "typed" ? "none" : held,
        retry: held !== "typed",
        text: BODY,
      },
    });
  });
}

for (const held of HELD) {
  test(`${HOST} · an edit opened, then ended · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_ON_ISSUE));
    await holdOnIssue(box, held);
    await act(async () => rowOf("comment-2").focus());
    await openEdit(box);
    await waitFor(() => expect(editField()).toHaveFocus());
    const away = writeField().closest("[hidden]") !== null;
    await box.user.keyboard("{Escape}");
    await waitFor(() => expect(box.writer().editing).toBeUndefined());
    expect({ away, back: writeHeld() }).toEqual({ away: true, back: expectedBack(held) });
  });
}

const AWAY_PLACES = [
  { name: "a view, then back", place: { viewOn: true } },
  { name: "a document opened, then back", place: { documentOpen: true } },
] as const;

for (const { name, place } of AWAY_PLACES) {
  for (const held of HELD) {
    test(`${HOST} · ${name} · ${held}`, async () => {
      const box = await openBox(seeded(held, STOPPED_ON_ISSUE));
      await holdOnIssue(box, held);
      box.redraw(place);
      const away = composerBox().hasAttribute("hidden");
      box.redraw({});
      expect({ away, back: writeHeld() }).toEqual({
        away: held === "typed",
        back: expectedBack(held),
      });
    });
  }
}

for (const held of HELD) {
  test(`${HOST} · the issue closed, then open again · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_ON_ISSUE));
    await holdOnIssue(box, held);
    box.redraw({ closed: true });
    const away = writeHeld();
    box.redraw({});
    expect({ away, back: writeHeld() }).toEqual({
      away: expectedBack(held),
      back: expectedBack(held),
    });
  });
}

for (const held of HELD) {
  test(`${HOST} · Question, then Comment again · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_ON_ISSUE));
    await holdOnIssue(box, held);
    for (const kind of ["ask", "comment"] as const) {
      const chip = composerBox().querySelector<HTMLElement>(`[data-composer-kind="${kind}"]`);
      if (chip === null) throw new Error(`the box drew no ${kind} chip`);
      await box.user.click(chip);
      await waitFor(() => expect(box.writer().kind).toBe(kind));
    }
    expect(writeHeld()).toEqual(expectedBack(held));
  });
}

for (const held of HELD) {
  test(`${HOST} · issue left, then back · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_ON_ISSUE));
    await holdOnIssue(box, held);
    box.leave();
    box.comeBack();
    await waitFor(() => expect(writeHeld()).toEqual(expectedBack(held)));
  });
}

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_ON_ISSUE));
    await holdOnIssue(box, held);
    box.reload();
    await waitFor(() => expect(writeHeld()).toEqual(expectedBack(held)));
  });
}

for (const held of HELD) {
  test(`${EDITING} · a Reply on another row, then Edit again · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_EDIT));
    await holdInEdit(box, held);
    await box.press("comment-1", "r");
    await waitFor(() => expect(box.writer().editing).toBeUndefined());
    await openEdit(box);
    await waitFor(() => expect(editHeld()).toEqual(expectedBack(held)));
  });
}

for (const held of HELD) {
  test(`${EDITING} · Escape, then Edit again · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_EDIT));
    await holdInEdit(box, held);
    await box.user.click(editField());
    await box.user.keyboard("{Escape}");
    await waitFor(() => expect(box.writer().editing).toBeUndefined());
    await openEdit(box);
    await waitFor(() => expect(editHeld()).toEqual(expectedBack(held)));
  });
}

for (const held of HELD) {
  test(`${EDITING} · Edit on another comment, then back · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_EDIT));
    await holdInEdit(box, held);
    await openEdit(box, "comment-4", OTHER_OWN_WORDS);
    const away = editHeld();
    await openEdit(box);
    await waitFor(() => expect(editHeld()).toEqual(expectedBack(held)));
    expect(away).toEqual({ note: "none", text: OTHER_OWN_WORDS });
  });
}

for (const held of HELD) {
  test(`${EDITING} · issue left, then Edit again · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_EDIT));
    await holdInEdit(box, held);
    box.leave();
    box.comeBack();
    await waitFor(() => expect(box.writer().editing).toBeUndefined());
    await openEdit(box);
    await waitFor(() => expect(editHeld()).toEqual(expectedBack(held)));
  });
}

for (const held of HELD) {
  test(`${EDITING} · the page reloaded, then Edit again · ${held}`, async () => {
    const box = await openBox(seeded(held, STOPPED_EDIT));
    await holdInEdit(box, held);
    box.reload();
    await openEdit(box);
    await waitFor(() => expect(editHeld()).toEqual(expectedBack(held)));
  });
}

test(`${HOST} · a new Send that cannot retire the refused one says the earlier try is kept, and keeps the new words`, async () => {
  const box = await openBox();
  await holdOnIssue(box, "refused");
  await box.user.click(writeField());
  await box.user.keyboard("{Control>}a{/Control}");
  await box.user.paste(OTHER_OWN_WORDS);
  restores.push(installRefusingCloses());
  await box.user.click(within(composerBox()).getByRole("button", { name: CONTROL_LABELS.retry }));
  await within(composerBox()).findByText(EARLIER_TRY_KEPT_TEXT);
  expect(writeField().value).toBe(OTHER_OWN_WORDS);
  expect(createComment).toHaveBeenCalledTimes(1);
});
