import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  render,
  screen,
  waitFor,
  waitForElementToBeRemoved,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter, useLocation, useNavigate, useNavigationType } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, REQUEST_DEADLINE_MS } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  ArchitectureTree,
  ArchitectureTreeComponent,
  ArchitectureTreeIssue,
  ArchitectureTreeSource,
} from "../../api/types";
import { thePageLeftItThere } from "../doc/readers-place";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { SendStoppedError } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { ArchitecturePage } from "./ArchitecturePage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function component(
  overrides: Partial<ArchitectureTreeComponent> & { id: string }
): ArchitectureTreeComponent {
  return {
    depends_on: [],
    done: 0,
    external: false,
    issues: [],
    own_done: 0,
    own_total: 0,
    parent: null,
    paths: [],
    prose: "",
    source: "legion/legion",
    title: overrides.id,
    total: 0,
    ...overrides,
  };
}

function issue(overrides: Partial<ArchitectureTreeIssue> & { key: string }): ArchitectureTreeIssue {
  return {
    attached: "direct",
    external_links: [],
    parent: null,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    status: "todo",
    title: `Title of ${overrides.key}`,
    updated_at: "2026-09-17T00:00:00Z",
    ...overrides,
  };
}

const webIssues = [
  issue({ key: "CORE-1", status: "done", updated_at: "2026-09-10T00:00:00Z" }),
  issue({ key: "CORE-2", status: "in_progress", updated_at: "2026-09-12T00:00:00Z" }),
  issue({ attached: "inherited", key: "CORE-3", parent: "CORE-2", status: "todo" }),
];

/** The fixture's one source, legion/legion on main, checked two minutes ago. */
function legionSource(overrides: Partial<ArchitectureTreeSource> = {}): ArchitectureTreeSource {
  return {
    branch: "main",
    last_commit: "3be61df5be90",
    last_error: null,
    last_sync_at: new Date(Date.now() - 2 * 60_000).toISOString(),
    repo: "legion/legion",
    ...overrides,
  };
}

function fixture(overrides: Partial<ArchitectureTree> = {}): ArchitectureTree {
  return {
    components: [
      component({
        done: 1,
        id: "legion",
        issues: webIssues.map((row) => ({ ...row, attached: "contained", via: "web" })),
        title: "Legion",
        total: 3,
      }),
      component({
        done: 1,
        id: "dispatch",
        issues: webIssues.map((row) => ({ ...row, attached: "contained", via: "web" })),
        parent: "legion",
        title: "Dispatch",
        total: 3,
      }),
      component({
        depends_on: ["server"],
        done: 1,
        id: "web",
        issues: webIssues,
        own_done: 1,
        own_total: 3,
        parent: "dispatch",
        paths: ["packages/dispatch"],
        prose: "The **SPA**.",
        title: "Dispatch web",
        total: 3,
      }),
      component({ id: "server", parent: "dispatch", title: "Dispatch server" }),
      component({ external: true, id: "github", parent: "legion", title: "GitHub" }),
      component({ done: 2, id: "docs", own_done: 2, own_total: 2, title: "Docs", total: 2 }),
    ],
    not_architectural: [
      {
        inherited_from: null,
        key: "CORE-8",
        reason: "hiring, not code",
        status: "todo",
        title: "Hire",
      },
      {
        inherited_from: "CORE-8",
        key: "CORE-9",
        reason: "hiring, not code",
        status: "todo",
        title: "Interview",
      },
    ],
    retired_links: [],
    sources: [legionSource()],
    totals: {
      components_without_work: 1,
      issues_done: 3,
      issues_total: 8,
      not_architectural: 2,
      retired_links: 0,
      unassigned: 1,
    },
    unassigned: [{ key: "CORE-7", status: "backlog", title: "Loose end" }],
    ...overrides,
  };
}

const ARCHITECTURE = "/projects/CORE/architecture";
/** The entry beneath the page in every row's history: a row tells a move that pushed an entry
 *  from one that replaced the page's own by where the probe's Back lands. */
const SENTINEL = "/sentinel";

/** The address the page stands on and how the router came onto it (`POP` for the first load and
 *  for Back and Forward), with the browser's Back and Forward as two buttons. */
function LocationProbe() {
  const location = useLocation();
  const navigate = useNavigate();
  const navigationType = useNavigationType();
  return (
    <>
      <output data-testid="pathname">{location.pathname}</output>
      <output data-testid="location">{location.search}</output>
      <output data-testid="navigation-type">{navigationType}</output>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
      <button onClick={() => navigate(1)} type="button">
        Forward
      </button>
    </>
  );
}

/** The page on `tree` at `search`; `inMain` draws it in the shell's main content, as the app
 *  shell draws it. It reads through `queryClient`, a plain one unless the case needs the app's
 *  own. */
function renderPane(
  tree: ArchitectureTree,
  search = "",
  {
    inMain = false,
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  }: { inMain?: boolean; queryClient?: QueryClient } = {}
) {
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(tree);
  const syncArchitectureSource = spyOn(api, "syncArchitectureSource");
  const patchIssue = answerIssuePatches();
  const getIssue = spyOn(api, "getIssue");
  const page = <ArchitecturePage project="CORE" />;
  const view = render(
    <MemoryRouter initialEntries={[SENTINEL, `${ARCHITECTURE}${search}`]} initialIndex={1}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          {inMain ? <main>{page}</main> : page}
          <LocationProbe />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    getArchitecture,
    getIssue,
    patchIssue,
    queryClient,
    restore: () => {
      view.unmount();
      getArchitecture.mockRestore();
      getIssue.mockRestore();
      patchIssue.mockRestore();
      syncArchitectureSource.mockRestore();
      window.sessionStorage.clear();
    },
    syncArchitectureSource,
    view,
  };
}

const rowFor = (title: string) => screen.getByRole("article", { name: new RegExp(`^${title},`) });

test("the header reads the source and scope, and root rows carry bars, counts, and the external badge", async () => {
  const pane = renderPane(fixture());
  try {
    const source = await screen.findByTestId("architecture-source");
    expect(source).toHaveTextContent("legion/legion/main");
    expect(source).toHaveTextContent("at 3be61df5");
    expect(source).toHaveTextContent("checked 2 minutes ago");
    expect(screen.getByTestId("architecture-scope").textContent).toBe(
      "3/8 issues done·1 component with no tracked work·1 unassigned·2 not architectural"
    );
    const rows = within(screen.getByRole("list", { name: "Components" })).getAllByRole("article");
    expect(rows.map((row) => row.getAttribute("aria-label"))).toEqual([
      "Legion, 1/3 issues done",
      "Docs, 2/2 issues done",
    ]);
    // Legion is partial: a fill inside the track, sized to done/total.
    const legion = rowFor("Legion");
    expect(legion.querySelector("[data-tone]")?.getAttribute("data-tone")).toBe("partial");
    expect((legion.querySelector('[data-testid="progress-fill"]') as HTMLElement).style.width).toBe(
      "33%"
    );
    // Docs is fully done with no descendants: a solid green bar and no fill element.
    const docs = rowFor("Docs");
    expect(docs.querySelector("[data-tone]")?.getAttribute("data-tone")).toBe("done");
    expect(docs.querySelector('[data-testid="progress-fill"]')).toBeNull();
    // Nothing is hatched while the model is fresh and the last import succeeded.
    expect(legion.classList.contains("border-dashed")).toBe(false);
  } finally {
    pane.restore();
  }
});

test("?view=toString opens the default view, as an unknown view does", async () => {
  for (const search of ["?view=nonsense", "?view=toString"]) {
    const pane = renderPane(fixture(), search);
    try {
      await screen.findByTestId("architecture-scope");
      expect(screen.queryByText("Pointing at retired components"), search).not.toBeInTheDocument();
      expect(screen.getByRole("list", { name: "Components" })).toBeInTheDocument();
    } finally {
      pane.restore();
    }
  }
});

test("a chevron descends into a component's children with a breadcrumb back; external rows have no bar and no-work rows a dashed track", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture());
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(screen.getByRole("link", { name: "Open the components inside Legion" }));
    expect(screen.getByTestId("location").textContent).toBe("?component=legion");
    const rows = within(screen.getByRole("list", { name: "Components" })).getAllByRole("article");
    expect(rows.map((row) => row.getAttribute("aria-label"))).toEqual([
      "Dispatch, 1/3 issues done",
      "GitHub, external",
    ]);
    const github = rowFor("GitHub");
    expect(github.querySelector("[data-tone]")).toBeNull();
    expect(within(github).getByText("external")).toBeTruthy();
    const crumbs = screen.getByRole("navigation", { name: "Component level" });
    expect(crumbs.textContent).toBe("All components/Legion");

    await user.click(screen.getByRole("link", { name: "Open the components inside Dispatch" }));
    expect(crumbs.textContent).toBe("All components/Legion/Dispatch");
    const server = rowFor("Dispatch server");
    expect(server.querySelector("[data-tone]")?.getAttribute("data-tone")).toBe("no-work");
    expect(within(server).getByText("No tracked work")).toBeTruthy();
    expect(server).toHaveAttribute("aria-label", "Dispatch server, no tracked work");

    await user.click(within(crumbs).getByRole("link", { name: "All components" }));
    expect(screen.getByTestId("location").textContent).toBe("");
    expect(rowFor("Legion")).toBeTruthy();
  } finally {
    pane.restore();
  }
});

