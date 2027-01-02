import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { ArchitectureSource } from "@legion/contracts";
import type {
  ArchitectureComponentRead,
  ArchitectureTree,
  ArchitectureTreeIssue,
  ArchitectureTreeSource,
} from "@legion/contracts/dispatch-api-v2";
import { Chip } from "@legion/design/ui";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  render,
  screen,
  waitFor,
  waitForElementToBeRemoved,
  within,
} from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { Link, MemoryRouter, useLocation, useNavigate, useNavigationType } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { pressArms } from "../../__tests__/armed-press";
import { displayTree } from "../../__tests__/display-trees";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { issueSummary } from "../../__tests__/issue-picks";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, REQUEST_DEADLINE_MS } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { thePageLeftItThere } from "../../lib/readers-place";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { ProjectPage } from "../project/ProjectPage";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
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

const ARCHITECTURE = "/projects/CORE/architecture";
const SENTINEL = "/sentinel";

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
    </>
  );
}

function renderPane(
  tree: ArchitectureTree,
  search = "",
  {
    inMain = false,
    page = <ArchitecturePage project="CORE" />,
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  }: { inMain?: boolean; page?: ReactNode; queryClient?: QueryClient } = {}
) {
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(tree);
  const syncArchitectureSource = spyOn(api, "syncArchitectureSource");
  const patchIssue = answerIssuePatches();
  const getIssue = spyOn(api, "getIssue");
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

// If this test fails because it is brittle, delete it.
test("the header reads the source and scope, and root rows carry bars, counts, and the external badge", async () => {
  const pane = renderPane(fixture());
  try {
    const source = await screen.findByTestId("architecture-source");
    expect(source).toHaveTextContent("legion/legion/main");
    expect(source).toHaveTextContent("at 3be61df5");
    expect(source).toHaveTextContent("checked 2 minutes ago");
    expect(
      [...screen.getByTestId("architecture-scope").children].map((part) => part.textContent)
    ).toEqual([
      "3/8 issues done",
      "·",
      "1 component with no tracked work",
      "1 unassigned",
      "2 not architectural",
    ]);
    const rows = within(screen.getByRole("list", { name: "Components" })).getAllByRole("article");
    expect(rows.map((row) => row.getAttribute("aria-label"))).toEqual([
      "Legion, 1/3 issues done",
      "Docs, 2/2 issues done",
    ]);
    const legion = rowFor("Legion");
    expect(legion.querySelector("[data-tone]")?.getAttribute("data-tone")).toBe("partial");
    expect((legion.querySelector('[data-testid="progress-fill"]') as HTMLElement).style.width).toBe(
      "33%"
    );
    const docs = rowFor("Docs");
    expect(docs.querySelector("[data-tone]")?.getAttribute("data-tone")).toBe("done");
    expect(docs.querySelector('[data-testid="progress-fill"]')).toBeNull();
    expect(legion.classList.contains("border-dashed")).toBe(false);
  } finally {
    pane.restore();
  }
});

test("the scope line's counts are the package's chips that wrap, with no dot between them, and a press marks one chosen", async () => {
  const user = userEvent.setup();
  const probe = render(<Chip label="Probe" selected={false} size="page" smallOnPhone wrap />);
  const resting = probe.getByRole("button").className;
  probe.unmount();
  const pane = renderPane(fixture());
  try {
    const scope = await screen.findByTestId("architecture-scope");
    const counts = within(scope).getAllByRole("button");
    expect(counts.map((count) => [count.textContent, count.className])).toEqual([
      ["1 component with no tracked work", resting],
      ["1 unassigned", resting],
      ["2 not architectural", resting],
    ]);
    expect([...scope.children].filter((part) => part.textContent === "·")).toHaveLength(1);
    await user.click(within(scope).getByRole("button", { name: "1 unassigned" }));
    expect(counts.map((count) => count.getAttribute("aria-pressed"))).toEqual([
      "false",
      "true",
      "false",
    ]);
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
    const showDone = within(details).getByRole("button", { name: "Show 1 done" });
    expect(showDone).toHaveAttribute("aria-expanded", "false");
    expect(showDone).toHaveAttribute("data-design-dense", "");
    expect(showDone.firstElementChild?.tagName.toLowerCase()).toBe("svg");
    await user.click(showDone);
    const hideDone = within(details).getByRole("button", { name: "Hide 1 done" });
    expect(hideDone).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByTestId("work-CORE-1")).toBeTruthy();
    expect(within(details).getByRole("link", { name: "CORE-1 · Title of CORE-1" })).toHaveAttribute(
      "href",
      "/issues/CORE-1"
    );

    expect((await within(details).findByText("SPA")).tagName).toBe("STRONG");
    expect(within(details).getByText("packages/dispatch")).toBeTruthy();
    expect(within(details).getByText("legion/legion")).toBeTruthy();
    expect(within(details).getByRole("link", { name: "Dispatch server" })).toHaveAttribute(
      "href",
      "/projects/CORE/architecture?component=server"
    );

    await user.click(screen.getByRole("link", { name: "Legion" }));
    await waitFor(() =>
      expect(screen.getByRole("heading", { level: 2, name: "Legion" })).toBeTruthy()
    );
    expect(within(screen.getByTestId("component-details")).getAllByText("in web")).toHaveLength(2);
  } finally {
    pane.restore();
  }
});

