import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { graphNode } from "../../__tests__/graph-fixture";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { answerRequests } from "../../__tests__/network";
import {
  artifactRecordHandler,
  decisionsAndReadMarkHandlers,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import { prependEventToLog } from "../../api/event-feed";
import { eventRefreshTargets } from "../../api/event-refresh";
import { liveSocketFor } from "../../api/live-socket";
import { issueQuery, myRepliesKey } from "../../api/queries";
import { isLiveQuery, owedRefreshes, refreshQueries } from "../../api/query-refresh";
import type {
  Comment,
  DispatchEvent,
  GraphReferences,
  IssueAskRow,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  IssueReferences,
  MyRepliesResponse,
} from "../../api/types";
import asksOpenBody from "../dashboard/fixtures/asks-open.json";
import changesBody from "../dashboard/fixtures/changes.json";
import coverageBody from "../dashboard/fixtures/coverage.json";
import decisionsBody from "../dashboard/fixtures/decisions.json";
import handoffsBody from "../dashboard/fixtures/handoffs.json";
import issueBody from "../dashboard/fixtures/issue.json";
import myRepliesBody from "../dashboard/fixtures/my-replies.json";
import { type WaitingItem, waitingItems } from "../dashboard/useWaitingItems";
import { decisionBlockId } from "../decision-card/change-anchor";
import { DocumentRuntime } from "../doc/runtime";
import { decisionHeading } from "../issue/decision-heading";
import { IssuePage } from "../issue/IssuePage";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/page-routes";
import { presetPath } from "./issue-address";
import { DASHBOARD_WORDS } from "./page-words";
import { HeaderSlot } from "./slots/header";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import { ViewRowSlot } from "./slots/view-row";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "ACME-1";
const READER = "alice";
const readCoverage = api.getIssueCoverage.bind(api);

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

function itemsOf(store: Store): readonly WaitingItem[] {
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

function keysOf(store: Store): string[] {
  return itemsOf(store).map((item) => `${item.kind}-${item.id}`);
}

function six(): Store {
  const store = fixtures();
  const mine = (ask: IssueAskRow) =>
    ask.kind === "question" && ask.waiting_on === "human" && ask.waiting_on_person === READER;
  const kept = store.asks.find(mine);
  store.asks = store.asks.filter((ask) => !mine(ask) || ask.id === kept?.id);
  const reviewed = itemsOf(store).flatMap((item) => (item.kind === "decision" ? [item.id] : []));
  store.decisions = {
    ...store.decisions,
    entries: (store.decisions.entries ?? []).filter(
      (decision) => !reviewed.slice(1).includes(decisionBlockId(decision) ?? decision.node.id)
    ),
  };
  const kinds = itemsOf(store).map((item) => item.kind);
  expect(kinds.sort(), "the captured reads no longer hold the six items of the seed").toEqual([
    "approval",
    "decision",
    "question",
    "stale",
    "thread",
    "thread",
  ]);
  return store;
}

function nothing(): Store {
  const store = fixtures();
  store.asks = [];
  store.decisions = { ...store.decisions, entries: [] };
  store.replies = { ...store.replies, rows: [] };
  store.issue = {
    ...store.issue,
    artifacts: (store.issue.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval: undefined,
    })),
    open_asks: [],
  };
  return store;
}

const restoreReads: { mockRestore(): void }[] = [];
let sockets: FakeLiveSockets | undefined;
const clients: QueryClient[] = [];

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  for (const read of restoreReads.splice(0)) read.mockRestore();
  for (const client of clients.splice(0)) {
    liveSocketFor(client).close();
    client.clear();
  }
  sockets?.restore();
});