test("j/k rove the rows, l/h descend and ascend, Enter opens a parent's children or a leaf's details, Escape leaves the row", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture());
  try {
    await screen.findByRole("list", { name: "Components" });
    // The keymap listens on the document, so a key with nothing focused reaches it, and once a
    // row holds focus the key goes to that row.
    await user.keyboard("j");
    expect(rowFor("Legion")).toHaveFocus();
    await user.keyboard("j");
    expect(rowFor("Docs")).toHaveFocus();
    await user.keyboard("j");
    expect(rowFor("Docs")).toHaveFocus();
    await user.keyboard("k");
    expect(rowFor("Legion")).toHaveFocus();

    await user.keyboard("l");
    await waitFor(() => expect(rowFor("Dispatch")).toHaveFocus());
    expect(screen.getByTestId("location").textContent).toBe("?component=legion");
    await user.keyboard("h");
    await waitFor(() => expect(rowFor("Legion")).toHaveFocus());
    expect(screen.getByTestId("location").textContent).toBe("");

    // Enter on a parent row goes into its children like `l`, focus following (not to <body>).
    await user.keyboard("{Enter}");
    await waitFor(() => expect(rowFor("Dispatch")).toHaveFocus());
    expect(screen.getByTestId("location").textContent).toBe("?component=legion");
    await user.keyboard("h");
    await waitFor(() => expect(rowFor("Legion")).toHaveFocus());

    await user.keyboard("j");
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("location").textContent).toBe("?component=docs");
    expect(await screen.findByRole("heading", { level: 2, name: "Docs" })).toBeTruthy();

    await user.click(rowFor("Docs"));
    await user.keyboard("{Escape}");
    expect(document.body).toHaveFocus();
  } finally {
    pane.restore();
  }
});

// An Architecture row is a row of its list. A refetch that takes the row holding the focus away -
// a sync that dropped its component - is a loss the reader did not cause, so with the page in the
// shell's main content, as the shell draws it, the focus goes into no other row: the reader's next
// key acts on no component they did not pick.
test("a row a refetch takes away from under the focus hands it to no other row", async () => {
  const roots = ["Alpha", "Bravo", "Charlie"].map((title) =>
    component({ id: title.toLowerCase(), title })
  );
  const pane = renderPane(fixture({ components: roots }), "", { inMain: true });
  try {
    const list = await screen.findByRole("list", { name: "Components" });
    const title = within(rowFor("Bravo")).getByRole("link", { name: "Bravo" });
    act(() => title.focus());

    pane.getArchitecture.mockResolvedValue(
      fixture({ components: roots.filter((root) => root.id !== "bravo") })
    );
    await act(async () => {
      await pane.queryClient.refetchQueries();
    });
    await waitFor(() => expect(title).not.toBeInTheDocument());
    await afterFrameAndTasks();

    expect(document.activeElement?.closest("[data-component-row]") ?? null).toBeNull();
    expect(within(list).getByRole("article", { name: /^Charlie,/ })).toBeInTheDocument();
  } finally {
    pane.restore();
  }
});

test("the details list open work first by status then activity, fold the done issues, mark attachments, and show code & definition", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?component=web");
  try {
    const details = await screen.findByTestId("component-details");
    expect(within(details).getByRole("heading", { level: 2, name: "Dispatch web" })).toBeTruthy();
    // A leaf's level is its parent: the siblings show above.
    expect(screen.getByRole("navigation", { name: "Component level" }).textContent).toBe(
      "All components/Legion/Dispatch"
    );
    const open = within(details).getByRole("list", { name: "Open work on Dispatch web" });
    expect(
      within(open)
        .getAllByRole("listitem")
        .map((row) => row.getAttribute("data-testid"))
    ).toEqual(["work-CORE-3", "work-CORE-2"]);
    expect(within(screen.getByTestId("work-CORE-3")).getByText("inherited")).toBeTruthy();
    expect(within(screen.getByTestId("work-CORE-2")).getByText("In progress")).toBeTruthy();
    expect(screen.queryByTestId("work-CORE-1")).not.toBeInTheDocument();
    await user.click(within(details).getByRole("button", { name: "Show 1 done" }));
    expect(screen.getByTestId("work-CORE-1")).toBeTruthy();
    expect(within(details).getByRole("link", { name: "CORE-1 · Title of CORE-1" })).toHaveAttribute(
      "href",
      "/issues/CORE-1"
    );

    expect((await within(details).findByText("SPA")).tagName).toBe("STRONG");
    expect(within(details).getByText("packages/dispatch")).toBeTruthy();
    // The repository whose architecture files define the component.
    expect(within(details).getByText("legion/legion")).toBeTruthy();
    expect(within(details).getByRole("link", { name: "Dispatch server" })).toHaveAttribute(
      "href",
      "/projects/CORE/architecture?component=server"
    );

    // Under a parent, the contained marker names the descendant the issue's set names.
    await user.click(screen.getByRole("link", { name: "Legion" }));
    await waitFor(() =>
      expect(screen.getByRole("heading", { level: 2, name: "Legion" })).toBeTruthy()
    );
    expect(within(screen.getByTestId("component-details")).getAllByText("in web")).toHaveLength(2);
  } finally {
    pane.restore();
  }
});

test("a component without prose shows the empty description", async () => {
  const pane = renderPane(fixture(), "?component=server");
  try {
    const details = await screen.findByTestId("component-details");
    expect(within(details).getByText("No description in the model.")).toBeTruthy();
  } finally {
    pane.restore();
  }
});

test("a work row's chevron expands the issue's children in place, dimming those counted elsewhere", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?component=web");
  try {
    pane.getIssue.mockResolvedValue({
      children: [
        {
          active_at: "2026-09-17T00:00:00Z",
          blockers: [],
          external_links: [],
          key: "CORE-3",
          status: "todo",
          subtree_done: 0,
          subtree_total: 1,
          title: "Title of CORE-3",
        },
        {
          active_at: "2026-09-17T00:00:00Z",
          blockers: [],
          external_links: [],
          key: "CORE-7",
          status: "backlog",
          subtree_done: 0,
          subtree_total: 1,
          title: "Loose end",
        },
        {
          active_at: "2026-09-17T00:00:00Z",
          blockers: [],
          external_links: [],
          key: "CORE-9",
          status: "todo",
          subtree_done: 0,
          subtree_total: 1,
          title: "Interview",
        },
      ],
    } as never);
    await screen.findByTestId("work-CORE-2");
    await user.click(screen.getByRole("button", { name: "Expand children of CORE-2" }));
    const children = await screen.findByRole("list", { name: "Children of CORE-2" });
    expect(pane.getIssue).toHaveBeenCalledWith("CORE-2");
    const placements = within(children)
      .getAllByRole("listitem")
      .map((row) => row.getAttribute("data-placement"));
    expect(placements).toEqual(["here", "unassigned", "not-architectural"]);
    // The expansion survives a remount (Back from the issue page restores it).
    expect(window.sessionStorage.getItem("dispatch.architecture.expanded:CORE:web")).toBe(
      JSON.stringify(["CORE-2"])
    );
  } finally {
    pane.restore();
  }
});

test("never synced: the source line says so and an empty model shows the Refresh call to action; Refresh POSTs that source's sync", async () => {
  const user = userEvent.setup();
  const pane = renderPane(
    fixture({
      components: [],
      sources: [legionSource({ last_commit: null, last_sync_at: null })],
      totals: {
        components_without_work: 0,
        issues_done: 0,
        issues_total: 0,
        not_architectural: 0,
        retired_links: 0,
        unassigned: 0,
      },
      unassigned: [],
    })
  );
  try {
    const source = await screen.findByTestId("architecture-source");
    expect(source.textContent).toBe("legion/legion/main·never synced·Refresh");
    expect(screen.getByTestId("architecture-empty").textContent).toBe(
      "No model imported yet — Refresh reads .dispatch/architecture from legion/legion/main."
    );
    let settle: (() => void) | undefined;
    pane.syncArchitectureSource.mockImplementation(() => {
      const { promise, resolve } = Promise.withResolvers<never>();
      settle = () => resolve(undefined as never);
      return promise;
    });
    await user.click(screen.getByRole("button", { name: "Refresh legion/legion" }));
    await waitFor(() =>
      expect(pane.syncArchitectureSource).toHaveBeenCalledWith(
        "CORE",
        "legion/legion",
        keyedAttempt
      )
    );
    const refreshing = await screen.findByRole("button", {
      name: "Refreshing legion/legion…",
    });
    expect(refreshing.textContent).toBe("Refreshing…");
    expect(refreshing).toHaveAttribute("aria-disabled", "true");
    expect(refreshing).not.toHaveAttribute("disabled");
    await act(async () => settle?.());
    await screen.findByRole("button", { name: "Refresh legion/legion" });
  } finally {
    pane.restore();
  }
});

test("Refresh keeps the focus while the refresh runs", async () => {
  const user = userEvent.setup();
  const source = legionSource();
  const pane = renderPane(fixture({ sources: [source] }));
  const answer = Promise.withResolvers<never>();
  pane.syncArchitectureSource.mockReturnValue(answer.promise);
  const name = "Refresh legion/legion";
  try {
    const button = await screen.findByRole("button", { name });
    await pressHeld(user, button, {
      name,
      sent: () => pane.syncArchitectureSource.mock.calls.length,
    });
    expect(button).toHaveTextContent("Refreshing…");
  } finally {
    await act(async () => answer.reject(new ApiError(409, { error: "Refresh refused" })));
    pane.restore();
  }
});

