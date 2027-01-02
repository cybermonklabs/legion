import { afterEach, beforeAll, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import type {
  DispatchEvent,
  Issue,
  IssueSummary,
  StatusChangeAnswer,
  UserState,
} from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { onlineManager, type Query, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act, // biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the mouse and pointer presses that drive dnd-kit, the key inside one of those drags, and the clicks whose boolean return it reads
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";
import { testBoardMoveView } from "../../__tests__/board-move-view";
import {
  answerBoardReads,
  type BoardFixtureIssue,
  installBoardViewport,
  showColumnEnd,
} from "../../__tests__/board-reads";
import { stubFailedCopy } from "../../__tests__/clipboard";
import { jump, realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import {
  type IntersectionControl,
  installIntersectionObserver,
} from "../../__tests__/intersection-observer";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { pick, pickNamed } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { stubWindowScroll } from "../../__tests__/window-scroll";
import {
  type BoardCellAddress,
  type BoardFilters,
  type BoardPages,
  boardPageQuery,
  boardProjectKey,
} from "../../api/board-reads";
import { ApiError, api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { boardMoveMutationKey } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { backgroundRead, readingAs } from "../../api/read-purpose";
import { pressLive, pressOfWrite } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { appKeymap } from "../../hooks/keymap";
import { useDialog } from "../../hooks/useDialog";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { issueStatuses } from "../../lib/issue-status";
import { runningAgent } from "../credentials/agent-fixture";
import { issuePriority } from "../issue/issue-priority";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
} from "../issue/parent-status/status-change-fixtures";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { agentsQuery } from "../refs/agent-registry-data";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { staleBoardMessage, useBoardMoves } from "./board-moves";
import { IssueBoard } from "./IssueBoard";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let viewport: IntersectionControl;
beforeEach(() => {
  viewport = installBoardViewport();
});
afterEach(() => viewport.restore());

function CurrentRoute(): ReactNode {
  const location = useLocation();
  return <output data-testid="current-route">{location.pathname}</output>;
}

function Navigation({ into }: { into: { go?: NavigateFunction } }): null {
  into.go = useNavigate();
  return null;
}

function issue(overrides: Partial<BoardFixtureIssue> = {}): BoardFixtureIssue {
  return {
    advances: [],
    advances_revision: 0,
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    key: "CORE-1",
    labels: [],
    last_seq: 1,
    open_asks: 0,
    progress: { tasks: null, children: null },
    parent: null,
    blocked_by: [],
    needs: [],
    primary_artifact_id: "artifact-1",
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    rank: "U",
    priority: null,
    resolved_priority: overrides.priority ?? null,
    priority_from: null,
    status: "triage",
    title: "Plan the work",
    updated_at: "2026-09-13T00:00:00Z",
    closed_at: overrides.status === "done" ? "2026-09-13T00:00:00Z" : null,
    created_by: null,
    created_at: "2026-09-13T00:00:00Z",
    ...overrides,
  };
}

const issues: IssueSummary[] = [
  issue(),
  issue({ key: "CORE-2", last_seq: 3, rank: "k", status: "todo", title: "Ship the work" }),
  issue({ key: "CORE-3", rank: "p", status: "done", title: "Shipped" }),
];

function renderBoard(
  state: UserState = {},
  showEdges?: boolean,
  list: BoardFixtureIssue[] = issues,
  initialEntry = "/projects/CORE",
  lanes?: boolean,
  container?: HTMLElement,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const { list: listIssues, requests } = answerBoardReads(list, state);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue(state);
  const navigation: { go?: NavigateFunction } = {};
  const tree = (edges: boolean | undefined, board = true) => (
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          <Navigation into={navigation} />
          {board && <IssueBoard lanes={lanes} project="CORE" showEdges={edges} />}
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(showEdges), container === undefined ? undefined : { container });
  return {
    navigate(to: string) {
      act(() => {
        void navigation.go?.(to);
      });
    },
    leave() {
      view.rerender(tree(showEdges, false));
    },
    listIssues,
    requests,
    queryClient,
    setShowEdges(edges: boolean) {
      view.rerender(tree(edges));
    },
    cleanup() {
      view.unmount();
      listIssues.mockRestore();
      getMyState.mockRestore();
    },
  };
}

const eventTime = "2026-09-13T01:00:00Z";
const person = { kind: "user", id: "bob" } as const;

function eventOf(card: IssueSummary, id: number) {
  return {
    actor: person,
    created_at: eventTime,
    id,
    issue_key: card.key,
    notify: false,
    project: "CORE",
    seq: id,
  };
}

function issueChange(card: IssueSummary, id: number, field: string): DispatchEvent {
  const priority = issuePriority(card);
  return {
    ...eventOf(card, id),
    type: "issue.updated",
    payload: {
      ...card,
      project: "CORE",
      number: Number(card.key.split("-")[1]),
      priority: priority.own,
      resolved_priority: priority.level,
      claim: null,
      components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
      created_by: person,
      labels: [...(card.labels ?? [])],
      blocked_by: [...(card.blocked_by ?? [])],
      needs: [...(card.needs ?? [])],
      advances: card.advances === null ? null : [...card.advances],
      external_links: [],
      changed: [field],
    },
  };
}

function askChange(card: IssueSummary, opened: boolean): DispatchEvent {
  const ask = {
    id: "board-ask",
    issue_key: card.key,
    artifact_id: null,
    block_id: null,
    author: person,
    kind: "question",
    question: "Is this ready?",
    options: [{ label: "Yes" }],
    multiple: false,
    urgency: "med",
    anchor: null,
    opened_event_id: 2,
    created_at: eventTime,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    edited_at: null,
  } as const;
  const payload = { ...ask, options: [...ask.options] };
  if (opened) {
    return {
      ...eventOf(card, 2),
      type: "ask.opened",
      payload: { ...payload, state: "open", answer: null },
    };
  }
  return {
    ...eventOf(card, 3),
    type: "ask.answered",
    payload: {
      ...payload,
      state: "answered",
      answer: { user: "alice", selected: ["Yes"], text: "", at: eventTime },
    },
  };
}

const heldClaim = { actor: person, at: eventTime } as const;
const readState = { pinned: false, last_read_seq: 4, dismissed: [], seq: 3 };

interface MembershipCase {
  readonly name: string;
  readonly search: string;
  readonly before: Partial<IssueSummary>;
  readonly inside: Partial<IssueSummary>;
  readonly lanes?: boolean;
  readonly enters: (card: IssueSummary) => DispatchEvent;
  readonly leaves: (card: IssueSummary, state: UserState) => DispatchEvent;
}

const membership: readonly MembershipCase[] = [
  {
    name: "label",
    search: "?label=match",
    before: { labels: [] },
    inside: { labels: ["match"] },
    enters: (card) => issueChange(card, 2, "labels"),
    leaves: (card) => issueChange(card, 3, "labels"),
  },
  {
    name: "search title",
    search: "?q=Match",
    before: { title: "Other card" },
    inside: { title: "Match card" },
    enters: (card) => issueChange(card, 2, "title"),
    leaves: (card) => issueChange(card, 3, "title"),
  },
  {
    name: "open asks",
    search: "?needs-you=1",
    before: { open_asks: 0 },
    inside: { open_asks: 1 },
    enters: (card) => askChange(card, true),
    leaves: (card) => askChange(card, false),
  },
  {
    name: "unread",
    search: "?unread=1",
    before: { last_seq: 0 },
    inside: { last_seq: 4 },
    enters: (card) => ({
      ...eventOf(card, 2),
      type: "ask.opened",
      payload: (askChange(card, true) as Extract<DispatchEvent, { type: "ask.opened" }>).payload,
    }),
    leaves: (card, state) => {
      state[card.key] = readState;
      return {
        ...eventOf(card, 3),
        issue_key: null,
        type: "user_state.updated",
        payload: { login: "alice", state: readState, changed: ["last_read_seq"] },
      };
    },
  },
  {
    name: "takeable claim",
    search: "?unclaimed=1",
    before: { claim: heldClaim },
    inside: { claim: null },
    enters: (card) => ({
      ...eventOf(card, 2),
      type: "issue.released",
      payload: {
        key: card.key,
        status: card.status,
        claim: null,
        previous_claim: heldClaim,
        repo: null,
        resolved_repo: null,
        reason: "released",
      },
    }),
    leaves: (card) => ({
      ...eventOf(card, 3),
      type: "issue.claimed",
      payload: {
        key: card.key,
        status: card.status,
        claim: heldClaim,
        repo: null,
        resolved_repo: null,
        reason: "claimed",
      },
    }),
  },
  {
    name: "lane priority",
    search: "",
    before: { priority: 2, resolved_priority: 2 },
    inside: { priority: 0, resolved_priority: 0 },
    lanes: true,
    enters: (card) => issueChange(card, 2, "priority"),
    leaves: (card) => issueChange(card, 3, "priority"),
  },
];

for (const dimension of membership) {
  for (const offPage of [false, true]) {
    test(`Board membership: ${dimension.name} updates ${offPage ? "a card beyond the first page" : "a visible card"} and its count`, async () => {
      const key = "CORE-1";
      const common = {
        key,
        title: "Match card",
        status: "todo",
        rank: offPage ? "z" : "0",
      } as const;
      const fillers = Array.from({ length: 51 }, (_, index) =>
        issue({
          ...dimension.inside,
          status: "todo",
          key: `CORE-${index + 100}`,
          title: `Match filler ${index + 1}`,
        })
      );
      const target = issue({ ...common, ...dimension.before });
      const slot = offPage ? fillers.length : 0;
      const rows = offPage ? [...fillers, target] : [target, ...fillers];
      const state: UserState = {};
      const { cleanup, queryClient } = renderBoard(
        state,
        false,
        rows,
        `/projects/CORE${dimension.search}`,
        dimension.lanes
      );
      try {
        const board = await screen.findByRole("region", { name: "Project board" });
        const parent = dimension.lanes
          ? within(board).getByRole("region", { name: "P0 lane" })
          : board;
        const cell = within(parent).getByRole("region", { name: "Todo" });
        const shown = () => within(cell).queryByRole("article", { name: /^CORE-1 / });
        const count = () => within(cell).getByTestId("board-column-header");
        await waitFor(() => expect(count()).toHaveTextContent(/51$/));
        expect(within(cell).getAllByRole("article")).toHaveLength(50);
        expect(shown()).toBeNull();

        const inside = issue({ ...common, ...dimension.inside });
        rows[slot] = inside;
        await act(async () =>
          refreshQueries(queryClient, eventRefreshTargets(dimension.enters(inside), "alice"))
        );
        await waitFor(() => expect(count()).toHaveTextContent(/52$/));
        if (offPage) expect(shown()).toBeNull();
        else expect(shown()).toBeVisible();

        const outside =
          dimension.name === "unread" ? inside : issue({ ...common, ...dimension.before });
        rows[slot] = outside;
        await act(async () =>
          refreshQueries(
            queryClient,
            eventRefreshTargets(dimension.leaves(outside, state), "alice")
          )
        );
        await waitFor(() => expect(count()).toHaveTextContent(/51$/));
        expect(shown()).toBeNull();
        expect(within(cell).getAllByRole("article")).toHaveLength(50);
      } finally {
        cleanup();
      }
    });
  }
}

test("a live collapsed Done count keeps the Board visible after its last open match goes away", async () => {
  const rows = [
    issue({ key: "CORE-1", title: "Match open", status: "todo" }),
    issue({ key: "CORE-2", title: "Other done", status: "done" }),
  ];
  const { cleanup, queryClient, requests, setShowEdges } = renderBoard(
    {},
    true,
    rows,
    "/projects/CORE?q=Match"
  );
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    await waitFor(() =>
      expect(
        requests.some((params) => params.get("status") === "done" && params.get("limit") === "50")
      ).toBe(true)
    );
    expect(within(board).getByRole("article", { name: "CORE-1 Match open" })).toBeVisible();
    setShowEdges(false);
    const done = () => within(board).getByRole("region", { name: "Done (collapsed)" });
    await waitFor(() => expect(done()).toHaveTextContent(/^0Done$/));

    const enters = issue({ key: "CORE-2", title: "Match done", status: "done" });
    rows[1] = enters;
    await act(async () =>
      refreshQueries(queryClient, eventRefreshTargets(issueChange(enters, 2, "title"), "alice"))
    );
    await waitFor(() => expect(done()).toHaveTextContent(/^1Done$/));

    const leaves = issue({ key: "CORE-1", title: "Other open", status: "todo" });
    rows[0] = leaves;
    await act(async () =>
      refreshQueries(queryClient, eventRefreshTargets(issueChange(leaves, 3, "title"), "alice"))
    );
    await waitFor(() =>
      expect(within(board).queryByRole("article", { name: "CORE-1 Match open" })).toBeNull()
    );
    expect(done()).toBeVisible();
    expect(done()).toHaveTextContent(/^1Done$/);
    expect(within(board).queryByRole("region", { name: "No matching project issues" })).toBeNull();
  } finally {
    cleanup();
  }
});

test("an Unclaimed Board adds a card when its holder ends without an issue event", async () => {
  const holder = runningAgent({ session_id: "holding-session" });
  const registry = spyOn(api, "listAgents").mockResolvedValue([holder]);
  const free = issue({ key: "CORE-1", status: "todo", title: "Free card" });
  const held = issue({
    key: "CORE-2",
    status: "todo",
    title: "Held card",
    holder_state: "live",
    claim: { actor: { kind: "session", id: holder.session_id }, at: eventTime },
  });
  const rows = [free, held];
  const { cleanup, queryClient, requests } = renderBoard(
    {},
    false,
    rows,
    "/projects/CORE?unclaimed=1"
  );
  try {
    const todo = within(await screen.findByRole("region", { name: "Project board" })).getByRole(
      "region",
      { name: "Todo" }
    );
    expect(within(todo).getByRole("article", { name: "CORE-1 Free card" })).toBeVisible();
    expect(within(todo).queryByRole("article", { name: "CORE-2 Held card" })).toBeNull();
    await act(async () => {
      await queryClient.fetchQuery(agentsQuery());
    });
    expect(registry).toHaveBeenCalled();
    const before = requests.length;
    registry.mockResolvedValue([{ ...holder, title: "Renamed live session" }]);
    await act(async () => {
      await queryClient.fetchQuery({ ...agentsQuery(), staleTime: 0 });
    });
    expect(requests).toHaveLength(before);
    rows[1] = { ...held, holder_state: "gone" };
    registry.mockResolvedValue([]);
    await act(async () => {
      expect(await queryClient.fetchQuery({ ...agentsQuery(), staleTime: 0 })).toEqual([]);
    });
    expect(await within(todo).findByRole("article", { name: "CORE-2 Held card" })).toBeVisible();
    expect(within(todo).getByTestId("board-column-header")).toHaveTextContent(/2$/);
  } finally {
    cleanup();
    registry.mockRestore();
  }
});

test("the first healthy roster read refreshes an existing Unclaimed fallback", async () => {
  const roster = Promise.withResolvers<ReturnType<typeof runningAgent>[]>();
  const registry = spyOn(api, "listAgents").mockReturnValue(roster.promise);
  const free = issue({ key: "CORE-1", status: "todo", title: "Free card" });
  const held = issue({
    key: "CORE-2",
    status: "todo",
    title: "Formerly held card",
    holder_state: "gone",
    claim: { actor: { kind: "session", id: "departed" }, at: eventTime },
  });
  const rows = [free];
  const { cleanup, queryClient } = renderBoard({}, false, rows, "/projects/CORE?unclaimed=1");
  try {
    const todo = within(await screen.findByRole("region", { name: "Project board" })).getByRole(
      "region",
      { name: "Todo" }
    );
    const page = boardPageQuery("CORE", { claim: "takeable" }, { status: "todo" });
    await act(async () => {
      queryClient.setQueryData(
        page.queryKey,
        (old) =>
          old && {
            ...old,
            pages: old.pages.map((row) => ({ ...row, claimWarning: "unreachable" as const })),
          }
      );
    });
    expect(screen.getByTestId("unclaimed-unchecked")).toBeVisible();
    rows.push(held);
    await act(async () => {
      roster.resolve([]);
      await roster.promise;
    });
    expect(
      await within(todo).findByRole("article", { name: "CORE-2 Formerly held card" })
    ).toBeVisible();
    expect(screen.queryByTestId("unclaimed-unchecked")).toBeNull();
  } finally {
    cleanup();
    registry.mockRestore();
  }
});

function focusTitleLink(card: Element, key: string): HTMLElement {
  const link = card.querySelector<HTMLElement>("[data-issue-link]");
  if (link === null) throw new Error(`${key}'s card draws no title link`);
  act(() => link.focus());
  return link;
}

// If this test fails because it is brittle, delete it.
test("board collapses Icebox and Done into droppable rails by default", async () => {
  const { cleanup } = renderBoard();
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const headers = within(board).getAllByTestId("board-column-header");
    expect(headers).toHaveLength(issueStatuses.length - 2);
    expect(headers.every((header) => header.classList.contains("min-h-[52px]"))).toBe(true);
    const rails = within(board).getAllByTestId("board-column-rail");
    expect(rails).toHaveLength(2);
    const done = within(board).getByRole("region", { name: "Done (collapsed)" });
    expect(done).toHaveTextContent("Done");
    expect(done).toHaveTextContent("1");
    expect(within(done).queryByRole("article")).not.toBeInTheDocument();
    expect(within(board).getByRole("region", { name: "Icebox (collapsed)" })).toBeDefined();
  } finally {
    cleanup();
  }
});

test("opening the board does not read the entire project to draw a collapsed Done rail", async () => {
  const historical = Array.from({ length: 220 }, (_, index) =>
    issue({
      key: `CORE-${index + 10}`,
      status: "done",
      title: `Historical card ${index + 1}`,
    })
  );
  const whole = spyOn(api, "listIssues");
  const { cleanup, requests, setShowEdges } = renderBoard({}, false, [issue(), ...historical]);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    expect(within(board).getByRole("article", { name: "CORE-1 Plan the work" })).toBeVisible();
    expect(within(board).getByRole("region", { name: "Done (collapsed)" })).toHaveTextContent(
      "220"
    );
    expect(whole.mock.calls.filter(([params]) => params?.project === "CORE")).toEqual([]);
    expect(
      requests
        .filter((params) => params.get("status") === "done")
        .map((params) => params.get("limit"))
    ).toEqual(["1"]);
    expect(requests.every((params) => params.has("limit"))).toBe(true);
    setShowEdges(true);
    const done = await screen.findByRole("region", { name: "Done" });
    await waitFor(() => expect(within(done).getAllByRole("article")).toHaveLength(50));
  } finally {
    cleanup();
    whole.mockRestore();
  }
});

test("board shows all nine columns when the edges are expanded", async () => {
  const { cleanup } = renderBoard({}, true);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    expect(within(board).getAllByTestId("board-column-header")).toHaveLength(issueStatuses.length);
    expect(within(board).queryAllByTestId("board-column-rail")).toHaveLength(0);
    expect(
      within(within(board).getByRole("region", { name: "Done" })).getByRole("article", {
        name: "CORE-3 Shipped",
      })
    ).toBeDefined();
  } finally {
    cleanup();
  }
});

test("board cards show the unread dot when events are newer than the viewer's last read", async () => {
  const { cleanup } = renderBoard({
    "CORE-1": { dismissed: [], last_read_seq: 1, pinned: false, seq: 0 },
    "CORE-2": { dismissed: [], last_read_seq: 2, pinned: false, seq: 0 },
  });
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const unread = within(board).getByRole("article", { name: "CORE-2 Ship the work" });
    await waitFor(() => {
      expect(unread.querySelector('[title="Unread"]')).not.toBeNull();
    });
    const read = within(board).getByRole("article", { name: "CORE-1 Plan the work" });
    expect(read.querySelector('[title="Unread"]')).toBeNull();
  } finally {
    cleanup();
  }
});

test("a board card's opened labels stay open after the card moves to another column", async () => {
  const user = userEvent.setup();
  const labels = Array.from({ length: 12 }, (_, index) => `label-${index + 1}`);
  const { cleanup, queryClient } = renderBoard({}, undefined, [issue({ labels, status: "todo" })]);
  const groupOf = (column: string) => {
    const group = screen
      .getByRole("region", { name: column })
      .querySelector<HTMLElement>('[data-board-card="CORE-1"] [data-layout-group="labels"]');
    if (group === null) throw new Error(`no card's labels in ${column}`);
    return group;
  };
  try {
    await screen.findByRole("region", { name: "Project board" });
    await user.click(
      within(groupOf("Todo")).getByRole("button", { name: "+2, show all 12 labels" })
    );

    act(() => {
      const old = boardPageQuery("CORE", {}, { status: "todo" }).queryKey;
      const updated = boardPageQuery("CORE", {}, { status: "in_progress" }).queryKey;
      queryClient.setQueryData(old, {
        pages: [{ items: [], limit: 50, offset: 0, total: 0, next: null }],
        pageParams: [0],
      });
      queryClient.setQueryData(updated, {
        pages: [
          {
            items: [issue({ labels, status: "in_progress" })],
            limit: 50,
            offset: 0,
            total: 1,
            next: null,
          },
        ],
        pageParams: [0],
      });
    });

    await waitFor(() => expect(groupOf("In progress")).toBeTruthy());
    expect(
      labels.filter((label) => within(groupOf("In progress")).queryByText(label) !== null)
    ).toEqual(labels);
    expect(
      within(groupOf("In progress")).getByRole("button", { name: "Show fewer labels" })
    ).toBeTruthy();
  } finally {
    cleanup();
  }
});

test("board shows a shared empty state when the project has no issues", async () => {
  const { cleanup } = renderBoard({}, false, []);

  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    expect(
      await within(board).findByRole("region", { name: "Empty project board" })
    ).toHaveTextContent("No issues in this project.");
  } finally {
    cleanup();
  }
});

const patched: Issue = {
  advances: [],
  advances_revision: 0,
  closed_at: null,
  created_at: "2026-09-13T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 1,
  number: 1,
  parent: null,
  blocked_by: [],
  needs: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  priority: null,
  resolved_priority: null,
  priority_from: null,
  project: "CORE",
  rank: "U",
  route: null,
  repo: null,
  resolved_repo: null,
  status: "todo",
  title: "Plan the work",
  updated_at: "2026-09-13T00:00:00Z",
};

function renderMoves(
  queryClient: QueryClient,
  labels: readonly string[] = [],
  isVisible?: (candidate: IssueSummary) => boolean
) {
  return renderHook(
    () => useBoardMoves("CORE", testBoardMoveView(queryClient, "CORE", labels), isVisible),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      ),
    }
  );
}

test("a failed move rolls the board back, refetches it and tells the truth about a stale rank", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, issues);
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "RANK_INPUT", error: "rank neighbors are not ordered" })
  );
  const hook = renderMoves(queryClient);
  try {
    await act(() => hook.result.current.moveCard("CORE-1", "todo", 1));
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-1",
      {
        rank: { after: "CORE-2" },
        status: "todo",
      },
      keyedAttempt
    );
    expect(hook.result.current.error).toBe(staleBoardMessage);
    expect(queryClient.getQueryData<IssueSummary[]>(queryKey)).toEqual(issues);
    expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