test("a component note replaces a standalone issue query and keeps an inline query literal", async () => {
  const standalone = "dispatch://issues?label=triage";
  const sentence = "See dispatch://issues?label=example in the examples.";
  const prose = `The **SPA**.\n\n${standalone}\n\n${sentence}`;
  answerRequests(
    http.get("/api/v1/me/state", () => Response.json({})),
    http.get("/api/v2/issues", ({ request }) => {
      const params = new URL(request.url).searchParams;
      const items =
        params.get("label") === "triage" ? [{ ...issueSummary, labels: ["triage"] }] : [];
      return Response.json({
        items,
        limit: Number(params.get("limit")),
        offset: Number(params.get("offset")),
        total: items.length,
      });
    })
  );
  const tree = fixture({
    components: [component({ id: "web", prose, prose_tree: displayTree(prose) })],
  });
  const height = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "list1-scroll" ? 600 : (height?.get?.call(this) ?? 0);
    },
  });
  const pane = renderPane(tree, "?component=web");
  try {
    const details = await screen.findByTestId("component-details");
    const body = within(details);
    const table = await body.findByRole("table");
    const link = await within(table).findByRole("link", {
      name: `${issueSummary.key} ${issueSummary.title}`,
    });
    expect(link).toBeVisible();
    expect(link.closest("[data-issue-row]")).toHaveAttribute("data-issue-row", issueSummary.key);
    expect(details).toHaveTextContent(sentence);
    expect(details).not.toHaveTextContent(standalone);
    expect(body.getAllByRole("table")).toHaveLength(1);
  } finally {
    pane.restore();
    if (height === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    else Object.defineProperty(HTMLElement.prototype, "clientHeight", height);
  }
});

