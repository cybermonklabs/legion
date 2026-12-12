import { afterEach, expect, type Mock, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { holdNotifications } from "../../__tests__/commits";
import { graphNode } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { handoffsQuery, issueStepsQuery } from "../../api/queries";
import type { Artifact, DispatchEvent, HandoffSummary, IssueDetails } from "../../api/types";
import { specArtifact } from "../margin/margin-fixture";
import { type MarginOwner, type MarkPlacement, useMarginItems } from "../margin/useMarginItems";
import { ReferencedBy } from "../refs/ReferencedBy";
import { buildDispatchReference } from "../refs/routes";
import { TestMarginSlotProvider as MarginSlotProvider } from "./details-drawer-fixture";
import { historyLogKey } from "./history-log";
import { useHistoryReads } from "./history-reads";
import type { MarginDrawer } from "./margin-slot";
import { appClient, focusPastStaleness, restoreWindowFocus } from "./window-focus-fixture";

const OWNER: MarginOwner = { key: "CORE-1", kind: "issue" };

/** No card of the margin is placed: what is asked here is which reads go out, not where a card
 *  stands. */
const NO_PLACEMENTS: ReadonlyMap<string, MarkPlacement> = new Map();

/** The Details drawer, which the new issue page's shell hands the margin and no other page does. */
const drawer: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => {},
  setPage: () => {},
};

let restore = () => {};

afterEach(() => {
  restore();
  restore = () => {};
  restoreWindowFocus();
});

/** Every read the margin of an issue sends on its Comments tab with no pin: the inbox, the
 *  reader's state, the issue's comments and its asks (`useAnsweredAsks`). */
interface MarginReads {
  readonly getInbox: Mock<typeof api.getInbox>;
  readonly getMyState: Mock<typeof api.getMyState>;
  readonly listComments: Mock<typeof api.listComments>;
  readonly listIssueAsks: Mock<typeof api.listIssueAsks>;
}

/** Each of the margin's reads, answered empty. */
function stubMarginReads(): MarginReads {
  const reads: MarginReads = {
    getInbox: spyOn(api, "getInbox").mockResolvedValue([]),
    getMyState: spyOn(api, "getMyState").mockResolvedValue({}),
    listComments: spyOn(api, "listComments").mockResolvedValue([]),
    listIssueAsks: spyOn(api, "listIssueAsks").mockResolvedValue([]),
  };
  restore = () => {
    for (const read of Object.values(reads)) read.mockRestore();
  };
  return reads;
}

/** The decisions beside the issue's spec, answered empty: the margin reads them only while the
 *  spec is shown (`useMarginItems`' `showsDecisions`). */
function stubDecisionsRead(): Mock<typeof api.getIssueDecisions> {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries: [],
    open_questions: [],
  });
  const before = restore;
  restore = () => {
    before();
    read.mockRestore();
  };
  return read;
}

/** The margin's reads of the issue (`useMarginItems`, which reads the asks through
 *  `useAnsweredAsks`): in the Details drawer where `inDrawer` is given, as the new page's shell
 *  draws the margin, and with no drawer otherwise, as every other page draws it. Where `spec` is
 *  given, the margin is beside that document, shown, and so reads its decisions too. */
function renderMargin(client: QueryClient, inDrawer: MarginDrawer | undefined, spec?: Artifact) {
  return renderHook(
    () =>
      useMarginItems(OWNER, "comments", spec, NO_PLACEMENTS, NO_PLACEMENTS, undefined, {
        documentShown: spec !== undefined,
      }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>
          <MarginSlotProvider drawer={inDrawer}>{children}</MarginSlotProvider>
        </QueryClientProvider>
      ),
    }
  );
}

/** Waits until each read, and the decisions' read where it is given, has gone out once and every
 *  one has answered. */
async function firstAnswers(
  client: QueryClient,
  reads: MarginReads,
  decisions?: Mock<typeof api.getIssueDecisions>
): Promise<void> {
  await waitFor(() => {
    for (const read of Object.values(reads)) expect(read).toHaveBeenCalledTimes(1);
    if (decisions !== undefined) expect(decisions).toHaveBeenCalledTimes(1);
    expect(client.isFetching()).toBe(0);
  });
}

/** What the margin is beside in the cases below: no document, and the issue's spec, shown, beside
 *  which it reads the spec's decisions too. */
const BESIDE = [
  ["no document", undefined],
  ["the shown spec", specArtifact],
] as const;

