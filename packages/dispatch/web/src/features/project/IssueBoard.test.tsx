import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  jest,
  type Mock,
  spyOn,
  test,
} from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  // biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the mouse and pointer presses that drive dnd-kit, the key inside one of those drags, and the clicks whose boolean return it reads
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { expectKeptInPendingChanges, renderBesideShell } from "../../__tests__/beside-shell";
import { installCountingStorage } from "../../__tests__/counting-storage";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { bodies } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, issuePatchRequest, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { boardMoveMutationKey } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type {
  DispatchEvent,
  Issue,
  IssueDetails,
  IssueSummary,
  StatusChangeAnswer,
  UpdateIssueInput,
  UserState,
} from "../../api/types";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
} from "../issue/parent-status/status-change-fixtures";
import {
  type ParentStatusQuestion,
  stoppedStatusChangeNote,
} from "../issue/parent-status/useParentStatusMove";
import { useIssueFieldWrite } from "../issue/useIssueFieldWrite";
import { issue as issueDetails } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap } from "../shell/keymap";
import { useDialog } from "../shell/useDialog";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { KEYED_SEND_ATTEMPT_MS, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { plainWrite, writesOf } from "../writes/write-store";
import { issueStatuses } from "./board-model";
import { staleBoardMessage, useBoardMoves } from "./board-moves";
import { boardPlaceWrite, PlaceNotKept, placeNotKeptMessage } from "./board-place";
import { IssueBoard } from "./IssueBoard";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// Every place a move of a card's status makes once it has waited - on its dry run, on its
// question, or on a chosen change that lands after that question closed - reads the card before
// it writes (`board-place.ts`), so each such row needs Dispatch's answer for it. One spy answers
// every such read, by the key it reads: CORE-1, the card the rows move, as the lists below hold
// it, in Todo, and a read of any other key fails, so a place that reads the wrong card fails
// with it. A row whose change moves CORE-1, or that reads another standing, answers that read
// itself (`cardStandsAt`), as does one that places another card.
let cardRead: Mock<typeof api.getIssue> | undefined;
beforeEach(() => {
  cardRead = spyOn(api, "getIssue");
  cardStandsAt({ status: "todo" });
});
afterEach(() => {
  cardRead?.mockRestore();
  cardRead = undefined;
});

/** The one spy on `api.getIssue` this file's `beforeEach` made, for a row that reads its calls
 *  or answers a read of its own. */
function cardReads(): Mock<typeof api.getIssue> {
  if (cardRead === undefined) throw new Error("no read of the card is armed");
  return cardRead;
}

/** The bounds the read a place makes carries: the attempt's own, so the read is held to the
 *  attempt's deadline rather than a read's longer one (`board-place.ts`). */
const placeReadBounds = expect.objectContaining({
  deadlineMs: KEYED_SEND_ATTEMPT_MS,
  key: expect.any(String),
});

function CurrentRoute(): ReactNode {
  const location = useLocation();
  return <output data-testid="current-route">{location.pathname}</output>;
}

function issue(overrides: Partial<IssueSummary> = {}): IssueSummary {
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
  list: IssueSummary[] = issues,
  initialEntry = "/projects/CORE",
  lanes?: boolean
) {
  const listIssues = spyOn(api, "listIssues").mockImplementation(async (options = {}) => {
    const labels = options.label ?? [];
    return labels.length === 0
      ? list
      : list.filter((entry) => labels.every((label) => (entry.labels ?? []).includes(label)));
  });
  const getMyState = spyOn(api, "getMyState").mockResolvedValue(state);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          <IssueBoard lanes={lanes} project="CORE" showEdges={showEdges} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    listIssues,
    queryClient,
    cleanup() {
      view.unmount();
      listIssues.mockRestore();
      getMyState.mockRestore();
    },
  };
}

/** Puts the focus on `card`'s own title link and returns it. */
function focusTitleLink(card: Element, key: string): HTMLElement {
  const link = card.querySelector<HTMLElement>("[data-issue-link]");
  if (link === null) throw new Error(`${key}'s card draws no title link`);
  act(() => link.focus());
  return link;
}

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

test("the whole card is the drag activator: no Reorder button, no status pill, still an article", async () => {
  const { cleanup } = renderBoard();
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const card = within(board).getByRole("article", { name: "CORE-1 Plan the work" });
    expect(card.tagName).toBe("ARTICLE");
    expect(card).toHaveAttribute("tabindex", "-1");
    expect(within(board).queryAllByRole("button", { name: /^Reorder/ })).toHaveLength(0);
    // The column header names the status; the card does not repeat it.
    expect(within(card).queryByText("Triage")).not.toBeInTheDocument();
    expect(within(card).getByRole("link", { name: /CORE-1/ })).toBeDefined();
    expect(within(card).getByRole("combobox", { name: "Priority of CORE-1" })).toBeDefined();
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

// The Layout rule (`web/src/AGENTS.md`), point 3: a card's labels are a list as long as the
// issue's data, so the card shows ten and one "+N" that shows the rest in place.
test("a board card shows ten of its labels and a +N that shows the rest", async () => {
  const user = userEvent.setup();
  const labels = Array.from({ length: 12 }, (_, index) => `label-${index + 1}`);
  const { cleanup } = renderBoard({}, undefined, [issue({ labels })]);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const card = within(board).getByRole("article", { name: "CORE-1 Plan the work" });
    const group = card.querySelector<HTMLElement>('[data-layout-group="labels"]');
    if (group === null) throw new Error("the card's labels are not a group");
    const drawn = () => labels.filter((label) => within(group).queryByText(label) !== null);
    expect(drawn()).toEqual(labels.slice(0, 10));
    await user.click(within(group).getByRole("button", { name: "+2, show all 12 labels" }));
    expect(drawn()).toEqual(labels);
  } finally {
    cleanup();
  }
});

// The Layout rule (`web/src/AGENTS.md`), point 6: a card's labels the reader opened stay open
// when the card moves to another column - another reader's write, which draws the card again in
// its new column. The board, not the card, keeps the reader's choice, by issue key.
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
      queryClient.setQueryData(
        ["issues", "project", "CORE"],
        [issue({ labels, status: "in_progress" })]
      );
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
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const view = render(
    <MemoryRouter>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <IssueBoard project="CORE" />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    expect(
      within(board).getByRole("region", { name: "Empty project board" }).textContent
    ).toContain("No issues in this project.");
  } finally {
    view.unmount();
    listIssues.mockRestore();
    getMyState.mockRestore();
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
  return renderHook(() => useBoardMoves("CORE", labels, isVisible), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    ),
  });
}

/** CORE-1's priority picker, as the card draws it (`useIssueFieldWrite`), on `queryClient`. */
function renderPriorityPicker(queryClient: QueryClient) {
  return renderHook(() => useIssueFieldWrite("CORE-1", "priority", null), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    ),
  });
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

// While the board is drawn it says why a move was refused, so its writes are inline then, and
// the shell's Pending changes does not say it again. Once the reader has left the board nobody
// is left to say it: a move refused then - one still out as the reader left, or the place a
// chosen change sends once it lands after its question closed - stays in Pending changes, with
// Retry and Discard. Board writes inline whatever happens (`inline: true`) leave that refusal
// for the store to let go of, with nothing left to say what became of the move.
test("board: a move refused while the board is drawn is said on the board alone, and one refused once the board has gone stays in the shell's Pending changes", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], issues);
  const held = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }))
    .mockImplementationOnce(() => held.promise);
  // The move each press makes: CORE-1 into Todo, as the board drawn last makes it.
  let moveToTodo = (): Promise<void> => Promise.reject(new Error("the board has not rendered"));
  function Board(): ReactNode {
    const { error, moveCard } = useBoardMoves("CORE");
    moveToTodo = () => moveCard("CORE-1", "todo", 1);
    return error === undefined ? null : <p role="alert">{error}</p>;
  }
  // The board beside the shell's Pending changes, as the page draws them; without the board, the
  // shell is still drawn, as it is once the reader has left the board's page.
  const { leave, view } = renderBesideShell(<Board />, queryClient, { shell: true });
  try {
    await act(() => moveToTodo());
    expect(screen.getByRole("alert")).toHaveTextContent("not your project");
    expect(
      screen.queryByRole("region", { name: "Pending changes" }),
      "the board's refusal is said in Pending changes too"
    ).toBeNull();

    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = moveToTodo();
      await settle();
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    leave();
    await act(async () => {
      held.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
      await moved;
    });
    // The write store keeps the refused row before the PATCH rejects, so Pending changes already
    // shows it once `moved` has settled.
    expectKeptInPendingChanges("Not saved: CORE-1 moved on the board — not your project");
  } finally {
    view.unmount();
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
    // Both optimistic placements are on the board before either request is answered...
    expect(
      (queryClient.getQueryData(queryKey) as IssueSummary[])
        .filter((item) => item.status === "todo")
        .map((item) => item.key)
    ).toEqual(["CORE-3", "CORE-2", "CORE-1"]);
    // ...but only the first PATCH is in flight.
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
    // The second move's neighbours come from the board as the first move left it.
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

// Todo: Alpha, Bravo, Charlie; In progress: Delta - the keyboard rows' seed.
const keyboardIssues: IssueSummary[] = [
  issue({ key: "CORE-1", rank: "a", status: "todo", title: "Alpha" }),
  issue({ key: "CORE-2", rank: "b", status: "todo", title: "Bravo" }),
  issue({ key: "CORE-3", rank: "c", status: "todo", title: "Charlie" }),
  issue({ key: "CORE-4", rank: "d", status: "in_progress", title: "Delta" }),
];

/** A PATCH that never answers: the board stays as the move placed it, so a test reads the
 *  optimistic placement rather than the seed the mocked refetch would hand back. */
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
    // The P0 lane's Todo column holds only the P0 card, not the P3 one.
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

test("without the lanes prop the board renders the flat columns, no lane headings", async () => {
  const { cleanup } = renderBoard({}, undefined, laneIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    expect(within(board).queryByRole("region", { name: "P0 lane" })).not.toBeInTheDocument();
    expect(
      within(within(board).getByRole("region", { name: "Todo" })).getAllByRole("article")
    ).toHaveLength(2);
  } finally {
    cleanup();
  }
});

// Firefox makes a box that scrolls and holds controls a Tab stop of its own, which Chromium and
// WebKit do not. The board's scroller holds the cards' links, so it takes tabindex -1: no stop of
// its own, while each card's link stays a Tab stop.
test("the board's scroller takes tabindex -1, and a card's link keeps its Tab stop", async () => {
  const { cleanup } = renderBoard();
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const scroller = within(board).getByTestId("board-scroll-container");
    expect(scroller.getAttribute("tabindex")).toBe("-1");
    const card = within(scroller).getByRole("article", { name: "CORE-1 Plan the work" });
    expect(
      within(card)
        .getByRole("link", { name: /CORE-1/ })
        .hasAttribute("tabindex")
    ).toBe(false);
  } finally {
    cleanup();
  }
});

