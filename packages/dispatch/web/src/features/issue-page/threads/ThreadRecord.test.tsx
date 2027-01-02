import { afterEach, beforeAll, describe, expect, jest, spyOn, test } from "bun:test";
import type {
  Comment,
  CommentThreadPage,
  CommentWithTrees,
  Message,
  MessageThreadPage,
} from "@legion/contracts";
import { QueryObserver } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event has no form for a key pressed during an IME composition or, as Safari sends it, just after one.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { movedMessage } from "../../../__tests__/comment-fixture";
import { COMPOSITION_MARKS } from "../../../__tests__/composition-marks";
import { correction, EDITED_AT, expectReadKept } from "../../../__tests__/correction-feed";
import {
  BODY,
  endAsAReload,
  newQueryClient,
  REFUSAL,
  signedInAsReader,
} from "../../../__tests__/draft-matrix-fixture";
import { jump, realClock } from "../../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { heldNotDisabled } from "../../../__tests__/held-press";
import { pressAsInputMethod } from "../../../__tests__/input-method-keys";
import {
  dwellOn,
  type IntersectionControl,
  installIntersectionObserver,
} from "../../../__tests__/intersection-observer";
import { keptTab } from "../../../__tests__/kept-sends-harness";
import { keyedAttempt } from "../../../__tests__/keyed-attempt";
import { answerRequests } from "../../../__tests__/network";
import { statesOf } from "../../../__tests__/registry-states";
import {
  issueCollaborators,
  plannerAgent,
  searchResponse,
} from "../../../__tests__/search-fixture";
import {
  answerCommentBodies,
  answerIssueComments,
  answerThreadReads,
} from "../../../__tests__/send-answers";
import { sentRequest, stopSend } from "../../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../../__tests__/user";
import { api } from "../../../api/client";
import { DispatchQueryClient } from "../../../api/query-client";
import { compareTimestamps } from "../../../lib/timestamps";
import { pageMutedText } from "../../../theme/shell-classes";
import { ASK_DECLINE_WORDS } from "../../ask-body/ask-body-words";
import { CHANGED_EDIT_LEAD } from "../../conversation/composer-words";
import {
  GATE_REFUSAL,
  MARLIN,
  MARLIN_MENTION,
  MARLIN_TARGET,
  mentionAttempt,
  refusedMention,
} from "../../conversation/mention-attempt-fixture";
import { saveCommentEdit } from "../../conversation/send-request";
import { unsentDraftsOf } from "../../conversation/unsent-drafts";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { settleRefPickerSearch } from "../../refs/ref-picker-fixture";
import { emulateChromiumFocusFixup } from "../chromium-focus-fixup";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { publishedNames } from "../projection-fixture";
import { issueCommentsQuery } from "../useIssueTree";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messageCreatedBody from "./fixtures/message-created.json";
import messagesInBody from "./fixtures/messages-in.json";
import { commentThreadsQuery } from "./thread-reads";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

const COMMENTS = (commentsInBody as unknown as CommentThreadPage).threads ?? [];
const MESSAGES = (messagesInBody as unknown as MessageThreadPage).threads ?? [];

function commentThread(words: string) {
  const found = COMMENTS.find((row) => row.comment.body.startsWith(words));
  if (found === undefined) throw new Error(`No comment page of the fixtures holds "${words}".`);
  return found;
}

const REMARK = commentThread("The list should name the daemon");
const TEXT = commentThread("Is a tie broken by the id?");
const SETTLED = asksThreadBody.threads.find((row) => row.question.startsWith("Does the list keep"));
const OPEN_ASK = asksThreadBody.threads.find((row) =>
  row.question.startsWith("Should Waiting on me")
);
const FIRST_MESSAGE = MESSAGES.find((row) => row.message.body.startsWith("Can the list show"));

const CREATED_REPLY: CommentWithTrees = movedMessage(messageCreatedBody as unknown as Message);

function newestOf(thread: (typeof COMMENTS)[number]): string {
  return [thread.comment, ...(thread.replies ?? [])]
    .map((post) => post.created_at)
    .reduce((newest, at) => (compareTimestamps(at, newest) > 0 ? at : newest));
}

const opened = () => document.querySelector("[data-thread-record]");
const entry = (id: string) =>
  document.querySelector<HTMLElement>(`[data-thread-entry="${id}"]`) ?? undefined;
const box = (which: string) =>
  document.querySelector<HTMLElement>(`[data-thread-box="${which}"]`) ?? undefined;
const replyField = (which: string) =>
  within(box(which) ?? document.body).getByRole<HTMLTextAreaElement>("textbox", {
    name: CONTROL_LABELS.reply,
  });

async function watchedFoot(control: IntersectionControl): Promise<Element> {
  return waitFor(() => {
    const foot = opened()?.querySelector("[data-thread-read]");
    expect(foot, "the opened record draws no read mark's foot").toBeTruthy();
    expect(control.observed()).toContain(foot as Element);
    return foot as Element;
  });
}

function restoreClock(): void {
  try {
    realClock();
  } catch {
    jest.useRealTimers();
  }
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  jest.useRealTimers();
});