function dependencyFixture(): ArchitectureTree {
  const part = (id: string, title: string, overrides: Partial<ArchitectureComponentRead> = {}) =>
    component({ id, parent: "app", title, ...overrides });
  return fixture({
    components: [
      component({ id: "app", title: "App" }),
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

function expectDependencyLinks(diagram: HTMLElement): void {
  expect(
    within(diagram)
      .getAllByRole("link")
      .map((link) => [link.textContent, link.getAttribute("href")])
  ).toEqual([
    ["Contracts", "/projects/CORE/architecture?component=contracts"],
    ["Docs", "/projects/CORE/architecture?component=docs"],
    ["Server", "/projects/CORE/architecture?component=server"],
  ]);
}

test("a component's details show each dependency with its kind, build or runtime, each a link to its component", async () => {
  const tree = dependencyFixture();
  const pane = renderPane(tree, "?component=web");
  try {
    const details = await screen.findByTestId("component-details");
    const diagram = within(details).getByRole("figure", { name: "Web depends on" });
    expect(within(diagram).getByRole("link", { name: "Contracts" })).toHaveAccessibleDescription(
      "build"
    );
    expect(within(diagram).getByRole("link", { name: "Docs" })).toHaveAccessibleDescription(
      "Kind unspecified"
    );
    expect(within(diagram).getByRole("link", { name: "Server" })).toHaveAccessibleDescription(
      "runtime"
    );
    expect(within(diagram).getByText("build", { exact: true })).toBeVisible();
    expect(within(diagram).getByText("runtime", { exact: true })).toBeVisible();
    expectDependencyLinks(within(diagram).getByRole("list", { name: "Web depends on" }));
  } finally {
    pane.restore();
  }
});

test("an answer with no dependencies, from a Dispatch before the kinds, still links each component depended on", async () => {
  const before: ArchitectureTree = JSON.parse(
    JSON.stringify(dependencyFixture(), (key, value) =>
      key === "dependencies" ? undefined : value
    )
  );
  const pane = renderPane(before, "?component=web");
  try {
    const details = await screen.findByTestId("component-details");
    const diagram = within(details).getByRole("figure", { name: "Web depends on" });
    const dependencies = within(diagram).getByRole("list", { name: "Web depends on" });
    expectDependencyLinks(dependencies);
    for (const link of within(dependencies).getAllByRole("link")) {
      expect(link).toHaveAccessibleDescription("Kind unspecified");
    }
    expect(within(dependencies).getAllByText("Kind unspecified")).toHaveLength(3);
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

// If this test fails because it is brittle, delete it.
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
    const chevron = screen.getByRole("button", { name: "Expand children of CORE-2" });
    expect(chevron.querySelector("[data-icon]")?.getAttribute("data-icon")).toBe("triangle-right");
    await user.click(chevron);
    const children = await screen.findByRole("list", { name: "Children of CORE-2" });
    expect(
      screen
        .getByRole("button", { name: "Collapse children of CORE-2" })
        .querySelector("[data-icon]")
        ?.getAttribute("data-icon")
    ).toBe("triangle-down");
    expect(pane.getIssue).toHaveBeenCalledWith("CORE-2", {
      artifacts: "documents",
      referenced_by_count: "none",
      versions: "latest",
    });
    const placements = within(children)
      .getAllByRole("listitem")
      .map((row) => row.getAttribute("data-placement"));
    expect(placements).toEqual(["here", "unassigned", "not-architectural"]);
    expect(window.sessionStorage.getItem("dispatch.architecture.expanded:CORE:web")).toBe(
      JSON.stringify(["CORE-2"])
    );
  } finally {
    pane.restore();
  }
});

test("an issue's children stay when a later read of them gets no answer, and go when Dispatch refuses it", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?component=web");
  const children = () => screen.queryByRole("list", { name: "Children of CORE-2" });
  const readAgain = (error: Error) => {
    pane.getIssue.mockRejectedValue(error);
    return act(() =>
      pane.queryClient.invalidateQueries({ exact: true, queryKey: issueQuery("CORE-2").queryKey })
    );
  };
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
      ],
    } as never);
    await user.click(await screen.findByRole("button", { name: "Expand children of CORE-2" }));
    await waitFor(() => expect(children()).toHaveTextContent("Title of CORE-3"));
    await readAgain(noAnswer());
    expect(children()).toHaveTextContent("Title of CORE-3");
    expect(screen.queryByText("Could not load the children.")).toBeNull();

    await readAgain(refusal());
    expect(children()).toBeNull();
    expect(screen.getByText("Could not load the children.")).toBeVisible();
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

// If this test fails because it is brittle, delete it.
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

test.each([
  ["accepted", () => Promise.resolve(undefined as never)],
  [
    "refused",
    () =>
      Promise.reject(new ApiError(409, { code: "SOURCE_ACCESS", error: "GitHub is unreachable" })),
  ],
] as const)(
  "a Refresh Dispatch %s keeps the focus, and the page, when the read after it gets no answer",
  async (_answer, sync) => {
    const user = userEvent.setup();
    const pane = renderPane(fixture(), "", { inMain: true });
    pane.syncArchitectureSource.mockImplementation(sync);
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const name = "Refresh legion/legion";
      const refresh = await screen.findByRole("button", { name });
      pane.getArchitecture.mockRejectedValue(noAnswer());
      act(() => refresh.focus());
      await user.keyboard("{Enter}");
      expect(pane.syncArchitectureSource).toHaveBeenCalledTimes(1);
      await screen.findByText("Could not refresh the architecture. Showing what was last loaded.");
      await afterFrameAndTasks();
      expectKept("the architecture", refresh, name);
    } finally {
      stopFixup();
      pane.restore();
    }
  }
);

test("guard: a Refresh Dispatch refused leaves the focus on the body when the tree read after it is refused too", async () => {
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
    await act(async () => read.reject(new ApiError(403, { error: "the read was refused" })));
    await afterFrameAndTasks();
    expect(screen.getByText("Could not load the architecture.")).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
  } finally {
    read.resolve(fixture());
    stopFixup();
    pane.restore();
  }
});

