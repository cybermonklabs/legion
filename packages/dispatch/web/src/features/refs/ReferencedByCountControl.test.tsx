import { afterEach, beforeAll, describe, expect, jest, spyOn, test } from "bun:test";
import {
  focusManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { jump, onFakeClock, settle } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { type IssuePageCountForm, primarySpec } from "../../api/issue-cache";
import { liveSocketFor } from "../../api/live-socket";
import { issuePageQuery } from "../../api/queries";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import type {
  DispatchEvent,
  GraphEdge,
  GraphReferences,
  IssueDetails,
  UserState,
} from "../../api/types";
import { IssueHeader } from "../issue/IssueHeader";
import { IssuePageReadProvider, useIssueRead } from "../issue/issue-page-read";
import { issuePriority } from "../issue/issue-priority";
import { stateForIssue } from "../issue/pins";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { emptyDetailsReads } from "../issue-page/details-reads-fixture";
import type { IssueField } from "../issue-page/IssueFieldForms";
import { IssueMarginPanel } from "../issue-page/IssueMargin";
import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { NoTooltips } from "../issue-page/NoTooltips";
import { FollowingReaderActsProvider } from "../issue-page/reader-acts";
import { useIssueHeaderWrites } from "../issue-page/useIssueHeaderWrites";
import { MarginProvider } from "../margin/margin-context";
import { issue as baseIssue } from "../margin/margin-fixture";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { warmMarkdownRenderer } from "./markdown-engine";
import { buildDispatchReference } from "./routes";

const ISSUE_KEY = baseIssue.key;
const ISSUE_REF = buildDispatchReference({ key: ISSUE_KEY, kind: "issue" });
const SAME_UPDATED_AT = "2026-10-01T12:00:00Z";

type Surface = "margin" | "today";
const SURFACES: Surface[] = ["today", "margin"];

const OPEN_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

const idlePriorityWrite: IssuePriorityWrite = {
  failed: false,
  pending: false,
  retry: () => undefined,
  shown: issuePriority({ priority: null }),
  stopped: undefined,
  submit: () => undefined,
};

const emptyUserState: UserState = {};

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const openClients: QueryClient[] = [];
let activeSockets: FakeLiveSockets | undefined;
let hiddenOverride = false;

function showTab(): void {
  if (!hiddenOverride) return;
  hiddenOverride = false;
  Reflect.deleteProperty(document, "visibilityState");
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

function hideTab(): void {
  hiddenOverride = true;
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

afterEach(() => {
  cleanup();
  showTab();
  focusManager.setFocused(undefined);
  for (const client of openClients.splice(0)) {
    liveSocketFor(client).close();
    client.clear();
  }
  activeSockets?.restore();
  activeSockets = undefined;
  window.localStorage.clear();
});

function issueWithCount(count: number | null, updatedAt = SAME_UPDATED_AT): IssueDetails {
  return {
    ...baseIssue,
    referenced_by_count: count,
    updated_at: updatedAt,
  };
}

function TodayHeaderHost({ issueKey }: { issueKey: string }): ReactNode {
  const issue = useIssueRead(issueKey);
  if (issue.data === undefined) return null;
  return (
    <IssueHeader
      documentArtifact={undefined}
      isClosed={issue.data.closed_at !== null}
      issue={issue.data}
      priorityWrite={idlePriorityWrite}
      state={stateForIssue(emptyUserState, issue.data.key)}
    />
  );
}

function NewMarginHost({ issueKey }: { issueKey: string }): ReactNode {
  const issue = useIssueRead(issueKey);
  if (issue.data === undefined) return null;
  return <MarginDetailsInner issue={issue.data} />;
}

function MarginDetailsInner({ issue }: { issue: IssueDetails }): ReactNode {
  const writes = useIssueHeaderWrites(issue, stateForIssue(emptyUserState, issue.key));
  const [editingField, setEditingField] = useState<IssueField | null>(null);
  return (
    <IssueMarginPanel
      documentArtifact={primarySpec(issue)}
      editingField={editingField}
      isClosed={issue.closed_at !== null}
      issue={issue}
      onEditingField={setEditingField}
      state={emptyUserState}
      writes={writes}
    />
  );
}

interface MountedSurface {
  readonly client: QueryClient;
  readonly sockets: FakeLiveSockets;
  readonly unmount: () => void;
  readonly user: UserEvent;
  control(): HTMLButtonElement;
  countBox(): HTMLElement;
  /** Delivers a `backlink_count` frame: a first frame carrying `count` (a number or `null`), or,
   *  where `count` is left out, a notice, which carries none. */
  deliverNotice(count?: number | null): void;
  openLiveSocket(): string;
  restore(): void;
}

function mountSurface(surface: Surface, issueKey = ISSUE_KEY): MountedSurface {
  activeSockets = installFakeLiveSockets();
  const sockets = activeSockets;
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: 30_000 },
    },
  });
  openClients.push(client);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["user-state"], emptyUserState);
  client.setQueryData(["events", issueKey, "history"], { pageParams: [null], pages: [[]] });

  // Open today's HeaderDetails so the Referenced by row is visible from the first frame.
  window.localStorage.setItem(userPreferenceStorageKey("alice", "issue.details"), "open");

  const projects = spyOn(api, "listProjects").mockResolvedValue([]);
  const arch = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const detailsReads = surface === "margin" ? emptyDetailsReads() : undefined;
  const defaultRefs =
    surface === "margin"
      ? spyOn(api, "getReferences").mockResolvedValue({
          edges: [],
          node: graphNode({ id: issueKey, kind: "issue", ref: ISSUE_REF }),
        })
      : undefined;

  const form = surface === "today" ? "stored_or_live" : "stored";
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${issueKey}`]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <MarginSlotProvider {...(surface === "margin" ? { drawer: OPEN_DRAWER } : {})}>
            <FollowingReaderActsProvider>
              <IssuePageReadProvider form={form} issueKey={issueKey}>
                {surface === "today" ? (
                  <TodayHeaderHost issueKey={issueKey} />
                ) : (
                  <NoTooltips>
                    <NewMarginHost issueKey={issueKey} />
                  </NoTooltips>
                )}
              </IssuePageReadProvider>
            </FollowingReaderActsProvider>
          </MarginSlotProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  let subId: string | undefined;

  const openLiveSocket = (): string => {
    const socket = sockets.latest();
    if (socket.readyState === 0) {
      act(() => socket.open());
    }
    const frame = socket.subscribed("backlink_count");
    subId = frame.sub;
    return frame.sub;
  };

  const deliverNotice = (count?: number | null): void => {
    const sub = subId ?? openLiveSocket();
    const socket = sockets.latest();
    act(() => {
      socket.receive({
        issue: issueKey,
        sub,
        type: "backlink_count",
        ...(count === undefined ? {} : { count }),
      });
    });
  };

  const control = (): HTMLButtonElement => {
    const el = view.container.querySelector<HTMLButtonElement>("[data-referenced-by-control]");
    if (el === null) throw new Error(`ReferencedByCountControl not found on ${surface} surface`);
    return el;
  };

  const countBox = (): HTMLElement => {
    const el = control().querySelector<HTMLElement>("[data-referenced-by-count-box]");
    if (el === null) throw new Error(`count box not found on ${surface} surface`);
    return el;
  };

  return {
    client,
    control,
    countBox,
    deliverNotice,
    openLiveSocket,
    restore: () => {
      defaultRefs?.mockRestore();
      detailsReads?.restore();
      subscribers.mockRestore();
      arch.mockRestore();
      projects.mockRestore();
    },
    sockets,
    unmount: view.unmount,
    user: userEvent.setup(),
  };
}

/** Captures the structural box signature of the control and its count box so transitions can assert
 *  that the element, padding and fixed minimum width never shift when the number arrives or changes. */
function boxSignature(surface: Surface, mounted: MountedSurface) {
  const button = mounted.control();
  const box = mounted.countBox();
  const tokens = [...button.classList];
  const layoutTokens = tokens
    .filter((t) =>
      /^(inline-flex|min-h-|items-|justify-|gap-|rounded-|px-|py-|text-sm|leading-|font-medium|md:|xl:)/.test(
        t
      )
    )
    .sort();
  return {
    boxClasses: [...box.classList].sort(),
    buttonTag: button.tagName,
    layoutTokens,
    minWidthToken: surface === "today" ? "min-w-[5ch]" : "min-w-[7ch]",
  };
}

function expectControlState(
  surface: Surface,
  mounted: MountedSurface,
  expectedCount: number | null
) {
  const button = mounted.control();
  const box = mounted.countBox();
  const expectedName =
    expectedCount === null ? "Referenced by" : `Referenced by (${expectedCount})`;

  expect(button.tagName).toBe("BUTTON");
  expect(button).toHaveAccessibleName(expectedName);
  expect(button.disabled).toBe(expectedCount === 0);

  // Reserved fixed-width tabular-nums box in every state, null included.
  expect(box).toHaveClass("inline-block");
  expect(box).toHaveClass("tabular-nums");
  expect(box).toHaveClass(surface === "today" ? "min-w-[5ch]" : "min-w-[7ch]");

  if (expectedCount === null) {
    expect(box).toHaveAttribute("aria-hidden", "true");
    expect(box.textContent).toBe("\u00A0");
    if (surface === "margin") {
      expect(button.textContent?.trim()).toBe("Referenced by");
    } else {
      expect(button.textContent?.trim()).toBe("");
    }
  } else {
    expect(box).not.toHaveAttribute("aria-hidden");
    expect(box.textContent).toBe(
      surface === "today" ? String(expectedCount) : `(${expectedCount})`
    );
    if (surface === "margin") {
      expect(button.textContent?.replace(/\s+/g, " ").trim()).toBe(
        `Referenced by (${expectedCount})`
      );
    } else {
      expect(button.textContent?.trim()).toBe(String(expectedCount));
    }
  }
}

function itemEdge(issueKey: string, id: string, excerpt: string): GraphEdge {
  return {
    created_at: "2026-10-01T10:00:00Z",
    direction: "in",
    excerpt: { text: excerpt },
    kind: "mentions",
    node: graphNode({
      id,
      issue_key: issueKey,
      kind: "comment",
      ref: `dispatch://${issueKey}/comment/${id}`,
    }),
    source_seq: 1,
  };
}