test("any other failure shows the server's message and still refetches", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, issues);
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "not your project" })
  );
  const hook = renderMoves(queryClient);
  try {
    await act(() => hook.result.current.moveCard("CORE-1", "todo", 1));
    expect(hook.result.current.error).toBe("not your project");
    expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

test("two rapid moves on one board run one after the other, the second from the optimistic state", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, issues);
  const settle: Array<(issue: Issue) => void> = [];
  const patchIssue = answerIssuePatches().mockImplementation(
    () =>
      new Promise<Issue>((resolve) => {
        settle.push(resolve);
      })
  );
  const hook = renderMoves(queryClient);
  try {
    let first: Promise<void> = Promise.resolve();
    let second: Promise<void> = Promise.resolve();
    act(() => {
      first = hook.result.current.moveCard("CORE-1", "todo", 1);
      second = hook.result.current.moveCard("CORE-3", "todo", 0);
    });
    expect(
      (queryClient.getQueryData(queryKey) as IssueSummary[])
        .filter((item) => item.status === "todo")
        .map((item) => item.key)
    ).toEqual(["CORE-3", "CORE-2", "CORE-1"]);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue.mock.calls[0]).toEqual([
      "CORE-1",
      { rank: { after: "CORE-2" }, status: "todo" },
      keyedAttempt,
    ]);
    await act(async () => {
      settle[0]?.(patched);
      await first;
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(patchIssue.mock.calls[1]).toEqual([
      "CORE-3",
      { rank: { before: "CORE-2" }, status: "todo" },
      keyedAttempt,
    ]);
    await act(async () => {
      settle[1]?.({ ...patched, key: "CORE-3" });
      await second;
    });
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

const keyboardIssues: IssueSummary[] = [
  issue({ key: "CORE-1", rank: "a", status: "todo", title: "Alpha" }),
  issue({ key: "CORE-2", rank: "b", status: "todo", title: "Bravo" }),
  issue({ key: "CORE-3", rank: "c", status: "todo", title: "Charlie" }),
  issue({ key: "CORE-4", rank: "d", status: "in_progress", title: "Delta" }),
];

function patchInFlight() {
  return answerIssuePatches().mockImplementation(() => new Promise<Issue>(() => {}));
}

test("Shift+J moves the focused card down through moveCard, announces the new position and keeps focus on it; Shift+K at the top does nothing", async () => {
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
    const status = within(board).getByRole("status", { name: "Board announcements" });
    expect(status).toHaveClass("sr-only");
    act(() => alpha.focus());
    expect(alpha).toHaveFocus();

    await user.keyboard("{Shift>}K{/Shift}");
    expect(patchIssue).not.toHaveBeenCalled();
    expect(status.textContent).toBe("");

    await user.keyboard("{Shift>}J{/Shift}");
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-1",
      {
        rank: { after: "CORE-2", before: "CORE-3" },
      },
      keyedAttempt
    );
    expect(status.textContent).toBe("CORE-1 → Todo, position 2 of 3");
    const todo = within(board).getByRole("region", { name: "Todo" });
    await waitFor(() =>
      expect(
        within(todo)
          .getAllByRole("article")
          .map((node) => node.textContent)
      ).toEqual([
        expect.stringContaining("Bravo"),
        expect.stringContaining("Alpha"),
        expect.stringContaining("Charlie"),
      ])
    );
    expect(within(board).getByRole("article", { name: "CORE-1 Alpha" })).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("Shift+L moves the focused card to the top of the next status and focus follows the remounted card", async () => {
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const bravo = within(board).getByRole("article", { name: "CORE-2 Bravo" });
    act(() => bravo.focus());
    await user.keyboard("{Shift>}L{/Shift}");
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-2",
      {
        rank: { before: "CORE-4" },
        status: "in_progress",
      },
      keyedAttempt
    );
    expect(within(board).getByRole("status", { name: "Board announcements" }).textContent).toBe(
      "CORE-2 → In progress, position 1 of 2"
    );
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    await waitFor(() =>
      expect(
        within(inProgress)
          .getAllByRole("article")
          .map((node) => node.textContent)
      ).toEqual([expect.stringContaining("Bravo"), expect.stringContaining("Delta")])
    );
    expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("Shift+L moves before the first card of an offscreen column, not after the last project rank", async () => {
  const viewport = installIntersectionObserver((node) => {
    const status = node.getAttribute("data-board-column");
    return status === null ? undefined : { visible: status === "in_progress" ? 0 : 100 };
  });
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup, requests } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const card = within(board).getByRole("article", { name: "CORE-2 Bravo" });
    expect(
      requests
        .filter((params) => params.get("status") === "in_progress")
        .map((params) => params.get("limit"))
    ).toEqual(["50"]);
    act(() => card.focus());
    await user.keyboard("{Shift>}L{/Shift}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-2",
        { status: "in_progress", rank: { before: "CORE-4" } },
        keyedAttempt
      )
    );
  } finally {
    cleanup();
    patchIssue.mockRestore();
    viewport.restore();
  }
});

test("Shift+J uses the next page to move the last loaded card down one position", async () => {
  const rows = Array.from({ length: 52 }, (_, index) =>
    issue({
      key: `CORE-${index + 1}`,
      status: "todo",
      rank: String(index).padStart(4, "0"),
      title: `Row ${index + 1}`,
    })
  );
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup, requests } = renderBoard({}, undefined, rows);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const card = within(board).getByRole("article", { name: "CORE-50 Row 50" });
    expect(within(board).queryByRole("article", { name: "CORE-51 Row 51" })).toBeNull();
    act(() => card.focus());
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-50",
        { rank: { after: "CORE-51", before: "CORE-52" } },
        keyedAttempt
      )
    );
    expect(
      requests.some((params) => params.get("status") === "todo" && params.get("offset") === "50")
    ).toBe(true);
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("Shift+K cancels the Shift+J that waits for the next page", async () => {
  const user = userEvent.setup();
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...patched, key: "CORE-50" });
  const column = pagedTodoColumn();
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const todo = within(board).getByRole("region", { name: "Todo" });
    const card = await within(todo).findByRole("article", { name: "CORE-50 Row 50" });
    act(() => card.focus());
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(column.nextReads()).toBe(1));
    await user.keyboard("{Shift>}K{/Shift}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await act(async () => column.nextPage.resolve());
    await within(todo).findByRole("article", { name: "CORE-52 Row 52" });
    await afterFrameAndTasks();
    expect(patchIssue.mock.calls).toEqual([
      ["CORE-50", { rank: { after: "CORE-48", before: "CORE-49" } }, keyedAttempt],
    ]);
  } finally {
    column.end();
    patchIssue.mockRestore();
  }
});

function pagedTodoColumn(container?: HTMLElement) {
  const rows = Array.from({ length: 52 }, (_, index) =>
    issue({
      key: `CORE-${index + 1}`,
      status: "todo",
      rank: String(index).padStart(4, "0"),
      title: `Row ${index + 1}`,
    })
  );
  const nextPage = Promise.withResolvers<void>();
  let nextReads = 0;
  let refresh: ReturnType<typeof Promise.withResolvers<void>> | undefined;
  let refreshReads = 0;
  const board = renderBoard({}, undefined, rows, undefined, undefined, container);
  answerRequests(
    http.get("/api/v2/projects/:key/issues", async ({ request }) => {
      const params = new URL(request.url).searchParams;
      if (params.get("status") !== "todo") return;
      if (params.get("offset") === "50") {
        nextReads += 1;
        await nextPage.promise;
        return Response.json({ items: rows.slice(50), total: rows.length, limit: 50, offset: 50 });
      }
      if (refresh === undefined) return;
      refreshReads += 1;
      await refresh.promise;
    })
  );
  return {
    ...board,
    rows,
    nextPage,
    nextReads: () => nextReads,
    refreshReads: () => refreshReads,
    holdRefresh() {
      refresh = Promise.withResolvers<void>();
      return refresh;
    },
    end() {
      nextPage.resolve();
      refresh?.resolve();
      board.cleanup();
    },
  };
}

async function loadMoreAfterLastCard(user: UserEvent) {
  const board = await screen.findByRole("region", { name: "Project board" });
  const todo = within(board).getByRole("region", { name: "Todo" });
  const more = await within(todo).findByRole("button", { name: "Load more Todo cards" });
  const last = within(todo).getAllByRole("article").at(-1);
  if (last === undefined) throw new Error("the column drew no card");
  act(() => within(last).getAllByRole("link")[0]?.focus());
  await user.tab();
  expect(within(last).getByRole("button", { name: /^Priority of CORE-50\b/ })).toHaveFocus();
  return { more, todo };
}

function expectFocusOnACardOf(todo: HTMLElement) {
  const focused = document.activeElement;
  expect(
    within(todo)
      .getAllByRole("article")
      .some((card) => focused !== card && card.contains(focused)),
    `the focus Load more had goes to a card's control in its column, not ${focused?.tagName}`
  ).toBe(true);
}

test("Load more pressed from the keyboard keeps the focus, says it is busy and sends no second read while the next page is read", async () => {
  const user = userEvent.setup();
  const column = pagedTodoColumn();
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const todo = within(board).getByRole("region", { name: "Todo" });
    const more = await within(todo).findByRole("button", { name: "Load more Todo cards" });
    await pressHeld(user, more, { name: "Load more", sent: column.nextReads });
    expect(more).toHaveAccessibleName("Loading more Todo cards…");
    expect(more.hasAttribute("data-acts-at-once")).toBe(false);
  } finally {
    column.end();
  }
});

test("Load more is held while its read waits for the network, and hands the focus on once the last page is in", async () => {
  await inMainWithPagedColumn(async (column, user) => {
    const { more, todo } = await loadMoreAfterLastCard(user);
    try {
      act(() => onlineManager.setOnline(false));
      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(more).toHaveAttribute("aria-disabled", "true");
      expect(document.activeElement).toBe(more);
      await user.keyboard("{Enter}");

      column.nextPage.resolve();
      await act(async () => onlineManager.setOnline(true));
      await waitFor(() => expect(within(todo).getAllByRole("article")).toHaveLength(52));
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      expect(column.nextReads()).toBe(1);
      expect(more.isConnected).toBe(false);
      expectFocusOnACardOf(todo);
    } finally {
      act(() => onlineManager.setOnline(true));
    }
  });
});

async function inMainWithPagedColumn(
  run: (column: ReturnType<typeof pagedTodoColumn>, user: UserEvent) => Promise<void>
) {
  const user = userEvent.setup();
  const main = document.body.appendChild(document.createElement("main"));
  const column = pagedTodoColumn(main);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await run(column, user);
  } finally {
    stopFixup();
    column.end();
    main.remove();
  }
}

function loadMoreThenLastPageLands(start: "read before the Tab" | "read after the Tab" | "Enter") {
  return inMainWithPagedColumn(async (column, user) => {
    const { more, todo } = await loadMoreAfterLastCard(user);
    if (start === "read before the Tab") {
      showColumnEnd(todo);
      await waitFor(() => expect(column.nextReads()).toBe(1));
      expect(more).toHaveAccessibleName("Loading more Todo cards…");
      await user.tab();
    } else {
      await user.tab();
      expect(more).toHaveFocus();
      if (start === "Enter") await user.keyboard("{Enter}");
      else showColumnEnd(todo);
      await waitFor(() => expect(column.nextReads()).toBe(1));
    }
    expect(more).toHaveFocus();
    expect(more).toHaveAccessibleName("Loading more Todo cards…");
    await act(async () => column.nextPage.resolve());
    await waitFor(() => expect(within(todo).getAllByRole("article")).toHaveLength(52));
    await afterFrameAndTasks();
    expect(within(todo).queryByRole("button", { name: /Load(?:ing)? more Todo cards/ })).toBeNull();
    expectFocusOnACardOf(todo);
  });
}

test("Load more reached from the keyboard hands the focus on once its last page lands", () =>
  loadMoreThenLastPageLands("read before the Tab"));

test("guard: Load more that holds the focus when its read starts hands the focus on once its last page lands", () =>
  loadMoreThenLastPageLands("read after the Tab"));

test("Load more pressed with Enter hands the focus on once its last page lands", () =>
  loadMoreThenLastPageLands("Enter"));

test("guard: returning to held Load more by keyboard does not revive its last-page hand-off", () =>
  inMainWithPagedColumn(async (column, user) => {
    const { more, todo } = await loadMoreAfterLastCard(user);
    showColumnEnd(todo);
    await waitFor(() => expect(column.nextReads()).toBe(1));
    await user.tab();
    expect(more).toHaveFocus();
    expect(more).toHaveAttribute("aria-disabled", "true");

    await user.tab({ shift: true });
    expect(within(todo).getByRole("button", { name: /^Priority of CORE-50\b/ })).toHaveFocus();
    const flushFrames = holdFrames();
    try {
      await user.tab();
      expect(more).toHaveFocus();
      expect(column.nextReads()).toBe(1);

      await act(async () => column.nextPage.resolve());
      await waitFor(() => expect(within(todo).getAllByRole("article")).toHaveLength(52));
    } finally {
      await flushFrames();
    }
    await afterFrameAndTasks();
    expect(more).not.toBeInTheDocument();
    expect(document.activeElement).toBe(document.body);
  }));

test("Load more held by a refresh of its column says the column is refreshing, reads no next page and keeps the focus; it says it loads more only while the next page is read", async () => {
  const user = userEvent.setup();
  const column = pagedTodoColumn();
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const { more } = await loadMoreAfterLastCard(user);
    await user.tab();
    expect(more).toHaveFocus();
    const refresh = column.holdRefresh();
    await act(async () => {
      refreshQueries(
        column.queryClient,
        eventRefreshTargets(issueChange(column.rows[0] as IssueSummary, 2, "title"), "alice")
      );
    });
    await waitFor(() => expect(column.refreshReads()).toBe(1));
    expect(more).toHaveAttribute("aria-disabled", "true");
    expect(more, "a refresh of the column reads no next page").toHaveAccessibleName(
      "Refreshing Todo cards…"
    );
    await user.keyboard("{Enter}");
    expect(column.nextReads()).toBe(0);
    expect(more).toHaveFocus();
    await act(async () => refresh.resolve());
    await waitFor(() => expect(more).toHaveAccessibleName("Load more Todo cards"));
    expect(more).not.toHaveAttribute("aria-disabled");
    expect(more).toHaveFocus();
    expect(column.nextReads()).toBe(0);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(column.nextReads()).toBe(1));
    expect(more).toHaveAccessibleName("Loading more Todo cards…");
    expect(more).toHaveFocus();
  } finally {
    stopFixup();
    column.end();
  }
});

test.each([
  {
    away: "a filter change takes its column's next-page read away",
    leave: (column: ReturnType<typeof pagedTodoColumn>) => column.navigate("/projects/CORE?q=Row"),
  },
  {
    away: "the reader leaves the Board",
    leave: (column: ReturnType<typeof pagedTodoColumn>) => column.leave(),
  },
])(
  "Load more's press ends when $away, and the read that lands later holds no press",
  ({ away, leave }) =>
    inMainWithPagedColumn(async (column, user) => {
      const { more } = await loadMoreAfterLastCard(user);
      await user.tab();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(column.nextReads()).toBe(1));
      const press = pressOfWrite();
      expect(pressLive(press), "Load more's press is live while its next page is read").toBe(true);
      expect(more).toHaveFocus();
      leave(column);
      await afterFrameAndTasks();
      expect(pressLive(press), `the press ends when ${away}`).toBe(false);
      await act(async () => column.nextPage.resolve());
      await afterFrameAndTasks();
      expect(pressLive(press)).toBe(false);
    })
);