// A Refresh Dispatch refuses is the shell's to say, with every other control's write
// (`PendingWritesIndicator`): the pending-writes queue holds it with Dispatch's reason, the button
// is ready for the next attempt, and nothing beside it repeats the refusal.
test("a refused Refresh goes to the shell's pending writes, and the button is ready again", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture());
  try {
    const source = await screen.findByTestId("architecture-source");
    pane.syncArchitectureSource.mockRejectedValueOnce(
      new ApiError(409, { code: "SOURCE_ACCESS", error: "GitHub is unreachable" })
    );
    await user.click(screen.getByRole("button", { name: "Refresh legion/legion" }));
    await waitFor(() => {
      const [refused] = writesOf(pane.queryClient).rows();
      expect(refused?.status === "refused" ? refused.refusal.message : undefined).toBe(
        "GitHub is unreachable"
      );
    });
    expect(writesOf(pane.queryClient).rows()[0]?.label).toBe(
      "Refresh of CORE's architecture source legion/legion"
    );
    await screen.findByRole("button", { name: "Refresh legion/legion" });
    expect(within(source).queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    pane.restore();
  }
});

// The tree read a landed Refresh starts is part of its landing: it is out while the press is
// still the reader's, and where it fails, the page's error takes the place of the whole tree,
// Refresh with it. The press hands the focus on to that error's Retry, never to the page's body.
test("Refresh whose tree read fails hands the focus to the error's Retry", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "", { inMain: true });
  const answer = Promise.withResolvers<never>();
  const read = Promise.withResolvers<ArchitectureTree>();
  pane.syncArchitectureSource.mockReturnValue(answer.promise);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const refresh = await screen.findByRole("button", { name: "Refresh legion/legion" });
    pane.getArchitecture.mockReturnValue(read.promise);
    act(() => refresh.focus());
    await user.keyboard("{Enter}");
    expect(pane.syncArchitectureSource).toHaveBeenCalledTimes(1);
    await act(async () => answer.resolve(undefined as never));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    await act(async () => read.reject(new ApiError(503, { error: "the read failed" })));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.queryByRole("button", { name: "Retry" }));
    expect(screen.getByText("Could not load the architecture.")).toBeTruthy();
  } finally {
    read.resolve(fixture());
    stopFixup();
    pane.restore();
  }
});

// Dispatch's verdict on a Refresh made nothing, so its press ends with the refusal. The tree is
// still read again, and where that read fails and the page's error takes the place of the tree,
// Refresh with it, the focus stays on the page's body, as after any other writer's update.
test("guard: a Refresh Dispatch refused leaves the focus on the body when the tree read after it fails", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "", { inMain: true });
  const read = Promise.withResolvers<ArchitectureTree>();
  pane.syncArchitectureSource.mockRejectedValue(
    new ApiError(409, { code: "SOURCE_ACCESS", error: "GitHub is unreachable" })
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const refresh = await screen.findByRole("button", { name: "Refresh legion/legion" });
    pane.getArchitecture.mockReturnValue(read.promise);
    act(() => refresh.focus());
    await user.keyboard("{Enter}");
    expect(pane.syncArchitectureSource).toHaveBeenCalledTimes(1);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(pane.getArchitecture).toHaveBeenCalledTimes(2);
    await act(async () => read.reject(new ApiError(503, { error: "the read failed" })));
    await afterFrameAndTasks();
    expect(screen.getByText("Could not load the architecture.")).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
  } finally {
    read.resolve(fixture());
    stopFixup();
    pane.restore();
  }
});

// The tree read a landed Refresh holds its press through is bounded: offline, the app's client
// holds a read of an idle query until the network returns, and Refresh is pressable again at the
// request deadline.
test("Refresh whose tree read the network pauses is pressable again at the request deadline", async () => {
  const online = onlineManager.isOnline();
  jest.useFakeTimers();
  const pane = renderPane(fixture(), "", {
    inMain: true,
    queryClient: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
  });
  const answer = Promise.withResolvers<never>();
  pane.syncArchitectureSource.mockReturnValue(answer.promise);
  try {
    const user = userOnFakeClock();
    await tick(100);
    const refresh = screen.getByRole("button", { name: "Refresh legion/legion" });
    act(() => refresh.focus());
    await user.keyboard("{Enter}");
    expect(pane.syncArchitectureSource).toHaveBeenCalledTimes(1);
    act(() => onlineManager.setOnline(false));
    await act(async () => answer.resolve(undefined as never));
    await tick(1_000);
    expect(pane.queryClient.getQueryState(["architecture", "CORE"])?.fetchStatus).toBe("paused");
    expect(screen.getByRole("button", { name: "Refreshing legion/legion…" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await tick(REQUEST_DEADLINE_MS, 5_000);
    expect(screen.getByRole("button", { name: "Refresh legion/legion" })).not.toHaveAttribute(
      "aria-disabled"
    );
  } finally {
    // The page goes before the network returns, so no read paused offline goes on.
    pane.restore();
    pane.queryClient.clear();
    onlineManager.setOnline(online);
    realClock();
  }
});

test("?component= naming a component the model no longer has says so above the roots instead of quietly showing them", async () => {
  const pane = renderPane(fixture(), "?component=legacy-ui");
  try {
    await screen.findByRole("list", { name: "Components" });
    expect(within(screen.getByTestId("architecture-pane")).getByRole("status").textContent).toBe(
      "Component legacy-ui is not in the current model"
    );
    expect(rowFor("Legion")).toBeTruthy();
    expect(screen.queryByTestId("component-details")).not.toBeInTheDocument();
  } finally {
    pane.restore();
  }
});

test("a failed import shows the banner with the last model's commit and hatches every row; a stale source hatches too", async () => {
  const failed = renderPane(
    fixture({
      sources: [
        legionSource({
          last_error: "duplicate component id api",
          last_sync_at: new Date(Date.now() - 60_000).toISOString(),
        }),
      ],
    })
  );
  try {
    const banner = await screen.findByRole("alert");
    expect(banner.textContent).toBe(
      "Last import failed: duplicate component id api · showing the model from 3be61df5"
    );
    expect(rowFor("Legion")).toHaveClass("border-dashed");
  } finally {
    failed.restore();
  }

  const stale = renderPane(
    fixture({
      sources: [legionSource({ last_sync_at: new Date(Date.now() - 71 * 60_000).toISOString() })],
    })
  );
  try {
    const source = await screen.findByTestId("architecture-source");
    expect(source).toHaveTextContent("checked 1 hour ago (stale)");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(rowFor("Legion")).toHaveClass("border-dashed");
  } finally {
    stale.restore();
  }
});

/** CORE with two sources: legion/legion (Legion and Docs, the fixture's) and acme/infra, which
 *  supplies the Infra root. */
function twoSources(infra: Partial<ArchitectureTreeSource>): ArchitectureTree {
  const base = fixture();
  return fixture({
    components: [
      ...(base.components ?? []),
      component({ id: "infra", source: "acme/infra", title: "Infra" }),
      component({ id: "cluster", parent: "infra", source: "acme/infra", title: "Cluster" }),
    ],
    sources: [
      legionSource(),
      {
        branch: "prod",
        last_commit: "9f1e2d3c4b5a",
        last_error: null,
        last_sync_at: new Date(Date.now() - 60_000).toISOString(),
        repo: "acme/infra",
        ...infra,
      },
    ],
  });
}

test("the header has one line per source, each with its own commit, check time and Refresh, and every source's roots sit at the top level", async () => {
  const user = userEvent.setup();
  const pane = renderPane(twoSources({}));
  try {
    await screen.findByRole("list", { name: "Components" });
    const lines = screen.getAllByTestId("architecture-source");
    expect(lines.map((line) => line.textContent)).toEqual([
      "legion/legion/main·at 3be61df5·checked 2 minutes ago·Refresh",
      "acme/infra/prod·at 9f1e2d3c·checked 1 minute ago·Refresh",
    ]);
    const rows = within(screen.getByRole("list", { name: "Components" })).getAllByRole("article");
    expect(rows.map((row) => row.getAttribute("aria-label"))).toEqual([
      "Legion, 1/3 issues done",
      "Docs, 2/2 issues done",
      "Infra, no tracked work",
    ]);

    pane.syncArchitectureSource.mockImplementation(() => Promise.withResolvers<never>().promise);
    await user.click(screen.getByRole("button", { name: "Refresh acme/infra" }));
    await waitFor(() =>
      expect(pane.syncArchitectureSource).toHaveBeenCalledWith("CORE", "acme/infra", keyedAttempt)
    );
    expect(pane.syncArchitectureSource).toHaveBeenCalledTimes(1);
    // Only the source being refreshed says so.
    expect(
      within(lines[1] as HTMLElement).getByRole("button", { name: "Refreshing acme/infra…" })
    ).toBeTruthy();
    expect(within(lines[0] as HTMLElement).getByRole("button").textContent).toBe("Refresh");
  } finally {
    pane.restore();
  }
});

test("a failed source hatches only its own rows and names its error and commit on its line; the healthy source's rows stay plain", async () => {
  const pane = renderPane(
    twoSources({ last_error: 'component id "docs" is already a component of CORE' })
  );
  try {
    await screen.findByRole("list", { name: "Components" });
    const [legion, infra] = screen.getAllByTestId("architecture-source") as HTMLElement[];
    expect(within(legion as HTMLElement).queryByRole("alert")).not.toBeInTheDocument();
    expect(within(infra as HTMLElement).getByRole("alert").textContent).toBe(
      'Last import failed: component id "docs" is already a component of CORE · showing the model from 9f1e2d3c'
    );
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(rowFor("Infra")).toHaveClass("border-dashed");
    expect(rowFor("Legion").classList.contains("border-dashed")).toBe(false);
    expect(rowFor("Docs").classList.contains("border-dashed")).toBe(false);
  } finally {
    pane.restore();
  }
});

test("a source that never synced beside one with a model: the model shows, no empty state, and that source's line says never synced", async () => {
  const pane = renderPane(twoSources({ last_commit: null, last_sync_at: null }));
  try {
    await screen.findByRole("list", { name: "Components" });
    expect(screen.queryByTestId("architecture-empty")).not.toBeInTheDocument();
    expect(rowFor("Legion")).toBeTruthy();
    const lines = screen.getAllByTestId("architecture-source");
    expect(lines[1]?.textContent).toBe("acme/infra/prod·never synced·Refresh");
    expect(rowFor("Legion").classList.contains("border-dashed")).toBe(false);
  } finally {
    pane.restore();
  }
});

test("Unassigned: the picker PATCHes an explicit set, the row leaves the list at once and shows Saving until the refetch; a failure brings it back with the error", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture());
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(screen.getByRole("button", { name: "1 unassigned" }));
    expect(screen.getByTestId("location").textContent).toBe("?view=unassigned");
    const list = screen.getByTestId("unassigned-list");
    expect(within(list).getByRole("link", { name: "CORE-7 · Loose end" })).toBeTruthy();

    // The failure path first: the server refuses, the row stays and says why.
    pane.patchIssue.mockRejectedValueOnce(
      new ApiError(400, { code: "COMPONENTS_INPUT", error: "CORE has no component ghost" })
    );
    await user.click(screen.getByRole("button", { name: "Attach CORE-7 to components" }));
    await user.click(screen.getByRole("option", { name: "web · Dispatch web" }));
    // The picker's option keeps the search focused (its mousedown is prevented), so Escape goes
    // to the combobox.
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(pane.patchIssue).toHaveBeenCalledWith(
        "CORE-7",
        { components: { ids: ["web"], mode: "explicit" } },
        keyedAttempt
      )
    );
    expect(await within(list).findByRole("alert")).toHaveProperty(
      "textContent",
      "CORE has no component ghost"
    );
    expect(within(list).getByRole("link", { name: "CORE-7 · Loose end" })).toBeTruthy();
    // The optimistic move rolled back: the scope line still counts it.
    expect(screen.getByTestId("architecture-scope")).toHaveTextContent("1 unassigned");

    // The success path: the tree cache moves the issue at once; the row stays, saving, until
    // the refetch (which returns the moved tree) settles.
    const { promise, resolve } = Promise.withResolvers<never>();
    pane.patchIssue.mockImplementationOnce(() => promise);
    await user.click(screen.getByRole("button", { name: "Attach CORE-7 to components" }));
    await user.click(screen.getByRole("option", { name: "web · Dispatch web" }));
    await user.keyboard("{Escape}");
    expect(await within(list).findByRole("status")).toHaveProperty("textContent", "Saving…");
    expect(screen.getByTestId("architecture-scope")).toHaveTextContent("0 unassigned");
    expect(within(list).getByRole("link", { name: "CORE-7 · Loose end" })).toBeTruthy();
    const moved = fixture({
      totals: { ...fixture().totals, unassigned: 0 },
      unassigned: [],
    });
    pane.getArchitecture.mockResolvedValue(moved);
    resolve({} as never);
    // Not `waitFor(() => expect(query()).toBeNull())`: that retries an assertion whose failure
    // prints the element, where this waits for the node to go and says so in one line.
    await waitForElementToBeRemoved(() =>
      within(list).queryByRole("link", { name: "CORE-7 · Loose end" })
    );
    expect(
      within(list).getByText(
        "Every issue is attached to a component or declared not architectural."
      )
    ).toBeTruthy();
  } finally {
    pane.restore();
  }
});