test("Refresh hands the focus to the error's place when Dispatch refuses the tree read after it and an earlier one was paused at its landing", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "", {
    inMain: true,
    queryClient: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
  });
  const read = Promise.withResolvers<ArchitectureTree>();
  pane.syncArchitectureSource.mockResolvedValue(undefined as never);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const refresh = await screen.findByRole("button", { name: "Refresh legion/legion" });
    act(() => refresh.focus());
    await pauseRead(pane.queryClient, ["architecture", "CORE"]);
    pane.getArchitecture.mockResolvedValueOnce(fixture()).mockReturnValue(read.promise);
    await user.keyboard("{Enter}");
    expect(pane.syncArchitectureSource).toHaveBeenCalledTimes(1);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(refresh).toHaveFocus();

    resumeReads();
    await waitFor(() => expect(pane.getArchitecture).toHaveBeenCalledTimes(3));
    await act(async () => read.reject(new ApiError(403, { error: "the read was refused" })));
    await waitFor(() => expect(refresh).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expectReplaced("Could not load the architecture.");
  } finally {
    resumeReads();
    read.resolve(fixture());
    stopFixup();
    pane.restore();
    pane.queryClient.clear();
  }
});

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

// If this test fails because it is brittle, delete it.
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
    expect(
      within(lines[1] as HTMLElement).getByRole("button", { name: "Refreshing acme/infra…" })
    ).toBeTruthy();
    expect(within(lines[0] as HTMLElement).getByRole("button").textContent).toBe("Refresh");
  } finally {
    pane.restore();
  }
});

test("while one source refreshes, the other source's Refresh is held: it takes the focus, and a press of it asks for nothing", async () => {
  const user = userEvent.setup();
  const pane = renderPane(twoSources({}));
  const answer = Promise.withResolvers<never>();
  pane.syncArchitectureSource.mockReturnValue(answer.promise);
  try {
    await user.click(await screen.findByRole("button", { name: "Refresh acme/infra" }));
    await screen.findByRole("button", { name: "Refreshing acme/infra…" });
    const other = screen.getByRole("button", { name: "Refresh legion/legion" });
    expect(heldNotDisabled(other as HTMLButtonElement, "Refresh legion/legion")).toBe(true);
    expect(other).not.toHaveAttribute("aria-busy");
    expect(other).toHaveAccessibleDescription("Another source is refreshing.");
    expect(screen.getByRole("button", { name: "Refreshing acme/infra…" })).toHaveAttribute(
      "aria-busy",
      "true"
    );

    act(() => other.focus());
    await user.keyboard("{Enter}");
    await user.click(other);
    expect(pane.syncArchitectureSource).toHaveBeenCalledTimes(1);
    expect(other).toHaveFocus();
    expect(other).toHaveTextContent("Refresh");
  } finally {
    await act(async () => answer.reject(new ApiError(409, { error: "Refresh refused" })));
    pane.restore();
  }
});

// If this test fails because it is brittle, delete it.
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

    pane.patchIssue.mockRejectedValueOnce(
      new ApiError(400, { code: "COMPONENTS_INPUT", error: "CORE has no component ghost" })
    );
    await user.click(screen.getByRole("button", { name: "Attach CORE-7 to components" }));
    await user.click(screen.getByRole("option", { name: "web · Dispatch web" }));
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
    expect(screen.getByTestId("architecture-scope")).toHaveTextContent("1 unassigned");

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
    await user.keyboard("{Escape}");
    expect(await within(list).findByRole("status")).toHaveProperty("textContent", "Saving…");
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
    await waitFor(() =>
      expect(within(list).getByRole("link", { name: "CORE-10 · Other loose end" })).toHaveFocus()
    );
  } finally {
    pane.restore();
  }
});