test("a refused Shift+L puts the card back in its column with the focus on it", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(() => refused.promise);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const todo = within(board).getByRole("region", { name: "Todo" });
    act(() => within(todo).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const target = within(board).getByRole("region", { name: "In progress" });
    await waitFor(() => expect(articleLabels(target)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"]));
    expect(document.activeElement).toBe(
      within(target).getByRole("article", { name: "CORE-2 Bravo" })
    );
    await act(async () => {
      refused.reject(new ApiError(403, { code: "FORBIDDEN", error: "Move refused" }));
    });
    await waitFor(() =>
      expect(articleLabels(todo)).toEqual(["CORE-1 Alpha", "CORE-2 Bravo", "CORE-3 Charlie"])
    );
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(
      within(todo).getByRole("article", { name: "CORE-2 Bravo" })
    );
  } finally {
    stopFixup();
    cleanup();
    patch.mockRestore();
  }
});

test("a keyboard move the server refuses puts the card back, and the focus that followed it with it", async () => {
  const user = userEvent.setup();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    act(() => within(board).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    await waitFor(() =>
      expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
    );
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
    });
    const todo = within(board).getByRole("region", { name: "Todo" });
    await waitFor(() =>
      expect(within(todo).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
    );
    expect(within(board).getByRole("alert").textContent).toBe("not your project");
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a refused keyboard move leaves alone a focus the reader moved off its card", async () => {
  const user = userEvent.setup();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    act(() => within(board).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    await waitFor(() =>
      expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
    );
    const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
    act(() => alpha.focus());
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
    });
    const todo = within(board).getByRole("region", { name: "Todo" });
    await waitFor(() =>
      expect(within(todo).getByRole("article", { name: "CORE-2 Bravo" })).toBeTruthy()
    );
    await afterFrameAndTasks();
    expect(alpha).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a keyboard move into a collapsed rail that the server refuses gives the focus back to the card", async () => {
  const user = userEvent.setup();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
  const { cleanup } = renderBoard({}, undefined, [
    issue({ key: "CORE-1", rank: "a", status: "backlog", title: "Alpha" }),
    issue({ key: "CORE-2", rank: "b", status: "backlog", title: "Bravo" }),
  ]);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    act(() => within(board).getByRole("article", { name: "CORE-1 Alpha" }).focus());
    await user.keyboard("{Shift>}H{/Shift}");
    const rail = within(board).getByRole("region", { name: "Icebox (collapsed)" });
    await waitFor(() => expect(rail).toHaveFocus());
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
    });
    const backlog = within(board).getByRole("region", { name: "Backlog" });
    await waitFor(() =>
      expect(within(backlog).getByRole("article", { name: "CORE-1 Alpha" })).toHaveFocus()
    );
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a keyboard move refused under the rule keeps its focus through the question, the choice and the read that follows", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(async () => fixtureAnswer("changed"));
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(
      new ApiError(409, {
        code: "PARENT_STATUS_CONFLICT",
        error: "A closed issue has no open issue below it.",
        issues: [
          { key: "CORE-5", relation: "descendant", status: "backlog", title: "Open grandchild" },
        ],
      })
    )
    .mockResolvedValue({ ...patched, key: "CORE-2", status: "done" });
  const { cleanup, listIssues } = renderBoard({}, true, parentIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const retro = within(board).getByRole("region", { name: "Retro" });
    act(() => within(retro).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    await waitFor(() =>
      expect(
        within(retro).getByRole("article", { hidden: true, name: "CORE-2 Bravo" })
      ).toBeTruthy()
    );
    const question = await screen.findByRole("dialog", { name: "Move CORE-2 to Done?" });
    expect(
      within(question).getByRole("list", { name: "Issues that stop this change" })
    ).toHaveTextContent("CORE-5 Open grandchild (below CORE-2, Backlog)");
    expect(within(question).queryByRole("button", { name: "Unlink them" })).not.toBeInTheDocument();
    listIssues.mockImplementation(async () =>
      parentIssues.map((entry) =>
        entry.key === "CORE-2" ? { ...entry, status: "done" as const } : entry
      )
    );
    const moveThem = within(question).getByRole("button", { name: /Move them with it/ });
    await waitFor(() => expect(moveThem).not.toHaveAttribute("aria-disabled"));
    await user.click(moveThem);
    const done = within(board).getByRole("region", { name: "Done" });
    await waitFor(() =>
      expect(within(done).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
    );
    await afterFrameAndTasks();
    expect(within(done).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("a landed keyboard move's claim ends with it, so a later draw of someone else's leaves a body focus alone", async () => {
  const user = userEvent.setup();
  const patchIssue = answerIssuePatches();
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    listIssues.mockImplementation(async () =>
      keyboardIssues.map((entry) =>
        entry.key === "CORE-2" ? { ...entry, status: "in_progress" as const, rank: "Z" } : entry
      )
    );
    act(() => within(board).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    const landed = await waitFor(() => {
      const card = within(inProgress).getByRole("article", { name: "CORE-2 Bravo" });
      expect(card).toHaveFocus();
      return card;
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await act(async () => {
      await afterFrameAndTasks();
    });
    act(() => landed.blur());
    expect(document.body).toHaveFocus();
    listIssues.mockImplementation(async () => keyboardIssues);
    await act(async () => {
      await queryClient.invalidateQueries();
      await afterFrameAndTasks();
    });
    const todo = within(board).getByRole("region", { name: "Todo" });
    await waitFor(() =>
      expect(within(todo).getByRole("article", { name: "CORE-2 Bravo" })).toBeTruthy()
    );
    await afterFrameAndTasks();
    expect(document.body).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

for (const paused of [false, true]) {
  test(`${paused ? "" : "guard: "}a keyboard move the reader stopped, drawn made by the read after it, keeps the focus on its card${paused ? ", also where a lost network paused that read" : ""}`, async () => {
    jest.useFakeTimers();
    const down = new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed to fetch"));
    const patchIssue = answerIssuePatches().mockRejectedValue(down);
    const list = [...keyboardIssues];
    const { cleanup, queryClient } = renderBoard({}, undefined, list);
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const user = userOnFakeClock();
      await tick(100);
      const board = screen.getByRole("region", { name: "Project board" });
      act(() => within(board).getByRole("article", { name: "CORE-2 Bravo" }).focus());
      await user.keyboard("{Shift>}L{/Shift}");
      expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");
      list[1] = { ...keyboardIssues[1], status: "in_progress" } as IssueSummary;
      if (paused) act(() => onlineManager.setOnline(false));
      await stopTheLateWrite(queryClient);
      await tick(1_000);
      if (paused) {
        expect(boardFocus()).toBe("CORE-2 Bravo in todo");
        await act(async () => onlineManager.setOnline(true));
        await tick(1_000);
      }
      expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");
    } finally {
      onlineManager.setOnline(true);
      realClock();
      stopFixup();
      cleanup();
      patchIssue.mockRestore();
    }
  });
}

function holdColumns(
  { listIssues, requests }: Pick<ReturnType<typeof renderBoard>, "listIssues" | "requests">,
  list: readonly IssueSummary[],
  statuses: readonly string[]
): (status: string) => void {
  const held = new Map(statuses.map((status) => [status, Promise.withResolvers<void>()]));
  listIssues.mockImplementation(async () => {
    await held.get(requests.at(-1)?.get("status") ?? "")?.promise;
    return [...list];
  });
  return (status) => held.get(status)?.resolve();
}

const bravoIn = (status: string): IssueSummary[] =>
  keyboardIssues.map((row) => (row.key === "CORE-2" ? { ...row, status } : row) as IssueSummary);

async function letTheLateWriteExpire(): Promise<void> {
  await jump(IDEMPOTENCY_KEY_TTL_MS);
  await tick(1_000);
}

for (const [ending, end, lanes, paused] of [
  ["the reader stopped", stopTheLateWrite, false, false],
  ["the reader stopped", stopTheLateWrite, false, true],
  ["the reader stopped", stopTheLateWrite, true, false],
  ["Dispatch never answered", letTheLateWriteExpire, false, false],
] as const) {
  test(`a keyboard move ${ending}${lanes ? " in a lane" : ""}, whose reads got no answer${paused ? " once a lost network was back" : ""}, keeps the focus on its card once the next answers draw it made, and not once another person moves it later`, async () => {
    jest.useFakeTimers();
    const down = new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed to fetch"));
    const patchIssue = answerIssuePatches().mockRejectedValue(down);
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const board = renderBoard({}, undefined, keyboardIssues, undefined, lanes, undefined, client);
    const stopFixup = emulateChromiumFocusFixup();
    const bravo = () => screen.getByRole("article", { name: "CORE-2 Bravo" });
    const readAgain = async (list: IssueSummary[], first: string, then: string) => {
      const answer = holdColumns(board, list, [first, then]);
      await act(async () => {
        void client.invalidateQueries({ queryKey: boardProjectKey("CORE") });
      });
      await tick(1_000);
      answer(first);
      await tick(1_000);
      const between = boardFocus();
      answer(then);
      await tick(1_000);
      return between;
    };
    try {
      const user = userOnFakeClock();
      await tick(100);
      act(() => bravo().focus());
      await user.keyboard("{Shift>}L{/Shift}");
      expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");
      board.listIssues.mockRejectedValue(noAnswer());
      if (paused) act(() => onlineManager.setOnline(false));
      await end(client);
      await tick(1_000);
      if (paused) {
        await act(async () => onlineManager.setOnline(true));
        await tick(1_000);
      }
      expect(client.isFetching()).toBe(0);
      expect(boardFocus()).toBe("CORE-2 Bravo in todo");

      const between = await readAgain(bravoIn("in_progress"), "todo", "in_progress");
      expect(between).toBe("In progress in in_progress");
      expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");

      await readAgain(bravoIn("todo"), "in_progress", "todo");
      expect(bravo().closest("[data-board-column='todo']")).not.toBeNull();
      expect(boardFocus()).toBe("the body");
    } finally {
      onlineManager.setOnline(true);
      realClock();
      stopFixup();
      board.cleanup();
      patchIssue.mockRestore();
    }
  });
}

for (const [made, status] of [
  ["the first was made", "in_progress"],
  ["neither was made", "todo"],
] as const) {
  test(`two keyboard moves the reader stopped, whose reads got no answer, keep the focus on their card once the column it started in is the last to answer that ${made}`, async () => {
    jest.useFakeTimers();
    const down = new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed to fetch"));
    const patchIssue = answerIssuePatches().mockRejectedValue(down);
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const board = renderBoard({}, undefined, keyboardIssues, undefined, false, undefined, client);
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const user = userOnFakeClock();
      await tick(100);
      act(() => screen.getByRole("article", { name: "CORE-2 Bravo" }).focus());
      await user.keyboard("{Shift>}LL{/Shift}");
      expect(boardFocus()).toBe("CORE-2 Bravo in testing");
      board.listIssues.mockRejectedValue(noAnswer());
      await stopTheLateWrite(client);
      await stopTheLateWrite(client);
      await tick(1_000);
      expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");

      const columns = ["in_progress", "testing", "todo"];
      const answer = holdColumns(board, bravoIn(status), columns);
      await act(async () => {
        void client.invalidateQueries({ queryKey: boardProjectKey("CORE") });
      });
      await tick(1_000);
      for (const column of columns) {
        answer(column);
        await tick(1_000);
      }
      expect(client.isFetching()).toBe(0);
      expect(boardFocus()).toBe(`CORE-2 Bravo in ${status}`);
    } finally {
      realClock();
      stopFixup();
      board.cleanup();
      patchIssue.mockRestore();
    }
  });
}

const twelveLabels = Array.from({ length: 12 }, (_, index) => `label-${index + 1}`);

type CardPart =
  | "its labels button"
  | "its link"
  | "its Priority button"
  | "the card"
  | "the link beside its priority"
  | "the link to its holder";

function partOfCard(card: HTMLElement, part: CardPart): HTMLElement {
  const { getByRole, getByTestId } = within(card);
  switch (part) {
    case "its labels button":
      return getByRole("button", { name: /labels$/ });
    case "its link":
      return getByRole("link", { name: /^CORE-/ });
    case "its Priority button":
      return getByRole("button", { name: /^Priority of CORE-/ });
    case "the card":
      return card;
    case "the link beside its priority":
      return getByRole("link", { name: "ACME-1" });
    case "the link to its holder":
      return within(getByTestId("issue-claim")).getByRole("link");
  }
}

const bravo = () => screen.getByRole("article", { name: "CORE-2 Bravo" });

const withEveryPart = (row: IssueSummary): IssueSummary =>
  row.key === "CORE-2"
    ? {
        ...row,
        ...inheritedP0,
        claim: { actor: { kind: "session", id: "sess-1" }, at: eventTime },
        labels: twelveLabels,
      }
    : row;

async function moveBravoWithReadsOut(ending: "landed" | "was stopped") {
  jest.useFakeTimers();
  const agents = spyOn(api, "listAgents").mockResolvedValue([runningAgent()]);
  const down = new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed to fetch"));
  const patchIssue = answerIssuePatches();
  if (ending === "landed") patchIssue.mockResolvedValue({ ...patched, key: "CORE-2" });
  else patchIssue.mockRejectedValue(down);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const rows = keyboardIssues.map(withEveryPart);
  const board = renderBoard({}, undefined, rows, undefined, false, undefined, client);
  const stopFixup = emulateChromiumFocusFixup();
  const user = userOnFakeClock();
  await tick(100);
  act(() => bravo().focus());
  board.listIssues.mockRejectedValue(noAnswer());
  await user.keyboard("{Shift>}L{/Shift}");
  if (ending === "was stopped") await stopTheLateWrite(client);
  await tick(1_000);
  const [shown, drawn] =
    ending === "landed" ? (["in_progress", "todo"] as const) : (["todo", "in_progress"] as const);
  expect(boardFocus()).toBe(`CORE-2 Bravo in ${shown}`);
  const list = bravoIn(drawn).map(withEveryPart);
  const answer = holdColumns(board, list, [shown, drawn]);
  await act(async () => {
    void client.invalidateQueries({ queryKey: boardProjectKey("CORE") });
  });
  await tick(1_000);
  return {
    async otherColumnIsRedrawn() {
      list.push(issue({ key: "CORE-5", rank: "e", status: "testing", title: "Echo" }));
      await act(async () => {
        const { queryKey } = boardPageQuery("CORE", {}, { status: "testing" });
        void client.invalidateQueries({ queryKey });
      });
      await tick(1_000);
      expect(screen.getByRole("article", { name: "CORE-5 Echo" })).toBeInTheDocument();
    },
    async cardIsAway() {
      answer(shown);
      await tick(1_000);
      expect(screen.queryByRole("article", { name: "CORE-2 Bravo" })).toBeNull();
    },
    async cardIsDrawn() {
      answer(drawn);
      await tick(1_000);
      expect(bravo().closest(`[data-board-column='${drawn}']`)).not.toBeNull();
    },
    cleanup() {
      realClock();
      stopFixup();
      board.cleanup();
      patchIssue.mockRestore();
      agents.mockRestore();
    },
    user,
  };
}

async function moveBravoStillOut() {
  const user = userEvent.setup();
  const agents = spyOn(api, "listAgents").mockResolvedValue([runningAgent()]);
  const refused = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refused.promise);
  const board = renderBoard({}, undefined, keyboardIssues.map(withEveryPart));
  const card = await screen.findByRole("article", { name: "CORE-2 Bravo" });
  act(() => card.focus());
  await user.keyboard("{Shift>}L{/Shift}");
  await waitFor(() => expect(boardFocus()).toBe("CORE-2 Bravo in in_progress"));
  return {
    async isRefused() {
      await act(async () => refused.reject(refusal()));
      await afterFrameAndTasks();
      expect(bravo().closest("[data-board-column='todo']")).not.toBeNull();
    },
    cleanup() {
      board.cleanup();
      patchIssue.mockRestore();
      agents.mockRestore();
    },
    user,
  };
}

for (const [way, leave] of [
  ["leaves the card with Escape", (user) => user.keyboard("{Escape}")],
  ["clicks on the page", (user) => user.click(document.body)],
] as const satisfies readonly (readonly [string, (user: UserEvent) => Promise<void>])[]) {
  for (const ending of ["landed", "was stopped"] as const) {
    test(`a reader who ${way} while the reads of a keyboard move that ${ending} are out keeps the focus on the page's body once they draw the card in another column`, async () => {
      const board = await moveBravoWithReadsOut(ending);
      try {
        await leave(board.user);
        expect(boardFocus()).toBe("the body");
        await board.cardIsAway();
        expect(boardFocus()).toBe("the body");
        await board.cardIsDrawn();
        expect(boardFocus()).toBe("the body");
      } finally {
        board.cleanup();
      }
    });
  }

  test(`guard: a reader who ${way} while a keyboard move is out keeps the focus on the page's body once Dispatch refuses the move`, async () => {
    const board = await moveBravoStillOut();
    try {
      await leave(board.user);
      await board.isRefused();
      expect(boardFocus()).toBe("the body");
    } finally {
      board.cleanup();
    }
  });

  test(`guard: a reader who ${way} while Shift+J waits for the column's next page moves no card`, async () => {
    const user = userEvent.setup();
    const patchIssue = patchInFlight();
    const column = pagedTodoColumn();
    try {
      const last = await screen.findByRole("article", { name: "CORE-50 Row 50" });
      act(() => last.focus());
      await user.keyboard("{Shift>}J{/Shift}");
      await waitFor(() => expect(column.nextReads()).toBe(1));
      await leave(user);
      await act(async () => column.nextPage.resolve());
      await screen.findByRole("article", { name: "CORE-52 Row 52" });
      await afterFrameAndTasks();
      expect(patchIssue).not.toHaveBeenCalled();
      expect(boardFocus()).toBe("the body");
    } finally {
      column.end();
      patchIssue.mockRestore();
    }
  });
}

test("a reader who has opened the labels of a card they moved and clicks on the page keeps the focus on the page's body once the move's reads draw the card in another column", async () => {
  const board = await moveBravoWithReadsOut("was stopped");
  try {
    await board.user.click(partOfCard(bravo(), "its labels button"));
    await board.user.click(document.body);
    expect(screen.getByRole("button", { name: "Show fewer labels" })).toBeInTheDocument();
    await board.cardIsAway();
    await board.cardIsDrawn();
    expect(boardFocus()).toBe("the body");
  } finally {
    board.cleanup();
  }
});

for (const [way, acts, control] of [
  ["stays on the card", async () => undefined, "the card"],
  ["presses the card", async (user) => user.click(bravo()), "the card"],
  ["goes to the card's link", async (user) => user.keyboard("{Tab}"), "its link"],
  [
    "goes to the card's link and back with Escape",
    async (user) => user.keyboard("{Tab}{Escape}"),
    "the card",
  ],
  [
    "goes into the card's Priority list",
    async (user) => user.keyboard("p{Enter}"),
    "its Priority button",
  ],
  [
    "goes to the link beside the card's priority",
    async (user) => user.keyboard("p{Tab}"),
    "the link beside its priority",
  ],
  [
    "goes to the card's holder",
    async (user) => user.keyboard("p{Tab}{Tab}"),
    "the link to its holder",
  ],
  [
    "goes to the card's labels button",
    async (user) => user.keyboard("p{Tab}{Tab}{Tab}"),
    "its labels button",
  ],
  [
    "presses the card's labels button",
    async (user) => user.click(partOfCard(bravo(), "its labels button")),
    "its labels button",
  ],
] as const satisfies readonly (readonly [string, (user: UserEvent) => Promise<void>, CardPart])[]) {
  const guard = way === "stays on the card" || way === "presses the card" ? "guard: " : "";

  test(`${guard}a reader who ${way} while the reads of a stopped keyboard move are out has the focus on ${control} once they draw the card in another column`, async () => {
    const board = await moveBravoWithReadsOut("was stopped");
    try {
      await acts(board.user);
      expect(document.activeElement?.closest("[data-board-card]") ?? null).toBe(
        way === "goes into the card's Priority list" ? null : bravo()
      );
      await board.otherColumnIsRedrawn();
      await board.cardIsAway();
      expect(boardFocus()).toBe("In progress in in_progress");
      await board.cardIsDrawn();
      const landing = partOfCard(bravo(), control);
      expect(document.activeElement === landing, `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      board.cleanup();
    }
  });

  test(`${guard}a reader who ${way} while a keyboard move is out has the focus on ${control} once Dispatch refuses the move`, async () => {
    const board = await moveBravoStillOut();
    try {
      await acts(board.user);
      await board.isRefused();
      const landing = partOfCard(bravo(), control);
      expect(document.activeElement === landing, `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      board.cleanup();
    }
  });
}

const alphaInRetro = issue({ key: "CORE-1", rank: "a", status: "retro", title: "Alpha" });

function renderOneCardInRetro() {
  const patchIssue = answerIssuePatches();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const board = renderBoard({}, true, [alphaInRetro], undefined, false, undefined, client);
  const { listIssues, requests } = board;
  return {
    ...board,
    answer(card: IssueSummary, failing?: "cards of Done") {
      listIssues.mockImplementation(async () => {
        const read = requests.at(-1);
        const ofCards = read?.get("status") === "done" && read.get("limit") !== "1";
        if (ofCards && failing !== undefined) throw noAnswer();
        return [card];
      });
    },
    async readAgain() {
      await act(async () => {
        await client.invalidateQueries({ queryKey: boardProjectKey("CORE") });
      });
      await afterFrameAndTasks();
    },
    async allRead() {
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await afterFrameAndTasks();
    },
    end() {
      board.cleanup();
      patchIssue.mockRestore();
    },
  };
}

test("a keyboard move into a collapsed rail whose cards had failed to load ends with its own reads, so another person's move back leaves the focus on the rail", async () => {
  const board = renderOneCardInRetro();
  try {
    await screen.findByRole("article", { name: "CORE-1 Alpha" });
    board.answer(alphaInRetro, "cards of Done");
    await board.readAgain();
    expect(screen.getByText("Could not load some board columns.")).toBeInTheDocument();
    board.setShowEdges(false);
    const rail = screen.getByRole("region", { name: "Done (collapsed)" });
    await waitFor(() => expect(rail).toHaveTextContent("0"));
    act(() => screen.getByRole("article", { name: "CORE-1 Alpha" }).focus());
    board.answer({ ...alphaInRetro, status: "done" }, "cards of Done");
    await userEvent.setup().keyboard("{Shift>}L{/Shift}");
    await board.allRead();
    expect(document.activeElement === rail, `Focus was ${boardFocus()}`).toBe(true);

    board.answer(alphaInRetro, "cards of Done");
    await board.readAgain();
    expect(screen.getByRole("article", { name: "CORE-1 Alpha" })).toBeInTheDocument();
    expect(document.activeElement === rail, `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    board.end();
  }
});

test("a keyboard move into a column whose read got no answer, and which is then collapsed, ends once the column that the card left has answered, so another person's move back leaves the focus on the rail", async () => {
  const board = renderOneCardInRetro();
  try {
    const card = await screen.findByRole("article", { name: "CORE-1 Alpha" });
    act(() => card.focus());
    board.answer({ ...alphaInRetro, status: "done" }, "cards of Done");
    await userEvent.setup().keyboard("{Shift>}L{/Shift}");
    await board.allRead();
    expect(boardFocus()).toBe("CORE-1 Alpha in done");
    board.setShowEdges(false);
    const rail = screen.getByRole("region", { name: "Done (collapsed)" });
    expect(document.activeElement === rail, `Focus was ${boardFocus()}`).toBe(true);
    await board.readAgain();

    board.answer(alphaInRetro);
    await board.readAgain();
    expect(screen.getByRole("article", { name: "CORE-1 Alpha" })).toBeInTheDocument();
    expect(document.activeElement === rail, `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    board.end();
  }
});

const laneIssues: IssueSummary[] = [
  issue({ key: "CORE-1", priority: 0, rank: "a", status: "todo", title: "P0 card" }),
  issue({ key: "CORE-2", priority: 3, rank: "b", status: "todo", title: "P3 card" }),
  issue({
    key: "CORE-3",
    priority: null,
    rank: "c",
    status: "in_progress",
    title: "No priority card",
  }),
];

test("Priority of CORE-1 hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(() => answer.promise);
  const { cleanup, listIssues } = renderBoard({}, undefined, laneIssues, "/projects/CORE", true);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const first = await screen.findByRole("region", { name: "P0 lane" });
    const priority = within(first).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    act(() => priority.focus());
    await pick(user, "Priority of CORE-1", "P3");
    const lane = screen.getByRole("region", { name: "P3 lane" });
    const moved = await within(lane).findByRole("button", {
      name: pickNamed("Priority of CORE-1"),
    });
    expect(priority).not.toBeInTheDocument();
    expect(document.activeElement === moved, `Focus was ${boardFocus()}`).toBe(true);

    const picked = { priority: 3, priority_from: null, resolved_priority: 3 } as const;
    const before = listIssues.mock.calls.length;
    listIssues.mockResolvedValue(
      laneIssues.map((row) => (row.key === "CORE-1" ? { ...row, ...picked } : row))
    );
    await act(async () => answer.resolve({ ...patched, ...picked, key: "CORE-1" }));
    await waitFor(() => expect(listIssues.mock.calls.length).toBeGreaterThan(before));
    await act(settle);
    await afterFrameAndTasks();
    expect(document.activeElement === moved, `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    stopFixup();
    cleanup();
    patch.mockRestore();
  }
});

test("lanes group the board into priority bands, each with its own set of columns", async () => {
  const { cleanup } = renderBoard({}, undefined, laneIssues, "/projects/CORE", true);
  try {
    const p0Lane = await screen.findByRole("region", { name: "P0 lane" });
    expect(within(p0Lane).getAllByTestId("board-column-header")).toHaveLength(7);
    expect(within(p0Lane).getAllByTestId("board-column-rail")).toHaveLength(2);
    expect(
      within(within(p0Lane).getByRole("region", { name: "Todo" })).getByRole("article", {
        name: "CORE-1 P0 card",
      })
    ).toBeDefined();

    const p3Lane = screen.getByRole("region", { name: "P3 lane" });
    expect(
      within(within(p3Lane).getByRole("region", { name: "Todo" })).getByRole("article", {
        name: "CORE-2 P3 card",
      })
    ).toBeDefined();
    expect(within(p0Lane).getByRole("region", { name: "Todo" }).textContent).not.toContain(
      "P3 card"
    );

    const noPriorityLane = screen.getByRole("region", { name: "No priority lane" });
    expect(
      within(within(noPriorityLane).getByRole("region", { name: "In progress" })).getByRole(
        "article",
        { name: "CORE-3 No priority card" }
      )
    ).toBeDefined();
  } finally {
    cleanup();
  }
});

test("within a lane, Shift+L moves a card to the next status in the same lane without touching priority", async () => {
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup } = renderBoard({}, undefined, laneIssues, "/projects/CORE", true);
  try {
    const p0Lane = await screen.findByRole("region", { name: "P0 lane" });
    const p0Card = within(p0Lane).getByRole("article", { name: "CORE-1 P0 card" });
    act(() => p0Card.focus());
    await user.keyboard("{Shift>}L{/Shift}");
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-1",
      { rank: {}, status: "in_progress" },
      keyedAttempt
    );
    const movedInProgress = within(p0Lane).getByRole("region", { name: "In progress" });
    await waitFor(() =>
      expect(within(movedInProgress).getByRole("article", { name: "CORE-1 P0 card" })).toBeDefined()
    );
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("with lanes on, Roots only hides each child in its lane, and a keyboard move names only the roots shown", async () => {
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const list = [
    issue({ key: "CORE-1", priority: 1, rank: "a", status: "todo", title: "Root one" }),
    issue({
      key: "CORE-2",
      parent: "CORE-1",
      priority: 1,
      rank: "b",
      status: "todo",
      title: "Child one",
    }),
    issue({ key: "CORE-3", priority: 1, rank: "c", status: "todo", title: "Root two" }),
    issue({ key: "CORE-4", priority: 1, rank: "d", status: "todo", title: "Root three" }),
  ];
  const { cleanup } = renderBoard({}, undefined, list, "/projects/CORE?roots=1", true);
  try {
    const lane = await screen.findByRole("region", { name: "P1 lane" });
    const todo = within(lane).getByRole("region", { name: "Todo" });
    await waitFor(() =>
      expect(
        within(todo)
          .getAllByRole("article")
          .map((node) => node.getAttribute("aria-label"))
      ).toEqual(["CORE-1 Root one", "CORE-3 Root two", "CORE-4 Root three"])
    );
    expect(within(todo).getByTestId("board-column-header")).toHaveTextContent("3");
    act(() => within(todo).getByRole("article", { name: "CORE-4 Root three" }).focus());
    await user.keyboard("{Shift>}K{/Shift}");
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-4",
      { rank: { after: "CORE-1", before: "CORE-3" } },
      keyedAttempt
    );
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

const inheritedP0 = {
  parent: "ACME-1",
  priority: null,
  resolved_priority: 0,
  priority_from: "ACME-1",
} as const;
const priorityChild = issue({ ...inheritedP0, key: "CORE-1", status: "todo" });
const ownP2Child = issue({
  ...inheritedP0,
  priority: 2,
  resolved_priority: 2,
  priority_from: null,
  status: "todo",
});

interface AroundThePick {
  readonly earlierPick?: "CORE-2";
  readonly justMoved?: boolean;
  readonly p1?: Promise<void>;
  readonly rank?: string;
  readonly refreshIsOut?: boolean;
  readonly refusal?: ApiError;
}

async function pickIntoP3Lane(
  others: readonly IssueSummary[],
  {
    earlierPick,
    justMoved = false,
    p1 = Promise.resolve(),
    rank,
    refreshIsOut = false,
    refusal,
  }: AroundThePick = {}
) {
  const ofPick = issue({
    key: "CORE-1",
    labels: twelveLabels,
    priority: 0,
    rank: rank ?? "z",
    status: "todo",
    title: "P0 card",
  });
  const at =
    rank === undefined ? others.length : others.filter((other) => other.rank < rank).length;
  const list = [
    ...others.slice(0, at),
    justMoved ? { ...ofPick, status: "backlog" as const } : ofPick,
    ...others.slice(at),
  ];
  const picked = { priority: 3, priority_from: null, resolved_priority: 3 } as const;
  const answer = Promise.withResolvers<Issue>();
  const earlierAnswer = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(async (key, { status }) => {
    if (status !== undefined) return { ...patched, key };
    return key === earlierPick ? earlierAnswer.promise : answer.promise;
  });
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: 1, retryDelay: 0 } },
  });
  const { cleanup, listIssues, requests } = renderBoard(
    {},
    undefined,
    list,
    "/projects/CORE",
    true,
    undefined,
    client
  );
  const stopFixup = emulateChromiumFocusFixup();
  const lane = (level: "0" | "3") => screen.getByRole("region", { name: `P${level} lane` });
  const triggerInP3 = () =>
    within(lane("3")).queryByRole("button", { name: pickNamed("Priority of CORE-1") });
  const reads = { "0": Promise.withResolvers<void>(), "3": Promise.withResolvers<void>() };
  await screen.findByRole("region", { name: "P0 lane" });
  if (earlierPick !== undefined) await pick(userEvent.setup(), `Priority of ${earlierPick}`, "P1");
  if (justMoved) {
    const card = within(lane("0")).getByRole("article", { name: "CORE-1 P0 card" });
    act(() => card.focus());
    listIssues.mockRejectedValue(noAnswer());
    await userEvent.setup().keyboard("{Shift>}L{/Shift}");
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(boardFocus()).toBe("CORE-1 P0 card in todo");
    list[at] = ofPick;
  }
  const priority = within(lane("0")).getByRole("button", { name: pickNamed("Priority of CORE-1") });
  act(() => priority.focus());
  await pick(userEvent.setup(), "Priority of CORE-1", "P3");
  await waitFor(() => expect(triggerInP3()).toHaveFocus());
  const refresh = Promise.withResolvers<void>();
  if (refreshIsOut) {
    await userEvent.setup().keyboard("{Escape}");
    const before = listIssues.mock.calls.length;
    listIssues.mockImplementation(async () => {
      await refresh.promise;
      return [...list];
    });
    await act(async () => {
      void client.invalidateQueries({ queryKey: boardProjectKey("CORE") });
      await settle();
    });
    await waitFor(() => expect(listIssues.mock.calls.length - before).toBe(client.isFetching()));
  }
  const asked = new Set<string>();
  let taken = false;
  listIssues.mockImplementation(async () => {
    const level = requests.at(-1)?.get("priority");
    if (level === "0" || level === "3") {
      asked.add(level);
      await reads[level].promise;
    } else if (level === "1") await p1;
    if (refusal !== undefined) return list;
    return list.flatMap((row) =>
      row.key !== "CORE-1" ? [row] : taken ? [] : [{ ...row, ...picked }]
    );
  });
  await act(async () => {
    if (refusal === undefined) answer.resolve({ ...patched, ...picked, key: "CORE-1" });
    else answer.reject(refusal);
  });
  await act(async () => {
    refresh.resolve();
    await settle();
  });
  await waitFor(() => expect([...asked].sort()).toEqual(["0", "3"]));
  await afterFrameAndTasks();
  return {
    async cleanup() {
      onlineManager.setOnline(true);
      for (const read of Object.values(reads)) read.resolve();
      await waitFor(() => expect(client.isFetching()).toBe(0));
      stopFixup();
      cleanup();
      patch.mockRestore();
    },
    async lanePauses(level: "0" | "3") {
      const read = reads[level];
      reads[level] = Promise.withResolvers();
      await act(async () => {
        onlineManager.setOnline(false);
        read.reject(new NetworkError("/api/v1/issues", new TypeError("Failed to fetch")));
        await settle();
      });
      await afterFrameAndTasks();
      expect(client.getQueryCache().findAll({ fetchStatus: "paused" }).length).toBeGreaterThan(0);
    },
    async laneAnswers(level: "0" | "3") {
      await act(async () => {
        reads[level].resolve();
        onlineManager.setOnline(true);
        await settle();
      });
      await afterFrameAndTasks();
    },
    async earlierPickLands() {
      await act(async () => {
        earlierAnswer.resolve({
          ...patched,
          key: "CORE-2",
          priority: 1,
          priority_from: null,
          resolved_priority: 1,
        });
        await settle();
      });
      await afterFrameAndTasks();
    },
    async laneReadFails(level: "0" | "3", error: ApiError) {
      await act(async () => {
        reads[level].reject(error);
        await settle();
      });
      const ofLane = { predicate: ({ queryKey }: Query) => queryKey[5] === Number(level) };
      await waitFor(() => expect(client.isFetching(ofLane)).toBe(0));
      reads[level] = Promise.withResolvers();
      await afterFrameAndTasks();
    },
    async lanesAreReadAgain(change: Partial<IssueSummary> = {}) {
      reads["0"] = Promise.withResolvers();
      reads["3"] = Promise.withResolvers();
      const at = list.findIndex((row) => row.key === "CORE-1");
      list[at] = { ...(list[at] as IssueSummary), ...change };
      await act(async () => {
        void client.invalidateQueries({ queryKey: boardProjectKey("CORE") });
        await settle();
      });
      await afterFrameAndTasks();
    },
    async nextPageOfP3() {
      const page = stubWindowScroll();
      await act(async () => {
        showColumnEnd(within(lane("3")).getByRole("region", { name: "Todo" }));
        page.moveTo(window.scrollY + 1);
        await settle();
      });
      page.restore();
      await afterFrameAndTasks();
    },
    async othersLeave() {
      list.splice(0, list.length, ...list.filter(({ key }) => key === "CORE-1"));
      await act(async () => {
        void client.invalidateQueries({ queryKey: boardProjectKey("CORE") });
        await settle();
      });
      await afterFrameAndTasks();
    },
    cardInP3: () => within(lane("3")).getByRole("article", { name: "CORE-1 P0 card" }),
    cards: () => articleLabels(lane("3")).map((label) => label?.split(" ")[0]),
    sent: () => patch.mock.calls.slice(1).map(([key, body]) => [key, body]),
    takenAway: () => {
      taken = true;
    },
    todoInP3: () => within(lane("3")).getByRole("region", { name: "Todo" }),
    triggerInP0: () =>
      within(lane("0")).queryByRole("button", { name: pickNamed("Priority of CORE-1") }),
    triggerInP3,
  };
}

for (const order of [
  ["0", "3"],
  ["3", "0"],
] as const) {
  test(`${order[0] === "3" ? "guard: " : ""}Priority of CORE-1 has the focus once its write's reads end, the P${order[0]} lane's before the P${order[1]} lane's, and the page never has it`, async () => {
    const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary]);
    try {
      for (const level of order) {
        await board.laneAnswers(level);
        expect(boardFocus(), `once the P${level} lane answers`).not.toBe("the body");
      }
      const trigger = board.triggerInP3();
      expect(trigger).not.toBeNull();
      expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      await board.cleanup();
    }
  });
}

const cardsOfP3 = (count: number) =>
  Array.from({ length: count }, (_, at) =>
    issue({
      key: `CORE-${at + 100}`,
      priority: 3,
      rank: `b${String(at).padStart(3, "0")}`,
      status: "todo",
      title: `P3 card ${at}`,
    })
  );
const fullP3Lane = cardsOfP3(55);

for (const order of [
  ["0", "3"],
  ["3", "0"],
] as const) {
  test(`Priority of CORE-1, picked into a lane that draws its first 50 cards and not this one, leaves the focus on the lane's column, also once a later refresh draws it, the P${order[0]} lane answering first`, async () => {
    const board = await pickIntoP3Lane(fullP3Lane);
    try {
      for (const level of order) await board.laneAnswers(level);
      expect(board.triggerInP3()).toBeNull();
      expect(document.activeElement === board.todoInP3(), `Focus was ${boardFocus()}`).toBe(true);
      await board.othersLeave();
      await waitFor(() => expect(board.triggerInP3()).not.toBeNull());
      expect(document.activeElement === board.todoInP3(), `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      await board.cleanup();
    }
  });
}

for (const order of [
  ["0", "3"],
  ["3", "0"],
] as const) {
  test(`Priority of CORE-1, picked into a lane whose first page has not the card, has the focus, in sight, once the lane reads the page that has it, the P${order[0]} lane answering first`, async () => {
    const board = await pickIntoP3Lane(fullP3Lane);
    const drawnBelow = priorityDrawnBelowTheWindow();
    try {
      for (const level of order) await board.laneAnswers(level);
      expect(board.triggerInP3()).toBeNull();
      expect(document.activeElement === board.todoInP3(), `Focus was ${boardFocus()}`).toBe(true);
      drawnBelow.scrollBy.mockClear();
      await board.nextPageOfP3();
      const trigger = board.triggerInP3();
      expect(trigger).not.toBeNull();
      expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
      expect(drawnBelow.scrollBy).toHaveBeenCalled();
    } finally {
      drawnBelow.restore();
      await board.cleanup();
    }
  });
}

for (const [way, acts] of [
  ["goes to another card", (other) => act(() => other.focus())],
  ["leaves the column", () => act(() => (document.activeElement as HTMLElement).blur())],
  ["scrolls the page", () => scrollAsTheReader()],
] as const satisfies readonly (readonly [string, (other: HTMLElement) => void | Promise<void>])[]) {
  test(`guard: a reader who ${way} before the lane reads the page that has the picked card keeps the focus where it is`, async () => {
    const board = await pickIntoP3Lane(fullP3Lane);
    try {
      for (const level of ["0", "3"] as const) await board.laneAnswers(level);
      await acts(within(board.todoInP3()).getByRole("article", { name: "CORE-100 P3 card 0" }));
      const kept = document.activeElement;
      await board.nextPageOfP3();
      await waitFor(() => expect(board.triggerInP3()).not.toBeNull());
      await afterFrameAndTasks();
      expect(document.activeElement === kept, `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      await board.cleanup();
    }
  });
}

const firstFifty = fullP3Lane.slice(0, 50).map(({ key }) => key);

for (const [who, key, press, rank, order] of [
  [
    "the second card",
    "CORE-101",
    "K",
    { before: "CORE-100" },
    ["CORE-101", "CORE-100", ...firstFifty.slice(2), "CORE-1"],
  ],
  [
    "the first card",
    "CORE-100",
    "J",
    { after: "CORE-101", before: "CORE-102" },
    ["CORE-101", "CORE-100", ...firstFifty.slice(2), "CORE-1"],
  ],
  [
    "the picked card",
    "CORE-1",
    "K",
    { after: "CORE-148", before: "CORE-149" },
    [...firstFifty.slice(0, 49), "CORE-1", "CORE-149"],
  ],
] as const) {
  test(`Shift+${press} on ${who} moves it by one place in a lane that draws a picked card behind its first 50 cards`, async () => {
    const board = await pickIntoP3Lane(fullP3Lane);
    try {
      expect(board.cards()).toEqual([...firstFifty, "CORE-1"]);
      act(() => screen.getByRole("article", { name: new RegExp(`^${key} `) }).focus());
      await userEvent.setup().keyboard(`{Shift>}${press}{/Shift}`);
      await waitFor(() => expect(board.sent()).toEqual([[key, { rank }]]));
      expect(board.cards()).toEqual([...order]);
    } finally {
      await board.cleanup();
    }
  });
}

test("guard: a reader who moves on before the picked card's lane answers keeps the focus once it does", async () => {
  const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary]);
  try {
    await board.laneAnswers("0");
    const trigger = board.triggerInP3();
    expect(trigger, "the picked card stays in its lane").not.toBeNull();
    expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
    const other = within(board.todoInP3()).getByRole("article", { name: "CORE-2 P3 card" });
    act(() => other.focus());
    await board.laneAnswers("3");
    expect(board.triggerInP3()).not.toBeNull();
    expect(document.activeElement === other, `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    await board.cleanup();
  }
});

for (const paused of [false, true]) {
  test(`the one card on the board, picked into another lane, stays drawn with the focus on its Priority until that lane answers${paused ? ", also where a lost network pauses the lane's read" : ""}`, async () => {
    const board = await pickIntoP3Lane([]);
    try {
      const trigger = board.triggerInP3();
      expect(trigger).not.toBeNull();
      await board.laneAnswers("0");
      if (paused) await board.lanePauses("3");
      expect(screen.queryByRole("region", { name: "Empty project board" })).toBeNull();
      expect(board.triggerInP3() === trigger, "the same control").toBe(true);
      expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
      await board.laneAnswers("3");
      expect(board.triggerInP3() === trigger, "the same control").toBe(true);
      expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      await board.cleanup();
    }
  });
}

test("the one card on the board, taken away by someone else before its new lane answers, leaves the focus on the empty board", async () => {
  const board = await pickIntoP3Lane([]);
  try {
    board.takenAway();
    await board.laneAnswers("0");
    await board.laneAnswers("3");
    const empty = await screen.findByRole("region", { name: "Empty project board" });
    await waitFor(() => expect(empty, `Focus was ${boardFocus()}`).toHaveFocus());
  } finally {
    await board.cleanup();
  }
});

for (const [way, leave] of [
  ["to the next column", async (user) => user.keyboard("{ArrowRight}")],
  [
    "by Escape, then to another card",
    async (user) => {
      await user.keyboard("{Escape}");
      act(() => screen.getByRole("article", { name: "CORE-100 P3 card 0" }).focus());
    },
  ],
  [
    "by Escape, then to a control outside the board",
    async (user, outside) => {
      await user.keyboard("{Escape}");
      act(() => outside.focus());
    },
  ],
] as const satisfies readonly (readonly [
  string,
  (user: UserEvent, outside: HTMLElement) => Promise<void>,
])[]) {
  test(`guard: a reader who leaves the column of a lane that does not draw the picked card ${way}, and comes back while another lane is still read, keeps the focus there when the card is drawn`, async () => {
    const p1 = Promise.withResolvers<void>();
    const board = await pickIntoP3Lane(fullP3Lane, { p1: p1.promise });
    const outside = document.body.appendChild(document.createElement("button"));
    try {
      await board.laneAnswers("0");
      await board.laneAnswers("3");
      expect(board.triggerInP3()).toBeNull();
      const todo = board.todoInP3();
      expect(document.activeElement === todo, `Focus was ${boardFocus()}`).toBe(true);
      await leave(userEvent.setup(), outside);
      expect(document.activeElement === todo, `Focus was ${boardFocus()}`).toBe(false);
      act(() => todo.focus());
      await board.othersLeave();
      await waitFor(() => expect(board.triggerInP3()).not.toBeNull());
      expect(document.activeElement === todo, `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      p1.resolve();
      outside.remove();
      await board.cleanup();
    }
  });
}

test("Priority of CORE-1 has the focus once its new lane is read, also where another card's earlier pick lands while that read is out", async () => {
  const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary], { earlierPick: "CORE-2" });
  try {
    await board.laneAnswers("0");
    expect(document.activeElement === board.triggerInP3(), `Focus was ${boardFocus()}`).toBe(true);
    await board.earlierPickLands();
    await board.laneAnswers("3");
    const trigger = board.triggerInP3();
    expect(trigger).not.toBeNull();
    expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    await board.cleanup();
  }
});

test("a reader who goes to the card after a Priority pick has the focus on it once the lanes are read, also where an older refresh of the board answers after the pick has landed", async () => {
  const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary], { refreshIsOut: true });
  try {
    expect(document.activeElement === board.cardInP3(), `Focus was ${boardFocus()}`).toBe(true);
    await board.laneAnswers("0");
    expect(document.activeElement === board.cardInP3(), `Focus was ${boardFocus()}`).toBe(true);
    await board.laneAnswers("3");
    expect(document.activeElement === board.cardInP3(), `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    await board.cleanup();
  }
});

test("Priority of CORE-1, picked into a lane whose read got no answer, keeps the focus until a later read draws it, also where the lane's next page comes first without it", async () => {
  const board = await pickIntoP3Lane(cardsOfP3(105), { rank: "b010a" });
  try {
    await board.laneAnswers("0");
    await board.laneReadFails("3", noAnswer());
    expect(document.activeElement === board.triggerInP3(), `Focus was ${boardFocus()}`).toBe(true);
    await board.nextPageOfP3();
    await board.laneAnswers("3");
    expect(within(board.todoInP3()).getAllByRole("article")).toHaveLength(100);
    expect(document.activeElement === board.triggerInP3(), `Focus was ${boardFocus()}`).toBe(true);
    await board.othersLeave();
    const trigger = board.triggerInP3();
    expect(trigger).not.toBeNull();
    expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    await board.cleanup();
  }
});

test("once both lanes have refused their reads after a Priority pick, another person's move of the card leaves the focus on the page's body", async () => {
  const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary]);
  try {
    await userEvent.setup().keyboard("{Escape}");
    for (const level of ["0", "3"] as const) await board.laneReadFails(level, refusal());
    const card = board.cardInP3();
    expect(document.activeElement === card, `Focus was ${boardFocus()}`).toBe(true);
    await board.lanesAreReadAgain({ status: "in_progress" });
    for (const level of ["0", "3"] as const) await board.laneAnswers(level);
    expect(card).not.toBeInTheDocument();
    expect(board.triggerInP3()).not.toBeNull();
    expect(boardFocus()).toBe("the body");
  } finally {
    await board.cleanup();
  }
});

for (const [way, keys] of [
  ["to the card", "{Escape}"],
  ["to the card's link", "{Shift>}{Tab}{/Shift}"],
  ["to the card's link and back", "{Shift>}{Tab}{/Shift}{Tab}"],
  ["into the card's Priority list", "{Enter}"],
  ["to the card's labels button", "{Tab}"],
] as const) {
  test(`a reader who goes ${way} after a Priority pick keeps the focus there while the card's two lanes are read, and after`, async () => {
    const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary]);
    try {
      await userEvent.setup().keyboard(keys);
      const there = document.activeElement;
      expect(boardFocus()).not.toBe("the body");
      for (const level of ["0", "3"] as const) {
        await board.laneAnswers(level);
        expect(document.activeElement === there, `Focus was ${boardFocus()}`).toBe(true);
      }
    } finally {
      await board.cleanup();
    }
  });
}

