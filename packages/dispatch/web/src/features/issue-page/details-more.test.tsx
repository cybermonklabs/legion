import {
  afterEach,
  beforeEach,
  describe,
  expect,
  type Mock,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import type {
  AskRead,
  AskThread,
  Comment,
  CommentDelivery,
  DispatchEvent,
  HandoffSummary,
  IssueAskRow,
  IssueCoverage,
  IssueDetails,
  IssueSteps,
  LegionIssueResponse,
  MessageRead,
  StepRecord,
  Subscriber,
  UserState,
} from "@legion/contracts";
import { RECEIPT_TIMEOUT_CAUSE } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";
import { commentDeliveryFields, movedThreads } from "../../__tests__/comment-fixture";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, nextFrame } from "../../__tests__/frames";
import { enterPresses, ONCE } from "../../__tests__/held-enter";
import { expectWords, pressHeld } from "../../__tests__/held-press";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { stubKnownSessions } from "../../__tests__/known-sessions-stub";
import {
  type FakeLiveSocket,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { ReplacingError } from "../../__tests__/replacing-error";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError, type SubscriberList } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import {
  issueCoverageQuery,
  issueResultsQuery,
  issueStepsQuery,
  userStateQuery,
} from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { KeymapProvider } from "../../components/KeymapProvider";
import { abortOnReaderAct } from "../../components/reader-acts";
import { useKeymapScope } from "../../hooks/keymap";
import { dialogOpen } from "../../hooks/useDialog";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { focusPageMain } from "../../lib/page-main";
import { momentOnPage } from "../agents/delivery-fixture";
import { keptForRoleWait, queuedWait, retryGuidance } from "../conversation/delivery";
import { runningAgent } from "../credentials/agent-fixture";
import { conversationItemId, pinnedItemMarker } from "../issue/pins";
import { UNSUBSCRIBE_SENDING } from "../issue/unsubscribe-words";
import {
  DESKTOP_WIDTH,
  issue as drawerIssue,
  PHONE_WIDTH,
  stubViewport,
} from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { stepRecord } from "../steps/step-record-fixture";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import {
  DetailsDrawerPane,
  DetailsDrawerShell,
  detailsDrawerClient,
} from "./details-drawer-fixture";
import { PropertySection } from "./details-leaves";
import { DetailsFocusedNode, DetailsHistory, DetailsPeople } from "./details-more";
import { DETAILS_ROW_ATTRIBUTE, useOpenDetailsAt } from "./details-rows";
import { Opener } from "./details-rows-fixture";
import { useDrawerPage } from "./drawer-page";
import { type FocusedNode, FocusedNodeProvider, useSetFocusedNode } from "./focused-node";
import { arriveInHistoryLog } from "./history-log-fixture";
import { IssueIdentityRow } from "./IssueIdentityRow";
import { presetPath } from "./issue-address";
import {
  DETAILS_ATTRIBUTE,
  type MarginDrawer,
  MarginSlotProvider,
  useMarginDrawer,
} from "./margin-slot";
import { NoTooltips } from "./NoTooltips";
import { framesByHand, type HeldFrames } from "./outline-fixtures";
import { type OutlineWriter, OutlineWriterProvider, useOutlineWriter } from "./outline-writer";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DELIVERY_STATE_WORDS,
  issueStatusWord,
  NODE_REFERENCES_WORDS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  STATE_LINES,
  sentenceCase,
} from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import { FollowingReaderActsProvider } from "./reader-acts";
import { failRefreshOverHeld } from "./refresh-over-held-fixture";
import { PAGE_SIZE, SHOW_MORE, showMoreName } from "./show-more-fixture";
import { renderAtBrowserEntry } from "./slots/stage-fixtures";
import * as issueSubscribers from "./useIssueSubscribers";
import { useMarginSections } from "./useMarginSections";

const KEY = "CORE-1";

const NOON = new Date(2026, 10, 19, 12, 0, 0, 0);
beforeEach(() => setSystemTime(NOON));
afterEach(() => setSystemTime());

let timelineReads: { mockRestore(): void }[] = [];
beforeEach(() => {
  timelineReads = [
    spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    stubKnownSessions(() => new Promise(() => undefined)),
  ];
});
afterEach(() => {
  for (const read of timelineReads) read.mockRestore();
});

const issue = {
  artifacts: [],
  closed_at: null,
  key: KEY,
  status: "in_progress",
  title: "Review the spec",
} as unknown as IssueDetails;

const OWN_COMMENT = {
  ask_id: null,
  author: { id: "alice", kind: "user" },
  body: "The reader's own words.",
  created_at: "2026-11-15T10:00:00Z",
  deliveries: [],
  id: "comment-1",
  reply_to: null,
  resolved: false,
  suggestion: null,
} as unknown as Comment;

function readsHeld(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["agents"], []);
  client.setQueryData(["asks", KEY], []);
  client.setQueryData(["comments", KEY], [OWN_COMMENT]);
  client.setQueryData(["whoami"], { login: "alice" });
  client.setQueryData(issueStepsQuery(KEY).queryKey, { issue: KEY, tasks: [] });
  return client;
}

function Focus({ node }: { node: FocusedNode }): ReactNode {
  const setFocused = useSetFocusedNode();
  useEffect(() => setFocused(node), [node, setFocused]);
  return null;
}

test("with no node focused, the facts are the issue's", () => {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={readsHeld()}>
        <FocusedNodeProvider>
          <DetailsFocusedNode issue={issue} state={undefined} />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const facts = screen.getByTestId("focused-node-facts");
    expect(facts.getAttribute("data-focused-node")).toBe(KEY);
    expect(
      within(facts).getByRole("heading", { name: PROPERTY_LABELS.focused_node })
    ).toBeDefined();
    const text = facts.textContent ?? "";
    expect(text).toContain(`${sentenceCase(NODE_TYPE_NAMES.issue)}:`);
    expect(text).toContain(issue.title);
    expect(text).toContain(issueStatusWord("in_progress"));
    expect(
      within(facts).queryByRole("button", { name: NODE_REFERENCES_WORDS.what_references })
    ).toBeNull();
  } finally {
    view.unmount();
  }
});

test("Edit on the reader's own comment sets the writer to edit it", async () => {
  let writer: OutlineWriter | undefined;
  function Probe(): ReactNode {
    writer = useOutlineWriter();
    return null;
  }
  const comment: FocusedNode = {
    author: OWN_COMMENT.author,
    id: "comment-1",
    item: { id: "comment-1", kind: "comment" },
    reference: `dispatch://${KEY}/comment/comment-1`,
    text: OWN_COMMENT.body,
    type: "comment",
  };
  const facts = (
    <FocusedNodeProvider>
      <Focus node={comment} />
      <DetailsFocusedNode issue={issue} state={undefined} />
    </FocusedNodeProvider>
  );
  const alone = render(
    <MemoryRouter>
      <QueryClientProvider client={readsHeld()}>{facts}</QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(screen.getByTestId("focused-node-facts").getAttribute("data-focused-node")).toBe(
        "comment-1"
      )
    );
    expect(screen.queryByRole("button", { name: CONTROL_LABELS.edit })).toBeNull();
  } finally {
    alone.unmount();
  }

  const client = readsHeld();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <OutlineWriterProvider issueKey={KEY} openAsks={[]}>
          <Probe />
          {facts}
        </OutlineWriterProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const edit = await screen.findByRole("button", { name: CONTROL_LABELS.edit });
    expect(writer?.editing, "the writer edited something before Edit").toBeUndefined();

    await userEvent.click(edit);

    await waitFor(() =>
      expect(writer?.editing).toEqual({ body: OWN_COMMENT.body, id: "comment-1" })
    );
    expect(writer?.reply).toBeNull();

    act(() => {
      client.setQueryData(
        ["comments", KEY],
        [{ ...OWN_COMMENT, author: { id: "Alice", kind: "user" } }]
      );
    });
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.edit }),
      "the reader's own comment under their login in another casing draws no Edit"
    ).not.toBeNull();
    act(() => {
      client.setQueryData(
        ["comments", KEY],
        [{ ...OWN_COMMENT, author: { ...OWN_COMMENT.author, act: { session: "planner" } } }]
      );
    });
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.edit }),
      "an agent's comment for the reader draws Edit"
    ).toBeNull();
  } finally {
    view.unmount();
  }
});

test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
  "under Threads the facts of the reader's own comment draw no Edit, and under Conversation they do (width %i)",
  async (width) => {
    const restoreViewport = stubViewport(width);
    const comment: FocusedNode = {
      author: OWN_COMMENT.author,
      id: "comment-1",
      item: { id: "comment-1", kind: "comment" },
      reference: `dispatch://${KEY}/comment/comment-1`,
      text: OWN_COMMENT.body,
      type: "comment",
    };

    try {
      for (const [preset, edits] of [
        ["threads", false],
        ["conversation", true],
      ] as const) {
        const view = render(
          <MemoryRouter initialEntries={[presetPath(KEY, preset)]}>
            <QueryClientProvider client={readsHeld()}>
              <OutlineWriterProvider issueKey={KEY} openAsks={[]}>
                <FocusedNodeProvider>
                  <Focus node={comment} />
                  <DetailsFocusedNode issue={issue} state={undefined} />
                </FocusedNodeProvider>
              </OutlineWriterProvider>
            </QueryClientProvider>
          </MemoryRouter>
        );
        try {
          const facts = await waitFor(() => {
            const drawn = screen.getByTestId("focused-node-facts");
            expect(drawn.getAttribute("data-focused-node")).toBe("comment-1");
            return drawn;
          });
          expect(
            within(facts).queryByRole("button", { name: CONTROL_LABELS.resolve }),
            `the facts of the reader's own comment draw no Resolve under ${preset} at ${width} px`
          ).not.toBeNull();
          expect(
            within(facts).queryByRole("button", { name: CONTROL_LABELS.edit }) !== null,
            `the facts of the reader's own comment ${edits ? "draw no" : "draw"} Edit under ${preset} at ${width} px`
          ).toBe(edits);
        } finally {
          view.unmount();
        }
      }
    } finally {
      restoreViewport();
    }
  }
);

function readTo(seq: number): UserState {
  return { [KEY]: { dismissed: [], last_read_seq: seq, pinned: false, seq: 0 } };
}

const SUBSCRIBER: Subscriber = {
  last_seen: Date.parse("2026-11-15T10:00:00Z"),
  live: false,
  removable: true,
  session_id: "planner",
  title: "Planner",
  topics: [`dispatch.issue.${KEY}`],
};

function renderPeople() {
  const client = readsHeld();
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
      <QueryClientProvider client={client}>
        <DetailsPeople issue={issue} state={undefined} />
      </QueryClientProvider>
    </MemoryRouter>,
    { wrapper: NoTooltips }
  );
  return { client, unmount: view.unmount };
}

const SUBSCRIBERS = new RegExp(`^${PROPERTY_LABELS.subscribers}`, "u");

function failRefreshThenFirstRead(
  client: QueryClient,
  getIssueSubscribers: Mock<typeof api.getIssueSubscribers>,
  held: string,
  stillDrawn: () => void
): Promise<void> {
  const key = ["subscribers", KEY];
  return failRefreshOverHeld({
    client,
    failNextFetch: () =>
      getIssueSubscribers.mockRejectedValueOnce(
        new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "envoy listener unreachable" })
      ),
    held,
    queryKey: key,
    refresh: () => client.invalidateQueries({ queryKey: key }),
    stillDrawn,
  });
}

test("a failed read of the subscribed agents says so, with Retry", async () => {
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers")
    .mockRejectedValueOnce(
      new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "envoy listener unreachable" })
    )
    .mockResolvedValue({ rows: [SUBSCRIBER] });
  const view = renderPeople();
  try {
    expect((await screen.findByRole("alert")).textContent).toBe(STATE_LINES.subscribers_unreadable);
    const subscribers = screen.getByRole("button", { name: SUBSCRIBERS });
    expect(subscribers.textContent).toBe(PROPERTY_LABELS.subscribers);

    await userEvent.click(screen.getByRole("button", { name: CONTROL_LABELS.retry }));

    await waitFor(() => expect(getIssueSubscribers).toHaveBeenCalledTimes(2));
    expect(getIssueSubscribers).toHaveBeenLastCalledWith(KEY);
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(document.activeElement, "the focus fell to the page with Retry").toBe(subscribers);

    expect(enterPresses(subscribers), "Enter held on Subscribers").toEqual(ONCE);
    await userEvent.click(subscribers);
    await screen.findByRole("button", { name: "Unsubscribe" });
    getIssueSubscribers.mockRejectedValueOnce(
      new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "envoy listener unreachable" })
    );
    await act(() => view.client.invalidateQueries({ queryKey: ["subscribers", KEY] }));
    expect(
      view.client.getQueryState(["subscribers", KEY])?.status,
      "the refresh did not fail"
    ).toBe("error");
    expect(
      screen.queryByRole("alert"),
      "a failed refetch said a failure over the agents it held"
    ).toBeNull();
    expect(subscribers.textContent, "a failed refetch dropped the count it held").toBe(
      `${PROPERTY_LABELS.subscribers}:1`
    );
    expect(
      screen.queryByRole("button", { name: "Unsubscribe" }),
      "a failed refetch dropped the agents it held"
    ).not.toBeNull();
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.retry }),
      "a failed refetch offered a Retry over the agents it held"
    ).toBeNull();
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
  }
});

test("a failed Unsubscribe says so, with Retry", async () => {
  let subscribed = [SUBSCRIBER];
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: subscribed,
  }));
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession")
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not yours to remove" }))
    .mockImplementation(async () => {
      await landed;
      subscribed = [];
    });
  const view = renderPeople();
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`));
    await userEvent.click(subscribers);
    await userEvent.click(screen.getByRole("button", { name: "Unsubscribe" }));
    expect(unsubscribeIssueSession, "Unsubscribe wrote before Confirm").not.toHaveBeenCalled();
    await userEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" })
    );

    expect((await screen.findByRole("alert")).textContent).toBe(
      "Could not request the unsubscribe."
    );
    expect(unsubscribeIssueSession).toHaveBeenCalledTimes(1);
    expect(unsubscribeIssueSession).toHaveBeenLastCalledWith(KEY, "planner", keyedAttempt);

    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
    await userEvent.click(retry);

    await waitFor(() => expect(unsubscribeIssueSession).toHaveBeenCalledTimes(2));
    expect(unsubscribeIssueSession).toHaveBeenLastCalledWith(KEY, "planner", keyedAttempt);
    await waitFor(() =>
      expect(retry, "Retry takes a press while the write it sent again is out").toHaveAttribute(
        "aria-disabled",
        "true"
      )
    );
    expect(retry, "Retry turned disabled while the write it sent again is out").toBeEnabled();
    expect(
      document.activeElement,
      "Retry lost the focus while the write it sent again is out"
    ).toBe(retry);

    land();
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:0`));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(document.activeElement, "the focus fell to the page with Retry").toBe(subscribers);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    unsubscribeIssueSession.mockRestore();
  }
});

test("Unsubscribe's Retry takes no press while the write it sent again is out", async () => {
  let subscribed = [SUBSCRIBER];
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: subscribed,
  }));
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession")
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not yours to remove" }))
    .mockImplementation(async () => {
      await landed;
      subscribed = [];
    });
  const view = renderPeople();
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`));
    await userEvent.click(subscribers);
    await userEvent.click(screen.getByRole("button", { name: "Unsubscribe" }));
    await userEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" })
    );
    expect((await screen.findByRole("alert")).textContent).toBe(
      "Could not request the unsubscribe."
    );
    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });

    await userEvent.click(retry);
    await waitFor(() => expect(unsubscribeIssueSession).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(
        retry,
        "Unsubscribe's Retry takes a press while the write it sent again is out"
      ).toHaveAttribute("aria-disabled", "true")
    );
    expect(
      retry,
      "Unsubscribe's Retry reads busy while its write is out, as a read's Retry does"
    ).not.toHaveAttribute("aria-busy");
    expect(
      retry,
      "Unsubscribe's Retry does not say why it takes no press"
    ).toHaveAccessibleDescription(UNSUBSCRIBE_SENDING);
    await userEvent.click(retry);
    expect(
      unsubscribeIssueSession,
      "a press of Retry while its write is out sent the write again"
    ).toHaveBeenCalledTimes(2);

    land();
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:0`));
    expect(unsubscribeIssueSession).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    unsubscribeIssueSession.mockRestore();
  }
});

test("a refresh that fails over the subscribed agents held draws no line, and their Retry pressed by keyboard keeps the focus when its read fails again", async () => {
  const refusal = () =>
    new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "envoy listener unreachable" });
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({
    rows: [SUBSCRIBER],
  });
  const restoreFocus = emulateChromiumFocusFixup();
  const view = renderPeople();
  const key = ["subscribers", KEY];
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`));
    await userEvent.click(subscribers);
    await screen.findByRole("button", { name: "Unsubscribe" });
    await failRefreshThenFirstRead(view.client, getIssueSubscribers, "the agents", () =>
      expect(screen.queryByRole("button", { name: "Unsubscribe" })).not.toBeNull()
    );
    const retry = await screen.findByRole("button", { name: CONTROL_LABELS.retry });
    const again = Promise.withResolvers<SubscriberList>();
    getIssueSubscribers.mockImplementationOnce(() => again.promise);

    retry.focus();
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(getIssueSubscribers).toHaveBeenCalledTimes(4));
    expect(
      document.activeElement,
      "the subscribers' Retry left the focus on the page while it read"
    ).toBe(retry);

    again.reject(refusal());
    await waitFor(() => expect(view.client.getQueryState(key)?.fetchStatus).toBe("idle"));
    expect(screen.getByRole("alert").textContent).toBe(STATE_LINES.subscribers_unreadable);
    expect(screen.getByRole("button", { name: CONTROL_LABELS.retry })).toBe(retry);
    expect(
      document.activeElement,
      "the subscribers' Retry whose read failed again left the focus on the page"
    ).toBe(retry);
  } finally {
    restoreFocus();
    view.unmount();
    getIssueSubscribers.mockRestore();
  }
});

test("two presses of the subscribers' Retry before a render send one read", async () => {
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({
    rows: [SUBSCRIBER],
  });
  const view = renderPeople();
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`));
    await failRefreshThenFirstRead(view.client, getIssueSubscribers, "the count", () =>
      expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`)
    );
    const retry = await screen.findByRole("button", { name: CONTROL_LABELS.retry });
    const again = Promise.withResolvers<SubscriberList>();
    getIssueSubscribers.mockImplementation(() => again.promise);

    act(() => {
      retry.click();
      retry.click();
    });
    expect(
      getIssueSubscribers,
      "the second press ended the read the first one sent and sent another"
    ).toHaveBeenCalledTimes(4);
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    await act(async () => again.resolve({ rows: [SUBSCRIBER] }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(getIssueSubscribers).toHaveBeenCalledTimes(4);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
  }
});

test("a first read of the subscribers that failed keeps its line and its Retry, with the focus, while Retry reads again", async () => {
  const refusal = () =>
    new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "envoy listener unreachable" });
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers")
    .mockRejectedValueOnce(refusal())
    .mockResolvedValue({ rows: [SUBSCRIBER] });
  const restoreFocus = emulateChromiumFocusFixup();
  const view = renderPeople();
  try {
    const failed = await screen.findByRole("alert");
    expect(failed.textContent).toBe(STATE_LINES.subscribers_unreadable);
    const subscribers = screen.getByRole("button", { name: SUBSCRIBERS });
    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
    const again = Promise.withResolvers<SubscriberList>();
    getIssueSubscribers.mockImplementationOnce(() => again.promise);

    act(() => retry.focus());
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(getIssueSubscribers).toHaveBeenCalledTimes(2));
    await waitFor(() => {
      expect(
        retry,
        "the line and its Retry went while the read Retry sent again is out"
      ).toBeInTheDocument();
      expect(retry, "Retry does not read busy while the read it sent again is out").toHaveAttribute(
        "aria-busy",
        "true"
      );
    });
    expect(retry, "Retry turned disabled while the read it sent again is out").toBeEnabled();
    expect(
      retry,
      "Retry does not say that it takes no press while the read it sent again is out"
    ).toHaveAttribute("aria-disabled", "true");
    expect(document.activeElement, "Retry lost the focus while the read it sent again is out").toBe(
      retry
    );

    await act(async () => again.reject(refusal()));
    await waitFor(() =>
      expect(retry, "Retry still reads busy after the read failed again").not.toHaveAttribute(
        "aria-busy"
      )
    );
    const failedAgain = screen.getByRole("alert");
    expect(failedAgain.textContent).toBe(STATE_LINES.subscribers_unreadable);
    expect(
      failedAgain,
      "the second failure was not drawn afresh, so a screen reader would not say it"
    ).not.toBe(failed);
    expect(
      screen.getByRole("button", { name: CONTROL_LABELS.retry }),
      "the line came back with another Retry"
    ).toBe(retry);
    expect(document.activeElement, "Retry lost the focus when the read failed again").toBe(retry);

    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(
      document.activeElement,
      "the agents answered, and the focus fell to the page rather than to the Subscribers control"
    ).toBe(subscribers);
  } finally {
    restoreFocus();
    view.unmount();
    getIssueSubscribers.mockRestore();
  }
});

test("an Unsubscribe that goes with its agent hands the focus on only where the reader pressed it", async () => {
  const tester: Subscriber = { ...SUBSCRIBER, session_id: "tester", title: "Tester" };
  const reviewer: Subscriber = { ...SUBSCRIBER, session_id: "reviewer", title: "Reviewer" };
  let subscribed = [SUBSCRIBER, tester, reviewer];
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: subscribed,
  }));
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(
    async (_key, session) => {
      subscribed = subscribed.filter((one) => one.session_id !== session);
    }
  );
  const view = renderPeople();
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:3`));
    await userEvent.click(subscribers);
    const [plannerOff] = await screen.findAllByRole("button", { name: "Unsubscribe" });
    act(() => plannerOff?.focus());

    subscribed = [tester, reviewer];
    await act(() => view.client.invalidateQueries({ queryKey: ["subscribers", KEY] }));
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:2`));
    expect(plannerOff?.isConnected, "the planner's Unsubscribe stayed").toBe(false);
    expect(
      document.activeElement,
      "another session unsubscribed the agent whose Unsubscribe held the focus, and the focus left the page's body"
    ).toBe(document.body);

    const [testerOff, reviewerOff] = screen.getAllByRole("button", { name: "Unsubscribe" });
    if (testerOff === undefined) throw new Error("the tester's Unsubscribe is not drawn");
    await userEvent.click(testerOff);
    await userEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" })
    );
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`));
    expect(unsubscribeIssueSession).toHaveBeenLastCalledWith(KEY, "tester", keyedAttempt);
    expect(
      document.activeElement,
      "the reader's own Unsubscribe went with its agent, and the focus did not go to the next agent's"
    ).toBe(reviewerOff);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    unsubscribeIssueSession.mockRestore();
  }
});