describe("the read mark (R9)", () => {
  test("a record whose newest entry stood on screen under a second sends no mark, and once it stood a second one, with the thread's id and the newest entry's time", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    answerThreads();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      const foot = await watchedFoot(control);
      jest.useFakeTimers();
      act(() => control.show(foot));
      act(() => {
        jest.advanceTimersByTime(999);
      });
      expect(mark).not.toHaveBeenCalled();
      await jump(1);
      expect(mark.mock.calls).toEqual([
        [REMARK.comment.id, { read_through: newestOf(REMARK) }, keyedAttempt],
      ]);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("a row drawn and not opened sends no mark", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    answerThreads();
    const drawn = drawThreads(threadsAt());
    try {
      await waitFor(() => expect(document.querySelectorAll("[data-thread-row]").length).toBe(20));
      jest.useFakeTimers();
      for (const element of document.querySelectorAll("[data-thread-row]")) {
        act(() => control.show(element));
      }
      await jump(2_000);
      expect(mark).not.toHaveBeenCalled();
      expect(control.observed().length, "a row drawn is watched for a read mark").toBe(0);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("a second record opened sends its own mark and reads the reader's unread threads no second time", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    const sent = answerThreads();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      const first = await watchedFoot(control);
      expect(sent.limited, "opening a record read the unread threads other than once").toBe(1);
      jest.useFakeTimers();
      await dwellOn(control, first);
      realClock();
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const read = sent.limited;
      drawn.go(threadsAt(TEXT.comment.id));
      const second = await waitFor(() => {
        expect(opened()).toHaveAttribute("data-thread-record", TEXT.comment.id);
        return watchedFoot(control);
      });
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      expect(sent.limited, "opening the second record read the unread threads again").toBe(read);
      jest.useFakeTimers();
      await dwellOn(control, second);
      expect(mark.mock.calls.map((call) => call.slice(0, 2))).toEqual([
        [REMARK.comment.id, { read_through: newestOf(REMARK) }],
        [TEXT.comment.id, { read_through: newestOf(TEXT) }],
      ]);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("a record of a thread outside the reader's unread set sends no mark", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    const sent = answerThreads();
    const drawn = drawThreads(threadsAt(SETTLED?.id));
    try {
      await waitFor(() => expect(opened()).toHaveAttribute("data-thread-record", SETTLED?.id));
      await waitFor(() => expect(sent.limited).toBe(1));
      const foot = opened()?.querySelector("[data-thread-read]");
      expect(foot).toBeTruthy();
      expect(control.observed()).not.toContain(foot as Element);
      jest.useFakeTimers();
      await dwellOn(control, foot as Element);
      expect(mark).not.toHaveBeenCalled();
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });

  test("a new entry while the record is open sends a mark through its time once it dwells", async () => {
    const window = stubWindow(1440);
    const control = installIntersectionObserver();
    const mark = answerThreadReads().mockResolvedValue(undefined);
    answerThreads();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    const later = "2026-11-26T12:00:00Z";
    try {
      const first = await watchedFoot(control);
      jest.useFakeTimers();
      await dwellOn(control, first);
      realClock();
      const reply = {
        ...(REMARK.replies?.[0] ?? REMARK.comment),
        created_at: later,
        id: "new-reply",
      };
      act(() => {
        drawn.client.setQueryData(commentThreadsQuery(KEY, "in").queryKey, (data) =>
          data === undefined
            ? data
            : {
                ...data,
                pages: data.pages.map((page) => ({
                  ...page,
                  threads: (page.threads ?? []).map((row) =>
                    row.comment.id === REMARK.comment.id
                      ? {
                          ...row,
                          last_activity_at: later,
                          replies: [...(row.replies ?? []), reply],
                        }
                      : row
                  ),
                })),
              }
        );
      });
      await waitFor(() => expect(entry("new-reply")).toBeDefined());
      const foot = await watchedFoot(control);
      expect(entry("new-reply")?.contains(foot), "the mark does not watch the new entry").toBe(
        true
      );
      jest.useFakeTimers();
      await dwellOn(control, foot);
      expect(mark.mock.calls.map((call) => call.slice(0, 2))).toEqual([
        [REMARK.comment.id, { read_through: newestOf(REMARK) }],
        [REMARK.comment.id, { read_through: later }],
      ]);
    } finally {
      restoreClock();
      drawn.done();
      mark.mockRestore();
      control.restore();
      window.restore();
    }
  });
});

const KEY_OF_REMARK = REMARK.comment.issue_key;

const CARD_WORDS = "Different words I wrote beside the document";
const OUTLINE_WORDS = "The words I wrote only in the outline";

function switchTabStorage(storage: Storage): void {
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: storage });
}

function afterAnOlderPageKept(bodies: Readonly<Record<string, string>>): Storage {
  const olderPage = keptTab().storage;
  const freshPage = keptTab().storage;
  switchTabStorage(olderPage);
  const drafts = unsentDraftsOf(signedInAsReader(newQueryClient()));
  for (const [name, body] of Object.entries(bodies)) {
    drafts.keepAway(JSON.stringify([name, REMARK.comment.id]), {
      base: REMARK.comment.body,
      draft: { body, replacement: "" },
      kind: "comment",
      owner: { issueKey: KEY, kind: "issue" },
      replyTo: null,
    });
  }
  for (let index = 0; index < olderPage.length; index += 1) {
    const name = olderPage.key(index) ?? "";
    if (name.startsWith("dispatch.draft:")) freshPage.setItem(name, olderPage.getItem(name) ?? "");
  }
  switchTabStorage(freshPage);
  return freshPage;
}

async function openTheRemarkEditor(user: ReturnType<typeof userEvent.setup>) {
  await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
  const post = entry(REMARK.comment.id) as HTMLElement;
  await user.click(within(post).getByRole("button", { name: CONTROL_LABELS.edit }));
  return within(post).findByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" });
}

describe("the boxes and the send (R9, R11)", () => {
  test("a reply control pressed while another reply box is open closes the first, whose draft comes back with it", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    const [planner] = REMARK.replies ?? [];
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      const replyOf = (id: string) =>
        within(entry(id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply });
      await user.click(replyOf(REMARK.comment.id));
      await user.click(replyField(REMARK.comment.id));
      await user.paste(BODY);
      await user.click(replyOf(planner?.id ?? ""));
      expect(box(REMARK.comment.id), "two reply boxes stand open").toBeUndefined();
      expect(replyField(planner?.id ?? "").value, "a box took another box's draft").toBe("");
      await user.click(replyOf(REMARK.comment.id));
      expect(replyField(REMARK.comment.id).value).toBe(BODY);
      expect(box(planner?.id ?? "")).toBeUndefined();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test.each([
    ["a comment's Reply and Edit", REMARK.comment.id, [CONTROL_LABELS.reply, CONTROL_LABELS.edit]],
    ["an answered ask's Reply", SETTLED?.id ?? "", [CONTROL_LABELS.reply]],
  ] as const)(
    "%s: the shared link button in the page's palette, in that order",
    async (_, id, all) => {
      const window = stubWindow(1440);
      answerThreads();
      const drawn = drawThreads(threadsAt(id));
      try {
        await waitFor(() => expect(entry(id)).toBeDefined());
        const controls = [
          ...(entry(id)?.querySelectorAll<HTMLElement>("[data-entry-reply], [data-entry-edit]") ??
            []),
        ];
        expect(
          controls.map((one) => ({
            palette: one.getAttribute("data-palette"),
            shared: one.hasAttribute("data-design-focus"),
            words: one.textContent,
          }))
        ).toEqual(all.map((words) => ({ palette: "page", shared: true, words })));
      } finally {
        drawn.done();
        window.restore();
      }
    }
  );

  test("a reply to a non-root comment names that comment in reply_to", async () => {
    const [parent] = REMARK.replies ?? [];
    if (parent === undefined) throw new Error("The captured remark holds no reply.");
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockResolvedValue({
      ...REMARK.comment,
      answers: parent.id,
      body: BODY,
      id: "nested-reply",
      reply_to: REMARK.comment.id,
    });
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(entry(parent.id)).toBeDefined());
      await user.click(
        within(entry(parent.id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply })
      );
      await user.click(replyField(parent.id));
      await user.paste(BODY);
      await user.click(
        within(box(parent.id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.send })
      );
      expect(create.mock.calls.map(([, input]) => input.reply_to)).toEqual([parent.id]);
    } finally {
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("a reply to a non-root post of a message thread names that post in reply_to", async () => {
    const parent = FIRST_MESSAGE?.replies?.find(
      (reply) => reply.in_reply_to !== FIRST_MESSAGE.message.id
    );
    if (FIRST_MESSAGE === undefined || parent === undefined) {
      throw new Error("The captured message holds no reply below its first.");
    }
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockResolvedValue({
      ...movedMessage(parent, FIRST_MESSAGE.message),
      answers: parent.id,
      body: BODY,
      id: "nested-message-reply",
    });
    const drawn = drawThreads(threadsAt(FIRST_MESSAGE.message.id));
    try {
      await waitFor(() => expect(entry(parent.id)).toBeDefined());
      await user.click(
        within(entry(parent.id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply })
      );
      await user.click(replyField(parent.id));
      await user.paste(BODY);
      await user.click(
        within(box(parent.id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.send })
      );
      expect(create.mock.calls.map(([, input]) => input.reply_to)).toEqual([parent.id]);
    } finally {
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("the reader leaves a reply box with Escape, and it goes", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      await user.click(replyField(REMARK.comment.id));
      await user.keyboard("{Escape}");
      expect(box(REMARK.comment.id), "the box stays once the reader left it").toBeUndefined();
      expect(box("foot"), "the box at the foot went with it").toBeDefined();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test.each([
    ["an entry's", "Cancel reply"],
    ["an entry's", "Escape in the field"],
    ["the settled ask's", "Cancel reply"],
    ["the settled ask's", "Escape in the field"],
  ] as const)(
    "%s reply box closed by %s from the keyboard hands the focus to the Reply that opened it",
    async (whose, close) => {
      const window = stubWindow(1440);
      answerThreads();
      const user = userEvent.setup();
      const id = whose === "an entry's" ? REMARK.comment.id : (SETTLED?.id ?? "");
      const drawn = drawThreads(threadsAt(id));
      try {
        await waitFor(() => expect(entry(id)).toBeDefined());
        const reply = within(entry(id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        });
        await user.click(reply);
        const field = replyField(id);
        await user.click(field);
        await user.paste(BODY);
        const control =
          close === "Escape in the field"
            ? field
            : within(box(id) as HTMLElement).getByRole("button", { name: close });
        act(() => control.focus());

        await user.keyboard(close === "Escape in the field" ? "{Escape}" : "{Enter}");
        await waitFor(() => expect(box(id)).toBeUndefined());
        await afterFrameAndTasks();
        expect({
          box: box(id) !== undefined,
          onBody: document.activeElement === document.body,
          onReply: document.activeElement === reply,
        }).toEqual({ box: false, onBody: false, onReply: true });
      } finally {
        drawn.done();
        window.restore();
      }
    }
  );

  test.each(["Escape, then the prompt's Discard", "Discard draft after a stopped save"] as const)(
    "the edit box closed by %s from the keyboard hands the focus to the entry's Edit drawn again",
    async (close) => {
      const window = stubWindow(1440);
      answerThreads();
      const user = userEvent.setup();
      const id = REMARK.comment.id;
      const client = signedInAsReader(newQueryClient());
      const saveCommentBody = spyOn(api, "saveCommentBody");
      const stopped = close === "Discard draft after a stopped save";
      if (stopped) {
        const edit = {
          base: REMARK.comment.body,
          blocks: undefined,
          id,
          ifMatch: '"0"',
          save: saveCommentEdit,
        };
        await stopSend(
          client,
          ["comment-edit", id],
          sentRequest(BODY, null, { edit, owner: { issueKey: KEY, kind: "issue" } }),
          [saveCommentBody]
        );
        saveCommentBody.mockRejectedValue(REFUSAL);
      }
      const drawn = drawThreads(threadsAt(id), { client });
      const editField = () =>
        within(entry(id) as HTMLElement).queryByRole<HTMLTextAreaElement>("textbox", {
          name: "Edit comment",
        });
      try {
        await waitFor(() => expect(entry(id)).toBeDefined());
        await user.click(
          within(entry(id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.edit })
        );
        const field = await waitFor(() => {
          const found = editField();
          if (found === null) throw new Error("the entry drew no edit box");
          return found;
        });
        let discard: HTMLElement;
        if (stopped) {
          discard = await within(entry(id) as HTMLElement).findByRole("button", {
            name: "Discard draft",
          });
        } else {
          await user.click(field);
          await user.paste(BODY);
          act(() => field.focus());
          await user.keyboard("{Escape}");
          const question = screen.getByText("Discard draft?").parentElement as HTMLElement;
          discard = within(question).getByRole("button", { name: "Discard" });
        }
        act(() => discard.focus());

        await user.keyboard("{Enter}");
        await waitFor(() => expect(editField()).toBeNull());
        await afterFrameAndTasks();
        expect({
          editor: field.isConnected,
          onBody: document.activeElement === document.body,
          onEdit:
            document.activeElement ===
            within(entry(id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.edit }),
        }).toEqual({ editor: false, onBody: false, onEdit: true });
      } finally {
        drawn.done();
        window.restore();
        saveCommentBody.mockRestore();
      }
    }
  );

  test.each([
    ["a stopped save that an older outline kept under its former name", ["threads-comment-edit"]],
    [
      "two stopped saves of one comment, the newer under the present name",
      ["threads-comment-edit", "comment-edit"],
    ],
    [
      "two stopped saves of one comment, the newer under the former name",
      ["comment-edit", "threads-comment-edit"],
    ],
  ] as const)(
    "after %s, Edit on a fresh page opens the newer words and offers Discard draft",
    async (_kept, names) => {
      const window = stubWindow(1440);
      answerThreads();
      const user = userEvent.setup();
      const id = REMARK.comment.id;
      const saveCommentBody = spyOn(api, "saveCommentBody");
      const edit = {
        base: REMARK.comment.body,
        blocks: undefined,
        id,
        ifMatch: '"0"',
        save: saveCommentEdit,
      };
      const words = ["The reader's older words", "The reader's newer words"].slice(-names.length);
      let drawn: ReturnType<typeof drawThreads> | undefined;
      try {
        const keptWrites = () =>
          Array.from(
            { length: sessionStorage.length },
            (_, index) => sessionStorage.key(index) ?? ""
          )
            .filter((name) => name.startsWith("dispatch.write:"))
            .map((name) => [name, sessionStorage.getItem(name) ?? ""] as const);
        const stopped: (readonly [string, string])[] = [];
        for (const [index, name] of names.entries()) {
          await stopSend(
            signedInAsReader(newQueryClient()),
            [name, id],
            sentRequest(words[index] ?? "", null, {
              edit,
              owner: { issueKey: KEY, kind: "issue" },
              sendKey: `stopped-send-${index}`,
            }),
            [saveCommentBody]
          );
          for (const write of keptWrites()) {
            stopped.push(write);
            sessionStorage.removeItem(write[0]);
          }
        }
        for (const [name, value] of stopped) sessionStorage.setItem(name, value);
        const stored = keptWrites()
          .map(([, value]) => JSON.parse(value))
          .sort((left, right) => left.pressedAt - right.pressedAt)
          .map((write) =>
            JSON.stringify(write.detail).includes('"threads-comment-edit"')
              ? "threads-comment-edit"
              : "comment-edit"
          );
        expect(stored, "the stopped saves in the tab's storage, oldest first").toEqual([...names]);
        endAsAReload(() => undefined);

        drawn = drawThreads(threadsAt(id), { client: signedInAsReader(newQueryClient()) });
        await waitFor(() => expect(entry(id)).toBeDefined());
        await user.click(
          within(entry(id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.edit })
        );
        const field = await within(entry(id) as HTMLElement).findByRole<HTMLTextAreaElement>(
          "textbox",
          { name: "Edit comment" }
        );
        expect(field.value).toBe(words.at(-1) ?? "");
        expect(
          await within(entry(id) as HTMLElement).findByRole("button", { name: "Discard draft" })
        ).toBeTruthy();
      } finally {
        drawn?.done();
        window.restore();
        saveCommentBody.mockRestore();
      }
    }
  );

  test("after an older outline kept its own draft of the comment, Edit on a fresh page opens it", async () => {
    const viewport = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const formerName = `dispatch.draft:away:${JSON.stringify(["threads-comment-edit", REMARK.comment.id])}`;
    const tabStorage = Object.getOwnPropertyDescriptor(window, "sessionStorage");
    let drawn: ReturnType<typeof drawThreads> | undefined;
    try {
      const freshPage = afterAnOlderPageKept({ "threads-comment-edit": OUTLINE_WORDS });
      drawn = drawThreads(threadsAt(REMARK.comment.id), {
        client: signedInAsReader(newQueryClient()),
      });
      expect((await openTheRemarkEditor(user)).value).toBe(OUTLINE_WORDS);
      expect(freshPage.getItem(formerName), "the draft under the former name").toBeNull();
    } finally {
      drawn?.done();
      if (tabStorage === undefined) Reflect.deleteProperty(window, "sessionStorage");
      else Object.defineProperty(window, "sessionStorage", tabStorage);
      viewport.restore();
    }
  });

  test.each([
    ["saved", "at once"],
    ["saved", "after a reload"],
    ["discarded", "at once"],
    ["discarded", "after a reload"],
  ] as const)(
    "the card's draft of a comment opens before the draft an older outline kept of it, and once it is %s the next Edit %s opens the outline's over its own base",
    async (ended, when) => {
      const viewport = stubWindow(1440);
      answerThreads();
      const user = userEvent.setup();
      const id = REMARK.comment.id;
      const comments = spyOn(api, "listCommentThreads").mockResolvedValue(
        commentsInBody as unknown as CommentThreadPage
      );
      const save = spyOn(api, "saveCommentBody").mockResolvedValue({
        blocks: [],
        body: CARD_WORDS,
        id,
        indexed: false,
      });
      let served = { body: REMARK.comment.body, etag: '"0"' };
      const read = spyOn(api, "getCommentBody").mockImplementation(async () => ({
        answer: { blocks: [], body: served.body, id, indexed: false },
        etag: served.etag,
      }));
      const tabStorage = Object.getOwnPropertyDescriptor(window, "sessionStorage");
      let drawn: ReturnType<typeof drawThreads> | undefined;
      try {
        afterAnOlderPageKept({ "comment-edit": CARD_WORDS, "threads-comment-edit": OUTLINE_WORDS });
        drawn = drawThreads(threadsAt(id), { client: signedInAsReader(newQueryClient()) });
        const field = await openTheRemarkEditor(user);
        expect(field.value).toBe(CARD_WORDS);
        if (ended === "saved") {
          comments.mockResolvedValue({
            ...commentsInBody,
            threads: COMMENTS.map((row) =>
              row.comment.id === id
                ? { ...row, comment: { ...row.comment, body: CARD_WORDS } }
                : row
            ),
          } satisfies CommentThreadPage);
          served = { body: CARD_WORDS, etag: '"1"' };
          await user.click(within(entry(id) as HTMLElement).getByRole("button", { name: "Save" }));
          await waitFor(() => expect(entry(id)).toHaveTextContent(CARD_WORDS));
        } else {
          act(() => field.focus());
          await user.keyboard("{Escape}");
          const question = screen.getByText("Discard draft?").parentElement as HTMLElement;
          await user.click(within(question).getByRole("button", { name: "Discard" }));
        }
        await waitFor(() =>
          expect(
            within(entry(id) as HTMLElement).queryByRole("textbox", { name: "Edit comment" })
          ).toBeNull()
        );
        if (when === "after a reload") {
          drawn.done();
          drawn = drawThreads(threadsAt(id), { client: signedInAsReader(newQueryClient()) });
        }

        const next = await openTheRemarkEditor(user);
        const post = entry(id) as HTMLElement;
        expect({
          conflict: post.textContent?.includes(CHANGED_EDIT_LEAD) === true,
          field: next.value,
          outlineWordsShown:
            next.value === OUTLINE_WORDS || within(post).queryByText(OUTLINE_WORDS) !== null,
          saves: save.mock.calls.length,
        }).toEqual(
          ended === "saved"
            ? { conflict: true, field: CARD_WORDS, outlineWordsShown: true, saves: 1 }
            : { conflict: false, field: OUTLINE_WORDS, outlineWordsShown: true, saves: 0 }
        );
      } finally {
        drawn?.done();
        if (tabStorage === undefined) Reflect.deleteProperty(window, "sessionStorage");
        else Object.defineProperty(window, "sessionStorage", tabStorage);
        viewport.restore();
        comments.mockRestore();
        read.mockRestore();
        save.mockRestore();
      }
    }
  );

  test("a stopped save opens before the draft an older outline kept of the comment, and once it is discarded the next Edit opens the draft", async () => {
    const viewport = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const id = REMARK.comment.id;
    const saveCommentBody = spyOn(api, "saveCommentBody");
    const tabStorage = Object.getOwnPropertyDescriptor(window, "sessionStorage");
    let drawn: ReturnType<typeof drawThreads> | undefined;
    try {
      await stopSend(
        signedInAsReader(newQueryClient()),
        ["comment-edit", id],
        sentRequest("The stopped save's words", null, {
          edit: {
            base: REMARK.comment.body,
            blocks: undefined,
            id,
            ifMatch: '"0"',
            save: saveCommentEdit,
          },
          owner: { issueKey: KEY, kind: "issue" },
          sendKey: "stopped-send-0",
        }),
        [saveCommentBody]
      );
      afterAnOlderPageKept({ "threads-comment-edit": OUTLINE_WORDS });

      drawn = drawThreads(threadsAt(id), { client: signedInAsReader(newQueryClient()) });
      expect((await openTheRemarkEditor(user)).value).toBe("The stopped save's words");
      await user.click(
        await within(entry(id) as HTMLElement).findByRole("button", { name: "Discard draft" })
      );
      await waitFor(() =>
        expect(
          within(entry(id) as HTMLElement).queryByRole("textbox", { name: "Edit comment" })
        ).toBeNull()
      );
      expect((await openTheRemarkEditor(user)).value).toBe(OUTLINE_WORDS);
    } finally {
      drawn?.done();
      if (tabStorage === undefined) Reflect.deleteProperty(window, "sessionStorage");
      else Object.defineProperty(window, "sessionStorage", tabStorage);
      viewport.restore();
      saveCommentBody.mockRestore();
    }
  });

  test("the edit box closed by Escape and Discard from the keyboard once its issue closed in another session hands the focus to the entry's Reply", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const id = REMARK.comment.id;
    const drawn = drawThreads(threadsAt(id), { client: signedInAsReader(newQueryClient()) });
    const control = (name: string) =>
      within(entry(id) as HTMLElement).queryByRole("button", { name });
    try {
      await waitFor(() => expect(entry(id)).toBeDefined());
      await user.click(control(CONTROL_LABELS.edit) as HTMLElement);
      const field = await within(entry(id) as HTMLElement).findByRole("textbox", {
        name: "Edit comment",
      });
      await user.click(field);
      await user.paste(BODY);
      drawn.closeIssue();
      act(() => field.focus());

      await user.keyboard("{Escape}");
      const question = screen.getByText("Discard draft?").parentElement as HTMLElement;
      const discard = within(question).getByRole("button", { name: "Discard" });
      act(() => discard.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(field.isConnected).toBe(false));
      await afterFrameAndTasks();
      expect({
        edit: control(CONTROL_LABELS.edit) !== null,
        onBody: document.activeElement === document.body,
        onReply: document.activeElement === control(CONTROL_LABELS.reply),
      }).toEqual({ edit: false, onBody: false, onReply: true });
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test.each(COMPOSITION_MARKS)(
    "an Escape that ends an IME composition in a message's reply box, marked by %s, leaves the box open with its words and the caret",
    async (_mark, composing) => {
      const window = stubWindow(1440);
      answerThreads();
      const user = userEvent.setup();
      const root = FIRST_MESSAGE?.message.id ?? "";
      const drawn = drawThreads(threadsAt(root));
      try {
        await waitFor(() => expect(entry(root)).toBeDefined());
        await user.click(
          within(entry(root) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.reply })
        );
        await user.type(replyField(root), "Under the root.");
        // user-event has no form for this: it cannot mark a key as an IME composition.
        fireEvent.keyDown(replyField(root), { ...composing, key: "Escape" });
        expect(box(root), "the composition's Escape closed the reply box").toBeDefined();
        expect(replyField(root), "the composition's Escape took the box's words").toHaveValue(
          "Under the root."
        );
        expect(
          replyField(root),
          "the composition's Escape took the caret out of the box"
        ).toHaveFocus();
      } finally {
        drawn.done();
        window.restore();
      }
    }
  );

  test("a reply into an agent thread names the root's one mention, holds the words while the send is out, and goes once it is sent", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<CommentWithTrees>();
    const create = spyOn(api, "createComment").mockReturnValue(answered.promise as never);
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(entry(root?.id ?? "")).toBeDefined());
      await user.click(
        within(entry(root?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      const field = replyField(root?.id ?? "");
      expect(field, "the reply control's box takes no caret").toHaveFocus();
      expect(field.value, "the box wrote the root's mention in front of the words").toBe("");
      await user.type(field, "Under the root.");
      await user.click(
        within(box(root?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.send,
        })
      );
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [
          KEY_OF_REMARK,
          {
            body: "Under the root.",
            delivery: root?.deliveries?.[0]?.delivery,
            mentions: [{ target: root?.target }],
            reply_to: root?.id,
          },
        ],
      ]);
      await waitFor(() => expect(heldNotDisabled(replyField(root?.id ?? ""), "Reply")).toBe(true));
      expect(
        within(box(root?.id ?? "") as HTMLElement).getByText(ANSWER_LINES.sending)
      ).toBeTruthy();
      expect(replyField(root?.id ?? "").value).toBe("Under the root.");
      await act(async () => answered.resolve(CREATED_REPLY));
      await waitFor(() => expect(box(root?.id ?? ""), "the box stays once sent").toBeUndefined());
    } finally {
      answered.resolve(CREATED_REPLY);
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("a reply into an agent thread whose words begin with /btw goes as BTW, the command out of the words", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockResolvedValue(CREATED_REPLY as never);
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      await user.type(replyField("foot"), "/btw At the foot.");
      await user.click(
        within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.send })
      );
      await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
      expect(create.mock.calls[0]?.[1]).toEqual({
        body: "At the foot.",
        delivery: "btw",
        mentions: [{ target: root?.target ?? "" }],
        reply_to: root?.id,
      });
    } finally {
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("a refused reply keeps its words and offers Retry, which sends them again", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const create = spyOn(api, "createComment").mockRejectedValue(REFUSAL);
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      await user.type(replyField("foot"), "At the foot.");
      await user.click(
        within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.send })
      );
      await within(box("foot") as HTMLElement).findByText(/Dispatch refused the message/);
      expect(replyField("foot").value, "the refusal took the reader's words").toBe("At the foot.");
      await user.click(
        within(box("foot") as HTMLElement).getByRole("button", { name: CONTROL_LABELS.retry })
      );
      await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
      expect(create.mock.calls[1]?.[1]).toEqual(create.mock.calls[0]?.[1]);
    } finally {
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("a carried message's comment reply offers agents on @ and keeps the words until a pick", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const users = spyOn(api, "listUsers").mockResolvedValue([]);
    const states = spyOn(api, "listAgentStates").mockImplementation(statesOf([plannerAgent()]));
    const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
      issueCollaborators({ issue_key: KEY })
    );
    const search = spyOn(api, "search").mockResolvedValue(searchResponse([]));
    const drawn = drawThreads(threadsAt(FIRST_MESSAGE?.message.id));
    const agents = spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]);
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      jest.useFakeTimers();
      const user = userOnFakeClock();
      await user.click(replyField("foot"));
      await user.paste("@plan");
      await settleRefPickerSearch();
      await screen.findByRole("option", { name: /^Planner\b/ });
      expect(replyField("foot").value).toBe("@plan");
    } finally {
      drawn.done();
      search.mockRestore();
      collaborators.mockRestore();
      states.mockRestore();
      agents.mockRestore();
      users.mockRestore();
      window.restore();
    }
  });

  test("an input method's Escape in the box at the foot leaves the caret there, and a plain Escape takes it out", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      const field = replyField("foot");
      await user.click(field);
      expect(
        pressAsInputMethod(field, "Escape", {
          beforePlain: () =>
            expect(field, "an input method's Escape took the caret out of the box").toHaveFocus(),
        })
      ).toEqual({ composing: true, plain: false, safari: true });
      expect(field, "a plain Escape kept the caret in the box").not.toHaveFocus();
      expect(opened(), "a plain Escape closed the record").toHaveAttribute(
        "data-thread-record",
        root?.id ?? ""
      );
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a comment whose author login differs from the viewer's only in case carries Edit", async () => {
    const window = stubWindow(1440);
    answerThreads({
      comments: () => ({
        ...commentsInBody,
        threads: COMMENTS.map((row) =>
          row.comment.id === REMARK.comment.id
            ? {
                ...row,
                comment: {
                  ...row.comment,
                  author: { ...row.comment.author, id: row.comment.author.id.toUpperCase() },
                },
              }
            : row
        ),
      }),
    });
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      expect(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.edit,
        }),
        "a comment whose author differs only in case omitted Edit"
      ).toBeTruthy();
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("Cancel beside Save leaves the comment's editor as Escape does: unchanged words close it, changed words ask to discard first, and the box at the foot has no Cancel", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const typed = "Words the reader takes back";
    const record = () => entry(REMARK.comment.id) as HTMLElement;
    const editor = () =>
      within(record()).queryByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" });
    const press = (name: string) => user.click(within(record()).getByRole("button", { name }));
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      expect(
        within(box("foot") as HTMLElement).queryByRole("button", { name: "Cancel" }),
        "the box at the foot"
      ).toBeNull();

      await press(CONTROL_LABELS.edit);
      await waitFor(() => expect(editor()?.value).toBe(REMARK.comment.body));
      await press("Cancel");
      await waitFor(() => expect(editor()).toBeNull());
      expect(within(record()).queryByText("Discard draft?")).toBeNull();

      await press(CONTROL_LABELS.edit);
      const unchanged = await waitFor(() => editor() as HTMLTextAreaElement);
      act(() => unchanged.focus());
      await user.keyboard("{Escape}");
      await waitFor(() => expect(editor()).toBeNull());
      expect(within(record()).queryByText("Discard draft?")).toBeNull();

      await press(CONTROL_LABELS.edit);
      const field = await waitFor(() => editor() as HTMLTextAreaElement);
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste(typed);
      await press("Cancel");
      expect(within(record()).getByText("Discard draft?")).toBeTruthy();
      expect(editor()?.value).toBe(typed);
      await press("Discard");
      await waitFor(() => expect(editor()).toBeNull());
      expect(record().textContent).not.toContain(typed);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a thread edit's held comments read survives the viewer's edit event and keeps the saved body and edit mark", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const body = "The daemon has its own row.";
    const first = Promise.withResolvers<CommentThreadPage>();
    const landing = Promise.withResolvers<CommentThreadPage>();
    const answer = {
      ...commentsInBody,
      threads: COMMENTS.map((row) =>
        row.comment.id === REMARK.comment.id
          ? { ...row, comment: { ...row.comment, body, edited_at: null } }
          : row
      ),
    } satisfies CommentThreadPage;
    const marked: CommentThreadPage = {
      ...answer,
      threads: answer.threads.map((row) =>
        row.comment.id === REMARK.comment.id
          ? { ...row, comment: { ...row.comment, edited_at: EDITED_AT } }
          : row
      ),
    };
    const comments = spyOn(api, "listCommentThreads").mockResolvedValue(
      commentsInBody as unknown as CommentThreadPage
    );
    const save = spyOn(api, "saveCommentBody").mockResolvedValue({
      blocks: [],
      body,
      id: REMARK.comment.id,
      indexed: false,
    });
    const client = signedInAsReader(
      new DispatchQueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      })
    );
    const drawn = drawThreads(threadsAt(REMARK.comment.id), { client });
    const key = commentThreadsQuery(KEY, "in").queryKey;
    const post = () =>
      client
        .getQueryData(key)
        ?.pages[0]?.threads?.find((row) => row.comment.id === REMARK.comment.id)?.comment;
    try {
      await waitFor(() => expect(entry(REMARK.comment.id)).toBeDefined());
      await waitFor(() => expect(client.isFetching()).toBe(0));
      const before = comments.mock.calls.length;
      comments
        .mockImplementationOnce(() => first.promise)
        .mockImplementationOnce(() => landing.promise)
        .mockResolvedValue(marked);
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.edit,
        })
      );
      const field = within(entry(REMARK.comment.id) as HTMLElement).getByRole("textbox", {
        name: "Edit comment",
      });
      await user.clear(field);
      await user.paste(body);
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", { name: "Save" })
      );
      await waitFor(() => expect(comments).toHaveBeenCalledTimes(before + 1));
      expect(save).toHaveBeenCalledTimes(1);
      const event = correction("comment", REMARK.comment.id, true, { issue_key: KEY });

      expectReadKept(client, key, { ...event, issue_key: KEY }, "alice");

      expect(comments).toHaveBeenCalledTimes(before + 1);
      expect(post()?.edited_at).toBe(EDITED_AT);

      await act(async () => first.resolve(answer));
      await waitFor(() => expect(comments).toHaveBeenCalledTimes(before + 2));
      await waitFor(() =>
        expect(
          within(entry(REMARK.comment.id) as HTMLElement).queryByRole("textbox", {
            name: "Edit comment",
          })
        ).toBeNull()
      );
      await waitFor(() => expect(entry(REMARK.comment.id)).toHaveTextContent(body));
      expect(post()).toMatchObject({ body, edited_at: EDITED_AT });
      await act(async () => landing.resolve(marked));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(comments).toHaveBeenCalledTimes(before + 2);
      expect(entry(REMARK.comment.id)).toHaveTextContent(body);
      expect(post()).toMatchObject({ body, edited_at: EDITED_AT });
    } finally {
      await act(async () => {
        first.resolve(answer);
        landing.resolve(marked);
        drawn.done();
      });
      comments.mockRestore();
      save.mockRestore();
      client.clear();
      window.restore();
    }
  });

  test("a reply under an ask refreshes its pages, and an edit waits for its comments read through the viewer's edit event before refreshing asks", async () => {
    const window = stubWindow(1440);
    let askPages: unknown = asksThreadBody;
    const sent = answerThreads({ asks: () => askPages });
    const user = userEvent.setup();
    const plannerReply = SETTLED?.thread.replies[0];
    const readerReply = SETTLED?.thread.replies[1];
    if (readerReply === undefined) throw new Error("the settled ask has no reader reply");
    const comment = readerReply as unknown as CommentWithTrees;
    const first = Promise.withResolvers<CommentWithTrees[]>();
    const comments = spyOn(api, "listComments").mockResolvedValue([comment]);
    const create = spyOn(api, "createComment").mockResolvedValue({
      ...(readerReply ?? {}),
      body: "Under the ask's reply.",
      id: "ask-sub-reply",
    } as never);
    const edit = spyOn(api, "saveCommentBody").mockResolvedValue({
      blocks: [],
      body: "Thank you very much.",
      id: readerReply?.id ?? "",
      indexed: false,
    });
    const read = spyOn(api, "getCommentBody").mockResolvedValue({
      answer: {
        blocks: [],
        body: readerReply?.body ?? "",
        id: readerReply?.id ?? "",
        indexed: false,
      },
      etag: '"0"',
    });
    const client = signedInAsReader(
      new DispatchQueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      })
    );
    const key = issueCommentsQuery(KEY).queryKey;
    client.setQueryData(key, [comment]);
    const observer = new QueryObserver(client, issueCommentsQuery(KEY));
    const stop = observer.subscribe(() => {});
    const drawn = drawThreads(threadsAt(SETTLED?.id), { client });
    try {
      await waitFor(() => expect(entry(plannerReply?.id ?? "")).toBeDefined());
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const asksBeforeReply = sent.asks;
      await user.click(
        within(entry(plannerReply?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.reply,
        })
      );
      await user.click(replyField(plannerReply?.id ?? ""));
      await user.paste("Under the ask's reply.");
      await user.click(
        within(box(plannerReply?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.send,
        })
      );
      await waitFor(() =>
        expect(
          sent.asks,
          "replying under an ask's reply did not read the ask pages again"
        ).toBeGreaterThan(asksBeforeReply)
      );
      await waitFor(() => expect(drawn.client.isFetching()).toBe(0));
      const asksBeforeEdit = sent.asks;
      const commentsBeforeEdit = comments.mock.calls.length;
      const saved = { ...comment, body: "Thank you very much.", edited_at: EDITED_AT };
      comments.mockReturnValueOnce(first.promise).mockResolvedValue([saved]);
      askPages = {
        ...asksThreadBody,
        threads: asksThreadBody.threads.map((ask) => ({
          ...ask,
          thread: {
            ...ask.thread,
            replies: ask.thread.replies.map((reply) =>
              reply.id === saved.id ? { ...reply, body: saved.body, edited_at: EDITED_AT } : reply
            ),
          },
        })),
      };
      await user.click(
        within(entry(readerReply?.id ?? "") as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.edit,
        })
      );
      const field = within(
        entry(readerReply?.id ?? "") as HTMLElement
      ).getByRole<HTMLTextAreaElement>("textbox", { name: "Edit comment" });
      await user.clear(field);
      await user.paste(saved.body);
      await user.click(
        within(entry(readerReply?.id ?? "") as HTMLElement).getByRole("button", {
          name: "Save",
        })
      );
      await waitFor(() => expect(comments).toHaveBeenCalledTimes(commentsBeforeEdit + 1));
      expect(sent.asks).toBe(asksBeforeEdit);
      const event = correction("comment", saved.id, true, {
        ask_id: SETTLED?.id,
        issue_key: KEY,
      });

      expectReadKept(client, key, { ...event, issue_key: KEY }, "alice");

      expect(comments).toHaveBeenCalledTimes(commentsBeforeEdit + 1);
      expect(client.getQueryData(key)?.[0]?.edited_at).toBe(EDITED_AT);
      expect(sent.asks).toBe(asksBeforeEdit);
      expect(field.value).toBe(saved.body);
      await act(async () => first.resolve([{ ...saved, edited_at: null }]));
      await waitFor(() =>
        expect(
          sent.asks,
          "editing a comment inside an ask thread did not read the ask pages again"
        ).toBeGreaterThan(asksBeforeEdit)
      );
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await waitFor(() => expect(entry(saved.id)).toHaveTextContent(saved.body));
      expect(client.getQueryData(key)?.[0]).toMatchObject(saved);
    } finally {
      await act(async () => {
        first.resolve([comment]);
        stop();
        drawn.done();
      });
      comments.mockRestore();
      create.mockRestore();
      edit.mockRestore();
      read.mockRestore();
      client.clear();
      window.restore();
    }
  });

  for (const host of ["comment reply", "settled ask reply", "comment editor"] as const) {
    const editing = host === "comment editor";
    const name = editing ? "Edit comment" : "Reply";
    test(`${name} in the ${host} hands the focus on once its write lands`, async () => {
      const window = stubWindow(1440);
      const stopFocusFixup = emulateChromiumFocusFixup();
      answerThreads();
      const user = userEvent.setup();
      const recordId = host === "settled ask reply" ? SETTLED?.id : REMARK.comment.id;
      const id = host === "settled ask reply" ? SETTLED?.thread.replies[0]?.id : REMARK.comment.id;
      if (id === undefined) throw new Error("Expected the target comment");
      const sent = Promise.withResolvers<Comment>();
      const answer = { ...REMARK.comment, body: "New words" } as Comment;
      const write = editing
        ? answerCommentBodies().mockImplementation(() =>
            sent.promise.then(({ body, id }) => ({ blocks: null, body, id, indexed: false }))
          )
        : answerIssueComments().mockReturnValue(sent.promise);
      const drawn = drawThreads(threadsAt(recordId));
      try {
        const opener = await waitFor(() => {
          const post = entry(id);
          if (post === undefined) throw new Error("Expected the thread entry");
          return within(post).getByRole("button", {
            name: editing ? CONTROL_LABELS.edit : CONTROL_LABELS.reply,
          });
        });
        await user.click(opener);
        const field = editing
          ? within(entry(id) as HTMLElement).getByRole("textbox", { name })
          : replyField(id);
        await user.type(field, " New words");
        await user.keyboard("{Control>}{Enter}{/Control}");
        expect(write).toHaveBeenCalledTimes(1);
        await afterFrameAndTasks();
        expect(document.activeElement).toBe(field);
        await act(async () => sent.resolve(answer));
        await waitFor(() => expect(field).not.toBeInTheDocument());
        await afterFrameAndTasks();
        const record = opened() as HTMLElement;
        const replies = within(record).getAllByRole("button", { name: CONTROL_LABELS.reply });
        expect<(Element | null)[]>(replies).toContain(document.activeElement);
      } finally {
        sent.resolve(answer);
        drawn.done();
        write.mockRestore();
        stopFocusFixup();
        window.restore();
      }
    });
  }
});