test("a row whose write is in flight keeps its place in the list, and focus lands on the row at that index once the write settles", async () => {
  const user = userEvent.setup();
  const pane = renderPane(
    fixture({
      totals: { ...fixture().totals, unassigned: 2 },
      unassigned: [
        { key: "CORE-7", status: "backlog", title: "Loose end" },
        { key: "CORE-10", status: "backlog", title: "Other loose end" },
      ],
    }),
    "?view=unassigned"
  );
  try {
    const list = await screen.findByTestId("unassigned-list");
    const keys = () =>
      within(list)
        .getAllByRole("listitem")
        .map((item) => item.getAttribute("data-testid"));
    expect(keys()).toEqual(["attachment-CORE-7", "attachment-CORE-10"]);

    const { promise, resolve } = Promise.withResolvers<never>();
    pane.patchIssue.mockImplementationOnce(() => promise);
    await user.click(screen.getByRole("button", { name: "Attach CORE-7 to components" }));
    await user.click(screen.getByRole("option", { name: "web · Dispatch web" }));
    // The picker's option keeps the search focused (its mousedown is prevented), so Escape goes
    // to the combobox.
    await user.keyboard("{Escape}");
    expect(await within(list).findByRole("status")).toHaveProperty("textContent", "Saving…");
    // The optimistic move took CORE-7 out of the tree's list; it still renders first here.
    expect(keys()).toEqual(["attachment-CORE-7", "attachment-CORE-10"]);

    pane.getArchitecture.mockResolvedValue(
      fixture({
        totals: { ...fixture().totals, unassigned: 1 },
        unassigned: [{ key: "CORE-10", status: "backlog", title: "Other loose end" }],
      })
    );
    resolve({} as never);
    await waitForElementToBeRemoved(() =>
      within(list).queryByRole("link", { name: "CORE-7 · Loose end" })
    );
    // The picker's trigger is gone, so focus moves to the row now first: CORE-10's link.
    await waitFor(() =>
      expect(within(list).getByRole("link", { name: "CORE-10 · Other loose end" })).toHaveFocus()
    );
  } finally {
    pane.restore();
  }
});

/** The four presses of the side lists' writes: what each is called, the view and the tree's list
 *  its row stands in, the row's issue, and the control pressed. */
const ATTACHMENT_PRESSES = [
  ["Attach to…", "unassigned", "unassigned", "CORE-7", "Attach CORE-7 to components"],
  ["Save reason", "unassigned", "unassigned", "CORE-7", "Save reason"],
  ["Reconsider", "none", "not_architectural", "CORE-8", "Reconsider"],
  ["Re-attach to…", "retired", "retired_links", "CORE-2", "Re-attach CORE-2 to components"],
] as const;

/** Presses `controlName` on the row of `key` from the keyboard, with a neighbour row after it in
 *  every list, and ends the write as `ending` says: it lands, or it ends stopped, with no verdict
 *  of Dispatch's. Either way the tree read after it lists the neighbour alone, which takes the row
 *  away, and the focus goes to the neighbour's link, now at the row's place. */
async function attachmentWriteHandsOn(
  [label, view, list, key, controlName]: (typeof ATTACHMENT_PRESSES)[number],
  ending: "lands" | "may have been made"
) {
  const user = userEvent.setup();
  const neighbor = { key: "CORE-10", status: "backlog", title: "Other issue" } as const;
  const initial = fixture({
    not_architectural: [
      ...(fixture().not_architectural ?? []),
      {
        ...neighbor,
        inherited_from: null,
        reason: "not code",
      },
    ],
    retired_links: [
      { ids: ["legacy-ui"], key: "CORE-2", status: "in_progress", title: "Two" },
      { ...neighbor, ids: ["old-docs"] },
    ],
    unassigned: [...(fixture().unassigned ?? []), neighbor],
  });
  const pane = renderPane(initial, `?view=${view}`, { inMain: true });
  const answer = Promise.withResolvers<never>();
  pane.patchIssue.mockImplementationOnce(() => answer.promise);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const row = within(await screen.findByTestId(`attachment-${key}`));
    if (label === "Save reason") {
      await user.click(row.getByRole("button", { name: "Not architectural…" }));
      await user.type(
        row.getByRole("textbox", { name: `Why ${key} is not architectural` }),
        "Not code"
      );
    }
    const pressed = row.getByRole("button", { name: controlName });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    if (label === "Attach to…" || label === "Re-attach to…") {
      const search = await screen.findByRole("combobox", { name: "Search components" });
      await user.type(search, "dispatch server");
      await user.keyboard("{ArrowDown}{Enter}{Escape}");
    }
    await waitFor(() => expect(pane.patchIssue).toHaveBeenCalledTimes(1));
    expect(document.activeElement === pressed, `Focus was ${document.activeElement?.tagName}`).toBe(
      true
    );
    expect(pressed).toHaveAttribute("aria-disabled", "true");

    const moved = {
      ...initial,
      [list]: initial[list]?.filter((candidate) => candidate.key === neighbor.key),
    };
    if (ending === "lands") {
      pane.getArchitecture.mockResolvedValue(moved);
      await act(async () => answer.resolve({} as never));
    } else {
      // The tree read comes a frame and a task after the stopped write's end.
      const read = Promise.withResolvers<ArchitectureTree>();
      pane.getArchitecture.mockReturnValue(read.promise);
      await act(async () => answer.reject(new SendStoppedError()));
      await afterFrameAndTasks();
      await act(async () => read.resolve(moved));
    }
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    expect(document.activeElement).toBe(
      screen.getByRole("link", { name: "CORE-10 · Other issue" })
    );
  } finally {
    stopFixup();
    pane.restore();
  }
}