test("an Unsubscribe of an agent that Dispatch no longer finds hands the focus to the next agent's Unsubscribe", async () => {
  const tester: Subscriber = { ...SUBSCRIBER, session_id: "tester", title: "Tester" };
  const reviewer: Subscriber = { ...SUBSCRIBER, session_id: "reviewer", title: "Reviewer" };
  let subscribed = [SUBSCRIBER, tester, reviewer];
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: subscribed,
  }));
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(
    async (_key, session) => {
      subscribed = subscribed.filter((one) => one.session_id !== session);
      throw new ApiError(404, { code: "SUBSCRIBER_NOT_FOUND", error: "session is not subscribed" });
    }
  );
  const view = renderPeople();
  try {
    const user = userEvent.setup();
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:3`));
    await user.click(subscribers);
    const [, testerOff, reviewerOff] = screen.getAllByRole("button", { name: "Unsubscribe" });
    act(() => testerOff?.focus());
    await user.keyboard("{Enter}");
    act(() => within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:2`));
    expect(screen.getByRole("alert")).toBeDefined();
    expect(document.activeElement).toBe(reviewerOff ?? null);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    unsubscribeIssueSession.mockRestore();
  }
});

test("an Unsubscribe that turns into its request's mark hands the focus to the next agent's Unsubscribe, past the agents marked already", async () => {
  const tester: Subscriber = { ...SUBSCRIBER, session_id: "tester", title: "Tester" };
  const reviewer: Subscriber = { ...SUBSCRIBER, session_id: "reviewer", title: "Reviewer" };
  let subscribed: Subscriber[] = [{ ...SUBSCRIBER, unsubscribe_requested: true }, tester, reviewer];
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: subscribed,
  }));
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(
    async (_key, session) => {
      subscribed = subscribed.map((one) =>
        one.session_id === session ? { ...one, unsubscribe_requested: true } : one
      );
    }
  );
  const view = renderPeople();
  const marks = () => screen.queryAllByText("Unsubscribe requested").length;
  const press = async (control: HTMLElement | undefined) => {
    if (control === undefined) throw new Error("the agent's Unsubscribe is not drawn");
    await userEvent.click(control);
    await userEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" })
    );
  };
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:3`));
    await userEvent.click(subscribers);
    const [testerOff, reviewerOff] = screen.getAllByRole("button", { name: "Unsubscribe" });
    expect(marks()).toBe(1);

    await press(testerOff);
    await waitFor(() => expect(marks()).toBe(2));
    expect(unsubscribeIssueSession).toHaveBeenLastCalledWith(KEY, "tester", keyedAttempt);
    expect(
      document.activeElement,
      "the tester's Unsubscribe turned into the mark, and the focus did not go to the reviewer's"
    ).toBe(reviewerOff ?? null);

    await press(reviewerOff);
    await waitFor(() => expect(marks()).toBe(3));
    expect(
      document.activeElement,
      "no agent keeps an Unsubscribe, and the focus did not go to the Subscribers control"
    ).toBe(subscribers);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    unsubscribeIssueSession.mockRestore();
  }
});

test.each([
  ["the read the stop starts", true],
  ["a later read", false],
] as const)(
  "an Unsubscribe the reader stopped, drawn made by %s, hands the focus to the next agent's Unsubscribe",
  async (_read, drawnAtStop) => {
    const tester: Subscriber = { ...SUBSCRIBER, session_id: "tester", title: "Tester" };
    const reviewer: Subscriber = { ...SUBSCRIBER, session_id: "reviewer", title: "Reviewer" };
    let subscribed = [SUBSCRIBER, tester, reviewer];
    const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
      rows: subscribed,
    }));
    const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockRejectedValue(
      new NetworkError(`/api/v2/issues/${KEY}/subscribers/tester`, new TypeError("Failed"))
    );
    const view = renderPeople();
    try {
      await onFakeClock(async () => {
        const user = userOnFakeClock();
        await tick(100);
        const subscribers = screen.getByRole("button", { name: SUBSCRIBERS });
        act(() => subscribers.focus());
        await user.keyboard("{Enter}");
        const [, testerOff, reviewerOff] = screen.getAllByRole("button", { name: "Unsubscribe" });
        if (testerOff === undefined) throw new Error("the tester's Unsubscribe is not drawn");
        act(() => testerOff.focus());
        await user.keyboard("{Enter}");
        act(() =>
          within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" }).focus()
        );
        await user.keyboard("{Enter}");
        expect(unsubscribeIssueSession).toHaveBeenLastCalledWith(KEY, "tester", keyedAttempt);
        expect(document.activeElement).toBe(testerOff);
        await tick(SEND_DEADLINE_MS + 1_000);
        if (drawnAtStop) subscribed = [SUBSCRIBER, reviewer];
        const [late] = writesOf(view.client).rows();
        expect(late?.status).toBe("late");
        act(() => {
          writesOf(view.client).stop(late?.id ?? 0);
        });
        await tick(1_000);
        if (!drawnAtStop) {
          expect(screen.getByRole("alert")).toBeDefined();
          expect(document.activeElement).toBe(testerOff);
          subscribed = [SUBSCRIBER, reviewer];
          await act(() => view.client.invalidateQueries({ queryKey: ["subscribers", KEY] }));
          await tick(100);
        }
        expect(
          document.activeElement === reviewerOff,
          `Focus was ${document.activeElement?.textContent}`
        ).toBe(true);
        expect(testerOff.isConnected).toBe(false);
      });
    } finally {
      view.unmount();
      getIssueSubscribers.mockRestore();
      unsubscribeIssueSession.mockRestore();
    }
  }
);

test("an Unsubscribe whose write lands after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const tester: Subscriber = { ...SUBSCRIBER, session_id: "tester", title: "Tester" };
  const reviewer: Subscriber = { ...SUBSCRIBER, session_id: "reviewer", title: "Reviewer" };
  let subscribed = [SUBSCRIBER, tester, reviewer];
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: subscribed,
  }));
  const written = Promise.withResolvers<void>();
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(
    async (_key, session) => {
      await written.promise;
      subscribed = subscribed.filter((one) => one.session_id !== session);
    }
  );
  const view = renderPeople();
  const elsewhere = document.body.appendChild(document.createElement("button"));
  elsewhere.textContent = "Elsewhere";
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:3`));
    await userEvent.click(subscribers);
    const [, testerOff, reviewerOff] = screen.getAllByRole("button", { name: "Unsubscribe" });
    if (testerOff === undefined || reviewerOff === undefined) {
      throw new Error("the tester's and the reviewer's Unsubscribe are not drawn");
    }
    await userEvent.click(testerOff);
    await userEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" })
    );
    await waitFor(() =>
      expect(unsubscribeIssueSession).toHaveBeenLastCalledWith(KEY, "tester", keyedAttempt)
    );
    expect(
      document.activeElement,
      "the Confirm dialog did not give the focus back to the tester's Unsubscribe"
    ).toBe(testerOff);

    act(() => elsewhere.focus());
    act(() => elsewhere.remove());
    expect(
      document.activeElement,
      "the control the reader moved to went, and the focus did not fall to the page's body"
    ).toBe(document.body);

    await act(async () => {
      written.resolve();
      await written.promise;
    });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:2`));
    expect(testerOff.isConnected, "the tester's Unsubscribe stayed").toBe(false);
    expect(reviewerOff.isConnected, "the reviewer's Unsubscribe left the page").toBe(true);
    await nextFrame();
    expect(
      document.activeElement,
      "the tester's Unsubscribe went after a live update had taken away the control the reader moved to, and the focus left the page's body"
    ).toBe(document.body);
  } finally {
    written.resolve();
    elsewhere.remove();
    view.unmount();
    getIssueSubscribers.mockRestore();
    unsubscribeIssueSession.mockRestore();
  }
});

function subscribedAgents(count: number, from = 0): Subscriber[] {
  return Array.from({ length: count }, (_, index) => ({
    ...SUBSCRIBER,
    session_id: `agent-${from + index + 1}`,
    title: `Agent ${from + index + 1}`,
  }));
}

test("the subscribed agents draw 20 at a time under Show more, and an agent read after them joins its pages and its count", async () => {
  let subscribed = subscribedAgents(45);
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: subscribed,
  }));
  const view = renderPeople();
  const agents = () =>
    within(screen.getByRole("region", { name: "Subscribed agents" })).getAllByRole("listitem");
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:45`));
    await userEvent.click(subscribers);
    expect(agents(), "the list does not draw its first 20 agents").toHaveLength(20);
    const more = screen.getByRole("button", { name: SHOW_MORE });
    expect(more.textContent).toBe(showMoreName(25));

    act(() => more.focus());
    await userEvent.keyboard("{Enter}");
    expect(agents(), "Show more did not draw the next 20 agents").toHaveLength(40);
    expect(more.textContent).toBe(showMoreName(5));
    expect(
      agents()[20]?.contains(document.activeElement),
      "Show more did not move the focus to the first agent it drew"
    ).toBe(true);

    subscribed = [...subscribed, ...subscribedAgents(1, subscribed.length)];
    await act(() => view.client.invalidateQueries({ queryKey: ["subscribers", KEY] }));
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:46`));
    expect(more.textContent, "an agent read after the list's own is not in its count").toBe(
      showMoreName(6)
    );

    act(() => more.focus());
    await userEvent.keyboard("{Enter}");
    expect(agents(), "Show more did not draw the agent read after the list's own").toHaveLength(46);
    expect(more.isConnected, "Show more stayed once every agent was drawn").toBe(false);
    expect(agents()[40]?.contains(document.activeElement)).toBe(true);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
  }
});

test("Unsubscribe of the last agent drawn gives the focus to the Unsubscribe of the agent drawn in its place", async () => {
  let subscribed = subscribedAgents(PAGE_SIZE + 5);
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
    rows: subscribed,
  }));
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession").mockImplementation(
    async (_key, session) => {
      subscribed = subscribed.filter((one) => one.session_id !== session);
    }
  );
  const view = renderPeople();
  const agents = () =>
    within(screen.getByRole("region", { name: "Subscribed agents" })).getAllByRole("listitem");
  try {
    const subscribers = await screen.findByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:25`));
    await userEvent.click(subscribers);
    expect(agents(), "the list does not draw its first 20 agents").toHaveLength(PAGE_SIZE);
    const last = agents()[PAGE_SIZE - 1];
    if (last === undefined) throw new Error("the list draws no 20th agent");
    await userEvent.click(within(last).getByRole("button", { name: "Unsubscribe" }));
    await userEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" })
    );

    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:24`));
    expect(unsubscribeIssueSession).toHaveBeenLastCalledWith(KEY, "agent-20", keyedAttempt);
    expect(last.isConnected, "the 20th agent's row stayed").toBe(false);
    expect(agents(), "the list does not draw 20 agents after the Unsubscribe").toHaveLength(
      PAGE_SIZE
    );
    const inItsPlace = agents()[PAGE_SIZE - 1];
    expect(inItsPlace?.textContent, "the 21st agent is not drawn 20th").toContain("Agent 21");
    expect(
      document.activeElement,
      `Unsubscribe of the last agent drawn did not give the focus to the Unsubscribe of the agent drawn in its place (focus: ${document.activeElement?.textContent})`
    ).toBe(
      inItsPlace === undefined
        ? null
        : within(inItsPlace).getByRole("button", { name: "Unsubscribe" })
    );
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    unsubscribeIssueSession.mockRestore();
  }
});

test("the subscribers' Retry taken away by a read the reader did not press for leaves the focus on the page's body", async () => {
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers")
    .mockRejectedValueOnce(
      new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "envoy listener unreachable" })
    )
    .mockResolvedValue({ rows: [SUBSCRIBER] });
  const view = renderPeople();
  try {
    expect((await screen.findByRole("alert")).textContent).toBe(STATE_LINES.subscribers_unreadable);
    const retry = screen.getByRole("button", { name: CONTROL_LABELS.retry });
    act(() => retry.focus());

    await act(() => view.client.invalidateQueries({ queryKey: ["subscribers", KEY] }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(retry.isConnected, "the subscribers' Retry stayed once the read answered").toBe(false);
    expect(
      document.activeElement,
      "a read the reader did not press for took the subscribers' Retry away, and the focus left the page's body"
    ).toBe(document.body);
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
  }
});

test("each following of the collaborators' address opens their list, though the reader closed it", async () => {
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const getIssueCollaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue({
    agents: [],
    issue_key: KEY,
    legion_registry: "ok",
    people: [],
  });
  const address = buildIssuePath({ key: KEY, kind: "collaborators" });
  let navigate: NavigateFunction | undefined;
  function Navigator(): ReactNode {
    navigate = useNavigate();
    return null;
  }
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={readsHeld()}>
        <Navigator />
        <DetailsPeople issue={issue} state={undefined} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const collaborators = screen.getByRole("button", { name: PROPERTY_LABELS.collaborators });
    expect(collaborators.getAttribute("aria-expanded")).toBe("true");
    expect(enterPresses(collaborators), "Enter held on Collaborators").toEqual(ONCE);
    await userEvent.click(collaborators);
    expect(collaborators.getAttribute("aria-expanded")).toBe("false");

    act(() => navigate?.(address, { replace: true }));
    expect(
      collaborators.getAttribute("aria-expanded"),
      "following the collaborators' address again left their list shut"
    ).toBe("true");
  } finally {
    view.unmount();
    getIssueSubscribers.mockRestore();
    getIssueCollaborators.mockRestore();
  }
});

test("a preset switch draws the People rows no more", async () => {
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({
    rows: [SUBSCRIBER],
  });
  const draws = spyOn(issueSubscribers, "useIssueSubscribers");
  const client = readsHeld();
  const view = renderAtBrowserEntry(
    presetPath(KEY, "plan"),
    <QueryClientProvider client={client}>
      <DetailsPeople issue={issue} state={undefined} />
    </QueryClientProvider>
  );
  try {
    const subscribers = screen.getByRole("button", { name: SUBSCRIBERS });
    await waitFor(() => expect(subscribers.textContent).toBe(`${PROPERTY_LABELS.subscribers}:1`));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const drawn = draws.mock.calls.length;
    view.follow(presetPath(KEY, "spec"));
    expect(draws.mock.calls.length, "the preset switch drew the People rows again").toBe(drawn);
  } finally {
    view.unmount();
    draws.mockRestore();
    getIssueSubscribers.mockRestore();
  }
});

test("the facts name the focused node's kind, state and author, and draw no first line of its text", async () => {
  const question: FocusedNode = {
    author: { id: "bob", kind: "user" },
    id: "ask-1",
    state: NODE_STATE_WORDS.ask.open,
    text: "Which store holds the drafts?",
    type: "ask",
  };
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={readsHeld()}>
        <FocusedNodeProvider>
          <Focus node={question} />
          <DetailsFocusedNode issue={issue} state={undefined} />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(screen.getByTestId("focused-node-facts").getAttribute("data-focused-node")).toBe(
        "ask-1"
      )
    );
    const facts = screen.getByTestId("focused-node-facts");
    expect(within(facts).getByRole("heading", { level: 2 }).textContent).toBe(
      PROPERTY_LABELS.focused_node
    );
    expect(
      [...facts.querySelectorAll("dl > div")].map((fact) => [
        fact.querySelector("dt")?.textContent,
        fact.querySelector("dd")?.textContent,
      ])
    ).toEqual([
      [`${CONTROL_LABELS.node_kind}:`, sentenceCase(NODE_TYPE_NAMES.ask)],
      [`${PROPERTY_LABELS.status}:`, NODE_STATE_WORDS.ask.open],
      [`${CONTROL_LABELS.written_by}:`, "bob"],
    ]);
    expect(facts.textContent).toMatch(new RegExp(`\\b${NODE_TYPE_NAMES.ask}\\b`, "i"));
    expect(facts.textContent, "the facts drew the row's first line").not.toContain(question.text);
  } finally {
    view.unmount();
  }
});

const PLANNERS_QUESTION: IssueAskRow = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: {
    id: "planner-session-0001",
    kind: "session",
    origin: { session_title: "Planner", tmux: "legion:4" },
  },
  block_id: null,
  created_at: "2026-11-15T10:00:00Z",
  edited_at: "2026-11-15T11:00:00Z",
  id: "ask-7",
  issue_key: KEY,
  kind: "question",
  last_reply: null,
  multiple: false,
  options: null,
  question: "Which store holds the drafts?",
  state: "open",
  urgency: "med",
};

const PLANNERS_THREAD: AskThread = {
  answers: [],
  claimant: "implementer-session-0002",
  edits: [
    {
      at: "2026-11-15T11:00:00Z",
      edited_by: PLANNERS_QUESTION.author,
      previous: {
        multiple: false,
        options: null,
        question: "Where do the drafts go?",
        urgency: "med",
      },
    },
  ],
  followers: [{ session_id: "planner-session-0001", since: "2026-11-15T10:00:00Z" }],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

const PLANNERS_READ: AskRead = { ...PLANNERS_THREAD, ask: PLANNERS_QUESTION };

const PLANNERS_NODE: FocusedNode = {
  author: PLANNERS_QUESTION.author,
  id: "ask-7",
  item: { id: "ask-7", kind: "ask" },
  state: NODE_STATE_WORDS.ask.open,
  text: PLANNERS_QUESTION.question,
  type: "ask",
};

async function threadDrawn(facts: HTMLElement): Promise<void> {
  expect(await within(facts).findByText("Show 1 previous version")).toBeDefined();
  const recipients = within(facts).getByRole("region", { name: "Recipients" });
  expect(within(recipients).getByRole("heading", { name: "Reaches 2" })).toBeDefined();
}

test("a focused question's facts keep its recipients while an unsubscribe of its one agent is refused or its Retry is out", async () => {
  const refused = Promise.withResolvers<void>();
  const retried = Promise.withResolvers<void>();
  const unsubscribeIssueSession = spyOn(api, "unsubscribeIssueSession")
    .mockReturnValueOnce(refused.promise)
    .mockReturnValueOnce(retried.promise);
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers")
    .mockResolvedValueOnce({
      rows: [{ ...SUBSCRIBER, session_id: PLANNERS_QUESTION.author.id, title: "Planner" }],
    })
    .mockResolvedValue({ rows: [] });
  const unclaimed = {
    ...PLANNERS_QUESTION,
    thread: { ...PLANNERS_THREAD, claimant: null, followers: [] },
  };
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([PLANNERS_QUESTION]);
  const listIssueAskThreads = spyOn(api, "listIssueAskThreads").mockResolvedValue([unclaimed]);
  await warmMarkdownRenderer();
  const client = readsHeld();
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  client.setQueryData(["asks", KEY, "thread"], [unclaimed]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <FocusedNodeProvider>
          <Focus node={PLANNERS_NODE} />
          <DetailsFocusedNode issue={issue} state={undefined} />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const recipients = () => screen.queryByRole("region", { name: "Recipients" });
  try {
    await userEvent.click(await screen.findByRole("button", { name: "Unsubscribe" }));
    await userEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" })
    );
    await act(async () =>
      refused.reject(new ApiError(409, { code: "NOT_REMOVABLE", error: "refused" }))
    );
    await waitFor(() => expect(screen.queryByRole("button", { name: "Unsubscribe" })).toBeNull());
    const alert = within(recipients() ?? document.body).getByRole("alert");
    expect(getIssueSubscribers).toHaveBeenCalledTimes(2);

    act(() => within(alert).getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(unsubscribeIssueSession).toHaveBeenCalledTimes(2));
    expect(recipients()).not.toBeNull();

    await act(async () => retried.resolve());
    await waitFor(() => expect(recipients()).toBeNull());
  } finally {
    view.unmount();
    unsubscribeIssueSession.mockRestore();
    getIssueSubscribers.mockRestore();
    listIssueAsks.mockRestore();
    listIssueAskThreads.mockRestore();
  }
});

test("a focused question's facts draw its edit history, its recipients and its copy handles from the issue's questions read with their threads, and send no read", async () => {
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(PLANNERS_READ);
  const listIssueAskThreads = spyOn(api, "listIssueAskThreads").mockResolvedValue([]);
  await warmMarkdownRenderer();
  const client = readsHeld();
  client.setQueryData(["asks", KEY, "thread"], [{ ...PLANNERS_QUESTION, thread: PLANNERS_THREAD }]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <NoTooltips>
          <FocusedNodeProvider>
            <Focus node={PLANNERS_NODE} />
            <DetailsFocusedNode issue={issue} state={undefined} />
          </FocusedNodeProvider>
        </NoTooltips>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(screen.getByTestId("focused-node-facts").getAttribute("data-focused-node")).toBe(
        "ask-7"
      )
    );
    const facts = screen.getByTestId("focused-node-facts");
    await threadDrawn(facts);
    const recipients = within(facts).getByRole("region", { name: "Recipients" });
    expect(
      [...recipients.querySelectorAll("[title]")].map((titled) => titled.getAttribute("title")),
      "a row of the recipients sets a title inside NoTooltips"
    ).toEqual([]);

    const handles = [
      "Copy session ID planner-session-0001",
      "Copy session title Planner",
      "Copy tmux target legion:4",
    ];
    const drawnHandles = () =>
      handles.filter((name) => within(facts).queryByRole("button", { name }) !== null);
    expect(drawnHandles(), "the handles were open before the asker's name was pressed").toEqual([]);
    const asker = within(facts).getByRole("button", { name: "Planner" });
    expect(asker.getAttribute("aria-expanded")).toBe("false");
    expect(enterPresses(asker), "Enter held on the asker's name").toEqual(ONCE);
    await userEvent.click(asker);
    expect(asker.getAttribute("aria-expanded")).toBe("true");
    expect(drawnHandles()).toEqual(handles);
    expect(
      handles.map((name) => {
        const copy = within(facts).getByRole("button", { name });
        const words = copy.querySelector("span");
        return {
          author: words?.matches("[data-author-text]"),
          chrome: words?.matches("[data-page-chrome]"),
          palette: copy.getAttribute("data-palette"),
          text: copy.textContent,
        };
      })
    ).toEqual([
      { author: false, chrome: true, palette: "page", text: "Session ID" },
      { author: false, chrome: true, palette: "page", text: "Session title" },
      { author: true, chrome: false, palette: "page", text: "legion:4" },
    ]);

    expect(
      getAsk,
      "the facts read the question though the page held its thread"
    ).not.toHaveBeenCalled();
    expect(
      listIssueAskThreads,
      "the facts read the issue's questions themselves"
    ).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    listIssueAskThreads.mockRestore();
  }
});

test("a failed read of the focused question says so in its facts, with Retry", async () => {
  let reads = 0;
  const getAsk = spyOn(api, "getAsk").mockImplementation(async () => {
    reads += 1;
    if (reads === 1) throw new Error("Dispatch could not read the question");
    return PLANNERS_READ;
  });
  await warmMarkdownRenderer();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={readsHeld()}>
        <FocusedNodeProvider>
          <Focus node={PLANNERS_NODE} />
          <DetailsFocusedNode issue={issue} state={undefined} />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>,
    { wrapper: NoTooltips }
  );
  try {
    const facts = await screen.findByTestId("focused-node-facts");
    const alert = await within(facts).findByRole("alert");
    expect(alert.textContent).toBe(ANSWER_LINES.ask_thread_unreadable);
    expect(within(facts).queryByText("Show 1 previous version")).toBeNull();

    await userEvent.click(within(facts).getByRole("button", { name: CONTROL_LABELS.retry }));
    await threadDrawn(facts);
    expect(getAsk).toHaveBeenCalledTimes(2);
    expect(within(facts).queryByRole("alert")).toBeNull();
    expect(document.activeElement, "the focus fell to the page with the question's Retry").toBe(
      within(facts).getByRole("button", { name: "Planner" })
    );
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

function bobsComment(id: string, over: Partial<Comment> = {}): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body: `Bob's comment ${id}.`,
    created_at: "2026-11-15T10:00:00Z",
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...over,
  };
}