const ATTACHMENT_PRESSES = [
  ["Attach to…", "unassigned", "unassigned", "CORE-7", "Attach CORE-7 to components"],
  ["Save reason", "unassigned", "unassigned", "CORE-7", "Save reason"],
  ["Reconsider", "none", "not_architectural", "CORE-8", "Reconsider"],
  ["Re-attach to…", "retired", "retired_links", "CORE-2", "Re-attach CORE-2 to components"],
] as const;

async function attachmentWriteHandsOn(
  [label, view, list, key, controlName]: (typeof ATTACHMENT_PRESSES)[number],
  by: "Enter" | "the mouse",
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
    const armed = await pressArms(() =>
      by === "Enter" ? user.keyboard("{Enter}") : user.click(pressed)
    );
    if (label === "Attach to…" || label === "Re-attach to…") {
      const search = await screen.findByRole("combobox", { name: "Search components" });
      if (by === "Enter") {
        await user.type(search, "dispatch server");
        await user.keyboard("{ArrowDown}{Enter}{Escape}");
      } else {
        await user.click(screen.getByRole("option", { name: "server · Dispatch server" }));
        await user.keyboard("{Escape}");
      }
    } else {
      expect(armed, `the press of ${label} does not arm the hand-off of the focus`).toBe(true);
    }
    await waitFor(() => expect(pane.patchIssue).toHaveBeenCalledTimes(1));
    expect(document.activeElement === pressed, `Focus was ${document.activeElement?.tagName}`).toBe(
      true
    );
    expect(pressed).toHaveAttribute("aria-disabled", "true");
    if (label.endsWith("to…")) {
      expect(pressed).toHaveAccessibleName(`Saving components of ${key}`);
    }

    const moved = {
      ...initial,
      [list]: initial[list]?.filter((candidate) => candidate.key === neighbor.key),
    };
    if (ending === "lands") {
      pane.getArchitecture.mockResolvedValue(moved);
      await act(async () => answer.resolve({} as never));
    } else {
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
  test(`${press[0]}, pressed with Enter, hands the focus on at its press`, () =>
    attachmentWriteHandsOn(press, "Enter", "lands"));

  test(`${press[0]}, pressed with the mouse and perhaps made, hands the focus on once the tree read again takes its row`, () =>
    attachmentWriteHandsOn(press, "the mouse", "may have been made"));
}

test("while a reason is saved, Save reason says so, and it and Not architectural… are held: a press of either sends nothing more and leaves the form open, and a refusal gives Save reason its words back", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?view=unassigned");
  const answer = Promise.withResolvers<never>();
  pane.patchIssue.mockReturnValue(answer.promise);
  try {
    const list = within(await screen.findByTestId("unassigned-list"));
    const disclosure = list.getByRole("button", { name: "Not architectural…" });
    expect(disclosure).toHaveAttribute("aria-expanded", "false");
    await user.click(disclosure);
    expect(disclosure).toHaveAttribute("aria-expanded", "true");
    const reason = list.getByRole("textbox", { name: "Why CORE-7 is not architectural" });
    await user.type(reason, "Not code");
    const save = list.getByRole("button", { name: "Save reason" });
    await pressHeld(user, save, {
      busy: { words: "Saving reason…" },
      name: "Save reason",
      sent: () => pane.patchIssue.mock.calls.length,
    });

    expect(heldNotDisabled(disclosure as HTMLButtonElement, "Not architectural…")).toBe(true);
    act(() => disclosure.focus());
    await user.keyboard("{Enter}");
    await user.click(disclosure);
    expect(disclosure).toHaveFocus();
    expect(disclosure).toHaveAttribute("aria-expanded", "true");
    expect(reason).toBeInTheDocument();
    expect(pane.patchIssue).toHaveBeenCalledTimes(1);

    await act(async () => answer.reject(new ApiError(409, { error: "refused" })));
    await waitFor(() => expect(save).not.toHaveAttribute("aria-disabled"));
    expectWords(save, { words: "Save reason" });
  } finally {
    pane.restore();
  }
});