for (const press of ATTACHMENT_PRESSES) {
  test(`${press[0]} hands the focus on at its press`, () => attachmentWriteHandsOn(press, "lands"));

  // A write that may have been made is the reader's as one that landed is: the tree read again
  // after it, which comes later than the write's end and takes its row away while that write is
  // still the row's, lands the focus on the row now at its place.
  test(`${press[0]} that may have been made hands the focus on once the tree read again takes its row`, () =>
    attachmentWriteHandsOn(press, "may have been made"));
}

// The write holds the focus on its trigger, and the reader then moves it to another row's
// Attach, which a live update took away: the tree read again without that row. The focus on
// the body as the write settles is that update's doing, so the write lands it nowhere.
test("a write that settles after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const pane = renderPane(
    fixture({
      totals: { ...fixture().totals, unassigned: 3 },
      unassigned: [
        { key: "CORE-7", status: "backlog", title: "Loose end" },
        { key: "CORE-10", status: "backlog", title: "Other loose end" },
        { key: "CORE-11", status: "backlog", title: "Last loose end" },
      ],
    }),
    "?view=unassigned"
  );
  try {
    const list = await screen.findByTestId("unassigned-list");
    const { promise, resolve } = Promise.withResolvers<never>();
    pane.patchIssue.mockImplementationOnce(() => promise);
    const pressed = screen.getByRole("button", { name: "Attach CORE-7 to components" });
    await user.click(pressed);
    await user.click(screen.getByRole("option", { name: "web · Dispatch web" }));
    await user.keyboard("{Escape}");
    expect(await within(list).findByRole("status")).toHaveProperty("textContent", "Saving…");
    expect(pressed).toHaveFocus();

    // While the write is out the reader moves to CORE-10's Attach, and another session attaches
    // CORE-10: the tree read again lists CORE-11 alone, and the control goes with its row.
    const moved = within(list).getByRole("button", { name: "Attach CORE-10 to components" });
    act(() => moved.focus());
    expect(moved).toHaveFocus();
    const later = fixture({
      totals: { ...fixture().totals, unassigned: 1 },
      unassigned: [{ key: "CORE-11", status: "backlog", title: "Last loose end" }],
    });
    pane.getArchitecture.mockResolvedValue(later);
    await act(async () => {
      await pane.queryClient.refetchQueries({ queryKey: ["architecture", "CORE"] });
    });
    expect(within(list).queryByRole("link", { name: "CORE-10 · Other loose end" })).toBeNull();
    expect(document.activeElement).toBe(document.body);

    resolve({} as never);
    await waitForElementToBeRemoved(() =>
      within(list).queryByRole("link", { name: "CORE-7 · Loose end" })
    );
    // CORE-11 is the row now at CORE-7's index, where the write's own loss would have landed.
    expect(within(list).getByRole("link", { name: "CORE-11 · Last loose end" })).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
  } finally {
    pane.restore();
  }
});

/**
 * A side list's natural height and the range its local wrapper gives the window or an ancestor.
 * happy-dom has no layout: these reads clamp exactly when the completed row makes the range too
 * short, including the first read after its DOM removal. The values model two remaining rows at
 * 278 px, one at 184 px, and a phone window whose old 574 px offset would otherwise clamp to 480.
 */
async function attachmentRangePage({
  ancestor = false,
  offset,
  width = 390,
  writes = 1,
}: {
  ancestor?: boolean;
  offset?: number;
  width?: number;
  writes?: 1 | 2;
} = {}) {
  const user = userEvent.setup();
  const unassigned: NonNullable<ArchitectureTree["unassigned"]> = [
    { key: "CORE-7", status: "backlog", title: "Loose end" },
    { key: "CORE-10", status: "backlog", title: "Other loose end" },
    { key: "CORE-11", status: "backlog", title: "Last loose end" },
    ...(writes === 2 ? [{ key: "CORE-12", status: "backlog", title: "Still loose" }] : []),
  ];
  const tree = fixture({
    totals: { ...fixture().totals, unassigned: unassigned.length },
    unassigned,
  });
  const pane = renderPane(tree, "?view=unassigned", { inMain: ancestor });
  const list = await screen.findByTestId("unassigned-list");
  const box = list.parentElement;
  if (box === null) throw new Error("the side list has no local range box");
  const sizes = installResizeObserver();
  const root = document.documentElement;
  const scroll = ancestor ? screen.getByRole("main") : root;
  const properties = ["clientHeight", "scrollHeight", "scrollTop"] as const;
  const restored = [root, ...(ancestor ? [scroll] : [])].map((element) => ({
    element,
    properties: properties.map(
      (name) => [name, Object.getOwnPropertyDescriptor(element, name)] as const
    ),
  }));
  let viewport = 664;
  let y = 0;
  let innerY = 0;
  let growth = 0;
  let outside = 960;
  const natural = () => 90 + 94 * list.querySelectorAll("[data-attachment-key]").length + growth;
  const height = () => Math.max(natural(), Number.parseFloat(box.style.minHeight) || 0);
  const layout = () => {
    y = Math.min(y, Math.max(0, (ancestor ? 2000 : outside + height()) - viewport));
    innerY = Math.min(innerY, Math.max(0, 300 + height() - 500));
    return y;
  };
  Object.defineProperties(root, {
    clientHeight: { configurable: true, get: () => viewport },
    scrollHeight: { configurable: true, get: () => (ancestor ? 2000 : outside + height()) },
    scrollTop: {
      configurable: true,
      get: layout,
      set: (value: number) => {
        y = value;
        layout();
      },
    },
  });
  if (ancestor) {
    scroll.style.overflowY = "auto";
    Object.defineProperties(scroll, {
      clientHeight: { configurable: true, get: () => 500 },
      scrollHeight: { configurable: true, get: () => 300 + height() },
      scrollTop: {
        configurable: true,
        get: () => {
          layout();
          return innerY;
        },
        set: (value: number) => {
          innerY = value;
          layout();
        },
      },
    });
  }
  const drawn = spyOn(list, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 800 - layout(), 390, natural())
  );
  const held = spyOn(box, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 800 - layout(), width, height())
  );
  const pending = ["CORE-7", ...(writes === 2 ? ["CORE-11"] : [])].map((key) => ({
    key,
    ...Promise.withResolvers<never>(),
  }));
  let closed = false;
  const close = () => {
    if (closed) return;
    closed = true;
    pane.restore();
    drawn.mockRestore();
    held.mockRestore();
    sizes.restore();
    for (const saved of restored) {
      for (const [name, descriptor] of saved.properties) {
        if (descriptor === undefined) Reflect.deleteProperty(saved.element, name);
        else Object.defineProperty(saved.element, name, descriptor);
      }
    }
  };
  try {
    for (const answer of pending) {
      pane.patchIssue.mockImplementationOnce(() => answer.promise);
      await user.click(screen.getByRole("button", { name: `Attach ${answer.key} to components` }));
      await user.click(screen.getByRole("option", { name: "web · Dispatch web" }));
      await user.keyboard("{Escape}");
    }
    const moved = within(list).getByRole("button", { name: "Attach CORE-10 to components" });
    act(() => moved.focus());
    const left = unassigned.filter((row) => row.key === (writes === 2 ? "CORE-12" : "CORE-11"));
    const later = fixture({ totals: { ...tree.totals, unassigned: 1 }, unassigned: left });
    pane.getArchitecture.mockResolvedValue(later);
    await act(async () => {
      await pane.queryClient.refetchQueries({ queryKey: ["architecture", "CORE"] });
    });
    expect(document.activeElement).toBe(document.body);
    root.scrollTop = offset ?? (writes === 2 ? 668 : 574);
    if (ancestor) scroll.scrollTop = 78;
    return {
      box,
      close,
      list,
      offset: () => ({ ancestor: ancestor ? scroll.scrollTop : 0, window: root.scrollTop }),
      resize: (next: number) => {
        viewport = next;
        act(() => window.dispatchEvent(new Event("resize")));
      },
      grow: (next: number, elsewhere = false) => {
        if (elsewhere) outside += next;
        else growth = next;
        sizes.resize(elsewhere ? root : list);
      },
      move: (next: number, inAncestor = false) => {
        const target = inAncestor ? scroll : root;
        target.scrollTop = next;
        act(() => target.dispatchEvent(new Event("scroll", { bubbles: false })));
      },
      navigate: () => user.click(screen.getByRole("button", { name: "2 not architectural" })),
      settle: async (index = 0) => {
        const answer = pending[index];
        if (answer === undefined) throw new Error("no held write at that index");
        answer.resolve({} as never);
        await waitForElementToBeRemoved(() =>
          within(list).queryByTestId(`attachment-${answer.key}`)
        );
        await afterFrameAndTasks();
      },
      sizes,
      unmount: () => pane.view.unmount(),
    };
  } catch (error) {
    close();
    throw error;
  }
}