function commentNode(comment: Comment): FocusedNode {
  return {
    author: comment.author,
    id: comment.id,
    item: { id: comment.id, kind: "comment" },
    text: comment.body,
    type: "comment",
  };
}

function FactsOverState(): ReactNode {
  const state = useQuery(userStateQuery()).data;
  return <DetailsFocusedNode issue={issue} state={state} />;
}

const HELD_ANCHOR: NonNullable<Comment["anchor"]> = {
  artifact_id: "spec-1",
  block_id: "b-1",
  mark_id: "mark-1",
  orphaned: false,
  quote: "The words it would change.",
  version: 1,
};

test("a comment's facts pin it, resolve its thread and accept its suggestion", async () => {
  const suggested = bobsComment("comment-3", {
    anchor: HELD_ANCHOR,
    suggestion: { accepted: null, replace_with: "the drafts store" },
  });
  let comments = [suggested];
  const listComments = spyOn(api, "listComments").mockImplementation(async () => comments);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue(readTo(0));
  const putIssueState = spyOn(api, "putIssueState").mockImplementation(async (_key, input) => ({
    dismissed: input.dismissed ?? [],
    last_read_seq: 0,
    pinned: false,
    seq: input.seq ?? 0,
  }));
  let resolves = 0;
  const held = Promise.withResolvers<void>();
  const resolveComment = spyOn(api, "resolveComment").mockImplementation(async () => {
    resolves += 1;
    if (resolves === 1) throw new Error("Dispatch refused the resolve");
    await held.promise;
    const resolved = { ...suggested, resolved: true };
    comments = [resolved];
    return resolved;
  });
  const acceptComment = spyOn(api, "acceptComment").mockImplementation(async () => {
    const accepted = {
      ...suggested,
      resolved: true,
      suggestion: { accepted: true, replace_with: "the drafts store" },
    };
    comments = [accepted];
    return { ...accepted, lost: false };
  });
  const client = readsHeld();
  client.setQueryData(["comments", KEY], comments);
  client.setQueryData(["user-state"], readTo(0));
  const node = commentNode(suggested);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <FocusedNodeProvider>
          <Focus node={node} />
          <FactsOverState />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.resolve });
    const controls = document.querySelector<HTMLElement>("[data-focused-controls]");
    if (controls === null) throw new Error("the comment's facts draw no controls");
    const control = (name: string) => within(controls).queryByRole("button", { name });
    expect(control(CONTROL_LABELS.accept)).not.toBeNull();
    expect(control(CONTROL_LABELS.reject)).not.toBeNull();

    await userEvent.click(within(controls).getByRole("button", { name: CONTROL_LABELS.pin }));
    await waitFor(() =>
      expect(putIssueState).toHaveBeenCalledWith(
        KEY,
        { dismissed: [pinnedItemMarker(conversationItemId("comment", "comment-3"))], seq: 1 },
        keyedAttempt
      )
    );
    expect(control(CONTROL_LABELS.unpin)?.hasAttribute("aria-pressed")).toBe(false);

    await userEvent.click(within(controls).getByRole("button", { name: CONTROL_LABELS.resolve }));
    await waitFor(() => expect(resolveComment).toHaveBeenCalledWith("comment-3", keyedAttempt));
    const retry = await screen.findByRole("button", { name: CONTROL_LABELS.retry });
    await userEvent.click(retry);
    await waitFor(() => expect(resolveComment).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: CONTROL_LABELS.retry })).toBeNull()
    );
    const resolve = control("Resolving…");
    expect(resolve).toHaveProperty("disabled", false);
    expect(resolve?.getAttribute("aria-busy")).toBe("true");
    expect(resolve?.getAttribute("aria-disabled")).toBe("true");
    expect(document.activeElement, "the focus fell to the page with the facts' Retry").toBe(
      resolve
    );
    held.resolve();
    const reopen = await within(controls).findByRole("button", {
      name: CONTROL_LABELS.reopen_thread,
    });
    expect(document.activeElement, "the focus left the thread's control as it read Reopen").toBe(
      reopen
    );
    expect(control(CONTROL_LABELS.resolve)).toBeNull();
    expect(control(CONTROL_LABELS.reject)).not.toBeNull();

    await userEvent.click(within(controls).getByRole("button", { name: CONTROL_LABELS.accept }));
    await waitFor(() => expect(acceptComment).toHaveBeenCalledWith("comment-3", keyedAttempt));
    await waitFor(() => expect(control(CONTROL_LABELS.accept)).toBeNull());
    expect(document.activeElement, "the focus fell to the page with Accept").toBe(
      control(CONTROL_LABELS.reopen_thread)
    );
    expect(control(CONTROL_LABELS.reject)).toBeNull();
    expect(control(CONTROL_LABELS.unpin)).not.toBeNull();
    expect(control(CONTROL_LABELS.reopen_thread)).not.toBeNull();
  } finally {
    view.unmount();
    listComments.mockRestore();
    getMyState.mockRestore();
    putIssueState.mockRestore();
    resolveComment.mockRestore();
    acceptComment.mockRestore();
  }
});

test.each([CONTROL_LABELS.resolve, CONTROL_LABELS.accept, CONTROL_LABELS.pin])(
  "%s on a comment's facts hands the focus to an error that takes the page's place after it",
  async (name) => {
    const suggested = bobsComment("comment-3", {
      anchor: HELD_ANCHOR,
      suggestion: { accepted: null, replace_with: "the drafts store" },
    });
    let comments = [suggested];
    const answer = async (change: Partial<Comment>) => {
      const changed = { ...suggested, ...change };
      comments = [changed];
      return { ...changed, lost: false };
    };
    const sent = [
      spyOn(api, "resolveComment").mockImplementation(() => answer({ resolved: true })),
      spyOn(api, "acceptComment").mockImplementation(() =>
        answer({
          resolved: true,
          suggestion: { accepted: true, replace_with: "the drafts store" },
        })
      ),
      spyOn(api, "putIssueState").mockImplementation(async (_key, input) => ({
        dismissed: input.dismissed ?? [],
        last_read_seq: 0,
        pinned: false,
        seq: input.seq ?? 0,
      })),
    ];
    const reads = [
      spyOn(api, "listComments").mockImplementation(async () => comments),
      spyOn(api, "getMyState").mockResolvedValue(readTo(0)),
    ];
    const client = readsHeld();
    client.setQueryData(["comments", KEY], comments);
    client.setQueryData(["user-state"], readTo(0));
    const node = commentNode(suggested);
    const page = (failed: boolean) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {failed ? (
            <ReplacingError label="Back to inbox" />
          ) : (
            <FocusedNodeProvider>
              <Focus node={node} />
              <FactsOverState />
            </FocusedNodeProvider>
          )}
        </QueryClientProvider>
      </MemoryRouter>
    );
    const view = render(page(false));
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      const pressed = await screen.findByRole("button", { name });
      act(() => pressed.focus());
      await userEvent.setup().keyboard("{Enter}");
      await waitFor(() =>
        expect(sent.reduce((calls, { mock }) => calls + mock.calls.length, 0)).toBe(1)
      );
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);
      view.rerender(page(true));
      expect(screen.getByRole("button", { name: "Back to inbox" })).toHaveFocus();
    } finally {
      stopFocusFixup();
      view.unmount();
      for (const each of [...sent, ...reads]) each.mockRestore();
    }
  }
);

test("a keyboard Resolve keeps the focus on its control while its write is out and once it reads Reopen", async () => {
  const open = bobsComment("comment-5");
  let comments = [open];
  const listComments = spyOn(api, "listComments").mockImplementation(async () => comments);
  const held = Promise.withResolvers<void>();
  const resolveComment = spyOn(api, "resolveComment").mockImplementation(async () => {
    await held.promise;
    const resolved = { ...open, resolved: true };
    comments = [resolved];
    return resolved;
  });
  const client = readsHeld();
  client.setQueryData(["comments", KEY], comments);
  const restoreFocus = emulateChromiumFocusFixup();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <FocusedNodeProvider>
          <Focus node={commentNode(open)} />
          <DetailsFocusedNode issue={issue} state={undefined} />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const resolve = await screen.findByRole("button", { name: CONTROL_LABELS.resolve });
    resolve.focus();
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(resolveComment).toHaveBeenCalledWith("comment-5", keyedAttempt));
    await waitFor(() => expect(resolve.matches(":disabled, [aria-busy='true']")).toBe(true));
    expect(
      document.activeElement,
      "a keyboard Resolve left the focus on the page while its write was out"
    ).toBe(resolve);

    held.resolve();
    const reopen = await screen.findByRole("button", { name: CONTROL_LABELS.reopen_thread });
    expect(reopen, "Reopen is not the control Resolve was").toBe(resolve);
    expect(document.activeElement, "the focus left Reopen once the thread was resolved").toBe(
      reopen
    );
  } finally {
    restoreFocus();
    view.unmount();
    listComments.mockRestore();
    resolveComment.mockRestore();
  }
});

async function decidedElsewhere(when: string, before?: () => Promise<unknown>): Promise<void> {
  const suggested = bobsComment("comment-6", {
    anchor: HELD_ANCHOR,
    suggestion: { accepted: null, replace_with: "the drafts store" },
  });
  const client = readsHeld();
  client.setQueryData(["comments", KEY], [suggested]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <FocusedNodeProvider>
          <Focus node={commentNode(suggested)} />
          <DetailsFocusedNode issue={issue} state={undefined} />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const accept = await screen.findByRole("button", { name: CONTROL_LABELS.accept });
    act(() => accept.focus());
    await before?.();

    act(() =>
      client.setQueryData(
        ["comments", KEY],
        [
          {
            ...suggested,
            resolved: true,
            suggestion: { accepted: true, replace_with: "the drafts store" },
          },
        ]
      )
    );
    expect(accept.isConnected, "Accept stayed once the suggestion was decided").toBe(false);
    expect(screen.getByRole("button", { name: CONTROL_LABELS.reopen_thread })).toBeDefined();
    expect(
      document.activeElement,
      `another session decided the suggestion ${when}, and the focus left the page's body`
    ).toBe(document.body);
  } finally {
    view.unmount();
  }
}

test("a suggestion decided in another session leaves the focus Accept held on the page's body", async () => {
  await decidedElsewhere("while the focus was on Accept");
});

test("a suggestion decided in another session after ArrowDown on Accept leaves the focus on the page's body", async () => {
  await decidedElsewhere("after ArrowDown on Accept", () => userEvent.keyboard("{ArrowDown}"));
});

function drawCommentFacts(comment: Comment) {
  const client = readsHeld();
  client.setQueryData(["comments", KEY], [comment]);
  const node = commentNode(comment);
  const drawn = (of: IssueDetails) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <OutlineWriterProvider issueKey={KEY} openAsks={[]}>
          <FocusedNodeProvider>
            <Focus node={node} />
            <DetailsFocusedNode issue={of} state={undefined} />
          </FocusedNodeProvider>
        </OutlineWriterProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(drawn(issue));
  return {
    client,
    closeIssue: () =>
      view.rerender(drawn({ ...issue, closed_at: "2026-11-18T10:00:00Z", status: "done" })),
    control: (name: string) =>
      within(screen.getByTestId("focused-node-facts")).queryByRole("button", { name }),
    landed: () =>
      waitFor(() =>
        expect(screen.getByTestId("focused-node-facts").getAttribute("data-focused-node")).toBe(
          comment.id
        )
      ),
    read: (...next: Comment[]) =>
      act(() => {
        client.setQueryData(["comments", KEY], next);
      }),
    unmount: view.unmount,
  };
}

const COMMENT_CONTROLS = [
  CONTROL_LABELS.resolve,
  CONTROL_LABELS.accept,
  CONTROL_LABELS.reject,
  CONTROL_LABELS.edit,
];

test("on a closed issue a comment's facts draw no Resolve, Reopen, Accept, Reject or Edit", async () => {
  const suggestion = bobsComment("comment-7", {
    anchor: HELD_ANCHOR,
    author: OWN_COMMENT.author,
    suggestion: { accepted: null, replace_with: "the drafts store" },
  });
  const facts = drawCommentFacts(suggestion);
  try {
    await facts.landed();
    for (const name of COMMENT_CONTROLS) {
      expect(facts.control(name), `the open issue's facts draw no ${name}`).not.toBeNull();
    }

    facts.closeIssue();
    for (const name of COMMENT_CONTROLS) {
      expect(facts.control(name), `the closed issue's facts draw ${name}`).toBeNull();
    }
    facts.read({ ...suggestion, resolved: true });
    expect(
      facts.control(CONTROL_LABELS.reopen_thread),
      "the closed issue's facts draw Reopen"
    ).toBeNull();
    expect(facts.control(CONTROL_LABELS.pin)).not.toBeNull();
  } finally {
    facts.unmount();
  }
});

const REPLACED = { accepted: null, replace_with: "the drafts store" };

type Refusal = Promise<never>;

test.each([
  [
    "Accept",
    "Accepting…",
    (answer: Refusal) => spyOn(api, "acceptComment").mockReturnValue(answer),
    ["Reject", "Resolve"],
  ],
  [
    "Reject",
    "Rejecting…",
    (answer: Refusal) => spyOn(api, "rejectComment").mockReturnValue(answer),
    ["Accept", "Resolve"],
  ],
  [
    "Resolve",
    "Resolving…",
    (answer: Refusal) => spyOn(api, "resolveComment").mockReturnValue(answer),
    ["Accept", "Reject"],
  ],
  [
    "Reopen",
    "Reopening…",
    (answer: Refusal) => spyOn(api, "reopenComment").mockReturnValue(answer),
    ["Accept", "Reject"],
  ],
] as const)(
  "%s of a comment is the one act that says %s while its write is out, and has its own words back once Dispatch refuses it",
  async (name, words, writeWith, others) => {
    const suggestion = bobsComment("comment-7", {
      anchor: HELD_ANCHOR,
      resolved: name === "Reopen",
      suggestion: REPLACED,
    });
    const listComments = spyOn(api, "listComments").mockResolvedValue([suggestion]);
    const answer = Promise.withResolvers<never>();
    const write = writeWith(answer.promise);
    const facts = drawCommentFacts(suggestion);
    try {
      await facts.landed();
      const pressed = screen.getByRole("button", { name });
      await pressHeld(userEvent.setup(), pressed, {
        busy: { words },
        name,
        sent: () => write.mock.calls.length,
      });
      for (const other of others) {
        const held = screen.getByRole("button", { name: other });
        expect(held).toHaveAttribute("aria-disabled", "true");
        expectWords(held, { words: other });
      }

      await act(async () =>
        answer.reject(new ApiError(400, { code: "INVALID_INPUT", error: "refused" }))
      );
      await screen.findByRole("button", { name: CONTROL_LABELS.retry });
      expectWords(pressed, { words: name });
    } finally {
      facts.unmount();
      listComments.mockRestore();
      write.mockRestore();
    }
  }
);

test("an Accept refused because the suggestion was already decided takes Accept, Reject and Resolve away until a new read shows the decision", async () => {
  const suggestion = bobsComment("comment-7", {
    anchor: HELD_ANCHOR,
    suggestion: REPLACED,
  });
  const reread = Promise.withResolvers<Comment[]>();
  const listComments = spyOn(api, "listComments").mockReturnValue(reread.promise);
  const acceptComment = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
  const facts = drawCommentFacts(suggestion);
  try {
    await facts.landed();
    await userEvent.click(screen.getByRole("button", { name: CONTROL_LABELS.accept }));
    await screen.findByText("This suggestion was already decided.");
    expect(facts.control(CONTROL_LABELS.accept)).toBeNull();
    expect(facts.control(CONTROL_LABELS.reject)).toBeNull();
    expect(facts.control(CONTROL_LABELS.retry)).toBeNull();
    expect(facts.control(CONTROL_LABELS.resolve)).toBeNull();
    expect(facts.control(CONTROL_LABELS.pin)).toHaveFocus();

    const rejected = { ...suggestion, suggestion: { ...REPLACED, accepted: false } };
    await act(async () => reread.resolve([{ ...rejected, resolved: true }]));
    await waitFor(() => expect(facts.control(CONTROL_LABELS.reopen_thread)).not.toBeNull());
    facts.read({ ...rejected, resolved: false });
    expect(facts.control(CONTROL_LABELS.resolve)).not.toBeNull();
    expect(listComments).toHaveBeenCalledTimes(1);
    expect(acceptComment).toHaveBeenCalledTimes(1);
  } finally {
    facts.unmount();
    listComments.mockRestore();
    acceptComment.mockRestore();
  }
});

test("an Accept the reader stopped says nothing more once a new read shows the suggestion decided", async () => {
  const suggestion = bobsComment("comment-8", {
    anchor: HELD_ANCHOR,
    suggestion: REPLACED,
  });
  const listComments = spyOn(api, "listComments").mockResolvedValue([suggestion]);
  const acceptComment = spyOn(api, "acceptComment").mockRejectedValue(
    new NetworkError("/api/v1/comments/comment-8/accept", new TypeError("Failed to fetch"))
  );
  const facts = drawCommentFacts(suggestion);
  try {
    await facts.landed();
    await onFakeClock(async () => {
      await userOnFakeClock().click(screen.getByRole("button", { name: CONTROL_LABELS.accept }));
      await stopTheLateWrite(facts.client);
    });
    expect(screen.getByText(/may have been saved/)).toBeDefined();
    expect(facts.control(CONTROL_LABELS.retry)).not.toBeNull();
    act(() => facts.control(CONTROL_LABELS.retry)?.focus());

    facts.read({ ...suggestion, resolved: true, suggestion: { ...REPLACED, accepted: false } });
    await waitFor(() => expect(facts.control(CONTROL_LABELS.reopen_thread)).toHaveFocus());
    expect(screen.queryByText(/may have been saved/)).toBeNull();
    expect(facts.control(CONTROL_LABELS.retry)).toBeNull();
  } finally {
    facts.unmount();
    listComments.mockRestore();
    acceptComment.mockRestore();
  }
});

test("the facts of the reader's own comment draw no Edit once it is deleted", async () => {
  const own = bobsComment("comment-8", { author: OWN_COMMENT.author });
  const facts = drawCommentFacts(own);
  try {
    await facts.landed();
    expect(
      facts.control(CONTROL_LABELS.edit),
      "the reader's own comment draws no Edit"
    ).not.toBeNull();

    facts.read({
      ...own,
      body: "",
      deleted_at: "2026-11-15T11:00:00Z",
      deleted_by: OWN_COMMENT.author,
    });
    expect(
      facts.control(CONTROL_LABELS.edit),
      "the reader's own deleted comment draws Edit"
    ).toBeNull();
    expect(facts.control(CONTROL_LABELS.resolve)).not.toBeNull();
  } finally {
    facts.unmount();
  }
});

