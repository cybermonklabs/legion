import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import {
  BODY,
  commentA,
  endAsAReload,
  expectedBack,
  HELD,
  type Held,
  heldIn,
  newQueryClient,
  REFUSAL,
  REFUSED_NOTE,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { keptWriteOf, reloadWith } from "../../__tests__/reloaded-write";
import { answerIssueComments } from "../../__tests__/send-answers";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { ApiError, api } from "../../api/client";
import type { Comment, IssueAskRow, IssueDetails, Message } from "../../api/types";
import { heldSends } from "../conversation/held-sends";
import { answeredAsk, thread as askRead } from "../inbox/ask-card-fixture";
import { NoTooltips } from "../issue-page/NoTooltips";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { NOTHING_PUBLISHED } from "../refs/reference-names";
import { replyRow } from "../threads/replies-fixture";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import { writesOf } from "../writes/write-store";
import asksOpenBody from "./fixtures/asks-open.json";
import issueBody from "./fixtures/issue.json";
import { replySendKey, threadQuery } from "./ThreadItem";
import type { WaitingItem } from "./useWaitingItems";
import { WAITING_STEP, WaitingList } from "./WaitingList";

const HOST = "Dashboard thread item";
const KINDS = ["comment", "message", "ask"] as const;
type ThreadKind = (typeof KINDS)[number];
type Thread = Extract<WaitingItem, { kind: "thread" }>;

const ISSUE = { ...(issueBody as unknown as IssueDetails), key: "ACME-1" };
const AUTHOR = { id: "writer", kind: "user" } as const;
const AT = "2026-11-25T10:00:00Z";
const REPLY_AT = "2026-11-25T11:00:00Z";

function threadItem(kind: ThreadKind, id = `${kind}-root`): Thread {
  const row = replyRow(id, {
    kind,
    read_through: AT,
    ref: `dispatch://${ISSUE.key}/${kind}/${id}`,
    reply: { ...replyRow(id).reply, author: AUTHOR, created_at: REPLY_AT },
  });
  return { at: REPLY_AT, id, kind: "thread", row };
}

function question(id: string): WaitingItem {
  const base = asksOpenBody[0] as unknown as IssueAskRow;
  return { ask: { ...base, id, issue_key: ISSUE.key }, at: AT, id, kind: "question" };
}

function comment(id: string) {
  return { ...commentA, author: AUTHOR, id, issue_key: ISSUE.key };
}

function message(id: string): Message {
  return {
    ...messageCorrectionFields(),
    author: AUTHOR,
    body: "Thread root",
    broadcast_id: null,
    created_at: AT,
    deliveries: [],
    id,
    in_reply_to: null,
    issue_key: ISSUE.key,
    reply_block: null,
    target: null,
  };
}

function ask(id: string, open = false) {
  return answeredAsk({
    author: AUTHOR,
    id,
    issue_key: ISSUE.key,
    options: [],
    ...(open ? { answer: null, state: "open" } : {}),
  });
}

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function serveThreads(beforeRead?: () => Promise<void> | undefined): void {
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "getComment").mockImplementation(async (id) => {
      await beforeRead?.();
      return { comment: comment(id), replies: [] };
    }),
    spyOn(api, "getMessage").mockImplementation(async (_key, id) => {
      await beforeRead?.();
      return { message: message(id), replies: [] };
    }),
    spyOn(api, "getAsk").mockImplementation(async (id) => {
      await beforeRead?.();
      return askRead(ask(id));
    })
  );
}

function PagedList({ items }: { items: readonly WaitingItem[] | undefined }) {
  const [drawn, setDrawn] = useState(WAITING_STEP);
  return (
    <WaitingList
      drawn={drawn}
      issue={ISSUE}
      items={items}
      names={{ excerptOf: () => "", published: NOTHING_PUBLISHED }}
      onMore={() => setDrawn((count) => count + WAITING_STEP)}
      page="today"
      viewer="alice"
    />
  );
}

