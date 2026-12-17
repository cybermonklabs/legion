/**
 * The Inbox's **Mute**: the named Dismiss body sent to `POST /api/v1/me/inbox/mute`, from a thread
 * row's own control and from `m`, and the Dismissed view's **Muted** mark on a row its reader
 * muted.
 */

import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { answerInboxDismisses, answerInboxMutes } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import { dismissedThreadsQuery } from "../../api/queries";
import type { InboxDismissResponse, InboxRow, MyReplyRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { appKeymap } from "../shell/keymap";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { SendInterruptedError } from "../writes/keyed-write";
import { renderInbox, seedInbox, threadsRead } from "./dismiss-fixture";
import { issueAsk } from "./inbox-fixture";
import { dismissKeptText, dismissThreadRow, inboxDismissBody } from "./useInboxDismiss";

// A row's controls are named after its subject's plain-text reading, which reads nothing until
// the lazy Markdown engine has loaded.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

/** A client holding everything the Inbox reads, with `asks` open and `rows` in the Inbox's own
 *  thread read (`seedInbox`). */
function seeded(rows: readonly MyReplyRow[], asks: readonly InboxRow[] = []): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  return seedInbox(client, rows, asks, restores);
}

/** A client whose Dismissed view holds `rows` in its one loaded page. */
function seededDismissed(rows: readonly MyReplyRow[]): QueryClient {
  const client = seeded([]);
  client.setQueryData(dismissedThreadsQuery().queryKey, {
    pageParams: [undefined],
    pages: [threadsRead(rows)],
  });
  return client;
}

function rowIds(): string[] {
  return [...document.querySelectorAll("[data-inbox-row]")].map(
    (row) => row.getAttribute("data-inbox-row") ?? ""
  );
}

