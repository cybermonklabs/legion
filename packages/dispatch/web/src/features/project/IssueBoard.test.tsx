import { beforeAll, describe, expect, jest, spyOn, test } from "bun:test";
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

import { controlBar } from "../../__tests__/chips-line";
import { stubFailedCopy } from "../../__tests__/clipboard";
import { holdNotifications } from "../../__tests__/commits";
import { installCountingStorage } from "../../__tests__/counting-storage";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { watchMoves } from "../../__tests__/laid-out-rows";
import { pick, pickNamed } from "../../__tests__/list-picks";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { boardMoveMutationKey } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type {
  DispatchEvent,
  Issue,
  IssueSummary,
  StatusChangeAnswer,
  UserState,
} from "../../api/types";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
} from "../issue/parent-status/status-change-fixtures";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap } from "../shell/keymap";
import { useDialog } from "../shell/useDialog";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { stoppedWriteNote } from "../writes/keyed-write";
import { issueStatuses } from "./board-model";
import { staleBoardMessage, useBoardMoves } from "./board-moves";
import { IssueBoard } from "./IssueBoard";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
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
  const tree = (edges: boolean | undefined) => (
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          <IssueBoard lanes={lanes} project="CORE" showEdges={edges} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(showEdges));
  return {
    listIssues,
    queryClient,
    /** Draws the same board with `edges` as its `showEdges`, as the page does when the reader's
     *  stored choice changes. */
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
    expect(
      within(card).getByRole("button", { name: pickNamed("Priority of CORE-1") })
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
  return renderHook(() => useBoardMoves("CORE", labels, isVisible), {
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

// A refused move puts its card back where the page last read it. A focus that followed the card
// to its new column goes back with it, so the reader can press again from the same card.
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

// A card moved into Icebox or Done while the edges are hidden has no node of its own: the focus
// lands on the rail. A refusal puts the card back in its column, and the focus goes with it,
// from the rail it was left on.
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

// Another tab's Hide Icebox and Done draws Icebox as a rail while the focus stays here, on a card
// a keyboard move put in Icebox and whose answer is still out. The card's node goes away and
// the focus goes to the rail, as it does for a card moved into a collapsed rail.
test("Icebox hidden while a keyboard move's card stands in it gives the focus to its rail", async () => {
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup, setShowEdges } = renderBoard({}, true, [
    issue({ key: "CORE-1", rank: "a", status: "backlog", title: "Alpha" }),
    issue({ key: "CORE-2", rank: "b", status: "backlog", title: "Bravo" }),
  ]);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    act(() => within(board).getByRole("article", { name: "CORE-1 Alpha" }).focus());
    await user.keyboard("{Shift>}H{/Shift}");
    const icebox = within(board).getByRole("region", { name: "Icebox" });
    await waitFor(() =>
      expect(within(icebox).getByRole("article", { name: "CORE-1 Alpha" })).toHaveFocus()
    );
    act(() => setShowEdges(false));
    await waitFor(() =>
      expect(within(board).getByRole("region", { name: "Icebox (collapsed)" })).toHaveFocus()
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

// A move Dispatch refuses under the parent-status rule puts the card back and asks. The card the
// choice then places is drawn again, and twice more as the read that follows answers, and the
// focus follows it through each of those draws.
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
      expect(within(retro).getByRole("article", { name: "CORE-2 Bravo" })).toBeTruthy()
    );
    const question = await screen.findByRole("dialog", { name: "Move CORE-2 to Done?" });
    expect(
      within(question).getByRole("list", { name: "Issues that stop this change" })
    ).toHaveTextContent("CORE-5 Open grandchild (below CORE-2, Backlog)");
    expect(within(question).queryByRole("button", { name: "Unlink them" })).not.toBeInTheDocument();
    // The read that follows the choice answers the status Dispatch wrote, so the card is drawn
    // again in its new column after the choice has placed it there.
    listIssues.mockImplementation(async () =>
      parentIssues.map((entry) =>
        entry.key === "CORE-2" ? { ...entry, status: "done" as const } : entry
      )
    );
    const moveThem = within(question).getByRole("button", { name: /Move them with it/ });
    await waitFor(() => expect(moveThem).toBeEnabled());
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

// A reader who presses a blank spot while the move is out has the focus on the body by their own
// act, not because the card went: the refusal puts the card back and leaves that focus alone.
test("a refused keyboard move leaves alone a body the reader's own press left", async () => {
  const user = userEvent.setup();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    act(() => within(board).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const inProgress = within(board).getByRole("region", { name: "In progress" });
    const landed = await waitFor(() => {
      const card = within(inProgress).getByRole("article", { name: "CORE-2 Bravo" });
      expect(card).toHaveFocus();
      return card;
    });
    act(() => landed.blur());
    expect(document.body).toHaveFocus();
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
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

// A move's claim ends with the move. A reader who then presses a blank spot keeps the focus on
// the body when someone else moves the card later: the draw of their making takes no focus.
test("a refused keyboard move's claim ends with it, so a later draw of someone else's leaves a body focus alone", async () => {
  const user = userEvent.setup();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, keyboardIssues);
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
    const back = await waitFor(() => {
      const card = within(todo).getByRole("article", { name: "CORE-2 Bravo" });
      expect(card).toHaveFocus();
      return card;
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    await act(async () => {
      await afterFrameAndTasks();
    });
    act(() => back.blur());
    expect(document.body).toHaveFocus();
    // Someone else moves the card to In progress, and the board reads it.
    listIssues.mockImplementation(async () =>
      keyboardIssues.map((entry) =>
        entry.key === "CORE-2" ? { ...entry, status: "in_progress" as const } : entry
      )
    );
    await act(async () => {
      await queryClient.invalidateQueries();
      await afterFrameAndTasks();
    });
    await waitFor(() =>
      expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toBeTruthy()
    );
    await afterFrameAndTasks();
    expect(document.body).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

test("a landed keyboard move's claim ends with it, so a later draw of someone else's leaves a body focus alone", async () => {
  const user = userEvent.setup();
  const patchIssue = answerIssuePatches();
  const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    // The read after the move answers the card where the move put it, at the rank Dispatch gave.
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
    // Someone else moves the card back to Todo, and the board reads it.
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

// A move the rule's dry run checks first reads the list again inside the board's scope once its
// PATCH is refused, and that read can answer the list the board already draws: it then draws
// nothing, and the claim ends as the read does.
test("a refused checked keyboard move's claim ends with its read, so a later draw of someone else's leaves a body focus alone", async () => {
  const user = userEvent.setup();
  const statusChanges = answerStatusChanges().mockImplementation(async () =>
    fixtureAnswer("dry-run")
  );
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
  const { cleanup, listIssues, queryClient } = renderBoard({}, true, parentIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    act(() => within(board).getByRole("article", { name: "CORE-1 Parent" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    expect(statusChanges).toHaveBeenCalledWith(
      "CORE-1",
      { dry_run: true, status: "done" },
      keyedAttempt
    );
    const done = within(board).getByRole("region", { name: "Done" });
    await waitFor(() =>
      expect(within(done).getByRole("article", { name: "CORE-1 Parent" })).toHaveFocus()
    );
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
    });
    const retro = within(board).getByRole("region", { name: "Retro" });
    const back = await waitFor(() => {
      const card = within(retro).getByRole("article", { name: "CORE-1 Parent" });
      expect(card).toHaveFocus();
      return card;
    });
    await waitFor(() => expect(queryClient.isMutating() + queryClient.isFetching()).toBe(0));
    await act(async () => {
      await afterFrameAndTasks();
    });
    act(() => back.blur());
    expect(document.body).toHaveFocus();
    // A later close redraws the card but must not revive the completed move's focus claim.
    listIssues.mockImplementation(async () =>
      parentIssues.map((entry) =>
        entry.key === "CORE-1" ? { ...entry, status: "done" as const } : entry
      )
    );
    await act(async () => {
      await queryClient.invalidateQueries();
      await afterFrameAndTasks();
    });
    await waitFor(() =>
      expect(within(done).getByRole("article", { name: "CORE-1 Parent" })).toBeTruthy()
    );
    await afterFrameAndTasks();
    expect(document.body).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
  }
});

// The focus a refusal gives back asks for no scroll where the reader scrolled while the PATCH was
// out, as the focus that follows a placed card does. The board's own hand-off to the placed card
// can scroll the page, as a browser's focus does: that scroll is not the reader's, so the focus
// given back then scrolls as the browser's own does.
const refusalScrolls = [
  ["the reader scrolls the window while the PATCH is out", { preventScroll: true }],
  ["nothing scrolls", "none"],
  ["the board's hand-off to the placed card scrolls the window", "none"],
] as const;
for (const [what, asked] of refusalScrolls) {
  test(`the focus a refused keyboard move gives back asks for no scroll where the reader scrolled while the PATCH was out (${what})`, async () => {
    const user = userEvent.setup();
    const refusal = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
    const { cleanup } = renderBoard({}, undefined, keyboardIssues);
    const moves = watchMoves();
    // A focus that lands on a card in In progress scrolls the window, as a browser's focus brings
    // the card into view.
    const intoView = (event: FocusEvent) => {
      const target = event.target;
      if (target instanceof HTMLElement && target.closest('[data-board-column="in_progress"]')) {
        window.scrollTo(0, 240);
      }
    };
    if (what === "the board's hand-off to the placed card scrolls the window") {
      document.addEventListener("focusin", intoView);
    }
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      act(() => within(board).getByRole("article", { name: "CORE-2 Bravo" }).focus());
      await user.keyboard("{Shift>}L{/Shift}");
      const inProgress = within(board).getByRole("region", { name: "In progress" });
      await waitFor(() =>
        expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
      );
      if (what === "the reader scrolls the window while the PATCH is out") {
        act(() => window.scrollTo(0, 240));
      }
      const before = moves.focused.length;
      await act(async () => {
        refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
      });
      const todo = within(board).getByRole("region", { name: "Todo" });
      await waitFor(() =>
        expect(within(todo).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
      );
      const givenBack = moves.focused
        .slice(before)
        .filter(({ target }) => target.dataset.boardCard === "CORE-2")
        .map(({ options }) => options ?? "none");
      expect(givenBack).toEqual([asked]);
    } finally {
      document.removeEventListener("focusin", intoView);
      moves.restore();
      window.scrollTo(0, 0);
      cleanup();
      patchIssue.mockRestore();
    }
  });
}

// Two moves can be out at once: the second takes its turn behind the first (`useBoardMoves`), and
// the reader's focus is on the card of the second. A refusal of the first leaves it there.
test("a refusal of an earlier keyboard move leaves the focus on the card a later one moved", async () => {
  const user = userEvent.setup();
  const first = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches()
    .mockImplementationOnce(() => first.promise)
    .mockImplementation(() => new Promise<Issue>(() => {}));
  const { cleanup } = renderBoard({}, undefined, keyboardIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const todo = within(board).getByRole("region", { name: "Todo" });
    act(() => within(todo).getByRole("article", { name: "CORE-1 Alpha" }).focus());
    await user.keyboard("{Shift>}J{/Shift}");
    await waitFor(() =>
      expect(within(todo).getByRole("article", { name: "CORE-1 Alpha" })).toHaveFocus()
    );
    // The second move, on another card, while the first is unanswered.
    act(() => within(todo).getByRole("article", { name: "CORE-3 Charlie" }).focus());
    await user.keyboard("{Shift>}K{/Shift}");
    await waitFor(() =>
      expect(
        within(todo)
          .getAllByRole("article")
          .map((node) => node.getAttribute("aria-label"))
      ).toEqual(["CORE-2 Bravo", "CORE-3 Charlie", "CORE-1 Alpha"])
    );
    const charlie = within(todo).getByRole("article", { name: "CORE-3 Charlie" });
    expect(charlie).toHaveFocus();

    await act(async () => {
      first.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
    });
    await afterFrameAndTasks();
    expect(within(todo).getByRole("article", { name: "CORE-3 Charlie" })).toHaveFocus();
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

// The read after a refusal can draw the card in a collapsed cell - here someone else closed it
// meanwhile, as a choice of the rule's question can close it too. The card then has no node of
// its own, and the focus goes to the rail of the cell the card is in now, not the one it left.
test("a refused keyboard move whose read draws the card in a collapsed cell gives the focus to that rail", async () => {
  const user = userEvent.setup();
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
  const list = [
    issue({ key: "CORE-1", rank: "a", status: "retro", title: "Alpha" }),
    issue({ key: "CORE-2", rank: "b", status: "retro", title: "Bravo" }),
  ];
  const { cleanup, listIssues } = renderBoard({}, undefined, list);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const retro = within(board).getByRole("region", { name: "Retro" });
    act(() => within(retro).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    const read = Promise.withResolvers<void>();
    listIssues.mockImplementation(async () => {
      await read.promise;
      return list.map((entry) =>
        entry.key === "CORE-2" ? { ...entry, status: "done" as const } : entry
      );
    });
    await user.keyboard("{Shift>}K{/Shift}");
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
    });
    await waitFor(() =>
      expect(within(retro).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
    );
    await act(async () => {
      read.resolve();
      await afterFrameAndTasks();
    });
    await waitFor(() =>
      expect(within(board).getByRole("region", { name: "Done (collapsed)" })).toHaveFocus()
    );
  } finally {
    cleanup();
    patchIssue.mockRestore();
  }
});

// The app tells React of a cache write a task after it (`main.tsx` installs
// `oneTaskNotifications`), so the read after a refusal draws after the move's promise has
// settled. `holdNotifications` gives these rows that order; the setup tells each write at once.
for (const [what, answered, column] of [
  ["someone else moved the card to Testing", "testing", "testing"],
  ["the card is where the refusal put it", "todo", "todo"],
] as const) {
  test(`a refused keyboard move's focus follows the card through the read after the refusal (${what})`, async () => {
    const user = userEvent.setup();
    const refusal = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
    const { cleanup, listIssues, queryClient } = renderBoard({}, undefined, keyboardIssues);
    const restoreRemoval = blurOnRemoval();
    let held: { tell: () => void } | undefined;
    try {
      const board = await screen.findByRole("region", { name: "Project board" });
      act(() => within(board).getByRole("article", { name: "CORE-2 Bravo" }).focus());
      await user.keyboard("{Shift>}L{/Shift}");
      const inProgress = within(board).getByRole("region", { name: "In progress" });
      await waitFor(() =>
        expect(within(inProgress).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
      );
      // The read after the refusal stays on the wire until the refusal's draw is done.
      const read = Promise.withResolvers<IssueSummary[]>();
      const readsBefore = listIssues.mock.calls.length;
      listIssues.mockImplementation(() => read.promise);
      held = holdNotifications();
      await act(async () => {
        refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
      });
      await waitFor(() => expect(listIssues.mock.calls.length).toBeGreaterThan(readsBefore));
      // The task that tells React of the refusal's write: the card is drawn back in Todo.
      held.tell();
      held = undefined;
      const todo = within(board).getByRole("region", { name: "Todo" });
      await waitFor(() =>
        expect(within(todo).getByRole("article", { name: "CORE-2 Bravo" })).toHaveFocus()
      );
      held = holdNotifications();
      await act(async () => {
        read.resolve(
          keyboardIssues.map((entry) =>
            entry.key === "CORE-2" ? { ...entry, status: answered } : entry
          )
        );
      });
      await waitFor(() => expect(queryClient.isFetching()).toBe(0));
      // The move's promise settles here, before the task that tells React of the read's answer.
      await act(async () => {
        await afterFrameAndTasks();
      });
      held.tell();
      held = undefined;
      await act(async () => {
        await afterFrameAndTasks();
      });
      expect(boardFocus()).toBe(`CORE-2 Bravo in ${column}`);
    } finally {
      held?.tell();
      restoreRemoval();
      cleanup();
      patchIssue.mockRestore();
    }
  });
}

// Guard: the board's claim lives with its move and the read the move ends with, not with the
// press (`moveFocus`), so a move the reader stopped, which may have been made, is still claimed
// as its card goes back and as the read after it draws the card where the move put it: the focus
// follows the card both times.
test("guard: a keyboard move the reader stopped, drawn made by the read after it, keeps the focus on its card", async () => {
  jest.useFakeTimers();
  const down = new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed to fetch"));
  const patchIssue = answerIssuePatches().mockRejectedValue(down);
  const list = [...keyboardIssues];
  const { cleanup, queryClient } = renderBoard({}, undefined, list);
  try {
    const user = userOnFakeClock();
    await tick(100);
    const board = screen.getByRole("region", { name: "Project board" });
    act(() => within(board).getByRole("article", { name: "CORE-2 Bravo" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");
    list[1] = { ...keyboardIssues[1], status: "in_progress" } as IssueSummary;
    await stopTheLateWrite(queryClient);
    await tick(1_000);
    expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");
  } finally {
    realClock();
    cleanup();
    patchIssue.mockRestore();
  }
});

// A choice of the rule's question writes the status, and the card's place goes as a PATCH of its
// own. That PATCH refused leaves the status Dispatch wrote, so the read that follows draws the
// card in its new column, and the focus is on the card there. The refusal and that read are held
// apart here, so the rollback is drawn before the read answers: two draws, not one.
test("a rank PATCH refused after a choice of the question leaves the focus on the card at the status Dispatch wrote", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(async () => fixtureAnswer("changed"));
  const refusal = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => refusal.promise);
  const { cleanup, listIssues } = renderBoard({}, true, parentIssues);
  try {
    const board = await screen.findByRole("region", { name: "Project board" });
    const retro = within(board).getByRole("region", { name: "Retro" });
    act(() => within(retro).getByRole("article", { name: "CORE-1 Parent" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const question = await screen.findByRole("dialog");
    // Dispatch wrote the status the choice sent, so the read that follows answers it - held here
    // until the board has drawn the rollback.
    const read = Promise.withResolvers<void>();
    listIssues.mockImplementation(async () => {
      await read.promise;
      return parentIssues.map((entry) =>
        entry.key === "CORE-1" ? { ...entry, status: "done" as const } : entry
      );
    });
    const moveThem = within(question).getByRole("button", { name: /Move them with it/ });
    await waitFor(() => expect(moveThem).toBeEnabled());
    await user.click(moveThem);
    const done = within(board).getByRole("region", { name: "Done" });
    // The choice placed the card, and the focus went with it.
    await waitFor(() =>
      expect(within(done).getByRole("article", { name: "CORE-1 Parent" })).toHaveFocus()
    );
    // The rank PATCH is refused: the card goes back to Retro while the read is still out.
    await act(async () => {
      refusal.reject(new ApiError(400, { code: "RANK_INPUT", error: "rank neighbors" }));
    });
    await waitFor(() =>
      expect(within(retro).getByRole("article", { name: "CORE-1 Parent" })).toHaveFocus()
    );
    // Then the read answers the status Dispatch wrote, and the focus goes with the card again.
    await act(async () => {
      read.resolve();
      await afterFrameAndTasks();
    });
    await waitFor(() =>
      expect(within(done).getByRole("article", { name: "CORE-1 Parent" })).toHaveFocus()
    );
  } finally {
    cleanup();
    patchIssue.mockRestore();
    statusChanges.mockRestore();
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
    listIssues.mockResolvedValue(
      laneIssues.map((row) => (row.key === "CORE-1" ? { ...row, ...picked } : row))
    );
    await act(async () => answer.resolve({ ...patched, ...picked, key: "CORE-1" }));
    await waitFor(() => expect(listIssues.mock.calls.length).toBeGreaterThan(1));
    expect(document.activeElement).toBe(moved);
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
// within one lane and never into another; that stop is a group named for the lane's columns.
test("a lane's scroller takes tabindex -1 while it draws a card, and is a named group with no tabindex while it draws none", async () => {
  const doneP2 = issue({ key: "CORE-4", priority: 2, rank: "d", status: "done", title: "Done" });
  const { cleanup } = renderBoard({}, undefined, [...laneIssues, doneP2], "/projects/CORE", true);
  try {
    const p0Lane = await screen.findByRole("region", { name: "P0 lane" });
    const p0 = within(p0Lane).getByTestId("board-lane-scroll-container");
    expect(p0.getAttribute("tabindex")).toBe("-1");
    expect(p0.hasAttribute("role")).toBe(false);
    expect(p0.hasAttribute("aria-label")).toBe(false);
    expect(
      within(p0)
        .getByRole("link", { name: /CORE-1/ })
        .hasAttribute("tabindex")
    ).toBe(false);
    const p1Lane = screen.getByRole("region", { name: "P1 lane" });
    expect(within(p1Lane).queryAllByRole("article")).toHaveLength(0);
    const p1 = within(p1Lane).getByRole("group", { name: "P1 lane columns" });
    expect(p1).toBe(within(p1Lane).getByTestId("board-lane-scroll-container"));
    expect(p1.hasAttribute("tabindex")).toBe(false);
    const p2Lane = screen.getByRole("region", { name: "P2 lane" });
    expect(within(p2Lane).getByRole("region", { name: "Done (collapsed)" })).toHaveTextContent("1");
    const p2 = within(p2Lane).getByRole("group", { name: "P2 lane columns" });
    expect(p2).toBe(within(p2Lane).getByTestId("board-lane-scroll-container"));
    expect(p2.hasAttribute("tabindex")).toBe(false);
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

// Todo of the P1 lane: Root one, its child, Root two, Root three. Roots only hides the child, so
// Root three moved up one place lands between the two roots shown, never next to the child.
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
  return within(priorityCard()).getByRole("button", { name: pickNamed("Priority of CORE-1") });
}

test("picking P1 on an inherited P0 board card gives it its own P1 before the answer", async () => {
  const user = userEvent.setup();
  const patchIssue = patchInFlight();
  const { cleanup } = renderBoard({}, undefined, [priorityChild], "/projects/CORE", true);
  try {
    const card = await screen.findByRole("article", { name: "CORE-1 Plan the work" });
    const before = card.textContent;
    await pick(user, "Priority of CORE-1", "P1");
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

/** CORE-1 at its own P0, with no issue above it to inherit from. */
const ownP0 = issue({ key: "CORE-1", priority: 0, status: "todo" });

/** A pick of CORE-1's priority from its card on the Board with lanes: the priority it picks from
 *  and how its write ends, in words, then the row it picks and that ending. */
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

// The card is drawn in the lane of the priority it works at, so what draws the pick moves it to
// another lane and draws its trigger anew there: an Unset of an own P2 inheriting P0 at the
// pick's landing, long after the press; a P3 of an own P0 at the press, back to P0 as the pick
// the reader stopped is put back, and to P3 again once the read after it draws it made. The pick
// is the reader's while its write is out and through the read that draws it, so the focus follows
// the card's own trigger each time.
test.each(lanePicks)(
  "with lanes on, a pick of %s that %s hands the focus to the moved card's own Priority trigger in the lane it ends in",
  async (_from, _ending, picked, ending) => {
    jest.useFakeTimers();
    const save = Promise.withResolvers<Issue>();
    // A write the reader stops is tried until then: each attempt here fails on the network.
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
      await user.keyboard("{Enter}");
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

test("a refused board priority pick restores the inherited P0 and offers Retry", async () => {
  const user = userEvent.setup();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  // The flat board keeps the same picker mounted while it draws the pick and its refusal.
  const { cleanup } = renderBoard({}, undefined, [priorityChild]);
  try {
    await screen.findByRole("article", { name: "CORE-1 Plan the work" });
    await pick(user, "Priority of CORE-1", "P1");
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
    // Single letters never fire on an editable target: on the closed trigger a letter is the
    // list's, which opens with it in its text box, and the board's `j` moves to no other card.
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

/** Opens the row's filter panel if it is closed. In the bar's look the trigger says its count
 *  only while a narrowing is on. */
async function openFilters(): Promise<void> {
  const user = userEvent.setup();
  const disclosure = await screen.findByRole("button", { name: /^Filter( · \d+)?$/ });
  if (disclosure.getAttribute("aria-expanded") === "false") {
    await user.click(disclosure);
  }
}

/** The Board's control bar itself: a chip is drawn there and, while the filter panel is open,
 *  again at the panel's top, which is portalled outside the bar. */
function bar(): HTMLElement {
  return controlBar("the Board");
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
    await user.click(within(bar()).getByRole("button", { name: "Remove Needs you filter" }));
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

test("Roots only keeps only issues with no parent, counts on the trigger, and lives in the URL", async () => {
  const user = userEvent.setup();
  const { getMyState, listIssues, view } = renderControlRow([
    issue({ key: "CORE-1", title: "Root" }),
    issue({ key: "CORE-2", parent: "CORE-1", title: "Child" }),
  ]);
  const roots = () => screen.getByRole("button", { name: "Roots only" });
  try {
    await screen.findByText("Child");
    await openFilters();
    expect(roots()).toHaveAttribute("aria-pressed", "false");
    await user.click(roots());
    expect(roots()).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("Root")).toBeTruthy();
    expect(screen.queryByText("Child")).not.toBeInTheDocument();
    expect(screen.getByTestId("location-search").textContent).toBe("?roots=1");
    expect(screen.getByRole("button", { name: "Filter · 1" })).toBeTruthy();

    await user.click(roots());
    expect(screen.getByTestId("location-search").textContent).toBe("");
    expect(await screen.findByText("Child")).toBeTruthy();

    await user.click(roots());
    await user.click(within(bar()).getByRole("button", { name: "Remove Roots only filter" }));
    expect(screen.getByTestId("location-search").textContent).toBe("");
    expect(await screen.findByText("Child")).toBeTruthy();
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
    expect(within(bar()).getByRole("button", { name: "Remove Search: guid filter" })).toBeTruthy();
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

// The Board's search matches an issue's key and title alone (`issue-filters.ts`), where the
// List's matches more fields, so its placeholder says what it matches.
test("the Board's search box says it matches a key or a title", async () => {
  const { getMyState, listIssues, view } = renderControlRow([issue({ title: "Core work" })]);
  try {
    await screen.findByText("Core work");
    expect(screen.getByRole("searchbox", { name: "Search issues" })).toHaveAttribute(
      "placeholder",
      "Search by key or title"
    );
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
    const disclosure = screen.getByRole("button", { name: "Filter" });
    expect(disclosure).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: "Labels" })).not.toBeInTheDocument();

    await user.click(disclosure);
    await user.click(screen.getByRole("button", { name: "Needs you" }));
    expect(screen.getByRole("button", { name: "Filter · 1" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    await user.click(screen.getByRole("button", { name: "Filter · 1" }));
    await user.click(within(bar()).getByRole("button", { name: "Remove Needs you filter" }));
    expect(screen.getByRole("button", { name: "Filter" })).toBeTruthy();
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
    const disclosure = await screen.findByRole("button", { name: "Filter · 1" });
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
    await screen.findByRole("button", { name: "Filter · 1" });
    expect(screen.queryByRole("button", { name: "Status" })).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Remove Status: Done filter" })
    ).not.toBeInTheDocument();
    expect(within(bar()).getByRole("button", { name: "Remove Label: x filter" })).toBeTruthy();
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
    const trigger = screen.getByRole("button", { name: "Filter · 1" });
    // Nothing is stored and a filter is on: the panel stands open, as the stored choice says.
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    const panel = screen.getByRole("dialog", { name: "Filter" });
    // The focus starts where the page starts, not on the panel's first control.
    expect(within(panel).getByRole("button", { name: "Labels · 1" })).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBeNull();

    // The reader's own press closes it, and their next one opens it with the focus in it, on its
    // first control: the chip of the narrowing that is on, which the panel lists at its top.
    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("collapsed");
    await user.click(trigger);
    expect(window.localStorage.getItem(PANEL_CHOICE)).toBe("expanded");
    expect(
      within(screen.getByRole("dialog", { name: "Filter" })).getByRole("button", {
        name: "Remove Label: bug filter",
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
    await screen.findByRole("button", { name: "Filter · 2" });
    const trigger = screen.getByRole("button", { name: "Filter · 2" });
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    // A press while the panel is shut.
    await user.click(screen.getByRole("searchbox", { name: "Search issues" }));
    // A chip's removal.
    await user.click(screen.getByRole("button", { name: "Remove Needs you filter" }));
    expect(screen.getByRole("button", { name: "Filter · 1" })).toBe(trigger);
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
// before code"). Only a close can be refused, so a card with an open child (`progress.children`)
// moves to Done only after the rule's dry run, and to any other status at once; the route's answers
// are the real server's (`status-change-fixtures.ts`).

/** CORE-1 in Retro, the column before Done, a card with one open child. */
const parentCard = issue({
  key: "CORE-1",
  progress: { children: { done: 0, total: 1 }, tasks: null },
  rank: "a",
  status: "retro",
  title: "Parent",
});

/** CORE-1 with an open child, then two cards with neither a parent nor a child: Bravo beside it in
 *  Retro, and Charlie in Done. */
const parentIssues: IssueSummary[] = [
  parentCard,
  issue({ key: "CORE-2", rank: "b", status: "retro", title: "Bravo" }),
  issue({ key: "CORE-3", rank: "c", status: "done", title: "Charlie" }),
];

/** Which request of the route `input` is: a dry run or a write, with `include_children` or not. */
function statusChangeOf(input: { dry_run?: boolean; include_children?: boolean }): string {
  const option = input.include_children === true ? "include_children" : "another option";
  return `${input.dry_run === true ? "dry run" : "write"} with ${option}`;
}

/** A move that asks: its own dry run is refused by the rule (ACME-4's open child), once `held`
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
      first = hook.result.current.moveCard("CORE-1", "done", 0);
      second = hook.result.current.moveCard("CORE-2", "done", 0);
      await settle();
    });
    expect(statusChanges).toHaveBeenCalledTimes(1);
    // The card being checked has not moved; the second has, and its PATCH waits its turn.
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
      const doneColumn = within(board).getByRole("region", { name: "Done" });
      await waitFor(() =>
        expect(within(doneColumn).getByRole("article", { name: "CORE-1 Parent" })).toBeDefined()
      );
      expect(pressed).not.toBeInTheDocument();
      await afterFrameAndTasks();
      const kept = {
        "moved on": bravo,
        "opened another dialog and put the focus on the body": document.body,
        "put the focus on the body": document.body,
        "put the focus on the card's own link": within(doneColumn).getByRole("article", {
          name: "CORE-1 Parent",
        }),
        stayed: within(doneColumn).getByRole("article", { name: "CORE-1 Parent" }),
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

// A second Shift+L while the first move's dry run is out takes its turn behind the first
// (`useBoardMoves`). Pressed on the same card, the focus belongs to that card, so it follows the
// card as the first move places it; pressed on another card, it stays on that other card.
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
      // The reads after the moves answer each moved card where its move put it.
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
      // Both moves end, and the reads after them: the focus stays.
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
  /** CORE-1's card, which the move takes from Retro to Done. */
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
// is theirs (`moveFocus`). Each is read here for each kind of act a reader makes while a
// checked keyboard move's dry run is out, each sent as an engine sends it.
describe("the Board's hand-off after a checked keyboard move, for each kind of the reader's act", () => {
  /** Shift+L on CORE-1 of `parentIssues`, whose open child sends the move to the rule's dry run
   *  first, held while the reader does `reader`. The dry run then answers, which places the card:
   *  the board draws it in Done and takes its node in Retro away. Answers where the focus
   *  rests a frame and two tasks after that draw (`boardFocus`). */
  async function afterCheckedMove(reader: BoardReader): Promise<string> {
    const user = userEvent.setup();
    const dryRun = Promise.withResolvers<StatusChangeAnswer>();
    const statusChanges = answerStatusChanges().mockImplementation(() => dryRun.promise);
    const patchIssue = patchInFlight();
    const { cleanup } = renderBoard({}, true, parentIssues);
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
      const doneColumn = within(board).getByRole("region", { name: "Done" });
      await waitFor(() =>
        expect(within(doneColumn).getByRole("article", { name: "CORE-1 Parent" })).toBeDefined()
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
      expect(await afterCheckedMove(reader)).toBe("CORE-1 Parent in done");
    });
  }

  // The focus that follows the card takes back no scroll the reader made while the dry run was
  // out: where their wheel moved the window, or the card's own sideways box, by more than 1 px
  // between the press and the placing of the card, the focus asks for none (`preventScroll`), so
  // they stay where they scrolled. Where it scrolled nothing, the focus scrolls as the browser's
  // own does, which brings the card into the box's view in its new column. happy-dom scrolls
  // nothing, so each case sets where the wheel took the page as it sends the wheel.
  const scrolls: readonly (readonly [string, (pressed: HTMLElement) => void, FocusOptions?])[] = [
    [
      "a wheel over the card that scrolls the window down",
      () => window.scrollTo(0, 240),
      { preventScroll: true },
    ],
    [
      "a sideways wheel over the card that scrolls the board's box",
      (pressed) => {
        const box = pressed.closest<HTMLElement>('[data-layout-scroll="board"]');
        if (box === null) throw new Error("the card stands in no sideways box of the board");
        box.scrollLeft = 240;
      },
      { preventScroll: true },
    ],
    ["a wheel over the card that scrolls nothing", () => undefined],
  ];
  for (const [what, scroll, asked] of scrolls) {
    test(`the focus that follows the card asks for no scroll where the reader scrolled while the dry run was out, and for the browser's own where they did not (the reader: ${what})`, async () => {
      const moves = watchMoves();
      let pressedCard: HTMLElement | undefined;
      try {
        const landed = await afterCheckedMove(async ({ pressed }) => {
          pressedCard = pressed;
          act(() => {
            pressed.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
            scroll(pressed);
          });
        });
        expect(landed).toBe("CORE-1 Parent in done");
        const followed = moves.focused.filter(
          ({ target }) => target !== pressedCard && target.dataset.boardCard === "CORE-1"
        );
        expect(
          followed.map(({ options }) => options),
          "the focus that followed the card asked for another scroll"
        ).toEqual([asked]);
      } finally {
        moves.restore();
        window.scrollTo(0, 0);
      }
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
      "CORE-2 Bravo in retro",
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
    await waitFor(() => expect(choice).toBeEnabled());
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
    const { cleanup } = renderBoard({}, true, parentIssues);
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
      const question = await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" });
      const moveThem = within(question).getByRole("button", { name: "Move them with it" });
      await waitFor(() => expect(moveThem).toBeEnabled());
      await user.click(moveThem);
      const doneColumn = within(board).getByRole("region", { name: "Done" });
      await waitFor(() =>
        expect(within(doneColumn).getByRole("article", { name: "CORE-1 Parent" })).toBeDefined()
      );
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await afterFrameAndTasks();
      expect(
        opener === "the body"
          ? document.body
          : within(doneColumn).getByRole("article", { name: "CORE-1 Parent" })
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

// Only a close can be refused, so a move of a card with an open child to any other status sends
// no dry run: its PATCH goes at once, as a move of a card with no child does.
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
    // Asking: the card has not moved, and nothing is written.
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
    // The status is the status change's; the PATCH carries the card's place alone.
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

// A list read already on the wire when a card's move asks its question does not wait for the move,
// so it can fail while the question is open. The board then says it could not load the list, and
// the question stays: it belongs to the board's move, not to the list, and its answer ends the move
// that every later read of the list waits for.
test("board: asking - a list read that fails while the question is open leaves the question drawn, and its answer ends the move", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(() => new Promise<StatusChangeAnswer>(() => {}));
  const patchIssue = patchInFlight();
  const { cleanup, listIssues, queryClient } = renderBoard({}, true, parentIssues);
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
    const question = await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" });
    expect(boardMovesPending(queryClient)).toBe(1);

    await act(async () => {
      inFlight.reject(new ApiError(500, { code: "INTERNAL", error: "the list failed" }));
    });
    await screen.findByText("Could not load board.");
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

// A keyboard close of a card with an open child places nothing before its dry run answers, so the
// board says the move once the card lands, in the words of every other keyboard move to Done. On a
// board in swimlanes the card stays in its lane.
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

// A keyboard close of a card with an open child places nothing before its dry run, so
// focus follows the card only once the move places it. A move that ends without placing it takes no
// focus later: the next change of the board's columns leaves focus where the reader put it.
test("Shift+L of a card with an open child, its question cancelled, leaves focus where the reader puts it when the board next changes", async () => {
  const user = userEvent.setup();
  const statusChanges = answerTheQuestion(() => new Promise<StatusChangeAnswer>(() => {}));
  const patchIssue = patchInFlight();
  const { cleanup, listIssues, queryClient } = renderBoard({}, true, parentIssues);
  try {
    const shown = await screen.findByRole("region", { name: "Project board" });
    act(() => within(shown).getByRole("article", { name: "CORE-1 Parent" }).focus());
    await user.keyboard("{Shift>}L{/Shift}");
    const question = await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" });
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

/** CORE-1 with its open child CORE-2 under it, both in Retro. */
const childIssues: IssueSummary[] = [
  parentCard,
  issue({ key: "CORE-2", parent: "CORE-1", rank: "b", status: "retro", title: "Child" }),
];

// A keyboard close whose question's Move them with it lands closes the card's open child with it.
// The board says the card's move once the card lands, and the child is in the cell by then: the
// card's rank PATCH names it as the card's neighbour there.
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
    await waitFor(() => expect(moveThem).toBeEnabled());
    // Asking: the card has not moved, so nothing is said of it yet.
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

// When neither the clipboard nor the legacy fallback can copy a focused card's reference or key,
// the board announces that the copy failed rather than saying it copied.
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
