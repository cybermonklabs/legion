import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import type { MutationKey } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import {
  alice,
  BODY,
  commentA,
  endAsAReload,
  everyTurnMounted,
  goneIn,
  goneLead,
  HELD,
  type Held,
  inTheTab,
  keptLineNaming,
  listTurn,
  mountedTurn,
  movedNote,
  NOTHING_READ,
  newQueryClient,
  noteIn,
  REFUSAL,
  REFUSED_NOTE,
  signedInAsReader,
  stubLists,
  tab,
} from "../../__tests__/draft-matrix-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { api } from "../../api/client";
import type { Actor, Message } from "../../api/types";
import { PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { ReplyTarget } from "./composer-model";
import type { SentRequest } from "./send-request";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeAll(warmMarkdownRenderer);

const HOST = "docked composer";

const DOCKED_KEY: MutationKey = ["conversation-composer", "CORE-1"];

const MOVED_NOTE = movedNote("message", "as a reply");

const WRITTEN_FOR_ISSUE =
  "This message was written for CORE-1. Go back to it to send it, or discard it.";

function message(id: string, body: string, createdAt: string, author: Actor): Message {
  return {
    author,
    body,
    broadcast_id: null,
    created_at: createdAt,
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: "CORE-1",
    reply_block: null,
    target: null,
  };
}

const messageA = message("message-1", "Message A", "2026-09-09T00:00:00Z", alice);
const messageB = message("message-2", "Message B", "2026-09-09T00:05:00Z", {
  id: "bob",
  kind: "user",
});

const replyToA: ReplyTarget = {
  actor: alice,
  excerpt: "Message A",
  id: messageA.id,
  parentKind: "message",
};

interface Page {
  readonly createComment: Mock<typeof api.createComment>;
  readonly createMessage: Mock<typeof api.createMessage>;
  readonly dropMessageA: () => Promise<void>;
  readonly mount: () => void;
  readonly reload: () => Promise<void>;
  readonly restore: () => void;
  readonly unmount: () => void;
  readonly user: UserEvent;
}

async function openDocked(stopped?: SentRequest, phone = false, signedIn = false): Promise<Page> {
  const user = userEvent.setup();
  let queryClient = signedIn ? signedInAsReader(newQueryClient()) : newQueryClient();
  const reads = stubLists({
    comments: phone ? [commentA] : [],
    messages: [
      { message: messageA, replies: [] },
      { message: messageB, replies: [] },
    ],
  });
  const createComment = spyOn(api, "createComment");
  const createMessage = spyOn(api, "createMessage");
  if (stopped !== undefined) {
    await stopSend(queryClient, DOCKED_KEY, stopped, [createComment, createMessage]);
  }
  createComment.mockRejectedValue(REFUSAL);
  createMessage.mockRejectedValue(REFUSAL);
  const restoreViewport = phone ? stubViewport(PHONE_WIDTH) : () => {};
  let unmount = () => {};
  const mount = () => {
    const view = render(tab(NOTHING_READ, true, queryClient));
    unmount = () => view.unmount();
  };
  mount();
  await listed();
  return {
    createComment,
    createMessage,
    dropMessageA: async () => {
      reads.lists.messages = [{ message: messageB, replies: [] }];
      await act(() => queryClient.invalidateQueries({ queryKey: ["issue-messages", "CORE-1"] }));
      await waitFor(() =>
        expect(document.querySelector('[data-turn="message:message-1"]')).toBe(null)
      );
    },
    mount,
    reload: async () => {
      endAsAReload(unmount);
      unmount = () => {};
      queryClient = signedInAsReader(newQueryClient());
      mount();
      await listed();
    },
    restore: () => {
      unmount();
      restoreViewport();
      createComment.mockRestore();
      createMessage.mockRestore();
      reads.restore();
    },
    unmount: () => unmount(),
    user,
  };
}

async function listed(): Promise<void> {
  await waitFor(() =>
    expect(document.querySelector('[data-turn="message:message-2"]')).not.toBe(null)
  );
  await everyTurnMounted();
}

function turn(id: string): HTMLElement {
  const element = document.querySelector<HTMLElement>(
    `[data-turn="message:${id}"]:not([data-turn-deferred])`
  );
  if (element === null) throw new Error(`expected ${id}'s turn`);
  return element;
}

const composer = () => screen.getByRole("form", { name: "Comment composer" });
const field = () =>
  within(composer()).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });

