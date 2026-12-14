import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { holdNotifications } from "../../__tests__/commits";
import { displayTree } from "../../__tests__/display-trees";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import type { CommentWithTrees, DispatchEvent } from "../../api/types";
import { conversationItemId, eventItemId, pinnedItemMarker } from "../issue/pins";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { historyLogKey } from "./history-log";
import { IssuePins } from "./IssuePins";
import { DetailsHold, MarginSlotProvider } from "./margin-slot";
import { framesByHand } from "./outline-fixtures";
import { CONTROL_LABELS } from "./page-words";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

/** The reader's Pinned list (`IssuePins`), drawn over the reads it shares with the outline. */

const KEY = "CORE-1";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A pin's line is read as its row in the outline reads it: from the first block of the server's
// reading of its record, so a pinned block quote of two paragraphs is drawn by the first.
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
  // Every read the list shares with the outline holds its answer, fresh until an event says
  // otherwise, so none is asked for again.
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueCommentsQuery(KEY).queryKey, [comment]);
  client.setQueryData(issueMessagesQuery(KEY).queryKey, []);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <IssuePins
          dismissed={[pinnedItemMarker(conversationItemId("comment", id))]}
          issueKey={KEY}
          openingReads={new Set()}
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

test("the history commit draws a pinned answer while Development is still pending", async () => {
  await onFakeClock(async () => {
    const event = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-11-05T01:00:00Z",
      id: 1,
      issue_key: KEY,
      payload: {},
      seq: 1,
      type: "issue.created",
    } as DispatchEvent;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["agents"], []);
    const hold = new DetailsHold();
    const frames = framesByHand();
    const log = Promise.withResolvers<DispatchEvent[]>();
    const rows = Promise.withResolvers<void>();
    const pinned = Promise.withResolvers<DispatchEvent[]>();
    const getIssueEvents = spyOn(api, "getIssueEvents").mockReturnValue(pinned.promise);
    const stop = hold.subscribeReads(() => {
      const opening = hold.held().opening;
      if (opening?.drawn !== 0 || !opening.readsReady) return;
      hold.holdRead(opening, "rows", rows.promise);
      hold.holdRead(
        opening,
        "history",
        log.promise.then((events) => {
          client.setQueryData(historyLogKey(KEY), { pageParams: [null], pages: [events] });
        })
      );
    });
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <MarginSlotProvider held={{ hold, issue: KEY }}>
            <IssuePins
              dismissed={[pinnedItemMarker(eventItemId(event))]}
              issueKey={KEY}
              openingReads={new Set()}
            />
          </MarginSlotProvider>
        </MemoryRouter>
      </QueryClientProvider>
    );
    const notifications = holdNotifications();
    try {
      expect(getIssueEvents).not.toHaveBeenCalled();
      act(() => hold.setOpen(KEY, true, "reader", true));
      await frames.run();
      await tick(0);
      expect(hold.held().opening?.drawn).toBe(0);
      expect(view.queryByText("Issue created")).toBeNull();
      expect(getIssueEvents).toHaveBeenCalledTimes(1);
      expect(getIssueEvents).toHaveBeenCalledWith(KEY, { ids: String(event.id) });
      await act(async () => {
        pinned.resolve([]);
        log.resolve([event]);
      });
      expect(hold.held().opening?.drawn).toBe(1);
      expect(notifications.held()).toBeGreaterThan(0);
      expect(hold.held().opening?.rows).toBe(false);
      expect(hold.held().opening?.history).toBe(true);
      expect(view.getByText(/Issue created/)).toBeVisible();
      expect(getIssueEvents, "Pinned repeated its opening event read").toHaveBeenCalledTimes(1);
    } finally {
      act(() => hold.setOpen(KEY, false));
      stop();
      notifications.tell();
      view.unmount();
      client.clear();
      getIssueEvents.mockRestore();
      frames.restore();
    }
  });
});

// A pinned event's words are drawn by the history's commit, never in a commit of their own
// before it: its read by id can answer, and TanStack can tell the list, while the log is out.
test("a pinned event whose read answers before the history's draws its words in the history commit", async () => {
  await onFakeClock(async () => {
    const event = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-11-05T01:00:00Z",
      id: 1,
      issue_key: KEY,
      payload: {},
      seq: 1,
      type: "issue.created",
    } as DispatchEvent;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["agents"], []);
    const hold = new DetailsHold();
    const frames = framesByHand();
    const log = Promise.withResolvers<DispatchEvent[]>();
    const pinned = Promise.withResolvers<DispatchEvent[]>();
    const getIssueEvents = spyOn(api, "getIssueEvents").mockReturnValue(pinned.promise);
    const stop = hold.subscribeReads(() => {
      const opening = hold.held().opening;
      if (opening?.drawn !== 0 || !opening.readsReady) return;
      hold.holdRead(
        opening,
        "history",
        log.promise.then((events) => {
          client.setQueryData(historyLogKey(KEY), { pageParams: [null], pages: [events] });
        }),
        true
      );
    });
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <MarginSlotProvider held={{ hold, issue: KEY }}>
            <IssuePins
              dismissed={[pinnedItemMarker(eventItemId(event))]}
              issueKey={KEY}
              openingReads={new Set()}
            />
          </MarginSlotProvider>
        </MemoryRouter>
      </QueryClientProvider>
    );
    const notifications = holdNotifications();
    try {
      act(() => hold.setOpen(KEY, true, "reader", true));
      await frames.run();
      await tick(0);
      expect(getIssueEvents).toHaveBeenCalledWith(KEY, { ids: String(event.id) });
      await act(async () => pinned.resolve([event]));
      notifications.tell();
      await tick(0);
      expect(hold.held().opening?.history).toBe(false);
      expect(
        view.queryByText(/Issue created/),
        "the pin drew its words before the history"
      ).toBeNull();
      await act(async () => log.resolve([]));
      await frames.run();
      await tick(0);
      await frames.run();
      expect(hold.held().opening?.history).toBe(true);
      expect(view.getByText(/Issue created/)).toBeVisible();
    } finally {
      act(() => hold.setOpen(KEY, false));
      stop();
      notifications.tell();
      view.unmount();
      client.clear();
      getIssueEvents.mockRestore();
      frames.restore();
    }
  });
});