test.each(["scroll", "growth", "page growth", "resize"] as const)(
  "an unsolicited completed row keeps local range until %s makes its removal safe",
  async (release) => {
    const page = await attachmentRangePage();
    try {
      await page.settle();
      expect(page.offset()).toEqual({ ancestor: 0, window: 574 });
      expect(document.activeElement).toBe(document.body);
      expect(within(page.list).queryByRole("status")).toBeNull();
      if (release === "scroll") {
        page.move(500);
        await afterFrameAndTasks();
        expect(page.offset().window).toBe(500);
        page.move(400);
        page.move(574);
        await afterFrameAndTasks();
        expect(page.offset().window).toBe(574);
        page.move(400);
      } else if (release === "growth" || release === "page growth") {
        page.grow(94, release === "page growth");
      } else {
        page.resize(630);
        await afterFrameAndTasks();
        expect(page.offset().window).toBe(574);
        page.resize(500);
      }
      await afterFrameAndTasks();
      expect(page.box.getBoundingClientRect()).toEqual(page.list.getBoundingClientRect());
      expect(page.offset().window).toBe(release === "scroll" ? 400 : 574);
      expect(page.sizes.live()).toBe(0);
    } finally {
      page.close();
    }
  }
);

test("a completed row keeps an ancestor's range even when the window needs no room", async () => {
  const page = await attachmentRangePage({ ancestor: true });
  try {
    await page.settle();
    expect(page.offset()).toEqual({ ancestor: 78, window: 574 });
    page.move(0, true);
    await afterFrameAndTasks();
    expect(page.box.getBoundingClientRect()).toEqual(page.list.getBoundingClientRect());
    expect(page.offset()).toEqual({ ancestor: 0, window: 574 });
    expect(page.sizes.live()).toBe(0);
  } finally {
    page.close();
  }
});

test.each(["navigation", "unmount"] as const)(
  "%s releases a side list's retained range and its observers",
  async (release) => {
    const page = await attachmentRangePage();
    try {
      await page.settle();
      expect(page.offset()).toEqual({ ancestor: 0, window: 574 });
      if (release === "navigation") await page.navigate();
      else page.unmount();
      await afterFrameAndTasks();
      expect(page.box.getBoundingClientRect()).toEqual(page.list.getBoundingClientRect());
      expect(page.sizes.live()).toBe(0);
    } finally {
      page.close();
    }
  }
);

test("two completed writes share measured local room without accumulating floors", async () => {
  const page = await attachmentRangePage({ writes: 2 });
  try {
    const before = page.list.getBoundingClientRect();
    await page.settle();
    expect(page.offset().window).toBe(668);
    expect(page.box.getBoundingClientRect()).toEqual(before);
    await page.settle(1);
    expect(page.offset().window).toBe(668);
    expect(page.box.getBoundingClientRect()).toEqual(before);
    expect(within(page.list).getAllByRole("listitem")).toHaveLength(1);
    page.move(400);
    await afterFrameAndTasks();
    expect(page.box.getBoundingClientRect()).toEqual(page.list.getBoundingClientRect());
    expect(page.offset().window).toBe(400);
    expect(page.sizes.live()).toBe(0);
  } finally {
    page.close();
  }
});

test("an unmeasurable local box retains no speculative document floor", async () => {
  const page = await attachmentRangePage({ width: 0 });
  try {
    await page.settle();
    expect(page.box.getBoundingClientRect().height).toBe(page.list.getBoundingClientRect().height);
    expect(page.offset().window).toBe(480);
    expect(page.sizes.live()).toBe(0);
  } finally {
    page.close();
  }
});

test("a completed row whose natural range covers the offset keeps no unnecessary floor", async () => {
  const page = await attachmentRangePage({ offset: 400 });
  try {
    await page.settle();
    expect(page.box.getBoundingClientRect()).toEqual(page.list.getBoundingClientRect());
    expect(page.offset().window).toBe(400);
    expect(page.sizes.live()).toBe(0);
  } finally {
    page.close();
  }
});

test("Not architectural lists each reason, names the ancestor of an inherited row, and Reconsider PATCHes inherit on an issue's own row", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?view=none");
  try {
    const list = await screen.findByTestId("not-architectural-list");
    // Each reason draws through the one renderer, whose engine loads on the first body of the
    // page, so the words may arrive a commit after the list.
    expect(await within(list).findAllByText("hiring, not code")).toHaveLength(2);
    const inherited = within(list).getByTestId("attachment-CORE-9");
    expect(within(inherited).getByRole("link", { name: "CORE-8" })).toHaveAttribute(
      "href",
      "/issues/CORE-8"
    );
    expect(within(inherited).queryByRole("button", { name: "Reconsider" })).not.toBeInTheDocument();
    pane.patchIssue.mockResolvedValue({} as never);
    await user.click(
      within(within(list).getByTestId("attachment-CORE-8")).getByRole("button", {
        name: "Reconsider",
      })
    );
    await waitFor(() =>
      expect(pane.patchIssue).toHaveBeenCalledWith(
        "CORE-8",
        { components: { mode: "inherit" } },
        keyedAttempt
      )
    );
  } finally {
    pane.restore();
  }
});

// A row's reason is a stored text its writer typed in a box with the reference picker, and the
// architecture read sends the reading the server made of it (`reason_tree`): the row draws that
// tree rather than a parse of the markdown. The tree reads differently from the markdown beside
// it, so a row drawn from a parse would read `hiring, not code` alone.
test("a Not architectural row's reason is drawn from the tree the architecture read sends", async () => {
  const pane = renderPane(
    fixture({
      not_architectural: [
        {
          inherited_from: null,
          key: "CORE-8",
          reason: "hiring, **not** code",
          reason_tree: displayTree("hiring, **not** code, for now"),
          status: "todo",
          title: "Hire",
        },
      ],
    }),
    "?view=none"
  );
  try {
    const row = within(await screen.findByTestId("not-architectural-list")).getByTestId(
      "attachment-CORE-8"
    );
    await waitFor(() => expect(row).toHaveTextContent("hiring, not code, for now"));
    expect(within(row).getByText("not").tagName).toBe("STRONG");
  } finally {
    pane.restore();
  }
});

test("the Not architectural… form on an Unassigned row PATCHes none with the reason", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?view=unassigned");
  try {
    const list = await screen.findByTestId("unassigned-list");
    pane.patchIssue.mockResolvedValue({} as never);
    await user.click(within(list).getByRole("button", { name: "Not architectural…" }));
    const reason = within(list).getByLabelText("Why CORE-7 is not architectural");
    await user.click(reason);
    await user.paste("  a hiring task  ");
    await user.click(within(list).getByRole("button", { name: "Save reason" }));
    await waitFor(() =>
      expect(pane.patchIssue).toHaveBeenCalledWith(
        "CORE-7",
        { components: { mode: "none", reason: "a hiring task" } },
        keyedAttempt
      )
    );
  } finally {
    pane.restore();
  }
});

test("Retired: the re-attach picker starts from the issue's surviving live components, so the save adds the pick and keeps them", async () => {
  const user = userEvent.setup();
  const pane = renderPane(
    fixture({
      retired_links: [{ ids: ["legacy-ui"], key: "CORE-2", status: "in_progress", title: "Two" }],
      totals: { ...fixture().totals, retired_links: 1 },
    }),
    "?view=retired"
  );
  try {
    const list = await screen.findByTestId("retired-list");
    expect(within(list).getByText("retired: legacy-ui")).toBeTruthy();
    pane.patchIssue.mockResolvedValue({} as never);
    await user.click(within(list).getByRole("button", { name: "Re-attach CORE-2 to components" }));
    // CORE-2 is `direct` on web (and only `contained` on web's ancestors): web is pre-selected.
    expect(screen.getByRole("option", { name: "web · Dispatch web" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(screen.getByRole("option", { name: "legion · Legion" })).toHaveAttribute(
      "aria-selected",
      "false"
    );
    await user.click(screen.getByRole("option", { name: "server · Dispatch server" }));
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(pane.patchIssue).toHaveBeenCalledWith(
        "CORE-2",
        { components: { ids: ["web", "server"], mode: "explicit" } },
        keyedAttempt
      )
    );
  } finally {
    pane.restore();
  }
});

// The scope line's retired toggle: off, it says so and no list of retired links is drawn; a press
// turns it on and draws the issues that point at retired components under the components, and a
// second press turns it off again.
test("the retired toggle turns the list of issues pointing at retired components on, and a second press turns it off", async () => {
  const user = userEvent.setup();
  const pane = renderPane(
    fixture({
      retired_links: [{ ids: ["legacy-ui"], key: "CORE-2", status: "in_progress", title: "Two" }],
      totals: { ...fixture().totals, retired_links: 1 },
    })
  );
  try {
    await screen.findByRole("list", { name: "Components" });
    const toggle = screen.getByRole("button", { name: "1 issue points at retired components" });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    expect(screen.queryByTestId("retired-list")).not.toBeInTheDocument();

    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByTestId("location").textContent).toBe("?view=retired");
    const list = screen.getByTestId("retired-list");
    expect(within(list).getByText("Pointing at retired components")).toBeTruthy();
    expect(within(list).getByText("retired: legacy-ui")).toBeTruthy();

    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    expect(screen.getByTestId("location").textContent).toBe("");
    expect(screen.queryByTestId("retired-list")).not.toBeInTheDocument();
  } finally {
    pane.restore();
  }
});

test("the no-tracked-work link filters the tree to those components, wherever they sit", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture());
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(screen.getByRole("button", { name: "1 component with no tracked work" }));
    const rows = within(screen.getByRole("list", { name: "Components" })).getAllByRole("article");
    expect(rows.map((row) => row.getAttribute("aria-label"))).toEqual([
      "Dispatch server, no tracked work",
    ]);
    expect(within(rows[0] as HTMLElement).getByText("Legion / Dispatch")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Clear filter" }));
    expect(rowFor("Legion")).toBeTruthy();
  } finally {
    pane.restore();
  }
});