// Each swimlane's scroller likewise takes tabindex -1 while the lane draws a card, its link a Tab
// stop. A lane that draws none - no card at all, or only a collapsed rail's - keeps the browser's
// default, so a reader can still reach it and scroll it by keys, since the board's keys rove
// within one lane and never into another.
test("a lane's scroller takes tabindex -1 while it draws a card, and none while it draws none", async () => {
  const doneP2 = issue({ key: "CORE-4", priority: 2, rank: "d", status: "done", title: "Done" });
  const { cleanup } = renderBoard({}, undefined, [...laneIssues, doneP2], "/projects/CORE", true);
  try {
    const p0Lane = await screen.findByRole("region", { name: "P0 lane" });
    const p0 = within(p0Lane).getByTestId("board-lane-scroll-container");
    expect(p0.getAttribute("tabindex")).toBe("-1");
    expect(
      within(p0)
        .getByRole("link", { name: /CORE-1/ })
        .hasAttribute("tabindex")
    ).toBe(false);
    const p1Lane = screen.getByRole("region", { name: "P1 lane" });
    expect(within(p1Lane).queryAllByRole("article")).toHaveLength(0);
    expect(within(p1Lane).getByTestId("board-lane-scroll-container").hasAttribute("tabindex")).toBe(
      false
    );
    const p2Lane = screen.getByRole("region", { name: "P2 lane" });
    expect(within(p2Lane).getByRole("region", { name: "Done (collapsed)" })).toHaveTextContent("1");
    expect(within(p2Lane).getByTestId("board-lane-scroll-container").hasAttribute("tabindex")).toBe(
      false
    );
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
    // Same lane, so only status and rank move - priority is not part of this PATCH.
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

/** What the board and its priority picker read for the child of ACME-1. */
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

function priorityCard(): HTMLElement {
  return screen.getByRole("article", { name: "CORE-1 Plan the work" });
}

function priorityPicker(): HTMLElement {
  return within(priorityCard()).getByRole("combobox", { name: "Priority of CORE-1" });
}

test("picking P1 on an inherited P0 board card gives it its own P1 before the answer", async () => {
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup } = renderBoard({}, undefined, [priorityChild], "/projects/CORE", true);
  try {
    const card = await screen.findByRole("article", { name: "CORE-1 Plan the work" });
    const before = card.textContent;
    await user.selectOptions(priorityPicker(), "1");
    await waitFor(() =>
      expect(patchIssue, "board pick PATCH").toHaveBeenCalledWith(
        "CORE-1",
        { priority: 1 },
        keyedAttempt
      )
    );
    expect(
      within(priorityCard()).queryByText("P1", { selector: "span" }),
      "board's optimistic own P1 badge"
    ).toBeVisible();
    expect(
      within(priorityCard()).queryByRole("link", { name: "ACME-1" }),
      "board's own P1 has no source"
    ).toBeNull();
    expect(before, "board card's confirmed badge before the pick").toContain("P0 · from ACME-1");
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("clearing an own P2 on the board keeps P2 pending until the answer says it inherits P0", async () => {
  const user = userEvent.setup();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const list = [ownP2Child];
  const { cleanup } = renderBoard({}, undefined, list, "/projects/CORE", true);
  try {
    await screen.findByRole("article", { name: "CORE-1 Plan the work" });
    await user.selectOptions(priorityPicker(), "");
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

test("a refused board priority pick restores the inherited P0 and offers Retry", async () => {
  const user = userEvent.setup();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  // The flat board keeps the same picker mounted while it draws the pick and its refusal.
  const { cleanup } = renderBoard({}, undefined, [priorityChild]);
  try {
    await screen.findByRole("article", { name: "CORE-1 Plan the work" });
    await user.selectOptions(priorityPicker(), "1");
    await waitFor(() =>
      expect(patchIssue, "refused board pick PATCH").toHaveBeenCalledWith(
        "CORE-1",
        { priority: 1 },
        keyedAttempt
      )
    );
    await act(async () => {
      save.reject(new ApiError(403, { code: "FORBIDDEN", error: "write refused" }));
    });
    const alert = await within(priorityCard()).findByRole("alert");
    expect(alert, "board priority refusal line").toHaveTextContent(
      "Could not update the priority of CORE-1."
    );
    expect(
      within(alert).getByRole("button", { name: "Retry" }),
      "board priority refusal Retry"
    ).toBeEnabled();
    expect(priorityCard(), "board badge restored after refusal").toHaveTextContent(
      "P0 · from ACME-1"
    );
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("with lanes on, the first roving key before anything is focused lands in the first lane's first cell, not flat cross-lane order", async () => {
  const user = userEvent.setup();
  // CORE-1 (P3) sorts first by rank in the merged Todo column a flat board would use; the fix
  // lands in the first swimlane (P0) instead, on CORE-2.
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

const boardListKey = ["issues", "project", "CORE"] as const;

test("a board refetch already on the wire when a card moves is dropped: the card stays where it moved and keeps focus", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const patchIssue = patchInFlight();
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const bravo = within(board).getByRole("article", { name: "CORE-2 Bravo" });
    // An event-stream refetch goes out before the move, and its answer - the board as it was -
    // arrives after the move has placed the card.
    const inFlight = Promise.withResolvers<IssueSummary[]>();
    listIssues.mockImplementationOnce(() => inFlight.promise);
    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
    });
    await waitFor(() => expect(listIssues).toHaveBeenCalledTimes(2));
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
    // The stale answer, had it landed, has notified the board by now: query-core notifies on a
    // zero-delay timer queued when the data is written, ahead of this one.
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
    const bravo = within(board).getByRole("article", { name: "CORE-2 Bravo" });
    act(() => bravo.focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    await waitFor(() =>
      expect(articleLabels(inProgress)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"])
    );
    expect(listIssues).toHaveBeenCalledTimes(1);

    // An event arrives while the PATCH is unanswered. The server has not applied the move, so a
    // GET now would answer with Bravo still in Todo: none goes out.
    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
    });
    expect(listIssues).toHaveBeenCalledTimes(1);
    expect(articleLabels(inProgress)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"]);

    // The server applies the move and answers; the refetch goes out and reads the moved board.
    listIssues.mockResolvedValue(
      keyboardIssues.map((entry) =>
        entry.key === "CORE-2" ? { ...entry, status: "in_progress" } : entry
      )
    );
    await act(async () => {
      answer.resolve({ ...patched, key: "CORE-2", status: "in_progress" });
    });
    await waitFor(() => expect(listIssues.mock.calls.length).toBeGreaterThan(1));
    await waitFor(() => expect(queryClient.getQueryState(boardListKey)?.fetchStatus).toBe("idle"));
    expect(articleLabels(inProgress)).toEqual(["CORE-2 Bravo", "CORE-4 Delta"]);
    expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

// A Board card is a row of its column's list. A refetch that takes the card holding the focus off
// the board - another reader moved its issue on - is a loss the reader did not cause, so with the
// board in the page's main content, as the shell draws it, the focus goes into no other card: the
// reader's next key acts on no card they did not pick.
test("a card a refetch takes away from under the focus hands it to no other card", async () => {
  const listIssues = spyOn(api, "listIssues").mockResolvedValue(keyboardIssues);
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

test("Enter and o open the focused card once, p focuses its priority select, Escape returns to the card and then out", async () => {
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
    const select = within(alpha).getByRole("combobox", { name: "Priority of CORE-1" });
    expect(select).toHaveFocus();
    // Single letters never fire on an editable target.
    await user.keyboard("j");
    expect(select).toHaveFocus();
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

// The click the browser fires after a drop is the drag's, however late the main thread delivers
// it: a busy tab can take far longer than any window of milliseconds between the drop and the
// click, and a drop that navigates to the issue page loses the board the reader was arranging.
/** Press a card and move far enough to lift it, then release it where it was picked up. */
async function dropInPlace(card: HTMLElement): Promise<void> {
  await act(async () => {
    // dnd-kit's pointer sensor is driven by this mouse press; user-event's pointer API sends a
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

/** The card as the drop re-rendered it: the drag replaces the node it began on. */
async function droppedCard(): Promise<HTMLElement> {
  return within(await screen.findByRole("region", { name: "Project board" })).getByRole("article", {
    name: "CORE-1 Alpha",
  });
}

/** Wait until a click reaches React again: dnd-kit stops click propagation for 50 ms after a
 * drop, so a route is no evidence of what a click did until that listener is gone. The fake
 * clock the test installed moves past the 50 ms, so that timer has fired when this resolves.
 * Every row that drags installs that clock before its drag and ends through this: the listener
 * is on `document`, which the next row shares, and on the real clock a row that ends inside
 * the 50 ms hands it the next row, whose first click then never reaches its target. */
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
    // The click reaches the page a second later, as a stalled main thread delivers it. What
    // stops the browser following the anchor is the board cancelling the click
    // (`defaultPrevented`); a rendered route would say nothing, since dnd-kit's own
    // `stopPropagation` keeps this click from React for 50 ms after the drop either way.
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

// Only the drag's own click is the drag's. A drop draws no click of its own on every surface -
// a touch drag makes no tap, and a cancelled drag releases outside the page - so the mark a
// drop leaves must not outlive the gesture that follows it, by pointer or by key.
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

// Escape cancels a drag, and that key drops the mark like any other press, so the cancel has to
// put it back: the button is still down, and its release draws the same trailing click a drop
// does (`onDragCancel` on the board's `DndContext`).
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
      // dnd-kit's own cancel reads `code`, not `key` (`core.esm.js` `handleKeydown`), and this
      // key is one step of the mouse drag above, which user-event cannot drive.
      fireEvent.keyDown(document, { code: "Escape", key: "Escape" });
    });
    await act(async () => {
      // The release of that same drag, with the button still down.
      fireEvent.mouseUp(document, { clientX: 10, clientY: 40 });
    });
    // The cancel landed: the lifted card is no longer the one dnd-kit is dragging.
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

// The press of a pointer drops the mark as a key press does. `fireEvent.mouseDown` emits no
// `pointerdown`, so the drag above cannot reach that listener; this row presses one itself.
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
      // The press and the click it draws are one gesture in one task, which user-event's own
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

// The mark is the board's own: a link anywhere else on the page follows itself while one is
// pending, which is the whole point of the containment test on the click's target.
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

// The control row's filters on the board: Todo holds Alpha, Bravo, Charlie; only Alpha and Charlie
// contain an "h", so `?q=h` hides Bravo (and In progress's Delta).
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
    // The column header counts what is on screen, not the whole column.
    expect(within(todo).getByTestId("board-column-header")).toHaveTextContent("2");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    expect(within(inProgress).queryAllByRole("article")).toHaveLength(0);
    expect(within(inProgress).getByTestId("board-column-header")).toHaveTextContent("0");

    // A keyboard move computes against the visible column: Alpha lands after Charlie, the
    // hidden Bravo is not a neighbour, and the announcement counts 2 visible cards.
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

test("Needs you and Unread from the URL keep only matching cards on the board", async () => {
  const { cleanup } = renderBoard(
    {
      "CORE-1": { dismissed: [], last_read_seq: 1, pinned: false, seq: 0 },
      "CORE-2": { dismissed: [], last_read_seq: 1, pinned: false, seq: 0 },
      "CORE-3": { dismissed: [], last_read_seq: 1, pinned: false, seq: 0 },
    },
    undefined,
    [
      issue({ key: "CORE-1", last_seq: 4, open_asks: 1, status: "todo", title: "Wanted" }),
      issue({ key: "CORE-2", last_seq: 4, open_asks: 0, status: "todo", title: "No asks" }),
      issue({ key: "CORE-3", last_seq: 1, open_asks: 2, status: "todo", title: "Already read" }),
    ],
    "/projects/CORE?needs-you=1&unread=1"
  );
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const todo = within(board).getByRole("region", { name: "Todo" });
    await waitFor(() =>
      expect(
        within(todo)
          .getAllByRole("article")
          .map((node) => node.getAttribute("aria-label"))
      ).toEqual(["CORE-1 Wanted"])
    );
    expect(within(todo).getByTestId("board-column-header")).toHaveTextContent("1");
  } finally {
    cleanup();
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
  // The server answers the labelled query without the unlabelled card.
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
    // The unfiltered list's ranks changed too: both queries refetch.
    expect(queryClient.getQueryState(labelledKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(baseKey)?.isInvalidated).toBe(true);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

// The Board's control row (`ControlRow`): the trigger over the filter panel, the chips of the
// narrowings that are on, and the open-or-closed state the reader's browser keeps under
// `project.issue-filters`.
function LocationSearch(): ReactNode {
  return <output data-testid="location-search">{useLocation().search}</output>;
}

/** Opens the row's filter panel if it is closed. */
async function openFilters(): Promise<void> {
  const user = userEvent.setup();
  const disclosure = await screen.findByRole("button", { name: /^Filters · \d+$/ });
  if (disclosure.getAttribute("aria-expanded") === "false") {
    await user.click(disclosure);
  }
}

/** Opens the `Labels` picker inside the filter panel if it is closed and toggles one option. */
async function pickOption(picker: "Labels", option: string): Promise<void> {
  const user = userEvent.setup();
  const trigger = screen.getByRole("button", { name: new RegExp(`^${picker}( · \\d+)?$`) });
  if (trigger.getAttribute("aria-expanded") === "false") {
    await user.click(trigger);
  }
  await user.click(screen.getByRole("option", { name: option }));
}

function renderControlRow(
  list: IssueSummary[],
  state: UserState = {},
  initialEntry = "/projects/CORE",
  login = "alice"
) {
  const listIssues = spyOn(api, "listIssues").mockImplementation(async (options = {}) => {
    const labels = options.label ?? [];
    return labels.length === 0
      ? list
      : list.filter((entry) => labels.every((label) => (entry.labels ?? []).includes(label)));
  });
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
  const user = userEvent.setup();
  const { getMyState, listIssues, view } = renderControlRow([
    issue({ key: "CORE-1", open_asks: 1, title: "Answer me" }),
    issue({ key: "CORE-2", title: "Quiet" }),
  ]);

  try {
    await screen.findByText("Answer me");
    await openFilters();
    await user.click(screen.getByRole("button", { name: "Needs you" }));
    expect(screen.getByText("Answer me")).toBeTruthy();
    expect(screen.queryByText("Quiet")).not.toBeInTheDocument();
    expect(screen.getByTestId("location-search").textContent).toBe("?needs-you=1");
    await user.click(screen.getByRole("button", { name: "Remove Needs you filter" }));
    expect(screen.getByTestId("location-search").textContent).toBe("");
    expect(await screen.findByText("Quiet")).toBeTruthy();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
  }
});

test("Unread keeps only issues with events past last_read_seq and lives in the URL", async () => {
  const user = userEvent.setup();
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
    await user.click(screen.getByRole("button", { name: "Unread" }));
    expect(screen.getByRole("link", { name: /CORE-1.*Unread/ })).toBeTruthy();
    expect(screen.queryByText("Read")).not.toBeInTheDocument();
    expect(screen.getByTestId("location-search").textContent).toBe("?unread=1");
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
  }
});

test("label chips send every selection to the API and retain only AND matches", async () => {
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
    // The board draws the labelled list once that request has answered, not when it is made.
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
    await user.click(screen.getByRole("button", { name: "Labels · 1" }));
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
    await user.click(screen.getByRole("button", { name: "Remove Search: guid filter" }));

    // Clicking into the search box, a press outside the filter panel, closed the panel and the
    // label picker in it, as it does in a browser; Clear labels is inside that panel, so the
    // reader opens it again.
    await openFilters();
    await user.click(screen.getByRole("button", { name: "Labels · 2" }));
    await user.click(screen.getByRole("button", { name: "Clear labels" }));
    expect(screen.getByTestId("location-search").textContent).toBe("");
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

test("a search restored from ?q= narrows the list before anyone types", async () => {
  const { getMyState, listIssues, view } = renderControlRow(
    [issue({ key: "CORE-1", title: "Guidance" }), issue({ key: "CORE-2", title: "Navigation" })],
    {},
    "/projects/CORE?q=guid"
  );

  try {
    await screen.findByText("Guidance");
    expect(screen.queryByText("Navigation")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Remove Search: guid filter" })).toBeTruthy();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
  }
});

test("the search filter writes at most SEARCH_QUERY_MAX characters into the page URL", async () => {
  const user = userEvent.setup();
  const { getMyState, listIssues, view } = renderControlRow([
    issue({ key: "CORE-1", title: "Guidance" }),
  ]);

  try {
    await screen.findByText("Guidance");
    await openFilters();
    await user.click(screen.getByRole("searchbox", { name: "Search issues" }));
    await user.paste("x".repeat(SEARCH_QUERY_MAX + 500));
    const written = new URLSearchParams(screen.getByTestId("location-search").textContent ?? "");
    expect(written.get("q")).toBe("x".repeat(SEARCH_QUERY_MAX));
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

test("a ?q= over the cap from a link is cut on a code point, never leaving half an emoji", async () => {
  const user = userEvent.setup();
  const long = `${"x".repeat(SEARCH_QUERY_MAX - 1)}😀`;
  const { getMyState, listIssues, view } = renderControlRow(
    [issue({ key: "CORE-1", title: "Guidance" })],
    {},
    `/projects/CORE?q=${encodeURIComponent(long)}`
  );

  try {
    await openFilters();
    const search = screen.getByRole("searchbox", { name: "Search issues" });
    await user.clear(search);
    await user.click(search);
    await user.paste(`${long}y`);
    const written = new URLSearchParams(screen.getByTestId("location-search").textContent ?? "");
    expect(written.get("q")).toBe("x".repeat(SEARCH_QUERY_MAX - 1));
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

test("collapses filter controls by default and retains the disclosure preference per login", async () => {
  const user = userEvent.setup();
  window.localStorage.clear();
  const { getMyState, listIssues, view } = renderControlRow([issue({ title: "Core work" })]);

  try {
    await screen.findByText("Core work");
    const disclosure = screen.getByRole("button", { name: "Filters · 0" });
    expect(disclosure).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: "Labels" })).not.toBeInTheDocument();

    await user.click(disclosure);
    await user.click(screen.getByRole("button", { name: "Needs you" }));
    expect(screen.getByRole("button", { name: "Filters · 1" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    await user.click(screen.getByRole("button", { name: "Filters · 1" }));
    await user.click(screen.getByRole("button", { name: "Remove Needs you filter" }));
    expect(screen.getByRole("button", { name: "Filters · 0" })).toBeTruthy();
    expect(
      window.localStorage.getItem(userPreferenceStorageKey("alice", "project.issue-filters"))
    ).toBe("collapsed");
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
      expect(screen.getByRole("button", { name: "Filters · 0" })).toHaveAttribute(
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

test("a pending viewer keeps a URL-only filter disclosure collapsed without persisting", async () => {
  const pendingKey = "dispatch.project.issue-filters:undefined";
  window.localStorage.removeItem(pendingKey);
  const whoAmI = spyOn(api, "whoAmI").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([
    issue({ key: "CORE-1", title: "Guidance" }),
  ]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE?q=guid"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueBoard project="CORE" showEdges />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const disclosure = await screen.findByRole("button", { name: "Filters · 1" });
    expect(disclosure).toHaveAttribute("aria-expanded", "false");
    expect(window.localStorage.getItem(pendingKey)).toBeNull();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    whoAmI.mockRestore();
    window.localStorage.removeItem(pendingKey);
  }
});

test("a ?status= in the URL is neither counted nor chipped by the control row", async () => {
  const { getMyState, listIssues, view } = renderControlRow(
    [issue({ title: "Core work" })],
    {},
    "/projects/CORE?label=x&status=done"
  );

  try {
    await screen.findByRole("button", { name: "Filters · 1" });
    expect(screen.queryByRole("button", { name: "Status" })).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Remove Status: Done filter" })
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Remove Label: x filter" })).toBeTruthy();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

// INFRA-3135, review round 1 (the architect's rule of 2026-11-15): the stored choice opens or
// shuts the panel as the Board loads and takes no focus, and only the reader's own open or close
// writes it.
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
    const trigger = screen.getByRole("button", { name: "Filters · 1" });
    // Nothing is stored and a filter is on: the panel stands open, as the stored choice says.
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    const panel = screen.getByRole("dialog", { name: "Filters" });
    // The focus starts where the page starts, not on the panel's first control.
    expect(within(panel).getByRole("button", { name: "Labels · 1" })).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBeNull();

    // The reader's own press closes it, and their next one opens it with the focus in it.
    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("collapsed");
    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("expanded");
    expect(
      within(screen.getByRole("dialog", { name: "Filters" })).getByRole("button", {
        name: "Labels · 1",
      })
    ).toHaveFocus();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    listIssues.mockRestore();
    window.localStorage.clear();
  }
});

test("the trigger's press either way, Escape and a press outside that closes the panel each write the stored choice", async () => {
  const user = userEvent.setup();
  window.localStorage.clear();
  const { getMyState, listIssues, view } = renderControlRow([issue({ title: "Core work" })]);

  try {
    await screen.findByText("Core work");
    const trigger = screen.getByRole("button", { name: "Filters · 0" });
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

test("nothing but the reader's open and close writes the stored choice: not a press while the panel is shut, a chip's removal or a press in the Labels list", async () => {
  const user = userEvent.setup();
  // Every write of the stored choice, in order, kept by a storage that counts them.
  const storage = installCountingStorage({ [PANEL_CHOICE]: "collapsed" });
  const { getMyState, listIssues, view } = renderControlRow(
    [issue({ labels: ["bug"], title: "Core work" })],
    {},
    "/projects/CORE?label=bug&needs-you=1"
  );

  try {
    await screen.findByRole("button", { name: "Filters · 2" });
    const trigger = screen.getByRole("button", { name: "Filters · 2" });
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    // A press while the panel is shut.
    await user.click(screen.getByRole("searchbox", { name: "Search issues" }));
    // A chip's removal.
    await user.click(screen.getByRole("button", { name: "Remove Needs you filter" }));
    expect(screen.getByRole("button", { name: "Filters · 1" })).toBe(trigger);
    expect(storage.writes.filter(([key]) => key === PANEL_CHOICE)).toEqual([]);

    // One open, one close, and between them a pick in the Labels list and the Escape that
    // closes that list alone.
    await user.click(trigger);
    await pickOption("Labels", "bug");
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    await user.keyboard("{Escape}");
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(storage.writes.filter(([key]) => key === PANEL_CHOICE)).toEqual([
      [PANEL_CHOICE, "expanded"],
      [PANEL_CHOICE, "collapsed"],
    ]);
  } finally {
    view.unmount();
    storage.restore();
    getMyState.mockRestore();
    listIssues.mockRestore();
  }
});

// A move the reader stopped may have been made: the board goes back to where the page read it,
// reads itself again, and says so, rather than a failure it cannot know of.
test("a move the reader stopped says it may have been made, not that it failed", async () => {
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
    await stopTheLateWrite(queryClient);
    await act(async () => moved);
    expect(hook.result.current.error).toBe(
      stoppedWriteNote("the move of CORE-1", "made", {
        anew: "The board is read again from Dispatch, and moving the card again sends a new move.",
      })
    );
  } finally {
    realClock();
    hook.unmount();
    queryClient.clear();
    patchIssue.mockRestore();
    listIssues.mockRestore();
  }
});

// The board's rows of the parent-status question's state table (INFRA-4731's plan, "Lists named
// before code"). A card with a parent or an open child (`progress.children`) moves to another
// status only after the rule's dry run; the route's answers are the real server's
// (`status-change-fixtures.ts`).

/** CORE-1 in Todo, a card with one open child. */
const parentCard = issue({
  key: "CORE-1",
  progress: { children: { done: 0, total: 1 }, tasks: null },
  rank: "a",
  status: "todo",
  title: "Parent",
});

/** CORE-1 with a child in work, then two cards with neither a parent nor a child. */
const parentIssues: IssueSummary[] = [
  parentCard,
  issue({ key: "CORE-2", rank: "b", status: "todo", title: "Bravo" }),
  issue({ key: "CORE-3", rank: "c", status: "in_progress", title: "Charlie" }),
];

/** Which request of the route `input` is: a dry run or a write, with `include_children` or not. */
function statusChangeOf(input: { dry_run?: boolean; include_children?: boolean }): string {
  const option = input.include_children === true ? "include_children" : "another option";
  return `${input.dry_run === true ? "dry run" : "write"} with ${option}`;
}

/** A move that asks: its own dry run is refused by the rule (ACME-4's child in work), once `held`
 *  settles where a row holds it, `include_children`'s dry run answers, `unlink_children`'s is held,
 *  and `write` answers the status change with the option. */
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
      first = hook.result.current.moveCard("CORE-1", "in_progress", 0);
      second = hook.result.current.moveCard("CORE-2", "in_progress", 0);
      await settle();
    });
    expect(statusChanges).toHaveBeenCalledTimes(1);
    // The card being checked has not moved; the second has, and its PATCH waits its turn.
    const statusOf = (key: string) =>
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === key)
        ?.status;
    expect(statusOf("CORE-1")).toBe("todo");
    expect(statusOf("CORE-2")).toBe("in_progress");
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      dryRun.resolve(fixtureAnswer("dry-run"));
      await first;
      await second;
    });
    expect(patchIssue.mock.calls.map(([key, input]) => [key, input.status])).toEqual([
      ["CORE-1", "in_progress"],
      ["CORE-2", "in_progress"],
    ]);
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

/** A dialog of another part of the page, open over the board: `useDialog` takes the focus as it
 *  opens and gives it to its control a frame later. */
function AnotherDialog(): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: () => {}, open: true });
  return (
    <div aria-label="Another dialog" ref={dialog.containerRef} role="dialog">
      <button type="button">In another dialog</button>
    </div>
  );
}

// INFRA-3135: a keyboard move the rule's dry run checks first places the card only once the dry
// run answers. The focus follows the card then only while it stands in the card the reader's press
// moved: on the card itself, or on a control inside it, as a Tab onto the card's own link leaves
// it. The board's draw of the card in its new column takes that control away with the card, so
// the focus goes with the card. A reader who has moved on keeps their place: here `j` to the next
// card, or a blur that puts the focus on the body, as a click on a blank spot of the page's shell
// does in Chromium and WebKit. That draw removes the node the press focused, so after it the body
// tells nothing: only what the move read as it placed the card tells the reader's blur from the
// card's going. Another dialog open over the board is no place the press left the focus: with the
// focus on the body under it, as a press on its text leaves it, the move takes no focus to the
// card behind it.
for (const reader of [
  "stayed",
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
    const { cleanup } = renderBoard({}, undefined, parentIssues);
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
      const inProgress = within(board).getByRole("region", { name: "In progress" });
      await waitFor(() =>
        expect(within(inProgress).getByRole("article", { name: "CORE-1 Parent" })).toBeDefined()
      );
      expect(pressed).not.toBeInTheDocument();
      await afterFrameAndTasks();
      const kept = {
        "moved on": bravo,
        "opened another dialog and put the focus on the body": document.body,
        "put the focus on the body": document.body,
        "put the focus on the card's own link": within(inProgress).getByRole("article", {
          name: "CORE-1 Parent",
        }),
        stayed: within(inProgress).getByRole("article", { name: "CORE-1 Parent" }),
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

/** What holds the focus, as a string a failed assertion prints whole: the page's body, else the
 *  name of what holds it, with the Board column it stands in. */
function boardFocus(): string {
  const focused = document.activeElement;
  if (!(focused instanceof HTMLElement) || focused === document.body) return "the body";
  const column = focused.closest<HTMLElement>("[data-board-column]")?.dataset.boardColumn;
  const name = focused.getAttribute("aria-label") ?? focused.textContent?.trim() ?? focused.tagName;
  return column === undefined ? name : `${name} in ${column}`;
}

/** Makes the test's document drop the focus from a control taken out of the page as Chromium and
 *  WebKit do, with a `blur` and a `focusout` on it as it goes. happy-dom, as Firefox does, sends
 *  neither. Answers what gives happy-dom its own removal back. */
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

/** A key pressed with Meta as macOS sends one, ⌘C say: Meta's keydown and the key's, on `target`,
 *  and no keyup, which Chromium and WebKit do not send for a key released while Meta is held. */
function metaKeyDown(target: Element, key: string, code: string): void {
  act(() => {
    target.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, code: "MetaLeft", key: "Meta", metaKey: true })
    );
    target.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, code, key, metaKey: true }));
  });
}

/** A pointer press on `target` as an engine sends one a hand holds for 100 ms: its `pointerdown`
 *  and the focus it moves, onto `focus`, or off what holds it onto the body where `focus` is null;
 *  then its `pointerup` and its `click`, or its `pointercancel` and no click. */
async function pressFor100ms(
  target: Element,
  focus: HTMLElement | null,
  end: "pointercancel" | "pointerup"
): Promise<void> {
  act(() => {
    target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    const focused = document.activeElement;
    if (focus !== null) focus.focus();
    else if (focused instanceof HTMLElement) focused.blur();
  });
  await act(() => Bun.sleep(100));
  act(() => {
    target.dispatchEvent(new PointerEvent(end, { bubbles: true }));
    if (end === "pointerup" && target instanceof HTMLElement) target.click();
  });
}

/** A keyboard move the rule's dry run checks first, as the reader's act is handed it while that
 *  dry run is out. */
interface CheckedMove {
  /** CORE-1's card, which the move takes from Todo to In progress. */
  readonly pressed: HTMLElement;
  /** What the case puts back as it ends, beside the move's own. */
  readonly restores: (() => void)[];
  readonly user: UserEvent;
}

/** What the reader does while a checked move's dry run is out. */
type BoardReader = (move: CheckedMove) => Promise<void>;

/** A control of the page outside the board, as the shell's own are: drawn beside the board for a
 *  case, taken away as the case ends. Answers it and what takes it out of the page. */
function outsideTheBoard(move: CheckedMove): { button: HTMLElement; unmount: () => void } {
  const { unmount } = render(<button type="button">Outside the board</button>);
  move.restores.push(unmount);
  return { button: screen.getByRole("button", { name: "Outside the board" }), unmount };
}

// The Board draws no selection bar, so the bar's hand-off has no case here: its keyboard move has
// a hand-off of its own, and two of its rules are of the bar's kind. The body counts as the place
// the press left only where the press's own card went away, and a focus the reader put elsewhere
// is theirs (`focusAfterMove`). Each is read here for each kind of act a reader makes while a
// checked keyboard move's dry run is out, each sent as an engine sends it.
describe("the Board's hand-off after a checked keyboard move, for each kind of the reader's act", () => {
  /** Shift+L on CORE-1 of `parentIssues`, whose open child sends the move to the rule's dry run
   *  first, held while the reader does `reader`. The dry run then answers, which places the card:
   *  the board draws it in In progress and takes its node in Todo away. Answers where the focus
   *  rests a frame and two tasks after that draw (`boardFocus`). */
  async function afterCheckedMove(reader: BoardReader): Promise<string> {
    const user = userEvent.setup();
    const dryRun = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
    const patchIssue = patchInFlight();
    const { cleanup } = renderBoard({}, undefined, parentIssues);
    const restores: (() => void)[] = [];
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      const pressed = within(board).getByRole("article", { name: "CORE-1 Parent" });
      act(() => pressed.focus());
      await user.keyboard("{Shift>}L{/Shift}");
      await waitFor(() => expect(statusChanges).toHaveBeenCalledTimes(1));
      await reader({ pressed, restores, user });
      await act(async () => {
        dryRun.resolve(fixtureAnswer("dry-run"));
        await settle();
      });
      const inProgress = within(board).getByRole("region", { name: "In progress" });
      await waitFor(() =>
        expect(within(inProgress).getByRole("article", { name: "CORE-1 Parent" })).toBeDefined()
      );
      expect(pressed).not.toBeInTheDocument();
      await afterFrameAndTasks();
      return boardFocus();
    } finally {
      for (const restore of restores.reverse()) restore();
      cleanup();
      patchIssue.mockRestore();
      statusChanges.mockRestore();
    }
  }

  // The board's draw of the card in its new column takes the card's node away, and the focus on
  // it, or on the card's own link a Tab put it on, drops onto the body: that body is the place the
  // press left, so the focus follows the card. So it does whatever the reader did meanwhile that
  // left the focus in the card - a key, a key pressed with Meta, a wheel, a window blur - and
  // whether the engine sends a focusout as the node goes or not.
  const followed: readonly (readonly [string, BoardReader])[] = [
    [
      "a Tab onto the card's own link, a key with its own keyup",
      async ({ pressed, user }) => {
        await user.keyboard("{Tab}");
        expect(pressed.contains(document.activeElement)).toBe(true);
      },
    ],
    [
      "⌘C on the card, whose keyup never comes",
      async ({ pressed }) => metaKeyDown(pressed, "c", "KeyC"),
    ],
    [
      "a wheel over the card",
      async ({ pressed }) => {
        act(() => {
          pressed.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        });
      },
    ],
    [
      "a window blur",
      async () => {
        act(() => {
          window.dispatchEvent(new Event("blur"));
        });
      },
    ],
    [
      "nothing, and the engine's focusout as the card's node goes (Chromium, WebKit)",
      async ({ restores }) => {
        restores.push(blurOnRemoval());
      },
    ],
    ["nothing, and no focusout as the card's node goes (Firefox)", async () => undefined],
  ];
  for (const [what, reader] of followed) {
    test(`the body the card's own going leaves counts as the place the press left, so the focus follows the card (the reader: ${what})`, async () => {
      expect(await afterCheckedMove(reader)).toBe("CORE-1 Parent in in_progress");
    });
  }

  // A press of the reader's on a blank spot moves the focus off the card onto the body while the
  // card is still drawn: that body is theirs, not the place the press left, so the focus stays
  // there once the card is placed, whether the press ends in its click or the engine cancels it.
  const blank: readonly (readonly [string, BoardReader])[] = [
    [
      "a press on a blank spot held 100 ms, then its click",
      () => pressFor100ms(document.body, null, "pointerup"),
    ],
    [
      "a press on a blank spot the engine cancels",
      () => pressFor100ms(document.body, null, "pointercancel"),
    ],
  ];
  for (const [what, reader] of blank) {
    test(`a body the reader's own press left while the card was still drawn is not the place the press left, so the focus stays there (the reader: ${what})`, async () => {
      expect(await afterCheckedMove(reader)).toBe("the body");
    });
  }

  // A focus the reader put elsewhere while the dry run is out is theirs: on the next card, on a
  // control outside the board, or on the body where that control has since gone, whether the
  // engine sends a focusout as it goes or not. The move takes no focus to the card it places.
  const elsewhere: readonly (readonly [string, BoardReader, string])[] = [
    [
      "j to the next card, a key with its own keyup",
      async ({ user }) => {
        await user.keyboard("j");
      },
      "CORE-2 Bravo in todo",
    ],
    [
      "a press held 100 ms on a control outside the board, then its click",
      async (move) => {
        const { button } = outsideTheBoard(move);
        await pressFor100ms(button, button, "pointerup");
      },
      "Outside the board",
    ],
    [
      "a press on a control outside the board that the engine cancels",
      async (move) => {
        const { button } = outsideTheBoard(move);
        await pressFor100ms(button, button, "pointercancel");
      },
      "Outside the board",
    ],
    [
      "a click on a control outside the board, which then leaves the page with the engine's focusout (Chromium, WebKit)",
      async (move) => {
        const { button, unmount } = outsideTheBoard(move);
        await move.user.click(button);
        move.restores.push(blurOnRemoval());
        unmount();
      },
      "the body",
    ],
    [
      "a click on a control outside the board, which then leaves the page with no focusout (Firefox)",
      async (move) => {
        const { button, unmount } = outsideTheBoard(move);
        await move.user.click(button);
        unmount();
      },
      "the body",
    ],
  ];
  for (const [what, reader, kept] of elsewhere) {
    test(`a focus the reader put elsewhere while the dry run is out is theirs, and the placed card takes none of it (the reader: ${what})`, async () => {
      expect(await afterCheckedMove(reader)).toBe(kept);
    });
  }
});

// The rule's question takes the focus as it opens and gives it back as it closes
// (`useDialog`). A keyboard move whose card a choice of the question places takes the focus to
// that card only where the question took the focus from the card the press moved, or from a
// control inside it, as a Tab onto the card's own link leaves it while the move's dry run is out.
// A reader who puts the focus on the body while the move's dry run is out has the question open
// on the body: once the choice has placed the card and the question has closed, the focus stays
// on the body.
for (const opener of ["the pressed card", "the pressed card's own link", "the body"] as const) {
  test(`board: asking - a choice that places a keyboard move's card takes the focus to it only where the question took the focus from that card or a control inside it (the question opened on ${opener})`, async () => {
    const user = userEvent.setup();
    const refusal = Promise.withResolvers<void>();
    const statusChanges = answerTheQuestion(async () => fixtureAnswer("changed"), refusal.promise);
    const patchIssue = patchInFlight();
    const { cleanup } = renderBoard({}, undefined, parentIssues);
    cardStandsAt({ status: "in_progress" });
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      const pressed = within(board).getByRole("article", { name: "CORE-1 Parent" });
      act(() => pressed.focus());
      await user.keyboard("{Shift>}L{/Shift}");
      await waitFor(() => expect(statusChanges).toHaveBeenCalledTimes(1));
      if (opener === "the body") {
        act(() => pressed.blur());
        expect(document.body).toHaveFocus();
      }
      if (opener === "the pressed card's own link") {
        expect(focusTitleLink(pressed, "CORE-1")).toHaveFocus();
      }
      refusal.resolve();
      const question = await screen.findByRole("dialog", { name: "Move CORE-1 to In progress?" });
      const moveThem = within(question).getByRole("button", { name: "Move them with it" });
      await waitFor(() => expect(moveThem).toBeEnabled());
      await user.click(moveThem);
      const inProgress = within(board).getByRole("region", { name: "In progress" });
      await waitFor(() =>
        expect(within(inProgress).getByRole("article", { name: "CORE-1 Parent" })).toBeDefined()
      );
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await afterFrameAndTasks();
      expect(
        opener === "the body"
          ? document.body
          : within(inProgress).getByRole("article", { name: "CORE-1 Parent" })
      ).toHaveFocus();
    } finally {
      cleanup();
      patchIssue.mockRestore();
      statusChanges.mockRestore();
    }
  });
}

test("board: checking - the dry run answers 200, and the move goes as today", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const statusChanges = answerStatusChanges().mockResolvedValue(fixtureAnswer("dry-run"));
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    await act(() => hook.result.current.moveCard("CORE-1", "in_progress", 1));
    expect(statusChanges).toHaveBeenCalledWith(
      "CORE-1",
      { dry_run: true, status: "in_progress" },
      keyedAttempt
    );
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-1",
      { rank: { after: "CORE-3" }, status: "in_progress" },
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

// The board's list keeps the rank a card stood at before a move of it until the list is read
// again, and that read is not awaited, so a second drag of the card in that window would hold
// its own place to a rank Dispatch no longer holds and that place would not be kept. The place
// of the first move puts the rank Dispatch answered it with into the list, so the second press
// records what Dispatch holds.
test("board: checking - a second drag of a card pressed after the first move's PATCH answered, before the list is read again, writes its place", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const statusChanges = answerStatusChanges().mockResolvedValue(fixtureAnswer("dry-run"));
  // Dispatch ranks the card anew at each move, as it does for a move into a cell of its own.
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) => ({
    ...patched,
    rank: "m",
    status: typeof input.status === "string" ? input.status : patched.status,
  }));
  const hook = renderMoves(queryClient);
  try {
    await act(() => hook.result.current.moveCard("CORE-1", "in_progress", 1));
    expect(patchIssue).toHaveBeenCalledTimes(1);
    // The list is not read again before the second press, and Dispatch answers the read of the
    // card with the rank its first move gave it.
    cardStandsAt({ rank: "m", status: "in_progress" });

    await act(() => hook.result.current.moveCard("CORE-1", "testing", 0));
    expect(
      bodies(patchIssue),
      "the second drag held its place to the rank the card stood at before the first move"
    ).toEqual([
      { rank: { after: "CORE-3" }, status: "in_progress" },
      { rank: {}, status: "testing" },
    ]);
    expect(hook.result.current.error).toBeUndefined();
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
  const patchIssue = answerIssuePatches().mockResolvedValue({ ...patched, status: "in_progress" });
  cardStandsAt({ status: "in_progress" });
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCard("CORE-1", "in_progress", 1);
      await settle();
    });
    // Asking: the card has not moved, and nothing is written.
    expect(hook.result.current.question?.issues.map((entry) => entry.key)).toEqual(["ACME-5"]);
    expect(
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === "CORE-1")
        ?.status
    ).toBe("todo");
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      hook.result.current.question?.choose("include_children");
      await moved;
    });
    expect(statusChanges.mock.calls.map(([, input]) => statusChangeOf(input))).toContain(
      "write with include_children"
    );
    // The status is the status change's; the PATCH carries the card's place alone.
    expect(patchIssue).toHaveBeenCalledTimes(1);
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { rank: { after: "CORE-3" } }, keyedAttempt);
    expect(statusChanges.mock.invocationCallOrder.at(-1)).toBeLessThan(
      patchIssue.mock.invocationCallOrder[0] ?? 0
    );
    expect(
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === "CORE-1")
        ?.status
    ).toBe("in_progress");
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
  cardStandsAt({ status: "in_progress" });
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCard("CORE-1", "in_progress", 1);
      await settle();
    });
    await act(async () => {
      hook.result.current.question?.choose("include_children");
      await moved;
    });
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { rank: { after: "CORE-3" } }, keyedAttempt);
    expect(hook.result.current.error).toBe(staleBoardMessage);
    expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true);
    // The status change that landed is the only one: nothing puts the status back.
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
    // The card went back, and the question says why rather than the board's line.
    expect(
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === "CORE-2")
        ?.status
    ).toBe("todo");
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

/** How many board moves of CORE are pending: each holds every read of the project's issues
 *  (`boardMovesSettled`). */
const boardMovesPending = (queryClient: QueryClient) =>
  queryClient.isMutating({ mutationKey: boardMoveMutationKey("CORE") });

// The browser's Back while the board's question is open takes the board away. The move ends as
// Keep as it is would end it, so its turn of the board's scope ends: the project's lists are read
// again rather than wait on a question nobody can see, and nothing is written.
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
      moved = hook.result.current.moveCard("CORE-1", "in_progress", 1);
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
    ).toBe("todo");
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// A list read already on the wire when a card's move asks its question does not wait for the move,
// so it can fail while the question is open. The board then says it could not load the list, and
// the question stays: it belongs to the board's move, not to the list, and its answer ends the move
// that every later read of the list waits for.
test("board: asking - a list read that fails while the question is open leaves the question drawn, and its answer ends the move", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(() => new Promise<StatusChangeAnswer>(() => {}));
  const patchIssue = patchInFlight();
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, parentIssues);
  try {
    const shown = await screen.findByRole("region", { name: "Project board" });
    const inFlight = Promise.withResolvers<IssueSummary[]>();
    listIssues.mockImplementationOnce(() => inFlight.promise);
    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
    });
    await waitFor(() => expect(listIssues).toHaveBeenCalledTimes(2));
    act(() => within(shown).getByRole("article", { name: "CORE-1 Parent" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const question = await screen.findByRole("dialog", { name: "Move CORE-1 to In progress?" });
    expect(boardMovesPending(queryClient)).toBe(1);

    await act(async () => {
      inFlight.reject(new ApiError(500, { code: "INTERNAL", error: "the list failed" }));
    });
    await screen.findByText("Could not load board.");
    expect(screen.getByRole("dialog", { name: "Move CORE-1 to In progress?" })).toBe(question);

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

// A PATCH of a card the board knew no parent or open child of, refused by the rule, is followed
// by a read of the list, and the question opens without waiting for it: here the read never
// answers, as a read the browser cannot send does not while it is offline. The question's answer
// ends the move, and the read still out does not hold it.
test("board: a PATCH refused by the rule asks at once, whatever the list read that follows it does", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(() => new Promise<StatusChangeAnswer>(() => {}));
  const patchIssue = answerIssuePatches().mockRejectedValue(fixtureRefusal("conflict"));
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, parentIssues);
  try {
    const shown = await screen.findByRole("region", { name: "Project board" });
    expect(listIssues).toHaveBeenCalledTimes(1);
    listIssues.mockImplementation(() => new Promise<IssueSummary[]>(() => {}));
    act(() => within(shown).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const question = await screen.findByRole("dialog", { name: "Move CORE-2 to In progress?" });
    expect(patchIssue).toHaveBeenCalledTimes(1);
    // The read the refusal started is still out.
    expect(listIssues).toHaveBeenCalledTimes(2);
    expect(queryClient.getQueryState(["issues", "project", "CORE"])?.fetchStatus).toBe("fetching");
    // No dry run of the move itself went first: the board took the card for one the rule could
    // not refuse.
    expect(statusChanges.mock.calls.map(([key, input]) => [key, statusChangeOf(input)])).toEqual([
      ["CORE-2", "dry run with include_children"],
      ["CORE-2", "dry run with another option"],
    ]);

    await user.click(within(question).getByRole("button", { name: "Keep as it is" }));
    await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(patchIssue).toHaveBeenCalledTimes(1);
    expect(statusChanges.mock.calls.filter(([, input]) => input.dry_run !== true)).toEqual([]);
  } finally {
    cleanup();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// The board goes while the move's dry run is out. Where the rule asks nothing, the drop needs no
// answer of the person's, so its PATCH still goes, as a card with no parent is saved at once, and
// the board's move settles once it lands.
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
      moved = hook.result.current.moveCard("CORE-1", "in_progress", 1);
      await settle();
    });
    expect(boardMovesPending(queryClient)).toBe(1);

    hook.unmount();
    dryRun.resolve(fixtureAnswer("dry-run"));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await moved;
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-1",
      { rank: { after: "CORE-3" }, status: "in_progress" },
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

// Where the rule would refuse the drop, only the person could say what to do, and they have gone
// with the board: the question never opens, nothing is written, and the board's turn ends.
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
      moved = hook.result.current.moveCard("CORE-1", "in_progress", 1);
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

// A keyboard move of a card with a parent or an open child places nothing before its dry run
// answers, so the board says the move once the card lands, with its place in its cell then, in
// the words of every other keyboard move. On a board in swimlanes the cell is the card's lane.
for (const [board, lanes] of [
  ["the board", false],
  ["a board in swimlanes", true],
] as const) {
  test(`Shift+L on ${board} moves a card with an open child after its dry run, and announces the move once the card lands`, async () => {
    const user = userEvent.setup();
    const dryRun = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
    const patchIssue = patchInFlight();
    const { cleanup } = renderBoard({}, undefined, parentIssues, undefined, lanes);
    try {
      const shown = await screen.findByRole("region", { name: "Project board" });
      const status = within(shown).getByRole("status", { name: "Board announcements" });
      act(() => within(shown).getByRole("article", { name: "CORE-1 Parent" }).focus());
      await user.keyboard("{Shift>}L{/Shift}");
      // Checking: the card has not moved, so nothing is said of it yet.
      expect(statusChanges).toHaveBeenCalledTimes(1);
      expect(patchIssue).not.toHaveBeenCalled();
      expect(status.textContent).toBe("");

      await act(async () => {
        dryRun.resolve(fixtureAnswer("dry-run"));
        await settle();
      });
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-1",
        { rank: { before: "CORE-3" }, status: "in_progress" },
        keyedAttempt
      );
      expect(status.textContent).toBe("CORE-1 → In progress, position 1 of 2");
    } finally {
      cleanup();
      patchIssue.mockRestore();
      statusChanges.mockRestore();
    }
  });
}

// A keyboard move of a card with a parent or an open child places nothing before its dry run, so
// focus follows the card only once the move places it. A move that ends without placing it takes no
// focus later: the next change of the board's columns leaves focus where the reader put it.
test("Shift+L of a card with an open child, its question cancelled, leaves focus where the reader puts it when the board next changes", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(() => new Promise<StatusChangeAnswer>(() => {}));
  const patchIssue = patchInFlight();
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, parentIssues);
  try {
    const shown = await screen.findByRole("region", { name: "Project board" });
    act(() => within(shown).getByRole("article", { name: "CORE-1 Parent" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const question = await screen.findByRole("dialog", { name: "Move CORE-1 to In progress?" });
    await user.click(within(question).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // The reader goes on to another card.
    const bravo = within(shown).getByRole("article", { name: "CORE-2 Bravo" });
    act(() => bravo.focus());

    // Another writer's change, read again, moves Charlie into Todo.
    listIssues.mockResolvedValue(
      parentIssues.map((entry) => (entry.key === "CORE-3" ? { ...entry, status: "todo" } : entry))
    );
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["issues"] });
    });
    await waitFor(() =>
      expect(articleLabels(within(shown).getByRole("region", { name: "Todo" }))).toContain(
        "CORE-3 Charlie"
      )
    );
    expect(within(shown).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus();
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    cleanup();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

/** CORE-1 with its open child CORE-2 in work under it, both in Todo. */
const childIssues: IssueSummary[] = [
  parentCard,
  issue({ key: "CORE-2", parent: "CORE-1", rank: "b", status: "todo", title: "Child" }),
];

// A keyboard move whose question's Move them with it lands moves the card's open child with it.
// The board says the card's place once the card lands, and the child is in the cell by then: the
// count holds it, and the card's rank PATCH names it as the card's neighbour there.
test("Shift+H of a card with an open child, its question's Move them with it landed, announces the count with the child in the cell", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(async () => ({
    changed: [
      { key: "CORE-2", parent: "CORE-1", previous_last_seq: 1, status: "backlog" },
      { key: "CORE-1", parent: null, previous_last_seq: 1, status: "backlog" },
    ],
    issue: { ...patched, status: "backlog" },
  }));
  cardStandsAt({ status: "backlog" });
  const patchIssue = patchInFlight();
  const { cleanup } = renderBoard({}, undefined, childIssues);
  try {
    const shown = await screen.findByRole("region", { name: "Project board" });
    const status = within(shown).getByRole("status", { name: "Board announcements" });
    act(() => within(shown).getByRole("article", { name: "CORE-1 Parent" }).focus());
    await user.keyboard("{Shift>}H{/Shift}");
    const question = await screen.findByRole("dialog", { name: "Move CORE-1 to Backlog?" });
    const moveThem = within(question).getByRole("button", { name: "Move them with it" });
    await waitFor(() => expect(moveThem).toBeEnabled());
    // Asking: the card has not moved, so nothing is said of it yet.
    expect(status.textContent).toBe("");

    await user.click(moveThem);
    await waitFor(() => expect(status.textContent).toBe("CORE-1 → Backlog, position 1 of 2"));
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { rank: { before: "CORE-2" } }, keyedAttempt);
    expect(
      within(within(shown).getByRole("region", { name: "Backlog" }))
        .getAllByRole("article")
        .map((node) => node.textContent)
    ).toEqual([expect.stringContaining("Parent"), expect.stringContaining("Child")]);
  } finally {
    cleanup();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

/** What `chooseAndClose` reads of a board whose hook is rendered (`renderMoves`): its question,
 *  read again after each step. */
interface MovesHook {
  readonly result: { readonly current: { readonly question: ParentStatusQuestion | undefined } };
}

/** The move `move` makes, its question answered with Move them with it and then closed while that
 *  chosen change is out, each step in an `act` of its own. `afterPress` is what a row does between
 *  the press and the choice, in an `act` of its own, and `whileWriting` what it reads while the
 *  chosen change is out, before the question closes. The move ends as the question closes
 *  (`writing`), which this waits for. */
async function chooseAndClose(
  hook: MovesHook,
  move: () => Promise<void>,
  steps: {
    readonly afterPress?: () => Promise<void>;
    readonly whileWriting?: () => void;
  } = {}
): Promise<void> {
  let moved: Promise<void> = Promise.resolve();
  await act(async () => {
    moved = move();
    await settle();
  });
  await steps.afterPress?.();
  await act(async () => {
    hook.result.current.question?.choose("include_children");
    await settle();
  });
  steps.whileWriting?.();
  await act(async () => {
    hook.result.current.question?.close();
    await moved;
  });
}

// Closing the board's parent-status question while a chosen write is out ends the move without
// placing the card, so the board's scope and list reads are not held, and a later stop or
// refusal is shown in the board's alert outside any dialog until the next move.
test("board: writing - closing the question while a chosen write is out ends the move, and a later stop shows the stopped note until the next move", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    await chooseAndClose(hook, () => hook.result.current.moveCard("CORE-1", "in_progress", 1), {
      whileWriting: () => {
        expect(hook.result.current.question?.writing).toBe("include_children");
        expect(boardMovesPending(queryClient)).toBe(1);
      },
    });
    expect(hook.result.current.question).toBeUndefined();
    expect(boardMovesPending(queryClient)).toBe(0);
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      write.reject(new SendStoppedError());
      await settle();
    });
    expect(hook.result.current.error).toBe(stoppedStatusChangeNote());
    expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true);

    // The next move clears the stopped note.
    await act(() => hook.result.current.moveCard("CORE-2", "todo", 0));
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

/** CORE-1 among the cards of the P0 lane's In progress, which Charlie, at P0, holds: the list a
 *  lane drop of CORE-1 into that cell moves over. */
const laneDropIssues = parentIssues.map((entry) =>
  entry.key === "CORE-3" ? { ...entry, priority: 0, resolved_priority: 0 } : entry
);

// A chosen write that lands once the question has closed places the card as one that lands with
// the question open does. The move ended with the question, so nothing is placed while the write
// is out; once it lands, the PATCH of the card's place follows, with the status taken out: its
// rank, and for a drop into another lane that lane's priority.
test("board: writing - a lane drop whose chosen write lands after the question closed sends the card's place PATCH, its rank and the lane's priority, once that write lands", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  // Charlie works at P0, so the P0 lane's In progress cell holds it.
  queryClient.setQueryData(queryKey, laneDropIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  cardStandsAt();
  const hook = renderMoves(queryClient);
  try {
    await chooseAndClose(
      hook,
      () => hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1),
      {
        whileWriting: () => expect(hook.result.current.question?.writing).toBe("include_children"),
      }
    );
    expect(boardMovesPending(queryClient)).toBe(0);
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    // The status is the status change's; the PATCH carries the card's place alone.
    expect(patchIssue).toHaveBeenCalledWith(
      "CORE-1",
      { priority: 0, rank: { after: "CORE-3" } },
      keyedAttempt
    );
    expect(statusChanges.mock.invocationCallOrder.at(-1)).toBeLessThan(
      patchIssue.mock.invocationCallOrder[0] ?? 0
    );
    expect(
      queryClient.getQueryData<IssueSummary[]>(queryKey)?.find((entry) => entry.key === "CORE-1")
    ).toMatchObject({ priority: 0, status: "in_progress" });
    await waitFor(() => expect(queryClient.getQueryState(queryKey)?.isInvalidated).toBe(true));
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

/** CORE-1 as Dispatch answers a read of it (`api.getIssue`), as the late place reads it at its
 *  turn on the issue's line: as the list holds it, but in progress, where each row's chosen
 *  change took it, and for `fields`. */
function core1Read(fields: Partial<IssueDetails> = {}): IssueDetails {
  return {
    ...issueDetails,
    key: "CORE-1",
    priority: null,
    priority_from: null,
    rank: "a",
    resolved_priority: null,
    status: "in_progress",
    ...fields,
  };
}

/** Has Dispatch answer a read of `key` with CORE-1's card at `fields` - what a row whose change
 *  moves the card, or that reads another standing, seeds - and a read of any other key with a
 *  failure. It re-arms the one spy the file's `beforeEach` made, so no row leaves a second spy
 *  on `api.getIssue` behind. */
function cardStandsAt(fields: Partial<IssueDetails> = {}, key = "CORE-1"): void {
  cardRead?.mockImplementation(async (read) => {
    if (read !== key) throw new Error(`this row seeded no read of ${read}`);
    return core1Read(fields);
  });
}

/** A lane drop whose question closed with its chosen change out (`laneDropLeftOut`), as a row
 *  reads it. */
interface LaneDrop {
  /** Lands the chosen change the question closed on. */
  readonly land: () => Promise<void>;
  /** Unmounts the board's hook and puts back the API calls the drop answered. */
  readonly leave: () => void;
  /** The key of the board's list the card was dropped in. */
  readonly queryKey: readonly ["issues", "project", "CORE"];
  /** The read of CORE-1 the late place makes at its turn on the issue's line (`api.getIssue`). */
  readonly reads: Mock<typeof api.getIssue>;
  /** What the board says of the move now (`useBoardMoves`), read after each step. */
  readonly said: () => string | undefined;
}

/** A lane drop whose question closed with its chosen change out, on a board of `queryClient`:
 *  CORE-1 dropped into the P0 lane's In progress, which Charlie, at P0, holds; `pressed` run
 *  between that press and the choice, for a row that writes the card while the question is open;
 *  Move them with it chosen, and the question closed while that change is out (`write`, which
 *  `land` answers). `onPlaced` is the move's, told each time it places the card. Dispatch answers
 *  the read of CORE-1 the late place makes at its turn on the issue's line (`reads`) with CORE-1
 *  as the list holds it, unless a row answers it otherwise. */
async function laneDropLeftOut(
  queryClient: QueryClient,
  pressed?: () => Promise<void>,
  onPlaced?: () => void
): Promise<LaneDrop> {
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, laneDropIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const reads = cardReads();
  cardStandsAt();
  const hook = renderMoves(queryClient);
  await chooseAndClose(
    hook,
    () => hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1, onPlaced),
    { afterPress: pressed }
  );
  const land = async () => {
    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
  };
  const leave = () => {
    hook.unmount();
    statusChanges.mockRestore();
  };
  return { land, leave, queryKey, reads, said: () => hook.result.current.error };
}

/** A write of `key`'s fields made through the page's store on the issue's line, as a surface
 *  other than the board makes one - the issue page's header, a List action. */
function writeOnTheIssueLine(queryClient: QueryClient, key: string, input: UpdateIssueInput) {
  act(() => {
    void writesOf(queryClient)
      .run({
        detail: null,
        kind: plainWrite,
        label: `${key} changed on the issue page`,
        presentation: "indicator",
        request: issuePatchRequest(key, input),
        target: `issue:${key}`,
      })
      .catch(() => undefined);
  });
}

/** One row of the table below: what was done once the drop's question had closed, what Dispatch
 *  then holds the card at, and what went out. */
interface LatePlaceRow {
  /** Made after the question closed and before the chosen change lands; answers what the row
   *  must put back after it, or `undefined` where there is nothing to put back. */
  readonly after?: (queryClient: QueryClient) => (() => void) | undefined;
  /** Every PATCH body Dispatch received, in order; the late place's own is in none of them. */
  readonly sent: readonly UpdateIssueInput[];
  /** CORE-1 as Dispatch answers the late place's read of it (`cardStandsAt`). */
  readonly stands: Partial<IssueDetails>;
  /** What the row says where the late place wrote its place all the same. */
  readonly wrote: string;
}

/** Each way the card can stand otherwise than the press of a lane drop read it by the time that
 *  drop's late place takes its turn on the issue's line: the reader's own pick on the card,
 *  another surface of the page - the issue page's header, a List action - writing that line
 *  after the drop, and a priority, a rank or a status set from elsewhere - another tab, a
 *  person, an agent - that the page has not read and that the place's read of the card answers.
 *  A pick and a write of the line wait on the line behind the chosen change and go before the
 *  place, so the card it reads holds what they wrote. The drop's place - its rank and its lane's
 *  priority, chosen for the cell the card was dropped in - is written whole or not at all, so in
 *  each row nothing of it goes and the board says the place was not kept. */
const latePlaceNotKept: readonly [string, LatePlaceRow][] = [
  [
    "board: writing - a priority picked on the card after a lane drop whose question closed with the change out leaves the late place nothing to write",
    {
      after: (queryClient) => {
        const picker = renderPriorityPicker(queryClient);
        act(() => picker.result.current.submit(2));
        return () => picker.unmount();
      },
      sent: [{ priority: 2 }],
      stands: { priority: 2, resolved_priority: 2 },
      wrote: "the drop's late place wrote over the priority the reader picked after it",
    },
  ],
  [
    "board: writing - a priority another surface writes to the issue's line after the drop leaves the late place nothing to write",
    {
      after: (queryClient) => {
        writeOnTheIssueLine(queryClient, "CORE-1", { priority: 2 });
        return undefined;
      },
      sent: [{ priority: 2 }],
      stands: { priority: 2, resolved_priority: 2 },
      wrote: "the drop's late place wrote over the priority set after it",
    },
  ],
  [
    "board: writing - a priority set elsewhere that the late place's read of the card answers leaves it nothing to write",
    {
      sent: [],
      stands: { priority: 2, resolved_priority: 2 },
      wrote: "the drop's late place wrote its lane over a priority the page had not read",
    },
  ],
  [
    "board: writing - a rank written since the drop leaves the late place nothing to write",
    {
      sent: [],
      stands: { rank: "z" },
      wrote: "the drop's late place wrote its place over a rank written since the drop",
    },
  ],
  [
    "board: writing - a status written to the issue's line after a lane drop whose question closed with the change out leaves the late place nothing to write",
    {
      after: (queryClient) => {
        writeOnTheIssueLine(queryClient, "CORE-1", { status: "backlog" });
        return undefined;
      },
      sent: [{ status: "backlog" }],
      stands: { status: "backlog" },
      wrote: "the late place wrote the drop's rank and priority under the status set after it",
    },
  ],
  [
    "board: writing - a status set elsewhere that the late place's read of the issue answers leaves it nothing to write",
    {
      sent: [],
      stands: { status: "backlog" },
      wrote: "the late place wrote the drop's rank and priority under a status set elsewhere",
    },
  ],
];

test.each(latePlaceNotKept)("%s", async (_title, { after, sent, stands, wrote }) => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const drop = await laneDropLeftOut(queryClient);
  let undo: (() => void) | undefined;
  try {
    undo = after?.(queryClient);
    // Whatever was pressed waits on the issue's line behind the chosen change, so nothing of it
    // has gone out yet.
    expect(patchIssue).not.toHaveBeenCalled();
    cardStandsAt(stands);

    await drop.land();
    await latePlaceDone(drop, queryClient);
    expect(bodies(patchIssue), wrote).toEqual([...sent]);
    expect(drop.said()).toBe(placeNotKeptMessage("CORE-1", "changed"));
    // The late place read the card at its turn on the issue's line, held to the attempt's own
    // deadline rather than a read's longer one.
    expect(drop.reads).toHaveBeenCalledWith("CORE-1", placeReadBounds);
    // That turn is behind every write pressed before it: a place that read the card first would
    // read one Dispatch is about to change.
    if (sent.length > 0) {
      expect(patchIssue.mock.invocationCallOrder[0] ?? 0).toBeLessThan(
        drop.reads.mock.invocationCallOrder[0] ?? 0
      );
    }
  } finally {
    undo?.();
    drop.leave();
    patchIssue.mockRestore();
  }
});

// A place made once the question closed and the chosen change landed is the same move of the
// reader's, so it tells the move's caller that the card was placed, as a place made with the
// question open does: a keyboard move then says where the card landed, and the board has the
// focus follow the card while the focus still stands in the card the press moved
// (`IssueBoard.tsx`'s `placed`). It tells it at each draw that moves the card: the landing's, at
// the status the change set, and the place's own, in the cell it was dropped in.
test("board: writing - a place made once the question closed tells the move's caller the card was placed", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  let placed = 0;
  const drop = await laneDropLeftOut(queryClient, undefined, () => {
    placed += 1;
  });
  try {
    // The move ended as its question closed, with the card where it stood: nothing was placed.
    expect(placed).toBe(0);

    await drop.land();
    await latePlaceDone(drop, queryClient);
    expect(bodies(patchIssue)).toEqual([{ priority: 0, rank: { after: "CORE-3" } }]);
    expect(
      placed,
      "the late place moved the card and did not tell the move's caller at each draw"
    ).toBe(2);
  } finally {
    drop.leave();
    patchIssue.mockRestore();
  }
});

// A move's late place waits its turn in the board's scope, here behind another card's PATCH
// that has not answered. Nothing of that place is drawn or sent before its turn - the list draws
// only the status the chosen change landed - so a drag of the card made while that place waits
// holds its own place to the card as Dispatch holds it. That drag is a newer move of the card: a
// place that wrote its rank behind it would leave the reader's own drag reading a card changed
// since its press, and refused as changed. At its turn the waiting place finds its move is no
// longer the card's newest and does nothing, so the newer drag's place goes whole.
test("board: writing - a drag of the card pressed while its late place waits in the board's scope is placed, and that late place writes nothing", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], parentIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const held = Promise.withResolvers<Issue>();
  // Dispatch ranks CORE-1 anew at each place of it, and answers a read of the card with where
  // it stands: in progress, where the chosen change took it, at the rank it last wrote.
  let rank = "a";
  const patchIssue = answerIssuePatches().mockImplementation(async (key, input) => {
    if (key === "CORE-2") return held.promise;
    if (input.rank !== undefined) rank = "m";
    return { ...patched, rank };
  });
  cardReads().mockImplementation(async (key) => {
    if (key !== "CORE-1") throw new Error(`this row seeded no read of ${key}`);
    return core1Read({ rank });
  });
  const hook = renderMoves(queryClient);
  try {
    await chooseAndClose(hook, () => hook.result.current.moveCard("CORE-1", "in_progress", 1));
    // Another card's PATCH holds the board's scope while it is out.
    let other: Promise<void> = Promise.resolve();
    await act(async () => {
      other = hook.result.current.moveCard("CORE-2", "done", 0);
      await settle();
    });
    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
    expect(
      patchIssue,
      "the late place went before its turn in the board's scope"
    ).toHaveBeenCalledTimes(1);

    // The reader drags the card again while that place waits; the rule asks nothing of this move.
    statusChanges.mockResolvedValue(fixtureAnswer("dry-run"));
    let again: Promise<void> = Promise.resolve();
    await act(async () => {
      again = hook.result.current.moveCard("CORE-1", "testing", 0);
      await settle();
    });

    await act(async () => {
      held.resolve(patched);
      await other;
      await again;
    });
    await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
    await act(() => settle());
    expect(
      bodies(patchIssue),
      "the waiting place wrote its rank under the drag the reader made after it"
    ).toEqual([
      { rank: {}, status: "done" },
      { rank: {}, status: "testing" },
    ]);
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// The same on a board with lanes, where the late place's draw would put the dropped lane's
// priority on the card: a drag made while the place waits would hold its place to that priority,
// which Dispatch does not hold until the place is written, and a drag within that lane would send
// no priority at all. The card stays drawn as Dispatch holds it - at the status the change
// landed, in its own lane - until the place's turn, so the drag reads it so, moves it into the
// P0 lane with that lane's priority, and goes whole; the waiting place writes nothing.
test("board: writing - on a board with lanes, a drag of the card pressed while its late place waits in the board's scope is placed with its lane's priority, and that late place writes nothing", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, laneDropIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const held = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(async (key) =>
    key === "CORE-2" ? held.promise : patched
  );
  cardStandsAt();
  const hook = renderMoves(queryClient);
  try {
    await chooseAndClose(hook, () =>
      hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1)
    );
    // Another card's PATCH holds the board's scope while it is out.
    let other: Promise<void> = Promise.resolve();
    await act(async () => {
      other = hook.result.current.moveCard("CORE-2", "done", 0);
      await settle();
    });
    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
    const card = queryClient
      .getQueryData<IssueSummary[]>(queryKey)
      ?.find((entry) => entry.key === "CORE-1");
    expect(
      [card?.status, card?.priority],
      "the late place drew the lane's priority on the card before its turn"
    ).toEqual(["in_progress", null]);

    // The reader drags the card again, into the P0 lane, while that place waits; the rule asks
    // nothing of this move.
    statusChanges.mockResolvedValue(fixtureAnswer("dry-run"));
    let again: Promise<void> = Promise.resolve();
    await act(async () => {
      again = hook.result.current.moveCardToLane("CORE-1", "testing", 0, 0);
      await settle();
    });

    await act(async () => {
      held.resolve(patched);
      await other;
      await again;
    });
    await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
    await act(() => settle());
    const written = bodies(patchIssue);
    expect(written, "the waiting place wrote a place of its own beside the drag's").toHaveLength(2);
    expect(written[1], "the drag the reader made while the place waited was not placed").toEqual(
      expect.objectContaining({ priority: 0, status: "testing" })
    );
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// The late place reads the card before any PATCH of it goes, and writes nothing where that read
// failed or was refused: the card could not be read, so its place is not kept, the board says
// which card and why, and the card stands as Dispatch holds it - at the status the chosen change
// landed, with the priority and the rank it had, none of the place's drawn.
test("board: writing - a late place whose read of the card does not answer writes nothing, and the board says the card could not be read", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const drop = await laneDropLeftOut(queryClient);
  try {
    drop.reads.mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
    );

    await drop.land();
    await latePlaceDone(drop, queryClient);
    expect(
      patchIssue,
      "the drop's late place wrote a place for a card it could not read"
    ).not.toHaveBeenCalled();
    expect(drop.said()).toBe(placeNotKeptMessage("CORE-1", "unread"));
    expect(
      queryClient
        .getQueryData<IssueSummary[]>(drop.queryKey)
        ?.find((entry) => entry.key === "CORE-1")
    ).toMatchObject({ priority: null, status: "in_progress" });
  } finally {
    drop.leave();
    patchIssue.mockRestore();
  }
});

// While the board is drawn it says why a place was not kept, so the write that place made is
// inline then. Once the reader has left the board nobody is left to say it, so the store keeps
// that write's refusal for the shell's Pending changes, in the page's own words, with Retry and
// Discard: the Retry reads the card and compares it again, so it writes only a place the card
// still allows.
test("board: writing - a late place refused once the board has gone keeps its refusal in the shell's Pending changes", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], laneDropIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  // Dispatch holds CORE-1 at another priority by the time the late place reads it.
  const reads = cardReads();
  cardStandsAt({ priority: 2, resolved_priority: 2 });
  let question: ParentStatusQuestion | undefined;
  let dropInLane = (): Promise<void> => Promise.reject(new Error("the board has not rendered"));
  function Board(): ReactNode {
    const moves = useBoardMoves("CORE");
    question = moves.question;
    dropInLane = () => moves.moveCardToLane("CORE-1", "in_progress", 0, 1);
    return null;
  }
  const { leave, view } = renderBesideShell(<Board />, queryClient, { shell: true });
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = dropInLane();
      await settle();
    });
    await act(async () => {
      question?.choose("include_children");
      await settle();
    });
    await act(async () => {
      question?.close();
      await moved;
    });
    // The reader leaves the board, and the chosen change lands with no board drawn.
    leave();
    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
    await waitFor(() => expect(reads).toHaveBeenCalledWith("CORE-1", placeReadBounds));
    await act(() => settle());

    expect(
      patchIssue,
      "a place went for a card that had changed since the drop"
    ).not.toHaveBeenCalled();
    expectKeptInPendingChanges(
      `Not saved: CORE-1 moved on the board — ${placeNotKeptMessage("CORE-1", "changed")}`
    );
  } finally {
    view.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// A place the page refused itself is kept as that (`keptRefusal`), so the page a reload brings
// up says the board's own words for it in Pending changes, with Retry and Discard - not the
// words of a write that could not reach Dispatch, which nothing of this one tried to.
test("board: writing - a place the page refused, taken up after a reload, still says the board's words in Pending changes", async () => {
  const before = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  before.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const refused = new PlaceNotKept("CORE-1", "changed");
  act(() => {
    void writesOf(before)
      .run({
        detail: {
          at: { priority: null, rank: "a", status: "todo" },
          input: { rank: { after: "CORE-3" } },
          key: "CORE-1",
        },
        kind: boardPlaceWrite,
        label: "CORE-1 moved on the board",
        method: "PATCH",
        presentation: "indicator",
        target: "issue:CORE-1",
        write: () => Promise.reject(refused),
      })
      .catch(() => undefined);
  });
  await waitFor(() => expect(writesOf(before).rows()[0]?.status).toBe("refused"));
  // The reader reloads: the page's own store takes up what the tab kept.
  const after = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  after.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const { view } = renderBesideShell(null, after, { shell: true });
  try {
    act(() => writesOf(after).resume("alice"));
    expectKeptInPendingChanges(
      `Not saved: CORE-1 moved on the board — ${placeNotKeptMessage("CORE-1", "changed")}`
    );
  } finally {
    view.unmount();
    before.clear();
    after.clear();
  }
});

// A move of a card with an open child waits on the rule's dry run before its PATCH goes, and the
// card is drawn where it stood meanwhile, so the reader can pick its priority before that PATCH.
// That pick joins the issue's line, and the move's PATCH - its status, its rank and its lane's
// priority, which go whole or not at all - takes its turn behind it and reads the card there:
// Dispatch holds the pick by then, so the card stands otherwise than its press read it and none
// of the three goes.
test("board: checking - a priority picked on the card while a lane drop's dry run is out leaves that move's PATCH nothing to write", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], laneDropIssues);
  const dryRun = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
  // Dispatch answers the pick with the priority it holds, which the board's list then draws.
  const patchIssue = answerIssuePatches()
    .mockResolvedValueOnce({ ...patched, priority: 2, resolved_priority: 2 })
    .mockResolvedValue(patched);
  const reads = cardReads();
  cardStandsAt({ priority: 2, resolved_priority: 2, status: "todo" });
  const hook = renderMoves(queryClient);
  const picker = renderPriorityPicker(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1);
      await settle();
    });
    // The reader picks P2 on the card while the dry run is out.
    act(() => picker.result.current.submit(2));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    await act(async () => {
      dryRun.resolve(fixtureAnswer("dry-run"));
      await moved;
    });
    expect(
      bodies(patchIssue),
      "the move's PATCH wrote its lane over the priority the reader picked during its dry run"
    ).toEqual([{ priority: 2 }]);
    expect(hook.result.current.error).toBe(placeNotKeptMessage("CORE-1", "changed"));
    expect(reads).toHaveBeenCalledWith("CORE-1", placeReadBounds);
  } finally {
    picker.unmount();
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// A write of the issue page's own - the header's status - writes no project list, so a drag
// pressed while it is out would hold its place to what the list still draws, which Dispatch is
// about to change. The press records no standing while a write of this page is live on the
// issue's line, as it records none while an earlier move of the card is not done, so no place
// of the move is written: its PATCH carries the status the reader dropped the card in and
// nothing else, and the board says the place was not kept.
test("board: checking - a lane drop pressed while a write of this page is still out on the issue's line writes its status alone, and the board says its place was not kept", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], laneDropIssues);
  const statusChanges = answerStatusChanges().mockResolvedValue(fixtureAnswer("dry-run"));
  const written = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => written.promise)
    .mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    writeOnTheIssueLine(queryClient, "CORE-1", { status: "backlog" });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    // The reader drags the card into the P0 lane's In progress while that write is still out.
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1);
      await settle();
    });

    await act(async () => {
      written.resolve({ ...patched, status: "backlog" });
      await moved;
    });
    expect(
      bodies(patchIssue),
      "the drop held its place to what the list drew while a write of the page was out"
    ).toEqual([{ status: "backlog" }, { status: "in_progress" }]);
    expect(hook.result.current.error).toBe(placeNotKeptMessage("CORE-1", "outstanding"));
    // Nothing read the card: a place with no standing holds it to nothing.
    expect(cardReads()).not.toHaveBeenCalled();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// The same drop, on a board under a filter. The status went out alone and landed, so the list