function serve(store: Store): void {
  restoreReads.push(
    ...stubReads(),
    spyOn(api, "getIssue").mockImplementation(async () => store.issue),
    spyOn(api, "listIssueAsks").mockImplementation(async () => store.asks),
    spyOn(api, "getIssueDecisions").mockImplementation(async () => store.decisions),
    spyOn(api, "listComments").mockImplementation(async () => store.changes as never),
    spyOn(api, "getIssueCoverage").mockImplementation(async () => store.coverage),
    spyOn(api, "listMyReplies").mockImplementation(async () => store.replies),
    spyOn(api, "listHandoffs").mockResolvedValue(handoffsBody as never),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "The document",
      token: "sha256:document",
      version: null,
      unsettled: false,
    }),
    spyOn(api, "getComment").mockImplementation(async () => {
      throw new Error("no thread read here");
    }),
    spyOn(api, "getMessage").mockImplementation(async () => {
      throw new Error("no thread read here");
    })
  );
  answerRequests(
    artifactRecordHandler((id) => store.issue.artifacts?.find((each) => each.id === id)),
    http.get("/api/v1/artifacts/:id/blocks", () => Response.json([])),
    http.get("/api/v1/issues/:key/references", () =>
      Response.json({
        linked_from: [],
        links: [],
        members: [],
        truncated: false,
      } satisfies IssueReferences)
    ),
    http.get("/api/v1/references", ({ request }) =>
      Response.json({
        edges: [],
        node: graphNode({
          id: new URL(request.url).searchParams.get("to") ?? "",
          kind: "artifact",
        }),
      } satisfies GraphReferences)
    ),
    ...decisionsAndReadMarkHandlers()
  );
}

let navigateTo: NavigateFunction | undefined;

function Where(): ReactNode {
  const { key, pathname, search } = useLocation();
  navigateTo = useNavigate();
  return <output data-entry={key} data-testid="where">{`${pathname}${search}`}</output>;
}

function Page({ viewRow = false }: { readonly viewRow?: boolean }): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const read = useQuery(issueQuery(route?.key));
  if (route === undefined) throw new Error(`${pathname} names no route`);
  if (read.data === undefined) return null;
  return (
    <ProvidersSlot issue={read.data} route={route}>
      <HeaderSlot issue={read.data} route={route} />
      {viewRow ? <ViewRowSlot issue={read.data} route={route} /> : null}
      <StageSlot issue={read.data} route={route} />
      <Where />
    </ProvidersSlot>
  );
}

function drawPage(
  address: string,
  store: Store,
  configure: () => void = () => {},
  page: ReactNode = <Page />
): RenderResult & { readonly client: QueryClient; readonly runtime: FakeDocumentRuntime } {
  serve(store);
  configure();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(client);
  const runtime = fakeDocumentRuntime({ text: "The document" });
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <DocumentRuntime.Provider value={runtime.runtime}>{page}</DocumentRuntime.Provider>
      </AppProviders>
    </MemoryRouter>
  );
  return { ...view, client, runtime };
}

const BARE = `/issues/${KEY}`;
const DASHBOARD = presetPath(KEY, "dashboard");
const CONVERSATION = presetPath(KEY, "conversation");
const DECISIONS = presetPath(KEY, "decisions");

function address(): string {
  return screen.getByTestId("where").textContent ?? "";
}

function entry(): string | undefined {
  return screen.getByTestId("where").dataset.entry;
}