test("the facts of a suggestion whose anchor is orphaned draw no Accept or Reject", async () => {
  const suggestion = bobsComment("comment-9", {
    anchor: HELD_ANCHOR,
    suggestion: { accepted: null, replace_with: "the drafts store" },
  });
  const facts = drawCommentFacts(suggestion);
  try {
    await facts.landed();
    expect(
      facts.control(CONTROL_LABELS.accept),
      "a held suggestion draws no Accept"
    ).not.toBeNull();
    expect(
      facts.control(CONTROL_LABELS.reject),
      "a held suggestion draws no Reject"
    ).not.toBeNull();

    facts.read({ ...suggestion, anchor: { ...HELD_ANCHOR, orphaned: true } });
    expect(facts.control(CONTROL_LABELS.accept), "an orphaned suggestion draws Accept").toBeNull();
    expect(facts.control(CONTROL_LABELS.reject), "an orphaned suggestion draws Reject").toBeNull();
    expect(facts.control(CONTROL_LABELS.resolve)).not.toBeNull();
  } finally {
    facts.unmount();
  }
});

test("the facts of a suggestion tied to no text draw Reject and no Accept", async () => {
  const suggestion = bobsComment("comment-11", {
    anchor: HELD_ANCHOR,
    suggestion: { accepted: null, replace_with: "the drafts store" },
  });
  const facts = drawCommentFacts(suggestion);
  try {
    await facts.landed();
    expect(
      facts.control(CONTROL_LABELS.accept),
      "a held suggestion draws no Accept"
    ).not.toBeNull();

    facts.read({ ...suggestion, anchor: null });
    expect(
      facts.control(CONTROL_LABELS.accept),
      "a suggestion tied to no text draws Accept"
    ).toBeNull();
    expect(facts.control(CONTROL_LABELS.reject)).not.toBeNull();
  } finally {
    facts.unmount();
  }
});

test("the facts of a comment under a question draw no Resolve or Reopen", async () => {
  const head = bobsComment("comment-10");
  const facts = drawCommentFacts(head);
  try {
    await facts.landed();
    expect(
      facts.control(CONTROL_LABELS.resolve),
      "a thread's head draws no Resolve"
    ).not.toBeNull();

    const underQuestion = { ...head, ask_id: "ask-1" };
    facts.read(underQuestion);
    expect(
      facts.control(CONTROL_LABELS.resolve),
      "a comment under a question draws Resolve"
    ).toBeNull();
    facts.read({ ...underQuestion, resolved: true });
    expect(
      facts.control(CONTROL_LABELS.reopen_thread),
      "a comment under a question draws Reopen"
    ).toBeNull();
  } finally {
    facts.unmount();
  }
});

function attempt(target: string, over: Partial<CommentDelivery>): CommentDelivery {
  return {
    attempt: 1,
    comment_id: "comment-2",
    created_at: new Date().toISOString(),
    delivery: "btw",
    duplicate: false,
    envelope_id: null,
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: null,
    state: "sent",
    target,
    ...over,
  };
}

test("a delivery that could not reach its agent reads Not delivered with Retry, however old, and a queued one names its wait", async () => {
  const mentioned = bobsComment("comment-2", {
    deliveries: [
      attempt("session:planner", {
        error: "no live session planner",
        first_tried_at: "2026-12-27T10:02:30Z",
        state: "failed",
        stopped_at: "2026-12-28T10:02:42Z",
      }),
      attempt("session:tester", {
        created_at: new Date(Date.now() - 4 * 24 * 60 * 60 * 1000).toISOString(),
        error: "no live session tester",
        state: "failed",
      }),
      attempt("session:reviewer", { state: "queued" }),
      attempt("session:merger", { error: "no live session merger", state: "failed" }),
      attempt("session:merger", { attempt: 2, state: "sent" }),
    ],
  });
  const listComments = spyOn(api, "listComments").mockResolvedValue([mentioned]);
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockImplementation(
    async (_id, target, delivery) => attempt(target ?? "", { attempt: 2, delivery })
  );
  const known = stubKnownSessions();
  const client = readsHeld();
  client.setDefaultOptions({ queries: { retry: false, staleTime: 30_000 } });
  client.setQueryData(["comments", KEY], [mentioned], { updatedAt: Date.now() - 60_000 });
  const drawn = (focused: FocusedNode) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <FocusedNodeProvider>
          <Focus node={focused} />
          <DetailsFocusedNode issue={issue} state={undefined} />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(drawn(commentNode(mentioned)));
  try {
    await waitFor(() =>
      expect(document.querySelectorAll("[data-deliveries] > li")).toHaveLength(5)
    );
    expect(listComments, "the facts read the outline's comments again").not.toHaveBeenCalled();
    const [failed, old, queued, overtaken] = [
      ...document.querySelectorAll<HTMLElement>("[data-deliveries] > li"),
    ];
    if (
      failed === undefined ||
      old === undefined ||
      queued === undefined ||
      overtaken === undefined
    ) {
      throw new Error("the facts draw fewer than four deliveries");
    }
    const retryOf = (row: HTMLElement) =>
      within(row).queryByRole("button", { name: CONTROL_LABELS.retry });
    expect(failed.textContent).toContain(DELIVERY_STATE_WORDS.failed);
    expect(failed.textContent).toContain(
      `no live session planner. First tried at ${momentOnPage("2026-12-27T10:02:30Z")}. Dispatch gave up after 24 hours, at ${momentOnPage("2026-12-28T10:02:42Z")}. ${retryGuidance}`
    );
    expect(failed.textContent).not.toContain(DELIVERY_STATE_WORDS.sent);
    expect(retryOf(failed)).not.toBeNull();
    expect(old.textContent).toContain(DELIVERY_STATE_WORDS.failed);
    expect(retryOf(old)).not.toBeNull();
    expect(overtaken.textContent).toEndWith("no live session merger");
    const reviewer = queued.querySelector('[data-agent-name="reviewer"]')?.textContent;
    expect(queued.textContent).toContain(`Queued: ${reviewer} ${queuedWait}`);
    expect(queued.textContent).not.toContain(DELIVERY_STATE_WORDS.sent);
    expect(retryOf(queued)).toBeNull();

    const roled = bobsComment("comment-2", {
      deliveries: [
        attempt("role:legion-p-core-1-tester", { session_id: "tester-7" }),
        attempt("role:legion-p-core-1-reviewer", {}),
        attempt("role:legion-p-core-1-merger", {
          error: "not sent",
          state: "failed",
          stopped_at: "2026-12-28T10:02:42Z",
        }),
      ],
    });
    listComments.mockResolvedValue([roled]);
    await userEvent.click(within(failed).getByRole("button", { name: CONTROL_LABELS.retry }));

    await waitFor(() =>
      expect(createCommentDelivery).toHaveBeenCalledWith(
        "comment-2",
        "session:planner",
        "btw",
        keyedAttempt
      )
    );
    expect(createCommentDelivery).toHaveBeenCalledTimes(1);

    await waitFor(() =>
      expect(
        document.querySelector('[data-deliveries] [data-agent-name="tester-7"]'),
        "the mention's delivery is not named by the session it reached"
      ).not.toBeNull()
    );
    const [reached, unheld, untaken] = [
      ...document.querySelectorAll<HTMLElement>("[data-deliveries] > li"),
    ];
    expect(reached?.textContent).not.toContain("role:");
    expect(unheld?.textContent).toStartWith(`${CONTROL_LABELS.unnamed_recipient} · `);
    expect(untaken?.textContent).toStartWith("role:legion-p-core-1-merger · ");
    expect(document.activeElement, "the focus fell to the page with the delivery's Retry").toBe(
      screen.getByRole("button", { name: CONTROL_LABELS.resolve })
    );
  } finally {
    view.unmount();
    listComments.mockRestore();
    createCommentDelivery.mockRestore();
    known.mockRestore();
  }
});

test("Retry of one failed delivery is the one Retry that says that it retries while its write is out, and says Retry again once Dispatch refuses it", async () => {
  const known = stubKnownSessions();
  const states = spyOn(api, "listAgentStates").mockResolvedValue([]);
  const answer = Promise.withResolvers<CommentDelivery>();
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockReturnValue(answer.promise);
  const facts = drawCommentFacts(
    bobsComment("comment-2", {
      deliveries: [
        attempt("session:planner", { error: "no live session planner", state: "failed" }),
        attempt("session:tester", { error: "no live session tester", state: "failed" }),
      ],
    })
  );
  try {
    await facts.landed();
    const [other, pressed] = screen.getAllByRole("button", { name: CONTROL_LABELS.retry });
    if (other === undefined || pressed === undefined) {
      throw new Error("the facts offer fewer than two Retries");
    }
    await pressHeld(userEvent.setup(), pressed, {
      busy: { words: "Retrying…" },
      name: "Retry",
      sent: () => createCommentDelivery.mock.calls.length,
    });
    expect(createCommentDelivery).toHaveBeenCalledWith(
      "comment-2",
      "session:tester",
      "btw",
      keyedAttempt
    );
    expect(other).toHaveAttribute("aria-disabled", "true");
    expectWords(other, { words: "Retry" });

    await act(async () =>
      answer.reject(new ApiError(409, { code: "INVALID_INPUT", error: "refused" }))
    );
    await waitFor(() => expect(pressed).not.toHaveAttribute("aria-disabled"));
    expectWords(pressed, { words: "Retry" });
  } finally {
    facts.unmount();
    createCommentDelivery.mockRestore();
    states.mockRestore();
    known.mockRestore();
  }
});

test("a Retry still out when another post is focused leaves that post's Retry to the same agent held under its own words", async () => {
  const known = stubKnownSessions();
  const states = spyOn(api, "listAgentStates").mockResolvedValue([]);
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockReturnValue(
    new Promise(() => {})
  );
  const [first, second] = ["comment-2", "comment-3"].map((id) =>
    bobsComment(id, {
      deliveries: [
        attempt("session:planner", {
          comment_id: id,
          error: "no live session planner",
          state: "failed",
        }),
      ],
    })
  ) as [Comment, Comment];
  const client = readsHeld();
  client.setQueryData(["comments", KEY], [first, second]);
  const drawn = (focused: Comment) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <FocusedNodeProvider>
          <Focus node={commentNode(focused)} />
          <DetailsFocusedNode issue={issue} state={undefined} />
        </FocusedNodeProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(drawn(first));
  try {
    await userEvent.click(await screen.findByRole("button", { name: CONTROL_LABELS.retry }));
    expectWords(screen.getByRole("button", { name: /^Retry/ }), { words: "Retrying…" });

    view.rerender(drawn(second));
    await waitFor(() =>
      expect(screen.getByTestId("focused-node-facts")).toHaveAttribute(
        "data-focused-node",
        second.id
      )
    );
    const other = screen.getByRole("button", { name: /^Retry/ });
    expectWords(other, { words: "Retry" });
    expect(other).toHaveAttribute("aria-disabled", "true");
    expect(createCommentDelivery).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    createCommentDelivery.mockRestore();
    states.mockRestore();
    known.mockRestore();
  }
});

test("the facts of a comment say what each mention's Retry is and offer its other modes, until its agent has the post", async () => {
  const deliveries = [
    attempt("session:planner", { error: "no live session planner", state: "failed" }),
    attempt("session:planner", { attempt: 2, error: RECEIPT_TIMEOUT_CAUSE, state: "failed" }),
    attempt("role:reviewer", { delivery: "steer", state: "queued" }),
    attempt("session:tester", {}),
  ];
  const mentioning = bobsComment("comment-2", { deliveries });
  const createCommentDelivery = spyOn(api, "createCommentDelivery").mockImplementation(
    async (_id, target, delivery) => attempt(target ?? "", { attempt: 3, delivery })
  );
  const listComments = spyOn(api, "listComments").mockResolvedValue([mentioning]);
  const facts = drawCommentFacts(mentioning);
  const rows = () =>
    [...document.querySelectorAll<HTMLElement>("[data-deliveries] > li")].map((row) => ({
      buttons: within(row)
        .queryAllByRole("button")
        .map((button) => button.textContent),
      text: row.textContent ?? "",
    }));
  const buttons = () => rows().map((row) => row.buttons);
  try {
    await facts.landed();
    expect(buttons()).toEqual([
      [],
      [CONTROL_LABELS.retry, "Use Aside instead", "Use Send instead"],
      ["Use Aside instead", "Use BTW instead"],
      ["Send again", "Send again as Aside", "Send again as Send"],
    ]);
    expect(rows()[1]?.text).toContain(`${RECEIPT_TIMEOUT_CAUSE} ${retryGuidance}`);

    facts.read(
      mentioning,
      bobsComment("comment-3", { author: { id: "tester", kind: "session" }, reply_to: "comment-2" })
    );
    expect(buttons().at(-1), "an answered mention offers a mode").toEqual([]);

    facts.read(mentioning);
    await userEvent.click(screen.getByRole("button", { name: "Use BTW instead" }));
    await waitFor(() =>
      expect(createCommentDelivery).toHaveBeenCalledWith(
        "comment-2",
        "role:reviewer",
        "btw",
        keyedAttempt
      )
    );
    await waitFor(() => expect(listComments).toHaveBeenCalled());
  } finally {
    facts.unmount();
    createCommentDelivery.mockRestore();
    listComments.mockRestore();
  }
});

test("the facts of a comment hold each mode its agent does not take, and say so", async () => {
  const mentioning = bobsComment("comment-2", {
    deliveries: [
      attempt("session:planner", { error: "no live session planner", state: "failed" }),
      attempt("session:tester", { delivery: "steer" }),
      attempt("role:reviewer", { withdrawn_at: new Date().toISOString() }),
    ],
  });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      runningAgent({ capabilities: ["steer"], session_id: "planner", title: "Planner" }),
      runningAgent({ capabilities: ["steer"], session_id: "tester", title: "Tester" }),
    ])
  );
  const facts = drawCommentFacts(mentioning);
  try {
    await facts.landed();
    await waitFor(() =>
      expect(
        [...document.querySelectorAll<HTMLElement>("[data-deliveries] > li")].map((row) =>
          within(row)
            .queryAllByRole("button")
            .map((button) => [button.textContent, button.getAttribute("aria-disabled")])
        )
      ).toEqual([
        [
          ["Use Aside instead", "true"],
          ["Use Send instead", null],
        ],
        [
          ["Send again", null],
          ["Send again as Aside", "true"],
          ["Send again as BTW", "true"],
        ],
        [
          ["Retry", null],
          ["Use Aside instead", null],
          ["Use Send instead", null],
        ],
      ])
    );
    const [failed, sent] = document.querySelectorAll<HTMLElement>("[data-deliveries] > li");
    expect(failed).toHaveTextContent("Planner no longer supports BTW.");
    expect(sent).toHaveTextContent("Tester does not support Aside.");
  } finally {
    facts.unmount();
    agents.mockRestore();
  }
});

test("a delivery fact links its session only once the delivery found it or Dispatch has a record of it", async () => {
  const known = stubKnownSessions(async (sessions) =>
    sessions
      .filter((session) => session === "recorded")
      .map((session) => ({ session_id: session, title: null }))
  );
  const states = spyOn(api, "listAgentStates").mockResolvedValue([]);
  const facts = drawCommentFacts(
    bobsComment("comment-2", {
      deliveries: [
        attempt("session:waiting", { state: "pending" }),
        attempt("session:nobody", { error: "no live session nobody", state: "failed" }),
        attempt("session:recorded", { error: "no live session recorded", state: "failed" }),
        attempt("session:found", { session_id: "found", state: "queued" }),
      ],
    })
  );
  try {
    await facts.landed();
    const names = () =>
      [...document.querySelectorAll<HTMLElement>("[data-deliveries] > li")].map((row) => {
        const name = row.querySelector<HTMLElement>("[data-agent-name]");
        const link = name?.querySelector("a")?.getAttribute("href");
        return [name?.dataset.agentName, name?.querySelector('[role="img"]') !== null, link];
      });
    await waitFor(() =>
      expect(names()).toEqual([
        ["waiting", true, undefined],
        ["nobody", true, undefined],
        ["recorded", true, "/agents/recorded/live"],
        ["found", true, "/agents/found/live"],
      ])
    );
  } finally {
    facts.unmount();
    states.mockRestore();
    known.mockRestore();
  }
});

test("a queued mention kept for a role reads as kept for the role's next session", async () => {
  const facts = drawCommentFacts(
    bobsComment("comment-2", {
      deliveries: [
        attempt("role:legion-p-core-1-reviewer", { state: "queued" }),
        attempt("role:legion-p-core-1-tester", { session_id: "tester-7", state: "queued" }),
      ],
    })
  );
  try {
    await facts.landed();
    await waitFor(() =>
      expect(document.querySelectorAll("[data-deliveries] > li")).toHaveLength(2)
    );
    const [kept, stored] = [...document.querySelectorAll<HTMLElement>("[data-deliveries] > li")];
    expect(kept?.textContent).toContain(
      `Kept for role:legion-p-core-1-reviewer: ${keptForRoleWait}`
    );
    expect(kept?.textContent).not.toContain(queuedWait);
    expect(stored?.textContent).toContain(`Queued: `);
    expect(stored?.textContent).toContain(queuedWait);
    expect(stored?.textContent).not.toContain(keptForRoleWait);
  } finally {
    facts.unmount();
  }
});

test("a withdrawn attempt reads withdrawn in the focused comment's facts", async () => {
  const facts = drawCommentFacts(
    bobsComment("comment-2", {
      deliveries: [
        attempt("session:planner", { state: "sent", withdrawn_at: "2026-11-18T10:00:00Z" }),
      ],
    })
  );
  try {
    await facts.landed();
    const [row] = await waitFor(() => {
      const rows = [...document.querySelectorAll<HTMLElement>("[data-deliveries] > li")];
      expect(rows).toHaveLength(1);
      return rows;
    });
    expect(row?.textContent).toContain("A stop withdrew this message before it ran.");
    expect(row?.textContent).not.toContain(DELIVERY_STATE_WORDS.sent);
  } finally {
    facts.unmount();
  }
});

function claim(seq: number): DispatchEvent {
  return {
    actor: { id: "planner", kind: "session" },
    created_at: new Date(Date.now() - (10 - seq) * 1000).toISOString(),
    id: seq,
    issue_key: KEY,
    notify: false,
    payload: {},
    seq,
    type: "issue.claimed",
  } as DispatchEvent;
}

interface DrawerHold {
  isOpen?: boolean;
  navigate?: NavigateFunction;
  open?: (open: boolean) => void;
  read?: (state: UserState) => void;
}

function HistoryInDrawer({ hold, of = issue }: { hold: DrawerHold; of?: IssueDetails }): ReactNode {
  const [open, setOpen] = useState(false);
  const [state, setState] = useState(() => readTo(2));
  hold.isOpen = open;
  hold.open = setOpen;
  hold.navigate = useNavigate();
  hold.read = setState;
  const drawer: MarginDrawer = {
    closedByReader: () => false,
    open,
    setOpen,
    setPage: () => undefined,
  };
  return (
    <FollowingReaderActsProvider>
      <MarginSlotProvider drawer={drawer}>
        <DetailsHistory issue={of} state={state} />
      </MarginSlotProvider>
    </FollowingReaderActsProvider>
  );
}

const HISTORY_UNITS = "[data-history-day] > ol > li";

test("the line that says what is new holds across a close and an open of Details", async () => {
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue(
    [4, 3, 2, 1].map((seq) => claim(seq))
  );
  const hold: DrawerHold = {};
  const outlineReads = [
    spyOn(api, "listComments").mockResolvedValue([OWN_COMMENT]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
  ];
  const client = readsHeld();
  client.setDefaultOptions({ queries: { retry: false, staleTime: 30_000 } });
  const minuteAgo = { updatedAt: Date.now() - 60_000 };
  client.setQueryData(["asks", KEY], [], minuteAgo);
  client.setQueryData(["comments", KEY], [OWN_COMMENT], minuteAgo);
  const drawn = () =>
    [...document.querySelectorAll(HISTORY_UNITS)].map(
      (entry) => entry.getAttribute("data-event-seq") ?? entry.textContent
    );
  const atTheMark = ["4", "3", CONTROL_LABELS.history_unread, "2", "1"];
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
      <QueryClientProvider client={client}>
        <HistoryInDrawer hold={hold} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(screen.queryByTestId("issue-history")).toBeNull();
    expect(getIssueEvents).not.toHaveBeenCalled();

    act(() => hold.open?.(true));
    await waitFor(() => expect(drawn()).toEqual(atTheMark));
    expect(
      outlineReads.map((read) => read.mock.calls.length),
      "the history read the outline's comments or asks again"
    ).toEqual([0, 0]);

    act(() => hold.open?.(false));
    expect(screen.queryByTestId("issue-history")).toBeNull();
    act(() => hold.read?.(readTo(4)));
    act(() => hold.open?.(true));

    await waitFor(() => expect(document.querySelectorAll("[data-event-seq]")).toHaveLength(4));
    expect(drawn()).toEqual(atTheMark);
    expect(outlineReads.map((read) => read.mock.calls.length)).toEqual([0, 0]);
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
    for (const read of outlineReads) read.mockRestore();
  }
});

function stepsReads(): Mock<typeof api.listSteps> {
  return api.listSteps as unknown as Mock<typeof api.listSteps>;
}

function handoffsReads(): Mock<typeof api.listHandoffs> {
  return api.listHandoffs as unknown as Mock<typeof api.listHandoffs>;
}

function stepsOf(...records: (Partial<StepRecord> & Pick<StepRecord, "id">)[]): IssueSteps {
  return {
    issue: KEY,
    tasks: [
      {
        document: null,
        needs: null,
        steps: records.map((fields) => stepRecord(fields)),
        task: "default",
      },
    ],
  };
}