describe("the renderer of an entry (R9)", () => {
  test("an opened record draws an entry through the outline's renderer, a reference in it read as its target's name", async () => {
    const window = stubWindow(1440);
    const cited = "dispatch://CORE-2/spec#b-r1";
    const name = "the queue's drain";
    const references = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
    const [planner] = REMARK.replies ?? [];
    answerThreads({
      comments: () => ({
        ...commentsInBody,
        threads: COMMENTS.map((row) =>
          row.comment.id === REMARK.comment.id
            ? {
                ...row,
                replies: (row.replies ?? []).map((reply) =>
                  reply.id === planner?.id
                    ? { ...reply, body: `Read ${cited} **first**.`, body_tree: undefined }
                    : reply
                ),
              }
            : row
        ),
      }),
    });
    const drawn = drawThreads(threadsAt(REMARK.comment.id), {
      published: publishedNames(new Map([[cited, name]])),
    });
    try {
      const words = () => entry(planner?.id ?? "")?.querySelector(".dispatch-markdown");
      await waitFor(() => expect(words()?.textContent).toBe(`Read ${name} first.`));
      expect(words()?.querySelector("strong")?.textContent).toBe("first");
      expect(entry(planner?.id ?? "")?.textContent).not.toContain("dispatch://");
    } finally {
      references.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  test("each reply stands under the entry it answers, at one depth more and to its right", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const root = FIRST_MESSAGE?.message;
    const drawn = drawThreads(threadsAt(root?.id));
    try {
      await waitFor(() => expect(entry(root?.id ?? "")).toBeDefined());
      const drawnEntries = [...document.querySelectorAll<HTMLElement>("[data-thread-entry]")];
      const depthOf = new Map(
        drawnEntries.map((element) => [
          element.getAttribute("data-thread-entry") ?? "",
          Number(element.getAttribute("data-depth")),
        ])
      );
      expect(drawnEntries[0]?.getAttribute("data-thread-entry")).toBe(root?.id ?? "");
      for (const reply of FIRST_MESSAGE?.replies ?? []) {
        const parent = reply.in_reply_to ?? "";
        expect(depthOf.get(reply.id), `${reply.id} stands at another depth`).toBe(
          (depthOf.get(parent) ?? -2) + 1
        );
        const order = drawnEntries.map((element) => element.getAttribute("data-thread-entry"));
        expect(order.indexOf(reply.id), `${reply.id} stands above its entry`).toBeGreaterThan(
          order.indexOf(parent)
        );
      }
    } finally {
      drawn.done();
      window.restore();
    }
  });
});

function expectPageField(field: HTMLElement, which: string): void {
  expect(field, `${which} draws no field of the new page`).toHaveAttribute("data-palette", "page");
}

describe("a mention that could not be delivered", () => {
  const ANSWERED = asksThreadBody.threads.find((row) => (row.thread.replies ?? []).length > 0);
  const refused = <Reply extends { readonly id: string }>(reply: Reply | undefined, at: Reply) =>
    at.id === reply?.id
      ? { ...at, body: MARLIN_MENTION, body_tree: undefined, deliveries: [refusedMention(at.id)] }
      : at;
  for (const { kind, pages, read, root, target } of [
    {
      kind: "comment",
      pages: {
        comments: () => ({
          ...commentsInBody,
          threads: COMMENTS.map((row) => ({
            ...row,
            replies: (row.replies ?? []).map((reply) => refused(REMARK.replies?.[0], reply)),
          })),
        }),
      },
      read: "listCommentThreads",
      root: REMARK.comment.id,
      target: REMARK.replies?.[0]?.id ?? "",
    },
    {
      kind: "question",
      pages: {
        asks: () => ({
          ...asksThreadBody,
          threads: asksThreadBody.threads.map((row) => ({
            ...row,
            thread: {
              ...row.thread,
              replies: (row.thread.replies ?? []).map((reply) =>
                refused(ANSWERED?.thread.replies?.[0], reply)
              ),
            },
          })),
        }),
      },
      read: "listAskThreads",
      root: ANSWERED?.id ?? "",
      target: ANSWERED?.thread.replies?.[0]?.id ?? "",
    },
    {
      kind: "question, with a quote of the question,",
      pages: {
        asks: () => ({
          ...asksThreadBody,
          threads: asksThreadBody.threads.map((row) => ({
            ...row,
            thread: {
              ...row.thread,
              replies: (row.thread.replies ?? []).map((reply) => ({
                ...refused(ANSWERED?.thread.replies?.[0], reply),
                ...(reply.id === ANSWERED?.thread.replies?.[0]?.id
                  ? { reply_block: { artifact_id: "", block_id: "", quote: row.question } }
                  : {}),
              })),
            },
          })),
        }),
      },
      read: "listAskThreads",
      root: ANSWERED?.thread.replies?.[0]?.id ?? "",
      target: ANSWERED?.thread.replies?.[0]?.id ?? "",
    },
  ] as const) {
    test(`a reply under a ${kind} says that its mention failed, and Retry takes the line away before the page is read again`, async () => {
      const window = stubWindow(1440);
      answerThreads(pages);
      answerRequests(
        http.get("/api/v2/known-sessions", () =>
          Response.json({
            items: [{ session_id: MARLIN.session, title: MARLIN.title }],
            limit: 100,
            offset: 0,
            total: 1,
          })
        )
      );
      const drawn = drawThreads(threadsAt(root));
      const send = spyOn(api, "createCommentDelivery").mockImplementation(async (id) =>
        mentionAttempt(id, { attempt: 2 })
      );
      let again: { mockRestore: () => void } | undefined;
      try {
        await waitFor(() => expect(entry(target)).toBeDefined());
        const line = () =>
          within(entry(target) ?? document.body).queryByRole("list", {
            name: "Mention deliveries",
          });
        await waitFor(() =>
          expect(line()?.textContent).toBe(`${MARLIN.title} · failed · ${GATE_REFUSAL} Retry`)
        );
        expect(screen.getAllByRole("list", { name: "Mention deliveries" })).toHaveLength(1);
        again = spyOn(api, read).mockImplementation(() => new Promise<never>(() => {}));
        await userEvent.click(within(line() as HTMLElement).getByRole("button", { name: "Retry" }));
        await waitFor(() => expect(line(), "the line stays after Retry").toBeNull());
        expect(send.mock.calls.map(([id, to, mode]) => [id, to, mode])).toEqual([
          [target, MARLIN_TARGET, "steer"],
        ]);
      } finally {
        drawn.done();
        again?.mockRestore();
        send.mockRestore();
        window.restore();
      }
    });
  }

  test.each([
    ["in the same record", null],
    ["in a record of its own", { artifact_id: "", block_id: "", quote: "Ask again." }],
  ])(
    "a mention that failed offers no Retry once its agent answered the post %s",
    async (_place, reply_block) => {
      const asked = REMARK.replies?.[0];
      if (asked === undefined) throw new Error("The first comment has no reply.");
      const window = stubWindow(1440);
      answerThreads({
        comments: () => ({
          ...commentsInBody,
          threads: COMMENTS.map((row) => ({
            ...row,
            replies:
              row.comment.id === REMARK.comment.id
                ? [
                    ...(row.replies ?? []).map((reply) => refused(asked, reply)),
                    {
                      ...asked,
                      answers: asked.id,
                      author: { id: MARLIN.session, kind: "session" },
                      body: "It is green.",
                      body_tree: undefined,
                      deliveries: [],
                      id: "0f7e2c55-0000-4000-8000-000000000001",
                      reply_block,
                    },
                  ]
                : row.replies,
          })),
        }),
      });
      answerRequests(
        http.get("/api/v2/known-sessions", () =>
          Response.json({
            items: [{ session_id: MARLIN.session, title: MARLIN.title }],
            limit: 100,
            offset: 0,
            total: 1,
          })
        )
      );
      const drawn = drawThreads(threadsAt(REMARK.comment.id));
      try {
        await waitFor(() =>
          expect(
            within(entry(asked.id) ?? document.body).queryByRole("list", {
              name: "Mention deliveries",
            })?.textContent
          ).toBe(`${MARLIN.title} · failed · ${GATE_REFUSAL}`)
        );
      } finally {
        drawn.done();
        window.restore();
      }
    }
  );
});

describe("the new page's palette (R9, root R42)", () => {
  test.each(COMPOSITION_MARKS)(
    "an Escape that ends an IME composition in a Decline reason, marked by %s, leaves the Decline dialog open with its note",
    async (_mark, composing) => {
      const window = stubWindow(1440);
      answerThreads();
      const user = userEvent.setup();
      const ask = OPEN_ASK?.id ?? "";
      const drawn = drawThreads(threadsAt(ask));
      try {
        const more = await waitFor(() =>
          within(entry(ask) as HTMLElement).getByRole("button", { name: "More actions" })
        );
        await user.click(more);
        await user.click(
          await within(document.body).findByRole("menuitem", { name: ASK_DECLINE_WORDS.decline })
        );
        const dialog = await screen.findByRole("dialog", { name: ASK_DECLINE_WORDS.decline });
        const note = within(dialog).getByLabelText(ASK_DECLINE_WORDS.note);
        await waitFor(() => expect(note).toHaveFocus());
        await user.type(note, "Not mine to answer.");
        // user-event has no form for this: it cannot mark a key as an IME composition.
        fireEvent.keyDown(note, { ...composing, key: "Escape" });
        expect(
          screen.queryByRole("dialog", { name: ASK_DECLINE_WORDS.decline }),
          "the composition's Escape closed the Decline dialog"
        ).toBe(dialog);
        expect(note, "the composition's Escape took the note").toHaveValue("Not mine to answer.");
        expect(note, "the composition's Escape took the caret out of the note").toHaveFocus();
        expect(opened(), "the composition's Escape closed the record").toHaveAttribute(
          "data-thread-record",
          ask
        );
      } finally {
        drawn.done();
        window.restore();
      }
    }
  );

  test("the box at the foot of a comment thread and the reader's comment opened to edit draw their composer in the new page's palette", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(REMARK.comment.id));
    try {
      await waitFor(() => expect(box("foot")).toBeDefined());
      expectPageField(replyField("foot"), "the box at the foot");
      await user.click(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("button", {
          name: CONTROL_LABELS.edit,
        })
      );
      expectPageField(
        within(entry(REMARK.comment.id) as HTMLElement).getByRole("textbox", {
          name: "Edit comment",
        }),
        "the comment opened to edit"
      );
    } finally {
      drawn.done();
      window.restore();
    }
  });
});