function drawList(items: readonly WaitingItem[], client = signedInAsReader(newQueryClient())) {
  const user = userEvent.setup();
  let shownClient = client;
  const tree = (shown: readonly WaitingItem[] | undefined) => (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <AppProviders client={shownClient}>
        <NoTooltips>
          <main tabIndex={-1}>
            <PagedList items={shown} />
          </main>
          <SelectedWordsBar />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  let view = render(tree(items));
  return {
    move: (shown: readonly WaitingItem[] | undefined) => view.rerender(tree(shown)),
    reload: () => {
      endAsAReload(() => view.unmount());
      shownClient = signedInAsReader(newQueryClient());
      view = render(tree(items));
    },
    unmount: () => view.unmount(),
    user,
  };
}

const itemId = (item: WaitingItem) => `dashboard-item-${item.kind}-${item.id}`;
const itemView = (item: WaitingItem) => within(screen.getByTestId(itemId(item)));
const replyBox = (item: Thread) =>
  itemView(item).findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
const answerBox = (item: WaitingItem) =>
  itemView(item).findByLabelText<HTMLTextAreaElement>("Your answer");

async function writeDraft(user: UserEvent, field: HTMLTextAreaElement): Promise<void> {
  await user.click(field);
  await user.paste(BODY);
  expect(field.value).toBe(BODY);
}

for (const kind of KINDS) {
  test(`${HOST} · a thread read waits, then answers · ${kind} · typed`, async () => {
    let pending: Promise<void> | undefined;
    serveThreads(() => pending);
    const item = threadItem(kind);
    const client = signedInAsReader(newQueryClient());
    const page = drawList([item], client);
    const gate = Promise.withResolvers<void>();
    try {
      await writeDraft(page.user, await replyBox(item));
      pending = gate.promise;
      let reset: Promise<void> | undefined;
      await act(async () => {
        reset = client.resetQueries({
          exact: true,
          queryKey: threadQuery(ISSUE.key, item.row).queryKey,
        });
      });
      await waitFor(() =>
        expect(itemView(item).queryByRole("textbox", { name: "Reply" })).toBeNull()
      );
      await act(async () => {
        gate.resolve();
        await reset;
      });
      expect((await replyBox(item)).value).toBe(BODY);
    } finally {
      gate.resolve();
      page.unmount();
    }
  });

  test(`${HOST} · the next five are shown · ${kind} · typed`, async () => {
    serveThreads();
    const item = threadItem(kind);
    const next = threadItem(kind, `${kind}-next`);
    const between = Array.from({ length: WAITING_STEP - 1 }, (_, index) => question(`q-${index}`));
    const page = drawList([item, ...between, next]);
    try {
      const original = await replyBox(item);
      await writeDraft(page.user, original);
      expect(screen.queryByTestId(itemId(next))).toBeNull();
      await page.user.click(screen.getByRole("button", { name: /^Show the next five/ }));
      expect((await replyBox(next)).value).toBe("");
      expect(await replyBox(item)).toBe(original);
      expect(original.value).toBe(BODY);
    } finally {
      page.unmount();
    }
  });

  test(`${HOST} · a reply survives reading, leaving and returning · ${kind}`, async () => {
    serveThreads();
    const item = threadItem(kind);
    const other = threadItem(kind, `${kind}-other`);
    const page = drawList([item]);
    try {
      const original = await replyBox(item);
      await writeDraft(page.user, original);
      page.move([]);
      expect(await replyBox(item)).toBe(original);
      expect(document.activeElement).toBe(original);
      expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("0");
      page.move([other]);
      const next = await replyBox(other);
      expect(next.value).toBe("");
      await page.user.click(next);
      expect(screen.queryByTestId(itemId(item))).toBeNull();
      page.move(undefined);
      expect(screen.queryByTestId(itemId(other))).toBeNull();
      page.move([item]);
      expect((await replyBox(item)).value).toBe(BODY);
    } finally {
      page.unmount();
    }
  });
}

test(`${HOST} · a refused thread read clears the held reply and hides cached words`, async () => {
  let denied = false;
  serveThreads(() =>
    denied ? Promise.reject(new ApiError(404, { code: "COMMENT_NOT_FOUND" })) : undefined
  );
  const item = threadItem("comment");
  const client = signedInAsReader(newQueryClient());
  const page = drawList([item], client);
  try {
    const editor = await replyBox(item);
    await writeDraft(page.user, editor);
    page.move([]);
    expect(document.activeElement).toBe(editor);
    const link = itemView(item).getByRole("link", { name: /thread/i });
    act(() => link.focus());
    expect(document.activeElement).toBe(link);

    denied = true;
    const { queryKey } = threadQuery(ISSUE.key, item.row);
    await act(async () => {
      await client.invalidateQueries({ exact: true, queryKey });
    });
    expect(client.getQueryData(queryKey)).toBeDefined();
    await waitFor(() => expect(screen.queryByTestId(itemId(item))).toBeNull());
    expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("0");
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "Waiting on you" }));
  } finally {
    page.unmount();
  }
});

