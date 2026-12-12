import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { answerArtifactReviews, answerAskAnswers } from "../../__tests__/send-answers";
import { asksWithNoReplies } from "../../__tests__/waiting-reads";
import { ApiError, api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { handoffsQuery, myRepliesKey } from "../../api/queries";
import type {
  Comment,
  DecisionEntry,
  HandoffSummary,
  IssueAskRow,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  LegionIssueResponse,
  MyRepliesResponse,
} from "../../api/types";
import { anchorQuote, decisionBlockId } from "../decision-card/change-anchor";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import { decisionHeading } from "../issue/decision-heading";
import { mockHeaderReads } from "../issue/header-fixture";
import { HeaderWithSidebar } from "../issue/header-host-fixture";
import { NoTooltips } from "../issue-page/NoTooltips";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { PublishedReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import DashboardTab from "./DashboardTab";
import asksOpenBody from "./fixtures/asks-open.json";
import changesBody from "./fixtures/changes.json";
import coverageBody from "./fixtures/coverage.json";
import decisionsBody from "./fixtures/decisions.json";
import handoffsBody from "./fixtures/handoffs.json";
import issueBody from "./fixtures/issue.json";
import planningBody from "./fixtures/legion-issue/planning.json";
import myRepliesBody from "./fixtures/my-replies.json";
import { PhaseTrack } from "./PhaseTrack";
import { useDashboardNames } from "./useDashboardNames";
import { useWaitingItems, waitingItems } from "./useWaitingItems";
import { WAITING_STEP, WaitingList } from "./WaitingList";

// The timing table of the plan: what
// waits leaves the list and the count as each write lands and the event refreshes the read it
// changed, with no reload, and the header's count, read from the same hook beside the list, is
// the list's length on every render. One `QueryClient`, and a fake client over a store each row
// changes as the server would.

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "ACME-1";
const READER = "alice";

interface Store {
  issue: IssueDetails;
  asks: IssueAskRow[];
  decisions: IssueDecisions;
  changes: Comment[];
  coverage: IssueCoverage;
  replies: MyRepliesResponse;
}

function fixtures(): Store {
  return structuredClone({
    asks: asksOpenBody as unknown as IssueAskRow[],
    changes: changesBody as unknown as Comment[],
    coverage: coverageBody as unknown as IssueCoverage,
    decisions: decisionsBody as unknown as IssueDecisions,
    issue: issueBody as unknown as IssueDetails,
    replies: myRepliesBody as unknown as MyRepliesResponse,
  });
}

/** Takes every decision out of `store`, and the approval of each of the issue's documents, so
 *  neither waits on the reader. */
function withoutDecisionsAndApprovals(store: Store): void {
  store.decisions = { ...store.decisions, entries: [] };
  store.issue = {
    ...store.issue,
    artifacts: (store.issue.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval: undefined,
    })),
  };
}

/** A store of `count` questions that wait on the reader and nothing else, newest first by id. */
function questions(count: number): Store {
  const store = fixtures();
  const base = store.asks.find(
    (ask) =>
      ask.kind === "question" &&
      ask.waiting_on === "human" &&
      ask.waiting_on_person === READER &&
      (ask.options ?? []).length === 0
  );
  if (base === undefined) throw new Error("the asks fixture holds no question for the reader");
  store.asks = Array.from({ length: count }, (_, index) => ({
    ...base,
    asked_of_at: null,
    created_at: `2026-11-25T10:${String(index).padStart(2, "0")}:00Z`,
    edited_at: null,
    id: `q-${index}`,
    last_reply: null,
  })) as IssueAskRow[];
  withoutDecisionsAndApprovals(store);
  store.replies = { ...store.replies, rows: [] };
  return store;
}

/** The items R4's rule makes of what `store` holds, as the server would answer it now. */
function expected(store: Store) {
  return waitingItems({
    asks: store.asks,
    changes: store.changes,
    coverage: store.coverage,
    decisions: store.decisions,
    issue: store.issue,
    replies: store.replies,
    viewer: READER,
  });
}

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