async function reply(user: UserEvent, id: string): Promise<void> {
  await user.click(within(turn(id)).getByRole("button", { name: "Reply" }));
}

async function write(user: UserEvent, body: string): Promise<void> {
  await user.click(field());
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(body);
}

async function sendRefused(user: UserEvent): Promise<void> {
  await user.click(within(composer()).getByRole("button", { name: "Send" }));
  await within(composer()).findByText(REFUSED_NOTE);
}

function quoted(): "A" | "B" | "none" {
  const shown = within(composer());
  if (shown.queryByText(/Message A/) !== null) return "A";
  return shown.queryByText(/Message B/) === null ? "none" : "B";
}

function note(): Held | "moved" | "none" {
  const held = noteIn(composer());
  if (held !== "none") return held;
  return within(composer()).queryByText(MOVED_NOTE) === null ? "none" : "moved";
}

function retryOffered(): boolean {
  return within(composer()).queryByRole("button", { name: "Retry" }) !== null;
}

async function holdAtReplyA(page: Page, held: Held): Promise<void> {
  if (held === "stopped") {
    expect(note()).toBe("stopped");
    return;
  }
  await reply(page.user, messageA.id);
  await write(page.user, BODY);
  if (held === "refused") await sendRefused(page.user);
}

async function holdAtIssue(page: Page, held: Held): Promise<void> {
  if (held === "stopped") {
    expect(note()).toBe("stopped");
    return;
  }
  await write(page.user, BODY);
  if (held === "refused") await sendRefused(page.user);
}

test(`${HOST} · Reply on another message, then back · typed`, async () => {
  const page = await openDocked();
  try {
    await holdAtReplyA(page, "typed");
    await reply(page.user, messageB.id);
    const away = { kept: keptLineNaming("alice", messageA.body), quoted: quoted() };
    await reply(page.user, messageA.id);
    const back = { quoted: quoted(), text: field().value };
    expect({ away, back }).toEqual({
      away: { kept: true, quoted: "B" },
      back: { quoted: "A", text: BODY },
    });
  } finally {
    page.restore();
  }
});