function historyRuns(): string[] {
  return [...document.querySelectorAll('[data-testid="issue-history"] [data-step-run]')].map(
    (run) => run.getAttribute("data-step-run") ?? ""
  );
}

function legionAnswer(revision: number): LegionIssueResponse {
  return {
    configured: true,
    issue: KEY,
    project: "CORE",
    read: { at: "2026-11-19T11:00:00Z", error: null, ok: true },
    runs_revision: revision,
    state: {
      blocked_by: [],
      needs: [],
      phase: "implementing",
      phase_since: "2026-11-19T10:00:00Z",
      phase_start_seen: true,
      roles: [{ role: "implementer", state: "working", in_turn: true }],
      slot: 0,
      waiting_line: null,
      waiting_on: null,
    },
  };
}

function revisionDelta(sub: string, seq: number, revision: number) {
  return {
    changed_at: null,
    counts: {},
    items: {},
    maps: {},
    revs: { fields: { runs_revision: String(seq) } },
    seq: String(seq),
    set: { runs_revision: revision },
    sub,
    type: "delta" as const,
  };
}

function legionSubscribes(socket: FakeLiveSocket) {
  return socket
    .subscribes()
    .filter((frame) => frame.view.kind === "legion_issue" && frame.view.issue === KEY);
}

describe("the runs are read as their table says", () => {
  test("D1: Details opening reads the runs at once and at each catch-up time", async () => {
    await onFakeClock(async () => {
      setSystemTime(NOON);
      const sockets = installFakeLiveSockets();
      const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
      const outlineReads = [
        spyOn(api, "listComments").mockResolvedValue([OWN_COMMENT]),
        spyOn(api, "listIssueAsks").mockResolvedValue([]),
      ];
      const readsAt: number[] = [];
      let openedAt = Date.now();
      let answer = stepsOf();
      stepsReads().mockImplementation(async () => {
        readsAt.push(Date.now() - openedAt);
        return answer;
      });
      const client = readsHeld();
      const hold: DrawerHold = {};
      const view = render(
        <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
          <QueryClientProvider client={client}>
            <HistoryInDrawer hold={hold} />
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        await tick(0);
        expect(readsAt, "the runs were read with Details shut").toEqual([]);
        openedAt = Date.now();
        act(() => hold.open?.(true));
        await tick(1_900, 100);
        expect(readsAt, "opening Details sent more than one request for the runs").toEqual([0]);

        answer = stepsOf({ id: "late", started_at: new Date(Date.now()).toISOString() });
        await tick(100, 100);
        expect(readsAt).toEqual([0, 2_000]);
        expect(historyRuns(), "the run the catch-up's next read brought is not drawn").toEqual([
          "late",
        ]);
        await tick(3_000, 100);
        expect(readsAt).toEqual([0, 2_000, 5_000]);

        act(() => hold.open?.(false));
        await tick(600_000, 1_000);
        expect(readsAt, "the runs were read after Details shut").toHaveLength(3);

        const againAt = Date.now() - openedAt;
        act(() => hold.open?.(true));
        await tick(2_000, 100);
        expect(readsAt.slice(3)).toEqual([againAt, againAt + 2_000]);
      } finally {
        view.unmount();
        liveSocketFor(client).close();
        sockets.restore();
        getIssueEvents.mockRestore();
        for (const read of outlineReads) read.mockRestore();
      }
    });
  });

  async function openedWithRevision(): Promise<{
    readsAt: number[];
    restore: () => void;
    sinceOpening: () => number;
    socket: FakeLiveSocket;
    sub: string;
  }> {
    setSystemTime(NOON);
    const sockets = installFakeLiveSockets();
    const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
    const readsAt: number[] = [];
    const openedAt = Date.now();
    const client = readsHeld();
    const hold: DrawerHold = {};
    const view = render(
      <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
        <QueryClientProvider client={client}>
          <HistoryInDrawer hold={hold} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const restore = () => {
      view.unmount();
      liveSocketFor(client).close();
      sockets.restore();
      getIssueEvents.mockRestore();
    };
    stepsReads().mockImplementation(async () => {
      readsAt.push(Date.now() - openedAt);
      return stepsOf();
    });
    act(() => hold.open?.(true));
    await tick(0);
    const socket = sockets.latest();
    act(() => socket.open());
    const [subscription] = legionSubscribes(socket);
    if (subscription === undefined) {
      restore();
      throw new Error("open Details subscribed no Legion state");
    }
    act(() => socket.receive(snapshotFrame(subscription.sub, legionAnswer(4))));
    await tick(0);
    return {
      readsAt,
      restore,
      sinceOpening: () => Date.now() - openedAt,
      socket,
      sub: subscription.sub,
    };
  }

  test("D3: a new runs' revision reads the runs at once", async () => {
    await onFakeClock(async () => {
      const opened = await openedWithRevision();
      try {
        await tick(1_500, 100);
        stepsReads().mockImplementation(async () => {
          opened.readsAt.push(opened.sinceOpening());
          return stepsOf({ id: "written", started_at: new Date(Date.now()).toISOString() });
        });
        const movedAt = opened.sinceOpening();
        act(() => opened.socket.receive(revisionDelta(opened.sub, 2, 5)));
        await tick(0);
        expect(opened.readsAt, "a new runs' revision did not read the runs at once").toEqual([
          0,
          movedAt,
        ]);
        expect(historyRuns(), "the run the new revision brought is not drawn").toEqual(["written"]);
      } finally {
        opened.restore();
      }
    });
  });

  test("D6: a project that names no daemon draws no block and still follows the revision", async () => {
    await onFakeClock(async () => {
      setSystemTime(NOON);
      const sockets = installFakeLiveSockets();
      const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
      const readsAt: number[] = [];
      let openedAt = Date.now();
      stepsReads().mockImplementation(async () => {
        readsAt.push(Date.now() - openedAt);
        return { issue: KEY, tasks: [] };
      });
      const client = readsHeld();
      const hold: DrawerHold = {};
      const view = render(
        <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
          <QueryClientProvider client={client}>
            <HistoryInDrawer hold={hold} />
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        await tick(0);
        openedAt = Date.now();
        act(() => hold.open?.(true));
        await tick(0);
        const socket = sockets.latest();
        act(() => socket.open());
        const [subscription] = legionSubscribes(socket);
        if (subscription === undefined) throw new Error("open Details subscribed no Legion state");
        act(() =>
          socket.receive(
            snapshotFrame(subscription.sub, {
              configured: false,
              issue: KEY,
              project: "CORE",
              read: null,
              runs_revision: 4,
              state: null,
            })
          )
        );
        await tick(0);
        expect(
          screen.queryByRole("region", { name: CONTROL_LABELS.legion.heading }),
          "a project that names no daemon drew the Legion block"
        ).toBeNull();
        expect(screen.queryByText(CONTROL_LABELS.legion.heading)).toBeNull();

        await tick(1_500, 100);
        expect(readsAt, "the first runs' revision read the runs").toEqual([0]);
        const movedAt = Date.now() - openedAt;
        act(() =>
          socket.receive({
            changed_at: null,
            counts: {},
            items: {},
            maps: {},
            revs: { fields: { runs_revision: "2" } },
            seq: "2",
            set: { runs_revision: 5 },
            sub: subscription.sub,
            type: "delta",
          })
        );
        await tick(0);
        expect(readsAt, "a new runs' revision did not read the runs at once").toEqual([0, movedAt]);
        expect(screen.queryByText(CONTROL_LABELS.legion.heading)).toBeNull();
      } finally {
        view.unmount();
        liveSocketFor(client).close();
        sockets.restore();
        getIssueEvents.mockRestore();
      }
    });
  });
});

function listedHandoff(id: string, ago: number): HandoffSummary {
  return {
    author: { id: "fedcba9876543210", kind: "session", origin: { session_title: "Implementer" } },
    created_at: new Date(Date.now() - ago * 1000).toISOString(),
    id,
    issue_key: KEY,
    phase: "implement",
    version: 1,
  };
}

function foldControl(id: string): HTMLElement {
  const found = document
    .querySelector(`[data-handoff-line="${id}"]`)
    ?.parentElement?.querySelector<HTMLElement>("button[aria-expanded]");
  if (found == null) throw new Error(`the history draws no handoff ${id}`);
  return found;
}

function folded(id: string): boolean {
  return foldControl(id).getAttribute("aria-expanded") === "false";
}

describe("a fold lasts while the reader stays on the issue", () => {
  async function openWith(
    handoffs: readonly HandoffSummary[],
    shown: string,
    events: readonly DispatchEvent[] = [claim(1)]
  ) {
    const sockets = installFakeLiveSockets();
    const near = installIntersectionObserver();
    const reads = [
      spyOn(api, "getIssueEvents").mockResolvedValue([...events]),
      spyOn(api, "getHandoffBodies").mockImplementation(async (_key, ids) => ({
        bodies: ids.map((id) => ({ body: JSON.stringify({ summary: `The body of ${id}` }), id })),
        left: [],
      })),
      spyOn(api, "listComments").mockResolvedValue([]),
      spyOn(api, "listIssueAsks").mockResolvedValue([]),
    ];
    handoffsReads().mockResolvedValue([...handoffs]);
    const client = readsHeld();
    const hold: DrawerHold = {};
    const drawIn = (of: IssueDetails) => (
      <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
        <QueryClientProvider client={client}>
          <HistoryInDrawer hold={hold} of={of} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const view = render(drawIn(issue));
    act(() => hold.open?.(true));
    await waitFor(() =>
      expect(document.querySelector(`[data-handoff-line="${shown}"]`)).not.toBeNull()
    );
    await act(async () => {
      for (const element of near.observed()) near.show(element);
    });
    await screen.findByText(`The body of ${shown}`);
    return {
      client,
      hold,
      redraw: (of: IssueDetails) => view.rerender(drawIn(of)),
      restore: () => {
        view.unmount();
        liveSocketFor(client).close();
        sockets.restore();
        near.restore();
        for (const read of reads) read.mockRestore();
      },
    };
  }

  test("C1: Hide fields folds the handoff, and Show fields opens it", async () => {
    const opened = await openWith([listedHandoff("handoff-1", 2)], "handoff-1");
    try {
      await userEvent.click(foldControl("handoff-1"));
      expect(folded("handoff-1")).toBe(true);
      expect(foldControl("handoff-1")).toHaveTextContent(CONTROL_LABELS.show_fields);
      expect(screen.queryByText("The body of handoff-1")).toBeNull();
      await userEvent.click(foldControl("handoff-1"));
      expect(folded("handoff-1")).toBe(false);
      await screen.findByText("The body of handoff-1");
    } finally {
      opened.restore();
    }
  });

  test("C2: the fold stays when Details shuts and opens", async () => {
    const opened = await openWith([listedHandoff("handoff-1", 2)], "handoff-1");
    try {
      await userEvent.click(foldControl("handoff-1"));
      act(() => opened.hold.open?.(false));
      expect(screen.queryByTestId("issue-history")).toBeNull();
      act(() => opened.hold.open?.(true));
      await waitFor(() =>
        expect(document.querySelector('[data-handoff-line="handoff-1"]')).not.toBeNull()
      );
      expect(folded("handoff-1"), "Details opened again drew the folded handoff open").toBe(true);
    } finally {
      opened.restore();
    }
  });

  test("C3: the fold stays when a run arrives and takes the handoff into its entry", async () => {
    const opened = await openWith([listedHandoff("handoff-1", 2)], "handoff-1");
    try {
      await userEvent.click(foldControl("handoff-1"));
      expect(historyRuns()).toEqual([]);
      stepsReads().mockResolvedValue(
        stepsOf({ id: "reporter", report: "handoff-1", started_at: new Date().toISOString() })
      );
      setSystemTime(new Date(NOON.getTime() + 2_000));
      act(() =>
        refreshQueries(opened.client, [{ exact: true, queryKey: issueStepsQuery(KEY).queryKey }])
      );
      await waitFor(() => expect(historyRuns()).toEqual(["reporter"]));
      expect(
        document.querySelector('[data-step-run="reporter"] [data-handoff-line="handoff-1"]'),
        "the run's entry does not hold the handoff it reports"
      ).not.toBeNull();
      expect(folded("handoff-1"), "the run's arrival drew the folded handoff open").toBe(true);
    } finally {
      opened.restore();
    }
  });

  test("C4: the fold stays when Show more draws the next entries", async () => {
    const claims = Array.from({ length: 25 }, (_, index) => claim(index + 1));
    const opened = await openWith([listedHandoff("handoff-1", -60)], "handoff-1", claims);
    try {
      await userEvent.click(foldControl("handoff-1"));
      const more = screen.getByRole("button", { name: SHOW_MORE });
      await userEvent.click(more);
      await waitFor(() =>
        expect(
          document.querySelectorAll("[data-history-day] > ol > [data-history-entry]")
        ).toHaveLength(26)
      );
      expect(folded("handoff-1"), "Show more drew the folded handoff open").toBe(true);
    } finally {
      opened.restore();
    }
  });

  test("C5: the handoff's address opens it once for each following, and the reader's next fold stays", async () => {
    const handoff = "0195f3a4-0000-7000-8000-0000000000c5";
    const opened = await openWith([listedHandoff(handoff, 2)], handoff);
    const address = `/issues/${KEY}/handoffs/${handoff}`;
    try {
      await userEvent.click(foldControl(handoff));
      act(() => opened.hold.navigate?.(address));
      await waitFor(() =>
        expect(folded(handoff), "the handoff's address left it folded").toBe(false)
      );
      await userEvent.click(foldControl(handoff));
      await act(async () => {});
      expect(folded(handoff), "the address opened the handoff again at one following").toBe(true);
      act(() => opened.hold.navigate?.(address));
      await waitFor(() =>
        expect(folded(handoff), "the address followed again left it folded").toBe(false)
      );
    } finally {
      opened.restore();
    }
  });

  test("C6: another issue starts with no fold", async () => {
    const opened = await openWith([listedHandoff("handoff-1", 2)], "handoff-1");
    const other = { ...issue, key: "CORE-2" } as IssueDetails;
    try {
      await userEvent.click(foldControl("handoff-1"));
      opened.redraw(other);
      await waitFor(() =>
        expect(document.querySelector('[data-handoff-line="handoff-1"]')).not.toBeNull()
      );
      expect(folded("handoff-1"), "another issue's page drew a handoff folded").toBe(false);
      opened.redraw(issue);
      await waitFor(() =>
        expect(document.querySelector('[data-handoff-line="handoff-1"]')).not.toBeNull()
      );
      expect(folded("handoff-1"), "the issue's page come back to kept the fold").toBe(false);
    } finally {
      opened.restore();
    }
  });
});

const AGENTS_THREAD: MessageRead = {
  message: {
    author: { id: "legion-daemon:CORE", kind: "session" },
    body: "The daemon's own words.",
    broadcast_id: null,
    created_at: new Date(NOON.getTime() - 60_000).toISOString(),
    deliveries: [],
    ...messageCorrectionFields(),
    id: "message-agents",
    in_reply_to: null,
    issue_key: KEY,
    reply_block: null,
    target: null,
  },
  replies: [],
};

function agentsThreadClient() {
  const getIssueCoverage = spyOn(api, "getIssueCoverage").mockResolvedValue({
    requirements: [],
  } as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const client = readsHeld();
  client.setQueryData(["comments", KEY], [OWN_COMMENT, ...movedThreads([AGENTS_THREAD])]);
  client.setQueryData(issueResultsQuery(KEY).queryKey, { checks: [] } as never);
  client.setQueryData(["decisions", KEY], { decisions: [], document: null, open_questions: [] });
  return { client, getIssueCoverage, names };
}

test("an agents' turn's address opens Details at it once every read the outline lands by has answered", async () => {
  const coverage = Promise.withResolvers<IssueCoverage>();
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
  const { client, getIssueCoverage, names } = agentsThreadClient();
  getIssueCoverage.mockImplementation(() => coverage.promise);
  const id = AGENTS_THREAD.message.id;
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ id, key: KEY, kind: "message" })]}>
      <QueryClientProvider client={client}>
        <HistoryInDrawer hold={{}} of={{ ...issueDetails(), artifacts: [] }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => {});
    expect(
      screen.queryByTestId("issue-history"),
      "Details opened at the agents' turn while a read the outline lands by was out"
    ).toBeNull();
    expect(getIssueCoverage, "nothing read the outline's coverage").toHaveBeenCalledTimes(1);

    await act(async () => coverage.resolve({ requirements: [] } as never));
    await waitFor(() =>
      expect(
        turnMarked(id),
        "the agents' turn's address did not open Details with the turn marked"
      ).toBe(true)
    );
  } finally {
    view.unmount();
    for (const spy of [getIssueCoverage, getIssueEvents, names]) spy.mockRestore();
  }
});

test("an agents' turn's address draws the history down to it, and each following of it brings it into view again", async () => {
  const log = Array.from({ length: 25 }, (_, index) => claimMade(25 - index, index + 1));
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue(log);
  const { client, getIssueCoverage, names } = agentsThreadClient();
  const id = AGENTS_THREAD.message.id;
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.getAttribute("data-history-item") === id
      ? new DOMRect(0, 2000, 100, 100)
      : real.call(this);
  });
  const root = document.documentElement;
  const port = Object.getOwnPropertyDescriptor(root, "clientHeight");
  Object.defineProperty(root, "clientHeight", {
    configurable: true,
    get: () => window.innerHeight,
  });
  const scrolls = spyOn(window, "scrollBy").mockImplementation(() => {});
  const landings = () =>
    scrolls.mock.calls.filter(([x, y]) => x === 0 && y === 2050 - window.innerHeight / 2).length;
  const hold: DrawerHold = {};
  const address = buildIssuePath({ id, key: KEY, kind: "message" });
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={client}>
        <HistoryInDrawer hold={hold} of={{ ...issueDetails(), artifacts: [] }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => {
      expect(turnMarked(id), "the agents' turn's address marked no turn").toBe(true);
      expect(landings(), "the agents' turn's address did not bring the turn into view").toBe(1);
    });
    expect(
      document.querySelectorAll("[data-history-day] > ol > [data-history-entry]"),
      "the history is not drawn down to the turn the address names"
    ).toHaveLength(26);
    expect(hold.isOpen).toBe(true);

    act(() => hold.navigate?.(address));
    await waitFor(() =>
      expect(
        landings(),
        "the agents' turn's address followed again did not bring the turn into view again"
      ).toBe(2)
    );
    expect(turnMarked(id)).toBe(true);
  } finally {
    view.unmount();
    for (const spy of [getIssueCoverage, getIssueEvents, names, scrolls, rect]) spy.mockRestore();
    if (port === undefined) Reflect.deleteProperty(root, "clientHeight");
    else Object.defineProperty(root, "clientHeight", port);
  }
});

test("the address of an agent's note opens Details at its turn, as that of the daemon's thread beside it does", async () => {
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
  const { client, getIssueCoverage, names } = agentsThreadClient();
  const note: MessageRead = {
    message: {
      ...AGENTS_THREAD.message,
      author: { id: "planner-session", kind: "session" },
      body: "The planner's note to the issue's people.",
      id: "message-note",
    },
    replies: [],
  };
  client.setQueryData(["comments", KEY], [OWN_COMMENT, ...movedThreads([AGENTS_THREAD, note])]);
  const hold: DrawerHold = {};
  const view = render(
    <MemoryRouter
      initialEntries={[buildIssuePath({ id: note.message.id, key: KEY, kind: "message" })]}
    >
      <QueryClientProvider client={client}>
        <HistoryInDrawer hold={hold} of={{ ...issueDetails(), artifacts: [] }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => {
      expect(hold.isOpen, "the address of an agent's note left Details shut").toBe(true);
      expect(turnMarked(note.message.id)).toBe(true);
    });

    const id = AGENTS_THREAD.message.id;
    act(() => hold.navigate?.(buildIssuePath({ id, key: KEY, kind: "message" })));
    await waitFor(() => {
      expect(hold.isOpen, "the address of the daemon's thread left Details shut").toBe(true);
      expect(turnMarked(id)).toBe(true);
    });
  } finally {
    view.unmount();
    for (const spy of [getIssueCoverage, getIssueEvents, names]) spy.mockRestore();
  }
});

function turnMarked(id: string): boolean {
  return (
    document.querySelector(`[data-history-item="${id}"]`)?.getAttribute("aria-current") === "true"
  );
}

function readAgainFromNothing(client: QueryClient, queryKey: readonly unknown[]): void {
  act(() => {
    void client.resetQueries({ queryKey });
  });
}

async function readCommentsAgainFromNothing(
  client: QueryClient,
  answer: (comments: Comment[]) => void
): Promise<void> {
  readAgainFromNothing(client, ["comments", KEY]);
  await waitFor(() =>
    expect(
      screen.queryByTestId("issue-history"),
      "the outline's comments read out again with nothing held left the agents' turn told"
    ).toBeNull()
  );
  await act(async () => answer([OWN_COMMENT, ...movedThreads([AGENTS_THREAD])]));
  await waitFor(() =>
    expect(
      turnMarked(AGENTS_THREAD.message.id),
      "the comments read answered again, and the history marked no turn"
    ).toBe(true)
  );
  await nextFrames(2);
}