/** The fake client: each read answers what `store` holds when it is made. */
function serve(store: Store): void {
  spies.push(
    spyOn(api, "whoAmI").mockImplementation(async () => ({ login: READER }) as never),
    spyOn(api, "getIssue").mockImplementation(async () => store.issue),
    spyOn(api, "listIssueAsks").mockImplementation(async () => store.asks),
    // The one read every host of the ask card shares, the issue's asks with their threads
    // (`issue-page/AskRowCard.tsx`): each ask the store holds, with no reply, so each item's
    // card is seeded from it and reads no thread of its own.
    spyOn(api, "listIssueAskThreads").mockImplementation(
      async () => asksWithNoReplies(store.asks) as never
    ),
    spyOn(api, "getIssueDecisions").mockImplementation(async () => store.decisions),
    spyOn(api, "listComments").mockImplementation(async () => store.changes as never),
    spyOn(api, "getIssueCoverage").mockImplementation(async () => store.coverage),
    spyOn(api, "listMyReplies").mockImplementation(async () => store.replies),
    spyOn(api, "getComment").mockImplementation(async () => {
      throw new Error("no thread read here");
    }),
    spyOn(api, "getMessage").mockImplementation(async () => {
      throw new Error("no thread read here");
    })
  );
}

/** The header's count, as the new page's header reads it: the number of the same hook's items. */
function HeaderCount(): ReactNode {
  return <output data-testid="header-count">{useWaitingItems(KEY).items.length}</output>;
}

/** What the list draws, beside the header's count, and a mismatch on any render. */
const mismatches: string[] = [];

function Harness({ store }: { store: Store }): ReactNode {
  const { items } = useWaitingItems(KEY);
  // The names Dashboard publishes for what its items cite, asked before any read answers them,
  // so no text reads a reference of its own (R8); no batched read is made here.
  const names = useDashboardNames(store.issue, {
    references: [],
    settled: false,
    texts: items.flatMap((item) =>
      item.kind === "decision"
        ? [decisionHeading(item.decision), item.decision.text]
        : item.kind === "question" || item.kind === "approval"
          ? [item.ask.question]
          : []
    ),
  });
  const [drawn, setDrawn] = useState(WAITING_STEP);
  const header = document.querySelector('[data-testid="header-count"]')?.textContent;
  const listed = document.querySelector('[data-testid="dashboard-waiting-count"]')?.textContent;
  if (header !== undefined && listed !== undefined && header !== listed) {
    mismatches.push(`${header} != ${listed}`);
  }
  return (
    <PublishedReferenceNames published={names.published}>
      <HeaderCount />
      <WaitingList
        drawn={drawn}
        issue={store.issue}
        items={items}
        names={names}
        onMore={() => setDrawn((count) => count + WAITING_STEP)}
        page="new"
        viewer={READER}
      />
    </PublishedReferenceNames>
  );
}

function draw(store: Store) {
  serve(store);
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  spies.push(reload);
  mismatches.length = 0;
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <Harness store={store} />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  return { client, reload, view };
}

function drawnIds(): string[] {
  return [...document.querySelectorAll('[data-testid^="dashboard-item-"]')].map(
    (item) => item.getAttribute("data-testid") ?? ""
  );
}

async function expectCount(count: number): Promise<void> {
  await waitFor(() => {
    expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe(String(count));
    expect(screen.getByTestId("header-count").textContent).toBe(String(count));
  });
}

async function refresh(client: QueryClient, queryKey: readonly unknown[]): Promise<void> {
  await act(() => client.invalidateQueries({ queryKey }));
}