function rowOf(id: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-inbox-row="${id}"]`);
  if (row === null) throw new Error(`row ${id} missing`);
  return row;
}

function muteOf(id: string): HTMLElement {
  const control = document.querySelector<HTMLElement>(`[data-inbox-mute="${id}"]`);
  if (control === null) throw new Error(`${id} Mute missing`);
  return control;
}

/** The answer each press waits on, held so the list read is the one the press left behind
 *  rather than the read its landing asks for: `muted` the mute route's, `dismissed` the dismiss
 *  route's. */
function heldAnswer() {
  const answer = Promise.withResolvers<InboxDismissResponse>();
  const dismissed = answerInboxDismisses();
  dismissed.mockReturnValue(answer.promise);
  const muted = answerInboxMutes();
  muted.mockReturnValue(answer.promise);
  return { answer, dismissed, muted };
}

test("a row's Mute sends the Dismiss body to the mute route for a Reply and an Agent row and takes each out at once", async () => {
  const user = userEvent.setup();
  const { answer, dismissed, muted } = heldAnswer();
  const reply = replyRow("c1");
  const agent = plannerAgentRow();
  renderInbox(seeded([reply, agent, replyRow("c9")]));

  await waitFor(() => expect(rowIds().sort()).toEqual(["agent:message-1", "reply:c1", "reply:c9"]));
  await user.click(muteOf("reply:c1"));
  await waitFor(() => expect(rowIds()).not.toContain("reply:c1"));
  await user.click(muteOf("agent:message-1"));
  await waitFor(() => expect(rowIds()).toEqual(["reply:c9"]));

  await act(async () => {
    answer.resolve({ dismissed: 1 });
  });
  await waitFor(() => expect(muted).toHaveBeenCalledTimes(2));
  // What a Dismiss of the same row names, each row with what the page drew in it, on a route of
  // its own: the dismiss route is never asked, so no server that ignores a member it does not
  // know can turn a Mute into a Dismiss.
  expect(dismissed).not.toHaveBeenCalled();
  expect(muted.mock.calls.map(([body]): unknown => body)).toEqual(
    [reply, agent].map((row) => inboxDismissBody({ rows: [dismissThreadRow(row)] }))
  );
  expect(muted.mock.calls[1]?.[0]).toEqual({
    seen_replies: {
      "agent:message-1": { newest_reply: "reply-1", unread_replies: ["reply-1"] },
    },
    threads: ["agent:message-1"],
  });
});

test("no press both mutes and restores: a restore ends a mute rather than writing one", () => {
  expect(
    // @ts-expect-error A restore ends a mute rather than writing one: the input cannot ask for both.
    inboxDismissBody({ mute: true, restore: true, rows: [dismissThreadRow(replyRow("c1"))] })
  ).toEqual({ restore: true, threads: ["reply:c1"] });
});

// A kept press is read back from the request it was kept as. A Mute's body is a Dismiss's, so its
// path is what says it as a muting, not as a dismissal.
test("nothing went out: a Mute a reload interrupted says Not sent of the muting, a Dismiss of the dismissal", () => {
  const body = inboxDismissBody({ mute: true, rows: [dismissThreadRow(replyRow("c1"))] });
  const kept = (path: string) => ({
    method: "POST" as const,
    path,
    refusal: new SendInterruptedError(),
  });
  expect(dismissKeptText(body, kept("/api/v1/me/inbox/mute"))).toStartWith(
    "Not sent: this page was closed before the muting of 1 thread went out."
  );
  expect(dismissKeptText(body, kept("/api/v1/me/inbox/dismiss"))).toStartWith(
    "Not sent: this page was closed before the dismissal of 1 thread went out."
  );
});

test("a refused Mute puts the row back where it stood and says it could not mute it", async () => {
  const user = userEvent.setup();
  const muted = answerInboxMutes();
  muted.mockRejectedValue(new ApiError(404, { error: "not found" }));
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(muteOf("reply:c1"));

  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toBe("Could not mute 1 thread: not found.");
  expect(rowIds()).toEqual(["reply:c1", "reply:c9"]);
});

test("`m` mutes the thread row in hand and does nothing on an ask", async () => {
  const user = userEvent.setup();
  const { answer, muted } = heldAnswer();
  const ask = issueAsk({ id: "ask-1", question: "Which approach?" });
  renderInbox(seeded([replyRow("c1")], [ask]));

  await waitFor(() => expect(rowIds()).toContain("reply:c1"));
  // The focused row is the key's hand below the reading column's width.
  act(() => rowOf("ask-1").focus());
  await user.keyboard("m");
  expect(muted).not.toHaveBeenCalled();

  act(() => rowOf("reply:c1").focus());
  await user.keyboard("m");
  await waitFor(() => expect(muted).toHaveBeenCalledTimes(1));
  expect(muted.mock.calls[0]?.[0]).toEqual({
    seen_replies: { "reply:c1": { version: replyRow("c1").version } },
    threads: ["reply:c1"],
  });
  expect(rowIds()).not.toContain("reply:c1");
  await act(async () => {
    answer.resolve({ dismissed: 1 });
  });
});

// The table of the reader's inputs reads a key by what its binding declares (`effectOf`, which
// runs nothing): in the Inbox `m` takes the row in hand out and the selection to the next row; in
// the Dismissed view the row stays where it is, drawn Muted, and so does the hand.
for (const [view, address, effect] of [
  ["the Inbox", "/", "moves the reader"],
  ["the Dismissed view", "/?show=dismissed", "moves nothing"],
] as const) {
  test(`in ${view} \`m\` reads as ${effect === "moves nothing" ? "moving nobody" : "moving the reader"}`, async () => {
    const row = replyRow("c1", { muted: false });
    renderInbox(address === "/" ? seeded([row]) : seededDismissed([row]), address);

    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    act(() => rowOf("reply:c1").focus());
    expect(appKeymap.effectOf(new KeyboardEvent("keydown", { key: "m" }))).toBe(effect);
  });
}