function count(): Promise<HTMLElement> {
  return screen.findByRole("button", { name: /^Waiting on you \(/ });
}

async function pressCount(user: UserEvent, by: "pointer" | "Enter"): Promise<void> {
  const control = await count();
  if (by === "pointer") {
    await user.click(control);
    return;
  }
  await act(async () => control.focus());
  await user.keyboard("{Enter}");
}

function drawnItems(): string[] {
  return [...document.querySelectorAll('[data-testid^="dashboard-item-"]')].map(
    (item) => item.getAttribute("data-testid") ?? ""
  );
}

function itemId(key: string): string {
  return `dashboard-item-${key}`;
}

function focusedTestId(): string {
  return document.activeElement?.getAttribute("data-testid") ?? "";
}

async function focusOn(key: string, what: string): Promise<void> {
  await waitFor(() => expect(focusedTestId(), what).toBe(itemId(key)));
}

async function expectCounts(length: number, { list = true }: { list?: boolean } = {}) {
  await waitFor(() => {
    expect(screen.getByTestId("issue-whose-turn").textContent).toBe(`Waiting on you (${length})`);
    if (list) {
      expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe(String(length));
    }
  });
}

async function walk(
  user: UserEvent,
  keys: readonly string[],
  times: number,
  by: "pointer" | "Enter" = "pointer"
): Promise<void> {
  for (let press = 0; press < times; press += 1) {
    await pressCount(user, by);
    await focusOn(keys[press % keys.length] ?? "", `press ${press + 1} of the count`);
  }
}

function nextFive(): HTMLElement | null {
  return screen.queryByRole("button", {
    name: (name) => name.startsWith(DASHBOARD_WORDS.next_five),
  });
}

async function refresh(client: QueryClient, queryKey: readonly unknown[]): Promise<void> {
  await act(() => client.invalidateQueries({ queryKey }));
}

async function answered(client: QueryClient, store: Store, item: WaitingItem): Promise<void> {
  switch (item.kind) {
    case "question":
    case "approval":
      store.asks = store.asks.filter((ask) => ask.id !== item.id);
      return refresh(client, ["asks", KEY]);
    case "decision":
      store.decisions = {
        ...store.decisions,
        entries: (store.decisions.entries ?? []).filter(
          (decision) => (decisionBlockId(decision) ?? decision.node.id) !== item.id
        ),
      };
      return refresh(client, ["decisions", KEY]);
    case "thread":
      store.replies = {
        ...store.replies,
        rows: (store.replies.rows ?? []).filter((row) => row.thread_id !== item.id),
      };
      return refresh(client, myRepliesKey);
    case "stale":
      store.issue = {
        ...store.issue,
        artifacts: (store.issue.artifacts ?? []).map((artifact) =>
          artifact.id === item.id && artifact.approval !== undefined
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
      return refresh(client, ["issue", KEY]);
  }
}

test("any control of the row other than Dashboard drawn: the first press by the pointer pushes Dashboard's address, with the focus on the list's first item", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const view = drawPage(CONVERSATION, store);
  try {
    await expectCounts(keys.length, { list: false });
    const before = entry();
    await pressCount(user, "pointer");
    await waitFor(() => expect(address()).toBe(DASHBOARD));
    expect(entry(), "the press wrote no history entry").not.toBe(before);
    await focusOn(keys[0] ?? "", "the first press left the focus off the list's first item");
    expect(drawnItems(), "Dashboard did not draw the list's first five").toEqual(
      keys.slice(0, 5).map(itemId)
    );
    await expectCounts(keys.length);
    act(() => {
      navigateTo?.(-1);
    });
    expect(address()).toBe(CONVERSATION);
  } finally {
    view.unmount();
  }
});

test("any control of the row other than Dashboard drawn: Enter on the count does what the pointer does", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const view = drawPage(DECISIONS, store);
  try {
    await expectCounts(keys.length, { list: false });
    await pressCount(user, "Enter");
    await waitFor(() => expect(address()).toBe(DASHBOARD));
    await focusOn(keys[0] ?? "", "Enter on the count left the focus off the list's first item");
    await expectCounts(keys.length);
  } finally {
    view.unmount();
  }
});

test("the focus on item k of the five shown, k < 5: the next press puts it on item k + 1", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const view = drawPage(CONVERSATION, store);
  try {
    await expectCounts(keys.length, { list: false });
    await walk(user, keys, 5, "pointer");
    expect(drawnItems(), "a press within the five drew more").toHaveLength(5);
    await expectCounts(keys.length);
  } finally {
    view.unmount();
  }
});