test("K1: a question leaves the list and the count once its answer lands and the ask event refreshes", async () => {
  const store = questions(2);
  const { client, reload, view } = draw(store);
  try {
    await expectCount(2);
    store.asks = store.asks.filter((ask) => ask.id !== "q-1");
    await refresh(client, ["asks", KEY]);
    await expectCount(1);
    expect(drawnIds()).toEqual(["dashboard-item-question-q-0"]);
    expect(reload).not.toHaveBeenCalled();
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K2 and K3: a question stays while its answer is out, and stays with the refusal's words", async () => {
  const store = questions(1);
  const answer = Promise.withResolvers<never>();
  const answerAsk = answerAskAnswers().mockImplementation(() => answer.promise);
  const { view } = draw(store);
  try {
    await expectCount(1);
    const item = screen.getByTestId("dashboard-item-question-q-0");
    const user = userEvent.setup();
    const field = item.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
    if (field === null) throw new Error("the question draws no answer box");
    await user.type(field, "Newest first.");
    await user.click(within(item).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await expectCount(1);
    expect(screen.getByTestId("dashboard-item-question-q-0")).toBeTruthy();
    await act(async () => {
      answer.reject(new ApiError(409, { code: "ASK_CLOSED", error: "This question is closed." }));
    });
    await expectCount(1);
    expect(screen.getByTestId("dashboard-item-question-q-0").textContent).not.toBe("");
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K4: a kept decision leaves even where a decisions read still out answers it waiting", async () => {
  const store = fixtures();
  store.asks = [];
  store.replies = { ...store.replies, rows: [] };
  const { client, view } = draw(store);
  try {
    const before = expected(store);
    await expectCount(before.length);
    const decision = before.flatMap((one) => (one.kind === "decision" ? [one.decision] : []))[0];
    if (decision === undefined) throw new Error("the decisions fixture holds none to review");
    const blockId = decisionBlockId(decision) ?? decision.node.id;
    const kept = {
      artifact_id: store.issue.primary_artifact_id,
      block_id: blockId,
      changed_version: decision.changed_version,
      kept_at: "2026-11-25T12:00:00Z",
      kept_by: READER,
    };
    spies.push(
      spyOn(api, "keepDecision").mockImplementation(async () => {
        // The server keeps it: every read after the Keep answers it kept.
        store.decisions = {
          ...store.decisions,
          entries: (store.decisions.entries ?? []).map((one) =>
            one.ref === decision.ref
              ? { ...one, kept, kept_by: READER, waiting_review: false }
              : one
          ),
        } as IssueDecisions;
        return kept as never;
      })
    );
    // A decisions read asked before the Keep, still out as it lands, which answers it waiting.
    const stillWaiting = structuredClone(store.decisions);
    const read = Promise.withResolvers<IssueDecisions>();
    spies.push(
      spyOn(api, "getIssueDecisions")
        .mockImplementationOnce(() => read.promise)
        .mockImplementation(async () => store.decisions)
    );
    void client.invalidateQueries({ queryKey: ["decisions", KEY] });
    const item = screen.getByTestId(`dashboard-item-decision-${blockId}`);
    await userEvent.setup().click(within(item).getByRole("button", { name: "Keep" }));
    await act(async () => {
      read.resolve(stillWaiting);
    });
    await expectCount(before.length - 1);
    expect(screen.queryByTestId(`dashboard-item-decision-${blockId}`)).toBeNull();
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K5: a thread leaves once the reply lands and the event refreshes the replies read", async () => {
  const store = fixtures();
  store.asks = [];
  store.decisions = { ...store.decisions, entries: [] };
  const { client, view } = draw(store);
  try {
    const rows = (store.replies.rows ?? []).filter(
      (row) => !(row.root_author?.kind === "session" && row.root_author.id === "legion-daemon:ACME")
    );
    await expectCount(rows.length + 1);
    const answered = rows[0];
    if (answered === undefined) throw new Error("the replies fixture holds no thread");
    store.replies = {
      ...store.replies,
      rows: (store.replies.rows ?? []).filter((row) => row.thread_id !== answered.thread_id),
    };
    await refresh(client, myRepliesKey);
    await expectCount(rows.length);
    expect(screen.queryByTestId(`dashboard-item-thread-${answered.thread_id}`)).toBeNull();
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K6: a stale approval leaves once the issue read says approved, and holds until then", async () => {
  const store = fixtures();
  store.asks = [];
  store.decisions = { ...store.decisions, entries: [] };
  store.replies = { ...store.replies, rows: [] };
  const stale = (store.issue.artifacts ?? []).find(
    (artifact) => artifact.approval?.state === "stale"
  );
  if (stale === undefined) throw new Error("the issue fixture holds no stale approval");
  spies.push(answerArtifactReviews().mockImplementation(async () => ({}) as never));
  const { client, view } = draw(store);
  try {
    await expectCount(1);
    const item = screen.getByTestId(`dashboard-item-stale-${stale.id}`);
    await userEvent.setup().click(within(item).getByRole("button", { name: /^Approve v\d+$/ }));
    await expectCount(1);
    store.issue = {
      ...store.issue,
      artifacts: (store.issue.artifacts ?? []).map((artifact) =>
        artifact.id === stale.id && artifact.approval !== undefined
          ? {
              ...artifact,
              approval: {
                ...artifact.approval,
                state: "approved",
                version: artifact.approval.latest_version,
              },
            }
          : artifact
      ),
    };
    await refresh(client, ["issue", KEY]);
    await expectCount(0);
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K7: a decision leaves once a Change lands and the comment event refreshes the comments", async () => {
  const store = fixtures();
  store.asks = [];
  store.replies = { ...store.replies, rows: [] };
  store.issue = {
    ...store.issue,
    artifacts: (store.issue.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval: undefined,
    })),
  };
  const { client, view } = draw(store);
  try {
    const before = expected(store);
    await expectCount(before.length);
    const decision = before.flatMap((one) => (one.kind === "decision" ? [one.decision] : []))[0];
    const change = store.changes[0];
    if (decision === undefined || change === undefined) throw new Error("no decision to change");
    // The person's Change, anchored to the decision's own words, newer than its words.
    store.changes = [
      ...store.changes,
      {
        ...change,
        anchor: { ...change.anchor, quote: anchorQuote(decision) ?? decision.text },
        author: { id: READER, kind: "user" },
        created_at: "2026-11-26T12:00:00Z",
        id: "change-new",
      } as Comment,
    ];
    await refresh(client, ["comments", KEY]);
    await expectCount(before.length - 1);
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("P1: with seven items and five drawn, one leaving draws the sixth and says one is left", async () => {
  const store = questions(7);
  const { client, view } = draw(store);
  try {
    await expectCount(7);
    expect(drawnIds()).toHaveLength(5);
    expect(screen.getByRole("button", { name: /^Show the next five/ }).textContent).toContain("2");
    store.asks = store.asks.filter((ask) => ask.id !== "q-4");
    await refresh(client, ["asks", KEY]);
    await expectCount(6);
    expect(drawnIds()).toHaveLength(5);
    expect(drawnIds()).toContain("dashboard-item-question-q-1");
    expect(screen.getByRole("button", { name: /^Show the next five/ }).textContent).toContain("1");
  } finally {
    view.unmount();
  }
});

test("P2: with eleven items and the next five shown, one leaving draws ten and no control", async () => {
  const store = questions(11);
  const { client, view } = draw(store);
  try {
    await expectCount(11);
    await userEvent.setup().click(screen.getByRole("button", { name: /^Show the next five/ }));
    expect(drawnIds()).toHaveLength(10);
    store.asks = store.asks.filter((ask) => ask.id !== "q-10");
    await refresh(client, ["asks", KEY]);
    await expectCount(10);
    expect(drawnIds()).toHaveLength(10);
    expect(screen.queryByRole("button", { name: /^Show the next five/ })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("L1: a live delta that moves the phase to testing marks Testing with no reload", async () => {
  const client = new QueryClient();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  spies.push(reload);
  const state = (phase: string): LegionIssueResponse =>
    ({ configured: true, state: { phase, roles: [] } }) as unknown as LegionIssueResponse;
  // The socket writes each delta of the live view into the query's cache (`applyDelta`); the
  // track reads that cache and subscribes nothing here.
  client.setQueryData(legionIssueQuery(KEY).queryKey, state("planning"));
  function Track(): ReactNode {
    const legion = useQuery({ ...legionIssueQuery(KEY), enabled: false }).data;
    return <PhaseTrack handoffs={[]} issueKey={KEY} legion={legion} />;
  }
  // Under the router every page is drawn in, which the issue page's watch of its following
  // reads (`AppProviders`).
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <Track />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    expect(document.querySelector('[aria-current="step"]')?.textContent).toBe("Planning");
    act(() => {
      client.setQueryData(legionIssueQuery(KEY).queryKey, state("testing"));
    });
    expect(reload).not.toHaveBeenCalled();
    expect(document.querySelector('[aria-current="step"]')?.textContent).toBe("Testing");
  } finally {
    view.unmount();
  }
});

// The state table's S5 and S6 (S4 is P1 of `PhaseTrack.test.tsx`): in planning, with the captured
// handoffs drawn, a newer `implement` round lands in `["handoffs", KEY]` as the `handoff.recorded`
// event's refresh writes it (`api/event-refresh.ts`), with the fake client answering the list the
// server would; then a live delta moves the phase to testing.
test("L2: a newer handoff moves its step's link and count with no reload, and a move to testing keeps the links", async () => {
  const store: { handoffs: HandoffSummary[] } = { handoffs: structuredClone(handoffsBody) };
  spies.push(spyOn(api, "listHandoffs").mockImplementation(async () => store.handoffs));
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  spies.push(reload);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const inPlanning: LegionIssueResponse = planningBody;
  client.setQueryData(legionIssueQuery(KEY).queryKey, inPlanning);
  // The two reads as Dashboard reads them (`DashboardTab.tsx`).
  function Track(): ReactNode {
    const legion = useQuery({ ...legionIssueQuery(KEY), enabled: false }).data;
    const handoffs = useQuery({ ...handoffsQuery(KEY), ...EVENT_FRESH }).data;
    return <PhaseTrack handoffs={handoffs} issueKey={KEY} legion={legion} />;
  }
  const handoffPath = (id: string) => buildIssuePath({ handoffId: id, key: KEY, kind: "handoff" });
  const links = () =>
    screen.getAllByRole("link").map((link) => [link.textContent, link.getAttribute("href")]);
  // The captured list's newest row of each phase, and the next `implement` round Legion writes:
  // the captured newest `implement` row (version 27) with the version after it and an id of its own.
  const implement27 = store.handoffs.find(
    (handoff) => handoff.id === "2dda7916-dbc7-47af-8481-ff6f38e4cfeb"
  );
  if (implement27 === undefined) throw new Error("the captured list holds no implement version 27");
  expect([implement27.phase, implement27.version]).toEqual(["implement", 27]);
  const newer: HandoffSummary = {
    ...implement27,
    id: "7c0b9e5e-3f6a-4d21-9b8e-5a1f2c4d6e70",
    version: implement27.version + 1,
  };
  const drawnBefore = [
    ["Planning 2", handoffPath("ed43a395-0a8f-4775-8464-b7c699f8a813")],
    ["Implementing 3", handoffPath(implement27.id)],
    ["Testing 3", handoffPath("8a4cdddb-aeb5-4a9b-9c26-0a5812eba30f")],
    ["Reviewing 2", handoffPath("aab45e67-5596-4da8-af57-59e41e262cb7")],
  ];
  const drawnAfter = drawnBefore.map(([name, href]) =>
    name === "Implementing 3" ? ["Implementing 4", handoffPath(newer.id)] : [name, href]
  );
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <Track />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(links()).toEqual(drawnBefore));
    // S5: the server lists the newer round first, as it lists every phase's newest first.
    store.handoffs = [newer, ...store.handoffs];
    await refresh(client, ["handoffs", KEY]);
    await waitFor(() => expect(links()).toEqual(drawnAfter));
    expect(reload).not.toHaveBeenCalled();
    // S6: the live delta moves the phase; the track marks Testing and keeps every link.
    const inTesting: LegionIssueResponse = {
      ...planningBody,
      state: { ...planningBody.state, phase: "testing" },
    };
    act(() => {
      client.setQueryData(legionIssueQuery(KEY).queryKey, inTesting);
    });
    expect(document.querySelector('[aria-current="step"]')?.textContent).toBe("Testing 3");
    expect(links()).toEqual(drawnAfter);
    expect(reload).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("H1: the header's count is the list's length on every render through the events", async () => {
  const store = questions(3);
  const { client, view } = draw(store);
  try {
    await expectCount(3);
    for (const id of ["q-2", "q-1", "q-0"]) {
      store.asks = store.asks.filter((ask) => ask.id !== id);
      await refresh(client, ["asks", KEY]);
    }
    await expectCount(0);
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

/** The captured reads with a question that waits on the reader, a question that waits on another
 *  person and the reader's unread threads, each in the issue read's open asks as in its asks read
 *  where it is an ask, and nothing else: no decision and no approval. */
function turnSeed(): Store {
  const store = fixtures();
  const question = (reader: boolean) =>
    store.asks.find(
      (ask) =>
        ask.kind === "question" &&
        ask.state === "open" &&
        ask.waiting_on === "human" &&
        (ask.waiting_on_person === READER) === reader
    );
  const mine = question(true);
  const theirs = question(false);
  if (mine === undefined || theirs === undefined) {
    throw new Error("the asks fixture holds no question for the reader and one for another person");
  }
  const kept = new Set([mine.id, theirs.id]);
  store.asks = [mine, theirs];
  withoutDecisionsAndApprovals(store);
  store.issue = {
    ...store.issue,
    open_asks: (store.issue.open_asks ?? []).filter((ask) => kept.has(ask.id)),
  };
  return store;
}

// Today's header counts what waits on the reader by Dashboard's rule over Dashboard's reads
// (`issue/useWhoseTurn.ts`), so on one issue the two draw one number, each from the reads it
// makes itself. The seed makes that count differ by construction from the count of the issue
// read's open asks a person's turn holds (`waitingOnHuman`): the question for the reader counts
// in both, the question for another person only in the open asks, and the two unread threads
// not daemon-written only in Dashboard's items.
test("H2: today's header and Dashboard draw one count of what waits on the reader", async () => {
  const store = turnSeed();
  const openAsks = (store.issue.open_asks ?? []).filter((ask) => ask.state === "open");
  expect(waitingOnHuman(openAsks), "the open asks a person's turn holds").toHaveLength(2);
  expect(expected(store), "Dashboard's items").toHaveLength(3);
  serve(store);
  spies.push(
    { mockRestore: mockHeaderReads() },
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never)
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const inPlanning: LegionIssueResponse = planningBody;
  client.setQueryData(legionIssueQuery(KEY).queryKey, inPlanning);
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <HeaderWithSidebar issue={store.issue} />
        <DashboardTab issueKey={KEY} page="today" />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    await waitFor(() => {
      expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("3");
      expect(screen.getByTestId("issue-whose-turn").textContent).toBe("Waiting on you · 3");
    });
  } finally {
    view.unmount();
  }
});

// The tab and its count of what waits read the issue's asks once, whole (`issueAsksQuery`,
// `asks?state=all`), and the tab's tiles and references take the open ones from that read
// (`DashboardTab.tsx`'s `openAsks`): a read of the open asks of the tab's own was a second
// request on every mount, and every ask event refetched both.
test("a Dashboard mount sends one read of the issue's asks, all of them", async () => {
  const store = questions(2);
  serve(store);
  spies.push(
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never)
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const inPlanning: LegionIssueResponse = planningBody;
  client.setQueryData(legionIssueQuery(KEY).queryKey, inPlanning);
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <DashboardTab issueKey={KEY} page="today" />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("2")
    );
    expect(api.listIssueAsks).toHaveBeenCalledTimes(1);
    expect(api.listIssueAsks).toHaveBeenCalledWith(KEY, "all");
  } finally {
    view.unmount();
  }
});

/** What `written` gives a decision: its block, `like`'s own where none is given, its heading and
 *  its words, and the time and the document version in which they last changed. */
interface Written {
  readonly at: string;
  readonly block?: string;
  readonly heading: string;
  readonly version: number;
  readonly words: string;
}

/** The decision of the spec that `change` describes, as the decisions read answers it, made as
 *  `like` is, an agent's decision of the decisions fixture: its links, its decider and its wait
 *  for review are `like`'s, and its reading is the one the server sends of its text
 *  (`displayTree`). `warmMarkdownRenderer` must have resolved. */
function written(like: DecisionEntry, change: Written): DecisionEntry {
  const block = change.block ?? decisionBlockId(like);
  const spec = like.document;
  if (block === undefined || spec === null) throw new Error("the decision names no block");
  const text = `:::decision{#${block}}\n## ${change.heading}\n\n${change.words}\n:::\n`;
  const tree = displayTree(text);
  if (tree === undefined) throw new Error(`the engine read no tree of ${block}'s text`);
  return {
    ...like,
    changed_at: change.at,
    changed_version: change.version,
    document: { ...spec, block: `${KEY}/spec#${block}`, block_id: block },
    node: { id: `${KEY}/spec#${block}`, kind: "block" },
    ref: `dispatch://${KEY}/spec#b-${block}`,
    text,
    text_sha256: `${block}@${change.version}`,
    text_tree: tree,
  };
}

// The decisions read can answer its entries in another order than the answer before it, as when
// an agent's edit of one decision moves that decision after the others. A decision the next answer
// holds unchanged is drawn from the entry the page held, wherever the answer places it, so its
// card, its heading and its body keep the nodes they painted. A table's sideways scroll, a
// selection or a link's focus in them survives while the card's nodes stay in place in the page,
// with no removal and reinsertion; the page does not promise to keep them through a redraw that
// moves those nodes. The new answer below moves the card, so the test checks only that it keeps
// its nodes. A decision whose words changed draws its new words, one the answer no longer holds
// leaves, and one it holds for the first time is drawn. Each answer is a copy of its own, as a
// server's is.
test("a decision the next decisions read answers unchanged at another place keeps its card's, heading's and body's nodes, while another draws its new words, one leaves and one comes", async () => {
  const store = fixtures();
  store.asks = [];
  store.changes = [];
  store.replies = { ...store.replies, rows: [] };
  store.issue = {
    ...store.issue,
    artifacts: (store.issue.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval: undefined,
    })),
  };
  const entries = store.decisions.entries ?? [];
  // The fixture's two decisions that wait for review, the older first, and its three that do
  // not: a kept one, a person's and a replaced one, in the read's order.
  const [drawFive, countWaits] = entries.filter((entry) => entry.waiting_review);
  const others = entries.filter((entry) => !entry.waiting_review);
  if (drawFive === undefined || countWaits === undefined) {
    throw new Error("the decisions fixture holds no two decisions to review");
  }
  const gone = written(countWaits, {
    at: "2026-11-25T23:00:00Z",
    block: "d-gone",
    heading: "Count each thread once",
    version: 3,
    words: "Chosen so a thread with two unread replies is one item.",
  });
  store.decisions = structuredClone({ ...store.decisions, entries: [...entries, gone] });
  const testId = (entry: DecisionEntry) => `dashboard-item-decision-${decisionBlockId(entry)}`;
  const oldWords = "Chosen so the first screen holds the newest five.";
  const newWords = "Chosen so the first screen holds the five newest items.";
  const unchangedWords = "Chosen so the count and the list agree.";
  const { client, view } = draw(store);
  try {
    await expectCount(3);
    expect(drawnIds()).toEqual([testId(gone), testId(countWaits), testId(drawFive)]);
    const olderCard = screen.getByTestId(testId(drawFive));
    expect(await within(olderCard).findByText(oldWords, { exact: false })).toBeDefined();
    const card = screen.getByTestId(testId(countWaits));
    const heading = await within(card).findByText("Count what waits by its items");
    const body = await within(card).findByText(unchangedWords, { exact: false });

    // The agent edits the spec: it gives the older decision new words, which the read now
    // answers after the others, takes one decision out and writes a new one. The decision the
    // card above draws is answered as it was, at another place in the read.
    const edited = written(drawFive, {
      at: "2026-11-26T10:00:00Z",
      heading: "Draw five items at a time",
      version: 4,
      words: `${newWords} Shapes dispatch://ACME-1/spec#b-r1 and dispatch://ACME-1/spec#b-r3.`,
    });
    const added = written(countWaits, {
      at: "2026-11-26T09:00:00Z",
      block: "d-added",
      heading: "Count a stale approval once",
      version: 4,
      words: "Chosen so a stale approval and the request that covers it are one item.",
    });
    store.decisions = structuredClone({
      ...store.decisions,
      entries: [...others, countWaits, edited, added],
    });
    await refresh(client, ["decisions", KEY]);
    await waitFor(() =>
      expect(drawnIds()).toEqual([testId(edited), testId(added), testId(countWaits)])
    );
    // The edited decision's new words are painted in the commit that draws the new answer, the
    // commit in which a new paint of the unchanged decision's heading or body would have
    // replaced their nodes.
    const editedCard = screen.getByTestId(testId(edited));
    expect(await within(editedCard).findByText(newWords, { exact: false })).toBeDefined();
    expect(within(editedCard).queryByText(oldWords, { exact: false })).toBeNull();
    expect(
      screen.getByTestId(testId(countWaits)),
      "the new answer replaced the card of a decision it answered unchanged"
    ).toBe(card);
    expect(
      within(card).getByText("Count what waits by its items"),
      "the new answer replaced the nodes of an unchanged decision's heading"
    ).toBe(heading);
    expect(
      within(card).getByText(unchangedWords, { exact: false }),
      "the new answer replaced the nodes of an unchanged decision's body"
    ).toBe(body);
    await expectCount(3);
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});