for (const byNextPage of [false, true]) {
  test(`a reader on the labels button of a card whose priority they picked has the focus on the card once it is drawn without that button${byNextPage ? ", by the lane's next page" : ""}`, async () => {
    const others = byNextPage ? fullP3Lane : [laneIssues[1] as IssueSummary];
    const board = await pickIntoP3Lane(others);
    try {
      await userEvent.setup().keyboard("{Tab}");
      for (const level of ["0", "3"] as const) await board.laneReadFails(level, noAnswer());
      await board.lanesAreReadAgain({ labels: [] });
      for (const level of ["0", "3"] as const) await board.laneAnswers(level);
      if (byNextPage) await board.nextPageOfP3();
      expect(document.activeElement === board.cardInP3(), `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      await board.cleanup();
    }
  });
}

test("guard: a Priority pick of a card just moved, while the move's reads are owed, keeps the focus on its Priority button while the picked lane is read, and after", async () => {
  const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary], { justMoved: true });
  try {
    await board.laneAnswers("0");
    expect(document.activeElement === board.triggerInP3(), `Focus was ${boardFocus()}`).toBe(true);
    await board.laneAnswers("3");
    expect(document.activeElement === board.triggerInP3(), `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    await board.cleanup();
  }
});

for (const [way, leave] of [
  [
    "to a control outside the board, and off it",
    async (_user, outside) => {
      act(() => outside.focus());
      act(() => outside.blur());
    },
  ],
  ["with a click on the page", async (user) => user.click(document.body)],
  ["with a second Escape", async (user) => user.keyboard("{Escape}")],
] as const satisfies readonly (readonly [
  string,
  (user: UserEvent, outside: HTMLElement) => Promise<void>,
])[]) {
  test(`guard: a reader who leaves the picked card ${way}, gets no focus back when the card is drawn again`, async () => {
    const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary]);
    const outside = document.body.appendChild(document.createElement("button"));
    try {
      const user = userEvent.setup();
      await user.keyboard("{Escape}");
      await leave(user, outside);
      expect(boardFocus()).toBe("the body");
      await board.laneAnswers("0");
      await board.laneAnswers("3");
      expect(board.triggerInP3()).not.toBeNull();
      expect(boardFocus()).toBe("the body");
    } finally {
      outside.remove();
      await board.cleanup();
    }
  });
}

test("a Priority pick that Dispatch refuses gives the focus back to the card's Priority button in its old lane", async () => {
  const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary], {
    refusal: new ApiError(403, { code: "FORBIDDEN", error: "not your project" }),
  });
  try {
    for (const level of ["0", "3"] as const) await board.laneAnswers(level);
    const trigger = board.triggerInP0();
    expect(trigger).not.toBeNull();
    expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    await board.cleanup();
  }
});

test("once Dispatch has refused a Priority pick and its lanes have answered, another person's move of the card leaves the focus on the page's body", async () => {
  const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary], {
    refusal: new ApiError(403, { code: "FORBIDDEN", error: "not your project" }),
  });
  try {
    for (const level of ["0", "3"] as const) await board.laneAnswers(level);
    const trigger = board.triggerInP0();
    expect(document.activeElement === trigger, `Focus was ${boardFocus()}`).toBe(true);
    await board.lanesAreReadAgain({ status: "in_progress" });
    for (const level of ["0", "3"] as const) await board.laneAnswers(level);
    expect(trigger).not.toBeInTheDocument();
    expect(board.triggerInP0()).not.toBeNull();
    expect(boardFocus()).toBe("the body");
  } finally {
    await board.cleanup();
  }
});