test("while a pick in Attach to… is saved, Save reason of the same row is held and keeps its words", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?view=unassigned");
  const answer = Promise.withResolvers<never>();
  pane.patchIssue.mockReturnValue(answer.promise);
  try {
    await screen.findByTestId("unassigned-list");
    await openReason(user);
    await pickWebFrom(user, "Attach CORE-7 to components", "{Escape}");
    await waitFor(() => expect(pane.patchIssue).toHaveBeenCalledTimes(1));
    const save = screen.getByRole<HTMLButtonElement>("button", { name: "Save reason" });
    expect(heldNotDisabled(save, "Save reason")).toBe(true);
    expectWords(save, { words: "Save reason" });
  } finally {
    await act(async () => answer.reject(new ApiError(409, { error: "refused" })));
    pane.restore();
  }
});

test("while Reconsider's write is out, Reconsider says so, is held and a second press sends nothing more, and a refusal gives its words back", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?view=none");
  const answer = Promise.withResolvers<never>();
  pane.patchIssue.mockReturnValue(answer.promise);
  try {
    const list = within(await screen.findByTestId("not-architectural-list"));
    const reconsider = list.getByRole("button", { name: "Reconsider" });
    await pressHeld(user, reconsider, {
      busy: { words: "Reconsidering…" },
      name: "Reconsider",
      sent: () => pane.patchIssue.mock.calls.length,
    });

    await act(async () => answer.reject(new ApiError(409, { error: "refused" })));
    await waitFor(() => expect(reconsider).not.toHaveAttribute("aria-disabled"));
    expectWords(reconsider, { words: "Reconsider" });
  } finally {
    pane.restore();
  }
});

const savedBefore = new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });

async function pickWebFrom(user: UserEvent, picker: string, closing: string): Promise<void> {
  act(() => screen.getByRole("button", { name: picker }).focus());
  await user.keyboard("{Enter}");
  await screen.findByRole("combobox", { name: "Search components" });
  await user.keyboard("dispatch web{Enter}");
  await user.keyboard(closing);
}

async function openReason(user: UserEvent): Promise<void> {
  act(() => screen.getByRole("button", { name: "Not architectural…" }).focus());
  await user.keyboard("{Enter}");
  act(() => screen.getByRole("textbox", { name: "Why CORE-7 is not architectural" }).focus());
  await user.keyboard("Not code");
}

const pressButton = async (user: UserEvent, name: string) => {
  act(() => screen.getByRole("button", { name }).focus());
  await user.keyboard("{Enter}");
};

const TREE_PRESSES = {
  Refresh: ["", (user: UserEvent) => pressButton(user, "Refresh legion/legion")],
  "Attach to…, closed with Escape,": [
    "?view=unassigned",
    (user: UserEvent) => pickWebFrom(user, "Attach CORE-7 to components", "{Escape}"),
  ],
  "Attach to…, closed with Tab,": [
    "?view=unassigned",
    (user: UserEvent) => pickWebFrom(user, "Attach CORE-7 to components", "{Tab}"),
  ],
  "Re-attach to…, closed with Escape,": [
    "?view=retired",
    (user: UserEvent) => pickWebFrom(user, "Re-attach CORE-2 to components", "{Escape}"),
  ],
  "Re-attach to…, closed with Tab,": [
    "?view=retired",
    (user: UserEvent) => pickWebFrom(user, "Re-attach CORE-2 to components", "{Tab}"),
  ],
  "Save reason": [
    "?view=unassigned",
    async (user: UserEvent) => {
      await openReason(user);
      await pressButton(user, "Save reason");
    },
  ],
  "Control+Enter in the reason": [
    "?view=unassigned",
    async (user: UserEvent) => {
      await openReason(user);
      await user.keyboard("{Control>}{Enter}{/Control}");
    },
  ],
  Reconsider: ["?view=none", (user: UserEvent) => pressButton(user, "Reconsider")],
} as const;

const ATTACHED_TREE = fixture({
  retired_links: [{ ids: ["legacy-ui"], key: "CORE-2", status: "in_progress", title: "Two" }],
});

