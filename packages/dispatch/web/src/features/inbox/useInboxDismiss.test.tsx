/**
 * The Inbox's Dismiss across a reload: a press a reload ended without Dispatch's verdict is the
 * list's to say, not sent or not confirmed, with its Retry under the press's own key
 * (`useInboxDismiss`'s `kept`), and a press made while a kept one is out waits behind it and goes
 * out after it.
 */

import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerInboxDismisses } from "../../__tests__/send-answers";
import { api } from "../../__tests__/shared-api";
import { ApiError } from "../../api/client";
import type { InboxDismissResponse } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { InboxShow } from "../refs/routes";
import { replyRow } from "../threads/replies-fixture";
import { SendInterruptedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AS_OF, renderInbox, seedInbox } from "./dismiss-fixture";
import {
  dismissKeptText,
  dismissThreadRow,
  inboxDismissBody,
  useInboxDismiss,
} from "./useInboxDismiss";

// A thread row's controls are named after its subject's plain-text reading, which reads nothing
// until the lazy Markdown engine has loaded: the file loads it before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

/** What a dismissal a reload ended says after its request went out (S3), and before any did
 *  (S4), each with what its Retry does under the press's own key. */
const S3_DISMISS =
  "Dispatch has not confirmed the dismissal of 1 thread: it may have been made. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be made twice.";
const S4_DISMISS =
  "Not sent: this page was closed before the dismissal of 1 thread went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be made twice.";

/** `client` holding the two Reply rows every page of these rows lists, its reads kept as they
 *  were seeded, as `dismiss.test.tsx`'s Inbox holds them. */
function seededPage(client: QueryClient): QueryClient {
  client.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
  });
  // A kept write's landing reads every query again, the Inbox's asks among them.
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  return seedInbox(client, [replyRow("c1"), replyRow("c9")], [], restores);
}

/** Presses the Dismiss of the row `id` names, once the list draws it. */
async function dismissRow(id: string): Promise<void> {
  const control = await waitFor(() => {
    const found = document.querySelector<HTMLElement>(`[data-inbox-dismiss="${id}"]`);
    if (found === null) throw new Error(`the list draws no Dismiss of ${id}`);
    return found;
  });
  await userEvent.setup().click(control);
}

/** The line the list says a kept dismissal in (plain text at load, with no alert or status role). */
async function keptLine(): Promise<HTMLElement> {
  return waitFor(() => {
    const line = document.querySelector<HTMLElement>("[data-inbox-dismiss-kept]");
    if (line === null) throw new Error("the list says nothing of a kept dismissal");
    return line;
  });
}