/** Where the opened component's details stand on the page, how tall they are, and how tall the
 *  window is: happy-dom lays nothing out and scrolls nothing, so the rectangle the placement
 *  measures and the page's own scroll are stated here (`features/doc/readers-place.ts`). The
 *  page's placing port is `documentElement.clientHeight` - the window less a horizontal
 *  scrollbar, and there is none here - which happy-dom lays out as 0 and the row states with
 *  the window's height. */
const DETAILS_TOP = 900;
const DETAILS_HEIGHT = 200;
const WINDOW_HEIGHT = 800;

test("the opened component's details being brought into view is the page's own move", async () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const innerHeight = window.innerHeight;
  const scrollBy = window.scrollBy;
  let scrolled = 0;
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => scrolled });
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    value: WINDOW_HEIGHT,
    writable: true,
  });
  const pagePort = Object.getOwnPropertyDescriptor(document.documentElement, "clientHeight");
  Object.defineProperty(document.documentElement, "clientHeight", {
    configurable: true,
    get: () => WINDOW_HEIGHT,
  });
  window.scrollBy = ((_x: number, y: number) => {
    scrolled += y;
  }) as typeof window.scrollBy;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const details = this.getAttribute("data-testid") === "component-details";
    const top = details ? DETAILS_TOP - scrolled : 0;
    const height = details ? DETAILS_HEIGHT : 0;
    return { bottom: top + height, height, top } as DOMRect;
  });
  const pane = renderPane(fixture(), "?component=web");

  try {
    await screen.findByTestId("component-details");

    // The details of the component the address names open below the fold, and the page brings
    // them into view. That is the page moving what it draws, written through the one call that
    // records it (`placeInView`, `features/doc/readers-place.ts`), which measures what the
    // browser's own `scrollIntoView({ block: "nearest" })` would do - the panel is shorter than
    // the window, so its bottom edge comes to the bottom of the window and no further - so a
    // landing correction watching the page goes on watching (`refocus-when-settled.ts`).
    await waitFor(() => expect(window.scrollY).toBe(DETAILS_TOP + DETAILS_HEIGHT - WINDOW_HEIGHT));
    expect(thePageLeftItThere(null)).toBe(true);

    // The reader scrolls the page themselves, and the correction stops.
    scrolled = 80;
    expect(thePageLeftItThere(null)).toBe(false);
  } finally {
    pane.restore();
    rect.mockRestore();
    window.scrollBy = scrollBy;
    window.innerHeight = innerHeight;
    if (pagePort === undefined) {
      Reflect.deleteProperty(document.documentElement, "clientHeight");
    } else {
      Object.defineProperty(document.documentElement, "clientHeight", pagePort);
    }
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

// The pane's address, `?component=` and `?view=`, and what it leaves in the history. A move to
// another component is navigation and pushes one entry, so Back goes up to the level the reader
// came from; a change of the view alone is a filter and replaces the page's own entry, so Back
// leaves the page (the rule at the head of `lib/page-address.ts`). Each row starts on the page
// over the `SENTINEL` entry.

/** Where the probe says the page stands. */
function standing(): { navigation: string | null; pathname: string | null; search: string | null } {
  return {
    navigation: screen.getByTestId("navigation-type").textContent,
    pathname: screen.getByTestId("pathname").textContent,
    search: screen.getByTestId("location").textContent,
  };
}

/** The page at `search`, come onto by `navigation`. */
const onPage = (search: string, navigation: string) => ({
  navigation,
  pathname: ARCHITECTURE,
  search,
});

/** Back from the page's own entry, where only a replaced entry lands. */
const AT_SENTINEL = { navigation: "POP", pathname: SENTINEL, search: "" };

async function back(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("button", { name: "Back" }));
}

const rowLabels = () =>
  within(screen.getByRole("list", { name: "Components" }))
    .getAllByRole("article")
    .map((row) => row.getAttribute("aria-label"));

/** The page at `search` on the fixture with `CORE-4`, a child of `CORE-2`, counted under
 *  `server` alone, and with the issue read answering `CORE-4` as the one child of `CORE-2`: the
 *  expanded children of `CORE-2` in the details of `web` draw it `elsewhere · server`. */
function renderServerChild(search: string) {
  const pane = renderPane(
    fixture({
      components: (fixture().components ?? []).map((one) =>
        one.id === "server"
          ? { ...one, issues: [issue({ key: "CORE-4", parent: "CORE-2" })], own_total: 1, total: 1 }
          : one
      ),
    }),
    search
  );
  pane.getIssue.mockResolvedValue({
    children: [
      {
        active_at: "2026-09-17T00:00:00Z",
        blockers: [],
        external_links: [],
        key: "CORE-4",
        status: "todo",
        subtree_done: 0,
        subtree_total: 1,
        title: "Title of CORE-4",
      },
    ],
  } as never);
  return pane;
}

/** Expands the children of `CORE-2` on `renderServerChild`'s details of `web`, and finds the
 *  link of the child counted under `server`. */
async function elsewhereLink(user: UserEvent): Promise<HTMLElement> {
  await screen.findByTestId("work-CORE-2");
  await user.click(screen.getByRole("button", { name: "Expand children of CORE-2" }));
  return screen.findByRole("link", { name: "elsewhere · server" });
}

/** Clicks `link` with the Control key held, and says whether the browser would follow it: the
 *  click reaches the document with its default untouched. The default is stopped there, so no
 *  click leaves the test's page. */
async function controlClickFollows(user: UserEvent, link: HTMLElement): Promise<boolean> {
  const followed: boolean[] = [];
  const record = (event: Event) => {
    followed.push(!event.defaultPrevented);
    event.preventDefault();
  };
  document.addEventListener("click", record);
  try {
    await user.keyboard("{Control>}");
    await user.click(link);
    await user.keyboard("{/Control}");
  } finally {
    document.removeEventListener("click", record);
  }
  return followed.length === 1 && followed[0] === true;
}

test("?component=legion&view=retired opens on the level of legion with the retired list", async () => {
  const pane = renderPane(fixture(), "?component=legion&view=retired");
  try {
    await screen.findByTestId("retired-list");
    expect(screen.getByRole("navigation", { name: "Component level" }).textContent).toBe(
      "All components/Legion"
    );
    expect(rowLabels()).toEqual(["Dispatch, 1/3 issues done", "GitHub, external"]);
    expect(screen.queryByTestId("component-details")).not.toBeInTheDocument();
    expect(standing()).toEqual(onPage("?component=legion&view=retired", "POP"));
  } finally {
    pane.restore();
  }
});

test.each([
  ["none", "not-architectural-list", "hiring, not code"],
  ["retired", "retired-list", "Pointing at retired components"],
  ["unassigned", "unassigned-list", "Unassigned"],
])(
  "?view=%s opens on that side list and leaves the address as it came",
  async (view, list, words) => {
    const pane = renderPane(fixture(), `?view=${view}`);
    try {
      // The Not architectural rows draw their reasons through the Markdown engine, so the row
      // waits for the words of each list rather than for the list alone.
      expect(await within(await screen.findByTestId(list)).findAllByText(words)).not.toHaveLength(
        0
      );
      expect(standing()).toEqual(onPage(`?view=${view}`, "POP"));
    } finally {
      pane.restore();
    }
  }
);

test("?view=no-work opens on the no-tracked-work filter and leaves the address as it came", async () => {
  const pane = renderPane(fixture(), "?view=no-work");
  try {
    await screen.findByRole("list", { name: "Components" });
    expect(rowLabels()).toEqual(["Dispatch server, no tracked work"]);
    expect(screen.getByRole("navigation", { name: "Component level" }).textContent).toBe(
      "Components with no tracked workClear filter"
    );
    expect(standing()).toEqual(onPage("?view=no-work", "POP"));
  } finally {
    pane.restore();
  }
});

test("?view=bogus opens on the default view and leaves the address as it came", async () => {
  const pane = renderPane(fixture(), "?view=bogus");
  try {
    await screen.findByRole("list", { name: "Components" });
    expect(rowLabels()).toEqual(["Legion, 1/3 issues done", "Docs, 2/2 issues done"]);
    expect(screen.getByRole("navigation", { name: "Component level" }).textContent).toBe(
      "All components"
    );
    for (const list of ["not-architectural-list", "retired-list", "unassigned-list"]) {
      expect(screen.queryByTestId(list), list).not.toBeInTheDocument();
    }
    expect(standing()).toEqual(onPage("?view=bogus", "POP"));
  } finally {
    pane.restore();
  }
});

