import { beforeAll, expect, spyOn, test } from "bun:test";
import type { CommentWithTrees, DispatchEvent } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { ApiError, api } from "../../api/client";
import { lostConnectionReads } from "../../api/event-refresh";
import { issueAsksQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { conversationItemId, eventItemId, pinnedItemMarker } from "../issue/pins";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { historyLogKey } from "./history-log";
import { IssuePins } from "./IssuePins";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { SHOW_MORE } from "./show-more-fixture";
import { issueCommentsQuery } from "./useIssueTree";

const KEY = "CORE-1";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("a pinned comment that quotes two paragraphs is drawn by the first paragraph's words", () => {
  const id = "4a7c2e19-8b3d-4f60-a5e1-6c9d0b2f3e47";
  const body = "> Yes\n>\n> Keep the old page.";
  const comment: CommentWithTrees = {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    body_tree: displayTree(body),
    created_at: "2026-11-05T01:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueCommentsQuery(KEY).queryKey, [comment]);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssuePins
          dismissed={[pinnedItemMarker(conversationItemId("comment", id))]}
          issueKey={KEY}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const pins = view.getByRole("region", { name: CONTROL_LABELS.pinned });
    expect(
      within(pins).getByRole("link").textContent,
      "the pin is not drawn by its quote's first paragraph"
    ).toBe("Yes");
  } finally {
    view.unmount();
  }
});

test("a pin of an event its reader may no longer see draws no words of it and says so", () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueCommentsQuery(KEY).queryKey, []);
  client.setQueryData(historyLogKey(KEY), {
    pageParams: [null],
    pages: [
      [
        {
          actor: { id: "dispatch", kind: "system" },
          created_at: "2026-11-05T01:00:00Z",
          id: 7,
          issue_key: KEY,
          notify: false,
          payload: {},
          seq: 3,
          type: "event.withheld",
        },
      ],
    ],
  });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssuePins dismissed={[pinnedItemMarker(eventItemId({ id: 7 }))]} issueKey={KEY} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const pins = view.getByRole("region", { name: CONTROL_LABELS.pinned });
    expect(within(pins).getByRole("link").textContent).toBe(CONTROL_LABELS.history);
    expect(pins.textContent).not.toContain("event.withheld");
    expect(within(pins).getByText(ANSWER_LINES.pin_event_withheld)).not.toBeNull();
    expect(within(pins).queryByText(ANSWER_LINES.pin_event_loading)).toBeNull();
  } finally {
    view.unmount();
  }
});

