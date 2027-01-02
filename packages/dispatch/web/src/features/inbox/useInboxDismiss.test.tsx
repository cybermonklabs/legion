import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { InboxDismissResponse } from "@legion/contracts";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { onFakeClock } from "../../__tests__/fake-clock";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { answerInboxDismisses } from "../../__tests__/send-answers";
import { KEPT_ORDERS, walkKeptRefusals } from "../../__tests__/walk-kept-refusals";
import { ApiError, api, inboxDismissRequest } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { InboxShow } from "../refs/routes";
import { agentRow, plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { SendInterruptedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { AS_OF, renderInbox, seedInbox } from "./dismiss-fixture";
import {
  dismissKeptText,
  dismissThreadRow,
  inboxDismissBody,
  offersMute,
  useInboxDismiss,
} from "./useInboxDismiss";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

const S3_DISMISS =
  "Dispatch has not confirmed the dismissal of 1 thread: it may have been made. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be made twice.";
const S4_DISMISS =
  "Not sent: this page was closed before the dismissal of 1 thread went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be made twice.";

function seededPage(client: QueryClient): QueryClient {
  client.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
  });
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  return seedInbox(client, [replyRow("c1"), replyRow("c9")], [], restores);
}

async function dismissRow(id: string): Promise<void> {
  const control = await waitFor(() => {
    const found = document.querySelector<HTMLElement>(`[data-inbox-dismiss="${id}"]`);
    if (found === null) throw new Error(`the list draws no Dismiss of ${id}`);
    return found;
  });
  await userEvent.setup().click(control);
}

async function keptLine(): Promise<HTMLElement> {
  return waitFor(() => {
    const line = document.querySelector<HTMLElement>("[data-inbox-dismiss-kept]");
    if (line === null) throw new Error("the list says nothing of a kept dismissal");
    return line;
  });
}

test("Mute is offered on an issue's thread and on an Agent conversation whose row says it is not muted, never on a row that does not say", () => {
  expect(offersMute(replyRow("c1", { muted: false }))).toBe(true);
  expect(offersMute(replyRow("ask-1", { ask_type: "question", kind: "ask", muted: false }))).toBe(
    true
  );
  expect(offersMute(replyRow("m1", { kind: "message", muted: false }))).toBe(true);
  expect(offersMute(replyRow("c2", { muted: true }))).toBe(false);
  expect(offersMute(replyRow("c3"))).toBe(false);
  expect(offersMute(agentRow("a1"))).toBe(false);
  expect(offersMute({ ...plannerAgentRow(), muted: false })).toBe(true);
  expect(offersMute({ ...plannerAgentRow(), muted: true })).toBe(false);
});

test("nothing went out: a dismissal a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry makes it", async () => {
  const dismissed = answerInboxDismisses();
  const before = seededPage(signedInClient());
  const beforeWrites = writesOf(before);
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

function renderDismissOver(client: QueryClient, show: InboxShow = "inbox") {
  return renderHook(() => useInboxDismiss({ show }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
}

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
    expect(hook.result.current.pending).toEqual(
      new Map([["reply:c9", { action: "dismiss", takesRow: true }]])
    );
    await waitFor(() =>
      expect(writes.rows()).toMatchObject([
        { key, status: "sending" },
        { sent: false, status: "queued", subject: "dismiss:inbox" },
      ])
    );
    expect(dismissed).toHaveBeenCalledTimes(2);

    await act(async () => keptLanded.resolve({ dismissed: 1 } as InboxDismissResponse));
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(3));
    expect(dismissed.mock.calls.slice(1).map(([body]) => body)).toEqual([
      inboxDismissBody({ rows: [dismissThreadRow(replyRow("c1"))] }),
      inboxDismissBody({ rows: [press] }),
    ]);
    expect(dismissed.mock.calls[2]?.[1].key).not.toBe(key);
    expect(hook.result.current.pending).toEqual(
      new Map([["reply:c9", { action: "dismiss", takesRow: true }]])
    );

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
    await act(async () => second.result.current.kept?.retry?.());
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

test.each([...KEPT_ORDERS])(
  "a dismissal kept over a reload says above the list what its row in Pending changes says, sent again by $order",
  async ({ steps }) => {
    const sent = answerInboxDismisses().mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await keptBeforeReload({
      label: "Threads dismissed",
      request: inboxDismissRequest({ threads: ["reply:c1"] }),
      subject: "dismiss:inbox",
    });
    const { client, writes } = reloadWith(key, kept);
    const view = renderInbox(seededPage(client), "/", <PendingWritesIndicator />);
    try {
      await keptLine();
      await onFakeClock(() =>
        walkKeptRefusals({
          client,
          doubt: "Dispatch has not confirmed the dismissal of 1 thread: it may have been made.",
          place: () => document.querySelector<HTMLElement>("[data-inbox-dismiss-kept]"),
          sent,
          steps,
        })
      );
    } finally {
      view.unmount();
      writes.clear();
    }
  }
);