for (const [way, keys, control] of [
  ["stays on its Priority button", "", "its Priority button"],
  ["goes to its link", "{Shift>}{Tab}{/Shift}", "its link"],
  ["goes to the card", "{Escape}", "the card"],
] as const) {
  test(`${keys === "" ? "guard: " : ""}a reader who ${way} after a Priority pick whose two lanes got no answer has the focus on ${control} once the next answers have moved the card`, async () => {
    const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary]);
    try {
      if (keys !== "") await userEvent.setup().keyboard(keys);
      for (const level of ["0", "3"] as const) await board.laneReadFails(level, noAnswer());
      expect(board.cardInP3().contains(document.activeElement)).toBe(true);
      await board.lanesAreReadAgain();
      await board.laneAnswers("0");
      expect(board.cardInP3().contains(document.activeElement)).toBe(true);
      await board.laneAnswers("3");
      const card = board.cardInP3();
      const landing = {
        "its link": within(card).getByRole("link"),
        "its Priority button": board.triggerInP3(),
        "the card": card,
      }[control];
      expect(document.activeElement === landing, `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      await board.cleanup();
    }
  });
}

async function scrollAsTheReader(): Promise<void> {
  await act(async () => {
    document.body.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    window.dispatchEvent(new Event("scroll"));
    await new Promise((heard) => setTimeout(heard, 100));
  });
}

function priorityDrawnBelowTheWindow() {
  const below = window.innerHeight + 200;
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.matches(PRIORITY_TRIGGER_SELECTOR)
      ? new DOMRect(0, below, 60, 20)
      : real.call(this);
  });
  const rects = spyOn(Element.prototype, "getClientRects").mockImplementation(function (
    this: Element
  ) {
    return [this.getBoundingClientRect()] as unknown as DOMRectList;
  });
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => {});
  return {
    restore() {
      scrollBy.mockRestore();
      rects.mockRestore();
      rect.mockRestore();
    },
    scrollBy,
  };
}

for (const scrolls of [false, true]) {
  test(`the Priority button that has the focus after a pick, and is drawn below the window, ${scrolls ? "stays there for a reader who has scrolled since" : "is scrolled into sight"}`, async () => {
    const board = await pickIntoP3Lane([laneIssues[1] as IssueSummary]);
    const drawnBelow = priorityDrawnBelowTheWindow();
    try {
      if (scrolls) await scrollAsTheReader();
      await board.laneAnswers("0");
      drawnBelow.scrollBy.mockClear();
      await board.laneAnswers("3");
      expect(document.activeElement === board.triggerInP3(), `Focus was ${boardFocus()}`).toBe(
        true
      );
      expect(drawnBelow.scrollBy.mock.calls.length > 0).toBe(!scrolls);
    } finally {
      drawnBelow.restore();
      await board.cleanup();
    }
  });
}

function priorityCard(): HTMLElement {
  return screen.getByRole("article", { name: "CORE-1 Plan the work" });
}

function priorityPicker(): HTMLElement {
  return within(priorityCard()).getByRole("button", { name: pickNamed("Priority of CORE-1") });
}

test("clearing an own P2 on the board keeps P2 pending until the answer says it inherits P0", async () => {
  const user = userEvent.setup();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const list = [ownP2Child];
  const { cleanup } = renderBoard({}, undefined, list, "/projects/CORE", true);
  try {
    await screen.findByRole("article", { name: "CORE-1 Plan the work" });
    await pick(user, "Priority of CORE-1", "Unset");
    await waitFor(() =>
      expect(patchIssue, "board clear PATCH").toHaveBeenCalledWith(
        "CORE-1",
        { priority: null },
        keyedAttempt
      )
    );
    expect(
      within(priorityCard()).queryByText("P2", { selector: "span" })?.textContent,
      "board keeps the P2 badge while the clear is out"
    ).toBe("P2");
    expect(
      priorityPicker().closest('[aria-busy="true"]'),
      "board picker marks the clear pending"
    ).not.toBeNull();
    await act(async () => {
      list[0] = priorityChild;
      save.resolve({ ...patched, ...inheritedP0 });
      await save.promise;
    });
    const p0 = screen.getByRole("region", { name: "P0 lane" });
    const inherited = await within(p0).findByRole("article", { name: "CORE-1 Plan the work" });
    expect(inherited, "board badge after the clear answers").toHaveTextContent("P0 · from ACME-1");
    expect(
      priorityPicker().closest('[aria-busy="true"]'),
      "board picker is no longer pending"
    ).toBeNull();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

const ownP0 = issue({ key: "CORE-1", priority: 0, status: "todo" });

const lanePicks = [
  ["Unset of an own P2", "lands with Dispatch's answer", "Unset", "answer"],
  [
    "Unset of an own P2",
    "lands with no answer, drawn by the read the landing starts",
    "Unset",
    "unanswered",
  ],
  ["Unset of an own P2", "may have been made, drawn by the read after it", "Unset", "stopped"],
  [
    "P3 of an own P0",
    "may have been made, put back and then drawn by the read after it",
    "P3",
    "stopped",
  ],
] as const;

test.each(lanePicks)(
  "with lanes on, a pick of %s that %s hands the focus to the moved card's own Priority trigger in the lane it ends in",
  async (_from, _ending, picked, ending) => {
    jest.useFakeTimers();
    const save = Promise.withResolvers<Issue>();
    const down = new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));
    const patchIssue = answerIssuePatches().mockImplementation(() =>
      ending === "stopped" ? Promise.reject(down) : save.promise
    );
    const unset = picked === "Unset";
    const list = [unset ? ownP2Child : ownP0];
    const { cleanup, queryClient } = renderBoard({}, undefined, list, "/projects/CORE", true);
    try {
      const user = userOnFakeClock();
      await tick(100);
      const before = screen.getByRole("region", { name: unset ? "P2 lane" : "P0 lane" });
      const trigger = within(before).getByRole("button", {
        name: pickNamed("Priority of CORE-1"),
      });
      act(() => trigger.focus());
      await user.keyboard("{Enter}");
      await user.keyboard(picked);
      if (picked === "Unset") await user.keyboard("{Enter}");
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-1",
        { priority: unset ? null : 3 },
        keyedAttempt
      );
      list[0] = unset ? priorityChild : { ...ownP0, priority: 3, resolved_priority: 3 };
      if (ending === "stopped") {
        await stopTheLateWrite(queryClient);
      } else {
        await tick(2_000);
        await act(async () => {
          if (ending === "answer") save.resolve({ ...patched, ...inheritedP0 });
          else save.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" }));
        });
        await tick(1_000);
      }
      const after = screen.getByRole("region", { name: unset ? "P0 lane" : "P3 lane" });
      const moved = within(after).getByRole("button", { name: pickNamed("Priority of CORE-1") });
      expect(trigger).not.toBeInTheDocument();
      expect(document.activeElement === moved, `Focus was ${boardFocus()}`).toBe(true);
    } finally {
      realClock();
      cleanup();
      patchIssue.mockRestore();
    }
  }
);

const otherCardOfP2 = issue({
  key: "CORE-2",
  priority: 2,
  rank: "V",
  status: "todo",
  title: "P2 card",
});

async function clearIntoP0Lane(acts: (user: UserEvent) => void | Promise<void>, lanes = true) {
  const user = userEvent.setup();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const list = [{ ...ownP2Child, labels: twelveLabels }, otherCardOfP2];
  const { cleanup, queryClient } = renderBoard({}, undefined, list, "/projects/CORE", lanes);
  await screen.findByRole("article", { name: "CORE-1 Plan the work" });
  await pick(user, "Priority of CORE-1", "Unset");
  await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
  await acts(user);
  return {
    async answers(change: Partial<IssueSummary> = {}) {
      const before = priorityCard();
      list[0] = { ...priorityChild, labels: twelveLabels, ...change };
      await act(async () => {
        save.resolve({ ...patched, ...inheritedP0 });
        await settle();
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      await afterFrameAndTasks();
      expect(before).not.toBeInTheDocument();
    },
    cleanup() {
      cleanup();
      patchIssue.mockRestore();
    },
  };
}

for (const [way, keys, control] of [
  ["stays on its Priority button", "", "its Priority button"],
  ["goes to the card", "{Escape}", "the card"],
  ["goes to the card's link", "{Shift>}{Tab}{/Shift}", "its link"],
  ["goes to the card's labels button", "{Tab}", "its labels button"],
] as const) {
  test(`${keys === "" ? "guard: " : ""}a reader who clears a card's own priority and ${way} has the focus on ${control} once the answer has moved the card`, async () => {
    const board = await clearIntoP0Lane((user) => (keys === "" ? undefined : user.keyboard(keys)));
    try {
      await board.answers();
      const p0 = screen.getByRole("region", { name: "P0 lane" });
      const card = within(p0).getByRole("article", { name: "CORE-1 Plan the work" });
      expect(
        document.activeElement === partOfCard(card, control),
        `Focus was ${boardFocus()}`
      ).toBe(true);
    } finally {
      board.cleanup();
    }
  });
}

for (const [way, leave, kept] of [
  [
    "goes to another card",
    () => act(() => screen.getByRole("article", { name: "CORE-2 P2 card" }).focus()),
    "CORE-2 P2 card in todo",
  ],
  ["clicks on the page", (user) => user.click(document.body), "the body"],
  ["leaves the card with Escape", (user) => user.keyboard("{Escape}{Escape}"), "the body"],
] as const satisfies readonly (readonly [
  string,
  (user: UserEvent) => void | Promise<void>,
  string,
])[]) {
  test(`guard: a reader who clears a card's own priority and ${way} keeps the focus there once the answer has moved the card`, async () => {
    const board = await clearIntoP0Lane(leave);
    try {
      expect(boardFocus()).toBe(kept);
      await board.answers();
      expect(boardFocus()).toBe(kept);
    } finally {
      board.cleanup();
    }
  });
}

test("guard: on a board without lanes, another person's move of a card whose priority the reader has cleared leaves the focus on the page's body", async () => {
  const board = await clearIntoP0Lane((user) => user.keyboard("{Escape}"), false);
  try {
    expect(boardFocus()).toBe("CORE-1 Plan the work in todo");
    await board.answers({ status: "in_progress" });
    expect(priorityCard().closest("[data-board-column='in_progress']")).not.toBeNull();
    expect(boardFocus()).toBe("the body");
  } finally {
    board.cleanup();
  }
});

test.each([
  ["with the digit", "3"],
  ["with the arrow keys and Enter", "{ArrowDown}{ArrowDown}{ArrowDown}{Enter}"],
] as const)(
  "with lanes on, a pick made %s that Dispatch refuses puts the card back with the focus on its Priority trigger, and another person's change after it takes the focus nowhere",
  async (_how, keys) => {
    const user = userEvent.setup();
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
    const { cleanup, listIssues, queryClient } = renderBoard(
      {},
      undefined,
      [ownP0],
      "/projects/CORE",
      true
    );
    const controlIn = async (lane: string) =>
      within(await screen.findByRole("region", { name: lane })).findByRole("button", {
        name: pickNamed("Priority of CORE-1"),
      });
    try {
      const own = await controlIn("P0 lane");
      act(() => own.focus());
      await user.keyboard(`{Enter}${keys}`);
      const moved = await controlIn("P3 lane");
      await waitFor(() => expect(moved).toHaveFocus());
      await act(async () => {
        save.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }));
      });
      const back = await controlIn("P0 lane");
      await act(() => new Promise((resolve) => setTimeout(resolve, 50)));
      expect(back, `Focus was ${boardFocus()}`).toHaveFocus();
      listIssues.mockResolvedValue([{ ...ownP0, last_seq: 2, priority: 1, resolved_priority: 1 }]);
      await act(() => queryClient.invalidateQueries());
      await controlIn("P1 lane");
      await act(() => new Promise((resolve) => setTimeout(resolve, 50)));
      expect(document.body, `Focus was ${boardFocus()}`).toHaveFocus();
    } finally {
      cleanup();
      patchIssue.mockRestore();
    }
  }
);

test("with lanes on, a card that a refused pick put back stays drawn with the focus when the reads after it take it out of its old lane before its own lane has it", async () => {
  const user = userEvent.setup();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(async () => ({ ...patched, priority: 0, resolved_priority: 0 }))
    .mockImplementation(() => save.promise);
  const { cleanup, listIssues, queryClient, requests } = renderBoard(
    {},
    undefined,
    [{ ...ownP0, priority: 3, resolved_priority: 3 }],
    "/projects/CORE",
    true,
    undefined,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  const ownLane = Promise.withResolvers<void>();
  const oldLanes = Promise.withResolvers<void>();
  const controlIn = async (lane: string) =>
    within(await screen.findByRole("region", { name: lane })).findByRole("button", {
      name: pickNamed("Priority of CORE-1"),
    });
  try {
    const own = await controlIn("P3 lane");
    listIssues.mockImplementation(async () => {
      await (requests.at(-1)?.get("priority") === "0" ? ownLane : oldLanes).promise;
      return [{ ...ownP0, last_seq: 2 }];
    });
    act(() => own.focus());
    await user.keyboard("{Enter}0");
    const top = await controlIn("P0 lane");
    await waitFor(() => expect(top).toHaveFocus());
    await user.keyboard("{Enter}3");
    const moved = await controlIn("P3 lane");
    await waitFor(() => expect(moved).toHaveFocus());
    await act(async () => {
      save.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }));
    });
    const back = await controlIn("P0 lane");
    await waitFor(() => expect(back, `Focus was ${boardFocus()}`).toHaveFocus());
    const reading = () =>
      new Set(
        queryClient
          .getQueryCache()
          .findAll({ queryKey: boardProjectKey("CORE"), fetchStatus: "fetching" })
          .map(({ queryKey }) => queryKey[5])
      );
    await waitFor(() => expect([...reading()]).toEqual(expect.arrayContaining([0, 3])));
    await act(async () => oldLanes.resolve());
    await waitFor(() => expect([...reading()]).toEqual([0]));
    expect(back, `Focus was ${boardFocus()}`).toHaveFocus();
    await act(async () => ownLane.resolve());
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(back, `Focus was ${boardFocus()}`).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

type LaneReads = "held" | "answered" | "failed";

async function pickIntoP0Lane(
  status: IssueSummary["status"],
  reads: { readonly oldLane: LaneReads; readonly newLane: LaneReads },
  beforePick?: (read: {
    readonly client: DispatchQueryClient;
    readonly fails: () => void;
  }) => Promise<void>
) {
  const low = issue({ key: "CORE-1", priority: 3, rank: "m", status, title: "Picked" });
  const top = issue({ key: "CORE-5", priority: 0, rank: "b", status, title: "Top" });
  const bottom = issue({ key: "CORE-6", priority: 0, rank: "z", status, title: "Bottom" });
  const level = (priority: 0 | 1 | 3) => ({ priority, resolved_priority: priority });
  let server: IssueSummary[] = [top, low, bottom];
  const first = Promise.withResolvers<void>();
  const later = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches()
    .mockImplementationOnce(async () => {
      await first.promise;
      server = [top, { ...low, ...level(0), last_seq: 2 }, bottom];
      return { ...patched, ...level(0), rank: "m", status };
    })
    .mockImplementation(() => later.promise);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { cleanup, listIssues, requests } = renderBoard(
    {},
    undefined,
    server,
    "/projects/CORE",
    true,
    undefined,
    client
  );
  const release = Promise.withResolvers<void>();
  const user = userEvent.setup();
  const lane = (name: string) => screen.getByRole("region", { name: `${name} lane` });
  const cards = (name: string) => articleLabels(lane(name)).map((label) => label?.split(" ")[0]);
  const card = (key: string) => screen.getByRole("article", { name: new RegExp(`^${key} `) });
  const control = () => screen.getByRole("button", { name: pickNamed("Priority of CORE-1") });
  await screen.findByRole("region", { name: "P3 lane" });
  await waitFor(() => expect(client.isFetching()).toBe(0));
  const reading = () =>
    client
      .getQueryCache()
      .findAll({ queryKey: boardProjectKey("CORE"), fetchStatus: "fetching" })
      .map(({ queryKey }) => queryKey[5]);
  const answersAs = (next: typeof reads) =>
    listIssues.mockImplementation(async () => {
      const asked = requests.at(-1)?.get("priority");
      const how = asked === "0" ? next.newLane : asked === "3" ? next.oldLane : "answered";
      if (how === "failed") throw new ApiError(500, { code: "BROKEN", error: "broken" });
      if (how === "held") await release.promise;
      return server;
    });
  await beforePick?.({
    client,
    fails: () => answersAs({ newLane: "failed", oldLane: "answered" }),
  });
  act(() => control().focus());
  await user.keyboard("{Enter}0");
  await waitFor(() => expect(cards("P0")).toEqual(["CORE-5", "CORE-1", "CORE-6"]));
  return {
    card,
    cards,
    client,
    async cleanup() {
      first.resolve();
      later.resolve({ ...patched, ...level(1), rank: "m", status });
      release.resolve();
      await waitFor(() => expect(client.isFetching()).toBe(0));
      cleanup();
      patch.mockRestore();
    },
    control,
    lane,
    async lands() {
      answersAs(reads);
      await act(async () => first.resolve());
      const held = [
        ...(reads.newLane === "held" ? [0] : []),
        ...(reads.oldLane === "held" ? [3] : []),
      ];
      await waitFor(() => expect([...new Set(reading())].sort()).toEqual(held));
      expect(cards("P0")).toEqual(["CORE-5", "CORE-1", "CORE-6"]);
    },
    lanesAnswer: () => act(async () => release.resolve()),
    async laterLands() {
      server = [top, { ...low, ...level(1), last_seq: 3 }, bottom];
      await act(async () => later.resolve({ ...patched, ...level(1), rank: "m", status }));
    },
    said: () => screen.getByRole("status", { name: "Board announcements" }).textContent,
    sent: () => patch.mock.calls.slice(1).map(([key, body]) => [key, body]),
    user,
  };
}

for (const newLane of ["held", "failed"] as const) {
  test(`a card picked from P3 into P0 takes another pick at once while the P0 lane's read is ${newLane}`, async () => {
    const board = await pickIntoP0Lane("todo", { newLane, oldLane: "answered" });
    try {
      await board.lands();
      act(() => board.control().focus());
      await board.user.keyboard("{Enter}1");
      await waitFor(() => expect(board.cards("P1")).toEqual(["CORE-1"]));
      expect(board.cards("P0")).toEqual(["CORE-5", "CORE-6"]);
      expect(board.control()).toHaveAccessibleName("Priority of CORE-1 P1");
      expect(board.sent()).toEqual([["CORE-1", { priority: 1 }]]);
      await board.laterLands();
      await waitFor(() => expect(board.cards("P1")).toEqual(["CORE-1"]));
      expect(board.cards("P0")).toEqual(["CORE-5", "CORE-6"]);
    } finally {
      await board.cleanup();
    }
  });
}

for (const [oldLane, when] of [
  ["answered", "while only the P0 lane is still read"],
  ["held", "before either lane has answered"],
] as const) {
  for (const [key, press, rank, order, place] of [
    ["CORE-5", "J", { after: "CORE-1", before: "CORE-6" }, ["CORE-1", "CORE-5", "CORE-6"], 2],
    ["CORE-6", "K", { after: "CORE-5", before: "CORE-1" }, ["CORE-5", "CORE-6", "CORE-1"], 2],
  ] as const) {
    test(`Shift+${press} on the neighbour of a card picked into P0 moves it by one place ${when}`, async () => {
      const board = await pickIntoP0Lane("todo", { newLane: "held", oldLane });
      try {
        await board.lands();
        act(() => board.card(key).focus());
        await board.user.keyboard(`{Shift>}${press}{/Shift}`);
        await waitFor(() => expect(board.sent()).toEqual([[key, { rank }]]));
        expect(board.cards("P0")).toEqual([...order]);
        expect(board.said()).toBe(`${key} → Todo, position ${place} of 3`);
      } finally {
        await board.cleanup();
      }
    });
  }

  test(`Shift+L closes a card picked into P0 from Retro ${when}`, async () => {
    const board = await pickIntoP0Lane("retro", { newLane: "held", oldLane });
    try {
      await board.lands();
      act(() => board.card("CORE-1").focus());
      await board.user.keyboard("{Shift>}L{/Shift}");
      await waitFor(() =>
        expect(board.sent()).toEqual([["CORE-1", expect.objectContaining({ status: "done" })]])
      );
      expect(board.said()).toBe("CORE-1 → Done, closed");
      expect(screen.queryByRole("article", { name: /^CORE-1 / })).toBeNull();
    } finally {
      await board.cleanup();
    }
  });
}

test("the line about a lane that could not be read stays from a pick into that lane until the lane is read", async () => {
  const line = "Could not load some board columns.";
  const board = await pickIntoP0Lane(
    "todo",
    { newLane: "held", oldLane: "held" },
    async ({ client, fails }) => {
      fails();
      const { queryKey } = boardPageQuery("CORE", {}, { lane: 0, status: "todo" });
      await act(() => client.invalidateQueries({ queryKey }));
      await screen.findByText(line);
    }
  );
  try {
    expect(screen.queryByText(line), "once the card is picked").not.toBeNull();
    await board.lands();
    expect(screen.queryByText(line), "once the pick is saved").not.toBeNull();
    await board.lanesAnswer();
    await waitFor(() => expect(screen.queryByText(line)).toBeNull());
  } finally {
    await board.cleanup();
  }
});

test("each lane counts a picked card once while the card stands in the lists of both", async () => {
  const board = await pickIntoP0Lane("todo", { newLane: "held", oldLane: "held" });
  const counts = () =>
    ["P0", "P1", "P2", "P3"].map((name) => {
      const heading = within(board.lane(name)).getByRole("heading", {
        name: new RegExp(`^${name}`),
      });
      return heading.textContent?.replace(name, "");
    });
  try {
    await board.lands();
    const held = [0, 3].map((lane) =>
      board.client
        .getQueryData<BoardPages>(
          boardPageQuery("CORE", {}, { lane: lane as 0 | 3, status: "todo" }).queryKey
        )
        ?.pages[0]?.items?.some(({ key }) => key === "CORE-1")
    );
    expect(held, "the card is kept in both lists").toEqual([true, true]);
    expect(counts()).toEqual(["3", "0", "0", "0"]);
  } finally {
    await board.cleanup();
  }
});

test("a card picked into P0 stays there for the keys when the P0 lane is read before the write has landed", async () => {
  const board = await pickIntoP0Lane("todo", { newLane: "answered", oldLane: "answered" });
  try {
    await act(() =>
      board.client.refetchQueries({
        queryKey: boardPageQuery("CORE", {}, { lane: 0, status: "todo" }).queryKey,
      })
    );
    expect(board.cards("P0")).toEqual(["CORE-5", "CORE-1", "CORE-6"]);
    act(() => board.card("CORE-5").focus());
    await board.user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() => expect(board.cards("P0")).toEqual(["CORE-1", "CORE-5", "CORE-6"]));
  } finally {
    await board.cleanup();
  }
});

for (const { press, later, todo, progress, rank } of [
  {
    press: "J",
    later: "CORE-2",
    todo: ["CORE-1", "CORE-3"],
    progress: ["CORE-2", "CORE-4"],
    rank: { after: "CORE-4" },
  },
  {
    press: "L",
    later: "CORE-2",
    todo: ["CORE-1", "CORE-3"],
    progress: ["CORE-2", "CORE-4"],
    rank: { after: "CORE-4" },
  },
  {
    press: "J",
    later: "CORE-1",
    todo: ["CORE-2", "CORE-3"],
    progress: ["CORE-1", "CORE-4"],
    rank: { after: "CORE-4" },
  },
]) {
  test(`a refused Shift+${press} on CORE-1 leaves ${later} in the column of its later Shift+L, for the board and for the keys`, async () => {
    const user = userEvent.setup();
    const first = Promise.withResolvers<Issue>();
    const second = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches()
      .mockImplementationOnce(() => first.promise)
      .mockImplementationOnce(() => second.promise);
    const { cleanup } = renderBoard({}, undefined, keyboardIssues);
    const moves = async (key: string, letter: string) => {
      act(() => screen.getByRole("article", { name: new RegExp(`^${key} `) }).focus());
      await user.keyboard(`{Shift>}${letter}{/Shift}`);
    };
    const cards = (name: string) =>
      articleLabels(screen.getByRole("region", { name })).map((label) => label?.split(" ")[0]);
    try {
      await screen.findByRole("article", { name: /^CORE-1 / });
      await moves("CORE-1", press);
      await moves(later, "L");
      await waitFor(() => expect(cards("In progress")).toContain(later));
      await act(async () => {
        first.reject(new ApiError(409, { code: "RANK_INPUT", error: "stale" }));
      });
      await screen.findByText(staleBoardMessage);
      expect(cards("Todo")).toEqual(todo);
      expect(cards("In progress")).toEqual(progress);
      await moves(later, "J");
      await act(async () => second.resolve(patched));
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(3));
      expect(patchIssue.mock.calls[2]?.slice(0, 2)).toEqual([later, { rank }]);
    } finally {
      second.resolve(patched);
      cleanup();
      patchIssue.mockRestore();
    }
  });
}