// the board puts back once the place is refused holds the card at it: the card is drawn in the
// column the reader dropped it in, at the rank and the priority it stood at, since the place is
// those two and nothing of it went. That status landed, so the unfiltered list, which holds the
// card too, is read again beside the board's own (`refetch`).
test("board: checking - a lane drop with no standing on a filtered board leaves the card at the status that landed and reads the unfiltered list again", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const labels = ["keep"] as const;
  const labelledKey = ["issues", "project", "CORE", "labels", labels] as const;
  const baseKey = ["issues", "project", "CORE"] as const;
  const kept = laneDropIssues.map((entry) => ({ ...entry, labels: ["keep"] }));
  queryClient.setQueryData(labelledKey, kept);
  queryClient.setQueryData(baseKey, kept);
  const statusChanges = answerStatusChanges().mockResolvedValue(fixtureAnswer("dry-run"));
  const written = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => written.promise)
    .mockResolvedValue(patched);
  const hook = renderMoves(queryClient, labels);
  try {
    writeOnTheIssueLine(queryClient, "CORE-1", { status: "backlog" });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    // The reader drags the card into the P0 lane's In progress while that write is still out.
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1);
      await settle();
    });

    await act(async () => {
      written.resolve({ ...patched, status: "backlog" });
      await moved;
    });
    expect(bodies(patchIssue), "the drop wrote more than its status").toEqual([
      { status: "backlog" },
      { status: "in_progress" },
    ]);
    const card = queryClient
      .getQueryData<IssueSummary[]>(labelledKey)
      ?.find((entry) => entry.key === "CORE-1");
    expect(
      [card?.status, card?.rank, card?.priority],
      "the board put the card back at a status Dispatch no longer holds"
    ).toEqual(["in_progress", "a", null]);
    expect(hook.result.current.error).toBe(placeNotKeptMessage("CORE-1", "outstanding"));
    expect(
      queryClient.getQueryState(baseKey)?.isInvalidated,
      "the status that landed left the unfiltered list unread"
    ).toBe(true);
    expect(queryClient.getQueryState(labelledKey)?.isInvalidated).toBe(true);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// While the rule's question is open, another surface of the page can write the card's priority