test(`${HOST} · send settles after blur and before the unread list changes`, async () => {
  serveThreads();
  const item = threadItem("comment");
  const sending = Promise.withResolvers<ReturnType<typeof comment>>();
  spies.push(spyOn(api, "createComment").mockImplementation(() => sending.promise));
  const page = drawList([item]);
  try {
    await writeDraft(page.user, await replyBox(item));
    const send = itemView(item).getByRole("button", { name: "Send" });
    await page.user.click(send);
    act(() => send.blur());
    expect(document.activeElement).toBe(document.body);
    const waiting = screen.getByRole("heading", { name: "Waiting on you" });
    await act(async () => {
      sending.resolve({ ...comment("saved-reply"), body: BODY });
    });
    expect((await replyBox(item)).value).toBe("");
    expect(document.activeElement).toBe(waiting);
    page.move([]);
    expect(screen.queryByTestId(itemId(item))).toBeNull();
    expect(document.activeElement).toBe(waiting);
  } finally {
    page.unmount();
  }
});

test(`${HOST} · a resumed reply leaves the current editor focused`, async () => {
  serveThreads();
  const item = threadItem("comment");
  const client = signedInAsReader(newQueryClient());
  const sending = Promise.withResolvers<ReturnType<typeof comment>>();
  spies.push(spyOn(api, "createComment").mockImplementation(() => sending.promise));
  const page = drawList([item], client);
  try {
    const request = sentRequest(
      BODY,
      { actor: AUTHOR, excerpt: "", id: item.id, parentKind: "comment" },
      { owner: { issueKey: ISSUE.key, kind: "issue" } }
    );
    const editor = await replyBox(item);
    await act(async () => {
      heldSends(client).send(replySendKey(item.id), request, request.draft, null);
    });
    act(() => editor.focus());
    expect(document.activeElement).toBe(editor);
    page.move([]);
    await act(async () => {
      sending.resolve({ ...comment("saved-reply"), body: BODY });
    });
    await waitFor(() => expect(heldSends(client).get(replySendKey(item.id))).toBeUndefined());
    expect(await replyBox(item)).toBe(editor);
    expect(document.activeElement).toBe(editor);
  } finally {
    page.unmount();
  }
});

const waitingHeading = () => screen.getByRole("heading", { name: "Waiting on you" });
const rowWords = (item: Thread) =>
  itemView(item).findByText(
    { ask: ask(item.id).question, comment: commentA.body, message: "Thread root" }[
      item.row.kind as ThreadKind
    ]
  );

async function keepReadThread(page: ReturnType<typeof drawList>, item: Thread, rest: Thread[]) {
  await writeDraft(page.user, await replyBox(item));
  page.move(rest);
  expect(screen.getByTestId(itemId(item))).toBeTruthy();
}