for (const held of ["refused", "stopped"] as const) {
  test(`${HOST} · Reply on another message, then back · ${held}`, async () => {
    const page = await openDocked(held === "stopped" ? sentRequest(BODY, replyToA) : undefined);
    try {
      await holdAtReplyA(page, held);
      await reply(page.user, messageB.id);
      const away = { note: note(), quoted: quoted(), text: field().value };
      await reply(page.user, messageA.id);
      const back = { note: note(), quoted: quoted(), text: field().value };
      expect({ away, back }).toEqual({
        away: { note: held, quoted: "A", text: BODY },
        back: { note: held, quoted: "A", text: BODY },
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of ["refused", "stopped"] as const) {
  test(`${HOST} · host moves it over a refusal (elsewhere), then back · ${held}`, async () => {
    const page = await openDocked(held === "stopped" ? sentRequest(BODY, null) : undefined);
    try {
      await holdAtIssue(page, held);
      await reply(page.user, messageB.id);
      const away = {
        elsewhere: within(composer()).queryByText(WRITTEN_FOR_ISSUE) !== null,
        quoted: quoted(),
        retry: retryOffered(),
        text: field().value,
      };
      await page.user.click(within(composer()).getByRole("button", { name: "Cancel reply" }));
      const back = { note: note(), quoted: quoted(), retry: retryOffered(), text: field().value };
      expect({ away, back }).toEqual({
        away: { elsewhere: true, quoted: "B", retry: false, text: BODY },
        back: { note: held, quoted: "none", retry: true, text: BODY },
      });
    } finally {
      page.restore();
    }
  });
}

test(`${HOST} · typed while a refusal is held elsewhere, then the composer unmounts · refused`, async () => {
  const page = await openDocked();
  const typed = "Reply meant for Message B";
  try {
    await holdAtIssue(page, "refused");
    await reply(page.user, messageB.id);
    await write(page.user, typed);
    page.unmount();
    page.mount();
    await listed();
    await reply(page.user, messageB.id);
    const back = screen
      .getAllByRole<HTMLTextAreaElement>("textbox")
      .some((box) => box.value.includes(typed));
    expect({ back, refusal: note() }).toEqual({ back: true, refusal: "refused" });
  } finally {
    page.restore();
  }
});

const ownMoveOffReply: Record<Held, { note: Held | "moved" | "none"; retry: boolean }> = {
  refused: { note: "refused", retry: true },
  stopped: { note: "moved", retry: true },
  typed: { note: "none", retry: false },
};

for (const held of HELD) {
  test(`${HOST} · Cancel reply · ${held}`, async () => {
    const page = await openDocked(held === "stopped" ? sentRequest(BODY, replyToA) : undefined);
    try {
      await holdAtReplyA(page, held);
      const sent = page.createMessage.mock.calls.length;
      await page.user.click(within(composer()).getByRole("button", { name: "Cancel reply" }));
      expect({
        note: note(),
        quoted: quoted(),
        retry: retryOffered(),
        sent: page.createMessage.mock.calls.length,
        text: field().value,
      }).toEqual({ ...ownMoveOffReply[held], quoted: "none", sent, text: BODY });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Escape over a reply · ${held}`, async () => {
    const page = await openDocked(held === "stopped" ? sentRequest(BODY, replyToA) : undefined);
    try {
      await holdAtReplyA(page, held);
      await page.user.click(field());
      await page.user.keyboard("{Escape}");
      expect({
        note: note(),
        quoted: quoted(),
        retry: retryOffered(),
        text: field().value,
      }).toEqual({ ...ownMoveOffReply[held], quoted: "none", text: BODY });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Escape over a comment, then Discard · ${held}`, async () => {
    const page = await openDocked(held === "stopped" ? sentRequest(BODY, null) : undefined);
    try {
      await holdAtIssue(page, held);
      await page.user.click(field());
      await page.user.keyboard("{Escape}");
      const asked = {
        prompt: within(composer()).queryByText("Discard draft?") !== null,
        text: field().value,
      };
      await page.user.click(within(composer()).getByRole("button", { name: "Discard" }));
      expect({ after: { note: note(), text: field().value }, asked }).toEqual({
        after: { note: "none", text: "" },
        asked: { prompt: true, text: BODY },
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · phone · a comment's Reply, then Back · ${held}`, async () => {
    const page = await openDocked(held === "stopped" ? sentRequest(BODY, null) : undefined, true);
    try {
      await holdAtIssue(page, held);
      await page.user.click(within(listTurn(commentA.id)).getByRole("button", { name: "Reply" }));
      const thread = await screen.findByRole("dialog", { name: "Thread" });
      const away = {
        docked: screen
          .queryAllByRole("form", { name: "Comment composer" })
          .filter((form) => !thread.contains(form)).length,
        inThread: within(thread)
          .queryAllByRole<HTMLTextAreaElement>("textbox")
          .some((box) => box.value.includes(BODY)),
      };
      await page.user.click(within(thread).getByRole("button", { name: "Back" }));
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBe(null));
      const back = {
        answersComment: within(composer()).queryByText(/Comment A/) !== null,
        note: note(),
        retry: retryOffered(),
        text: field().value,
      };
      expect({ away, back }).toEqual({
        away: { docked: 0, inThread: false },
        back: {
          answersComment: false,
          note: held === "typed" ? "none" : held,
          retry: held !== "typed",
          text: BODY,
        },
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · ${held}`, async () => {
    const page = await openDocked(
      held === "stopped" ? sentRequest(BODY, null) : undefined,
      false,
      true
    );
    try {
      await holdAtIssue(page, held);
      await page.reload();
      expect({ note: note(), retry: retryOffered(), text: field().value }).toEqual({
        note: held === "typed" ? "none" : held,
        retry: held !== "typed",
        text: BODY,
      });
    } finally {
      page.restore();
    }
  });
}

const newerComments = Array.from({ length: 25 }, (_, i) => ({
  ...commentA,
  body: `New thread ${i}`,
  created_at: `2026-09-21T00:${String(i).padStart(2, "0")}:00Z`,
  id: `newer-${i}`,
}));

test(`${HOST} · reloading a reply to a comment on page two keeps it with that comment`, async () => {
  const user = userEvent.setup();
  const reads = stubLists({ comments: [...newerComments, commentA] });
  const open = () => render(tab(NOTHING_READ, true, signedInAsReader(newQueryClient())));
  const load = async () => {
    await user.click(await screen.findByRole("button", { name: "Load older conversations" }));
    const turn = await mountedTurn(`comment:${commentA.id}`);
    await user.click(within(turn).getByRole("button", { name: "Reply" }));
  };
  let view = open();
  try {
    await load();
    await write(user, BODY);
    endAsAReload(view.unmount);
    view = open();
    await screen.findByRole("button", { name: "Load older conversations" });
    await waitFor(() =>
      expect(document.querySelectorAll('[data-turn^="comment:"]')).toHaveLength(25)
    );
    expect(document.querySelector(`[data-turn="comment:${commentA.id}"]`)).toBeNull();
    await waitFor(() => expect(keptLineNaming("alice")).toBe(true));
    expect(goneIn(composer())).toEqual({
      discard: false,
      line: undefined,
      pressReply: true,
      use: false,
    });
    await load();
    await waitFor(() => expect(field().value).toBe(BODY));
  } finally {
    view.unmount();
    reads.restore();
  }
});

test(`${HOST} · reloading a reply while messages fail keeps it with its message`, async () => {
  const user = userEvent.setup();
  const reads = stubLists({ messages: [{ message: messageA, replies: [] }] });
  const open = () => render(tab(NOTHING_READ, true, signedInAsReader(newQueryClient())));
  let view = open();
  try {
    await mountedTurn(`message:${messageA.id}`);
    await reply(user, messageA.id);
    await write(user, BODY);
    endAsAReload(view.unmount);
    reads.lists.messagesFail = true;
    view = open();
    await screen.findByText("Could not load the messages.");
    await waitFor(() => expect(keptLineNaming("alice")).toBe(true));
    expect(goneIn(composer())).toEqual({
      discard: false,
      line: undefined,
      pressReply: true,
      use: false,
    });
    endAsAReload(view.unmount);
    reads.lists.messagesFail = false;
    view = open();
    await mountedTurn(`message:${messageA.id}`);
    await reply(user, messageA.id);
    await waitFor(() => expect(field().value).toBe(BODY));
  } finally {
    view.unmount();
    reads.restore();
  }
});

test(`${HOST} · the message replied to leaves the list · typed`, async () => {
  const page = await openDocked(undefined, false, true);
  try {
    await holdAtReplyA(page, "typed");
    await reply(page.user, messageB.id);
    const prefill = field().value;
    await page.dropMessageA();
    expect({ ...goneIn(composer()), kept: inTheTab(BODY), quoted: quoted() }).toEqual({
      discard: true,
      kept: true,
      line: `${goneLead("message")}${BODY}`,
      pressReply: false,
      quoted: "B",
      use: false,
    });
    await page.user.click(within(composer()).getByRole("button", { name: "Discard my draft" }));
    const after = { ...goneIn(composer()), kept: inTheTab(BODY), quoted: quoted() };
    expect({ ...after, text: field().value }).toEqual({
      discard: false,
      kept: false,
      line: undefined,
      pressReply: false,
      quoted: "B",
      text: prefill,
      use: false,
    });
  } finally {
    page.restore();
  }
});

test(`${HOST} · the message replied to leaves the list, then Cancel reply · typed`, async () => {
  const page = await openDocked(undefined, false, true);
  try {
    await holdAtReplyA(page, "typed");
    await reply(page.user, messageB.id);
    await page.dropMessageA();
    await page.user.click(within(composer()).getByRole("button", { name: "Cancel reply" }));
    expect({ ...goneIn(composer()), quoted: quoted(), text: field().value }).toEqual({
      discard: true,
      line: `${goneLead("message")}${BODY}`,
      pressReply: false,
      quoted: "none",
      text: "",
      use: true,
    });
    await page.user.click(within(composer()).getByRole("button", { name: "Use it here" }));
    const after = { ...goneIn(composer()), kept: inTheTab(BODY), quoted: quoted() };
    expect({ ...after, text: field().value }).toEqual({
      discard: false,
      kept: false,
      line: undefined,
      pressReply: false,
      quoted: "none",
      text: BODY,
      use: false,
    });
  } finally {
    page.restore();
  }
});