// A dismissal a reload interrupted before any request of it went out reached nothing: the
// Inbox drawn after the reload says it was not sent, as plain text, beside one Pending changes
// row of the same write with no alert of its own, and its Retry makes it, which takes both away
// once it lands.
test("nothing went out: a dismissal a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry makes it", async () => {
  const dismissed = answerInboxDismisses();
  const before = seededPage(signedInClient());
  const beforeWrites = writesOf(before);
  // Another tab's sign-out holds alice's writes: Dismiss keeps its request and sends nothing.
  beforeWrites.holdFor("alice");
  const first = renderInbox(before);
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await dismissRow("reply:c1");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(dismissed).not.toHaveBeenCalled();
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
    expect(kept.carried).toBeNull();
    expect(kept.subject).toBe("dismiss:inbox");
  } finally {
    first.unmount();
    beforeWrites.clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = renderInbox(seededPage(client), "/", <PendingWritesIndicator />);
  try {
    const line = await keptLine();
    expect(line.querySelector("p")?.textContent).toBe(S4_DISMISS);
    expect(within(line).queryByRole("alert")).toBeNull();
    expect(within(line).queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(
        /^Not saved: Threads dismissed — this page was closed before it went out\./
      )
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<InboxDismissResponse>();
    dismissed.mockImplementation(() => landed.promise);
    await userEvent.setup().click(within(line).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    expect(dismissed.mock.calls[0]?.[0]).toEqual({
      seen_replies: { "reply:c1": { version: replyRow("c1").version } },
      threads: ["reply:c1"],
    });
    expect(dismissed.mock.calls[0]?.[1].key).toBe(key);
    await act(async () => landed.resolve({ dismissed: 1 } as InboxDismissResponse));
    await waitFor(() => expect(document.querySelector("[data-inbox-dismiss-kept]")).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A dismissal a reload interrupted after its request went out may have been made: the Inbox
// says Dispatch has not confirmed it, as plain text, beside one Pending changes row of the same
// write with no alert of its own, and its Retry asks again under the press's own key, which takes
// both away once it lands.
test("unknown outcome: a dismissal a reload interrupted after its request went out says Dispatch has not confirmed it beside one Pending changes row with no alert, and its Retry keeps its key", async () => {
  const dismissed = answerInboxDismisses().mockImplementation(() => new Promise<never>(() => {}));
  const before = seededPage(signedInClient());
  const first = renderInbox(before);
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await dismissRow("reply:c1");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    key = dismissed.mock.calls[0]?.[1].key ?? "";
    kept = keptWriteOf(key);
    expect(kept.carried).toBe("POST");
    expect(kept.subject).toBe("dismiss:inbox");
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = renderInbox(seededPage(client), "/", <PendingWritesIndicator />);
  try {
    const line = await keptLine();
    expect(line.querySelector("p")?.textContent).toBe(S3_DISMISS);
    expect(within(line).queryByRole("alert")).toBeNull();
    expect(within(line).queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(within(corner).getByText(/^Not confirmed: Threads dismissed — /)).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<InboxDismissResponse>();
    dismissed.mockImplementation(() => landed.promise);
    await userEvent.setup().click(within(line).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(2));
    expect(dismissed.mock.calls[1]?.[1].key).toBe(key);
    await act(async () => landed.resolve({ dismissed: 1 } as InboxDismissResponse));
    await waitFor(() => expect(document.querySelector("[data-inbox-dismiss-kept]")).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A Retry pressed on the list's own kept dismissal is a press in the page: where Dispatch refuses
// it, the list keeps its line of the dismissal, which says Dispatch's refusal as the one alert,
// while Pending changes still names the write with no alert of its own (b-c-refused-retry).
test("a kept dismissal's refused own Retry is the list's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const dismissed = answerInboxDismisses().mockImplementation(() => new Promise<never>(() => {}));
  const before = seededPage(signedInClient());
  const first = renderInbox(before);
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await dismissRow("reply:c1");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    key = dismissed.mock.calls[0]?.[1].key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = renderInbox(seededPage(client), "/", <PendingWritesIndicator />);
  try {
    const line = await keptLine();
    expect(line.querySelector("p")?.textContent).toBe(S3_DISMISS);
    expect(screen.queryByRole("alert")).toBeNull();
    const refused = Promise.withResolvers<never>();
    dismissed.mockImplementation(() => refused.promise);
    await userEvent.setup().click(within(line).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(2));
    const words = "these threads cannot be dismissed";
    await act(async () => {
      refused.reject(new ApiError(422, { code: "DISMISS_INVALID", error: words }));
    });
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(await keptLine()).toContainElement(alert);
    const corner = screen.getByTestId("pending-writes");
    expect(corner).not.toContainElement(alert);
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(within(corner).getByText(`Not saved: Threads dismissed — ${words}`)).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

// The paged Dismissed view's Select all moves back every thread its narrowing holds and names no
// row (`dismissPick`), so a reload leaves the page no count to say: it says every selected thread.
test("nothing went out: a Move to Inbox under the narrowing a reload interrupted says Not sent of every selected thread", () => {
  expect(
    dismissKeptText(inboxDismissBody({ filters: {}, restore: true, through: AS_OF }), {
      method: "POST",
      refusal: new SendInterruptedError(),
    })
  ).toBe(
    "Not sent: this page was closed before the move of every selected thread back to the Inbox went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be made twice."
  );
});

/** `useInboxDismiss` of `show` over `client`, as the list draws it. */
function renderDismissOver(client: QueryClient, show: InboxShow = "inbox") {
  return renderHook(() => useInboxDismiss({ show }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
}

// A kept dismissal that is out holds no press of the list: after a reload that made one again on
// its own, a Dismiss of another thread is the reader's own press, kept in this tab. It waits
// behind the kept one in the one line every dismissal goes out in, its rows pending meanwhile,
// and goes out once the kept one lands, so nothing the reader pressed is dropped.
test("a Dismiss of another thread while a kept dismissal is out waits behind it with its rows pending, and goes out once the kept one lands", async () => {
  const dismissed = answerInboxDismisses().mockImplementation(() => new Promise<never>(() => {}));
  const before = seededPage(signedInClient());
  const first = renderInbox(before);
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await dismissRow("reply:c1");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    key = dismissed.mock.calls[0]?.[1].key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  // Page 2, a moment after the press: the reload makes the kept dismissal again on its own, and
  // Dispatch is slow to answer it.
  const keptLanded = Promise.withResolvers<InboxDismissResponse>();
  dismissed.mockImplementation(() => keptLanded.promise);
  window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
  const client = seededPage(signedInClient());
  const writes = writesOf(client);
  writes.resume("alice");
  const hook = renderDismissOver(client);
  try {
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(2));
    expect(dismissed.mock.calls[1]?.[1].key).toBe(key);
    expect(writes.rows()).toMatchObject([{ key, resumed: true, status: "sending" }]);

    const pressLanded = Promise.withResolvers<InboxDismissResponse>();
    dismissed.mockImplementation(() => pressLanded.promise);
    const press = dismissThreadRow(replyRow("c9"));
    await act(async () => hook.result.current.submit({ rows: [press] }));
    expect(hook.result.current.pending).toEqual(new Set(["reply:c9"]));
    // The press is kept in this tab and waits its turn: nothing of it goes out while the kept
    // dismissal is out.
    await waitFor(() =>
      expect(writes.rows()).toMatchObject([
        { key, status: "sending" },
        { sent: false, status: "queued", subject: "dismiss:inbox" },
      ])
    );
    expect(dismissed).toHaveBeenCalledTimes(2);

    await act(async () => keptLanded.resolve({ dismissed: 1 } as InboxDismissResponse));
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(3));
    // Kept first, then the press, under a key of its own.
    expect(dismissed.mock.calls.slice(1).map(([body]) => body)).toEqual([
      inboxDismissBody({ rows: [dismissThreadRow(replyRow("c1"))] }),
      inboxDismissBody({ rows: [press] }),
    ]);
    expect(dismissed.mock.calls[2]?.[1].key).not.toBe(key);
    expect(hook.result.current.pending).toEqual(new Set(["reply:c9"]));

    await act(async () => pressLanded.resolve({ dismissed: 1 } as InboxDismissResponse));
    await waitFor(() => expect(hook.result.current.pending.size).toBe(0));
    expect(dismissed).toHaveBeenCalledTimes(3);
    expect(writes.rows()).toEqual([]);
  } finally {
    hook.unmount();
    writes.clear();
  }
});

test("Done takes up a reload-kept move back under its stored subject and retries its own key", async () => {
  const dismissed = answerInboxDismisses();
  const before = seededPage(signedInClient());
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = renderDismissOver(before, "done");
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await act(async () =>
      first.result.current.submit({ restore: true, rows: [dismissThreadRow(replyRow("c1"))] })
    );
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(dismissed).not.toHaveBeenCalled();
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
    expect(kept.carried).toBeNull();
    expect(kept.subject).toBe("dismiss:dismissed");
  } finally {
    first.unmount();
    beforeWrites.clear();
  }

  const { client, writes } = reloadWith(key, kept);
  seededPage(client);
  const second = renderDismissOver(client, "done");
  try {
    await waitFor(() => expect(second.result.current.kept).toBeDefined());
    expect(second.result.current.kept?.note).toContain("the move of 1 thread back to the Inbox");
    const landed = Promise.withResolvers<InboxDismissResponse>();
    dismissed.mockImplementation(() => landed.promise);
    await act(async () => second.result.current.kept?.retry());
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    expect(dismissed.mock.calls[0]?.[0]).toEqual({ restore: true, threads: ["reply:c1"] });
    expect(dismissed.mock.calls[0]?.[1].key).toBe(key);
    await act(async () => landed.resolve({ dismissed: 1 } as InboxDismissResponse));
    await waitFor(() => expect(second.result.current.kept).toBeUndefined());
    expect(writes.rows()).toEqual([]);
  } finally {
    second.unmount();
    writes.clear();
  }
});