test("a fragment typed at the history's address opens Details again, though the reader closed it", async () => {
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
  const hold: DrawerHold = {};
  const activity = buildIssuePath({ key: KEY, kind: "activity" });
  const view = renderAtBrowserEntry(
    activity,
    <QueryClientProvider client={readsHeld()}>
      <HistoryInDrawer hold={hold} />
    </QueryClientProvider>
  );
  try {
    await waitFor(() =>
      expect(hold.isOpen, "a load of the history's address left Details shut").toBe(true)
    );
    act(() => hold.open?.(false));

    view.follow(`${activity}#history`);
    await waitFor(() =>
      expect(
        hold.isOpen,
        "a fragment typed at the history's address, under the one key the browser gives its entries, left Details shut after the reader closed it"
      ).toBe(true)
    );
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("a closed Details stays closed when the outline's reads answer again for the same following of an agents' turn's address, and after a fragment typed there while a read the outline lands by is out, opens once at the turn and stays closed at a later answer of the reads", async () => {
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
  let comments = Promise.withResolvers<Comment[]>();
  const listComments = spyOn(api, "listComments").mockImplementation(() => comments.promise);
  const { client, getIssueCoverage, names } = agentsThreadClient();
  const hold: DrawerHold = {};
  const id = AGENTS_THREAD.message.id;
  const address = buildIssuePath({ id, key: KEY, kind: "message" });
  const view = renderAtBrowserEntry(
    address,
    <QueryClientProvider client={client}>
      <HistoryInDrawer hold={hold} of={{ ...issueDetails(), artifacts: [] }} />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => {
      expect(turnMarked(id), "the agents' turn's address marked no turn in the history").toBe(true);
      expect(hold.isOpen, "the agents' turn's address left Details shut").toBe(true);
    });
    act(() => hold.open?.(false));

    await readCommentsAgainFromNothing(client, comments.resolve);
    expect(
      hold.isOpen,
      "the outline's reads answered again for the same following of the agents' turn's address, and Details opened again after the reader closed it"
    ).toBe(false);

    const coverage = Promise.withResolvers<IssueCoverage>();
    getIssueCoverage.mockImplementation(() => coverage.promise);
    readAgainFromNothing(client, issueCoverageQuery(KEY).queryKey);
    view.follow(`${address}#reply`);
    await waitFor(() =>
      expect(
        screen.queryByTestId("issue-history"),
        "a fragment typed while the outline's coverage was out left the agents' turn told"
      ).toBeNull()
    );
    expect(hold.isOpen, "a fragment typed while a read was out opened Details").toBe(false);

    await act(async () => coverage.resolve({ requirements: [] } as never));
    await waitFor(() => {
      expect(turnMarked(id), "the coverage answered, and the history marked no turn").toBe(true);
      expect(
        hold.isOpen,
        "the coverage answered after the fragment typed at the agents' turn's address, and Details stayed shut"
      ).toBe(true);
    });
    act(() => hold.open?.(false));
    await nextFrames(2);
    expect(
      hold.isOpen,
      "Details opened again at the turn the fragment's following told, after the reader closed it"
    ).toBe(false);

    comments = Promise.withResolvers<Comment[]>();
    await readCommentsAgainFromNothing(client, comments.resolve);
    expect(
      hold.isOpen,
      "a later answer of the outline's reads in the fragment's following opened Details again after the reader closed it"
    ).toBe(false);
  } finally {
    view.unmount();
    for (const spy of [getIssueCoverage, getIssueEvents, listComments, names]) {
      spy.mockRestore();
    }
  }
});

test("Back to the history's address from the issue's own address opens Details again, though the reader closed it", async () => {
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
  const hold: DrawerHold = {};
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: KEY, kind: "activity" })]}>
      <QueryClientProvider client={readsHeld()}>
        <HistoryInDrawer hold={hold} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(hold.isOpen, "a load of the history's address left Details shut").toBe(true)
    );
    act(() => hold.open?.(false));
    act(() => hold.navigate?.(`/issues/${KEY}`));
    await nextFrames(2);
    expect(hold.isOpen, "the issue's own address opened Details").toBe(false);

    act(() => hold.navigate?.(-1));
    await waitFor(() =>
      expect(
        hold.isOpen,
        "Back to the history's address from the issue's own address left Details shut"
      ).toBe(true)
    );
  } finally {
    view.unmount();
    getIssueEvents.mockRestore();
  }
});

test("Back to the history's address from a comment's address with a row of the outline opens Details again, though the reader closed it there", async () => {
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
  const { client, getIssueCoverage, names } = agentsThreadClient();
  const hold: DrawerHold = {};
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: KEY, kind: "activity" })]}>
      <QueryClientProvider client={client}>
        <HistoryInDrawer hold={hold} of={{ ...issueDetails(), artifacts: [] }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(hold.isOpen, "a load of the history's address left Details shut").toBe(true)
    );
    act(() => hold.navigate?.(buildIssuePath({ id: OWN_COMMENT.id, key: KEY, kind: "comment" })));
    act(() => hold.open?.(false));
    await nextFrames(2);
    expect(hold.isOpen, "the address of a comment with a row of the outline opened Details").toBe(
      false
    );

    act(() => hold.navigate?.(-1));
    await waitFor(() =>
      expect(
        hold.isOpen,
        "Back to the history's address from a comment's address with a row of the outline left Details shut"
      ).toBe(true)
    );
  } finally {
    view.unmount();
    for (const spy of [getIssueCoverage, getIssueEvents, names]) spy.mockRestore();
  }
});

const BOX_TOP = 50;
const BOX_HEIGHT = 850;

function whollyInBox(rect: Pick<DOMRect, "bottom" | "top">): boolean {
  return rect.top >= BOX_TOP && rect.bottom <= BOX_TOP + BOX_HEIGHT;
}

const ROW_HEIGHT = 40;
const GROWTH = 300;

function IssueScope(): null {
  useKeymapScope("issue");
  return null;
}

const READ_THROUGH_TWO = readTo(2);

const ENTRY_HEIGHT = 50;
const HISTORY_LINE = 20;
const HISTORY_BLOCK = '[data-testid="issue-history"]';

interface PeopleHold {
  draw?: () => void;
  navigate?: NavigateFunction;
  open?: (open: boolean) => void;
}

function PeopleSection({ of }: { of: IssueDetails }): ReactNode {
  const sections = useMarginSections();
  return (
    <PropertySection
      drawerBox={document.querySelector<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}]`)}
      name="people"
      sections={sections}
    >
      <DetailsPeople issue={of} state={READ_THROUGH_TWO} />
    </PropertySection>
  );
}

function PageChangeMain({ children }: { children: ReactNode }): ReactNode {
  const main = useRef<HTMLElement>(null);
  useEffect(() => focusPageMain(main.current), []);
  return (
    <main ref={main} tabIndex={-1}>
      {children}
    </main>
  );
}

function PeopleInDrawer({
  elsewhere,
  hold,
  of,
  peopleSection = false,
  waiting = false,
}: {
  elsewhere: boolean;
  hold: PeopleHold;
  of: IssueDetails;
  peopleSection?: boolean;
  waiting?: boolean;
}): ReactNode {
  const [drawn, setDrawn] = useState(!waiting);
  hold.draw = () => setDrawn(true);
  const [open, setOpen] = useState(false);
  hold.open = setOpen;
  hold.navigate = useNavigate();
  const drawer: MarginDrawer = {
    closedByReader: () => false,
    open,
    setOpen,
    setPage: () => undefined,
  };
  return (
    <MarginSlotProvider drawer={drawer}>
      <IssueScope />
      <aside hidden={!open} style={{ position: "fixed" }} {...{ [DETAILS_ATTRIBUTE]: "" }}>
        <div data-testid="details-box" style={{ overflowY: "auto" }}>
          <div>
            <div data-testid="row-above" />
            {drawn ? (
              peopleSection ? (
                <PeopleSection of={of} />
              ) : (
                <DetailsPeople issue={of} state={READ_THROUGH_TWO} />
              )
            ) : null}
            <div data-testid="row-below" />
            {drawn ? <DetailsHistory issue={of} state={READ_THROUGH_TWO} /> : null}
          </div>
        </div>
      </aside>
      {elsewhere ? <input aria-label="Elsewhere" /> : null}
    </MarginSlotProvider>
  );
}

interface DetailsDrawn {
  browserAnchoring?: boolean;
  client?: QueryClient;
  elsewhere?: boolean;
  heldClock?: boolean;
  issue?: IssueDetails;
  log?: Promise<DispatchEvent[]>;
  older?: () => Promise<DispatchEvent[]>;
  pageMain?: boolean;
  peopleSection?: boolean;
  waiting?: boolean;
}

async function nextFrames(count: number): Promise<void> {
  for (let frame = 0; frame < count; frame += 1) await act(nextFrame);
}

function drawPeopleInDrawer(path: string, drawn: DetailsDrawn = {}) {
  const log = drawn.log ?? Promise.resolve([]);
  const heights = new Map([
    ["row-above", 200],
    ["row-below", 100],
  ]);
  const observing = new Set<{
    readonly callback: ResizeObserverCallback;
    readonly heights: Map<Element, number>;
    readonly observer: ResizeObserver;
  }>();
  const RealResizeObserver = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    readonly #held: {
      readonly callback: ResizeObserverCallback;
      readonly heights: Map<Element, number>;
      readonly observer: ResizeObserver;
    };
    constructor(callback: ResizeObserverCallback) {
      this.#held = { callback, heights: new Map(), observer: this as unknown as ResizeObserver };
    }
    observe(target: Element) {
      observing.add(this.#held);
      this.#held.heights.set(target, target.getBoundingClientRect().height);
    }
    unobserve(target: Element) {
      this.#held.heights.delete(target);
    }
    disconnect() {
      observing.delete(this.#held);
      this.#held.heights.clear();
    }
  } as unknown as typeof ResizeObserver;
  let clock = performance.now();
  const heldNow =
    drawn.heldClock === true ? spyOn(performance, "now").mockReturnValue(clock) : null;
  const rectOf = (top: number, height: number) =>
    ({
      bottom: top + height,
      height,
      left: 0,
      right: 100,
      toJSON: () => ({}),
      top,
      width: 100,
      x: 0,
      y: top,
    }) as DOMRect;
  const detailsBox = () => document.querySelector<HTMLElement>('[data-testid="details-box"]');
  const heightIn = (element: Element): number => {
    if (element.matches(HISTORY_UNITS)) {
      return heights.get(element.getAttribute("data-history-entry") ?? "") ?? ENTRY_HEIGHT;
    }
    if (element.childElementCount === 0) return element.textContent === "" ? 0 : HISTORY_LINE;
    let height = 0;
    for (const child of element.children) height += heightIn(child);
    return height;
  };
  const rowHeight = (row: Element) =>
    row.matches(HISTORY_BLOCK)
      ? heightIn(row)
      : (heights.get(
          row.getAttribute("data-testid") ?? row.getAttribute(DETAILS_ROW_ATTRIBUTE) ?? ""
        ) ?? ROW_HEIGHT);
  const placeIn = (block: Element, top: number, target: Element): DOMRect => {
    if (block === target || block.matches(HISTORY_UNITS)) return rectOf(top, heightIn(block));
    let at = top;
    for (const child of block.children) {
      if (child.contains(target)) return placeIn(child, at, target);
      at += heightIn(child);
    }
    return rectOf(top, heightIn(block));
  };
  const drawnAt = (block: Element, top: number, y: number): Element => {
    if (block.matches(HISTORY_UNITS)) return block;
    let at = top;
    for (const child of block.children) {
      const height = heightIn(child);
      if (y < at + height) return drawnAt(child, at, y);
      at += height;
    }
    return block;
  };
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const box = detailsBox();
    if (box === null) return rectOf(0, 0);
    if (this === box) return rectOf(BOX_TOP, BOX_HEIGHT);
    const start = BOX_TOP - box.scrollTop;
    let top = start;
    for (const row of box.firstElementChild?.children ?? []) {
      if (row.contains(this)) {
        if (row.matches(HISTORY_BLOCK)) return placeIn(row, top, this);
        const head = row.matches(`[${DETAILS_ROW_ATTRIBUTE}]`)
          ? row.firstElementChild?.firstElementChild
          : null;
        return head?.contains(this) === true
          ? rectOf(top, ROW_HEIGHT)
          : rectOf(top, rowHeight(row));
      }
      top += rowHeight(row);
    }
    return rectOf(start, top - start);
  });
  const point = spyOn(document, "elementFromPoint").mockImplementation((x, y) => {
    const box = detailsBox();
    if (box === null || x < 0 || x > 100 || y < BOX_TOP || y >= BOX_TOP + BOX_HEIGHT) {
      return null;
    }
    let top = BOX_TOP - box.scrollTop;
    for (const row of box.firstElementChild?.children ?? []) {
      const height = rowHeight(row);
      if (y < top + height) return row.matches(HISTORY_BLOCK) ? drawnAt(row, top, y) : row;
      top += height;
    }
    return box;
  });
  const hitStack = Object.getOwnPropertyDescriptor(document, "elementsFromPoint");
  Object.defineProperty(document, "elementsFromPoint", {
    configurable: true,
    value: (x: number, y: number): Element[] => {
      const elements: Element[] = [];
      for (let hit = document.elementFromPoint(x, y); hit !== null; hit = hit.parentElement) {
        elements.push(hit);
      }
      return elements;
    },
  });
  const anchoredOn = (parent: Element): Element | null => {
    for (const child of parent.children) {
      const at = child.getBoundingClientRect();
      if (at.height === 0 || at.bottom <= BOX_TOP || at.top >= BOX_TOP + BOX_HEIGHT) continue;
      if (whollyInBox(at)) return child;
      return anchoredOn(child) ?? child;
    }
    return null;
  };
  const reads = [
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: KEY,
      legion_registry: "ok",
      people: [],
    }),
    spyOn(api, "getIssueEvents").mockImplementation(async (_key, query) => {
      if (query?.before !== undefined && drawn.older !== undefined) return drawn.older();
      const events = await log;
      const after = query?.after;
      return after === undefined
        ? events
        : events
            .filter((event) => event.seq > after)
            .sort((one, other) => one.seq - other.seq)
            .slice(0, query?.limit);
    }),
  ];
  const hold: PeopleHold = {};
  const content = (
    <PeopleInDrawer
      elsewhere={drawn.elsewhere === true}
      hold={hold}
      of={drawn.issue ?? issue}
      peopleSection={drawn.peopleSection === true}
      waiting={drawn.waiting === true}
    />
  );
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={drawn.client ?? readsHeld()}>
        <KeymapProvider>
          <FollowingReaderActsProvider>
            {drawn.pageMain ? <PageChangeMain>{content}</PageChangeMain> : content}
          </FollowingReaderActsProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const box = screen.getByTestId("details-box");
  Object.defineProperty(box, "clientHeight", { configurable: true, get: () => BOX_HEIGHT });
  Object.defineProperty(box, "scrollHeight", {
    configurable: true,
    get: () => {
      let height = 0;
      for (const row of box.firstElementChild?.children ?? []) height += rowHeight(row);
      return Math.max(height, BOX_HEIGHT);
    },
  });
  let reported = box.scrollTop;
  box.addEventListener("scroll", () => {
    reported = box.scrollTop;
  });
  const control = () => {
    const found = box.querySelector<HTMLElement>('[data-details-row="collaborators"] button');
    if (found === null) throw new Error("Details drew no Collaborators control");
    return found;
  };
  return {
    box,
    control,
    async focused(how: string): Promise<void> {
      await waitFor(() =>
        expect(document.activeElement, `${how} did not focus the Collaborators control`).toBe(
          control()
        )
      );
      await nextFrames(2);
    },
    async historyDrawn(count: number): Promise<void> {
      await waitFor(() => expect(box.querySelectorAll("[data-history-entry]")).toHaveLength(count));
    },
    grow(row: string, by: number): void {
      const entry = box.querySelector(`[data-history-entry="${CSS.escape(row)}"]`) !== null;
      const anchoring =
        drawn.browserAnchoring === true && box.style.getPropertyValue("overflow-anchor") !== "none";
      const anchor = anchoring ? anchoredOn(box) : null;
      const before = anchor?.getBoundingClientRect().top ?? 0;
      heights.set(row, (heights.get(row) ?? (entry ? ENTRY_HEIGHT : ROW_HEIGHT)) + by);
      if (anchor !== null) box.scrollTop += anchor.getBoundingClientRect().top - before;
    },
    hold,
    later(ms: number): void {
      clock += ms;
      heldNow?.mockReturnValue(clock);
    },
    resized(): void {
      act(() => {
        for (const { callback, observer } of [...observing]) callback([], observer);
      });
    },
    heightsChanged(): void {
      act(() => {
        for (const held of [...observing]) {
          const changed: ResizeObserverEntry[] = [];
          for (const [target, height] of held.heights) {
            const now = target.getBoundingClientRect();
            if (now.height === height) continue;
            held.heights.set(target, now.height);
            changed.push({ contentRect: now, target } as ResizeObserverEntry);
          }
          if (changed.length > 0) held.callback(changed, held.observer);
        }
      });
    },
    frame(): void {
      if (box.scrollTop !== reported) {
        act(() => {
          box.dispatchEvent(new Event("scroll"));
        });
      }
      this.heightsChanged();
    },
    restore(): void {
      view.unmount();
      globalThis.ResizeObserver = RealResizeObserver;
      rect.mockRestore();
      point.mockRestore();
      if (hitStack === undefined) Reflect.deleteProperty(document, "elementsFromPoint");
      else Object.defineProperty(document, "elementsFromPoint", hitStack);
      heldNow?.mockRestore();
      for (const read of reads) read.mockRestore();
    },
  };
}

test("after t o, a row above the focused Collaborators control that grows scrolls Details by as much, and the control keeps its place", async () => {
  const page = drawPeopleInDrawer(`/issues/${KEY}`);
  try {
    await userEvent.keyboard("to");
    await page.focused("t o");
    const top = page.control().getBoundingClientRect().top;
    const scrolled = page.box.scrollTop;

    page.grow("row-above", GROWTH);
    page.resized();
    expect(page.box.scrollTop, "the row above grew and Details did not scroll by as much").toBe(
      scrolled + GROWTH
    );
    expect(
      page.control().getBoundingClientRect().top,
      "the row above grew and moved the focused Collaborators control"
    ).toBe(top);

    page.grow("row-above", GROWTH);
    page.box.scrollTop += GROWTH;
    page.resized();
    expect(
      page.box.scrollTop,
      "a growth the browser had already scrolled for was scrolled for again"
    ).toBe(scrolled + 2 * GROWTH);
    expect(page.control().getBoundingClientRect().top).toBe(top);
  } finally {
    page.restore();
  }
});

test("after t o, a row above the focused Collaborators control that grows while a row below shrinks by as much in one frame leaves the control where it landed", async () => {
  const page = drawPeopleInDrawer(`/issues/${KEY}`);
  try {
    await userEvent.keyboard("to");
    await page.focused("t o");
    const top = page.control().getBoundingClientRect().top;
    const scrolled = page.box.scrollTop;

    const by = 80;
    page.grow("row-above", by);
    page.grow("row-below", -by);
    page.heightsChanged();
    expect(page.box.scrollTop, "the row above grew and Details did not scroll by as much").toBe(
      scrolled + by
    );
    expect(
      page.control().getBoundingClientRect().top,
      "the row above grew and moved the focused Collaborators control"
    ).toBe(top);
  } finally {
    page.restore();
  }
});

test("a load of /collaborators keeps the focused Collaborators control's place as a row above it grows", async () => {
  const page = drawPeopleInDrawer(buildIssuePath({ key: KEY, kind: "collaborators" }));
  try {
    await page.focused("a load of /collaborators");
    const top = page.control().getBoundingClientRect().top;
    const scrolled = page.box.scrollTop;

    page.grow("row-above", GROWTH);
    page.resized();
    expect(page.box.scrollTop, "the row above grew and Details did not scroll by as much").toBe(
      scrolled + GROWTH
    );
    expect(
      page.control().getBoundingClientRect().top,
      "the row above grew and moved the focused Collaborators control"
    ).toBe(top);
  } finally {
    page.restore();
  }
});

test("t o pressed again at /collaborators with Details read far below a collaborators' row taller than its view leaves the focused Collaborators control wholly in the view", async () => {
  const log = claimsNewestFirst(30);
  const page = drawPeopleInDrawer(buildIssuePath({ key: KEY, kind: "collaborators" }), {
    log: Promise.resolve(log),
  });
  try {
    await page.focused("a load of /collaborators");
    await page.historyDrawn(PAGE_SIZE);
    page.grow("collaborators", 2 * BOX_HEIGHT);
    page.heightsChanged();
    act(() => page.control().blur());
    readerScrollsToEnd(page.box);
    expect(
      page.control().getBoundingClientRect().bottom,
      "the reader's place left the Collaborators control in Details' view, so the case proves nothing"
    ).toBeLessThan(BOX_TOP);

    await userEvent.keyboard("to");
    await page.focused("t o");
    await nextFrames(2);
    page.frame();
    const at = page.control().getBoundingClientRect();
    expect(
      whollyInBox(at),
      `t o left the focused Collaborators control at ${at.top} px, out of Details' view (${BOX_TOP} to ${BOX_TOP + BOX_HEIGHT})`
    ).toBe(true);
  } finally {
    page.restore();
  }
});

test("after t v, a row above the focused history that grows scrolls Details by as much, and the history keeps its place", async () => {
  const page = drawPeopleInDrawer(`/issues/${KEY}`);
  try {
    await userEvent.keyboard("tv");
    const history = await screen.findByTestId("issue-history");
    await waitFor(() =>
      expect(document.activeElement, "t v did not focus the history").toBe(history)
    );
    await nextFrames(2);
    const top = history.getBoundingClientRect().top;
    const scrolled = page.box.scrollTop;

    page.grow("row-above", GROWTH);
    page.resized();
    expect(page.box.scrollTop, "the row above grew and Details did not scroll by as much").toBe(
      scrolled + GROWTH
    );
    expect(history.getBoundingClientRect().top, "the row above grew and moved the history").toBe(
      top
    );
  } finally {
    page.restore();
  }
});