test.each([
  ["Refresh", 403, "saved now"],
  ["Refresh", 404, "saved before"],
  ["Attach to…, closed with Escape,", 403, "saved now"],
  ["Attach to…, closed with Escape,", 404, "saved before"],
  ["Attach to…, closed with Tab,", 403, "saved now"],
  ["Re-attach to…, closed with Escape,", 404, "saved now"],
  ["Re-attach to…, closed with Tab,", 403, "saved now"],
  ["Save reason", 404, "saved now"],
  ["Control+Enter in the reason", 403, "saved now"],
  ["Reconsider", 404, "saved now"],
] as const)(
  "%s hands the focus to the error's place when Dispatch answers the tree read after it with %i, its write %s",
  async (name, status, answer) => {
    const user = userEvent.setup();
    const [search, press] = TREE_PRESSES[name];
    const pane = renderPane(ATTACHED_TREE, search, {
      inMain: true,
      queryClient: appQueryClient(),
    });
    const stopFixup = emulateChromiumFocusFixup();
    const read = Promise.withResolvers<ArchitectureTree>();
    const writes = [pane.patchIssue, pane.syncArchitectureSource];
    const written = Promise.withResolvers<never>();
    for (const write of writes) write.mockReturnValue(written.promise);
    try {
      await screen.findByTestId("architecture-scope");
      pane.getArchitecture.mockClear();
      pane.getArchitecture.mockReturnValue(read.promise);
      await press(user);
      await waitFor(() =>
        expect(writes.reduce((sent, { mock }) => sent + mock.calls.length, 0)).toBe(1)
      );
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => {
        if (answer === "saved before") written.reject(savedBefore);
        else written.resolve({} as never);
      });
      await waitFor(() => expect(pane.getArchitecture).toHaveBeenCalled());
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);
      await act(async () => read.reject(new ApiError(status, { error: "not yours" })));
      await screen.findByText("Could not load the architecture.");
      await afterFrameAndTasks();
      expectReplaced("Could not load the architecture.");
    } finally {
      stopFixup();
      pane.restore();
      pane.queryClient.clear();
    }
  }
);

const LEGION_SOURCE: ArchitectureSource = {
  branch: "main",
  components: 6,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: "3be61df5be90",
  last_error: null,
  last_sync_at: "2026-09-17T00:00:00Z",
  project: "CORE",
  repo: "legion/legion",
};

test.each([
  ["Refresh", "the sources alone", "saved now"],
  ["Refresh", "the tree, then the sources", "saved now"],
  ["Attach to…, closed with Escape,", "the sources alone", "saved before"],
  ["Attach to…, closed with Tab,", "the sources alone", "saved before"],
] as const)(
  "on the project's Architecture tab, %s hands the focus to the error's place when Dispatch refuses to read %s after it, its write %s",
  async (name, refused, answer) => {
    const user = userEvent.setup();
    const [search, press] = TREE_PRESSES[name];
    const sources = Promise.withResolvers<ArchitectureSource[]>();
    const reads = [
      spyOn(api, "listProjects").mockResolvedValue([
        {
          created_at: "2026-09-10T00:00:00Z",
          gated_steps: [],
          key: "CORE",
          name: "Core",
          open_asks: 0,
          proven_sessions: false,
        },
      ]),
      spyOn(api, "getProjectAsksWaitingCount").mockResolvedValue({ count: 0 }),
      spyOn(api, "getMyState").mockResolvedValue({}),
    ];
    const listSources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([
      LEGION_SOURCE,
    ]);
    const pane = renderPane(ATTACHED_TREE, search, {
      inMain: true,
      page: <ProjectPage />,
      queryClient: appQueryClient(),
    });
    const stopFixup = emulateChromiumFocusFixup();
    const writes = [pane.patchIssue, pane.syncArchitectureSource];
    const written = Promise.withResolvers<never>();
    for (const write of writes) write.mockReturnValue(written.promise);
    try {
      await screen.findByTestId("architecture-scope");
      listSources.mockClear();
      listSources.mockReturnValue(sources.promise);
      if (refused === "the tree, then the sources") {
        pane.getArchitecture.mockRejectedValue(new ApiError(403, { error: "not yours" }));
      }
      await press(user);
      await waitFor(() =>
        expect(writes.reduce((sent, { mock }) => sent + mock.calls.length, 0)).toBe(1)
      );
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => {
        if (answer === "saved before") written.reject(savedBefore);
        else written.resolve({} as never);
      });
      await waitFor(() => expect(listSources).toHaveBeenCalled());
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);
      await act(async () => sources.reject(new ApiError(403, { error: "not yours" })));
      await screen.findByText("Could not load this project's architecture sources.");
      await afterFrameAndTasks();
      expectReplaced("Could not load this project's architecture sources.");
    } finally {
      stopFixup();
      pane.restore();
      pane.queryClient.clear();
      listSources.mockRestore();
      for (const read of reads) read.mockRestore();
    }
  }
);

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
    expect(within(list).getByRole("link", { name: "CORE-11 · Last loose end" })).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
  } finally {
    pane.restore();
  }
});