test("the focus on the fifth item, more items left: the next press shows the next five and puts the focus on the sixth", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const view = drawPage(CONVERSATION, store);
  try {
    await expectCounts(keys.length, { list: false });
    await walk(user, keys, 5, "Enter");
    expect(nextFive(), "the list drew no control for the next five").not.toBeNull();
    await pressCount(user, "Enter");
    await focusOn(keys[5] ?? "", "the press past the fifth left the focus off the sixth item");
    expect(drawnItems(), "the next five were not shown").toEqual(keys.map(itemId));
    expect(nextFive(), "the control for the next five stayed with none left").toBeNull();
    await expectCounts(keys.length);
  } finally {
    view.unmount();
  }
});

test("the focus on the last item: the next press puts it on the first item and the list shows its first five again", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const view = drawPage(CONVERSATION, store);
  try {
    await expectCounts(keys.length, { list: false });
    await walk(user, keys, 6);
    await pressCount(user, "pointer");
    await focusOn(keys[0] ?? "", "the press after the last item did not come round to the first");
    expect(drawnItems(), "the list did not show its first five again").toEqual(
      keys.slice(0, 5).map(itemId)
    );
    expect(nextFive(), "the control for the next five did not come back").not.toBeNull();
    await walk(user, [...keys.slice(1), keys[0] ?? ""], 6);
  } finally {
    view.unmount();
  }
});

test("an item answered between presses: the next press goes to the next item still in the list, by the list at the press", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const items = itemsOf(store);
  const view = drawPage(CONVERSATION, store);
  try {
    await expectCounts(keys.length, { list: false });
    await walk(user, keys, 2);
    await answered(view.client, store, items[2] as WaitingItem);
    await expectCounts(keys.length - 1);
    await pressCount(user, "pointer");
    await focusOn(keys[3] ?? "", "the press after an answered item did not go to the next one");
    await answered(view.client, store, items[3] as WaitingItem);
    await expectCounts(keys.length - 2);
    await pressCount(user, "pointer");
    await focusOn(keys[4] ?? "", "the press after the answered focused item went back");
  } finally {
    view.unmount();
  }
});

test("Dashboard's list still loading: a press opens Dashboard, and the focus lands on the first item once the list holds it, once", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const asks = Promise.withResolvers<IssueAskRow[]>();
  const view = drawPage(CONVERSATION, store, () => {
    restoreReads.push(spyOn(api, "listIssueAsks").mockReturnValue(asks.promise));
  });
  try {
    const control = await count();
    await pressCount(user, "pointer");
    await waitFor(() => expect(address()).toBe(DASHBOARD));
    expect(drawnItems(), "Dashboard drew items before its reads answered").toEqual([]);
    expect(document.activeElement, "the press moved the focus before the list held an item").toBe(
      control
    );
    await act(async () => asks.resolve([...store.asks]));
    await focusOn(keys[0] ?? "", "the press did not land on the first item once the list held it");
    await expectCounts(keys.length);
    await act(async () => control.focus());
    await refresh(view.client, ["asks", KEY]);
    await expectCounts(keys.length);
    expect(document.activeElement, "the landed press took the focus again").toBe(control);
  } finally {
    view.unmount();
  }
});

test("a press whose list is still loading does not land after the address has left Dashboard", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const asks = Promise.withResolvers<IssueAskRow[]>();
  const view = drawPage(CONVERSATION, store, () => {
    restoreReads.push(spyOn(api, "listIssueAsks").mockReturnValue(asks.promise));
  });
  try {
    await pressCount(user, "pointer");
    await waitFor(() => expect(address()).toBe(DASHBOARD));
    act(() => {
      navigateTo?.(-1);
    });
    expect(address()).toBe(CONVERSATION);
    act(() => {
      navigateTo?.(1);
    });
    expect(address()).toBe(DASHBOARD);
    await act(async () => asks.resolve([...store.asks]));
    await waitFor(() => expect(drawnItems()).toEqual(keys.slice(0, 5).map(itemId)));
    expect(focusedTestId(), "a press the address left landed on return").not.toMatch(
      /^dashboard-item-/
    );
  } finally {
    view.unmount();
  }
});