const POST = ((commentsInBeforeBody as unknown as CommentThreadPage).threads ?? []).find((row) =>
  row.comment.body.startsWith("The list reads three routes")
);
const QUOTED_MESSAGE = MESSAGES.find((row) =>
  row.message.body.startsWith("The row draws its first line")
);

const nodeLinkOf = () =>
  opened()?.querySelector<HTMLAnchorElement>("[data-thread-node-link]") ?? undefined;

function drawnNodeLink(record: string): Promise<HTMLAnchorElement> {
  return waitFor(() => {
    const link = nodeLinkOf();
    expect(link, `the record ${record} draws no link to its node`).toBeDefined();
    return link as HTMLAnchorElement;
  });
}

describe("the link of a record on text to its node (R8)", () => {
  test("a comment record that a reply with a quote begins links to the post, and a press follows it to the post's address", async () => {
    const window = stubWindow(1440);
    const quoting = POST?.replies?.find((reply) => (reply.reply_block?.quote ?? "") !== "");
    if (POST === undefined || quoting === undefined) {
      throw new Error("The fixtures hold no post with a quoting reply.");
    }
    answerThreads({ comments: () => ({ ...commentsInBody, threads: [...COMMENTS, POST] }) });
    const user = userEvent.setup();
    const drawn = drawThreads(threadsAt(quoting.id));
    try {
      const link = await drawnNodeLink(quoting.id);
      const post = `/issues/${KEY}/comments/${POST.comment.id}`;
      expect(link.textContent).toBe(THREADS_WORDS.open_in_conversation);
      expect(link.getAttribute("href")).toBe(post);
      expect(link, "the link is not drawn in the page's muted words").toHaveClass(pageMutedText);
      await user.click(link);
      expect(drawn.address(), "a press on the link moved the address elsewhere").toBe(post);
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a message record that a reply with a quote begins links to the message it answers", async () => {
    const window = stubWindow(1440);
    const quoting = QUOTED_MESSAGE?.replies?.[0];
    if (QUOTED_MESSAGE === undefined || quoting === undefined) {
      throw new Error("The fixtures hold no message with a quoting reply.");
    }
    answerThreads();
    const drawn = drawThreads(threadsAt(quoting.id));
    try {
      const link = await drawnNodeLink(quoting.id);
      expect(link.textContent).toBe(THREADS_WORDS.open_in_conversation);
      expect(link.getAttribute("href")).toBe(
        `/issues/${KEY}/comments/${QUOTED_MESSAGE.message.id}`
      );
    } finally {
      drawn.done();
      window.restore();
    }
  });

  test("a record on no text, and a comment on text whose link is owed, draw no link", async () => {
    const window = stubWindow(1440);
    answerThreads();
    try {
      for (const id of [REMARK.comment.id, TEXT.comment.id]) {
        const drawn = drawThreads(threadsAt(id));
        try {
          await waitFor(() => expect(entry(id), `the record ${id} is not drawn`).toBeDefined());
          expect(nodeLinkOf(), `the record ${id} draws a link to a node`).toBeUndefined();
        } finally {
          drawn.done();
        }
      }
    } finally {
      window.restore();
    }
  });
});