// to the issue's line. A choice that lands with the question open places the card after it, from
// inside the check: that place takes its turn on the line behind the write, and the card it
// reads there holds the priority the write left, so the drop's rank and its lane's priority go
// not at all.
test("board: writing - a priority written to the issue's line while the question is open leaves the place after a choice that lands with the question open nothing to write", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], laneDropIssues);
  const statusChanges = answerTheQuestion(async () => fixtureAnswer("changed"));
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  // The chosen change sets the status, and the write of the line sets the priority.
  cardStandsAt({ priority: 2, resolved_priority: 2, status: "in_progress" });
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1);
      await settle();
    });
    expect(hook.result.current.question).toBeDefined();
    writeOnTheIssueLine(queryClient, "CORE-1", { priority: 2 });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    await act(async () => {
      hook.result.current.question?.choose("include_children");
      await moved;
    });
    expect(
      bodies(patchIssue),
      "the place after the choice wrote its lane over the priority written while the question was open"
    ).toEqual([{ priority: 2 }]);
    expect(hook.result.current.error).toBe(placeNotKeptMessage("CORE-1", "changed"));
    expect(hook.result.current.question).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// A write of the card's priority that Dispatch refused set nothing, and leaves the board's list
// drawing the card as the move's press read it, so the move's PATCH goes whole: the drop's
// status, its rank and its lane's priority. One that is neither inline nor quiet - a List
// action, a write of the issue page's header - stays in the store for Pending changes, with
// Retry and Discard, and what the store holds is no reason to leave the drop's place unwritten.
test("board: checking - a priority write that Dispatch refused, kept in Pending changes, leaves the drop's place to the move's PATCH", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], laneDropIssues);
  const dryRun = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }))
    .mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1);
      await settle();
    });
    // While the dry run is out, a write of CORE-1's priority goes, and Dispatch refuses it.
    writeOnTheIssueLine(queryClient, "CORE-1", { priority: 2 });
    await waitFor(() =>
      expect(
        writesOf(queryClient)
          .rows()
          .map((row) => row.status)
      ).toEqual(["refused"])
    );

    await act(async () => {
      dryRun.resolve(fixtureAnswer("dry-run"));
      await moved;
    });
    expect(
      patchIssue.mock.calls.at(-1),
      "the move's PATCH left out the drop's place for a write Dispatch refused"
    ).toEqual([
      "CORE-1",
      { priority: 0, rank: { after: "CORE-3" }, status: "in_progress" },
      keyedAttempt,
    ]);
    expect(hook.result.current.error).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// A board move joins the issue's line at its turn, not at its press: a checked move's PATCH goes