// On the new issue page the outline reads the issue's asks and comments under the margin's keys
// and keeps them fresh by events (`useIssueTree.ts`), so the margin in the Details drawer holds
// them the same way: a window focus past the app's 30 s staleness reads neither again. Beside the
// shown spec it reads the decisions too, which the outline also reads under this key and keeps
// fresh by events, and the same focus reads them again no more than it reads the asks and the
// comments. The inbox and the reader's state keep the app's defaults there too, so their second
// read shows the focus was handled.
test.each(BESIDE)(
  "in Details beside %s, a focus past 30 s sends no read of the margin's asks, comments or decisions",
  async (_beside, spec) => {
    const reads = stubMarginReads();
    const decisions = spec === undefined ? undefined : stubDecisionsRead();
    const client = appClient();
    const view = renderMargin(client, drawer, spec);
    try {
      await firstAnswers(client, reads, decisions);
      await focusPastStaleness(client);
      await waitFor(() => {
        expect(reads.getInbox).toHaveBeenCalledTimes(2);
        expect(reads.getMyState).toHaveBeenCalledTimes(2);
      });
      expect(reads.listIssueAsks).toHaveBeenCalledTimes(1);
      expect(reads.listComments).toHaveBeenCalledTimes(1);
      if (decisions !== undefined) expect(decisions).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  }
);

// Every other page has no drawer, and there the margin keeps the app's defaults: the same focus
// reads the asks and the comments again, and the decisions beside the shown spec too.
test.each(BESIDE)(
  "with no drawer beside %s, a focus past 30 s reads the margin's asks, comments and decisions again",
  async (_beside, spec) => {
    const reads = stubMarginReads();
    const decisions = spec === undefined ? undefined : stubDecisionsRead();
    const client = appClient();
    const view = renderMargin(client, undefined, spec);
    try {
      await firstAnswers(client, reads, decisions);
      await focusPastStaleness(client);
      await waitFor(() => {
        expect(reads.getInbox).toHaveBeenCalledTimes(2);
        expect(reads.getMyState).toHaveBeenCalledTimes(2);
        expect(reads.listIssueAsks).toHaveBeenCalledTimes(2);
        expect(reads.listComments).toHaveBeenCalledTimes(2);
        if (decisions !== undefined) expect(decisions).toHaveBeenCalledTimes(2);
      });
    } finally {
      view.unmount();
    }
  }
);

// Referenced by takes the new page's freshness from the drawer as the margin does
// (`useNewIssuePageFreshness`), so a page with no drawer keeps the app's defaults for it too: the
// same focus reads what references the record again. In Details it reads it no second time
// (`IssueMargin.test.tsx`'s window-focus case).
test("with no drawer, a focus past 30 s reads Referenced by's list again", async () => {
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  restore = () => getReferences.mockRestore();
  const client = appClient();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginSlotProvider drawer={undefined}>
          <ReferencedBy reference={reference} />
        </MarginSlotProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => {
      expect(getReferences).toHaveBeenCalledTimes(1);
      expect(client.isFetching()).toBe(0);
    });
    await focusPastStaleness(client);
    await waitFor(() => expect(getReferences).toHaveBeenCalledTimes(2));
  } finally {
    view.unmount();
  }
});