test(`${HOST} · one press on the next thread's Send sends it, and the kept thread goes after the press`, async () => {
  serveThreads();
  const item = threadItem("comment");
  const next = threadItem("comment", "comment-next");
  const create = spyOn(api, "createComment").mockImplementation(async (_key, input) => ({
    ...comment("saved-reply"),
    body: input.body ?? "",
  }));
  spies.push(create);
  const page = drawList([item, next]);
  try {
    await writeDraft(page.user, await replyBox(next));
    await keepReadThread(page, item, [next]);
    const send = itemView(next).getByRole("button", { name: "Send" });
    await page.user.pointer({ keys: "[MouseLeft>]", target: send });
    expect(document.activeElement).toBe(send);
    expect(screen.getByTestId(itemId(item))).toBeTruthy();
    await page.user.pointer({ keys: "[/MouseLeft]", target: send });
    await waitFor(() => expect(screen.queryByTestId(itemId(item))).toBeNull());
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[1]).toMatchObject({ body: BODY, reply_to: next.id });
  } finally {
    page.unmount();
  }
});

for (const [end, finish] of [
  [
    "the button comes up elsewhere",
    (user: UserEvent) => user.pointer({ keys: "[/MouseLeft]", target: document.body }),
  ],
  [
    "the browser cancels the pointer",
    async () => {
      await act(async () => {
        document.body.dispatchEvent(
          new PointerEvent("pointercancel", { bubbles: true, pointerId: 1 })
        );
      });
    },
  ],
] as const) {
  test(`${HOST} · a kept thread goes when a press outside it ends without a click, as ${end}`, async () => {
    serveThreads();
    const item = threadItem("comment");
    const page = drawList([item]);
    try {
      await keepReadThread(page, item, []);
      await page.user.pointer({ keys: "[MouseLeft>]", target: waitingHeading() });
      expect(screen.getByTestId(itemId(item))).toBeTruthy();
      await finish(page.user);
      await waitFor(() => expect(screen.queryByTestId(itemId(item))).toBeNull());
    } finally {
      page.unmount();
    }
  });
}

test(`${HOST} · a kept thread goes at once when a key moves the focus out of it`, async () => {
  serveThreads();
  const item = threadItem("comment");
  const next = threadItem("comment", "comment-next");
  const page = drawList([item, next]);
  try {
    const box = await replyBox(next);
    await keepReadThread(page, item, [next]);
    act(() => box.focus());
    expect(screen.queryByTestId(itemId(item))).toBeNull();
    expect(document.activeElement).toBe(box);
  } finally {
    page.unmount();
  }
});

test(`${HOST} · a kept thread stays between the items it was drawn between, as it was last drawn`, async () => {
  const unread = { ...comment("unread-reply"), author: { id: "bob", kind: "user" } as const };
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "getComment").mockImplementation(async (id) => ({
      comment: comment(id),
      replies: [{ ...unread, created_at: REPLY_AT }],
    }))
  );
  const item = threadItem("comment");
  const read = { ...item, row: { ...item.row, unread: false } };
  const [before, after, last] = [question("q-before"), question("q-after"), question("q-last")];
  const page = drawList([before, item, after, last]);
  const order = () =>
    [...document.querySelectorAll("[data-testid^='dashboard-item-']")].map((row) =>
      row.getAttribute("data-testid")
    );
  const unreadDrawn = () =>
    screen.getByTestId(itemId(item)).querySelector("[data-thread-entry='unread-reply']") !== null;
  try {
    await writeDraft(page.user, await replyBox(item));
    await waitFor(() => expect(unreadDrawn()).toBe(true));
    page.move([before, read, after, last]);
    await waitFor(() => expect(unreadDrawn()).toBe(false));
    page.move([before, after, last]);
    expect(order()).toEqual([itemId(before), itemId(item), itemId(after), itemId(last)]);
    expect(unreadDrawn()).toBe(false);
    page.move([before, last, after]);
    expect(order()).toEqual([itemId(before), itemId(item), itemId(last), itemId(after)]);
    expect(document.activeElement).toBe(await replyBox(item));
  } finally {
    page.unmount();
  }
});