// once its dry run answers. A second move of the card pressed while the first's dry run is out
// reads a list that holds neither the rank the first move writes nor the rank Dispatch answers
// it with, so that press records no standing to hold a place to: its PATCH carries the status
// the reader chose and nothing else, and the board says the place was not kept.
test("board: checking - a second move of a card pressed while its first move's dry run is out writes its status alone, and the board says its place was not kept", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], parentIssues);
  const dryRun = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    let first: Promise<void> = Promise.resolve();
    let second: Promise<void> = Promise.resolve();
    await act(async () => {
      first = hook.result.current.moveCard("CORE-1", "in_progress", 0);
      second = hook.result.current.moveCard("CORE-1", "done", 0);
      await settle();
    });
    expect(statusChanges).toHaveBeenCalledTimes(1);

    await act(async () => {
      dryRun.resolve(fixtureAnswer("dry-run"));
      await first;
      await second;
    });
    expect(
      bodies(patchIssue),
      "the second move wrote a rank it held to a list that knew neither move's answer"
    ).toEqual([{ rank: { before: "CORE-3" }, status: "in_progress" }, { status: "done" }]);
    expect(hook.result.current.error).toBe(placeNotKeptMessage("CORE-1", "outstanding"));
    // The first move's place read the card; the second move's read nothing, having no standing
    // to read it against.
    expect(cardReads()).toHaveBeenCalledTimes(1);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// The reader moves a card again after its question closed with the chosen change out. That
