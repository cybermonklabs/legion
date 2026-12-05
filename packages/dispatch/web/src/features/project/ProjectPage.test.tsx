import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  render,
  screen,
  waitFor,
  waitForElementToBeRemoved,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { controlBar } from "../../__tests__/chips-line";
import { answerRequests } from "../../__tests__/network";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type { ArchitectureSource, InboxRow, IssueSummary } from "../../api/types";
import { withWaitingOnPerson } from "../inbox/inbox-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { ProjectPage } from "./ProjectPage";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function LocationProbe() {
  const location = useLocation();
  return (
    <output data-testid="location">
      {location.pathname}
      {location.search}
    </output>
  );
}

/** Where Open keeps its layout in this browser: the project's table record (`viewLayoutKey`). */
const OPEN_RECORD = "dispatch.project-table.CORE";

/** The layout Open's record keeps, or undefined where it keeps none. */
function openLayout(): unknown {
  return JSON.parse(window.localStorage.getItem(OPEN_RECORD) ?? "{}").layout;
}

/** The reader going back: the browser's Back button, or anything that calls `navigate(-1)`. */
function GoBack(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Go back
    </button>
  );
}

/** One open ask. The person it waits on is resolved as the server resolves it
 *  (`coalesce(a.asked_of, i.assignee, p.default_assignee)`, through `withWaitingOnPerson`), so
 *  an override that moves the issue's assignee, or hands the ask to somebody, moves that person
 *  with it. */
function inboxRow(overrides: Partial<InboxRow> = {}): InboxRow {
  const row: InboxRow = {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-09-11T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    // The pill counts the reader's own: `renderPage` signs in as `alice`.
    issue: { assignee: "alice", key: "CORE-1", title: "Fix the thing" },
    issue_key: "CORE-1",
    last_reply: null,
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    thread: {
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
    },
    priority: null,
    priority_from: null,
    resolved_priority: null,
    snoozed_until: null,
    question: "Which approach?",
    state: "open",
    waiting_on: "human",
    urgency: "med",
    ...overrides,
  };
  return withWaitingOnPerson(row);
}

/** `path` is the address the page opens at, or the reader's history, oldest first, ending at that
 *  address: a page with history behind it draws a Go back button beside it. `sources` is what
 *  `GET /projects/CORE/architecture-sources` answers: the project's sources (a non-empty list
 *  opens it on Architecture; `[]`, the default, on Issues, as every render here expects unless it
 *  says otherwise), an `ApiError` for a failure, or `"pending"` for a lookup that never
 *  settles. */