test("after t v, the history's landing at the top of Details is the place held as a row above it grows", async () => {
  const log = Promise.withResolvers<DispatchEvent[]>();
  const page = drawPeopleInDrawer(`/issues/${KEY}`, { log: log.promise });
  try {
    await userEvent.keyboard("tv");
    const history = await screen.findByTestId("issue-history");
    await waitFor(() =>
      expect(document.activeElement, "t v did not focus the history").toBe(history)
    );
    await nextFrames(2);
    expect(
      history.getBoundingClientRect().top,
      "the history stood at the top of Details before its log was read, so the case proves nothing"
    ).toBeGreaterThan(BOX_TOP);

    await act(async () => log.resolve([]));
    await waitFor(() =>
      expect(
        history.getBoundingClientRect().top,
        "the history's landing did not bring it to the top of Details"
      ).toBe(BOX_TOP)
    );
    page.resized();
    expect(
      history.getBoundingClientRect().top,
      "the hold took the history's landing for a move to make good and put the history back"
    ).toBe(BOX_TOP);

    const scrolled = page.box.scrollTop;
    page.grow("row-above", GROWTH);
    page.resized();
    expect(page.box.scrollTop, "the row above grew and Details did not scroll by as much").toBe(
      scrolled + GROWTH
    );
    expect(
      history.getBoundingClientRect().top,
      "the row above grew and moved the history from where it landed"
    ).toBe(BOX_TOP);
  } finally {
    page.restore();
  }
});

test("t v pressed again at /activity with Details read far down lands the history's heading at the top of Details' view", async () => {
  const log = claimsNewestFirst(30);
  const page = drawPeopleInDrawer(buildIssuePath({ key: KEY, kind: "activity" }), {
    log: Promise.resolve(log),
  });
  try {
    await page.historyDrawn(PAGE_SIZE);
    const history = screen.getByTestId("issue-history");
    const heading = history.querySelector<HTMLElement>("h2");
    if (heading === null) throw new Error("the history drew no heading");
    await waitFor(() =>
      expect(
        heading.getBoundingClientRect().top,
        "the load of /activity did not land the history's heading"
      ).toBe(BOX_TOP)
    );
    readerScrollsToEnd(page.box);
    expect(
      heading.getBoundingClientRect().bottom,
      "the reader's place left the history's heading in Details' view, so the case proves nothing"
    ).toBeLessThan(BOX_TOP);

    await userEvent.keyboard("tv");
    await waitFor(() =>
      expect(document.activeElement, "t v did not focus the history").toBe(history)
    );
    await nextFrames(2);
    page.frame();
    expect(
      heading.getBoundingClientRect().top,
      "t v at /activity left the history's heading out of the top of Details' view"
    ).toBe(BOX_TOP);
  } finally {
    page.restore();
  }
});

test("t v with the history's log read leaves the history's heading at the top of Details' view when a row above it shrinks before the focus lands", async () => {
  const page = drawPeopleInDrawer(`/issues/${KEY}`, {
    log: Promise.resolve(claimsNewestFirst(30)),
  });
  let frames: HeldFrames | undefined;
  try {
    act(() => page.hold.open?.(true));
    await page.historyDrawn(PAGE_SIZE);
    await nextFrames(2);
    const history = screen.getByTestId("issue-history");
    const heading = history.querySelector<HTMLElement>("h2");
    if (heading === null) throw new Error("the history drew no heading");
    expect(
      history.getBoundingClientRect().height,
      "the history is no taller than Details' view, so the case proves nothing"
    ).toBeGreaterThan(BOX_HEIGHT);
    frames = framesByHand();

    await userEvent.keyboard("tv");
    expect(
      heading.getBoundingClientRect().top,
      "t v did not land the history's heading at the top of Details' view, so the case proves nothing"
    ).toBe(BOX_TOP);

    page.grow("row-above", -18);
    page.resized();
    expect(
      heading.getBoundingClientRect().top,
      "the row above shrank and did not move the heading, so the case proves nothing"
    ).toBe(BOX_TOP - 18);

    for (let frame = 0; frame < 4; frame += 1) await frames.run();
    expect(document.activeElement, "t v did not focus the history").toBe(history);
    const landed = heading.getBoundingClientRect().top;
    expect(landed, `t v left the History heading ${BOX_TOP - landed} px above Details' view`).toBe(
      BOX_TOP
    );

    page.grow("row-above", 18);
    page.resized();
    expect(
      heading.getBoundingClientRect().top,
      "the row above grew again and moved the heading from the top of Details' view"
    ).toBe(BOX_TOP);
  } finally {
    frames?.restore();
    page.restore();
  }
});

test("a reader who moves to another field before t v's frames keeps the focus and the words typed there", async () => {
  const user = userEvent.setup();
  const page = drawPeopleInDrawer(`/issues/${KEY}`, { elsewhere: true });
  const frames = framesByHand();
  try {
    await user.keyboard("tv");
    const elsewhere = screen.getByRole<HTMLInputElement>("textbox", { name: "Elsewhere" });
    await user.click(elsewhere);
    await user.keyboard("ab");
    for (let frame = 0; frame < 4; frame += 1) await frames.run();
    expect(document.activeElement, "t v's frames took the focus from the other field").toBe(
      elsewhere
    );
    expect(elsewhere.value).toBe("ab");
  } finally {
    frames.restore();
    page.restore();
  }
});

test("a reader who moves to another field before the collaborators address's frames keeps the focus and the words typed there", async () => {
  const user = userEvent.setup();
  const frames = framesByHand();
  const page = drawPeopleInDrawer(buildIssuePath({ key: KEY, kind: "collaborators" }), {
    elsewhere: true,
  });
  try {
    const elsewhere = screen.getByRole<HTMLInputElement>("textbox", { name: "Elsewhere" });
    await user.click(elsewhere);
    await user.keyboard("ab");
    for (let frame = 0; frame < 4; frame += 1) await frames.run();
    expect(
      document.activeElement,
      "the collaborators address's frames took the focus from the other field"
    ).toBe(elsewhere);
    expect(elsewhere.value).toBe("ab");
  } finally {
    frames.restore();
    page.restore();
  }
});

test("the hold survives a key and a turn of the wheel, and a later growth above the control scrolls Details by as much", async () => {
  const acts: readonly (readonly [string, (box: HTMLElement) => Promise<void>])[] = [
    [
      "a key",
      async () => {
        await userEvent.keyboard("{Shift}");
      },
    ],
    [
      "a turn of the wheel",
      async (box) => {
        await act(async () => {
          box.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 40 }));
        });
      },
    ],
  ];
  for (const [how, readerActs] of acts) {
    const page = drawPeopleInDrawer(`/issues/${KEY}`);
    try {
      await userEvent.keyboard("to");
      await page.focused("t o");
      const top = page.control().getBoundingClientRect().top;
      const scrolled = page.box.scrollTop;

      await readerActs(page.box);
      page.grow("row-above", GROWTH);
      page.resized();
      expect(
        page.box.scrollTop,
        `after ${how}, the row above grew and Details did not scroll by as much`
      ).toBe(scrolled + GROWTH);
      expect(page.control().getBoundingClientRect().top).toBe(top);
    } finally {
      page.restore();
    }
  }
});

function readerScrolls(box: HTMLElement, by: number): void {
  act(() => {
    box.scrollTop += by;
    box.dispatchEvent(new Event("scroll"));
  });
}

function readerScrollsToEnd(box: HTMLElement): void {
  readerScrolls(box, box.scrollHeight - BOX_HEIGHT - box.scrollTop);
}

function restPointerOn(
  entry: HTMLElement,
  point: { readonly x: number; readonly y: number }
): void {
  act(() => {
    const at = { bubbles: true, clientX: point.x, clientY: point.y };
    entry.dispatchEvent(new PointerEvent("pointerover", at));
    entry.dispatchEvent(new PointerEvent("pointermove", at));
  });
}

function growEntryAbove(
  page: { grow(row: string, by: number): void; heightsChanged(): void },
  entry: HTMLElement
): void {
  const over = entry.previousElementSibling?.getAttribute("data-history-entry");
  if (typeof over !== "string") throw new Error("no entry above the reader's");
  page.grow(over, GROWTH);
  page.heightsChanged();
}

test("a scroll the reader makes moves the place the hold keeps to where the control then stands", async () => {
  const page = drawPeopleInDrawer(`/issues/${KEY}`);
  try {
    await userEvent.keyboard("to");
    await page.focused("t o");
    const landed = page.control().getBoundingClientRect().top;

    readerScrolls(page.box, 100);
    const seen = page.control().getBoundingClientRect().top;
    expect(seen).toBe(landed - 100);
    const scrolled = page.box.scrollTop;
    page.grow("row-above", GROWTH);
    page.resized();
    expect(page.box.scrollTop, "the row above grew and Details did not scroll by as much").toBe(
      scrolled + GROWTH
    );
    expect(
      page.control().getBoundingClientRect().top,
      "the hold put the control back where it landed, undoing the reader's scroll"
    ).toBe(seen);
  } finally {
    page.restore();
  }
});

test("the hold's own scroll is not taken for the reader's", async () => {
  const page = drawPeopleInDrawer(`/issues/${KEY}`);
  try {
    await userEvent.keyboard("to");
    await page.focused("t o");
    const top = page.control().getBoundingClientRect().top;
    const scrolled = page.box.scrollTop;

    page.grow("row-above", GROWTH);
    page.resized();
    expect(page.box.scrollTop).toBe(scrolled + GROWTH);
    page.grow("row-above", GROWTH);
    act(() => {
      page.box.dispatchEvent(new Event("scroll"));
    });
    page.resized();
    expect(
      page.control().getBoundingClientRect().top,
      "the hold took its own scroll for the reader's and kept the control where a growth pushed it"
    ).toBe(top);
    expect(page.box.scrollTop).toBe(scrolled + 2 * GROWTH);
  } finally {
    page.restore();
  }
});

test("a control scrolled wholly out of Details' view is not held, and is held again once a scroll finds it in view", async () => {
  const page = drawPeopleInDrawer(`/issues/${KEY}`);
  try {
    await userEvent.keyboard("to");
    await page.focused("t o");
    const landed = page.control().getBoundingClientRect();

    readerScrolls(page.box, landed.bottom - BOX_TOP + 100);
    expect(page.control().getBoundingClientRect().bottom).toBeLessThan(BOX_TOP);
    const scrolled = page.box.scrollTop;
    page.grow("row-above", GROWTH);
    page.resized();
    expect(
      page.box.scrollTop,
      "the hold scrolled Details for a control wholly out of its view"
    ).toBe(scrolled);

    readerScrolls(page.box, -10);
    const seen = page.control().getBoundingClientRect().top;
    expect(seen).toBeGreaterThan(BOX_TOP);
    page.grow("row-above", GROWTH);
    page.resized();
    expect(
      page.control().getBoundingClientRect().top,
      "back in view, the control was not held again"
    ).toBe(seen);
  } finally {
    page.restore();
  }
});

test("a row below the focused Collaborators control that grows scrolls nothing", async () => {
  const page = drawPeopleInDrawer(`/issues/${KEY}`);
  try {
    await userEvent.keyboard("to");
    await page.focused("t o");
    const top = page.control().getBoundingClientRect().top;
    const scrolled = page.box.scrollTop;

    page.grow("row-below", GROWTH);
    page.resized();
    expect(page.box.scrollTop, "a growth below the control scrolled Details").toBe(scrolled);
    expect(page.control().getBoundingClientRect().top).toBe(top);

    page.grow("row-above", GROWTH);
    page.resized();
    expect(page.box.scrollTop, "the row above grew and Details did not scroll by as much").toBe(
      scrolled + GROWTH
    );
    expect(page.control().getBoundingClientRect().top).toBe(top);
  } finally {
    page.restore();
  }
});

function claimMade(seq: number, secondsAgo: number): DispatchEvent {
  return { ...claim(seq), created_at: new Date(NOON.getTime() - secondsAgo * 1000).toISOString() };
}

function claimsNewestFirst(count: number): DispatchEvent[] {
  return Array.from({ length: count }, (_, index) => claimMade(count - index, (index + 1) * 9));
}

function fullPageOfFewEntries(entries: number): DispatchEvent[] {
  const left = Array.from(
    { length: 199 - entries },
    (_, index) =>
      ({
        ...claimMade(1000 + index, 1),
        payload: { id: "c" },
        type: "comment.edited",
      }) as DispatchEvent
  );
  return [...left, ...claimsNewestFirst(entries), claimMade(0, (entries + 1) * 9)];
}

const READER_ACT_PASSED_MS = 1000;

const READER_SCROLLED_TO = 1000;

const READER_ENTRY = 17;

const SPLIT = 40;

type EarlierPlace = "older" | "pin" | "pointer" | "scroll";

async function readerLeftAPlace(place: EarlierPlace) {
  const { client, getIssueCoverage, names } = agentsThreadClient();
  const log = place === "older" ? fullPageOfFewEntries(PAGE_SIZE - 1) : claimsNewestFirst(30);
  const older = Promise.withResolvers<DispatchEvent[]>();
  const reads = [
    getIssueCoverage,
    names,
    spyOn(api, "getMyState").mockResolvedValue(READ_THROUGH_TWO),
    spyOn(api, "putIssueState").mockResolvedValue({
      dismissed: [],
      last_read_seq: 2,
      pinned: false,
      seq: 1,
    } as never),
  ];
  const page = drawPeopleInDrawer(`/issues/${KEY}`, {
    browserAnchoring: true,
    client,
    heldClock: true,
    issue: { ...issueDetails(), artifacts: [] },
    log: Promise.resolve(log),
    older: () => older.promise,
  });
  const restore = () => {
    page.restore();
    older.resolve([]);
    for (const read of reads) read.mockRestore();
  };
  try {
    act(() => page.hold.open?.(true));
    await page.historyDrawn(PAGE_SIZE);
    const entries = [...page.box.querySelectorAll<HTMLElement>("[data-history-entry]")];
    const entry =
      place === "older"
        ? entries.at(-1)
        : page.box.querySelectorAll<HTMLElement>(HISTORY_UNITS).item(READER_ENTRY);
    if (entry === undefined || entry === null) throw new Error("the history drew no such entry");
    const to = place === "older" ? page.box.scrollHeight - BOX_HEIGHT : READER_SCROLLED_TO;
    act(() => {
      page.box.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: to }));
    });
    readerScrolls(page.box, to - page.box.scrollTop);
    const seen = entry.getBoundingClientRect();
    expect(whollyInBox(seen), "the reader's entry is not in the view they scrolled to").toBe(true);
    const point = { x: 50, y: seen.top + seen.height / 2 };
    if (place === "pin") {
      const pin = within(entry).getByRole("button", { name: CONTROL_LABELS.pin });
      act(() => pin.focus());
      await userEvent.keyboard("{Enter}");
      await waitFor(() => expect(api.putIssueState).toHaveBeenCalledTimes(1));
    } else if (place === "older") {
      const more = screen.getByRole("button", { name: SHOW_MORE });
      act(() => more.focus());
      await userEvent.keyboard("{Enter}");
      await waitFor(() => expect(more).toHaveAttribute("aria-busy", "true"));
    } else if (place === "pointer") {
      restPointerOn(entry, point);
    }
    return { entry, page, point, restore };
  } catch (error) {
    restore();
    throw error;
  }
}

type Landing = "t o" | "t v" | "turn";

type Growth = "above" | "between" | "split";

const SWEEP_LANDINGS: readonly (readonly [Landing, string])[] = [
  ["t o", "t o"],
  ["t v", "t v"],
  ["turn", "an agents' turn's address"],
];
const SWEEP_PLACES: readonly (readonly [EarlierPlace, string])[] = [
  ["pin", "a history line's Pin pressed by keyboard"],
  ["older", "Show more pressed to read the log's next page"],
  ["scroll", "a scroll of Details with the pointer resting on nothing"],
  ["pointer", "the pointer resting on an entry"],
];
const SWEEP_GROWTHS: readonly (readonly [Growth, string])[] = [
  ["between", "the entry above the reader's entry, between the landed control and it, grows"],
  ["above", "a row above the view grows"],
  ["split", "an entry in the view grows while one two lines under it shrinks by as much"],
];
const SWEEP_ORDERS: readonly (readonly ["after" | "before", string])[] = [
  ["before", "before the landing scroll's own scroll event"],
  ["after", "after the landing scroll's own scroll event"],
];

for (const [landing, landingName] of SWEEP_LANDINGS) {
  for (const [place, placeName] of SWEEP_PLACES) {
    for (const [growth, growthName] of SWEEP_GROWTHS) {
      for (const [order, orderName] of SWEEP_ORDERS) {
        const name = `after ${placeName}, ${landingName} keeps where it landed when ${growthName}, ${orderName}`;
        test(name, async () => {
          const { entry, page, point, restore } = await readerLeftAPlace(place);
          try {
            let landed: HTMLElement;
            if (landing === "t o") {
              await userEvent.keyboard("to");
              await page.focused("t o");
              landed = page.control();
            } else if (landing === "t v") {
              await userEvent.keyboard("tv");
              const history = screen.getByTestId("issue-history");
              await waitFor(() =>
                expect(document.activeElement, "t v did not focus the history").toBe(history)
              );
              await nextFrames(2);
              const heading = history.querySelector<HTMLElement>("h2");
              if (heading === null) throw new Error("the history drew no heading");
              landed = heading;
            } else {
              page.later(READER_ACT_PASSED_MS);
              const id = AGENTS_THREAD.message.id;
              act(() => page.hold.navigate?.(buildIssuePath({ id, key: KEY, kind: "message" })));
              const turn = await waitFor(() => {
                const marked = page.box.querySelector<HTMLElement>(`[data-history-item="${id}"]`);
                expect(marked?.getAttribute("aria-current"), "the address marked no turn").toBe(
                  "true"
                );
                return marked as HTMLElement;
              });
              await nextFrames(2);
              landed = turn;
            }
            const focused = document.activeElement;
            const top = landed.getBoundingClientRect().top;
            expect(
              entry.getBoundingClientRect().top,
              "the landing left the reader's entry in the view, so the case proves nothing"
            ).toBeGreaterThanOrEqual(BOX_TOP + BOX_HEIGHT);

            const grows = () => {
              if (growth === "above") {
                page.grow("row-above", GROWTH);
                return;
              }
              if (growth === "between") {
                const above = entry.previousElementSibling?.getAttribute("data-history-entry");
                if (above === null || above === undefined) throw new Error("no entry above");
                page.grow(above, GROWTH);
                return;
              }
              const at = document.elementFromPoint(point.x, point.y)?.closest(HISTORY_UNITS);
              const over = at?.previousElementSibling?.getAttribute("data-history-entry");
              const under = at?.nextElementSibling?.getAttribute("data-history-entry");
              if (typeof over !== "string" || typeof under !== "string") {
                throw new Error("no entries around the reader's point");
              }
              page.grow(over, SPLIT);
              page.grow(under, -SPLIT);
            };
            if (order === "before") {
              grows();
              page.heightsChanged();
              page.frame();
            } else {
              page.frame();
              grows();
              page.heightsChanged();
            }
            page.frame();

            const at = landed.getBoundingClientRect();
            expect(at.top, "what the landing put the reader at moved").toBe(top);
            expect(
              whollyInBox(at),
              "what the landing put the reader at is not wholly in view"
            ).toBe(true);
            expect(document.activeElement, "the focus moved").toBe(focused);
          } finally {
            restore();
          }
        });
      }
    }
  }
}

type ReaderOnEntry = "keys" | "pointer";

type AboveTheEntry = "arrives" | "grows";

const READER_ON_ENTRY: readonly (readonly [ReaderOnEntry, string])[] = [
  ["pointer", "the pointer resting on the fourth entry under the heading"],
  ["keys", "a scroll the reader's keys make with the focus left on the history"],
];
const ABOVE_THE_ENTRY: readonly (readonly [AboveTheEntry, string])[] = [
  ["arrives", "a new event arrives at the head of the log"],
  ["grows", "the entry above the reader's grows"],
];

const ENTRY_UNDER_HEADING = 3;

for (const [reader, readerName] of READER_ON_ENTRY) {
  for (const [above, aboveName] of ABOVE_THE_ENTRY) {
    test(`after t v and ${readerName}, the reader's entry keeps its place when ${aboveName}`, async () => {
      const client = readsHeld();
      const log = claimsNewestFirst(30);
      const page = drawPeopleInDrawer(`/issues/${KEY}`, {
        client,
        heldClock: true,
        log: Promise.resolve(log),
      });
      try {
        act(() => page.hold.open?.(true));
        await page.historyDrawn(PAGE_SIZE);
        await userEvent.keyboard("tv");
        const history = screen.getByTestId("issue-history");
        await waitFor(() =>
          expect(document.activeElement, "t v did not focus the history").toBe(history)
        );
        await nextFrames(2);
        page.frame();
        expect(
          history.querySelector("h2")?.getBoundingClientRect().top,
          "t v did not land the history's heading at the top of Details"
        ).toBe(BOX_TOP);
        const entry = page.box
          .querySelectorAll<HTMLElement>(HISTORY_UNITS)
          .item(ENTRY_UNDER_HEADING);
        if (reader === "pointer") {
          const seen = entry.getBoundingClientRect();
          restPointerOn(entry, { x: 50, y: seen.top + seen.height / 2 });
        } else {
          await userEvent.keyboard("{ArrowDown}");
          readerScrolls(page.box, 2 * HISTORY_LINE);
        }
        page.frame();
        const seen = entry.getBoundingClientRect();
        expect(whollyInBox(seen), "the reader's entry is not in the view").toBe(true);

        if (above === "arrives") {
          act(() => arriveInHistoryLog(client, KEY, claimMade(log.length + 1, 1)));
          await page.historyDrawn(PAGE_SIZE + 1);
        } else {
          growEntryAbove(page, entry);
        }
        page.frame();

        expect(entry.getBoundingClientRect().top, "the reader's entry moved").toBe(seen.top);
        expect(document.activeElement, "the focus moved").toBe(history);
      } finally {
        page.restore();
      }
    });
  }
}