test("the Dismissed view marks a muted row Muted with no Mute, `m` passes it by, and its Move to Inbox sends one plain restore", async () => {
  const user = userEvent.setup();
  const { answer, dismissed, muted } = heldAnswer();
  renderInbox(
    seededDismissed([replyRow("c1", { muted: true }), replyRow("c9", { muted: false })]),
    "/?show=dismissed"
  );

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  expect(within(rowOf("reply:c1")).queryByText("Muted")).not.toBeNull();
  expect(within(rowOf("reply:c9")).queryByText("Muted")).toBeNull();
  expect(rowOf("reply:c1").querySelector("[data-inbox-mute]")).toBeNull();
  expect(rowOf("reply:c9").querySelector("[data-inbox-mute]")).not.toBeNull();

  // A muted row draws no Mute, so `m` moves nothing back and mutes nothing on it.
  act(() => rowOf("reply:c1").focus());
  await user.keyboard("m");
  expect(dismissed).not.toHaveBeenCalled();
  expect(muted).not.toHaveBeenCalled();

  await user.click(
    document.querySelector<HTMLElement>('[data-inbox-dismiss="reply:c1"]') as HTMLElement
  );
  await waitFor(() => expect(rowIds()).toEqual(["reply:c9"]));
  expect(dismissed).toHaveBeenCalledTimes(1);
  expect(muted).not.toHaveBeenCalled();
  expect(dismissed.mock.calls[0]?.[0]).toEqual({ restore: true, threads: ["reply:c1"] });
  await act(async () => {
    answer.resolve({ dismissed: 1 });
  });
});

// The server mutes a dismissed row where it stands: it keeps its dismissal, and so its place in
// the Dismissed view, and gains the mute. The page draws that at once, before the answer.
for (const [how, press] of [
  [
    "its Mute",
    async (user: ReturnType<typeof userEvent.setup>) => {
      await user.click(muteOf("reply:c9"));
    },
  ],
  [
    "`m`",
    async (user: ReturnType<typeof userEvent.setup>) => {
      act(() => rowOf("reply:c9").focus());
      await user.keyboard("m");
    },
  ],
] as const) {
  test(`in the Dismissed view ${how} keeps a dismissed row there, draws it Muted at once and sends the mute route`, async () => {
    const user = userEvent.setup();
    const { answer, dismissed, muted } = heldAnswer();
    const row = replyRow("c9", { muted: false });
    renderInbox(seededDismissed([replyRow("c1", { muted: true }), row]), "/?show=dismissed");

    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
    await press(user);
    await waitFor(() => expect(within(rowOf("reply:c9")).queryByText("Muted")).not.toBeNull());
    expect(rowIds()).toEqual(["reply:c1", "reply:c9"]);
    expect(rowOf("reply:c9").querySelector("[data-inbox-mute]")).toBeNull();
    expect(muted).toHaveBeenCalledTimes(1);
    expect(muted.mock.calls[0]?.[0]).toEqual({
      seen_replies: { "reply:c9": { version: row.version } },
      threads: ["reply:c9"],
    });
    expect(dismissed).not.toHaveBeenCalled();
    await act(async () => {
      answer.resolve({ dismissed: 1 });
    });
  });
}

test("a refused Mute in the Dismissed view draws the row unmuted again and says it could not mute it", async () => {
  const user = userEvent.setup();
  const muted = answerInboxMutes();
  muted.mockRejectedValue(new ApiError(404, { error: "not found" }));
  renderInbox(seededDismissed([replyRow("c9", { muted: false })]), "/?show=dismissed");

  await waitFor(() => expect(rowIds()).toEqual(["reply:c9"]));
  await user.click(muteOf("reply:c9"));

  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toBe("Could not mute 1 thread: not found.");
  expect(rowIds()).toEqual(["reply:c9"]);
  expect(within(rowOf("reply:c9")).queryByText("Muted")).toBeNull();
  expect(rowOf("reply:c9").querySelector("[data-inbox-mute]")).not.toBeNull();
});