test("the line about a column that could not be read stays through a move in that column until the column is read", async () => {
  const line = "Could not load some board columns.";
  const user = userEvent.setup();
  const write = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => write.promise);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { cleanup, listIssues } = renderBoard(
    {},
    undefined,
    keyboardIssues,
    "/projects/CORE",
    undefined,
    undefined,
    client
  );
  try {
    const todo = await screen.findByRole("region", { name: "Todo" });
    await within(todo).findByRole("article", { name: "CORE-1 Alpha" });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    listIssues.mockImplementationOnce(async () => {
      throw new ApiError(500, { code: "BROKEN", error: "broken" });
    });
    await act(() =>
      client.invalidateQueries({
        queryKey: boardPageQuery("CORE", {}, { status: "todo" }).queryKey,
        exact: true,
      })
    );
    await screen.findByText(line);
    act(() => within(todo).getByRole("article", { name: "CORE-1 Alpha" }).focus());
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() =>
      expect(articleLabels(todo)).toEqual(["CORE-2 Bravo", "CORE-1 Alpha", "CORE-3 Charlie"])
    );
    expect(screen.queryByText(line), "while the move is out").not.toBeNull();
    await act(async () => write.resolve(patched));
    await waitFor(() => expect(screen.queryByText(line)).toBeNull());
  } finally {
    write.resolve(patched);
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a resolved-priority event moves the board card to P1 with its source and sends no write", async () => {
  const patchIssue = answerIssuePatches();
  const list = [priorityChild];
  const { cleanup, listIssues, queryClient } = renderBoard(
    {},
    undefined,
    list,
    "/projects/CORE",
    true
  );
  try {
    await screen.findByRole("article", { name: "CORE-1 Plan the work" });
    const laneSelector = 'section[aria-label$=" lane"]';
    const initialLane = priorityCard().closest(laneSelector)?.getAttribute("aria-label");
    const updated = { ...inheritedP0, resolved_priority: 1, last_seq: 2 } as const;
    const event: DispatchEvent = {
      type: "issue.updated",
      actor: { id: "alice", kind: "user" },
      created_at: "2026-09-13T01:00:00Z",
      id: 2,
      issue_key: "CORE-1",
      notify: false,
      payload: {
        ...patched,
        ...updated,
        labels: [],
        blocked_by: [],
        needs: [],
        external_links: [],
        claim: null,
        components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
        created_by: { id: "alice", kind: "user" },
        ancestors: ["ACME-1"],
        changed: ["resolved_priority"],
      },
      project: "CORE",
      seq: 2,
    };
    listIssues.mockResolvedValue([{ ...priorityChild, ...updated }]);
    listIssues.mockClear();
    await act(async () => {
      refreshQueries(queryClient, eventRefreshTargets(event, "alice"));
    });
    await waitFor(() => expect(listIssues, "board listing after the event").toHaveBeenCalled());
    await waitFor(() =>
      expect(
        priorityCard().closest(laneSelector)?.getAttribute("aria-label"),
        "board card's lane after the event"
      ).toBe("P1 lane")
    );
    expect(priorityCard(), "board badge after the event").toHaveTextContent("P1 · from ACME-1");
    expect(initialLane, "board card's lane before the event").toBe("P0 lane");
    expect(patchIssue, "board writes after the event").not.toHaveBeenCalled();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("with lanes on, the first roving key before anything is focused lands in the first lane's first cell, not flat cross-lane order", async () => {
  const user = userEvent.setup();
  const firstLaneIssues: IssueSummary[] = [
    issue({ key: "CORE-1", priority: 3, rank: "a", status: "todo", title: "P3 card" }),
    issue({ key: "CORE-2", priority: 0, rank: "b", status: "todo", title: "P0 card" }),
  ];
  const { cleanup } = renderBoard({}, undefined, firstLaneIssues, "/projects/CORE", true);
  try {
    const p0Lane = await screen.findByRole("region", { name: "P0 lane" });
    const p0Card = within(p0Lane).getByRole("article", { name: "CORE-2 P0 card" });
    await user.keyboard("j");
    expect(p0Card).toHaveFocus();
  } finally {
    cleanup();
  }
});

function articleLabels(region: HTMLElement): (string | null)[] {
  return within(region)
    .queryAllByRole("article")
    .map((node) => node.getAttribute("aria-label"));
}

const boardListKey = boardPageQuery("CORE", {}, { status: "todo" }).queryKey;

test("a board refetch already on the wire when a card moves is dropped: the card stays where it moved and keeps focus", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const patchIssue = patchInFlight();
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const bravo = within(board).getByRole("article", { name: "CORE-2 Bravo" });
    const inFlight = Promise.withResolvers<IssueSummary[]>();
    const readsBefore = listIssues.mock.calls.length;
    listIssues.mockImplementationOnce(() => inFlight.promise);
    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: boardListKey, exact: true });
    });
    await waitFor(() => expect(listIssues).toHaveBeenCalledTimes(readsBefore + 1));
    act(() => bravo.focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    await waitFor(() =>
      expect(articleLabels(inProgress)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"])
    );

    await act(async () => {
      inFlight.resolve(keyboardIssues);
    });
    await waitFor(() => expect(queryClient.getQueryState(boardListKey)?.fetchStatus).toBe("idle"));
    await tick(0);
    expect(articleLabels(inProgress)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"]);
    expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus();
  } finally {
    realClock();
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a board refetch asked for while a move is unanswered waits for the answer, then reads the moved board", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => answer.promise);
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const readsBefore = listIssues.mock.calls.length;
    const bravo = within(board).getByRole("article", { name: "CORE-2 Bravo" });
    act(() => bravo.focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    await waitFor(() =>
      expect(articleLabels(inProgress)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"])
    );
    expect(listIssues).toHaveBeenCalledTimes(readsBefore);

    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
    });
    expect(listIssues).toHaveBeenCalledTimes(readsBefore);
    expect(articleLabels(inProgress)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"]);

    listIssues.mockResolvedValue(
      keyboardIssues.map((entry) =>
        entry.key === "CORE-2" ? { ...entry, status: "in_progress" } : entry
      )
    );
    await act(async () => {
      answer.resolve({ ...patched, key: "CORE-2", status: "in_progress" });
    });
    await waitFor(() => expect(listIssues.mock.calls.length).toBeGreaterThan(readsBefore));
    await waitFor(() => expect(queryClient.getQueryState(boardListKey)?.fetchStatus).toBe("idle"));
    expect(articleLabels(inProgress)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"]);
    expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a card a refetch takes away from under the focus hands it to no other card", async () => {
  const { list: listIssues } = answerBoardReads(keyboardIssues);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <main>
            <IssueBoard project="CORE" />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const bravo = within(board).getByRole("article", { name: "CORE-2 Bravo" });
    focusTitleLink(bravo, "CORE-2");

    listIssues.mockResolvedValue(keyboardIssues.filter((entry) => entry.key !== "CORE-2"));
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: boardListKey });
    });
    await waitFor(() => expect(bravo).not.toBeInTheDocument());
    await afterFrameAndTasks();

    expect(document.activeElement?.closest("[data-board-card]") ?? null).toBeNull();
    expect(within(board).getByRole("article", { name: "CORE-3 Charlie" })).toBeInTheDocument();
  } finally {
    view.unmount();
    listIssues.mockRestore();
    getMyState.mockRestore();
  }
});

test("j/k/h/l rove real focus over cards, columns and rails", async () => {
  const user = userEvent.setup();
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
    const bravo = within(board).getByRole("article", { name: "CORE-2 Bravo" });
    const delta = within(board).getByRole("article", { name: "CORE-4 Delta" });
    await user.keyboard("j");
    expect(alpha).toHaveFocus();
    await user.keyboard("j");
    expect(bravo).toHaveFocus();
    await user.keyboard("{ArrowUp}");
    expect(alpha).toHaveFocus();
    await user.keyboard("l");
    expect(delta).toHaveFocus();
    await user.keyboard("l");
    expect(within(board).getByRole("region", { name: "Testing" })).toHaveFocus();
    await user.keyboard("h");
    expect(delta).toHaveFocus();
    for (const _ of ["testing", "needs_review", "retro", "done"]) {
      await user.keyboard("l");
    }
    const doneRail = within(board).getByRole("region", { name: "Done (collapsed)" });
    expect(doneRail).toHaveFocus();
    await user.keyboard("l");
    expect(doneRail).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(document.body).toHaveFocus();
    await user.keyboard("k");
    expect(delta).toHaveFocus();
  } finally {
    cleanup();
  }
});

test("Enter and o open the focused card once, p focuses its priority list's trigger, Escape returns to the card and then out", async () => {
  const user = userEvent.setup();
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
    const link = within(alpha).getByRole("link");
    let clicks = 0;
    link.addEventListener("click", () => (clicks += 1));
    act(() => alpha.focus());

    await user.keyboard("p");
    const priority = within(alpha).getByRole("button", { name: pickNamed("Priority of CORE-1") });
    expect(priority).toHaveFocus();
    await user.keyboard("j");
    const search = screen.getByRole("combobox", { name: "Search priorities" });
    expect(search).toHaveFocus();
    expect(search).toHaveValue("j");
    await user.keyboard("{Escape}");
    expect(priority).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(alpha).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(document.body).toHaveFocus();

    act(() => alpha.focus());
    await user.keyboard("{Enter}");
    expect(clicks).toBe(1);
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1");
  } finally {
    cleanup();
  }
});

// If this test fails because it is brittle, delete it.
test("Space on a focused card lifts nothing, and the card's instructions name the registry keys, not dnd-kit's grammar", async () => {
  const user = userEvent.setup();
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
    act(() => alpha.focus());
    await user.keyboard("[Space]");
    await user.keyboard("{ArrowDown}");
    await user.keyboard("[Space]");
    await act(async () => {});
    expect(patchIssue).not.toHaveBeenCalled();
    expect(board.querySelector(".opacity-50")).toBeNull();
    const describedBy = alpha.getAttribute("aria-describedby");
    expect(describedBy).not.toBeNull();
    const instructions = document.getElementById(describedBy as string)?.textContent ?? "";
    expect(instructions).toContain("Shift with J, K, H or L");
    expect(instructions).not.toContain("space bar");
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

async function dropInPlace(card: HTMLElement): Promise<void> {
  await act(async () => {
    // fixed sequence that never lifts the card.
    fireEvent.mouseDown(card, { button: 0, clientX: 10, clientY: 10 });
  });
  await act(async () => {
    // The move that lifts the card: user-event sends no mousemove of its own.
    fireEvent.mouseMove(document, { clientX: 10, clientY: 40 });
  });
  expect(card.className).toContain("opacity-50");
  await act(async () => {
    // The release that drops it, the other half of a gesture user-event cannot drive.
    fireEvent.mouseUp(document, { clientX: 10, clientY: 40 });
  });
}

async function droppedCard(): Promise<HTMLElement> {
  return within(await screen.findByRole("region", { name: "Project board" })).getByRole("article", {
    name: "CORE-1 Alpha",
  });
}

async function pastDndKitClickGuard(): Promise<void> {
  await tick(80);
}

test("the click that trails a drop never follows the card's link, however late it arrives", async () => {
  jest.useFakeTimers();
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    await dropInPlace(within(board).getByRole("article", { name: "CORE-1 Alpha" }));
    const link = within(await droppedCard()).getByRole("link");
    const now = spyOn(performance, "now").mockReturnValue(performance.now() + 1000);
    let trailingFollowed = true;
    try {
      await act(async () => {
        // The assertion reads fireEvent's boolean: whether the click was cancelled.
        trailingFollowed = fireEvent.click(link, { button: 0 });
      });
    } finally {
      now.mockRestore();
    }
    expect(trailingFollowed).toBe(false);
    expect(screen.getByTestId("current-route").textContent).toBe("/projects/CORE");
  } finally {
    await pastDndKitClickGuard();
    realClock();
    cleanup();
    patchIssue.mockRestore();
  }
});

for (const leaves of [false, true]) {
  test(`a refused drag restores its card and follows only the focus it still holds (the reader ${leaves ? "moves to another card" : "stays on the moved card"})`, async () => {
    const refusal = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
    const { cleanup } = renderBoard({}, undefined, keyboardIssues);
    const restoreRemoval = blurOnRemoval();
    let restoreRects: (() => void) | undefined;
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      const card = within(board).getByRole("article", { name: "CORE-2 Bravo" });
      const target = within(board).getByRole("region", { name: "In progress" });
      const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
        this: Element
      ) {
        if (this === card) return new DOMRect(10, 10, 50, 50);
        if (this === target) return new DOMRect(100, 0, 100, 200);
        return new DOMRect();
      });
      restoreRects = () => rect.mockRestore();
      jest.useFakeTimers();
      try {
        act(() => card.focus());
        const pointer = userOnFakeClock();
        await pointer.pointer({
          keys: "[MouseLeft>]",
          target: card,
          coords: { clientX: 20, clientY: 20 },
        });
        await pointer.pointer({ target: card, coords: { clientX: 30, clientY: 20 } });
        await pointer.pointer({ target, coords: { clientX: 150, clientY: 20 } });
        expect(card.className).toContain("opacity-50");
        await pointer.pointer({
          keys: "[/MouseLeft]",
          target,
          coords: { clientX: 150, clientY: 20 },
        });
      } finally {
        await pastDndKitClickGuard();
        realClock();
      }
      await waitFor(() =>
        expect(within(target).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
      );
      expect(within(board).getByRole("status", { name: "Board announcements" }).textContent).toBe(
        ""
      );
      const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
      if (leaves) act(() => alpha.focus());
      await act(async () => {
        refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "Move refused" }));
      });
      const todo = within(board).getByRole("region", { name: "Todo" });
      const restored = await within(todo).findByRole("article", { name: "CORE-2 Bravo" });
      await afterFrameAndTasks();
      expect(leaves ? alpha : restored).toHaveFocus();
    } finally {
      restoreRects?.();
      restoreRemoval();
      cleanup();
      patchIssue.mockRestore();
    }
  });
}

test("a drop that draws no click leaves the next press on the board working", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    await dropInPlace(within(board).getByRole("article", { name: "CORE-1 Alpha" }));
    const card = await droppedCard();
    await pastDndKitClickGuard();
    act(() => card.focus());
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1");
  } finally {
    realClock();
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a drag cancelled with Escape keeps its own release off the card's link", async () => {
  jest.useFakeTimers();
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
    await act(async () => {
      // The press that starts a dnd-kit drag, as in `dropInPlace` above.
      fireEvent.mouseDown(alpha, { button: 0, clientX: 10, clientY: 10 });
    });
    await act(async () => {
      // The move that lifts the card: user-event sends no mousemove of its own.
      fireEvent.mouseMove(document, { clientX: 10, clientY: 40 });
    });
    await act(async () => {
      // key is one step of the mouse drag above, which user-event cannot drive.
      fireEvent.keyDown(document, { code: "Escape", key: "Escape" });
    });
    await act(async () => {
      // The release of that same drag, with the button still down.
      fireEvent.mouseUp(document, { clientX: 10, clientY: 40 });
    });
    expect(board.querySelector(".opacity-50")).toBeNull();
    let followed = true;
    await act(async () => {
      // The assertion reads fireEvent's boolean: whether the click was cancelled.
      followed = fireEvent.click(within(await droppedCard()).getByRole("link"), { button: 0 });
    });
    expect(followed).toBe(false);
    expect(screen.getByTestId("current-route").textContent).toBe("/projects/CORE");
  } finally {
    await pastDndKitClickGuard();
    realClock();
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a pointer press on a card after a drop that drew no click follows its link", async () => {
  jest.useFakeTimers();
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    await dropInPlace(within(board).getByRole("article", { name: "CORE-1 Alpha" }));
    const link = within(await droppedCard()).getByRole("link");
    await pastDndKitClickGuard();
    await act(async () => {
      // pointer sequence would not reproduce.
      fireEvent.pointerDown(link, { button: 0 });
      // Its trailing click, in the same task: user-event's click would re-send the press.
      fireEvent.click(link, { button: 0 });
    });
    expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-1");
  } finally {
    realClock();
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a drop's mark never cancels a click outside the board", async () => {
  jest.useFakeTimers();
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  const elsewhere = document.createElement("a");
  elsewhere.href = "/issues/CORE-2";
  document.body.append(elsewhere);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    await dropInPlace(within(board).getByRole("article", { name: "CORE-1 Alpha" }));
    let followed = false;
    await act(async () => {
      // The assertion reads fireEvent's boolean: whether the click was cancelled.
      followed = fireEvent.click(elsewhere, { button: 0 });
    });
    expect(followed).toBe(true);
  } finally {
    await pastDndKitClickGuard();
    realClock();
    elsewhere.remove();
    cleanup();
    patchIssue.mockRestore();
  }
});

test("the control row's search hides board cards, counts the visible column, and drags name visible neighbours", async () => {
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup } = renderBoard({}, undefined, keyboardIssues, "/projects/CORE?q=h");
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const todo = within(board).getByRole("region", { name: "Todo" });
    await waitFor(() =>
      expect(
        within(todo)
          .getAllByRole("article")
          .map((node) => node.getAttribute("aria-label"))
      ).toEqual(["CORE-1 Alpha", "CORE-3 Charlie"])
    );
    expect(within(board).queryByRole("article", { name: "CORE-2 Bravo" })).not.toBeInTheDocument();
    expect(within(todo).getByTestId("board-column-header")).toHaveTextContent("2");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    expect(within(inProgress).queryAllByRole("article")).toHaveLength(0);
    expect(within(inProgress).getByTestId("board-column-header")).toHaveTextContent("0");

    const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
    act(() => alpha.focus());
    await user.keyboard("{Shift>}J{/Shift}");
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { rank: { after: "CORE-3" } }, keyedAttempt);
    expect(within(board).getByRole("status", { name: "Board announcements" }).textContent).toBe(
      "CORE-1 → Todo, position 2 of 2"
    );
    await waitFor(() =>
      expect(
        within(todo)
          .getAllByRole("article")
          .map((node) => node.getAttribute("aria-label"))
      ).toEqual(["CORE-3 Charlie", "CORE-1 Alpha"])
    );
    expect(within(board).queryByRole("article", { name: "CORE-2 Bravo" })).not.toBeInTheDocument();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a labelled move writes the rendered list, names its neighbours, and refetches both lists", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const labels = ["keep"] as const;
  const labelledKey = ["issues", "project", "CORE", "labels", labels] as const;
  const baseKey = ["issues", "project", "CORE"] as const;
  const alpha = issue({ key: "CORE-1", labels: ["keep"], rank: "a", status: "todo" });
  const bravo = issue({ key: "CORE-2", rank: "b", status: "todo" });
  const charlie = issue({ key: "CORE-3", labels: ["keep"], rank: "c", status: "todo" });
  const delta = issue({ key: "CORE-4", labels: ["keep"], rank: "d", status: "todo" });
  queryClient.setQueryData(labelledKey, [alpha, charlie, delta]);
  queryClient.setQueryData(baseKey, [alpha, bravo, charlie, delta]);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient, labels);
  try {
    await act(() => hook.result.current.moveCard("CORE-4", "todo", 1));
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-4",
      {
        rank: { after: "CORE-1", before: "CORE-3" },
      },
      keyedAttempt
    );
    expect(
      queryClient.getQueryData<IssueSummary[]>(labelledKey)?.map((entry) => entry.key)
    ).toEqual(["CORE-1", "CORE-4", "CORE-3"]);
    expect(queryClient.getQueryState(labelledKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(baseKey)?.isInvalidated).toBe(true);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

function LocationSearch(): ReactNode {
  return <output data-testid="location-search">{useLocation().search}</output>;
}

async function openFilters(): Promise<void> {
  const user = userEvent.setup();
  const disclosure = await screen.findByRole("button", { name: /^Filter( · \d+)?$/ });
  if (disclosure.getAttribute("aria-expanded") === "false") {
    await user.click(disclosure);
  }
}

async function pickOption(picker: "Labels", option: string): Promise<void> {
  const user = userEvent.setup();
  const trigger = screen.getByRole("button", {
    name: `Filter by ${picker === "Labels" ? "label" : picker}`,
  });
  if (trigger.getAttribute("aria-expanded") === "false") {
    await user.click(trigger);
  }
  await user.click(await screen.findByRole("option", { name: option }));
}

async function setFlag(label: string, choice: "Any" | "Only"): Promise<void> {
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: `Filter by ${label.toLowerCase()}` }));
  await user.click(
    within(screen.getByRole("listbox", { name: `${label} options` })).getByRole("option", {
      name: choice,
    })
  );
}

function renderControlRow(
  list: IssueSummary[],
  state: UserState = {},
  initialEntry = "/projects/CORE",
  login = "alice"
) {
  const { list: listIssues } = answerBoardReads(list, state);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue(state);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { kind: "user", login });
  const view = render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueBoard project="CORE" showEdges />
          <LocationSearch />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { getMyState, listIssues, view };
}

test("Needs you keeps only issues with open asks and lives in the URL", async () => {
  const { getMyState, listIssues, view } = renderControlRow([
    issue({ key: "CORE-1", open_asks: 1, title: "Answer me" }),
    issue({ key: "CORE-2", title: "Quiet" }),
  ]);

  try {
    await screen.findByText("Answer me");
    await openFilters();
    await setFlag("Needs you", "Only");
    expect(screen.getByRole("button", { name: "Filter by needs you" }).textContent).toBe(
      "Needs youOnly"
    );
    expect(screen.getByText("Answer me")).toBeTruthy();
    expect(screen.queryByText("Quiet")).not.toBeInTheDocument();
    expect(screen.getByTestId("location-search").textContent).toBe("?needs-you=1");
    await setFlag("Needs you", "Any");
    expect(screen.getByTestId("location-search").textContent).toBe("");
    expect(await screen.findByText("Quiet")).toBeTruthy();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
  }
});

test("Unread keeps only issues with events past last_read_seq and lives in the URL", async () => {
  const { getMyState, listIssues, view } = renderControlRow(
    [
      issue({ key: "CORE-1", last_seq: 4, title: "Unread" }),
      issue({ key: "CORE-2", last_seq: 3, title: "Read" }),
    ],
    {
      "CORE-1": { dismissed: [], last_read_seq: 3, pinned: false, seq: 0 },
      "CORE-2": { dismissed: [], last_read_seq: 3, pinned: false, seq: 0 },
    }
  );

  try {
    await screen.findByRole("link", { name: /CORE-1.*Unread/ });
    await openFilters();
    await setFlag("Unread", "Only");
    expect(screen.getByRole("link", { name: /CORE-1.*Unread/ })).toBeTruthy();
    expect(screen.queryByText("Read")).not.toBeInTheDocument();
    expect(screen.getByTestId("location-search").textContent).toBe("?unread=1");
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
  }
});