test("a press whose list is still loading does not land after the reader's next act", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const asks = Promise.withResolvers<IssueAskRow[]>();
  const view = drawPage(CONVERSATION, store, () => {
    restoreReads.push(spyOn(api, "listIssueAsks").mockReturnValue(asks.promise));
  });
  try {
    await pressCount(user, "pointer");
    await waitFor(() => expect(address()).toBe(DASHBOARD));
    await user.keyboard("{Shift}");
    await act(async () => asks.resolve([...store.asks]));
    await waitFor(() => expect(drawnItems()).toEqual(keys.slice(0, 5).map(itemId)));
    expect(focusedTestId(), "the press landed after the reader's own key").not.toMatch(
      /^dashboard-item-/
    );
  } finally {
    view.unmount();
  }
});

test("Dashboard drawn, at its own address or the bare one: a press moves the focus and writes no history entry", async () => {
  for (const path of [BARE, DASHBOARD]) {
    const user = userEvent.setup();
    const store = six();
    const keys = keysOf(store);
    const view = drawPage(path, store);
    try {
      await expectCounts(keys.length);
      const before = entry();
      await walk(user, keys, 2);
      expect(address(), `a press at ${path} moved the address`).toBe(path);
      expect(entry(), `a press at ${path} wrote a history entry`).toBe(before);
    } finally {
      view.unmount();
    }
  }
});