// second move's PATCH waits on the issue's line behind the change, so a place of the first drop
// made once the change lands would go after it and overwrite it: Dispatch would hold the first
// drop's rank under the change's status. A late place that does not yield to the newer move goes
// all the same, after the second move's.
test("board: writing - a card moved again after its question closed with the change out takes no place of the first drop once that change lands", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => second.promise)
    .mockResolvedValue(patched);
  const hook = renderMoves(queryClient);
  try {
    await chooseAndClose(hook, () => hook.result.current.moveCard("CORE-1", "in_progress", 1));
    // The reader moves CORE-1 again, below Bravo in Todo.
    let again: Promise<void> = Promise.resolve();
    await act(async () => {
      again = hook.result.current.moveCard("CORE-1", "todo", 1);
      await settle();
    });

    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await act(async () => {
      second.resolve(patched);
      await again;
    });
    await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
    expect(patchIssue.mock.calls, "a place of the first drop went after the second move's").toEqual(
      [["CORE-1", { rank: { after: "CORE-2" } }, keyedAttempt]]
    );
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// The same, across two boards. The reader closes the question with the change out, leaves the
// board, opens it again and moves the card there before the change lands. The second board's
// move goes first, so a place of the first drop from the board the reader left would overwrite
// it. A record of the card's newest move kept per board rather than per client leaves the board
// behind blind to the newer move, and it sends that place all the same.
test("board: writing - a card moved again on a board opened after the reader left the first takes no place of the first drop once that change lands", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const second = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => second.promise)
    .mockResolvedValue(patched);
  const first = renderMoves(queryClient);
  let leaveReopened = () => {};
  try {
    await chooseAndClose(first, () => first.result.current.moveCard("CORE-1", "in_progress", 1));
    // The reader leaves the board, opens it again, and moves CORE-1 below Bravo in Todo there.
    first.unmount();
    const reopened = renderMoves(queryClient);
    leaveReopened = reopened.unmount;
    let movedAgain: Promise<void> = Promise.resolve();
    await act(async () => {
      movedAgain = reopened.result.current.moveCard("CORE-1", "todo", 1);
      await settle();
    });

    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await act(async () => {
      second.resolve(patched);
      await movedAgain;
    });
    await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
    expect(
      patchIssue.mock.calls,
      "the board left behind placed the first drop over the newer move"
    ).toEqual([["CORE-1", { rank: { after: "CORE-2" } }, keyedAttempt]]);
  } finally {
    first.unmount();
    leaveReopened();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// The board says why a move was refused until the reader's next move. A card's place sent once
// its chosen change lands after its question closed is no move of the reader's, so its landing
// leaves the refusal of another card's move on the board's line. A landing counted as a move of
// the reader's clears that line.
test("board: writing - a place that lands once its question closed leaves the refusal of another card's move on the board's line", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }))
    .mockResolvedValue(patched);
  cardStandsAt();
  const hook = renderMoves(queryClient);
  try {
    await chooseAndClose(hook, () => hook.result.current.moveCard("CORE-1", "in_progress", 1));
    // The reader moves Bravo, and Dispatch refuses it.
    await act(() => hook.result.current.moveCard("CORE-2", "todo", 0));
    expect(hook.result.current.error).toBe("not your project");

    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
    await act(() => settle());
    expect(patchIssue.mock.calls[1]).toEqual([
      "CORE-1",
      { rank: { after: "CORE-3" } },
      keyedAttempt,
    ]);
    expect(hook.result.current.error, "the late place cleared Bravo's refusal").toBe(
      "not your project"
    );
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// A chosen change refused after its question closed is said on the board's line alone: the board
// is drawn, so the write store lets the refusal go. A move pressed before that refusal came leaves
// it on the line as it lands, since only a press clears the line. The second `error` assertion
// holds that rule: a landing that clears the line takes the refusal off the board, and nothing
// says it anywhere.
test("board: writing - a chosen change refused after its question closed stays on the board's line once a move pressed before that refusal lands", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], parentIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const bravoLands = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementationOnce(() => bravoLands.promise);
  const hook = renderMoves(queryClient);
  try {
    await chooseAndClose(hook, () => hook.result.current.moveCard("CORE-1", "in_progress", 1));
    // The reader moves Bravo, and its PATCH is out.
    let bravoMoved: Promise<void> = Promise.resolve();
    await act(async () => {
      bravoMoved = hook.result.current.moveCard("CORE-2", "in_progress", 0);
      await settle();
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    // CORE-1's change is refused after Bravo's press.
    const refusal = fixtureRefusal("browser-only");
    await act(async () => {
      write.reject(refusal);
      await settle();
    });
    expect(hook.result.current.error).toBe(refusal.message);

    await act(async () => {
      bravoLands.resolve({ ...patched, key: "CORE-2", status: "in_progress" });
      await bravoMoved;
    });
    expect(
      hook.result.current.error,
      "the landing of a move pressed before the refusal cleared it from the board's line"
    ).toBe(refusal.message);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

/** Waits until the late place of `drop` (`laneDropLeftOut`) has read CORE-1 at the landing
 *  (`reads`) and every board move it sent has landed: a row then reads what that place wrote. */
async function latePlaceDone(drop: LaneDrop, queryClient: QueryClient) {
  await waitFor(() => expect(drop.reads.mock.calls.map(([key]) => key)).toContain("CORE-1"));
  await act(() => settle());
  await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
  await act(() => settle());
}

// A write the reader stopped stays in the store for their Retry, and that Retry puts it back on
// the issue's line at the back (`Writes.retry`), behind a chosen change that joined while it
// stood refused. The late place joins that line behind both, so the card it reads stands at the
// status the Retry wrote, and the drop's rank and priority, chosen for the cell the card was
// dropped in, are left unwritten.
test("board: writing - a status write stopped before a lane drop's chosen change and retried after it leaves the late place nothing to write", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const patchIssue = answerIssuePatches()
    .mockRejectedValueOnce(new SendStoppedError())
    .mockResolvedValue(patched);
  const drop = await laneDropLeftOut(queryClient, async () => {
    // The reader sets the status from another surface while the question is open, and that write
    // is stopped: no verdict of Dispatch's, so it stays in the store for their Retry.
    writeOnTheIssueLine(queryClient, "CORE-1", { status: "backlog" });
    await act(() => settle());
  });
  try {
    const stopped = writesOf(queryClient)
      .rows()
      .find((row) => row.status === "refused");
    expect(stopped?.refusal).toBeInstanceOf(SendStoppedError);

    // The reader retries it after the chosen change: it joins the line behind that change, and
    // Dispatch holds the status it wrote by the time the late place reads the card.
    act(() => writesOf(queryClient).retry(stopped?.id ?? 0));
    cardStandsAt({ status: "backlog" });

    await drop.land();
    await latePlaceDone(drop, queryClient);
    expect(
      bodies(patchIssue),
      "the late place wrote the drop's rank and priority under the status retried after the change"
    ).toEqual([{ status: "backlog" }, { status: "backlog" }]);
    expect(drop.said()).toBe(placeNotKeptMessage("CORE-1", "changed"));
  } finally {
    drop.leave();
    patchIssue.mockRestore();
  }
});

// A checked move's own PATCH writes its status, its rank and its lane's priority once its dry
// run answers, whole or not at all. A status another surface of the page writes to the issue's
// line while that dry run is out goes before it there, and the card that PATCH reads at its own
// turn holds that status: the move writes none of the three, and the card stands where the
// reader set it.
test("board: checking - a status written to the issue's line while a lane drop's dry run is out leaves that move's PATCH nothing to write", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], laneDropIssues);
  const dryRun = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  cardStandsAt({ status: "backlog" });
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1);
      await settle();
    });
    writeOnTheIssueLine(queryClient, "CORE-1", { status: "backlog" });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    await act(async () => {
      dryRun.resolve(fixtureAnswer("dry-run"));
      await moved;
    });
    expect(
      bodies(patchIssue),
      "the move's PATCH wrote its column over the status set while its dry run was out"
    ).toEqual([{ status: "backlog" }]);
    expect(hook.result.current.error).toBe(placeNotKeptMessage("CORE-1", "changed"));
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// A place after a choice that lands with the question open writes the drop's rank and its
// lane's priority, whole or not at all. A status written to the issue's line while that chosen
// change is out goes after it on the line and before the place, which reads the card at its own
// turn there: the card stands at that status, so the place writes neither.
test("board: writing - a status written to the issue's line while a chosen change is out under the open question leaves the place after it nothing to write", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issues", "project", "CORE"], laneDropIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  cardStandsAt({ status: "backlog" });
  const hook = renderMoves(queryClient);
  try {
    let moved: Promise<void> = Promise.resolve();
    await act(async () => {
      moved = hook.result.current.moveCardToLane("CORE-1", "in_progress", 0, 1);
      await settle();
    });
    await act(async () => {
      hook.result.current.question?.choose("include_children");
      await settle();
    });
    expect(hook.result.current.question?.writing).toBe("include_children");
    writeOnTheIssueLine(queryClient, "CORE-1", { status: "backlog" });
    expect(patchIssue).not.toHaveBeenCalled();

    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await moved;
    });
    await waitFor(() => expect(boardMovesPending(queryClient)).toBe(0));
    expect(
      bodies(patchIssue),
      "the place after the choice wrote the drop's rank and priority under the status set after it"
    ).toEqual([{ status: "backlog" }]);
    expect(hook.result.current.error).toBe(placeNotKeptMessage("CORE-1", "changed"));
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// A drop that leaves the card where it is moves nothing, and is no move of the card. Once a lane
// drop's question has closed with its chosen change out, the card is drawn where it stood, and
// the reader can drag it and let it go there. The first drop's late place still goes once the
// change lands, with its rank and its lane's priority. The `toHaveBeenCalledWith` assertion holds
// that rule: a drop that moves nothing taken for the card's newest move stops that place.
test("board: writing - a drop that leaves the card where it is, after its question closed with the change out, leaves the first drop's place to go once the change lands", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const drop = await laneDropLeftOut(queryClient);
  const board = renderMoves(queryClient);
  try {
    // CORE-1 is let go where it is drawn: first in No priority's Todo, above Bravo.
    await act(() => board.result.current.moveCardToLane("CORE-1", "todo", null, 0));
    expect(
      patchIssue,
      "the drop that leaves the card where it is sent a PATCH"
    ).not.toHaveBeenCalled();

    await drop.land();
    await waitFor(() =>
      expect(
        patchIssue,
        "the drop that moved nothing stopped the first drop's place"
      ).toHaveBeenCalledWith("CORE-1", { priority: 0, rank: { after: "CORE-3" } }, keyedAttempt)
    );
  } finally {
    board.unmount();
    drop.leave();
    patchIssue.mockRestore();
  }
});