test("Roots keeps only issues with no parent, counts on the trigger, and lives in the URL", async () => {
  const { getMyState, listIssues, view } = renderControlRow([
    issue({ key: "CORE-1", title: "Root" }),
    issue({ key: "CORE-2", parent: "CORE-1", title: "Child" }),
  ]);
  const roots = () => screen.getByRole("button", { name: "Filter by roots" });
  try {
    await screen.findByText("Child");
    await openFilters();
    expect(roots().textContent).toBe("RootsAny");
    await setFlag("Roots", "Only");
    expect(roots().textContent).toBe("RootsOnly");
    expect(screen.getByText("Root")).toBeTruthy();
    expect(screen.queryByText("Child")).not.toBeInTheDocument();
    expect(screen.getByTestId("location-search").textContent).toBe("?roots=1");
    expect(screen.getByRole("button", { name: "Filter · 1" })).toBeTruthy();

    await setFlag("Roots", "Any");
    expect(roots().textContent).toBe("RootsAny");
    expect(screen.getByTestId("location-search").textContent).toBe("");
    expect(await screen.findByText("Child")).toBeTruthy();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
  }
});

test("label picks send every selection to the API and retain only AND matches", async () => {
  const { getMyState, listIssues, view } = renderControlRow([
    issue({ key: "CORE-1", labels: ["frontend", "api"], title: "Navigation" }),
    issue({ key: "CORE-2", labels: ["frontend", "docs"], title: "Guidance" }),
    issue({ key: "CORE-3", labels: ["backend", "docs"], title: "Endpoint" }),
  ]);

  try {
    await screen.findByText("Navigation");
    await openFilters();
    await pickOption("Labels", "frontend");
    await waitFor(() =>
      expect(listIssues).toHaveBeenCalledWith({ label: ["frontend"], project: "CORE" })
    );
    await pickOption("Labels", "docs");
    await waitFor(() =>
      expect(listIssues).toHaveBeenCalledWith({ label: ["frontend", "docs"], project: "CORE" })
    );
    expect(await screen.findByText("Guidance")).toBeTruthy();
    expect(screen.queryByText("Navigation")).not.toBeInTheDocument();
    expect(screen.queryByText("Endpoint")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
  }
});

test("restores every filter from the URL and writes changes back to it", async () => {
  const user = userEvent.setup();
  const { getMyState, listIssues, view } = renderControlRow(
    [
      issue({ key: "CORE-1", labels: ["docs"], title: "Guidance" }),
      issue({ key: "CORE-2", labels: ["frontend"], title: "Navigation" }),
    ],
    {},
    "/projects/CORE?label=docs"
  );

  try {
    await screen.findByText("Guidance");
    await openFilters();
    await waitFor(() =>
      expect(listIssues).toHaveBeenCalledWith({ label: ["docs"], project: "CORE" })
    );
    const labels = screen.getByRole("button", { name: "Filter by label" });
    expect(labels.textContent).toBe("Labelsdocs");
    await user.click(labels);
    expect(screen.getByRole("option", { name: "docs" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByTestId("location-search").textContent).toBe("?label=docs");

    await pickOption("Labels", "frontend");
    await waitFor(() =>
      expect(listIssues).toHaveBeenCalledWith({ label: ["docs", "frontend"], project: "CORE" })
    );
    expect(screen.getByTestId("location-search").textContent).toBe("?label=docs&label=frontend");

    await user.click(screen.getByRole("searchbox", { name: "Search issues" }));
    await user.paste("guid");
    expect(screen.getByTestId("location-search").textContent).toBe(
      "?label=docs&label=frontend&q=guid"
    );
    expect(screen.getByRole("button", { name: "Filter · 3" })).toBeTruthy();
    await user.clear(screen.getByRole("searchbox", { name: "Search issues" }));

    await openFilters();
    await user.click(screen.getByRole("button", { name: "Filter by label" }));
    await user.click(screen.getByRole("button", { name: "Clear labels" }));
    expect(screen.getByTestId("location-search").textContent).toBe("");
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

// If this test fails because it is brittle, delete it.
test("collapses filter controls by default and retains the disclosure preference per login", async () => {
  const user = userEvent.setup();
  window.localStorage.clear();
  const { getMyState, listIssues, view } = renderControlRow([issue({ title: "Core work" })]);

  try {
    await screen.findByText("Core work");
    const disclosure = screen.getByRole("button", { name: "Filter" });
    expect(disclosure).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: "Filter by label" })).not.toBeInTheDocument();

    await user.click(disclosure);
    await setFlag("Needs you", "Only");
    expect(screen.getByRole("button", { name: "Filter · 1" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    await user.click(screen.getByRole("button", { name: "Filter · 1" }));
    expect(
      window.localStorage.getItem(userPreferenceStorageKey("alice", "project.issue-filters"))
    ).toBe("collapsed");
    await openFilters();
    await setFlag("Needs you", "Any");
    expect(screen.getByRole("button", { name: "Filter" })).toBeTruthy();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

test("collapses a saved filter disclosure when no filters are active", async () => {
  window.localStorage.setItem(
    userPreferenceStorageKey("alice", "project.issue-filters"),
    "expanded"
  );
  const { getMyState, listIssues, view } = renderControlRow([issue({ title: "Core work" })]);

  try {
    await screen.findByText("Core work");
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Filter" })).toHaveAttribute(
        "aria-expanded",
        "false"
      )
    );
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

const PANEL_CHOICE = userPreferenceStorageKey("alice", "project.issue-filters");

test("a panel the stored choice opens as the Board loads takes no focus, and a press opens it into the focus", async () => {
  const user = userEvent.setup();
  window.localStorage.clear();
  const { getMyState, listIssues, view } = renderControlRow(
    [issue({ labels: ["bug"], title: "Core work" })],
    {},
    "/projects/CORE?label=bug"
  );

  try {
    await screen.findByText("Core work");
    const trigger = screen.getByRole("button", { name: "Filter · 1" });
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    const panel = screen.getByRole("dialog", { name: "Filter" });
    expect(within(panel).getByRole("button", { name: "Filter by label" })).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBeNull();

    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("collapsed");
    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("expanded");
    expect(
      within(screen.getByRole("dialog", { name: "Filter" })).getByRole("button", {
        name: "Filter by label",
      })
    ).toHaveFocus();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

// If this test fails because it is brittle, delete it.
test("the trigger's press either way, Escape and a press outside that closes the panel each write the stored choice", async () => {
  const user = userEvent.setup();
  window.localStorage.clear();
  const { getMyState, listIssues, view } = renderControlRow([issue({ title: "Core work" })]);

  try {
    await screen.findByText("Core work");
    const trigger = screen.getByRole("button", { name: "Filter" });
    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("expanded");
    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("collapsed");

    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("expanded");
    await user.keyboard("{Escape}");
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("collapsed");

    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("expanded");
    await user.click(screen.getByRole("searchbox", { name: "Search issues" }));
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("collapsed");
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

// If this test fails because it is brittle, delete it.
test.each(lateEndings)(
  "a move %s says it may have been made, not that it failed",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const queryKey = ["issues", "project", "CORE"] as const;
    queryClient.setQueryData(queryKey, issues);
    const patchIssue = answerIssuePatches().mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
    );
    const listIssues = spyOn(api, "listIssues").mockResolvedValue(issues);
    const hook = renderMoves(queryClient);
    try {
      let moved: Promise<void> | undefined;
      act(() => {
        moved = hook.result.current.moveCard("CORE-1", "todo", 1);
      });
      await end(queryClient, patchIssue);
      await act(async () => moved);
      expect(hook.result.current.error).toBe(
        stoppedWriteNote("the move of CORE-1", "made", {
          anew: "The board is read again from Dispatch, and moving the card again sends a new move.",
          stopped,
        })
      );
    } finally {
      realClock();
      hook.unmount();
      queryClient.clear();
      patchIssue.mockRestore();
      listIssues.mockRestore();
    }
  }
);

const parentCard = issue({
  key: "CORE-1",
  progress: { children: { done: 0, total: 1 }, tasks: null },
  rank: "a",
  status: "retro",
  title: "Parent",
});

const parentIssues: IssueSummary[] = [
  parentCard,
  issue({ key: "CORE-2", rank: "b", status: "retro", title: "Bravo" }),
  issue({ key: "CORE-3", rank: "c", status: "done", title: "Charlie" }),
];

test.each([
  [409, "ISSUE_CHECKS_NOT_PASSING", "The deployment check did not pass."],
  [503, "ISSUE_CHECKS_UNREADABLE", "Dispatch could not read the deployment check."],
] as const)(
  "a board close refused with %i %s puts the card back and shows the server's message",
  async (status, code, message) => {
    const user = userEvent.setup();
    const refusal = Promise.withResolvers<void>();
    const refresh = Promise.withResolvers<IssueSummary[]>();
    const fetch = globalThis.fetch;
    const patches: unknown[] = [];
    const fetched = spyOn(globalThis, "fetch").mockImplementation((async (input, init) => {
      if (String(input) === "/api/v1/issues/CORE-2" && init?.method === "PATCH") {
        patches.push(JSON.parse(String(init.body)));
        await refusal.promise;
        return Response.json({ code, error: message }, { status });
      }
      return fetch(input, init);
    }) as typeof globalThis.fetch);
    const { cleanup, listIssues } = renderBoard({}, true, parentIssues);
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      const retro = within(board).getByRole("region", { name: "Retro" });
      const done = within(board).getByRole("region", { name: "Done" });
      listIssues.mockReturnValue(refresh.promise);
      act(() => within(retro).getByRole("article", { name: "CORE-2 Bravo" }).focus());
      await user.keyboard("{Shift>}L{/Shift}");
      expect(
        await within(done).findByRole("article", { name: "CORE-2 Bravo" })
      ).toBeInTheDocument();
      await waitFor(() =>
        expect(patches).toEqual([{ rank: { before: "CORE-3" }, status: "done" }])
      );

      await act(async () => {
        refusal.resolve();
      });
      expect((await within(board).findByRole("alert")).textContent).toBe(message);
      await waitFor(() => {
        expect(within(retro).getByRole("article", { name: "CORE-2 Bravo" })).toBeInTheDocument();
        expect(within(done).queryByRole("article", { name: "CORE-2 Bravo" })).toBeNull();
      });
      expect(patches).toHaveLength(1);
    } finally {
      cleanup();
      refresh.resolve(parentIssues);
      fetched.mockRestore();
    }
  }
);

function statusChangeOf(input: { dry_run?: boolean; include_children?: boolean }): string {
  const option = input.include_children === true ? "include_children" : "another option";
  return `${input.dry_run === true ? "dry run" : "write"} with ${option}`;
}

function answerTheQuestion(write: () => Promise<StatusChangeAnswer>, held?: Promise<void>) {
  return answerStatusChanges().mockImplementation(async (_key, input) => {
    if (input.dry_run !== true) return write();
    if (input.include_children === true) return fixtureAnswer("dry-run");
    if (input.unlink_children === true) return new Promise<StatusChangeAnswer>(() => {});
    if (held !== undefined) await held;
    throw fixtureRefusal("conflict");
  });
}

test("board: checking - a second drop while the first is checking waits behind it in the board's one move scope", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const dryRun = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    let first: Promise<void> = Promise.resolve();
    let second: Promise<void> = Promise.resolve();
    await act(async () => {
      first = hook.result.current.moveCard("CORE-1", "done", 0);
      second = hook.result.current.moveCard("CORE-2", "done", 0);
      await settle();
    });
    expect(statusChanges).toHaveBeenCalledTimes(1);
    const statusOf = (key: string) =>
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === key)
        ?.status;
    expect(statusOf("CORE-1")).toBe("retro");
    expect(statusOf("CORE-2")).toBe("done");
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      dryRun.resolve(fixtureAnswer("dry-run"));
      await first;
      await second;
    });
    expect(patchIssue.mock.calls.map(([key, input]) => [key, input.status])).toEqual([
      ["CORE-1", "done"],
      ["CORE-2", "done"],
    ]);
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

function AnotherDialog(): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: () => {}, open: true });
  return (
    <div aria-label="Another dialog" ref={dialog.containerRef} role="dialog">
      <button type="button">In another dialog</button>
    </div>
  );
}

for (const reader of [
  "put the focus on the card's own link",
  "moved on",
  "put the focus on the body",
  "opened another dialog and put the focus on the body",
] as const) {
  test(`board: checking - focus follows a checked keyboard move only while it stands in the card the press moved (the reader ${reader})`, async () => {
    const user = userEvent.setup();
    const dryRun = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
    const patchIssue = patchInFlight();
    const { cleanup } = renderBoard({}, true, parentIssues);
    let closeAnother: (() => void) | undefined;
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      const pressed = within(board).getByRole("article", { name: "CORE-1 Parent" });
      act(() => pressed.focus());
      await user.keyboard("{Shift>}L{/Shift}");
      await waitFor(() => expect(statusChanges).toHaveBeenCalledTimes(1));
      const bravo = within(board).getByRole("article", { name: "CORE-2 Bravo" });
      if (reader === "moved on") {
        await user.keyboard("j");
        expect(bravo).toHaveFocus();
      }
      if (reader === "put the focus on the card's own link") {
        expect(focusTitleLink(pressed, "CORE-1")).toHaveFocus();
      }
      if (reader === "put the focus on the body") {
        act(() => pressed.blur());
        expect(document.body).toHaveFocus();
      }
      if (reader === "opened another dialog and put the focus on the body") {
        closeAnother = render(<AnotherDialog />).unmount;
        await afterFrameAndTasks();
        const control = screen.getByRole("button", { name: "In another dialog" });
        expect(control).toHaveFocus();
        act(() => control.blur());
        expect(document.body).toHaveFocus();
      }
      await act(async () => {
        dryRun.resolve(fixtureAnswer("dry-run"));
        await settle();
      });
      const doneColumn = within(board).getByRole("region", { hidden: true, name: "Done" });
      await waitFor(() =>
        expect(
          within(doneColumn).getByRole("article", { hidden: true, name: "CORE-1 Parent" })
        ).toBeDefined()
      );
      expect(pressed).not.toBeInTheDocument();
      await afterFrameAndTasks();
      const kept = {
        "moved on": bravo,
        "opened another dialog and put the focus on the body": document.body,
        "put the focus on the body": document.body,
        "put the focus on the card's own link": within(doneColumn).getByRole("article", {
          hidden: true,
          name: "CORE-1 Parent",
        }),
      };
      expect(kept[reader]).toHaveFocus();
    } finally {
      closeAnother?.();
      cleanup();
      patchIssue.mockRestore();
      statusChanges.mockRestore();
    }
  });
}

for (const second of ["the same card", "another card"] as const) {
  test(`board: checking - a second Shift+L on ${second} while the first move's dry run is out leaves the focus on the card pressed last`, async () => {
    const user = userEvent.setup();
    const dryRun = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerStatusChanges()
      .mockImplementationOnce(() => dryRun.promise)
      .mockImplementation(async () => fixtureAnswer("dry-run"));
    const patchIssue = answerIssuePatches();
    const { cleanup, listIssues, queryClient } = renderBoard({}, true, parentIssues);
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      listIssues.mockImplementation(async () =>
        parentIssues.map((entry) =>
          entry.key === "CORE-1" || (second === "another card" && entry.key === "CORE-2")
            ? { ...entry, status: "done" as const }
            : entry
        )
      );
      act(() => within(board).getByRole("article", { name: "CORE-1 Parent" }).focus());
      await user.keyboard("{Shift>}L{/Shift}");
      await waitFor(() => expect(statusChanges).toHaveBeenCalledTimes(1));
      if (second === "another card") await user.keyboard("j");
      await user.keyboard("{Shift>}L{/Shift}");
      await act(async () => {
        dryRun.resolve(fixtureAnswer("dry-run"));
        await settle();
      });
      const done = within(board).getByRole("region", { name: "Done" });
      await waitFor(() =>
        expect(within(done).getByRole("article", { name: "CORE-1 Parent" })).toBeDefined()
      );
      await afterFrameAndTasks();
      const pressedLast =
        second === "the same card" ? "CORE-1 Parent in done" : "CORE-2 Bravo in done";
      expect(boardFocus()).toBe(pressedLast);
      await waitFor(() => expect(queryClient.isMutating() + queryClient.isFetching()).toBe(0));
      await act(async () => {
        await afterFrameAndTasks();
      });
      expect(boardFocus()).toBe(pressedLast);
    } finally {
      cleanup();
      patchIssue.mockRestore();
      statusChanges.mockRestore();
    }
  });
}

function boardFocus(): string {
  const focused = document.activeElement;
  if (!(focused instanceof HTMLElement) || focused === document.body) return "the body";
  const column = focused.closest<HTMLElement>("[data-board-column]")?.dataset.boardColumn;
  const name = focused.getAttribute("aria-label") ?? focused.textContent?.trim() ?? focused.tagName;
  return column === undefined ? name : `${name} in ${column}`;
}

function blurOnRemoval(): () => void {
  const remove = Node.prototype.removeChild;
  const removal = spyOn(Node.prototype, "removeChild").mockImplementation(function <T extends Node>(
    this: Node,
    child: T
  ): T {
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && child.contains(focused)) focused.blur();
    return remove.call(this, child) as T;
  });
  return () => removal.mockRestore();
}

test("Move them with it hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => answer.promise);
  const patch = patchInFlight();
  const { cleanup } = renderBoard({}, true, parentIssues);
  const stopFixup = emulateChromiumFocusFixup();
  const board = await screen.findByRole("region", { name: "Project board" });
  const card = within(board).getByRole("article", { name: "CORE-1 Parent" });
  const target = within(board).getByRole("region", { name: "Done" });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this === card) return new DOMRect(10, 10, 50, 50);
    if (this === target) return new DOMRect(100, 0, 100, 200);
    return new DOMRect();
  });
  try {
    jest.useFakeTimers();
    try {
      act(() => card.focus());
      const pointer = userOnFakeClock();
      await pointer.pointer({
        keys: "[MouseLeft>]",
        target: card,
        coords: { clientX: 20, clientY: 20 },
      });
      await pointer.pointer({ target: card, coords: { clientX: 30, clientY: 20 } });
      await pointer.pointer({ target, coords: { clientX: 150, clientY: 20 } });
      expect(card.className).toContain("opacity-50");
      await pointer.pointer({
        keys: "[/MouseLeft]",
        target,
        coords: { clientX: 150, clientY: 20 },
      });
      await pastDndKitClickGuard();
    } finally {
      realClock();
    }
    const dialog = await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" });
    const choice = within(dialog).getByRole("button", { name: "Move them with it" });
    await waitFor(() => expect(choice).not.toHaveAttribute("aria-disabled"));
    await afterFrameAndTasks();
    act(() => choice.focus());
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(statusChanges.mock.calls.some(([, input]) => !input.dry_run)).toBe(true)
    );
    await act(async () => answer.resolve(fixtureAnswer("changed")));
    const moved = await within(target).findByRole("article", { name: "CORE-1 Parent" });
    await afterFrameAndTasks();
    expect(document.activeElement === moved, `Focus was ${boardFocus()}`).toBe(true);
  } finally {
    rect.mockRestore();
    stopFixup();
    cleanup();
    patch.mockRestore();
    statusChanges.mockRestore();
  }
});