for (const kind of KINDS) {
  test(`${HOST} · the words of a kept thread can be pressed, selected and quoted · ${kind}`, async () => {
    serveThreads();
    const item = threadItem(kind);
    const page = drawList([item]);
    try {
      await keepReadThread(page, item, []);
      const words = await rowWords(item);
      await page.user.pointer({ keys: "[MouseLeft]", target: words });
      expect(document.activeElement).toBe(screen.getByRole("main"));
      expect(screen.getByTestId(itemId(item))).toBeTruthy();
      act(() => window.getSelection()?.selectAllChildren(words));
      const quote = await screen.findByRole("button", { name: /^Quote reply/ });
      act(() => quote.focus());
      expect(screen.getByTestId(itemId(item))).toBeTruthy();
      await page.user.click(quote);
      const box = await replyBox(item);
      await waitFor(() => expect(box.value).toContain(`> ${words.textContent}`));
      expect(document.activeElement).toBe(box);
    } finally {
      page.unmount();
    }
  });

  test(`${HOST} · a sent thread goes though its words were pressed before the answer · ${kind}`, async () => {
    serveThreads();
    const item = threadItem(kind);
    const saved = Promise.withResolvers<ReturnType<typeof comment>>();
    const sent = answerThreadSends(() => saved.promise);
    const page = drawList([item]);
    try {
      await keepReadThread(page, item, []);
      await page.user.click(
        itemView(item).getByRole("button", { name: kind === "ask" ? "Reply" : "Send" })
      );
      await waitFor(() => expect(sent()).toBe(1));
      await page.user.pointer({ keys: "[MouseLeft]", target: await rowWords(item) });
      expect(screen.getByTestId(itemId(item))).toBeTruthy();
      await act(async () => saved.resolve({ ...comment("saved-reply"), body: BODY }));
      await waitFor(() => expect(screen.queryByTestId(itemId(item))).toBeNull());
      expect(document.activeElement).toBe(waitingHeading());
    } finally {
      page.unmount();
    }
  });

  test(`${HOST} · words typed after a send keep the thread · ${kind}`, async () => {
    serveThreads();
    const item = threadItem(kind);
    answerThreadSends(async () => ({ ...comment("saved-reply"), body: BODY }));
    const page = drawList([item]);
    try {
      const box = await replyBox(item);
      await writeDraft(page.user, box);
      await page.user.keyboard("{Control>}{Enter}{/Control}");
      await waitFor(() => expect(box.value).toBe(""));
      await waitFor(() => expect(box).not.toHaveAttribute("aria-disabled"));
      expect(document.activeElement).toBe(box);
      await page.user.keyboard("One more thing");
      page.move([]);
      expect(await replyBox(item)).toBe(box);
      expect(box.value).toBe("One more thing");
      expect(document.activeElement).toBe(box);
    } finally {
      page.unmount();
    }
  });

  test(`${HOST} · a thread goes when Retry sends its refused reply · ${kind}`, async () => {
    serveThreads();
    const item = threadItem(kind);
    let refuse = true;
    const sent = answerThreadSends(async () => {
      if (refuse) throw REFUSAL;
      return { ...comment("saved-reply"), body: BODY };
    });
    const page = drawList([item]);
    try {
      await keepReadThread(page, item, []);
      await page.user.click(
        itemView(item).getByRole("button", { name: kind === "ask" ? "Reply" : "Send" })
      );
      const retry = await itemView(item).findByRole("button", { name: "Retry" });
      expect(sent()).toBe(1);
      refuse = false;
      await page.user.click(retry);
      await waitFor(() => expect(screen.queryByTestId(itemId(item))).toBeNull());
      expect(sent()).toBe(2);
      expect(document.activeElement).toBe(waitingHeading());
    } finally {
      page.unmount();
    }
  });
}

