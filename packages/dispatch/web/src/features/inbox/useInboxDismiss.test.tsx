/**
 * The Inbox's Dismiss across a reload: a press a reload ended without Dispatch's verdict is the
 * list's to say, not sent or not confirmed, with its Retry under the press's own key
 * (`useInboxDismiss`'s `kept`).
 */

import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerInboxDismisses } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type { InboxDismissResponse } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { SendInterruptedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AS_OF, renderInbox, seedInbox } from "./dismiss-fixture";
import { dismissKeptText, inboxDismissBody } from "./useInboxDismiss";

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

/** The line the list says a kept dismissal in, which holds its alert. */
async function keptLine(): Promise<HTMLElement> {
  return waitFor(() => {
    const line = document.querySelector<HTMLElement>("[data-inbox-dismiss-kept]");
    if (line === null) throw new Error("the list says nothing of a kept dismissal");
    return within(line).getByRole("alert");
  });
}

// A dismissal a reload interrupted before any request of it went out reached nothing: the
// Inbox drawn after the reload says it was not sent, as the one alert, beside one Pending changes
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
    const alert = await keptLine();
    expect(alert.querySelector("p")?.textContent).toBe(S4_DISMISS);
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
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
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
// says Dispatch has not confirmed it, as the one alert, beside one Pending changes row of the same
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
    const alert = await keptLine();
    expect(alert.querySelector("p")?.textContent).toBe(S3_DISMISS);
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(within(corner).getByText(/^Not confirmed: Threads dismissed — /)).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<InboxDismissResponse>();
    dismissed.mockImplementation(() => landed.promise);
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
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

// A kept dismissal the list made again is the list's own press in all but name while it is out:
// its row is back on the page since the reload, and a Dismiss of it then sends nothing, so the
// same change never goes a second time under a new key.
test("a kept dismissal's Retry that is out takes no Dismiss of its row", async () => {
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
    const alert = await keptLine();
    const landed = Promise.withResolvers<InboxDismissResponse>();
    dismissed.mockImplementation(() => landed.promise);
    await userEvent.setup().click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(2));
    expect(dismissed.mock.calls[1]?.[1].key).toBe(key);

    await dismissRow("reply:c1");
    expect(dismissed).toHaveBeenCalledTimes(2);

    await act(async () => landed.resolve({ dismissed: 1 } as InboxDismissResponse));
    await waitFor(() => expect(document.querySelector("[data-inbox-dismiss-kept]")).toBeNull());
    expect(dismissed).toHaveBeenCalledTimes(2);
  } finally {
    second.unmount();
    writes.clear();
  }
});