test("board: checking - the dry run answers 200, and the move goes as today", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const statusChanges = answerStatusChanges().mockResolvedValue(fixtureAnswer("dry-run"));
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    await act(() => hook.result.current.moveCard("CORE-1", "done", 1));
    expect(statusChanges).toHaveBeenCalledWith(
      "CORE-1",
      { dry_run: true, status: "done" },
      keyedAttempt
    );
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-1",
      { rank: { after: "CORE-3" }, status: "done" },
      keyedAttempt
    );
    expect(statusChanges.mock.invocationCallOrder[0]).toBeLessThan(
      patchIssue.mock.invocationCallOrder[0] ?? 0
    );
    expect(hook.result.current.question).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("board: a move of a card with an open child to another status than Done sends no dry run", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const statusChanges = answerStatusChanges();
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    await act(() => hook.result.current.moveCard("CORE-1", "backlog", 0));
    expect(patchIssue.mock.calls.map(([key, input]) => [key, input.status])).toEqual([
      ["CORE-1", "backlog"],
    ]);
    expect(statusChanges).not.toHaveBeenCalled();
    expect(hook.result.current.question).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("board: writing - a choice that lands sends the status change, then the card's rank PATCH, and the card moves", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const statusChanges = answerTheQuestion(async () => fixtureAnswer("changed"));
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...patched, status: "done" });
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCard("CORE-1", "done", 1);
      await settle();
    });
    expect(hook.result.current.question?.issues.map((entry) => entry.key)).toEqual(["ACME-5"]);
    expect(
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === "CORE-1")
        ?.status
    ).toBe("retro");
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      hook.result.current.question?.choose("include_children");
      await moved;
    });
    expect(statusChanges.mock.calls.map(([, input]) => statusChangeOf(input))).toContain(
      "write with include_children"
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { rank: { after: "CORE-3" } }, keyedAttempt);
    expect(statusChanges.mock.invocationCallOrder.at(-1)).toBeLessThan(
      patchIssue.mock.invocationCallOrder[0] ?? 0
    );
    expect(
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === "CORE-1")
        ?.status
    ).toBe("done");
    expect(hook.result.current.question).toBeUndefined();
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("board: writing - the rank PATCH answered RANK_INPUT leaves the status standing, says the board changed and refetches", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const statusChanges = answerTheQuestion(async () => fixtureAnswer("changed"));
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "RANK_INPUT", error: "rank neighbors are not ordered" })
  );
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCard("CORE-1", "done", 1);
      await settle();
    });
    await act(async () => {
      hook.result.current.question?.choose("include_children");
      await moved;
    });
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { rank: { after: "CORE-3" } }, keyedAttempt);
    expect(hook.result.current.error).toBe(staleBoardMessage);
    expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true);
    expect(
      statusChanges.mock.calls.filter(([, input]) => input.dry_run !== true).map(([key]) => key)
    ).toEqual(["CORE-1"]);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("board: a PATCH of a card with no parent and no open child, refused by the rule, asks", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const statusChanges = answerTheQuestion(() => new Promise<StatusChangeAnswer>(() => {}));
  const patchIssue = answerIssuePatches().mockRejectedValue(fixtureRefusal("conflict"));
  const hook = renderMoves(queryClient);
  try {
    await act(async () => {
      void hook.result.current.moveCard("CORE-2", "done", 0);
      await settle();
    });
    await waitFor(() => expect(hook.result.current.question).toBeDefined());
    expect(patchIssue).toHaveBeenCalledTimes(1);
    expect(
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === "CORE-2")
        ?.status
    ).toBe("retro");
    expect(hook.result.current.error).toBeUndefined();
    expect(statusChanges.mock.calls.map(([key, input]) => [key, statusChangeOf(input)])).toEqual([
      ["CORE-2", "dry run with include_children"],
      ["CORE-2", "dry run with another option"],
    ]);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

const boardMovesPending = (queryClient: QueryClient) =>
  queryClient.isMutating({ mutationKey: boardMoveMutationKey("CORE") });

test("board: asking - the board going away ends the move, leaves no board move pending and writes nothing", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const statusChanges = answerTheQuestion(() => new Promise<StatusChangeAnswer>(() => {}));
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCard("CORE-1", "done", 1);
      await settle();
    });
    expect(hook.result.current.question).toBeDefined();
    expect(boardMovesPending(queryClient)).toBe(1);

    hook.unmount();
    await settle();
    expect(boardMovesPending(queryClient)).toBe(0);
    await moved;
    expect(patchIssue).not.toHaveBeenCalled();
    expect(statusChanges.mock.calls.filter(([, input]) => input.dry_run !== true)).toEqual([]);
    expect(
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === "CORE-1")
        ?.status
    ).toBe("retro");
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("board: asking - a list read that fails while the question is open leaves the question drawn, and its answer ends the move", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(() => new Promise<StatusChangeAnswer>(() => {}));
  const patchIssue = patchInFlight();
  const { cleanup, listIssues, queryClient } = renderBoard(
    {},
    true,
    parentIssues,
    undefined,
    undefined,
    undefined,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  try {
    const shown = await screen.findByRole("region", { name: "Project board" });
    const inFlight = Promise.withResolvers<IssueSummary[]>();
    const readsBefore = listIssues.mock.calls.length;
    listIssues.mockImplementationOnce(() => inFlight.promise);
    await act(async () => {
      void queryClient.invalidateQueries({
        queryKey: boardPageQuery("CORE", {}, { status: "retro" }).queryKey,
        exact: true,
      });
    });
    await waitFor(() => expect(listIssues).toHaveBeenCalledTimes(readsBefore + 1));
    act(() => within(shown).getByRole("article", { name: "CORE-1 Parent" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const question = await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" });
    expect(boardMovesPending(queryClient)).toBe(1);

    await act(async () => {
      inFlight.reject(new ApiError(500, { code: "INTERNAL", error: "the list failed" }));
    });
    await screen.findByText("Could not load some board columns.");
    expect(screen.getByRole("dialog", { name: "Move CORE-1 to Done?" })).toBe(question);

    await user.click(within(question).getByRole("button", { name: "Keep as it is" }));
    await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(patchIssue).not.toHaveBeenCalled();
    expect(statusChanges.mock.calls.filter(([, input]) => input.dry_run !== true)).toEqual([]);
  } finally {
    cleanup();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("board: checking - a dry run answered 200 once the board has gone still sends the PATCH, once, and the board's move settles", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const dryRun = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCard("CORE-1", "done", 1);
      await settle();
    });
    expect(boardMovesPending(queryClient)).toBe(1);

    hook.unmount();
    dryRun.resolve(fixtureAnswer("dry-run"));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await moved;
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-1",
      { rank: { after: "CORE-3" }, status: "done" },
      keyedAttempt
    );
    expect(statusChanges).toHaveBeenCalledTimes(1);
    expect(boardMovesPending(queryClient)).toBe(0);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("board: checking - a dry run answered 409 once the board has gone ends the move, leaves no board move pending and writes nothing", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const dryRun = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCard("CORE-1", "done", 1);
      await settle();
    });
    expect(boardMovesPending(queryClient)).toBe(1);

    hook.unmount();
    dryRun.reject(fixtureRefusal("conflict"));
    await settle();
    expect(boardMovesPending(queryClient)).toBe(0);
    await moved;
    expect(statusChanges).toHaveBeenCalledTimes(1);
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

for (const [board, lanes] of [
  ["the board", false],
  ["a board in swimlanes", true],
] as const) {
  test(`Shift+L on ${board} moves a card with an open child after its dry run, and announces the move once the card lands`, async () => {
    const user = userEvent.setup();
    const dryRun = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
    const patchIssue = patchInFlight();
    const { cleanup } = renderBoard({}, true, parentIssues, undefined, lanes);
    try {
      const shown = await screen.findByRole("region", { name: "Project board" });
      const status = within(shown).getByRole("status", { name: "Board announcements" });
      act(() => within(shown).getByRole("article", { name: "CORE-1 Parent" }).focus());
      await user.keyboard("{Shift>}L{/Shift}");
      expect(statusChanges).toHaveBeenCalledTimes(1);
      expect(patchIssue).not.toHaveBeenCalled();
      expect(status.textContent).toBe("");

      await act(async () => {
        dryRun.resolve(fixtureAnswer("dry-run"));
        await settle();
      });
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-1",
        { rank: { before: "CORE-3" }, status: "done" },
        keyedAttempt
      );
      expect(status.textContent).toBe("CORE-1 → Done, closed");
    } finally {
      cleanup();
      patchIssue.mockRestore();
      statusChanges.mockRestore();
    }
  });
}

const childIssues: IssueSummary[] = [
  parentCard,
  issue({ key: "CORE-2", parent: "CORE-1", rank: "b", status: "retro", title: "Child" }),
];

test("Shift+L of a card with an open child, its question's Move them with it landed, places the card beside the child in its cell", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(async () => ({
    changed: [
      { key: "CORE-2", parent: "CORE-1", previous_last_seq: 1, status: "done" },
      { key: "CORE-1", parent: null, previous_last_seq: 1, status: "done" },
    ],
    issue: { ...patched, status: "done" },
  }));
  const patchIssue = patchInFlight();
  const { cleanup } = renderBoard({}, true, childIssues);
  try {
    const shown = await screen.findByRole("region", { name: "Project board" });
    const status = within(shown).getByRole("status", { name: "Board announcements" });
    act(() => within(shown).getByRole("article", { name: "CORE-1 Parent" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const question = await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" });
    const moveThem = within(question).getByRole("button", { name: "Move them with it" });
    await waitFor(() => expect(moveThem).not.toHaveAttribute("aria-disabled"));
    expect(status.textContent).toBe("");

    await user.click(moveThem);
    await waitFor(() => expect(status.textContent).toBe("CORE-1 → Done, closed"));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { rank: { before: "CORE-2" } }, keyedAttempt);
    expect(
      within(within(shown).getByRole("region", { name: "Done" }))
        .getAllByRole("article")
        .map((node) => node.textContent)
    ).toEqual([expect.stringContaining("Parent"), expect.stringContaining("Child")]);
  } finally {
    cleanup();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

test("y and Shift+Y announce copy failure rather than Copied when copying fails", async () => {
  const user = userEvent.setup();
  const restoreCopy = stubFailedCopy();
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const status = within(board).getByRole("status", { name: "Board announcements" });
    const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
    act(() => alpha.focus());

    await user.keyboard("y");
    await waitFor(() => expect(status.textContent).toBe("Copy failed - dispatch://CORE-1"));
    expect(status.textContent).not.toContain("Copied");

    await user.keyboard("{Shift>}Y{/Shift}");
    await waitFor(() => expect(status.textContent).toBe("Copy failed - CORE-1"));
    expect(status.textContent).not.toContain("Copied");
  } finally {
    cleanup();
    restoreCopy();
  }
});

describe("board keymap with pointer focus on a scroll box", () => {
  test("j, k, h, l and ? answer with focus on the board's scroller after a pointer press", async () => {
    const user = userEvent.setup();
    const { cleanup } = renderBoard({}, undefined, keyboardIssues);
    let helpOpened = 0;
    const unregisterHelp = appKeymap.register("global", [
      {
        effect: "moves nothing",
        id: "help",
        keys: "?",
        label: "Keyboard shortcuts",
        run: () => (helpOpened += 1),
      },
    ]);
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      const scroller = within(board).getByTestId("board-scroll-container");
      expect(scroller.getAttribute("tabindex")).toBe("-1");
      const alpha = within(board).getByRole("article", { name: "CORE-1 Alpha" });
      const delta = within(board).getByRole("article", { name: "CORE-4 Delta" });
      const focusScrollerByPointer = async () => {
        await user.click(scroller);
        expect(document.activeElement === scroller).toBe(true);
      };

      await focusScrollerByPointer();
      await user.keyboard("j");
      expect(alpha).toHaveFocus();

      await focusScrollerByPointer();
      await user.keyboard("k");
      expect(delta).toHaveFocus();

      await focusScrollerByPointer();
      await user.keyboard("l");
      expect(alpha).toHaveFocus();

      await focusScrollerByPointer();
      await user.keyboard("h");
      expect(delta).toHaveFocus();

      await focusScrollerByPointer();
      await user.keyboard("?");
      expect(helpOpened).toBe(1);
    } finally {
      unregisterHelp();
      cleanup();
    }
  });
});

describe("each Board column mounts one window of its cards", () => {
  const SCREEN_PX = 768;
  const cardOf = (key: string) =>
    document.querySelector<HTMLElement>(`[data-board-card="${key}"]`) ?? null;
  const cardsOf = (status: string) =>
    [
      ...document.querySelectorAll<HTMLElement>(
        `[data-board-column="${status}"] [data-board-card]`
      ),
    ].map((card) => card.dataset.boardCard);
  const rows = (["triage", "todo"] as const).flatMap((status, column) =>
    Array.from({ length: 50 }, (_, index) =>
      issue({
        key: `CORE-${column * 50 + index + 1}`,
        rank: String(index).padStart(4, "0"),
        status,
        title: `Row ${index + 1}`,
      })
    )
  );
  let todoLeft = 304;
  let opened = 0;
  const restores: (() => void)[] = [];

  const setScrollY = (value: number) =>
    Object.defineProperty(window, "scrollY", { configurable: true, value, writable: true });

  const scrollPageTo = (top: number) => {
    setScrollY(top);
    act(() => {
      window.dispatchEvent(new Event("scroll"));
    });
  };

  const openWindowedBoard = async (cardPx = (_row: Element) => 0) => {
    window.innerHeight = SCREEN_PX;
    const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.closest("[data-board-column] li") !== null) {
        return new DOMRect(0, 0, 0, cardPx(this));
      }
      const left = this.closest('[data-board-column="todo"]') === null ? 0 : todoLeft;
      const width = this.closest("[data-board-column]") === null ? 1_000 : 288;
      return new DOMRect(left, -window.scrollY, width, 6_600);
    });
    const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
      configurable: true,
      get(this: HTMLElement) {
        return this.matches("[data-board-column] li") ? cardPx(this) : 0;
      },
    });
    opened += 1;
    const unmeasured = rows.map((row) => ({ ...row, title: `${row.title} on board ${opened}` }));
    const board = renderBoard({}, undefined, unmeasured);
    restores.push(() => {
      board.cleanup();
      rect.mockRestore();
      if (offsetHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
      else Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
      setScrollY(0);
    });
    await waitFor(() => expect(cardOf("CORE-1")).not.toBeNull());
    return { board, todo: await screen.findByRole("list", { name: "Todo cards" }) };
  };

  beforeEach(() => {
    todoLeft = 304;
  });
  const takeBoardDown = () => {
    for (const restore of restores.splice(0)) restore();
  };
  afterEach(takeBoardDown);

  test("a column mounts the cards on the screen and a few beyond them, and other cards once the page scrolls", async () => {
    await openWindowedBoard();
    for (const [status, first] of [
      ["triage", 1],
      ["todo", 51],
    ] as const) {
      const mounted = cardsOf(status);
      expect(mounted.length).toBeLessThan(20);
      expect(mounted).toEqual(mounted.map((_, index) => `CORE-${first + index}`));
    }
    scrollPageTo(4_000);
    expect(cardOf("CORE-1")).toBeNull();
    expect(cardOf("CORE-31")).not.toBeNull();
    expect(cardsOf("triage").length).toBeLessThan(26);
  });

  test("a Board left and drawn again at the same scroll mounts the cards that it showed", async () => {
    const { board } = await openWindowedBoard(() => 300);
    scrollPageTo(4_000);
    const shown = cardsOf("triage");
    expect(shown).not.toContain("CORE-1");
    board.leave();
    expect(cardsOf("triage")).toEqual([]);
    board.setShowEdges(false);
    await waitFor(() => expect(cardsOf("triage")).toEqual(shown));
    takeBoardDown();
  });

  test("a card that changes its height while it is outside the window is measured again before the reader comes back to it", async () => {
    const { board } = await openWindowedBoard((row) =>
      row.textContent.includes("Longer") ? 500 : 300
    );
    scrollPageTo(4_000);
    const spaceAbove = () =>
      document.querySelector<HTMLElement>('[data-board-column="triage"] li')?.style.marginTop;
    const before = Number.parseFloat(spaceAbove() ?? "");
    await act(async () => {
      board.queryClient.setQueryData<BoardPages>(
        boardPageQuery("CORE", {}, { status: "triage" }).queryKey,
        (pages) =>
          pages && {
            ...pages,
            pages: pages.pages.map((page) => ({
              ...page,
              items: (page.items ?? []).map((card) =>
                card.key === "CORE-1" ? { ...card, title: "Longer" } : { ...card }
              ),
            })),
          }
      );
      await afterFrameAndTasks();
    });
    expect(cardOf("CORE-1")).toBeNull();
    expect(spaceAbove()).toBe(`${before + 200}px`);
    takeBoardDown();
  });

  test("a column far off the screen mounts no card and keeps its height, and mounts its window once it comes near", async () => {
    todoLeft = 5_000;
    const { todo: list } = await openWindowedBoard();
    expect(cardsOf("todo")).toEqual([]);
    expect(Number.parseFloat(list.style.paddingTop)).toBeGreaterThan(50 * 100);
    todoLeft = 1_200;
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
    await waitFor(() => expect(cardsOf("todo")).toContain("CORE-51"));
  });

  test("a focused card stays mounted with the focus while it is far off the screen, and j goes on from it to a card outside the window", async () => {
    const user = userEvent.setup();
    await openWindowedBoard();
    act(() => cardOf("CORE-1")?.focus());
    scrollPageTo(4_000);
    expect(cardOf("CORE-1")).toHaveFocus();
    expect(cardOf("CORE-2")).toBeNull();
    await user.keyboard("j");
    expect(cardOf("CORE-2")).toHaveFocus();
    await user.keyboard("j");
    expect(cardOf("CORE-3")).toHaveFocus();
    await user.keyboard("k");
    expect(cardOf("CORE-2")).toHaveFocus();
    expect(cardOf("CORE-1"), "a card without the focus stays outside the window").toBeNull();
    takeBoardDown();
  });

  test("a dragged card stays mounted while the page scrolls it far off the screen", async () => {
    jest.useFakeTimers();
    try {
      await openWindowedBoard();
      const card = cardOf("CORE-1") as HTMLElement;
      await act(async () => {
        fireEvent.mouseDown(card, { button: 0, clientX: 10, clientY: 10 });
      });
      await act(async () => {
        fireEvent.mouseMove(document, { clientX: 10, clientY: 40 });
      });
      expect(card.className).toContain("opacity-50");
      expect(card).not.toHaveFocus();
      scrollPageTo(4_000);
      expect(cardOf("CORE-1") === card).toBe(true);
      expect(cardOf("CORE-2")).toBeNull();
      await act(async () => {
        fireEvent.keyDown(document, { code: "Escape", key: "Escape" });
      });
      expect(cardOf("CORE-1"), "a card that is put down stays outside the window").toBeNull();
      await pastDndKitClickGuard();
    } finally {
      realClock();
    }
  });
});

for (const apart of ["columns", "lanes"] as const) {
  test(`two cards that move one after the other are drawn in both ${apart} while the read of the one they left is out`, async () => {
    const lanes = apart === "lanes";
    const from: BoardCellAddress = lanes ? { lane: 0, status: "triage" } : { status: "triage" };
    const to: BoardCellAddress = lanes ? { lane: 3, status: "triage" } : { status: "todo" };
    const left = [
      issue({ key: "CORE-1", priority: 0, rank: "a", title: "First to move" }),
      issue({ key: "CORE-2", priority: 0, rank: "b", title: "Second to move" }),
    ];
    const moved = left.map(
      (card): IssueSummary =>
        lanes ? { ...card, priority: 3, resolved_priority: 3 } : { ...card, status: "todo" }
    );
    const { cleanup, listIssues, queryClient } = renderBoard(
      {},
      undefined,
      left,
      "/projects/CORE",
      lanes
    );
    const late = Promise.withResolvers<void>();
    const reads: Promise<void>[] = [];
    const read = (cell: BoardCellAddress) =>
      queryClient.refetchQueries({ queryKey: boardPageQuery("CORE", {}, cell).queryKey });
    const cardsOf = ({ lane, status }: BoardCellAddress) =>
      [
        ...document.querySelectorAll<HTMLElement>(
          `[data-board-column="${status}"]${lane === undefined ? "" : `[data-board-lane="${lane}"]`} [data-board-card]`
        ),
      ].map((card) => card.dataset.boardCard);
    try {
      await waitFor(() => expect(cardsOf(from)).toEqual(["CORE-1", "CORE-2"]));
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      answerRequests(
        http.get("/api/v2/projects/:key/issues", async ({ request }) => {
          const params = new URL(request.url).searchParams;
          if (
            params.get("status") === from.status &&
            (from.lane === undefined || params.get("priority") === String(from.lane))
          ) {
            await late.promise;
          }
        })
      );
      act(() => {
        reads.push(read(from));
      });

      listIssues.mockImplementation(async () => [...moved.slice(0, 1), ...left.slice(1)]);
      await act(() => read(to));
      expect([cardsOf(from), cardsOf(to)]).toEqual([["CORE-1", "CORE-2"], ["CORE-1"]]);

      listIssues.mockImplementation(async () => moved);
      await act(() => read(to));
      expect([cardsOf(from), cardsOf(to)]).toEqual([
        ["CORE-1", "CORE-2"],
        ["CORE-1", "CORE-2"],
      ]);

      await act(async () => {
        late.resolve();
        await Promise.all(reads);
      });
      expect([cardsOf(from), cardsOf(to)]).toEqual([[], ["CORE-1", "CORE-2"]]);
    } finally {
      late.resolve();
      cleanup();
    }
  });
}

async function todoColumnOf(rows: BoardFixtureIssue[], filters: BoardFilters = {}) {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const entry = filters.claim === undefined ? "/projects/CORE" : "/projects/CORE?unclaimed=1";
  const board = renderBoard({}, undefined, rows, entry, undefined, undefined, queryClient);
  const laterPages: [offset: string | null, purpose: string | null][] = [];
  answerRequests(
    http.get("/api/v2/projects/:key/issues", ({ request }) => {
      const offset = new URL(request.url).searchParams.get("offset");
      if (offset !== "0") laterPages.push([offset, request.headers.get("Dispatch-Web-Read")]);
    })
  );
  const drawn = (card: string) =>
    waitFor(() => {
      expect(document.querySelector(`[data-board-card="${card}"]`)).not.toBeNull();
    });
  await drawn("CORE-50");
  const scroll = stubWindowScroll();
  return {
    drawn,
    end() {
      board.cleanup();
      queryClient.clear();
      scroll.restore();
    },
    laterPages,
    refresh: () =>
      act(() =>
        readingAs(backgroundRead(), () =>
          queryClient.refetchQueries({
            queryKey: boardPageQuery("CORE", filters, { status: "todo" }).queryKey,
          })
        )
      ),
    showEnd() {
      showColumnEnd(document.querySelector('[data-board-column="todo"]') as HTMLElement);
      act(() => scroll.moveTo(window.scrollY + 1));
    },
  };
}

const todoCards = (count: number) =>
  Array.from({ length: count }, (_, index) =>
    issue({
      key: `CORE-${index + 1}`,
      rank: String(index).padStart(4, "0"),
      status: "todo",
      title: `Row ${index + 1}`,
    })
  );

test("the page that a background refresh adds under the drawn end of a column is read in the background, and the page of a scroll to the end is the person's", async () => {
  const cards = todoCards(101);
  const rows = cards.slice(0, 50);
  const column = await todoColumnOf(rows);
  try {
    column.showEnd();
    rows.push(...cards.slice(50, 100));
    await column.refresh();
    await column.drawn("CORE-100");
    expect(column.laterPages.splice(0)).toEqual([["50", "background"]]);

    rows.push(...cards.slice(100));
    await column.refresh();
    await afterFrameAndTasks();
    expect(column.laterPages.splice(0)).toEqual([["50", "background"]]);
    column.showEnd();
    await column.drawn("CORE-101");
    expect(column.laterPages).toEqual([["100", "interactive"]]);
  } finally {
    column.end();
  }
});

test("the page that a background refresh adds to an Unclaimed column whose claims can no longer be checked is read in the background", async () => {
  const registry = spyOn(api, "listAgents").mockReturnValue(new Promise(() => undefined));
  const rows = todoCards(60).map(
    (card, index): BoardFixtureIssue =>
      index < 50
        ? card
        : {
            ...card,
            claim: { actor: { id: "holding-session", kind: "session" }, at: eventTime },
            holder_state: "live",
          }
  );
  const column = await todoColumnOf(rows, { claim: "takeable" });
  try {
    column.showEnd();
    answerRequests(
      http.get("/api/v2/projects/:key/issues", ({ request }) => {
        if (new URL(request.url).searchParams.get("claim") !== "takeable") return;
        return Response.json({ code: "ENVOY_UNAVAILABLE", error: "no roster" }, { status: 503 });
      })
    );
    await column.refresh();
    await column.drawn("CORE-60");
    expect(column.laterPages).toEqual([["50", "background"]]);
  } finally {
    column.end();
    registry.mockRestore();
  }
});

test("a column off the screen reads no page, though its last card is mounted", async () => {
  const column = pagedTodoColumn();
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.matches('[data-board-column="todo"], [data-board-column="todo"] li')
      ? new DOMRect(1_200, 0, 288, 96)
      : new DOMRect(0, 0, 1_000, 100);
  });
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    await within(board).findByRole("article", { name: "CORE-50 Row 50" });
    act(() => {
      window.dispatchEvent(new Event("scroll"));
    });
    await afterFrameAndTasks();
    expect(column.nextReads()).toBe(0);
  } finally {
    rect.mockRestore();
    column.end();
  }
});

for (const returnByChoice of [false, true]) {
  const outcome = returnByChoice
    ? "stays where the reader comes back to after leaving"
    : "goes to that page's first card once it lands, and sends no second read";
  test(`j on the last loaded card while the next page is out ${outcome}`, async () => {
    const user = userEvent.setup();
    const column = pagedTodoColumn();
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      const last = await within(board).findByRole("article", { name: "CORE-50 Row 50" });
      showColumnEnd(within(board).getByRole("region", { name: "Todo" }));
      await waitFor(() => expect(column.nextReads()).toBe(1));
      act(() => last.focus());
      await user.keyboard("j");
      expect(last).toHaveFocus();
      if (returnByChoice) {
        await user.keyboard("k");
        expect(last).not.toHaveFocus();
        act(() => last.focus());
      }
      await act(async () => column.nextPage.resolve());
      const firstNew = await within(board).findByRole("article", { name: "CORE-51 Row 51" });
      await waitFor(() => expect(returnByChoice ? last : firstNew).toHaveFocus());
      expect(column.nextReads()).toBe(1);
    } finally {
      column.end();
    }
  });
}