test(`${HOST} · a thread goes when Retry sends the ask reply that a reload interrupted`, async () => {
  serveThreads();
  const item = threadItem("ask");
  const sends = answerIssueComments().mockImplementation(() => new Promise(() => {}));
  spies.push(sends);
  const before = signedInAsReader(newQueryClient());
  const interrupted = drawList([item], before);
  await writeDraft(interrupted.user, await replyBox(item));
  await interrupted.user.click(itemView(item).getByRole("button", { name: "Reply" }));
  await waitFor(() => expect(sends).toHaveBeenCalledTimes(1));
  const key = sends.mock.calls[0]?.[2].key ?? "";
  const kept = keptWriteOf(key);
  interrupted.unmount();
  writesOf(before).clear();

  const { client, writes } = reloadWith(key, kept);
  const page = drawList([item], client);
  try {
    const retry = await itemView(item).findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    page.move([]);
    expect(screen.getByTestId(itemId(item))).toBeTruthy();
    sends.mockResolvedValue({ ...comment("saved-reply"), body: BODY });
    await page.user.click(retry);
    await waitFor(() => expect(sends).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByTestId(itemId(item))).toBeNull());
    expect(document.activeElement).toBe(waitingHeading());
  } finally {
    page.unmount();
    writes.clear();
  }
});

test(`${HOST} · an ask reply that a reload interrupted and that lands by itself leaves the reader in the row`, async () => {
  serveThreads();
  const item = threadItem("ask");
  const sends = answerIssueComments().mockImplementation(() => new Promise(() => {}));
  spies.push(sends);
  const before = signedInAsReader(newQueryClient());
  const interrupted = drawList([item], before);
  await writeDraft(interrupted.user, await replyBox(item));
  await interrupted.user.click(itemView(item).getByRole("button", { name: "Reply" }));
  await waitFor(() => expect(sends).toHaveBeenCalledTimes(1));
  const key = sends.mock.calls[0]?.[2].key ?? "";
  const kept = keptWriteOf(key);
  interrupted.unmount();
  writesOf(before).clear();

  const landing = Promise.withResolvers<Comment>();
  sends.mockImplementation(() => landing.promise);
  const { client, writes } = reloadWith(key, kept, 0);
  const page = drawList([item], client);
  try {
    await waitFor(() => expect(sends).toHaveBeenCalledTimes(2));
    const editor = await replyBox(item);
    act(() => editor.focus());
    page.move([]);
    await act(async () => landing.resolve({ ...comment("saved-reply"), body: BODY }));
    await waitFor(() => expect(writes.rows()).toEqual([]));
    await afterFrameAndTasks();
    expect((await replyBox(item)).value).toBe("");
    expect(document.activeElement).toBe(editor);
  } finally {
    page.unmount();
    writes.clear();
  }
});

function answerThreadSends(answer: () => Promise<ReturnType<typeof comment>>): () => number {
  const asks = answerIssueComments().mockImplementation(answer);
  const comments = spyOn(api, "createComment").mockImplementation(answer);
  const messages = spyOn(api, "createMessage").mockImplementation(async () => {
    await answer();
    return message("saved-reply");
  });
  spies.push(asks, comments, messages);
  return () => asks.mock.calls.length + comments.mock.calls.length + messages.mock.calls.length;
}