test("Not architectural lists each reason, names the ancestor of an inherited row, and Reconsider PATCHes inherit on an issue's own row", async () => {
  const user = userEvent.setup();
  const pane = renderPane(fixture(), "?view=none");
  try {
    const list = await screen.findByTestId("not-architectural-list");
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

const DETAILS_TOP = 900;
const DETAILS_HEIGHT = 200;
const WINDOW_HEIGHT = 800;

// If this test fails because it is brittle, delete it.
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

    await waitFor(() => expect(window.scrollY).toBe(DETAILS_TOP + DETAILS_HEIGHT - WINDOW_HEIGHT));
    expect(thePageLeftItThere(null)).toBe(true);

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

function standing(): { navigation: string | null; pathname: string | null; search: string | null } {
  return {
    navigation: screen.getByTestId("navigation-type").textContent,
    pathname: screen.getByTestId("pathname").textContent,
    search: screen.getByTestId("location").textContent,
  };
}

const onPage = (search: string, navigation: string) => ({
  navigation,
  pathname: ARCHITECTURE,
  search,
});

const AT_SENTINEL = { navigation: "POP", pathname: SENTINEL, search: "" };

async function back(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("button", { name: "Back" }));
}

const rowLabels = () =>
  within(screen.getByRole("list", { name: "Components" }))
    .getAllByRole("article")
    .map((row) => row.getAttribute("aria-label"));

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

async function elsewhereLink(user: UserEvent): Promise<HTMLElement> {
  await screen.findByTestId("work-CORE-2");
  await user.click(screen.getByRole("button", { name: "Expand children of CORE-2" }));
  return screen.findByRole("link", { name: "elsewhere · server" });
}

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

test("Refresh of a repository in one project neither holds nor renames its Refresh in another project", async () => {
  const user = userEvent.setup();
  const keys = ["CORE", "NEXT"];
  const reads = [
    spyOn(api, "listProjects").mockResolvedValue(
      keys.map((key) => ({
        created_at: "2026-09-10T00:00:00Z",
        gated_steps: [],
        key,
        name: key,
        open_asks: 0,
        proven_sessions: false,
      }))
    ),
    spyOn(api, "getProjectAsksWaitingCount").mockResolvedValue({ count: 0 }),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([LEGION_SOURCE]),
  ];
  const pane = renderPane(ATTACHED_TREE, "", {
    inMain: true,
    page: (
      <>
        {keys.map((key) => (
          <Link key={key} to={`/projects/${key}/architecture`}>
            {`Open ${key}`}
          </Link>
        ))}
        <ProjectPage />
      </>
    ),
  });
  pane.syncArchitectureSource.mockReturnValue(new Promise(() => {}));
  const refresh = (name = "Refresh legion/legion") => screen.findByRole("button", { name });
  const open = async (key: string) => {
    await user.click(screen.getByRole("link", { name: `Open ${key}` }));
    await screen.findByRole("heading", { level: 1, name: key });
    await afterFrameAndTasks();
  };
  try {
    await refresh();
    for (const key of ["NEXT", "CORE"]) await open(key);
    await user.click(await refresh());
    await waitFor(() => expect(pane.syncArchitectureSource).toHaveBeenCalledTimes(1));
    await refresh("Refreshing legion/legion…");

    await open("NEXT");
    const [next] = screen.getAllByRole("button", { name: /^Refresh(ing)? legion/ });
    expect(next).toHaveAccessibleName("Refresh legion/legion");
    expect(next).not.toHaveAttribute("aria-disabled", "true");
  } finally {
    pane.restore();
    for (const read of reads) read.mockRestore();
  }
});