test("after t o and the pointer resting on an entry of the history, the reader's entry keeps its place when the entry above the reader's grows", async () => {
  const log = claimsNewestFirst(30);
  const page = drawPeopleInDrawer(`/issues/${KEY}`, { heldClock: true, log: Promise.resolve(log) });
  try {
    act(() => page.hold.open?.(true));
    await page.historyDrawn(PAGE_SIZE);
    await userEvent.keyboard("to");
    await page.focused("t o");
    page.frame();
    const entry = page.box.querySelectorAll<HTMLElement>(HISTORY_UNITS).item(ENTRY_UNDER_HEADING);
    const seen = entry.getBoundingClientRect();
    expect(
      whollyInBox(seen),
      "t o left the entry out of the view, so the case proves nothing"
    ).toBe(true);
    restPointerOn(entry, { x: 50, y: seen.top + seen.height / 2 });
    page.frame();

    growEntryAbove(page, entry);
    page.frame();

    expect(entry.getBoundingClientRect().top, "the reader's entry moved").toBe(seen.top);
    expect(document.activeElement, "the focus moved").toBe(page.control());
  } finally {
    page.restore();
  }
});

for (const chord of ["tv", "to"] as const) {
  test.each(["reader act", "unrelated focus loss"] as const)(
    `the delayed ${chord} landing yields after a %s`,
    async (after) => {
      const page = drawPeopleInDrawer(`/issues/${KEY}`);
      const controls = render(
        <div>
          <button type="button">Chord source</button>
          <button type="button">Elsewhere</button>
        </div>
      );
      let frames: HeldFrames | undefined;
      try {
        act(() => page.hold.open?.(true));
        await waitFor(() => expect(page.box.querySelector(HISTORY_BLOCK)).not.toBeNull());
        await nextFrames(2);
        const source = controls.getByRole("button", { name: "Chord source" });
        act(() => source.focus());
        frames = framesByHand();
        await userEvent.keyboard(chord);
        expect(frames.asked().length, "the chord queued no landing").toBeGreaterThan(0);
        if (chord === "to") await frames.run();
        if (after === "reader act") {
          act(() => window.dispatchEvent(new WheelEvent("wheel")));
        } else {
          const elsewhere = controls.getByRole("button", { name: "Elsewhere" });
          act(() => elsewhere.focus());
          expect(elsewhere).toHaveFocus();
          elsewhere.remove();
          expect(document.body).toHaveFocus();
        }
        const before = page.box.scrollTop;
        for (let frame = 0; frame < 25; frame += 1) await frames.run();
        expect(document.activeElement, `the expired ${chord} landing took the focus`).toBe(
          after === "reader act" ? source : document.body
        );
        expect(page.box.scrollTop, `the expired ${chord} landing scrolled Details`).toBe(before);
      } finally {
        page.restore();
        controls.unmount();
        frames?.restore();
      }
    }
  );
}

test.each(["reader act", "unrelated focus loss"] as const)(
  "a collaborators address held before its panel draws yields after a %s and still expands Collaborators",
  async (after) => {
    const controls = render(
      <div>
        <button type="button">Address source</button>
        <button type="button">Elsewhere</button>
      </div>
    );
    const source = controls.getByRole("button", { name: "Address source" });
    act(() => source.focus());
    const frames = framesByHand();
    const page = drawPeopleInDrawer(`/issues/${KEY}/collaborators`, { waiting: true });
    try {
      expect(page.box.querySelector('[data-details-row="collaborators"]')).toBeNull();
      if (after === "reader act") {
        act(() => window.dispatchEvent(new WheelEvent("wheel")));
      } else {
        const elsewhere = controls.getByRole("button", { name: "Elsewhere" });
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        elsewhere.remove();
        expect(document.body).toHaveFocus();
      }
      act(() => page.hold.draw?.());
      await waitFor(() => expect(page.control()).toHaveAttribute("aria-expanded", "true"));
      for (let frame = 0; frame < 25; frame += 1) await frames.run();
      expect(page.box.closest("aside")).not.toHaveAttribute("hidden");
      expect(page.control()).toHaveAttribute("aria-expanded", "true");
      expect(document.activeElement, "the expired collaborators address took the focus").toBe(
        after === "reader act" ? source : document.body
      );
    } finally {
      page.restore();
      controls.unmount();
      frames.restore();
    }
  }
);

test.each(["reader act", "unrelated focus loss", "no later act"] as const)(
  "the address's drawer opening respects a %s before the issue read answers",
  async (after) => {
    const controls = render(
      <div>
        <button type="button">Address source</button>
        <button type="button">Elsewhere</button>
      </div>
    );
    const source = controls.getByRole("button", { name: "Address source" });
    act(() => source.focus());
    const client = detailsDrawerClient();
    client.setQueryData(["agents"], []);
    const events = spyOn(api, "getIssueEvents").mockResolvedValue([]);
    const viewport = stubViewport(DESKTOP_WIDTH);
    const hold: { draw?: () => void } = {};
    function PendingHistory(): ReactNode {
      const [drawn, setDrawn] = useState(false);
      hold.draw = () => setDrawn(true);
      return drawn ? <DetailsHistory issue={issue} state={READ_THROUGH_TWO} /> : null;
    }
    const view = render(
      <MemoryRouter initialEntries={[`/issues/${KEY}/collaborators`]}>
        <QueryClientProvider client={client}>
          <FollowingReaderActsProvider>
            <DetailsDrawerShell>
              <PendingHistory />
            </DetailsDrawerShell>
          </FollowingReaderActsProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      expect(view.getByTestId("desktop-margin-shell")).toHaveAttribute("hidden");
      if (after === "reader act") {
        act(() => window.dispatchEvent(new WheelEvent("wheel")));
      } else if (after === "unrelated focus loss") {
        const elsewhere = controls.getByRole("button", { name: "Elsewhere" });
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        elsewhere.remove();
        expect(document.body).toHaveFocus();
      }
      act(() => hold.draw?.());
      await waitFor(() =>
        expect(view.getByTestId("desktop-margin-shell")).not.toHaveAttribute("hidden")
      );
      await nextFrames(3);
      expect(document.activeElement, "the drawer's Close ignored the address's watch").toBe(
        after === "no later act"
          ? view.getByTestId("details-close")
          : after === "reader act"
            ? source
            : document.body
      );
    } finally {
      view.unmount();
      controls.unmount();
      client.clear();
      events.mockRestore();
      viewport();
    }
  }
);

test("a pending collaborators reveal from an unmounted page cannot reopen the next drawer or its People section", async () => {
  const sectionsKey = userPreferenceStorageKey("alice", "issue.margin-sections");
  const keptSections = window.localStorage.getItem(sectionsKey);
  window.localStorage.removeItem(sectionsKey);
  const controls = render(<button type="button">Reader's next place</button>);
  const source = controls.getByRole("button", { name: "Reader's next place" });
  act(() => source.focus());
  const frames = framesByHand();
  const client = detailsDrawerClient();
  client.setQueryData(["agents"], []);
  client.setQueryData(["whoami"], { login: "alice" });
  const reads = [
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
  ];
  const viewport = stubViewport(DESKTOP_WIDTH);
  const hold: { navigate?: NavigateFunction } = {};
  function Page({ addressed }: { addressed: boolean }): ReactNode {
    useDrawerPage(issue);
    return addressed ? (
      <DetailsHistory issue={issue} state={READ_THROUGH_TWO} />
    ) : (
      <>
        <IssueIdentityRow
          actions={[]}
          ancestors={[]}
          issueKey={KEY}
          note={null}
          project={drawerIssue.project}
          title={drawerIssue.title}
          titleGone={false}
        />
        <DetailsDrawerPane>
          <PeopleSection of={issue} />
          <DetailsHistory issue={issue} state={READ_THROUGH_TWO} />
        </DetailsDrawerPane>
      </>
    );
  }
  function Pages(): ReactNode {
    const { pathname } = useLocation();
    hold.navigate = useNavigate();
    return <Page addressed={pathname.endsWith("/collaborators")} key={pathname} />;
  }
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${KEY}/collaborators`]}>
      <QueryClientProvider client={client}>
        <FollowingReaderActsProvider>
          <DetailsDrawerShell>
            <Pages />
          </DetailsDrawerShell>
        </FollowingReaderActsProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const drawer = view.getByTestId("desktop-margin-shell");
    await waitFor(() => expect(drawer).not.toHaveAttribute("hidden"));
    expect(frames.asked().length, "the first address queued no reveal").toBeGreaterThan(0);
    act(() => {
      source.focus();
      hold.navigate?.(`/issues/${KEY}`);
    });
    const people = await within(drawer).findByRole("button", { name: /^People/ });
    expect(people, "the current page's People section did not start open").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await userEvent.click(people);
    expect(people).toHaveAttribute("aria-expanded", "false");
    await userEvent.click(view.getByTestId("issue-details-control"));
    expect(drawer).toHaveAttribute("hidden");
    act(() => source.focus());
    expect(source).toHaveFocus();
    for (let frame = 0; frame < 25; frame += 1) await frames.run();
    expect(
      document.activeElement,
      "the old address reopened the new drawer and focused Close"
    ).toBe(source);
    expect(drawer).toHaveAttribute("hidden");
    await userEvent.click(view.getByTestId("issue-details-control"));
    expect(drawer).not.toHaveAttribute("hidden");
    expect(people).toBeVisible();
    expect(
      people,
      "the old address reopened the current page's reader-closed People section"
    ).toHaveAttribute("aria-expanded", "false");
  } finally {
    view.unmount();
    controls.unmount();
    client.clear();
    for (const read of reads) read.mockRestore();
    viewport();
    frames.restore();
    if (keptSections === null) window.localStorage.removeItem(sectionsKey);
    else window.localStorage.setItem(sectionsKey, keptSections);
  }
});

function drawPhoneDetails(path: string) {
  const viewport = stubViewport(PHONE_WIDTH);
  const revealing = new AbortController();
  const controls = render(
    <div>
      <button type="button">Address source</button>
      <button type="button">Reader's next place</button>
    </div>
  );
  const source = controls.getByRole("button", { name: "Address source" });
  const reader = controls.getByRole("button", { name: "Reader's next place" });
  act(() => source.focus());
  const client = detailsDrawerClient();
  client.setQueryData(["agents"], []);
  client.setQueryData(["whoami"], { login: "alice" });
  const reads = [
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: KEY,
      legion_registry: "ok",
      people: [],
    }),
  ];
  const hold: {
    closeAutomatically?: () => void;
    draw?: () => void;
    reach?: (address: AbortController) => void;
  } = {};
  function PendingPane(): ReactNode {
    const [drawn, setDrawn] = useState(false);
    const drawer = useMarginDrawer();
    hold.closeAutomatically = () => drawer?.setOpen(false, "automatic");
    const openAt = useOpenDetailsAt();
    hold.draw = () => setDrawn(true);
    hold.reach = (address) =>
      openAt("collaborators", false, { focus: address, reveal: revealing.signal });
    return (
      <>
        <Opener row="collaborators" />
        <DetailsDrawerPane>
          {drawn ? (
            <>
              <IssueScope />
              <DetailsPeople issue={issue} state={READ_THROUGH_TWO} />
              <DetailsHistory issue={issue} state={READ_THROUGH_TWO} />
            </>
          ) : null}
        </DetailsDrawerPane>
      </>
    );
  }
  const moves: Element[] = [];
  const focused = (event: Event) => {
    if (event.target instanceof Element) moves.push(event.target);
  };
  document.addEventListener("focusin", focused, true);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <FollowingReaderActsProvider>
            <DetailsDrawerShell>
              <PendingPane />
            </DetailsDrawerShell>
          </FollowingReaderActsProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const drawer = view.getByTestId("desktop-margin-shell");
  return {
    drawer,
    hold,
    moves,
    reader,
    source,
    view,
    restore(): void {
      revealing.abort();
      view.unmount();
      controls.unmount();
      document.removeEventListener("focusin", focused, true);
      client.clear();
      for (const read of reads) read.mockRestore();
      viewport();
    },
  };
}

for (const address of ["collaborators", "activity"] as const) {
  test.each(["reader's Tab", "reader stays"] as const)(
    `the phone /${address} address respects the %s before its issue read answers`,
    async (after) => {
      const page = drawPhoneDetails(`/issues/${KEY}/${address}`);
      try {
        expect(page.drawer).toHaveAttribute("hidden");
        expect(page.source).toHaveFocus();
        if (after === "reader's Tab") {
          await userEvent.keyboard("{Tab}");
          expect(page.reader).toHaveFocus();
        }
        act(() => page.hold.draw?.());
        await nextFrames(4);
        if (after === "reader's Tab") {
          expect(document.activeElement, "the expired phone address activated Details' modal").toBe(
            page.reader
          );
          expect(page.drawer).toHaveAttribute("hidden");
          expect(page.drawer).not.toHaveAttribute("aria-modal");
          expect(dialogOpen()).toBe(false);
        } else {
          expect(page.drawer).not.toHaveAttribute("hidden");
          expect(page.drawer).toHaveAttribute("aria-modal", "true");
          expect(dialogOpen()).toBe(true);
          expect(page.moves, "the case missed the phone dialog's own opening focus").toContain(
            page.drawer
          );
          const target =
            address === "collaborators"
              ? within(page.drawer).getByRole("button", { name: PROPERTY_LABELS.collaborators })
              : within(page.drawer).getByTestId("details-close");
          expect(
            document.activeElement,
            "the fresh phone address lost its final intended destination"
          ).toBe(target);
          if (address === "collaborators") expect(target).toHaveAttribute("aria-expanded", "true");
          else expect(within(page.drawer).getByTestId("issue-history")).toBeDefined();
        }
      } finally {
        page.restore();
      }
    }
  );
}

test.each(["tv", "to"] as const)(
  "the fresh phone %s chord keeps its final destination through the dialog's own opening focus",
  async (chord) => {
    const page = drawPhoneDetails(`/issues/${KEY}`);
    try {
      act(() => page.hold.draw?.());
      expect(page.drawer).toHaveAttribute("hidden");
      await userEvent.keyboard(chord);
      await nextFrames(4);
      expect(page.drawer).toHaveAttribute("aria-modal", "true");
      expect(dialogOpen()).toBe(true);
      expect(page.moves, "the chord did not pass through the dialog's opening stop").toContain(
        page.drawer
      );
      const target =
        chord === "tv"
          ? within(page.drawer).getByTestId("issue-history")
          : within(page.drawer).getByRole("button", { name: PROPERTY_LABELS.collaborators });
      expect(
        document.activeElement,
        "the fresh phone chord lost its final intended destination"
      ).toBe(target);
    } finally {
      page.restore();
    }
  }
);

test.each(["reader", "automatic"] as const)(
  "an expired address row opener cannot reactivate a phone drawer after the %s close, and a fresh click still reaches Collaborators",
  async (close) => {
    const page = drawPhoneDetails(`/issues/${KEY}/collaborators`);
    let address: AbortController | undefined;
    try {
      act(() => page.hold.draw?.());
      await nextFrames(4);
      const collaborators = within(page.drawer).getByRole("button", {
        name: PROPERTY_LABELS.collaborators,
      });
      expect(collaborators, "the setup did not reach Collaborators before Close").toHaveFocus();
      expect(dialogOpen()).toBe(true);
      const pending = abortOnReaderAct();
      address = pending;
      if (close === "reader") {
        await userEvent.click(within(page.drawer).getByTestId("details-close"));
      } else {
        act(() => {
          window.dispatchEvent(new WheelEvent("wheel"));
          page.hold.closeAutomatically?.();
        });
      }
      expect(pending.signal.aborted, "the pending address's focus permission stayed live").toBe(
        true
      );
      expect(page.drawer).toHaveAttribute("hidden");
      expect(dialogOpen()).toBe(false);
      act(() => page.reader.focus());
      expect(page.reader).toHaveFocus();
      act(() => page.hold.reach?.(pending));
      await nextFrames(4);
      expect(
        document.activeElement,
        "the expired address row opener reactivated the phone modal"
      ).toBe(page.reader);
      expect(page.drawer).toHaveAttribute("hidden");
      expect(dialogOpen()).toBe(false);

      await userEvent.click(page.view.getByRole("button", { name: "Open at collaborators" }));
      await nextFrames(4);
      expect(page.drawer).toHaveAttribute("aria-modal", "true");
      expect(collaborators, "a fresh phone click lost its Collaborators landing").toHaveFocus();
    } finally {
      address?.abort();
      page.restore();
    }
  }
);

test("a cancelled Collaborators chord leaves People closed, while Back reveals and focuses Collaborators", async () => {
  const sectionsKey = userPreferenceStorageKey("alice", "issue.margin-sections");
  const keptSections = window.localStorage.getItem(sectionsKey);
  window.localStorage.removeItem(sectionsKey);
  const page = drawPeopleInDrawer(`/issues/${KEY}`, { peopleSection: true });
  const controls = render(<button type="button">Chord source</button>);
  let frames: HeldFrames | undefined;
  try {
    act(() => page.hold.open?.(true));
    await waitFor(() => expect(page.box.querySelector(HISTORY_BLOCK)).not.toBeNull());
    await nextFrames(2);
    const people = within(page.box).getByRole("button", { name: /^People/ });
    expect(people).toHaveAttribute("aria-expanded", "true");
    const source = controls.getByRole("button", { name: "Chord source" });
    act(() => source.focus());
    frames = framesByHand();
    await userEvent.keyboard("to");
    await userEvent.click(people);
    expect(people).toHaveAttribute("aria-expanded", "false");
    act(() => source.focus());
    for (let frame = 0; frame < 25; frame += 1) await frames.run();
    expect(people, "the cancelled chord reopened the reader's People section").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    expect(source).toHaveFocus();
    act(() => page.hold.navigate?.(`/issues/${KEY}`));
    act(() => page.hold.navigate?.(-1));
    for (let frame = 0; frame < 25; frame += 1) await frames.run();
    expect(people, "Back did not reveal the fresh address's People section").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    expect(page.control()).toHaveAttribute("aria-expanded", "true");
    expect(page.control(), "Back lost the fresh address's Collaborators landing").toHaveFocus();
  } finally {
    page.restore();
    controls.unmount();
    frames?.restore();
    if (keptSections === null) window.localStorage.removeItem(sectionsKey);
    else window.localStorage.setItem(sectionsKey, keptSections);
  }
});

test.each(["reader stays", "reader act", "unrelated focus loss", "unmarked main focus"] as const)(
  "a cached collaborators address with the app's main placement respects a %s",
  async (after) => {
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    const frames = framesByHand();
    const elsewhere = document.createElement("button");
    elsewhere.textContent = "Elsewhere";
    const page = drawPeopleInDrawer(`/issues/${KEY}/collaborators`, { pageMain: true });
    try {
      const main = page.box.closest("main");
      if (main === null) throw new Error("the cached address fixture drew no app main");
      expect(main, "the app's main placement did not run before the address's frame").toHaveFocus();
      if (after === "reader act") {
        await userEvent.keyboard("{Shift}");
      } else if (after === "unrelated focus loss") {
        document.body.append(elsewhere);
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        act(() => elsewhere.remove());
        expect(document.body).toHaveFocus();
      } else if (after === "unmarked main focus") {
        act(() => page.control().focus());
        expect(page.control()).toHaveFocus();
        act(() => main.focus());
        expect(main).toHaveFocus();
      }
      for (let frame = 0; frame < 25; frame += 1) await frames.run();
      expect(
        document.activeElement,
        "the cached address ignored its following's focus permission after main"
      ).toBe(
        after === "reader stays"
          ? page.control()
          : after === "unrelated focus loss"
            ? document.body
            : main
      );
      expect(page.control()).toHaveAttribute("aria-expanded", "true");
    } finally {
      page.restore();
      elsewhere.remove();
      frames.restore();
    }
  }
);

test.each(
  (["is requested", "leaves with its agent"] as const).flatMap((ending) => [
    { ending, lands: "subscriber:reviewer", listed: "tester, wide, reviewer" },
    { ending, lands: "subscriber:reviewer", listed: "reviewer, tester, wide" },
    { ending, lands: "Subscribers", listed: "tester, wide" },
  ])
)(
  "among $listed, tester's Unsubscribe that $ending hands the focus past wide's, which cannot be pressed, to $lands",
  async ({ ending, lands, listed }) => {
    const rows = listed.split(", ");
    let subscribed: readonly Subscriber[] = rows.map((session_id) => ({
      ...SUBSCRIBER,
      session_id,
      title: session_id,
      ...(session_id === "wide" ? { removable: false, via: "notifications.dispatch.>" } : {}),
    }));
    const list = spyOn(api, "getIssueSubscribers").mockImplementation(async () => ({
      rows: [...subscribed],
    }));
    const write = spyOn(api, "unsubscribeIssueSession").mockImplementation(
      async (_key, session) => {
        subscribed =
          ending === "is requested"
            ? subscribed.map((one) =>
                one.session_id === session ? { ...one, unsubscribe_requested: true } : one
              )
            : subscribed.filter((one) => one.session_id !== session);
      }
    );
    const view = renderPeople();
    try {
      const opener = await screen.findByRole("button", { name: SUBSCRIBERS });
      await waitFor(() => expect(opener.textContent).toContain(String(rows.length)));
      await userEvent.click(opener);
      const pressed = (await screen.findAllByRole("button", { name: "Unsubscribe" })).find(
        (button) => button.closest("li")?.dataset.detailsProperty === "subscriber:tester"
      );
      if (pressed === undefined) throw new Error("no Unsubscribe is drawn");
      await userEvent.click(pressed);
      await userEvent.click(
        within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" })
      );
      await waitFor(() => expect(pressed).not.toBeInTheDocument());
      const landed = document.activeElement;
      const row = landed?.closest("li")?.dataset.detailsProperty;
      expect(landed === opener ? "Subscribers" : row).toBe(lands);
    } finally {
      view.unmount();
      list.mockRestore();
      write.mockRestore();
    }
  }
);