describe("ReferencedByCountControlStates", () => {
  test.each(SURFACES)("first load stored N (%s)", async (surface) => {
    const expectedForm = surface === "today" ? "stored_or_live" : "stored";
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(7));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expect(getIssue).toHaveBeenCalledWith(
        ISSUE_KEY,
        expect.objectContaining({ referenced_by_count: expectedForm }),
        expect.anything()
      );
      expectControlState(surface, mounted, 7);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("stored 0 (%s)", async (surface) => {
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(0));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expectControlState(surface, mounted, 0);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("new page null (no number, box reserved) (%s)", async (surface) => {
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(null));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expectControlState(surface, mounted, null);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("today's miss (live N) (%s)", async (surface) => {
    // On an unfilled issue: today's stored_or_live falls back to live N; new page's stored answers null.
    const getIssue = spyOn(api, "getIssue").mockImplementation(async (_key, options) =>
      issueWithCount(options?.referenced_by_count === "stored_or_live" ? 12 : null)
    );
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expectControlState(surface, mounted, surface === "today" ? 12 : null);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("null to N (%s)", async (surface) => {
    let answer: number | null = null;
    const getIssue = spyOn(api, "getIssue").mockImplementation(async () => issueWithCount(answer));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expectControlState(surface, mounted, null);
      const beforeBox = boxSignature(surface, mounted);

      answer = 4;
      mounted.deliverNotice();

      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (4)"));
      expectControlState(surface, mounted, 4);
      expect(boxSignature(surface, mounted)).toEqual(beforeBox);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("0 to 5 (%s)", async (surface) => {
    let answer = 0;
    const getIssue = spyOn(api, "getIssue").mockImplementation(async () => issueWithCount(answer));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expectControlState(surface, mounted, 0);
      const beforeBox = boxSignature(surface, mounted);

      answer = 5;
      mounted.deliverNotice();

      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (5)"));
      expectControlState(surface, mounted, 5);
      expect(boxSignature(surface, mounted)).toEqual(beforeBox);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("5 to 0 (%s)", async (surface) => {
    let answer = 5;
    const getIssue = spyOn(api, "getIssue").mockImplementation(async () => issueWithCount(answer));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expectControlState(surface, mounted, 5);
      const beforeBox = boxSignature(surface, mounted);

      answer = 0;
      mounted.deliverNotice();

      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (0)"));
      expectControlState(surface, mounted, 0);
      expect(boxSignature(surface, mounted)).toEqual(beforeBox);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("99 to 100 (%s)", async (surface) => {
    let answer = 99;
    const getIssue = spyOn(api, "getIssue").mockImplementation(async () => issueWithCount(answer));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expectControlState(surface, mounted, 99);
      const beforeBox = boxSignature(surface, mounted);

      answer = 100;
      mounted.deliverNotice();

      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (100)"));
      expectControlState(surface, mounted, 100);
      expect(boxSignature(surface, mounted)).toEqual(beforeBox);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)(
    "issue count 5 with list 1 before, during and after the list loads (%s)",
    async (surface) => {
      const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(5));
      const pendingList = Promise.withResolvers<GraphReferences>();
      const listAnswer: GraphReferences = {
        edges:
          surface === "margin"
            ? [
                itemEdge(ISSUE_KEY, "c-own-1", "Own comment 1"),
                itemEdge(ISSUE_KEY, "c-own-2", "Own comment 2"),
                itemEdge(ISSUE_KEY, "c-own-3", "Own comment 3"),
                itemEdge(ISSUE_KEY, "c-own-4", "Own comment 4"),
                itemEdge("CORE-2", "c-other-1", "Other issue cites this"),
              ]
            : [itemEdge("CORE-2", "c-other-1", "Other issue cites this")],
        node: graphNode({ id: ISSUE_KEY, kind: "issue", ref: ISSUE_REF }),
      };

      const mounted = mountSurface(surface);
      // Install our getReferences mock AFTER mountSurface so it controls the list read while
      // still answering Details' blocked_by read on the margin surface.
      const getReferences = spyOn(api, "getReferences").mockImplementation((_to, options) =>
        options === undefined
          ? pendingList.promise
          : Promise.resolve({ edges: [], node: listAnswer.node })
      );
      const listReads = () =>
        getReferences.mock.calls.filter(
          ([to, options]) => to === ISSUE_REF && options === undefined
        ).length;

      try {
        // Before the list loads: control shows issue count 5, zero list reads made.
        await waitFor(() => expect(mounted.control()).toBeInTheDocument());
        expectControlState(surface, mounted, 5);
        const beforeBox = boxSignature(surface, mounted);
        expect(listReads()).toBe(0);

        // During the list load: control keeps issue count 5 and same box while list shows loading.
        await mounted.user.click(mounted.control());
        const list = await screen.findByRole("region", { name: "Referenced by" });
        expect(within(list).getByText("Loading references…")).toBeInTheDocument();
        expectControlState(surface, mounted, 5);
        expect(boxSignature(surface, mounted)).toEqual(beforeBox);
        expect(listReads()).toBe(1);

        // After the list loads: control STILL shows issue count 5 (never overwritten with 1),
        // and the open list shows its 1 row (and in the margin, its own row count apart).
        await act(async () => {
          pendingList.resolve(listAnswer);
        });
        await within(list).findByRole("link", { name: "Comment · CORE-2" });
        expectControlState(surface, mounted, 5);
        expect(boxSignature(surface, mounted)).toEqual(beforeBox);
        if (surface === "margin") {
          expect(within(list).getByTestId("referenced-by-list-count")).toHaveTextContent(
            "1 reference listed"
          );
        }
      } finally {
        mounted.unmount();
        mounted.restore();
        getReferences.mockRestore();
        getIssue.mockRestore();
      }
    }
  );

  test.each(SURFACES)("EventThenNotice (%s)", async (surface) => {
    await onFakeClock(async () => {
      jest.setSystemTime(new Date("2026-10-01T12:00:00Z"));
      let answer = 3;
      const getIssue = spyOn(api, "getIssue").mockImplementation(async () =>
        issueWithCount(answer)
      );
      const mounted = mountSurface(surface);
      trackQueryFetches(mounted.client);
      try {
        await act(settle);
        expectControlState(surface, mounted, 3);
        const beforeBox = boxSignature(surface, mounted);
        const readsAfterInitial = getIssue.mock.calls.length;

        // Advance past MIN_REFETCH_INTERVAL_MS so an event refresh runs immediately at t0.
        await jump(MIN_REFETCH_INTERVAL_MS + 100);
        answer = 4;
        const incoming = (seq: number): DispatchEvent =>
          ({
            actor: { id: "alice", kind: "user" },
            created_at: "2026-10-01T12:00:02Z",
            id: seq,
            issue_key: ISSUE_KEY,
            notify: true,
            payload: { ancestors: [], changed: ["title"], key: ISSUE_KEY },
            project: baseIssue.project,
            seq,
            type: "issue.updated",
          }) as unknown as DispatchEvent;
        await act(async () => {
          refreshQueries(mounted.client, eventRefreshTargets(incoming(10), "alice"));
          await settle();
        });
        expect(getIssue.mock.calls.length).toBe(readsAfterInitial + 1);
        expect(mounted.control()).toHaveAccessibleName("Referenced by (4)");

        // 100 ms later (well inside the 1,000 ms event-refresh limit): a second event is held
        // back by MIN_REFETCH_INTERVAL_MS, whereas a backlink_count notice refetches at once
        // without moving the clock any further.
        await jump(100);
        await act(async () => {
          refreshQueries(mounted.client, eventRefreshTargets(incoming(11), "alice"));
          await settle();
        });
        expect(getIssue.mock.calls.length).toBe(readsAfterInitial + 1);

        answer = 6;
        await act(async () => {
          mounted.deliverNotice();
          await settle();
        });
        expect(getIssue.mock.calls.length).toBe(readsAfterInitial + 2);
        expectControlState(surface, mounted, 6);
        expect(boxSignature(surface, mounted)).toEqual(beforeBox);
      } finally {
        mounted.unmount();
        mounted.restore();
        getIssue.mockRestore();
      }
    });
  });

  test.each(SURFACES)("NoticeDuringInitialGet (%s)", async (surface) => {
    const first = Promise.withResolvers<IssueDetails>();
    const second = Promise.withResolvers<IssueDetails>();
    const signals: (AbortSignal | undefined)[] = [];
    const getIssue = spyOn(api, "getIssue").mockImplementation((_key, _query, options) => {
      signals.push(options?.signal);
      return signals.length === 1 ? first.promise : second.promise;
    });

    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));

      // A subscribe-start frame that carries no count (an older server's) arrives while the
      // initial GET is still in flight: that GET is not aborted, and no read starts beside it.
      mounted.deliverNotice();
      await act(settle);
      expect(signals[0]?.aborted).toBe(false);
      expect(getIssue).toHaveBeenCalledTimes(1);

      // The initial GET settles with count 2; only then does the frame read once more.
      await act(async () => {
        first.resolve(issueWithCount(2));
      });
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (2)"));
      const boxAfterFirst = boxSignature(surface, mounted);

      // The later read answers 6, and the control ends on it.
      await act(async () => {
        second.resolve(issueWithCount(6));
      });
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (6)"));
      await act(settle);
      expect(getIssue).toHaveBeenCalledTimes(2);
      expectControlState(surface, mounted, 6);
      expect(boxSignature(surface, mounted)).toEqual(boxAfterFirst);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("LateOldAnswerSameUpdatedAt (%s)", async (surface) => {
    const firstRefetch = Promise.withResolvers<IssueDetails>();
    const secondRefetch = Promise.withResolvers<IssueDetails>();
    let call = 0;
    const getIssue = spyOn(api, "getIssue").mockImplementation(() => {
      call += 1;
      if (call === 1) return Promise.resolve(issueWithCount(3, SAME_UPDATED_AT));
      if (call === 2) return firstRefetch.promise;
      return secondRefetch.promise;
    });

    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (3)"));
      const beforeBox = boxSignature(surface, mounted);

      // Notice 1 starts req 2; notice 2 arrives while req 2 is in flight and starts no read yet.
      mounted.deliverNotice();
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));
      mounted.deliverNotice();
      await act(settle);
      expect(getIssue).toHaveBeenCalledTimes(2);

      // Req 2 answers 4; only once it has settled does notice 2 start req 3.
      await act(async () => {
        firstRefetch.resolve(issueWithCount(4, SAME_UPDATED_AT));
      });
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(3));
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (4)"));

      // Req 3 answers 8 at the EXACT SAME updated_at as req 2: the later read's answer is drawn.
      await act(async () => {
        secondRefetch.resolve(issueWithCount(8, SAME_UPDATED_AT));
      });
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (8)"));
      await act(settle);
      expect(getIssue).toHaveBeenCalledTimes(3);
      expectControlState(surface, mounted, 8);
      expect(boxSignature(surface, mounted)).toEqual(beforeBox);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("TwoNoticesInFlight (%s)", async (surface) => {
    const reqA = Promise.withResolvers<IssueDetails>();
    const reqB = Promise.withResolvers<IssueDetails>();
    const signals: (AbortSignal | undefined)[] = [];
    let call = 0;
    const getIssue = spyOn(api, "getIssue").mockImplementation((_key, _query, options) => {
      signals.push(options?.signal);
      call += 1;
      if (call === 1) return Promise.resolve(issueWithCount(3));
      if (call === 2) return reqA.promise;
      return reqB.promise;
    });

    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (3)"));
      const beforeBox = boxSignature(surface, mounted);

      mounted.deliverNotice();
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));

      // A second notice arrives while req A is still in flight: req A is not aborted, and no read
      // starts beside it.
      mounted.deliverNotice();
      await act(settle);
      expect(signals[1]?.aborted).toBe(false);
      expect(getIssue).toHaveBeenCalledTimes(2);

      // Once req A settles (4), exactly one more read starts: req B, which answers 9.
      await act(async () => {
        reqA.resolve(issueWithCount(4));
      });
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(3));
      await act(async () => {
        reqB.resolve(issueWithCount(9));
      });
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (9)"));
      await act(settle);
      expect(getIssue).toHaveBeenCalledTimes(3);
      expectControlState(surface, mounted, 9);
      expect(boxSignature(surface, mounted)).toEqual(beforeBox);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("ThreeFramesDuringOneRead (%s)", async (surface) => {
    // Three frames with no count during one read in flight give that entry one read after it, not
    // one each: four reads would still meet the bound of one read for each notice, but the page
    // coalesces them.
    const initial = Promise.withResolvers<IssueDetails>();
    const again = Promise.withResolvers<IssueDetails>();
    const signals: (AbortSignal | undefined)[] = [];
    const getIssue = spyOn(api, "getIssue").mockImplementation((_key, _query, options) => {
      signals.push(options?.signal);
      return signals.length === 1 ? initial.promise : again.promise;
    });

    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));

      for (let frame = 0; frame < 3; frame += 1) {
        mounted.deliverNotice();
        await act(settle);
      }
      expect(signals[0]?.aborted).toBe(false);
      expect(getIssue).toHaveBeenCalledTimes(1);

      await act(async () => {
        initial.resolve(issueWithCount(2));
      });
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));
      await act(async () => {
        again.resolve(issueWithCount(6));
      });
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (6)"));
      await act(settle);
      expect(getIssue).toHaveBeenCalledTimes(2);
      expectControlState(surface, mounted, 6);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("NavigateAway (%s)", async (surface) => {
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(5));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (5)"));
      expectControlState(surface, mounted, 5);
      const sub = mounted.openLiveSocket();
      const socket = mounted.sockets.latest();
      const callsBeforeLeave = getIssue.mock.calls.length;

      // Leaving the issue page unsubscribes backlink_count and ignores any late frame for it.
      mounted.unmount();
      expect(socket.unsubscribes().some((frame) => frame.sub === sub)).toBe(true);

      act(() => {
        socket.receive({ issue: ISSUE_KEY, sub, type: "backlink_count" });
      });
      expect(getIssue.mock.calls.length).toBe(callsBeforeLeave);
    } finally {
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("ResumeHiddenPage (%s)", async (surface) => {
    let answer = 3;
    const getIssue = spyOn(api, "getIssue").mockImplementation(async () => issueWithCount(answer));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (3)"));
      expectControlState(surface, mounted, 3);
      const beforeBox = boxSignature(surface, mounted);
      mounted.openLiveSocket();
      const callsBeforeHide = getIssue.mock.calls.length;

      // Hide the page and deliver a backlink_count notice: no refetch starts while hidden.
      act(() => {
        hideTab();
        focusManager.setFocused(false);
      });
      answer = 7;
      mounted.deliverNotice();
      expect(getIssue.mock.calls.length).toBe(callsBeforeHide);
      expectControlState(surface, mounted, 3);

      // Resume the hidden page: the held notice refetches at once and draws 7 in the same box.
      act(() => {
        showTab();
        focusManager.setFocused(true);
      });
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (7)"));
      expect(getIssue.mock.calls.length).toBe(callsBeforeHide + 1);
      expectControlState(surface, mounted, 7);
      expect(boxSignature(surface, mounted)).toEqual(beforeBox);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  // The subscription's first frame carries the reader's stored count: the page reads the issue
  // again only where that count is none or differs from the number it shows.
  test.each(SURFACES)("FirstFrameShowsTheCount (%s)", async (surface) => {
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(5));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (5)"));
      const reads = getIssue.mock.calls.length;

      mounted.deliverNotice(5);
      await act(settle);
      expect(getIssue.mock.calls.length).toBe(reads);
      expectControlState(surface, mounted, 5);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("FirstFrameOtherCount (%s)", async (surface) => {
    let answer = 5;
    const getIssue = spyOn(api, "getIssue").mockImplementation(async () => issueWithCount(answer));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (5)"));
      const beforeBox = boxSignature(surface, mounted);
      const reads = getIssue.mock.calls.length;

      // A count that moved between the page's read and its subscription is drawn.
      answer = 8;
      mounted.deliverNotice(8);
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (8)"));
      await act(settle);
      expect(getIssue.mock.calls.length).toBe(reads + 1);
      expectControlState(surface, mounted, 8);
      expect(boxSignature(surface, mounted)).toEqual(beforeBox);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("FirstFrameNoCountStored (%s)", async (surface) => {
    // A null count is no number to compare: the page reads again, as it does with no count at
    // all, even where it shows none either.
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(null));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toBeInTheDocument());
      expectControlState(surface, mounted, null);
      const reads = getIssue.mock.calls.length;

      mounted.deliverNotice(null);
      await waitFor(() => expect(getIssue.mock.calls.length).toBe(reads + 1));
      await act(settle);
      expect(getIssue.mock.calls.length).toBe(reads + 1);
      expectControlState(surface, mounted, null);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  test.each(SURFACES)("FrameWithoutCount (%s)", async (surface) => {
    // A notice, or a first frame from a server that sends no count, reads again whatever the page
    // shows.
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(5));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (5)"));
      const reads = getIssue.mock.calls.length;

      mounted.deliverNotice();
      await waitFor(() => expect(getIssue.mock.calls.length).toBe(reads + 1));
      await act(settle);
      expect(getIssue.mock.calls.length).toBe(reads + 1);
      expectControlState(surface, mounted, 5);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  for (const settled of [6, 2] as const) {
    test.each(SURFACES)(
      `FirstFrameDuringInitialGet, the GET answering ${settled} (%s)`,
      async (surface) => {
        const initial = Promise.withResolvers<IssueDetails>();
        const signals: (AbortSignal | undefined)[] = [];
        const getIssue = spyOn(api, "getIssue").mockImplementation((_key, _query, options) => {
          signals.push(options?.signal);
          return signals.length === 1 ? initial.promise : Promise.resolve(issueWithCount(6));
        });
        const mounted = mountSurface(surface);
        try {
          await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));

          // The first frame says 6 while the initial GET is in flight: that read is neither
          // cancelled nor joined by another, and is compared once it settles.
          mounted.deliverNotice(6);
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(1);
          expect(signals[0]?.aborted).toBe(false);

          await act(async () => {
            initial.resolve(issueWithCount(settled));
          });
          // Settled on the frame's count, it is read no more; settled on another, once more.
          const reads = settled === 6 ? 1 : 2;
          await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(reads));
          await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (6)"));
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(reads);
          expectControlState(surface, mounted, 6);
        } finally {
          mounted.unmount();
          mounted.restore();
          getIssue.mockRestore();
        }
      }
    );
  }

  test.each(SURFACES)("ResumeHiddenPageFirstFrameShowsTheCount (%s)", async (surface) => {
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithCount(3));
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (3)"));
      mounted.openLiveSocket();
      const reads = getIssue.mock.calls.length;

      // A first frame held while the page is hidden is compared when the page resumes.
      act(() => {
        hideTab();
        focusManager.setFocused(false);
      });
      mounted.deliverNotice(3);
      act(() => {
        showTab();
        focusManager.setFocused(true);
      });
      await act(settle);
      expect(getIssue.mock.calls.length).toBe(reads);
      expectControlState(surface, mounted, 3);
    } finally {
      mounted.unmount();
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  // A frame that waits for a read in flight answers on the shown page only: the read settling while
  // the page is hidden starts no other read there, and the page shown again catches up.
  for (const frame of [undefined, 7] as const) {
    const waitingFrame = frame === undefined ? "a notice" : `count ${frame}`;
    test.each(SURFACES)(
      `ReadSettledWhileHidden, waiting frame ${waitingFrame} (%s)`,
      async (surface) => {
        const initial = Promise.withResolvers<IssueDetails>();
        let call = 0;
        const getIssue = spyOn(api, "getIssue").mockImplementation(() => {
          call += 1;
          return call === 1 ? initial.promise : Promise.resolve(issueWithCount(7));
        });
        const mounted = mountSurface(surface);
        try {
          await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));
          // The frame arrives on the shown page while the initial read is in flight, and waits.
          mounted.deliverNotice(frame);
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(1);

          act(() => {
            hideTab();
            focusManager.setFocused(false);
          });
          // The read settles on the hidden page: its answer is drawn, and no read follows it.
          await act(async () => {
            initial.resolve(issueWithCount(2));
          });
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(1);
          await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (2)"));
          expectControlState(surface, mounted, 2);

          // Shown again, the page reads once for the frame that waited.
          act(() => {
            showTab();
            focusManager.setFocused(true);
          });
          await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (7)"));
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(2);
          expectControlState(surface, mounted, 7);
        } finally {
          mounted.unmount();
          mounted.restore();
          getIssue.mockRestore();
        }
      }
    );
  }

  // A frame received while the page is hidden supersedes a shown page's frame that waits for a
  // read in flight: that read settling answers nothing, and the page shown again acts on the
  // latest frame alone, which reads nothing where it names the count shown and once otherwise.
  for (const held of [2, null, undefined] as const) {
    const heldFrame = held === undefined ? "a notice" : `count ${held}`;
    test.each(SURFACES)(
      `HiddenFrameSupersedesWaitingFrame, held frame ${heldFrame} (%s)`,
      async (surface) => {
        const initial = Promise.withResolvers<IssueDetails>();
        let call = 0;
        const getIssue = spyOn(api, "getIssue").mockImplementation(() => {
          call += 1;
          return call === 1 ? initial.promise : Promise.resolve(issueWithCount(5));
        });
        const mounted = mountSurface(surface);
        try {
          await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));
          // A notice arrives on the shown page while the initial read is in flight, and waits.
          mounted.deliverNotice();
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(1);

          act(() => {
            hideTab();
            focusManager.setFocused(false);
          });
          // A later frame arrives while the page is hidden, then the read the first frame waits
          // for settles: no read follows it.
          mounted.deliverNotice(held);
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(1);
          await act(async () => {
            initial.resolve(issueWithCount(2));
          });
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(1);
          await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (2)"));

          // Shown again, the page acts on the held frame alone: the count it shows reads nothing,
          // and none, or a notice, reads once.
          act(() => {
            showTab();
            focusManager.setFocused(true);
          });
          const shown = held === 2 ? 2 : 5;
          await waitFor(() =>
            expect(mounted.control()).toHaveAccessibleName(`Referenced by (${shown})`)
          );
          await act(settle);
          expect(getIssue).toHaveBeenCalledTimes(held === 2 ? 1 : 2);
          expectControlState(surface, mounted, shown);
        } finally {
          mounted.unmount();
          mounted.restore();
          getIssue.mockRestore();
        }
      }
    );
  }

  test.each(SURFACES)("NavigateAwayWhileHiddenAnswerWaits (%s)", async (surface) => {
    const initial = Promise.withResolvers<IssueDetails>();
    let call = 0;
    const getIssue = spyOn(api, "getIssue").mockImplementation(() => {
      call += 1;
      return call === 1 ? initial.promise : Promise.resolve(issueWithCount(7));
    });
    const mounted = mountSurface(surface);
    try {
      await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));
      mounted.deliverNotice();
      act(() => {
        hideTab();
        focusManager.setFocused(false);
      });
      await act(async () => {
        initial.resolve(issueWithCount(2));
      });
      await act(settle);
      expect(getIssue).toHaveBeenCalledTimes(1);
      await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (2)"));

      // Leaving the page while the frame's answer waits for it to be shown again reads nothing
      // when the page would have come back.
      mounted.unmount();
      act(() => {
        showTab();
        focusManager.setFocused(true);
      });
      await act(settle);
      expect(getIssue).toHaveBeenCalledTimes(1);
    } finally {
      mounted.restore();
      getIssue.mockRestore();
    }
  });

  // An entry of the issue that loses its last observer while a frame waits on its read is no
  // longer one of the page's, and gets no read after it, while the page's own entry still answers
  // the frame. The other form's observer leaves on the shown page while its read is in flight, or
  // on the hidden page once its read has settled and before the page is shown again.
  for (const leaves of ["shown", "hidden"] as const) {
    test.each(SURFACES)(
      `InactiveFormGetsNoFollowUp, its observer leaving on the ${leaves} page (%s)`,
      async (surface) => {
        const pageForm: IssuePageCountForm = surface === "today" ? "stored_or_live" : "stored";
        const otherForm: IssuePageCountForm = surface === "today" ? "stored" : "stored_or_live";
        const pageRead = Promise.withResolvers<IssueDetails>();
        const otherRead = Promise.withResolvers<IssueDetails>();
        const asked = new Set<string | undefined>();
        const getIssue = spyOn(api, "getIssue").mockImplementation((_key, options) => {
          const form = options?.referenced_by_count;
          if (asked.has(form)) return Promise.resolve(issueWithCount(5));
          asked.add(form);
          return form === pageForm ? pageRead.promise : otherRead.promise;
        });
        // The reads of the page's form and of the other form, in that order.
        const reads = () => {
          const forms = getIssue.mock.calls.map(([, options]) => options?.referenced_by_count);
          return [pageForm, otherForm].map((form) => forms.filter((f) => f === form).length);
        };
        const mounted = mountSurface(surface);
        const other = new QueryObserver(mounted.client, issuePageQuery(ISSUE_KEY, otherForm));
        try {
          await waitFor(() => expect(reads()).toEqual([1, 0]));
          act(() => {
            other.subscribe(() => undefined);
          });
          expect(reads()).toEqual([1, 1]);

          // A notice arrives while both entries' reads are in flight, and waits on each.
          mounted.deliverNotice();
          await act(settle);
          expect(reads()).toEqual([1, 1]);

          if (leaves === "shown") {
            act(() => {
              other.destroy();
            });
            await act(settle);
            expect(reads()).toEqual([1, 1]);
          } else {
            act(() => {
              hideTab();
              focusManager.setFocused(false);
            });
          }
          await act(async () => {
            pageRead.resolve(issueWithCount(2));
            otherRead.resolve(issueWithCount(2));
          });
          await act(settle);
          if (leaves === "hidden") {
            // Both answers wait for the page to be shown again, and the other form's observer
            // leaves before it is.
            expect(reads()).toEqual([1, 1]);
            act(() => {
              other.destroy();
            });
            act(() => {
              showTab();
              focusManager.setFocused(true);
            });
          }

          // The page's own entry reads once after its read; the other form's is read no more.
          await waitFor(() => expect(mounted.control()).toHaveAccessibleName("Referenced by (5)"));
          await act(settle);
          expect(reads()).toEqual([2, 1]);
          expectControlState(surface, mounted, 5);
        } finally {
          other.destroy();
          mounted.unmount();
          mounted.restore();
          getIssue.mockRestore();
        }
      }
    );
  }
});