function renderPage(
  path: string | readonly string[],
  projects = [
    {
      created_at: "2026-09-10T00:00:00Z",
      key: "CORE",
      name: "Core",
      open_asks: 0,
      gated_steps: [],
      proven_sessions: false,
    },
  ],
  login: string | null = "alice",
  inboxRows: InboxRow[] = [],
  sources: ArchitectureSource[] | ApiError | "pending" = []
) {
  // The project's issue list is read through `api.listIssues`, which the spy below answers -
  // except for a fetch the last assertion of a test starts: its query function awaits the
  // board-move gate first, so the call lands a microtask later, after this render's spies are
  // restored. That one reaches the client, and this answers it with the same empty list.
  answerRequests(http.get("/api/v1/issues", () => Response.json([])));
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(inboxRows);
  const whoAmI = spyOn(api, "whoAmI");
  if (login === null) {
    whoAmI.mockImplementation(() => Promise.withResolvers<never>().promise);
  } else {
    whoAmI.mockResolvedValue({ event_head: "0", kind: "user", login });
  }

  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockResolvedValue([]);
  const listProjectArchitectureSources = spyOn(api, "listProjectArchitectureSources");
  if (sources === "pending") {
    listProjectArchitectureSources.mockImplementation(() => Promise.withResolvers<never>().promise);
  } else if (sources instanceof ApiError) {
    listProjectArchitectureSources.mockRejectedValue(sources);
  } else {
    listProjectArchitectureSources.mockResolvedValue(sources);
  }
  // The Architecture pane's own tree fetch is not under test here; it never settles.
  const getArchitecture = spyOn(api, "getArchitecture").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const entries = typeof path === "string" ? [path] : [...path];
  const view = render(
    <MemoryRouter initialEntries={entries} initialIndex={entries.length - 1}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ProjectPage />
          <LocationProbe />
          {entries.length > 1 ? <GoBack /> : null}
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const restore = () => {
    view.unmount();
    getArchitecture.mockRestore();
    listProjectArchitectureSources.mockRestore();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listIssues.mockRestore();
    listProjectArtifacts.mockRestore();
    listProjects.mockRestore();
    whoAmI.mockRestore();
    // Open keeps its layout, the table or the Board, in the project's table record.
    window.localStorage.removeItem(OPEN_RECORD);
  };
  return {
    listProjectArchitectureSources,
    getInbox,
    getMyState,
    listIssues,
    listProjectArtifacts,
    listProjects,
    restore,
    view,
    whoAmI,
  };
}

const coreSource: ArchitectureSource = {
  branch: "main",
  components: 0,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: null,
  last_error: null,
  last_sync_at: null,
  project: "CORE",
  repo: "legion/legion",
};

test("the bare project path opens on Architecture when the project has sources, forwarding nothing, from one read", async () => {
  const user = userEvent.setup();
  const page = renderPage(
    "/projects/CORE",
    undefined,
    "alice",
    [],
    [coreSource, { ...coreSource, repo: "acme/infra" }]
  );
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByTestId("location").textContent).toBe("/projects/CORE/architecture");
    expect(screen.getByRole("tab", { name: "Architecture" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(screen.getByRole("tab", { name: "Issues" })).toBeTruthy();
    // The Table / Board control belongs to Issues only.
    expect(screen.queryByRole("button", { name: "Board" })).not.toBeInTheDocument();
    // `v` is inert here.
    await user.keyboard("v");
    expect(window.localStorage.getItem(OPEN_RECORD)).toBeNull();
    // One read of the project's source list decides it; the Architecture pane reads the tree.
    expect(page.listProjectArchitectureSources).toHaveBeenCalledTimes(1);
    expect(page.listProjectArchitectureSources).toHaveBeenCalledWith("CORE");
  } finally {
    page.restore();
  }
});

test("the bare project path with a query opens on Architecture without it when the project has sources", async () => {
  const page = renderPage(
    "/projects/CORE?label=frontend&q=core",
    undefined,
    "alice",
    [],
    [coreSource]
  );
  try {
    // The filter parameters are the Issues tab's; the Architecture tab carries no query.
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe("/projects/CORE/architecture")
    );
    expect(screen.getByRole("tab", { name: "Architecture" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
  } finally {
    page.restore();
  }
});

test("the bare project path opens on Issues with the filter parameters forwarded when there is no source, and the tab is absent", async () => {
  const page = renderPage("/projects/CORE?label=frontend&q=core");
  try {
    await screen.findByRole("heading", { name: "Core" });
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe(
        "/projects/CORE/issues?label=frontend&q=core"
      )
    );
    expect(screen.queryByRole("tab", { name: "Architecture" })).not.toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Issues" })).toHaveAttribute("aria-selected", "true");
    expect(await screen.findByRole("searchbox", { name: "Search issues" })).toHaveValue("core");
  } finally {
    page.restore();
  }
});

test("any other failure of the source lookup is shown, never silently turned into Issues", async () => {
  const page = renderPage("/projects/CORE", undefined, "alice", [], new ApiError(500, {}));
  try {
    expect(await screen.findByRole("alert")).toHaveProperty(
      "textContent",
      expect.stringContaining("Could not load this project's architecture sources.")
    );
    expect(screen.getByTestId("location").textContent).toBe("/projects/CORE");
    expect(screen.queryByRole("tab", { name: "Issues" })).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

// The Layout rule (`web/src/AGENTS.md`), point 6: on Issues, the Architecture tab exists only
// once the source read says there is a source, so Navigation says the read is still out, or that
// it failed and can be retried, rather than gaining a tab from a read the reader never saw.
test("on Issues, Navigation says the source read is pending, or failed with a Retry that brings the Architecture tab", async () => {
  const user = userEvent.setup();
  const pending = renderPage("/projects/CORE/issues", undefined, "alice", [], "pending");
  try {
    expect(await screen.findByText("Checking for an architecture…")).toHaveAttribute(
      "role",
      "status"
    );
    expect(screen.queryByRole("tab", { name: "Architecture" })).not.toBeInTheDocument();
  } finally {
    pending.restore();
  }

  const failed = renderPage("/projects/CORE/issues", undefined, "alice", [], new ApiError(500, {}));
  try {
    const alert = await screen.findByText(/^Could not check for an architecture\./);
    expect(alert).toHaveAttribute("role", "alert");
    failed.listProjectArchitectureSources.mockResolvedValue([coreSource]);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("tab", { name: "Architecture" })).toBeInTheDocument();
    expect(screen.queryByText("Could not check for an architecture.")).not.toBeInTheDocument();
  } finally {
    failed.restore();
  }
});

test("/architecture renders nothing while the source lookup is pending, like the bare path, so the tab strip never shows without its active tab", async () => {
  const page = renderPage("/projects/CORE/architecture", undefined, "alice", [], "pending");
  try {
    // Past the projects query (the `Loading project…` placeholder), with the source lookup
    // still open: no header, no tabs. Scoped to this render: bun runs every test file in one
    // document, and a sibling's leftover placeholder would never go away.
    await waitForElementToBeRemoved(() =>
      within(page.view.container).queryByText("Loading project…")
    );
    expect(page.listProjectArchitectureSources).toHaveBeenCalledTimes(1);
    expect(page.view.container.innerHTML).toBe(
      '<output data-testid="location">/projects/CORE/architecture</output>'
    );
  } finally {
    page.restore();
  }
});

// While the project's daemon setting is read, the Issues panel shows its loading state under the
// page's header, and reads no listing: which columns and reads a view has turns on the answer.
test("the Issues panel shows its loading state while the daemon setting is read", async () => {
  const daemon = spyOn(api, "getLegionDaemon").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const page = renderPage("/projects/CORE/issues");
  try {
    await screen.findByRole("heading", { name: "Core" });
    const panel = screen.getByRole("tabpanel", { name: "Issues" });
    expect(await within(panel).findByRole("status", { name: "Loading issues" })).toBeDefined();
    expect(daemon).toHaveBeenCalledWith("CORE");
    expect(within(panel).queryByRole("tablist", { name: "Views" })).toBeNull();
    expect(within(panel).queryByRole("searchbox", { name: "Search issues" })).toBeNull();
    expect(page.listIssues).not.toHaveBeenCalled();
  } finally {
    page.restore();
    daemon.mockRestore();
  }
});

test("renders header, tabs, and the Issues panel; /documents selects Documents", async () => {
  const user = userEvent.setup();
  const page = renderPage("/projects/CORE");

  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByText("CORE", { exact: true })).toBeTruthy();
    expect(screen.getByRole("tab", { name: "Issues" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel", { name: "Issues" })).toBeTruthy();

    await user.click(screen.getByRole("tab", { name: "Documents" }));
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel", { name: "Documents" })).toBeTruthy();
  } finally {
    page.restore();
  }

  const documents = renderPage("/projects/CORE/documents");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveAttribute("aria-selected", "true");
  } finally {
    documents.restore();
  }
});

test("shows a compact blocker link only when asks await the viewer", async () => {
  const waiting = renderPage("/projects/CORE", undefined, "alice", [inboxRow()]);
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByRole("link", { name: "Blocked on you · 1" })).toHaveAttribute("href", "/");
    expect(screen.queryByText(/oldest/)).not.toBeInTheDocument();
  } finally {
    waiting.restore();
  }

  const clear = renderPage("/projects/CORE", undefined, "alice", [
    inboxRow({
      last_reply: { author: { id: "alice", kind: "user" }, created_at: "2026-09-11T01:00:00Z" },

      waiting_on: "agent",
    }),
  ]);
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.queryByRole("link", { name: /Blocked on you/ })).not.toBeInTheDocument();
  } finally {
    clear.restore();
  }
});

test("unknown project shows the not-found view", async () => {
  const page = renderPage("/projects/MISSING", []);

  try {
    expect(await screen.findByRole("heading", { name: "Page not found" })).toBeTruthy();
  } finally {
    page.restore();
  }
});

// The List or Board choice a reader kept before the views is Open's layout until Open keeps one
// of its own, each reader's own.
test("keeps the issue view preference separate for each signed-in user", async () => {
  const aliceStorageKey = "dispatch.project.issue-view:alice";
  const bobStorageKey = "dispatch.project.issue-view:bob";
  window.localStorage.setItem(aliceStorageKey, "board");
  window.localStorage.setItem(bobStorageKey, "list");

  const alice = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(await screen.findByRole("button", { name: "Board" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    alice.restore();
  }

  const bob = renderPage("/projects/CORE", undefined, "bob");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(await screen.findByRole("button", { name: "Table" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    bob.restore();
    window.localStorage.removeItem(aliceStorageKey);
    window.localStorage.removeItem(bobStorageKey);
  }
});

/** The Board's check item `name` - Show Icebox or Lanes - which its bar keeps in More: More is
 *  opened, once the bar draws it, and the item answered. */
async function boardItem(user: UserEvent, name: "Lanes" | "Show Icebox"): Promise<HTMLElement> {
  await user.click(await screen.findByRole("button", { name: "More" }));
  return within(screen.getByRole("menu", { name: "More" })).getByRole("menuitemcheckbox", {
    name,
  });
}

// The header holds the title, the key, the pill and the tabs: the layout switch and the Board's
// toggles are in the Issues tab's control row, the toggles in its More.
test("the header draws no layout switch and no Board toggle", async () => {
  window.localStorage.setItem("dispatch.project.issue-view:alice", "board");
  const page = renderPage("/projects/CORE", undefined, "alice");
  try {
    const header = (await screen.findByRole("heading", { name: "Core" })).closest("header");
    if (header === null) throw new Error("The project title is in no header");
    expect(await boardItem(userEvent.setup(), "Lanes")).toBeDefined();
    expect(within(header).queryByRole("button", { name: /^(List|Table|Board)$/ })).toBeNull();
    expect(within(header).queryByRole("button", { name: /Icebox|lanes|More/i })).toBeNull();
    const row = screen.getByRole("button", { name: "Board" }).closest("[data-control]");
    expect(row?.getAttribute("data-control")).toBe("segmented-control");
    expect(row?.parentElement?.closest("[data-control]")?.getAttribute("data-control")).toBe(
      "control-row"
    );
  } finally {
    page.restore();
    window.localStorage.removeItem("dispatch.project.issue-view:alice");
  }
});

test("the Show Icebox toggle lives in the Board layout only and persists per signed-in user", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  const edgesKey = "dispatch.project.board-edges:alice";
  window.localStorage.setItem(viewKey, "board");

  const first = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    // A check item of the bar's More: its name stays, and its checked state says whether Icebox
    // shows.
    const toggle = await boardItem(user, "Show Icebox");
    expect(toggle).toHaveAttribute("aria-checked", "false");
    expect(toggle).toHaveClass("min-h-11");
    await user.click(toggle);
    expect(
      within(screen.getByRole("menu", { name: "More" })).getByRole("menuitemcheckbox", {
        name: "Show Icebox",
      })
    ).toHaveAttribute("aria-checked", "true");
    expect(window.localStorage.getItem(edgesKey)).toBe("shown");
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("button", { name: "Table" }));
    // The table's bar holds no Board toggle: it draws no More while it holds no action.
    expect(
      within(controlBar("the List", first.view.container)).queryByRole("button", { name: "More" })
    ).toBeNull();
    expect(screen.queryByRole("menuitemcheckbox", { name: /Icebox/ })).not.toBeInTheDocument();
  } finally {
    first.restore();
  }

  window.localStorage.setItem(viewKey, "board");
  const second = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(await boardItem(user, "Show Icebox")).toHaveAttribute("aria-checked", "true");
  } finally {
    second.restore();
  }

  const bob = renderPage("/projects/CORE", undefined, "bob");
  try {
    await screen.findByRole("heading", { name: "Core" });
    await user.click(await screen.findByRole("button", { name: "Board" }));
    expect(await boardItem(user, "Show Icebox")).toHaveAttribute("aria-checked", "false");
  } finally {
    bob.restore();
    window.localStorage.removeItem(viewKey);
    window.localStorage.removeItem(edgesKey);
    window.localStorage.removeItem("dispatch.project.board-edges:bob");
  }
});

test("v switches the table and the Board on the issues tab and keeps the layout as Open's; it is inert on Documents", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  const page = renderPage("/projects/CORE");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(await screen.findByRole("button", { name: "Table" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    await user.keyboard("v");
    expect(await screen.findByRole("button", { name: "Board" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(openLayout()).toBe("board");

    await user.keyboard("v");
    expect(await screen.findByRole("button", { name: "Table" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(openLayout()).toBe("table");
    // The choice kept before the views is read, never written.
    expect(window.localStorage.getItem(viewKey)).toBeNull();
  } finally {
    page.restore();
  }

  const documents = renderPage("/projects/CORE/documents");
  try {
    await screen.findByRole("heading", { name: "Core" });
    await user.keyboard("v");
    expect(screen.queryByRole("button", { name: "Board" })).not.toBeInTheDocument();
    expect(window.localStorage.getItem(OPEN_RECORD)).toBeNull();
  } finally {
    documents.restore();
  }
});

test("keeps an unpersisted List or Board choice while identity is pending", async () => {
  const user = userEvent.setup();
  const pendingKey = "dispatch.project.issue-view:undefined";
  window.localStorage.removeItem(pendingKey);
  const page = renderPage("/projects/CORE", undefined, null);

  try {
    await screen.findByRole("heading", { name: "Core" });
    await user.click(await screen.findByRole("button", { name: "Board" }));
    expect(await screen.findByRole("button", { name: "Board" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(window.localStorage.getItem(pendingKey)).toBeNull();
  } finally {
    page.restore();
    window.localStorage.removeItem(pendingKey);
  }
});

test("the table and the Board's control row share the URL's status, labels and search", async () => {
  const user = userEvent.setup();
  const page = renderPage("/projects/CORE?label=frontend&q=core&status=todo");
  try {
    await screen.findByRole("table", { name: "Project issues table" });
    expect(screen.getByRole("button", { name: "Filter Status: 1 picked" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Filter Labels: 1 picked" })).toBeTruthy();
    expect(screen.getByRole("searchbox", { name: "Search issues" })).toHaveValue("core");
    await user.click(screen.getByRole("button", { name: "Board" }));
    // The Board has no header to show a column's filter, so the Status pick that differs from
    // Open's own is a chip of its control row too. Read in the Board's bar: its Filters panel,
    // open while a narrowing is on, lists the same chips again at its top.
    expect(await screen.findByRole("button", { name: "Filters · 3" })).toBeTruthy();
    const bar = within(controlBar("the Board", page.view.container));
    expect(bar.getByRole("button", { name: "Remove Label: frontend filter" })).toBeTruthy();
    expect(bar.getByRole("button", { name: "Remove Search: core filter" })).toBeTruthy();
    expect(bar.getByRole("button", { name: "Remove Status: Todo filter" })).toBeTruthy();
    expect(screen.getByRole("searchbox", { name: "Search issues" })).toHaveValue("core");
    await user.click(screen.getByRole("button", { name: "Table" }));
    expect(await screen.findByRole("button", { name: "Filter Status: 1 picked" })).toBeTruthy();
    expect(screen.getByTestId("location").textContent).toContain("status=todo");
  } finally {
    page.restore();
    window.localStorage.removeItem("dispatch.project.issue-filters:alice");
  }
});

test("typing v in the control row's search input never switches the layout", async () => {
  const user = userEvent.setup();
  const page = renderPage("/projects/CORE?label=frontend");
  try {
    await screen.findByRole("heading", { name: "Core" });
    const search = await screen.findByRole("searchbox", { name: "Search issues" });
    // The key reaches the field as a typed character, which is what a reader pressing it does.
    await user.click(search);
    await user.keyboard("v");
    expect(screen.getByRole("button", { name: "Table" })).toHaveAttribute("aria-pressed", "true");
    expect(openLayout()).toBeUndefined();
    // Outside an editable target the same key still switches.
    await user.click(document.body);
    await user.keyboard("v");
    expect(await screen.findByRole("button", { name: "Board" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    page.restore();
  }
});

test("the Lanes toggle lives in the Board layout only and persists per signed-in user", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  const lanesKey = "dispatch.project.board-lanes:alice";
  window.localStorage.setItem(viewKey, "board");

  const first = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    const toggle = await boardItem(user, "Lanes");
    expect(toggle).toHaveAttribute("aria-checked", "false");
    expect(toggle).toHaveClass("min-h-11");
    await user.click(toggle);
    expect(
      within(screen.getByRole("menu", { name: "More" })).getByRole("menuitemcheckbox", {
        name: "Lanes",
      })
    ).toHaveAttribute("aria-checked", "true");
    expect(window.localStorage.getItem(lanesKey)).toBe("shown");
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("button", { name: "Table" }));
    expect(
      within(controlBar("the List", first.view.container)).queryByRole("button", { name: "More" })
    ).toBeNull();
    expect(screen.queryByRole("menuitemcheckbox", { name: /lanes/i })).not.toBeInTheDocument();
  } finally {
    first.restore();
  }

  window.localStorage.setItem(viewKey, "board");
  const second = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(await boardItem(user, "Lanes")).toHaveAttribute("aria-checked", "true");
  } finally {
    second.restore();
  }

  const bob = renderPage("/projects/CORE", undefined, "bob");
  try {
    await screen.findByRole("heading", { name: "Core" });
    await user.click(await screen.findByRole("button", { name: "Board" }));
    expect(await boardItem(user, "Lanes")).toHaveAttribute("aria-checked", "false");
  } finally {
    bob.restore();
    window.localStorage.removeItem(viewKey);
    window.localStorage.removeItem(lanesKey);
    window.localStorage.removeItem("dispatch.project.board-lanes:bob");
  }
});

/** An issue in Todo, as a project's issue list answers it. */
function todo(key: string, title: string): IssueSummary {
  return {
    advances: [],
    advances_revision: 0,
    assignee: null,
    blocked_by: [],
    claim: null,
    closed_at: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    created_at: "2026-09-13T00:00:00Z",
    created_by: null,
    due_date: null,
    key,
    labels: [],
    last_seq: 1,
    open_asks: 0,
    parent: null,
    primary_artifact_id: "artifact-1",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    progress: { tasks: null, children: null },
    rank: "a",
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "todo",
    title,
    updated_at: "2026-09-13T00:00:00Z",
  };
}

// Back from one project's board to another's draws the same page for the other project, and a
// move belongs to the board it was made on: its refusal names that project's issue. The other
// project's board is drawn with none of it.
test("a move refused on one project's board leaves no refusal above the board the reader goes back to", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  window.localStorage.setItem(viewKey, "board");
  const page = renderPage(
    ["/projects/OTHER/issues", "/projects/CORE/issues"],
    [
      {
        created_at: "2026-09-10T00:00:00Z",
        key: "CORE",
        name: "Core",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
      },
      {
        created_at: "2026-09-10T00:00:00Z",
        key: "OTHER",
        name: "Other",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
      },
    ]
  );
  page.listIssues.mockImplementation(async (options = {}) =>
    options.project === "OTHER" ? [todo("OTHER-1", "Bravo")] : [todo("CORE-1", "Alpha")]
  );
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(409, { code: "CONFLICT", error: "CORE-1 is blocked by CORE-2" })
  );

  try {
    const alpha = await screen.findByRole("article", { name: "CORE-1 Alpha" });
    act(() => alpha.focus());
    await user.keyboard("{Shift>}L{/Shift}");
    expect(await screen.findByRole("alert")).toHaveTextContent("CORE-1 is blocked by CORE-2");

    await user.click(screen.getByRole("button", { name: "Go back" }));
    await screen.findByRole("article", { name: "OTHER-1 Bravo" });
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    patchIssue.mockRestore();
    page.restore();
    window.localStorage.removeItem(viewKey);
  }
});