test("after the connection is lost, an event pin keeps its words and the focus on its Unpin while the history is read again, then draws what was read", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueCommentsQuery(KEY).queryKey, []);
  const updated = (title: string) =>
    ({
      actor: { id: "alice", kind: "user" },
      created_at: "2026-11-05T01:00:00Z",
      id: 7,
      issue_key: KEY,
      notify: false,
      payload: { changed: ["title"], title },
      seq: 3,
      type: "issue.updated",
    }) as unknown as DispatchEvent;
  client.setQueryData(historyLogKey(KEY), { pageParams: [null], pages: [[updated("Before")]] });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssuePins dismissed={[pinnedItemMarker(eventItemId({ id: 7 }))]} issueKey={KEY} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const again = Promise.withResolvers<void>();
  try {
    const pins = view.getByRole("region", { name: CONTROL_LABELS.pinned });
    const words = () => pins.querySelector("[data-node-words]")?.textContent ?? null;
    expect(words()).toContain("Issue updated");
    const unpin = within(pins).getByRole("button", { name: CONTROL_LABELS.unpin });
    const user = userEvent.setup();
    await user.tab();
    await user.tab();
    expect(unpin).toHaveFocus();

    const before = words();
    let asked = 0;
    let history: Promise<unknown> = Promise.resolve();
    act(() => {
      refreshQueries(client, lostConnectionReads);
      history = client.fetchInfiniteQuery({
        initialPageParam: null,
        queryFn: async () => {
          asked += 1;
          await again.promise;
          return [updated("After")];
        },
        queryKey: historyLogKey(KEY),
      });
    });
    await waitFor(() => expect(asked).toBe(1));
    expect(words()).toBe(before);
    expect(within(pins).queryByText(ANSWER_LINES.pin_event_loading)).toBeNull();
    expect(within(pins).queryByText(ANSWER_LINES.pin_event_withheld)).toBeNull();
    expect(unpin).toHaveFocus();

    await act(async () => {
      again.resolve();
      await history;
    });
    await waitFor(() => expect(words()).toContain("Issue updated"));
    expect(within(pins).queryByText(ANSWER_LINES.pin_event_loading)).toBeNull();
    expect(unpin).toHaveFocus();
  } finally {
    again.resolve();
    view.unmount();
  }
});

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
test.each([
  ["is refused", new ApiError(403, { code: "FORBIDDEN", error: "forbidden" })],
  ["gets no answer", new Error("the batch of event 51 gets no answer")],
] as const)(
  "after the connection is lost, one batch of event pins that %s leaves every pin its words",
  async (_ending, failure) => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
=======
test("after the connection is lost, one refused batch of event pins leaves the other pins' words, and its own pin keeps its Unpin", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueCommentsQuery(KEY).queryKey, []);
  const updated = (id: number) =>
    ({
      actor: { id: "alice", kind: "user" },
      created_at: "2026-11-05T01:00:00Z",
      id,
      issue_key: KEY,
      notify: false,
      payload: { changed: ["title"], title: `Title ${id}` },
      seq: id,
      type: "issue.updated",
    }) as unknown as DispatchEvent;
  const log = { pageParams: [null], pages: [[updated(100)]] };
  client.setQueryData(historyLogKey(KEY), log);
  const gap = { lost: false };
  const reads = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
    const asked = (options?.ids ?? "").split(",").map(Number);
    if (gap.lost && asked.includes(51)) throw new Error("the batch of event 51 is refused");
    return asked.map(updated);
  });
  const ids = Array.from({ length: 51 }, (_, index) => index + 1);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssuePins
          dismissed={ids.map((id) => pinnedItemMarker(eventItemId({ id })))}
          issueKey={KEY}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const pins = view.getByRole("region", { name: CONTROL_LABELS.pinned });
    const worded = () => pins.querySelectorAll("[data-node-words]").length;
    await waitFor(() => expect(worded()).toBe(20));

    act(() => {
      gap.lost = true;
      refreshQueries(client, lostConnectionReads);
      client.setQueryData(historyLogKey(KEY), log);
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
    });
    client.setQueryData(issueAsksQuery(KEY).queryKey, []);
    client.setQueryData(issueCommentsQuery(KEY).queryKey, []);
    client.setQueryData(issueMessagesQuery(KEY).queryKey, []);
    const updated = (id: number) =>
      ({
        actor: { id: "alice", kind: "user" },
        created_at: "2026-11-05T01:00:00Z",
        id,
        issue_key: KEY,
        notify: false,
        payload: { changed: ["title"], title: `Title ${id}` },
        seq: id,
        type: "issue.updated",
      }) as unknown as DispatchEvent;
    const log = { pageParams: [null], pages: [[updated(100)]] };
    client.setQueryData(historyLogKey(KEY), log);
    const gap = { lost: false };
    const reads = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
      const asked = (options?.ids ?? "").split(",").map(Number);
      if (gap.lost && asked.includes(51)) throw failure;
      return asked.map(updated);
    });
    const ids = Array.from({ length: 51 }, (_, index) => index + 1);
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <IssuePins
            dismissed={ids.map((id) => pinnedItemMarker(eventItemId({ id })))}
            issueKey={KEY}
          />
        </MemoryRouter>
      </QueryClientProvider>
    );
    try {
      const pins = view.getByRole("region", { name: CONTROL_LABELS.pinned });
      const worded = () => pins.querySelectorAll("[data-node-words]").length;
      await waitFor(() => expect(worded()).toBe(20));

      const readsBefore = reads.mock.calls.length;
      act(() => {
        gap.lost = true;
        refreshQueries(client, lostConnectionReads);
        client.setQueryData(historyLogKey(KEY), log);
      });
      expect(worded(), "the gap took the words read before").toBe(20);
      await waitFor(() => expect(reads.mock.calls.length).toBe(readsBefore + 2));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(worded(), "one batch blanked the pins of the batch that answered").toBe(20);
      expect(within(pins).queryByText(ANSWER_LINES.pin_event_loading)).toBeNull();
      const user = userEvent.setup();
      await user.click(within(pins).getByRole("button", { name: SHOW_MORE }));
      await user.click(within(pins).getByRole("button", { name: SHOW_MORE }));
      const last = pins.querySelector(`[data-pin="${eventItemId({ id: 51 })}"]`);
      if (!(last instanceof HTMLElement)) throw new Error("the pin of event 51 is not drawn");
      expect(worded()).toBe(51);
      expect(last.querySelector("[data-node-words]")).not.toBeNull();
      expect(within(last).queryByText(ANSWER_LINES.pin_event_withheld)).toBeNull();
      expect(within(last).getByRole("button", { name: CONTROL_LABELS.unpin })).not.toBeNull();
    } finally {
      view.unmount();
      reads.mockRestore();
    }
  }
);

test("an event pin the history does not hold says that its reader may no longer see it, and a pin of no event says nothing", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(historyLogKey(KEY), { pageParams: [null], pages: [[]] });
  const reads = spyOn(api, "getIssueEvents").mockResolvedValue([
    {
      actor: { id: "dispatch", kind: "system" },
      created_at: "2026-11-05T01:00:00Z",
      id: 7,
      issue_key: KEY,
      notify: false,
      payload: {},
      seq: 3,
      type: "event.withheld",
    },
  ] as unknown as DispatchEvent[]);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssuePins
          dismissed={[7, 8].map((id) => pinnedItemMarker(eventItemId({ id })))}
          issueKey={KEY}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const pin = (id: number) => {
      const row = view.container.querySelector(`[data-pin="${eventItemId({ id })}"]`);
      if (!(row instanceof HTMLElement)) throw new Error(`the pin of event ${id} is not drawn`);
      return within(row);
    };
    await waitFor(() => expect(pin(7).queryByText(ANSWER_LINES.pin_event_loading)).toBeNull());
    expect(pin(7).queryByText(ANSWER_LINES.pin_event_withheld)).not.toBeNull();
    expect(pin(8).queryByText(ANSWER_LINES.pin_event_withheld)).toBeNull();
    expect(pin(8).queryByText(ANSWER_LINES.pin_event_loading)).toBeNull();
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});
