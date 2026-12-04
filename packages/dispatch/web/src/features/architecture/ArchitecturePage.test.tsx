import { beforeAll, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, waitForElementToBeRemoved, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type {
  ArchitectureComponentRead,
  ArchitectureTree,
  ArchitectureTreeIssue,
  ArchitectureTreeSource,
} from "../../api/types";
import { thePageLeftItThere } from "../doc/readers-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { writesOf } from "../writes/write-store";
import { ArchitecturePage } from "./ArchitecturePage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function component(
  overrides: Partial<ArchitectureComponentRead> & { id: string }
): ArchitectureComponentRead {
  return {
    dependencies: [],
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
        dependencies: [{ id: "server", kind: "runtime" }],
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

function LocationProbe() {
  const location = useLocation();
  return <output data-testid="location">{location.search}</output>;
}

function renderPane(tree: ArchitectureTree, search = "") {
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(tree);
  const syncArchitectureSource = spyOn(api, "syncArchitectureSource");
  const patchIssue = answerIssuePatches();
  const getIssue = spyOn(api, "getIssue");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[`/projects/CORE/architecture${search}`]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ArchitecturePage project="CORE" />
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

/** Each key path of a JSON answer with the JSON type at it, one `<path> <type>` string each, as
 *  the shape files of main's answers are made from a captured answer: jq's `[paths as $p | {path:
 *  ($p | map(if type=="number" then "[]" else . end) | join(".")), type: (getpath($p) | type)}] |
 *  unique`, every path, an array index read as `[]`. */
function answerShape(answer: unknown): string[] {
  const shape = new Set<string>();
  const walk = (value: unknown, prefix: readonly string[]) => {
    const children: [string, unknown][] = Array.isArray(value)
      ? value.map((item) => ["[]", item])
      : value !== null && typeof value === "object"
        ? Object.entries(value)
        : [];
    for (const [key, child] of children) {
      const keys = [...prefix, key];
      const type = child === null ? "null" : Array.isArray(child) ? "array" : typeof child;
      shape.add(`${keys.join(".")} ${type}`);
      walk(child, keys);
    }
  };
  walk(JSON.parse(JSON.stringify(answer)), []);
  return [...shape].sort();
}

/** The keys one level under `prefix` (`""`, the top level) of a shape in `answerShape`'s form. */
function keysUnder(shape: readonly string[], prefix: string): string[] {
  const keys = new Set<string>();
  for (const entry of shape) {
    const at = entry.slice(0, entry.lastIndexOf(" "));
    const rest =
      prefix === "" ? at : at.startsWith(`${prefix}.`) ? at.slice(prefix.length + 1) : undefined;
    if (rest !== undefined && !rest.includes(".")) keys.add(rest);
  }
  return [...keys].sort();
}

/** What the dashboard's read of the model at main answered (`GET
 *  /api/v1/projects/{key}/architecture` with `Dispatch-Trees: 1`), in `answerShape`'s form: the
 *  shape file made from Dispatch's own answer at main, which the server's tests of the
 *  depends_on kinds hold its answers to. */
const MAIN_TREE_SHAPE: readonly string[] = (
  JSON.parse(
    readFileSync(
      join(
        import.meta.dir,
        "../../../../../envoy/internal/dispatch/api/testdata/main-answer-shapes/architecture-tree-dashboard.shape.json"
      ),
      "utf8"
    )
  ) as { path: string; type: string }[]
).map((entry) => `${entry.path} ${entry.type}`);

/** The paths the model's read adds to main's: `dependencies` beside each component's
 *  `depends_on`, each edge's target and its kind, null for an edge stored before the kinds. */
const DEPENDENCY_PATHS = [
  "components.[].dependencies array",
  "components.[].dependencies.[] object",
  "components.[].dependencies.[].id string",
  "components.[].dependencies.[].kind null",
  "components.[].dependencies.[].kind string",
];

/** Holds a model a row answers with to main's answer (`MAIN_TREE_SHAPE`): its top-level keys and
 *  each component's keys are main's, with `dependencies` beside a component's where the model
 *  carries the kinds, and each path it holds is one main answered with a type main answered
 *  there, or one of `DEPENDENCY_PATHS`. */
function expectMainsShape(tree: ArchitectureTree, kinds: boolean): void {
  const shape = answerShape(tree);
  const known = new Set([...MAIN_TREE_SHAPE, ...(kinds ? DEPENDENCY_PATHS : [])]);
  expect(shape.filter((entry) => !known.has(entry))).toEqual([]);
  expect(keysUnder(shape, "")).toEqual(keysUnder(MAIN_TREE_SHAPE, ""));
  expect(keysUnder(shape, "components.[]")).toEqual(
    [...keysUnder(MAIN_TREE_SHAPE, "components.[]"), ...(kinds ? ["dependencies"] : [])].sort()
  );
}

/** A model in neutral values for the rows on a component's dependencies, whole as the dashboard
 *  reads it (`Dispatch-Trees: 1`, so each prose comes with its tree): App holds Web, Contracts,
 *  Docs and Server, and Web depends on Contracts at build, on Server at runtime, and on Docs by
 *  an edge Dispatch stored before the kinds, which has none. Each prose is one sentence, and its
 *  tree is the reading Dispatch sends of one: a paragraph of its text, with no `blockId` (main's
 *  answer holds none in a component's prose, which the page's own engine would write). */
function dependencyFixture(): ArchitectureTree {
  const described = (id: string, title: string, overrides: Partial<ArchitectureComponentRead>) =>
    component({
      id,
      prose: `The ${title}.`,
      prose_tree: {
        content: [{ content: [{ text: `The ${title}.`, type: "text" }], type: "paragraph" }],
        type: "doc",
      },
      title,
      ...overrides,
    });
  const part = (id: string, title: string, overrides: Partial<ArchitectureComponentRead> = {}) =>
    described(id, title, { parent: "app", ...overrides });
  return fixture({
    components: [
      described("app", "App", {}),
      part("web", "Web", {
        dependencies: [
          { id: "contracts", kind: "build" },
          { id: "docs", kind: null },
          { id: "server", kind: "runtime" },
        ],
        depends_on: ["contracts", "docs", "server"],
      }),
      part("contracts", "Contracts"),
      part("docs", "Docs"),
      part("server", "Server"),
    ],
  });
}

/** Each component Web's details list under Depends on links to that component's own details. */
function expectDependencyLinks(list: HTMLElement): void {
  for (const [name, id] of [
    ["Contracts", "contracts"],
    ["Docs", "docs"],
    ["Server", "server"],
  ]) {
    expect(within(list).getByRole("link", { name })).toHaveAttribute(
      "href",
      `/projects/CORE/architecture?component=${id}`
    );
  }
}

test("a component's details show each dependency with its kind, build or runtime, each a link to its component", async () => {
  const tree = dependencyFixture();
  expectMainsShape(tree, true);
  const pane = renderPane(tree, "?component=web");
  try {
    const details = await screen.findByTestId("component-details");
    const dependsOn = within(details).getByRole("list", { name: "Web depends on" });
    expect(
      within(dependsOn)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["Contracts build", "Docs", "Server runtime"]);
    expectDependencyLinks(dependsOn);
  } finally {
    pane.restore();
  }
});

// A Dispatch from before the kinds answers `depends_on` alone; the details list it as they did.
test("an answer with no dependencies, from a Dispatch before the kinds, still links each component depended on", async () => {
  const before: ArchitectureTree = JSON.parse(
    JSON.stringify(dependencyFixture(), (key, value) =>
      key === "dependencies" ? undefined : value
    )
  );
  expectMainsShape(before, false);
  const pane = renderPane(before, "?component=web");
  try {
    const details = await screen.findByTestId("component-details");
    const dependsOn = within(details).getByRole("list", { name: "Web depends on" });
    expect(
      within(dependsOn)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["Contracts", "Docs", "Server"]);
    expectDependencyLinks(dependsOn);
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
          external_links: [],
          key: "CORE-3",
          status: "todo",
          subtree_done: 0,
          subtree_total: 1,
          title: "Title of CORE-3",
        },
        {
          active_at: "2026-09-17T00:00:00Z",
          external_links: [],
          key: "CORE-7",
          status: "backlog",
          subtree_done: 0,
          subtree_total: 1,
          title: "Loose end",
        },
        {
          active_at: "2026-09-17T00:00:00Z",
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
    expect(refreshing.hasAttribute("disabled")).toBe(true);
    settle?.();
    await screen.findByRole("button", { name: "Refresh legion/legion" });
  } finally {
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
      sources: [legionSource({ last_sync_at: new Date(Date.now() - 11 * 60_000).toISOString() })],
    })
  );
  try {
    const source = await screen.findByTestId("architecture-source");
    expect(source).toHaveTextContent("checked 11 minutes ago (stale)");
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