test("nothing waits: the count reads none and is no button", async () => {
  const store = nothing();
  const view = drawPage(BARE, store);
  try {
    expect((await screen.findByTestId("dashboard-waiting-count")).textContent).toBe("0");
    expect(screen.queryByTestId("issue-whose-turn")).toBeNull();
    expect(screen.queryByRole("button", { name: /^Waiting on you/ })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the header's count is the length of Dashboard's list at every state", async () => {
  const user = userEvent.setup();
  const store = six();
  const keys = keysOf(store);
  const items = itemsOf(store);
  const view = drawPage(CONVERSATION, store);
  try {
    await expectCounts(keys.length, { list: false });
    await walk(user, keys, 6);
    await expectCounts(keys.length);
    await answered(view.client, store, items[0] as WaitingItem);
    await expectCounts(keys.length - 1);
    await answered(view.client, store, items[5] as WaitingItem);
    await expectCounts(keys.length - 2);
  } finally {
    view.unmount();
  }
});

test.each([
  ["new", "1"],
  ["today", null],
] as const)(
  "%s Dashboard shares one coverage request initially and after a document version removes a waiting decision's ties",
  async (page, treeHeader) => {
    const store = fixtures();
    const decision = store.decisions.entries?.find(
      (entry) => decisionHeading(entry) === "Draw five items at a time"
    );
    const question = store.asks.find(
      (ask) => ask.question === "What does the line say when nothing waits?"
    );
    if (decision === undefined || question === undefined) {
      throw new Error("the captured reads hold no covered decision and unrelated question");
    }
    const block = decisionBlockId(decision);
    if (block === undefined) throw new Error("the covered decision has no block id");
    store.decisions = { ...store.decisions, entries: [decision] };
    store.asks = [question];
    store.changes = [];
    store.replies = { ...store.replies, rows: [] };
    store.issue = {
      ...store.issue,
      artifacts: (store.issue.artifacts ?? []).map((artifact) => ({
        ...artifact,
        approval: undefined,
      })),
      open_asks: [],
    };
    const requests: (string | null)[] = [];
    const view = drawPage(
      page === "new" ? DASHBOARD : presetPath(KEY, "spec"),
      store,
      () => {
        restoreReads.push(
          spyOn(api, "getIssueCoverage").mockImplementation(readCoverage),
          spyOn(api, "getIssueSubscribers").mockResolvedValue([])
        );
        answerRequests(
          http.get("/api/v1/projects/:project/architecture-sources", () => Response.json([])),
          http.get("/api/v1/issues/:key/coverage", ({ request }) => {
            const trees = request.headers.get("Dispatch-Trees");
            requests.push(trees);
            return Response.json({
              ...store.coverage,
              requirements: (store.coverage.requirements ?? []).map((requirement) => {
                if (trees === "1") return requirement;
                const { text_tree: _tree, ...plain } = requirement;
                return plain;
              }),
            } satisfies IssueCoverage);
          })
        );
      },
      page === "new" ? (
        <Page viewRow />
      ) : (
        <>
          <IssuePage />
          <Where />
        </>
      )
    );
    try {
      if (page === "today") {
        await screen.findByRole("article", { name: "Document" });
        await waitFor(() => expect(view.runtime.connections).toHaveLength(1));
        act(() => view.runtime.sync());
        await waitFor(() =>
          expect(view.client.isFetching({ predicate: (query) => !isLiveQuery(query) })).toBe(0)
        );
        expect(requests).toEqual([treeHeader]);
        await userEvent.setup().click(screen.getByRole("tab", { name: "Dashboard" }));
      }
      const card = await screen.findByTestId(itemId(`decision-${block}`));
      expect(
        within(card).getByRole("heading", { name: "Draw five items at a time" })
      ).toBeVisible();
      const unrelated = await screen.findByTestId(itemId(`question-${question.id}`));
      expect(unrelated).toBeVisible();
      await waitFor(() => {
        expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("2");
        const met = screen.getByRole("meter", { name: DASHBOARD_WORDS.tiles.met });
        expect(met).toHaveAttribute("aria-valuenow", "0");
        expect(met).toHaveAttribute("aria-valuemax", "4");
        expect(view.client.isFetching({ predicate: (query) => !isLiveQuery(query) })).toBe(0);
      });
      expect(requests).toEqual([treeHeader]);

      const tied = new Set((decision.shaped ?? []).map((link) => link.to.ref));
      store.coverage = {
        ...store.coverage,
        requirements: (store.coverage.requirements ?? []).filter(
          (requirement) => !tied.has(requirement.ref)
        ),
      };
      expect(store.coverage.requirements?.length).toBeGreaterThan(0);
      const version: DispatchEvent = {
        actor: { id: READER, kind: "user" },
        artifact_id: store.issue.primary_artifact_id,
        created_at: "2026-11-25T23:00:00Z",
        id: 48,
        issue_key: KEY,
        notify: true,
        payload: {
          artifact_id: store.issue.primary_artifact_id,
          name: "spec.md",
          version: {
            authors: [{ id: READER, kind: "user" }],
            created_at: "2026-11-25T23:00:00Z",
            named: false,
            number: 3,
            summary: null,
          },
        },
        project: "ACME",
        seq: 48,
        type: "artifact.version",
      };
      act(() => {
        prependEventToLog(view.client, version);
        refreshQueries(view.client, eventRefreshTargets(version, READER));
      });
      await waitFor(() => {
        expect(screen.queryByTestId(itemId(`decision-${block}`))).toBeNull();
        expect(unrelated).toBeVisible();
        expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("1");
        const met = screen.getByRole("meter", { name: DASHBOARD_WORDS.tiles.met });
        expect(met).toHaveAttribute("aria-valuenow", "0");
        expect(met).toHaveAttribute("aria-valuemax", "2");
        expect(owedRefreshes(view.client)).toBe(0);
        expect(view.client.isFetching({ predicate: (query) => !isLiveQuery(query) })).toBe(0);
      });
      expect(requests).toEqual([treeHeader, treeHeader]);
    } finally {
      view.unmount();
    }
  }
);