test("activating an expired history publishes its fetching log without an idle intermediate snapshot", async () => {
  const log = Promise.withResolvers<DispatchEvent[]>();
  const getIssueEvents = spyOn(api, "getIssueEvents").mockReturnValue(log.promise);
  const client = appClient();
  const issue = { key: OWNER.key, last_seq: 0 } as IssueDetails;
  const key = historyLogKey(issue.key);
  client.setQueryData(key, { pageParams: [null], pages: [[]] });
  client.setQueryData(handoffsQuery(issue.key).queryKey, []);
  client.setQueryData(issueStepsQuery(issue.key).queryKey, { issue: issue.key, tasks: [] });
  const view = renderHook(() => useHistoryReads(issue, 0), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const owner = view.result.current;
  const snapshots: string[] = [];
  const stop = owner.subscribe(() => {
    const log = owner.getSnapshot().log;
    snapshots.push(`${log.status}:${log.fetchStatus}`);
  });
  try {
    const initial = owner.getSnapshot().log;
    expect(initial.status).toBe("success");
    expect(initial.fetchStatus).toBe("idle");
    act(() => client.removeQueries({ exact: true, queryKey: key }));
    act(() => owner.setActive(true, false));
    expect(getIssueEvents, "activation did not start the log read").toHaveBeenCalledTimes(1);
    expect(snapshots, "activation published before its observers subscribed").toEqual([
      "pending:fetching",
    ]);
    await act(async () => log.resolve([]));
    await waitFor(() => expect(snapshots.at(-1)).toBe("success:idle"));
  } finally {
    stop();
    view.unmount();
    client.clear();
    getIssueEvents.mockRestore();
  }
});

// Ordinary history updates keep TanStack's notification task. A press's opening registers its
// own promises separately, so its history commit need not wait for that scheduler.
test("the history's answers publish in TanStack's notification task, once for answers told together", async () => {
  const log = Promise.withResolvers<DispatchEvent[]>();
  const handoffs = Promise.withResolvers<HandoffSummary[]>();
  const getIssueEvents = spyOn(api, "getIssueEvents").mockReturnValue(log.promise);
  const listHandoffs = spyOn(api, "listHandoffs").mockReturnValue(handoffs.promise);
  const client = appClient();
  const issue = { key: OWNER.key, last_seq: 0 } as IssueDetails;
  const view = renderHook(() => useHistoryReads(issue, 0), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const owner = view.result.current;
  let published = 0;
  const stop = owner.subscribe(() => {
    published += 1;
  });
  try {
    act(() => owner.setActive(true, false));
    expect(getIssueEvents, "activation did not read the log").toHaveBeenCalledTimes(1);
    expect(listHandoffs, "activation did not read the handoffs").toHaveBeenCalledTimes(1);
    const activated = published;
    const held = holdNotifications();
    try {
      await act(async () => {
        log.resolve([]);
        handoffs.resolve([]);
      });
      await waitFor(() => {
        expect(client.getQueryState(historyLogKey(issue.key))?.status).toBe("success");
        expect(client.getQueryState(handoffsQuery(issue.key).queryKey)?.status).toBe("success");
      });
      expect(published, "an answer published inside the task that parsed it").toBe(activated);
    } finally {
      held.tell();
    }
    expect(published - activated, "answers told together published more than once").toBe(1);
    expect(owner.getSnapshot().log.status).toBe("success");
    expect(owner.getSnapshot().handoffs.status).toBe("success");
  } finally {
    stop();
    view.unmount();
    client.clear();
    getIssueEvents.mockRestore();
    listHandoffs.mockRestore();
  }
});

test("registered opening reads join existing promises without observer refetches", async () => {
  const log = Promise.withResolvers<DispatchEvent[]>();
  const handoffs = Promise.withResolvers<HandoffSummary[]>();
  const boundary = Promise.withResolvers<DispatchEvent[]>();
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation((_key, options) =>
    options?.after === 1 ? boundary.promise : log.promise
  );
  const listHandoffs = spyOn(api, "listHandoffs").mockReturnValue(handoffs.promise);
  const refetch = spyOn(QueryObserver.prototype, "refetch");
  const client = appClient();
  const issue = { key: OWNER.key, last_seq: 2 } as IssueDetails;
  const view = renderHook(() => useHistoryReads(issue, 1), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const owner = view.result.current;
  const opening: { read: Promise<unknown>; required: boolean | undefined }[] = [];
  const notifications = holdNotifications();
  try {
    expect(getIssueEvents).not.toHaveBeenCalled();
    expect(listHandoffs).not.toHaveBeenCalled();
    act(() => owner.setActive(true, false, (read, required) => opening.push({ read, required })));
    expect(opening.map(({ required }) => required)).toEqual([true, false, false]);
    expect(refetch, "registering readiness repeated observer fetch setup").not.toHaveBeenCalled();
    await act(async () => {
      log.resolve([]);
      boundary.resolve([]);
      handoffs.resolve([]);
      await Promise.all(opening.map(({ read }) => read));
    });
    expect(notifications.held()).toBeGreaterThan(0);
    expect(owner.getSnapshot().log.status).toBe("success");
    expect(owner.getSnapshot().handoffs.status).toBe("success");
    expect(getIssueEvents).toHaveBeenCalledTimes(2);
    expect(getIssueEvents.mock.calls.filter(([, options]) => options?.after === 1)).toHaveLength(1);
    expect(listHandoffs).toHaveBeenCalledTimes(1);
    act(() => owner.setActive(false, false));
    expect(
      client
        .getQueryCache()
        .find({ queryKey: historyLogKey(issue.key) })
        ?.isActive()
    ).toBe(false);
  } finally {
    notifications.tell();
    view.unmount();
    client.clear();
    getIssueEvents.mockRestore();
    listHandoffs.mockRestore();
    refetch.mockRestore();
  }
});