for (const kind of ["comment", "message"] as const) {
  test(`${HOST} · the root is deleted · ${kind} · typed`, async () => {
    serveThreads();
    const item = threadItem(kind);
    const client = signedInAsReader(newQueryClient());
    const page = drawList([item], client);
    try {
      await writeDraft(page.user, await replyBox(item));
      const deleted = { body: "", deleted_at: REPLY_AT, deleted_by: AUTHOR };
      await act(async () => {
        if (kind === "comment") {
          client.setQueryData(["comment", item.id], {
            comment: { ...comment(item.id), ...deleted },
            replies: [],
          });
        } else {
          client.setQueryData(["issue-message", ISSUE.key, item.id], {
            message: { ...message(item.id), ...deleted },
            replies: [],
          });
        }
      });
      expect((await itemView(item).findByRole("status")).textContent).toContain(BODY);
      expect(itemView(item).queryByRole("textbox", { name: "Reply" })).toBeNull();
      const discard = itemView(item).getByRole("button", { name: "Discard my draft" });
      await page.user.click(discard);
      expect(discard.isConnected).toBe(false);
      await afterFrameAndTasks();
      expect(screen.getByTestId(itemId(item)).contains(document.activeElement)).toBe(true);
    } finally {
      disarm();
      page.unmount();
    }
  });

  for (const held of HELD) {
    test(`${HOST} · the page reloaded, then back · ${kind} · ${held}`, async () => {
      serveThreads();
      const item = threadItem(kind);
      const client = signedInAsReader(newQueryClient());
      await refuseOrStop(client, item, kind, held);
      const page = drawList([item], client);
      try {
        const field = await replyBox(item);
        if (held !== "stopped") await writeDraft(page.user, field);
        if (held === "refused") {
          await page.user.click(itemView(item).getByRole("button", { name: "Send" }));
          await itemView(item).findByText(REFUSED_NOTE);
        }
        const element = screen.getByTestId(itemId(item));
        expect(heldIn(element)).toEqual(expectedBack(held));
        page.reload();
        await replyBox(item);
        expect(heldIn(screen.getByTestId(itemId(item)))).toEqual(expectedBack(held));
      } finally {
        page.unmount();
      }
    });
  }
}

async function refuseOrStop(
  client: QueryClient,
  item: Thread,
  kind: "comment" | "message",
  held: Held
): Promise<void> {
  const createComment = spyOn(api, "createComment");
  const createMessage = spyOn(api, "createMessage");
  spies.push(createComment, createMessage);
  if (held === "stopped") {
    const request = sentRequest(
      BODY,
      { actor: AUTHOR, excerpt: "", id: item.id, parentKind: kind },
      { owner: { issueKey: ISSUE.key, kind: "issue" } }
    );
    await stopSend(client, replySendKey(item.id), request, [createComment, createMessage]);
  }
  createComment.mockRejectedValue(REFUSAL);
  createMessage.mockRejectedValue(REFUSAL);
}

test(`${HOST} · the page reloaded, then back · ask · typed`, async () => {
  serveThreads();
  const item = threadItem("ask");
  const page = drawList([item]);
  try {
    await writeDraft(page.user, await replyBox(item));
    page.reload();
    expect((await replyBox(item)).value).toBe(BODY);
  } finally {
    page.unmount();
  }
});

test(`${HOST} · the ask opens again, then settles · typed`, async () => {
  serveThreads();
  const item = threadItem("ask");
  const client = signedInAsReader(newQueryClient());
  const page = drawList([item], client);
  try {
    await writeDraft(page.user, await replyBox(item));
    await act(async () => {
      client.setQueryData(["ask-thread", item.id], askRead(ask(item.id, true)));
    });
    expect((await answerBox(item)).value).toBe("");
    expect(itemView(item).queryByRole("textbox", { name: "Reply" })).toBeNull();
    await act(async () => {
      client.setQueryData(["ask-thread", item.id], askRead(ask(item.id)));
    });
    expect((await replyBox(item)).value).toBe(BODY);
  } finally {
    page.unmount();
  }
});

test(`${HOST} · an answer stays with its ask across waiting items · typed`, async () => {
  serveThreads();
  const item = threadItem("ask");
  const sameAsk = question(item.id);
  const otherAsk = question("other-ask");
  const client = signedInAsReader(newQueryClient());
  client.setQueryData(["ask-thread", item.id], askRead(ask(item.id, true)));
  const page = drawList([sameAsk], client);
  try {
    await writeDraft(page.user, await answerBox(sameAsk));
    page.move([otherAsk]);
    expect((await answerBox(otherAsk)).value).toBe("");
    page.move([item]);
    expect((await answerBox(item)).value).toBe(BODY);
    page.move([sameAsk]);
    expect((await answerBox(sameAsk)).value).toBe(BODY);
  } finally {
    page.unmount();
  }
});