// Once the reader has left the board, nothing draws its list, and the end of the person's session
// takes it out of the cache (`app.tsx`'s `removeQueries`), as the row does here. A chosen change
// that lands after that still places the card, from a read of the list. A place that reads only
// the cache finds no list and sends nothing.
test("board: writing - a chosen write that lands once the board has gone and its list has left the cache reads the list, then sends the card's place PATCH", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const queryKey = ["issues", "project", "CORE"] as const;
  queryClient.setQueryData(queryKey, parentIssues);
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerTheQuestion(() => write.promise);
  const patchIssue = answerIssuePatches().mockResolvedValue(patched);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue(parentIssues);
  cardStandsAt();
  const hook = renderMoves(queryClient);
  try {
    await chooseAndClose(hook, () => hook.result.current.moveCard("CORE-1", "in_progress", 1));
    hook.unmount();
    queryClient.removeQueries({ queryKey, exact: true });

    await act(async () => {
      write.resolve(fixtureAnswer("changed"));
      await settle();
    });
    await waitFor(() =>
      expect(patchIssue, "no place went for the list that had left the cache").toHaveBeenCalledWith(
        "CORE-1",
        { rank: { after: "CORE-3" } },
        keyedAttempt
      )
    );
    expect(listIssues).toHaveBeenCalledWith({ project: "CORE" });
  } finally {
    hook.unmount();
    listIssues.mockRestore();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// With the focus on the board's `tabindex="-1"` scroller (or a swimlane's scroller) after a
// pointer press on empty space, the page's keys (`j`, `k`, `h`, `l` and global `?`) answer as
// they do with the focus on the page's body.
describe("board keymap with pointer focus on a scroll box", () => {
  test("j, k, h, l and ? answer with focus on the board's scroller after a pointer press", async () => {
    const user = userEvent.setup();
    const { cleanup } = renderBoard({}, undefined, keyboardIssues);
    let helpOpened = 0;
    const unregisterHelp = appKeymap.register("global", [
      {
        // It only counts its presses, so it moves no one's focus.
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
      // A pointer press on empty space in the scroller: user-event's press moves the focus to the
      // scroller, as a browser does for a box with `tabindex="-1"`.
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

  test("j answers with focus on a swimlane's scroller after a pointer press", async () => {
    const user = userEvent.setup();
    const { cleanup } = renderBoard({}, undefined, laneIssues, "/projects/CORE", true);
    try {
      const p0Lane = await screen.findByRole("region", { name: "P0 lane" });
      const scroller = within(p0Lane).getByTestId("board-lane-scroll-container");
      expect(scroller.getAttribute("tabindex")).toBe("-1");
      await user.click(scroller);
      expect(document.activeElement === scroller).toBe(true);
      await user.keyboard("j");
      expect(within(p0Lane).getByRole("article", { name: "CORE-1 P0 card" })).toHaveFocus();
    } finally {
      cleanup();
    }
  });
});