test("a click on the chevron of legion pushes one entry naming the component alone, and Back returns to the address before", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?x=1&x=2");
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(screen.getByRole("link", { name: "Open the components inside Legion" }));
    expect(standing()).toEqual(onPage("?component=legion", "PUSH"));
    await back(user);
    expect(standing()).toEqual(onPage("?x=1&x=2", "POP"));
  } finally {
    pane.restore();
  }
});

test("l on the row of legion pushes one entry that keeps the other parameters, and Back returns to the address before", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?x=1&x=2");
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(rowFor("Legion"));
    await user.keyboard("l");
    await waitFor(() => expect(rowFor("Dispatch")).toHaveFocus());
    expect(standing()).toEqual(onPage("?x=1&x=2&component=legion", "PUSH"));
    await back(user);
    expect(standing()).toEqual(onPage("?x=1&x=2", "POP"));
  } finally {
    pane.restore();
  }
});

test("h pushes one entry up a level that keeps the other parameters and drops the view, and Back returns to the address before", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?x=1&x=2&component=legion&view=unassigned");
  try {
    await screen.findByTestId("unassigned-list");
    await user.keyboard("h");
    await waitFor(() => expect(rowFor("Legion")).toHaveFocus());
    expect(standing()).toEqual(onPage("?x=1&x=2", "PUSH"));
    await back(user);
    expect(standing()).toEqual(onPage("?x=1&x=2&component=legion&view=unassigned", "POP"));
  } finally {
    pane.restore();
  }
});

test("a click on the crumb All components pushes one entry with no query, and Back returns to the component", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?component=legion");
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(
      within(screen.getByRole("navigation", { name: "Component level" })).getByRole("link", {
        name: "All components",
      })
    );
    expect(standing()).toEqual(onPage("", "PUSH"));
    await back(user);
    expect(standing()).toEqual(onPage("?component=legion", "POP"));
  } finally {
    pane.restore();
  }
});

test("turning Unassigned on replaces the entry, so Back leaves the page", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?component=legion");
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(screen.getByRole("button", { name: "1 unassigned" }));
    expect(standing()).toEqual(onPage("?component=legion&view=unassigned", "REPLACE"));
    await back(user);
    expect(standing()).toEqual(AT_SENTINEL);
  } finally {
    pane.restore();
  }
});

test("turning Unassigned off replaces the entry, so Back leaves the page", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?component=legion&view=unassigned");
  try {
    await screen.findByTestId("unassigned-list");
    await user.click(screen.getByRole("button", { name: "1 unassigned" }));
    expect(standing()).toEqual(onPage("?component=legion", "REPLACE"));
    await back(user);
    expect(standing()).toEqual(AT_SENTINEL);
  } finally {
    pane.restore();
  }
});

test("Clear filter replaces the entry, so Back leaves the page", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?view=no-work");
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(screen.getByRole("button", { name: "Clear filter" }));
    expect(standing()).toEqual(onPage("", "REPLACE"));
    await back(user);
    expect(standing()).toEqual(AT_SENTINEL);
  } finally {
    pane.restore();
  }
});

test("Forward after the chevron's Back returns to the component", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?x=1&x=2");
  try {
    await screen.findByRole("list", { name: "Components" });
    await user.click(screen.getByRole("link", { name: "Open the components inside Legion" }));
    await back(user);
    expect(standing()).toEqual(onPage("?x=1&x=2", "POP"));
    await user.click(screen.getByRole("button", { name: "Forward" }));
    expect(standing()).toEqual(onPage("?component=legion", "POP"));
  } finally {
    pane.restore();
  }
});

test("the crumbs and a row's title link to the address of their component alone", async () => {
  const pane = renderPane(fixture(), "?component=dispatch");
  try {
    const rows = await screen.findByRole("list", { name: "Components" });
    const crumbs = screen.getByRole("navigation", { name: "Component level" });
    expect(within(crumbs).getByRole("link", { name: "All components" })).toHaveAttribute(
      "href",
      ARCHITECTURE
    );
    expect(within(crumbs).getByRole("link", { name: "Legion" })).toHaveAttribute(
      "href",
      `${ARCHITECTURE}?component=legion`
    );
    expect(within(rows).getByRole("link", { name: "Dispatch web" })).toHaveAttribute(
      "href",
      `${ARCHITECTURE}?component=web`
    );
  } finally {
    pane.restore();
  }
});

test("a chevron links to the address of its component alone", async () => {
  const pane = renderPane(fixture());
  try {
    await screen.findByRole("list", { name: "Components" });
    expect(screen.getByRole("link", { name: "Open the components inside Legion" })).toHaveAttribute(
      "href",
      `${ARCHITECTURE}?component=legion`
    );
  } finally {
    pane.restore();
  }
});

test("a dependency in the details links to the address of its component alone", async () => {
  const pane = renderPane(fixture(), "?component=web&x=1");
  try {
    const details = await screen.findByTestId("component-details");
    expect(within(details).getByRole("link", { name: "Dispatch server" })).toHaveAttribute(
      "href",
      `${ARCHITECTURE}?component=server`
    );
  } finally {
    pane.restore();
  }
});

test("a child counted elsewhere links to the address of its component alone", async () => {
  const user = userEvent.setup();
  const pane = renderServerChild("?component=web");
  try {
    expect(await elsewhereLink(user)).toHaveAttribute("href", `${ARCHITECTURE}?component=server`);
  } finally {
    pane.restore();
  }
});

test.each<
  [
    string,
    string,
    (search: string) => { restore: () => void },
    (user: UserEvent) => Promise<HTMLElement>,
    string,
  ]
>([
  [
    "the chevron of legion",
    "?x=1&x=2",
    (search) => renderPane(fixture(), search),
    async () => {
      await screen.findByRole("list", { name: "Components" });
      return screen.getByRole("link", { name: "Open the components inside Legion" });
    },
    `${ARCHITECTURE}?component=legion`,
  ],
  [
    "the dependency link Dispatch server",
    "?component=web",
    (search) => renderPane(fixture(), search),
    async () =>
      within(await screen.findByTestId("component-details")).getByRole("link", {
        name: "Dispatch server",
      }),
    `${ARCHITECTURE}?component=server`,
  ],
  [
    "the link elsewhere · server",
    "?component=web",
    renderServerChild,
    elsewhereLink,
    `${ARCHITECTURE}?component=server`,
  ],
])(
  "a click with Control held on %s is left to the browser, and the address stays as it was",
  async (_kind, search, open, find, href) => {
    const user = userEvent.setup();
    const pane = open(search);
    try {
      const link = await find(user);
      expect(await controlClickFollows(user, link)).toBe(true);
      expect(standing()).toEqual(onPage(search, "POP"));
      expect(link).toHaveAttribute("href", href);
    } finally {
      pane.restore();
    }
  }
);

test("a click on a dependency pushes one entry naming that component alone, and Back returns to the address before", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?component=web&x=1");
  try {
    const details = await screen.findByTestId("component-details");
    await user.click(within(details).getByRole("link", { name: "Dispatch server" }));
    expect(standing()).toEqual(onPage("?component=server", "PUSH"));
    await back(user);
    expect(standing()).toEqual(onPage("?component=web&x=1", "POP"));
  } finally {
    pane.restore();
  }
});

test("a click on a child counted elsewhere pushes one entry naming that component, and Back returns to the address before", async () => {
  const user = userEvent.setup();
  const pane = renderServerChild("?component=web");
  try {
    await user.click(await elsewhereLink(user));
    expect(standing()).toEqual(onPage("?component=server", "PUSH"));
    await back(user);
    expect(standing()).toEqual(onPage("?component=web", "POP"));
    // The details of `web` open again with the children of CORE-2 expanded.
    expect(await screen.findByRole("link", { name: "elsewhere · server" })).toBeTruthy();
  } finally {
    pane.restore();
  }
});

test("a click on the title of the selected leaf while a view is on changes only the view, and replaces the entry", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?component=web&view=unassigned");
  try {
    await screen.findByTestId("unassigned-list");
    await user.click(
      within(screen.getByRole("list", { name: "Components" })).getByRole("link", {
        name: "Dispatch web",
      })
    );
    expect(standing()).toEqual(onPage("?component=web", "REPLACE"));
    await back(user);
    expect(standing()).toEqual(AT_SENTINEL);
  } finally {
    pane.restore();
  }
});

test("l on the row of the component the address names changes only the view, and replaces the entry", async () => {
  const user = userEvent.setup();
  const base = fixture();
  const pane = renderPane(
    fixture({
      components: [
        ...(base.components ?? []),
        component({ id: "ops", title: "Ops" }),
        component({ id: "ops-db", parent: "ops", title: "Ops database" }),
      ],
    }),
    "?component=ops&view=no-work"
  );
  try {
    await screen.findByRole("list", { name: "Components" });
    expect(rowLabels()).toEqual([
      "Dispatch server, no tracked work",
      "Ops, no tracked work",
      "Ops database, no tracked work",
    ]);
    await user.click(rowFor("Ops"));
    await user.keyboard("l");
    await waitFor(() => expect(rowFor("Ops database")).toHaveFocus());
    expect(standing()).toEqual(onPage("?component=ops", "REPLACE"));
    await back(user);
    expect(standing()).toEqual(AT_SENTINEL);
  } finally {
    pane.restore();
  }
});
