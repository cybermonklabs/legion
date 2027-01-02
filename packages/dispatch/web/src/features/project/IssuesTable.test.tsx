import { afterEach, beforeAll, describe, expect, jest, spyOn } from "bun:test";
import type { Agent, Issue, IssueSummary } from "@legion/contracts";
import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts/dispatch-api-constants";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ComponentProps, ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { disarm } from "../../__tests__/armed-press";
import { controlBar } from "../../__tests__/chips-line";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { expectWords, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { layRowsOut, watchMoves } from "../../__tests__/laid-out-rows";
import { lateEndings } from "../../__tests__/late-endings";
import { optionNames, pickNamed } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { statesOf } from "../../__tests__/registry-states";
import { watchScrolls } from "../../__tests__/scroll-box";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  issuePatchRequest,
  NetworkError,
  REQUEST_DEADLINE_MS,
} from "../../api/client";
import { boardMoveMutationKey, projectIssuesQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { causedByReader, pressArmed, pressMadeIn } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useTableLayout } from "../../components/table-layout";
import { appKeymap, useKeymapScope } from "../../hooks/keymap";
import { newSendKey } from "../../lib/send-key";
import { runningAgent } from "../credentials/agent-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { readSelectedIssues } from "../search/bar-scope";
import { stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { plainWrite } from "../writes/write-kind";
import { IssuesTable } from "./IssuesTable";
import { issuePageOf, pageRequests, readsWhole } from "./issue-page-fixture";
import type { TableAction } from "./issues-table-action-storage";
import { issueTableLayout } from "./issues-table-columns";
import type { IssueListing } from "./issues-table-data";
import { ISSUE_ROW_ATTRIBUTE, ISSUE_TABLE_COLUMNS } from "./issues-table-model";
import { STRIP_TEST_ID } from "./issues-table-page";
import { ProjectPage } from "./ProjectPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function issue(key: string, overrides: Partial<IssueSummary> = {}): IssueSummary {
  return {
    key,
    advances: [],
    advances_revision: 0,
    title: `Work ${key}`,
    status: "todo",
    priority: null,
    resolved_priority: overrides.priority ?? null,
    priority_from: null,
    rank: key,
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    last_seq: 2,
    open_asks: 0,
    progress: { tasks: null, children: null },
    primary_artifact_id: "spec",
    created_by: { kind: "user", id: "alice" },
    created_at: "2026-09-10T00:00:00Z",
    updated_at: "2026-09-10T00:00:00Z",
    closed_at: overrides.status === "done" ? "2026-09-10T00:00:00Z" : null,
    ...overrides,
  };
}
function issueFromOlderServer(key: string, overrides: Partial<IssueSummary> = {}): IssueSummary {
  const row: Partial<IssueSummary> = issue(key, overrides);
  delete row.created_at;
  delete row.created_by;
  delete row.due_date;
  return row as IssueSummary;
}
function savedIssue(key: string): Issue {
  return {
    ...issue(key),
    labels: [],
    project: "CORE",
    number: Number(key.split("-")[1]),
    closed_at: null,
    external_links: [],
    decisions_artifact_id: "",
    plan_artifact_id: "",
    verification_artifact_id: "",
  };
}
function Route(): ReactNode {
  useKeymapScope("project");
  const location = useLocation();
  return (
    <>
      <output data-testid="route">{location.pathname}</output>
      <output data-testid="route-search">{location.search}</output>
    </>
  );
}
const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
  localStorage.clear();
});
function table(
  issues: IssueSummary[],
  search = "",
  {
    agents,
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
    full,
    login = "alice",
    open,
    whole,
    inMain = false,
    page,
  }: {
    agents?: Promise<Agent[]>;
    client?: QueryClient;
    full?: Promise<IssueSummary[]>;
    login?: string;
    open?: Promise<IssueSummary[]>;
    whole?: Promise<IssueSummary[]>;
    inMain?: boolean;
    page?: ReactNode;
  } = {},
  props: {
    layout?: ComponentProps<typeof IssuesTable>["layout"];
    listing?: IssueListing;
    priorityTitles?: ReadonlyMap<string, string>;
    stateKey?: string;
  } = {}
) {
  const parents = [
    ...new Set(
      issues.flatMap((row) =>
        row.parent && !issues.some((candidate) => candidate.key === row.parent) ? [row.parent] : []
      )
    ),
  ].map((key) => issue(key, { status: "triage" }));
  const answered = (options: {
    open?: boolean;
    advances?: string[];
  }): IssueSummary[] | Promise<IssueSummary[]> => {
    if (!options.open && full) return full;
    if (options.open && open) return open;
    return [...issues, ...parents].filter(
      (issue) =>
        (!options.open || issue.status !== "done") &&
        (options.advances === undefined ||
          (issue.advances ?? []).some((relation) => options.advances?.includes(relation.id)))
    );
  };
  const listing = spyOn(api, "listIssues").mockImplementation((options = {}) =>
    Promise.resolve(answered(options))
  );
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) =>
    issuePageOf(
      await (whole !== undefined && readsWhole(options) ? whole : answered(options)),
      options
    )
  );
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const registry = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) =>
    statesOf(await (agents ?? []))(sessions, roles)
  );
  const viewer = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    login,
    kind: "user",
  });
  const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "issues-table-scroll"
        ? 600
        : (descriptor?.get?.call(this) ?? 0);
    },
  });
  client.setQueryData(["whoami"], { event_head: "0", login, kind: "user" });
  const list = page ?? <IssuesTable listing={{ project: "CORE" }} {...props} />;
  const view = render(
    <MemoryRouter initialEntries={[`/projects/CORE/issues${search}`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Route />
          {inMain ? (
            <>
              <a href="/">Inbox</a>
              <main>{list}</main>
            </>
          ) : (
            list
          )}
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  restores.push(() => {
    view.unmount();
    client.clear();
    listing.mockRestore();
    pages.mockRestore();
    state.mockRestore();
    registry.mockRestore();
    viewer.mockRestore();
    if (descriptor) Object.defineProperty(HTMLElement.prototype, "clientHeight", descriptor);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  });
  return { client, listing, pages, registry, view };
}

async function groupRowsBy(user: UserEvent, option: string) {
  const menu = screen.getByRole("button", { name: "View" });
  if (menu.getAttribute("aria-expanded") === "false") await user.click(menu);
  const row = within(screen.getByRole("dialog", { name: "View" })).getByRole("button", {
    name: "Group by",
  });
  if (row.getAttribute("aria-expanded") !== "true") await user.click(row);
  await user.click(
    within(screen.getByRole("listbox", { name: "Group by options" })).getByRole("option", {
      name: option,
    })
  );
}

async function filterPanel(user: UserEvent): Promise<HTMLElement> {
  const trigger = within(listBar()).getByRole("button", { name: /^Filter( · \d+)?$/ });
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
  return screen.getByRole("dialog", { name: "Filter" });
}

async function setFlag(user: UserEvent, label: string, choice: "Any" | "Only"): Promise<void> {
  await user.click(
    within(await filterPanel(user)).getByRole("button", {
      name: `Filter by ${label.toLowerCase()}`,
    })
  );
  await user.click(
    within(screen.getByRole("listbox", { name: `${label} options` })).getByRole("option", {
      name: choice,
    })
  );
}

function queuedIssues(count: number): IssueSummary[] {
  return Array.from({ length: count }, (_, index) =>
    issue(`CORE-${index + 1}`, { labels: ["legion"], rank: String(index + 1).padStart(3, "0") })
  );
}

function barStartNext(): HTMLElement {
  return within(screen.getByRole("toolbar", { name: "Selected issues" })).getByRole("button", {
    name: "Start next",
  });
}

function listBar(): HTMLElement {
  return controlBar("the List");
}

test("rows keep parent links, unread marks, asks, progress and route reach, with priority editable", async () => {
  table([
    issue("CORE-1", {
      parent: "CORE-9",
      open_asks: 2,
      progress: { tasks: { done: 3, total: 7 }, children: { done: 1, total: 2 } },
      route: "role:sre",
      route_status: "no_holder",
    }),
  ]);
  const row = await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(within(row).getByRole("link", { name: "CORE-9" }).getAttribute("href")).toBe(
    "/issues/CORE-9"
  );
  expect(within(row).getByTestId("issue-progress-tasks").textContent).toBe("3/7 tasks");
  expect(within(row).getByTestId("issue-progress-children").textContent).toBe("1/2 children");
  expect(within(row).getAllByText("2", { exact: true }).length).toBeGreaterThan(0);
  expect(within(row).getByTestId("issue-route-unreachable").textContent).toContain(
    "Nobody holds it right now"
  );
  expect(within(row).getByTitle("Unread")).toBeDefined();
  expect(within(row).getByRole("button", { name: pickNamed("Priority of CORE-1") })).toBeDefined();
});

test("nothing the List offers names an epic, and an issue labelled epic is a row as each other issue is", async () => {
  const user = userEvent.setup();
  table([
    issue("CORE-1", { labels: ["epic", "legion"], rank: "b", title: "Platform" }),
    issue("CORE-2", { labels: ["legion"], parent: "CORE-1", rank: "a", title: "Parser" }),
  ]);
  const row = await screen.findByRole("row", { name: "CORE-1 Platform" });
  expect(within(row).getByText("#2")).toBeDefined();
  expect(within(row).getByRole("button", { name: /Start next/ })).toBeDefined();
  const offered = () =>
    ["button", "checkbox", "columnheader", "combobox", "link", "option", "radio"]
      .flatMap((role) => screen.queryAllByRole(role))
      .map((control) => control.getAttribute("aria-label") ?? control.textContent ?? "");
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-1" }));
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
  expect(offered()).toContain("Clear selection");
  expect(offered().filter((name) => /epic/i.test(name))).toEqual([]);
  const strip = screen.getByTestId(STRIP_TEST_ID).textContent;
  expect(strip).toStartWith("2 in Legion's queue0 running");
  expect(strip).not.toMatch(/epic/i);
  await user.click(screen.getByRole("button", { name: "View" }));
  await user.click(screen.getByRole("button", { name: "Group by" }));
  expect(screen.getByRole("option", { name: "Assignee" })).toBeDefined();
  expect(offered().filter((name) => /epic/i.test(name))).toEqual([]);
  await user.click(screen.getByRole("button", { name: "Columns" }));
  expect(screen.getByRole("checkbox", { name: "Assignee" })).toBeDefined();
  expect(offered().filter((name) => /epic/i.test(name))).toEqual([]);
});

test.each(["group=epic", "sort=epic", "f.epic=CORE-1%20%C2%B7%20Platform"])(
  "the List opened at %s beside a status filter keeps that filter and draws each issue it lets through",
  async (part) => {
    const user = userEvent.setup();
    table(
      [
        issue("CORE-1", { labels: ["epic"], status: "testing", title: "Platform" }),
        issue("CORE-2", { parent: "CORE-1", status: "testing" }),
        issue("CORE-3", { status: "testing" }),
        issue("CORE-4"),
      ],
      `?${part}&status=testing`
    );
    await screen.findByRole("row", { name: "CORE-1 Platform" });
    expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-2", "CORE-3"]);
    expect(headings()).toEqual([]);
    expect(
      within(await filterPanel(user)).getByRole("button", { name: "Remove Status: Testing filter" })
    ).toBeDefined();
  }
);

test("j and k focus table issues and o and Enter open the issue rather than its parent", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1", { parent: "CORE-9" }), issue("CORE-2")]);
  const first = await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const second = screen.getByRole("row", { name: "CORE-2 Work CORE-2" });
  await user.keyboard("j");
  expect(first).toHaveFocus();
  await user.keyboard("j");
  expect(second).toHaveFocus();
  await user.keyboard("k");
  expect(first).toHaveFocus();
  await user.keyboard("o");
  await waitFor(() => expect(screen.getByTestId("route").textContent).toBe("/issues/CORE-1"));
  second.focus();
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.getByTestId("route").textContent).toBe("/issues/CORE-2"));
});

test("opening a Labels facet does not pass its values through another column's formatter", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1", { labels: ["frontend"] })]);
  const trigger = await screen.findByRole("button", { name: "Filter Labels" });
  await user.click(trigger);
  expect(await screen.findByRole("combobox", { name: "Search Labels" })).toBeDefined();
  expect(screen.getByRole("option", { name: "frontend, 1 issue" })).toBeDefined();
});

// If this test fails because it is brittle, delete it.
test("a long label shortens to an ellipsis inside its pill, with the whole label as its title", async () => {
  const long = "dispatchlayoutruleaverylonglabelnobreak1";
  table([issue("CORE-1", { labels: [long] })]);
  const row = await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const words = within(row).getByText(long);
  expect(words).toHaveAttribute("title", long);
  expect(words.className).toContain("truncate");
});

// If this test fails because it is brittle, delete it.
test("a row shows ten of its labels and a +N, and its opened labels stay open when the row is drawn again", async () => {
  const user = userEvent.setup();
  const labels = Array.from({ length: 13 }, (_, index) => `label-${index + 1}`);
  table([
    issue("CORE-1", { labels, title: "Work with many labels" }),
    issue("CORE-2", { title: "Sextant" }),
  ]);
  const labelsOf = async () => {
    const row = await screen.findByRole("row", { name: "CORE-1 Work with many labels" });
    const group = row.querySelector<HTMLElement>('[data-layout-group="labels"]');
    if (group === null) throw new Error("the row's labels are not a group");
    return group;
  };
  const drawn = (group: HTMLElement) =>
    labels.filter((label) => within(group).queryByText(label) !== null);

  expect(drawn(await labelsOf())).toEqual(labels.slice(0, 10));
  await user.click(
    within(await labelsOf()).getByRole("button", { name: "+3, show all 13 labels" })
  );
  expect(drawn(await labelsOf())).toEqual(labels);

  const search = screen.getByRole("searchbox", { name: "Search issues" });
  await user.type(search, "sextant");
  expect(search).toHaveAttribute("title", `sextant\nAt most ${SEARCH_QUERY_MAX} characters`);
  await waitFor(() =>
    expect(screen.queryByRole("row", { name: "CORE-1 Work with many labels" })).toBeNull()
  );
  await user.clear(search);
  expect(drawn(await labelsOf())).toEqual(labels);
  expect(within(await labelsOf()).getByRole("button", { name: "Show fewer labels" })).toBeDefined();
});

test("Created sorts RFC3339 fractional timestamps by instant, not by text", async () => {
  table(
    [
      issue("CORE-1", { created_at: "2026-09-10T00:00:00.1Z" }),
      issue("CORE-2", { created_at: "2026-09-10T00:00:00Z" }),
    ],
    "?sort=created"
  );
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  expect(
    screen
      .getAllByRole("row")
      .filter((row) => row.hasAttribute("data-issue-row"))
      .map((row) => row.getAttribute("data-issue-row"))
  ).toEqual(["CORE-2", "CORE-1"]);
});

// If this test fails because it is brittle, delete it.
test("dismissing an interrupted action preserves layout and sends none of its future steps", async () => {
  const user = userEvent.setup();
  localStorage.setItem("dispatch.project-table.CORE", JSON.stringify({ sizing: { title: 360 } }));
  interruptedBy({
    id: "unfinished",
    kind: "startNext",
    project: "CORE",
    keys: ["CORE-1"],
    writes: {},
  });
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
  restores.push(() => send.mockRestore());
  table([issue("CORE-1")]);
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Dismiss" }));
  expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
  expect(interruptedAction()).toBeUndefined();
  const saved = JSON.parse(localStorage.getItem("dispatch.project-table.CORE") ?? "{}");
  expect(saved.sizing.title).toBe(360);
  expect(send).not.toHaveBeenCalled();
});

// If this test fails because it is brittle, delete it.
test("the open table read waits behind an unanswered Board move", async () => {
  const { client, listing } = table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const gate = Promise.withResolvers<void>();
  const started = Promise.withResolvers<void>();
  const move = client
    .getMutationCache()
    .build(client, {
      mutationKey: boardMoveMutationKey("CORE"),
      mutationFn: () => {
        started.resolve();
        return gate.promise;
      },
    })
    .execute(undefined);
  await started.promise;
  const calls = listing.mock.calls.length;
  let reading: Promise<IssueSummary[]> | undefined;
  await act(async () => {
    reading = client.fetchQuery(projectIssuesQuery("CORE", [], true));
  });
  expect(listing.mock.calls.length).toBe(calls);
  await act(async () => {
    gate.resolve();
    await move;
    await reading;
  });
  expect(listing.mock.calls.length).toBe(calls + 1);
});

test("a failed project listing can be retried without navigating away", async () => {
  const user = userEvent.setup();
  const { client, listing } = table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  listing.mockRejectedValueOnce(new Error("unreachable"));
  await act(async () => {
    await client.invalidateQueries({ queryKey: ["issues"] });
  });
  await screen.findByRole("alert");
  await user.click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
});

const tableOnApp = (search = "", options: Parameters<typeof table>[2] = {}) => {
  restores.push(emulateChromiumFocusFixup());
  return table([issue("CORE-1")], search, {
    client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
    inMain: true,
    ...options,
  });
};

const issuesDrawn = () => screen.queryByRole("table", { name: "Project issues table" });

test("Retry loading issues of a list that never loaded stays while its read is out, sends one read for two presses, and gives the focus to a control of the table", async () => {
  const unread = Promise.withResolvers<IssueSummary[]>();
  const { listing } = tableOnApp("", { open: unread.promise });
  await act(async () => unread.reject(noAnswer()));
  const retry = await screen.findByRole("button", { name: "Retry loading issues" });
  const read = Promise.withResolvers<IssueSummary[]>();
  listing.mockClear();
  listing.mockReturnValue(read.promise);
  await pressHeld(userEvent.setup(), retry, {
    name: "Retry loading issues",
    sent: () => listing.mock.calls.length,
  });
  expect(retry).toHaveTextContent("Retrying…");

  await act(async () => read.resolve([issue("CORE-1")]));
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  await afterFrameAndTasks();
  expect(issuesDrawn()?.contains(document.activeElement)).toBe(true);
});

test("Retry loading issues pressed with no network is held, and reads once when the network is back", async () => {
  const user = userEvent.setup();
  const unread = Promise.withResolvers<IssueSummary[]>();
  const { listing } = tableOnApp("", { open: unread.promise });
  await act(async () => unread.reject(noAnswer()));
  const retry = await screen.findByRole<HTMLButtonElement>("button", {
    name: "Retry loading issues",
  });
  listing.mockClear();
  listing.mockResolvedValue([issue("CORE-1")]);
  try {
    act(() => onlineManager.setOnline(false));
    await pressWithEnter(user, retry);
    await afterFrameAndTasks();
    expect(heldNotDisabled(retry, "Retry loading issues")).toBe(true);
    await user.keyboard("{Enter}");
    expect(focusedName()).toBe("Retrying… loading issues");
    expect(listing).not.toHaveBeenCalled();
  } finally {
    await act(async () => onlineManager.setOnline(true));
  }
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  await afterFrameAndTasks();
  expect(listing).toHaveBeenCalledTimes(1);
  expect(issuesDrawn()?.contains(document.activeElement)).toBe(true);
});

test("Retry loading closed issues stays while its read is out, sends one read for two presses, and leaves the focus in the list", async () => {
  const closed = Promise.withResolvers<IssueSummary[]>();
  const { listing } = tableOnApp("?nofilter=1", { full: closed.promise });
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  await act(async () => closed.reject(noAnswer()));
  const retry = await screen.findByRole("button", { name: "Retry loading closed issues" });
  const read = Promise.withResolvers<IssueSummary[]>();
  listing.mockClear();
  listing.mockReturnValue(read.promise);
  await pressHeld(userEvent.setup(), retry, {
    name: "Retry loading closed issues",
    sent: () => listing.mock.calls.length,
  });
  expect(retry).toHaveTextContent("Retrying…");

  await act(async () => read.resolve([issue("CORE-1"), issue("CORE-2", { status: "done" })]));
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await afterFrameAndTasks();
  expect(retry).not.toBeInTheDocument();
  expect(
    screen.getByRole("region", { name: "Project issues" }).contains(document.activeElement)
  ).toBe(true);
});

test.each([
  ["the reader's marks", "getMyState", userStateQuery().queryKey],
  ["the list", "listIssues", projectIssuesQuery("CORE", [], true).queryKey],
] as const)(
  "the table stays when a later read of %s gets no answer, and goes when Dispatch refuses it, until it loads again",
  async (_what, method, queryKey) => {
    const user = userEvent.setup();
    const { client } = tableOnApp();
    const mark = await screen.findByRole("checkbox", { name: "Select CORE-1" });
    act(() => mark.focus());
    const read = spyOn(api, method);
    const readAgain = () => act(() => client.refetchQueries({ exact: true, queryKey }));

    read.mockRejectedValue(noAnswer());
    await readAgain();
    expectKept("the issues", mark, "Select CORE-1");

    read.mockRejectedValue(refusal());
    await readAgain();
    expect(issuesDrawn()).toBeNull();
    read.mockRejectedValue(noAnswer());
    await readAgain();
    expect(issuesDrawn()).toBeNull();

    read.mockResolvedValue((method === "listIssues" ? [issue("CORE-1")] : {}) as never);
    await user.click(screen.getByRole("button", { name: "Retry loading issues" }));
    await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  }
);

test.each(["first read", "refresh"])(
  "a project listing whose %s Dispatch refuses says so and offers no Retry",
  async (read) => {
    const { client, listing } = table([issue("CORE-1")]);
    await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
    listing.mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "no" }));
    await act(async () => {
      if (read === "refresh") await client.invalidateQueries({ queryKey: ["issues"] });
      else await client.resetQueries({ queryKey: ["issues"] }).catch(() => undefined);
    });
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load issues.");
    expect(screen.queryByRole("button", { name: "Retry loading issues" })).toBeNull();
  }
);

test("a listing refused in the background while the focus stands on its Retry leaves the focus in the table", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  restores.push(stopFocusFixup);
  const { client, listing } = table([issue("CORE-1")], "", { inMain: true });
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const readAgain = () => act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  listing.mockRejectedValueOnce(new ApiError(503, { code: "TEST", error: "no" }));
  await readAgain();
  const retry = await screen.findByRole("button", { name: "Retry" });
  act(() => retry.focus());
  listing.mockRejectedValueOnce(new ApiError(403, { code: "TEST", error: "no" }));
  await readAgain();
  await waitFor(() => expect(retry).not.toBeInTheDocument());
  expect(screen.getByRole("alert")).toHaveTextContent("Could not load issues.");
  await waitFor(() => expect(document.activeElement).not.toBe(document.body));
  expect(screen.getByRole("main")).toContainElement(document.activeElement as HTMLElement);
});

test("a listing refused in the background while the focus stands on a row moves no focus of a reader who saved nothing", async () => {
  restores.push(emulateChromiumFocusFixup());
  const { client, listing } = table([issue("CORE-1")], "", { inMain: true });
  const box = await screen.findByRole("checkbox", { name: "Select CORE-1" });
  act(() => box.focus());
  listing.mockRejectedValueOnce(new ApiError(403, { code: "TEST", error: "no" }));
  await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  await waitFor(() => expect(box).not.toBeInTheDocument());
  expect(screen.getByRole("alert")).toHaveTextContent("Could not load issues.");
  await afterFrameAndTasks();
  expect(document.activeElement).toBe(document.body);
});

test("Title and Columns popovers allow internal Tab, dismiss on an outside press and on Escape", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1")]);
  const title = await screen.findByRole("button", { name: "Filter Title" });
  await user.click(title);
  const dialog = screen.getByRole("dialog", { name: "Filter Title" });
  expect(screen.getByTestId("issues-table-scroll").contains(dialog)).toBe(false);
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(document.activeElement).toBe(title);
  const columns = screen.getByRole("button", { name: "Columns" });
  await user.click(columns);
  expect(screen.getByRole("dialog", { name: "Columns" })).toBeDefined();
  await user.tab();
  expect(screen.getByRole("dialog", { name: "Columns" })).toBeDefined();
  const controls = within(screen.getByRole("dialog", { name: "Columns" })).getAllByRole("checkbox");
  controls[1]?.focus();
  expect(screen.getByRole("dialog", { name: "Columns" })).toBeDefined();
  await user.click(screen.getByRole("searchbox", { name: "Search issues" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});

test("Start next refused after its first step keeps the selection, marks the issue that moved, and says which did not in Dispatch's words", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send")
    .mockResolvedValueOnce(savedIssue("CORE-3"))
    .mockRejectedValueOnce(
      new ApiError(403, { error: "Moves are closed for CORE.", code: "FORBIDDEN" })
    );
  restores.push(() => send.mockRestore());
  table(queuedIssues(3));
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-3" }));
  await user.click(barStartNext());
  expect((await screen.findByRole("alert")).textContent).toBe(
    "Did not move up: CORE-2. Changes not saved: CORE-2. Moves are closed for CORE. Retry it in Pending changes."
  );
  for (const key of ["CORE-2", "CORE-3"])
    expect(screen.getByRole("checkbox", { name: `Select ${key}` })).toBeChecked();
  expect(screen.getByRole("row", { name: "CORE-3 Work CORE-3" })).toHaveAttribute(
    "data-moved",
    "true"
  );
  expect(screen.getByRole("row", { name: "CORE-2 Work CORE-2" })).not.toHaveAttribute(
    "data-moved",
    "true"
  );
});

test("Clear filters also clears Needs you, Unread and the lapsed-claim filter", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1", { open_asks: 2 })], "?needs-you=1&unread=1&unclaimed=1");
  await user.click(await screen.findByRole("button", { name: "Clear filters" }));
  expect(
    screen.getByRole("button", { name: /^Filter Claimed by/ }).getAttribute("aria-label")
  ).toBe("Filter Claimed by");
  await user.click(screen.getByRole("button", { name: "Filter" }));
  for (const name of ["Needs you", "Unread", "Unclaimed"]) {
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: `Filter by ${name.toLowerCase()}` }).textContent
      ).toBe(`${name}Any`)
    );
  }
});

test("the List's bar offers Clear filters only while something it sets back differs from the open view", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1", { title: "Rank the queue" })]);
  await screen.findByRole("row", { name: "CORE-1 Rank the queue" });
  const search = within(listBar()).getByRole("searchbox", { name: "Search issues" });
  expect(search).toHaveAttribute("placeholder", "Search issues");
  expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
  await user.type(search, "rank");
  const clear = await within(listBar()).findByRole("button", { name: "Clear filters" });
  within(listBar()).getByRole("button", { name: "Filter" });
  await user.click(clear);
  await waitFor(() => expect(search).toHaveValue(""));
  expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
});

test("loading closed issues retains the open rows and controls, including after a refusal", async () => {
  const user = userEvent.setup();
  const { listing } = table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const closed = Promise.withResolvers<IssueSummary[]>();
  listing.mockReturnValueOnce(closed.promise);
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  await user.click(screen.getByRole("option", { name: /^Done/ }));
  expect(screen.getByRole("table", { name: "Project issues table" })).toBeDefined();
  expect(screen.getByRole("searchbox", { name: "Search issues" })).toBeDefined();
  closed.reject(new Error("closed listing refused"));
  await screen.findByRole("alert");
  expect(screen.getByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  expect(screen.getByRole("button", { name: "Retry loading closed issues" })).toBeDefined();
});

// If this test fails because it is brittle, delete it.
test("the closed issues arriving keeps the cells already drawn", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1"), issue("CORE-2", { status: "done" })]);
  const select = await screen.findByRole("checkbox", { name: "Select CORE-1" });
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  await user.click(screen.getByRole("option", { name: /^Done/ }));
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  expect(screen.getByRole("checkbox", { name: "Select CORE-1" })).toBe(select);
});

test("a refused change of a dismissed Start next, retried in Pending changes, says all changes are saved", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    const key = request.path.split("/").at(-1) ?? "";
    sent.push(key);
    if (sent.length === 1) throw new ApiError(403, { error: "refused", code: "FORBIDDEN" });
    return savedIssue(key) as never;
  });
  restores.push(() => send.mockRestore());
  const { client } = table(queuedIssues(2));
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(barStartNext());
  await screen.findByRole("alert");
  await user.click(
    within(await screen.findByRole("region", { name: "Interrupted table action" })).getByRole(
      "button",
      { name: "Dismiss" }
    )
  );
  const [refused] = writesOf(client).rows();
  if (refused === undefined) throw new Error("The refused change was lost");
  expect(refused.label).toBe("Update CORE-2 from the issues table");
  writesOf(client).retry(refused.id);
  await waitFor(() => expect(sent).toEqual(["CORE-2", "CORE-2"]));
  await waitFor(() => expect(writesOf(client).rows()).toHaveLength(0));
  await noticeOnceDone("All changes saved.");
  expect(screen.queryByRole("alert")).toBeNull();
});

test.each([
  ["a refresh of the issues", "with"],
  ["a refresh of the issues", "without"],
  ["the first read of the issues", "with"],
  ["the first read of the issues", "without"],
] as const)(
  "Retry of %s that failed hands the focus on in the table, %s a connection",
  async (failed, connection) => {
    const online = onlineManager.isOnline();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const { client, listing } = table([issue("CORE-1")], "", {
      inMain: true,
      open:
        failed === "the first read of the issues"
          ? Promise.reject(new Error("unreachable"))
          : undefined,
    });
    try {
      if (failed === "a refresh of the issues") {
        await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
        listing.mockRejectedValue(new Error("unreachable"));
        await act(() => client.refetchQueries());
      }
      const retry = await screen.findByRole("button", { name: /^Retry/ });
      const answer = Promise.withResolvers<void>();
      listing.mockImplementation(() => answer.promise.then(() => [issue("CORE-1")]));
      act(() => {
        retry.focus();
        onlineManager.setOnline(connection === "with");
      });
      await userEvent.setup().keyboard("{Enter}");
      await afterFrameAndTasks();
      const stays = failed !== "the first read of the issues";
      expect(retry.isConnected).toBe(stays);
      if (stays) expect(retry).toHaveAttribute("aria-disabled", "true");
      await act(async () => onlineManager.setOnline(true));
      await act(async () => answer.resolve());
      await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);
      expect(screen.getByRole("main")).toContainElement(document.activeElement as HTMLElement);
    } finally {
      onlineManager.setOnline(online);
      disarm();
      stopFocusFixup();
    }
  }
);

test("a late Done listing applies the requested URL page instead of clamping it early", async () => {
  const done = Promise.withResolvers<IssueSummary[]>();
  table([issue("CORE-1")], "?status=done&page=3&size=25", { full: done.promise });
  await screen.findByText("Loading closed issues…");
  done.resolve(
    Array.from({ length: 80 }, (_, index) => issue(`CORE-${index + 2}`, { status: "done" }))
  );
  await screen.findByRole("row", { name: "CORE-52 Work CORE-52" });
  expect(screen.getByText("Page 3 of 4")).toBeDefined();
});

test("created-by sessions use their live name and state, and a null creator is Unknown", async () => {
  table([
    issue("CORE-1", {
      created_by: {
        kind: "session",
        id: "table-creator",
        origin: { session_title: "Table author" },
      },
    }),
    issue("CORE-2", { created_by: null }),
  ]);
  const row = await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(
    within(row)
      .getByRole("link", { name: /Table author/ })
      .getAttribute("href")
  ).toContain("table-creator");
  expect(within(row).getByRole("img", { name: /running/i })).toBeDefined();
  expect(
    within(screen.getByRole("row", { name: "CORE-2 Work CORE-2" })).getByText("Unknown")
  ).toBeDefined();
});

test("a row a server sends without created_by or created_at renders, with no author and no time", async () => {
  table([issue("CORE-2"), issueFromOlderServer("CORE-1")], "?sort=created");
  const row = await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(within(row).getByRole("link", { name: "CORE-1" }).getAttribute("href")).toContain(
    "CORE-1"
  );
  expect(within(row).getByText("Unknown")).toBeDefined();
  expect(row.querySelector("time")).toBeNull();
  expect(
    screen.getByRole("row", { name: "CORE-2 Work CORE-2" }).querySelector("time")
  ).not.toBeNull();
  expect(
    screen
      .getAllByRole("row")
      .filter((candidate) => candidate.hasAttribute("data-issue-row"))
      .map((candidate) => candidate.getAttribute("data-issue-row"))
  ).toEqual(["CORE-2", "CORE-1"]);
});

test("a row with no created_at stays last when Created is sorted the other way", async () => {
  table(
    [issue("CORE-3"), issueFromOlderServer("CORE-1"), issueFromOlderServer("CORE-2")],
    "?sort=-created"
  );
  await screen.findByRole("row", { name: "CORE-3 Work CORE-3" });
  expect(
    screen
      .getAllByRole("row")
      .filter((candidate) => candidate.hasAttribute("data-issue-row"))
      .map((candidate) => candidate.getAttribute("data-issue-row"))
  ).toEqual(["CORE-3", "CORE-1", "CORE-2"]);
});

test("the Created filter files a row a server sent with no created_at under Older", async () => {
  table(
    [issue("CORE-1", { created_at: new Date().toISOString() }), issueFromOlderServer("CORE-2")],
    "?f.created=Older"
  );
  expect(await screen.findByRole("row", { name: "CORE-2 Work CORE-2" })).toBeDefined();
  expect(screen.queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull();
});

test("the Legion queue puts an issue with no created_at after one of the same rank that has one", async () => {
  table([
    issueFromOlderServer("CORE-1", { labels: ["legion"], rank: "m" }),
    issue("CORE-2", { labels: ["legion"], rank: "m" }),
  ]);
  const older = await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(
    within(screen.getByRole("row", { name: "CORE-2 Work CORE-2" })).getByText("#1")
  ).toBeDefined();
  expect(within(older).getByText("#2")).toBeDefined();
});

test("Start next stops at a refused predecessor and names every issue that did not move up", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    sent.push(request.path);
    throw new ApiError(403, { error: "Rank refused" });
  });
  restores.push(() => send.mockRestore());
  const { client } = table([
    issue("CORE-1", { labels: ["legion"], rank: "A" }),
    issue("CORE-2", { labels: ["legion"], rank: "B" }),
    issue("CORE-3", { labels: ["legion"], rank: "C" }),
  ]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-3" }));
  await user.click(within(screen.getByRole("toolbar")).getByRole("button", { name: "Start next" }));
  expect((await screen.findByRole("alert")).textContent).toContain(
    "Did not move up: CORE-3, CORE-2"
  );
  expect(sent).toEqual(["/api/v1/issues/CORE-3"]);
  expect(writesOf(client).rows()).toHaveLength(1);
});

const stoppedStep = (key: string, stopped: Error) =>
  stoppedWriteNote(`the change to ${key}`, "saved", { method: "PATCH", stopped });

// If this test fails because it is brittle, delete it.
test.each(lateEndings)(
  "Start next names a step %s as unconfirmed, not as an issue that did not move up",
  async (_ending, { stopped }) => {
    const user = userEvent.setup();
    const send = spyOn(api, "send").mockRejectedValue(stopped);
    restores.push(() => send.mockRestore());
    table([
      issue("CORE-1", { labels: ["legion"], rank: "A" }),
      issue("CORE-2", { labels: ["legion"], rank: "B" }),
      issue("CORE-3", { labels: ["legion"], rank: "C" }),
    ]);
    await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
    await user.click(screen.getByRole("checkbox", { name: "Select CORE-3" }));
    await user.click(
      within(screen.getByRole("toolbar")).getByRole("button", { name: "Start next" })
    );
    const said = (await screen.findByRole("alert")).textContent;
    expect(said).toContain(
      `Did not move up: CORE-2. ${stoppedStep("CORE-3", stopped)} Retry it in Pending changes.`
    );
    expect(said).not.toContain("CORE-3, CORE-2");
  }
);

test("x selects the focused issue and the bar is told, in the order the table lists them", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1"), issue("CORE-2")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  await user.keyboard("j");
  await user.keyboard("x");
  expect(screen.getByRole("checkbox", { name: "Select CORE-1" })).toBeChecked();
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
  await user.keyboard("j");
  await user.keyboard("x");
  expect(readSelectedIssues()).toEqual(["CORE-1", "CORE-2"]);
  await user.keyboard("x");
  expect(screen.getByRole("checkbox", { name: "Select CORE-2" })).not.toBeChecked();
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
});

test("a click that moves no focus, as Safari makes it, on the one marked row's checkbox takes the focus from the bar it closes", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1"), issue("CORE-2")]);
  const box = await screen.findByRole("checkbox", { name: "Select CORE-1" });
  await user.click(box);
  const clear = screen.getByRole("button", { name: "Clear selection" });
  act(() => clear.focus());
  expect(document.activeElement).toBe(clear);
  act(() => box.click());
  expect(box).not.toBeChecked();
  expect(clear.isConnected).toBe(false);
  expect(document.activeElement).toBe(box);
});

test("an issue the table stops listing drops out of the selection and out of what the bar acts on", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1", { title: "Sextant" }), issue("CORE-2", { title: "Astrolabe" })]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  expect(readSelectedIssues()).toEqual(["CORE-1", "CORE-2"]);
  await user.type(screen.getByRole("searchbox", { name: "Search issues" }), "sextant");
  await waitFor(() => expect(readSelectedIssues()).toEqual(["CORE-1"]));
  expect(screen.queryByRole("checkbox", { name: "Select CORE-2" })).toBeNull();
  await user.clear(screen.getByRole("searchbox", { name: "Search issues" }));
  const second = await screen.findByRole("checkbox", { name: "Select CORE-2" });
  expect(second).not.toBeChecked();
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
});

test("the List's bar gone with the focus after the issue marked last left the list hands the focus to the row now at its place, with no scroll", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(
    async (request) => savedIssue(request.path.split("/").at(-1) ?? "") as never
  );
  restores.push(() => send.mockRestore());
  const issues = queuedIssues(20);
  table(issues);
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  const [marked, last, next] = order.slice(11, 14);
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
  act(() => barStartNext().focus());
  const moves = watchMoves();
  restores.push(moves.restore);
  issues.splice(0, issues.length, ...issues.filter(({ key }) => key !== marked && key !== last));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  const landing = screen.getByRole("checkbox", { name: `Select ${next}` });
  await waitFor(() => expect(landing).toHaveFocus());
  expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
  expect(moves.scrolled).toEqual([]);
});

function focusedName(): string {
  const focused = document.activeElement;
  if (focused === null || focused === document.body) return "the body";
  return focused.getAttribute("aria-label") ?? focused.textContent?.trim() ?? focused.tagName;
}

const TABLE_ROW_PX = 100;

const tableBox = () => document.querySelector<HTMLElement>('[data-testid="issues-table-scroll"]');

const drawnRows = () => [...(tableBox()?.querySelectorAll("[data-issue-row]") ?? [])];

const rowTop = (key: string) =>
  document.querySelector(`[data-issue-row="${key}"]`)?.getBoundingClientRect().top;

function layTableOut(): () => void {
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const box = tableBox();
    if (box === null) return real.call(this);
    if (this === box) return new DOMRect(0, 0, 1000, 600);
    const rows = drawnRows();
    const row = this.closest("[data-issue-row]");
    if (row !== null) {
      return new DOMRect(0, rows.indexOf(row) * TABLE_ROW_PX - box.scrollTop, 1000, TABLE_ROW_PX);
    }
    if (this === box.firstElementChild) {
      return new DOMRect(0, -box.scrollTop, 1000, rows.length * TABLE_ROW_PX);
    }
    return real.call(this);
  });
  const point = spyOn(document, "elementFromPoint").mockImplementation(
    (_x, y) => drawnRows()[Math.floor((y + (tableBox()?.scrollTop ?? 0)) / TABLE_ROW_PX)] ?? null
  );
  return () => {
    rect.mockRestore();
    point.mockRestore();
  };
}

function rowsLegionStarts() {
  const rows = queuedIssues(20);
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    const key = request.path.split("/").at(-1) ?? "";
    rewrite(rows, key, { status: "in_progress" });
    return savedIssue(key) as never;
  });
  restores.push(() => send.mockRestore());
  return rows;
}

function scrollFiveRowsDown(): { box: HTMLElement; order: string[] } {
  restores.push(layTableOut());
  const box = tableBox();
  if (box === null) throw new Error("The List drew no scroll box");
  box.scrollTop = 5 * TABLE_ROW_PX;
  return { box, order: drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "") };
}

test("Start next whose list read takes rows out of the view above the row in hand leaves the box's scrollTop as it was, and the rows below move up", async () => {
  const user = userEvent.setup();
  table(rowsLegionStarts(), "?status=todo");
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  const { box, order } = scrollFiveRowsDown();
  const [first, second, next] = order.slice(6, 9) as [string, string, string];
  const place = rowTop(first);
  await user.click(screen.getByRole("checkbox", { name: `Select ${first}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${second}` }));
  await user.click(barStartNext());
  await waitFor(() => expect(rowTop(first)).toBeUndefined());
  expect(rowTop(second)).toBeUndefined();
  expect(box.scrollTop).toBe(5 * TABLE_ROW_PX);
  expect(rowTop(next)).toBe(place);
});

test("Start next whose issues stay listed keeps the bar held until the list read again settles, then focuses the checkbox of the issue marked last", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(
    async (request) => savedIssue(request.path.split("/").at(-1) ?? "") as never
  );
  restores.push(() => send.mockRestore());
  const rows = queuedIssues(3);
  const { listing } = table(rows, "", { inMain: true });
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  const start = barStartNext();
  act(() => start.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  await afterFrameAndTasks();
  expect(
    screen.queryByRole("toolbar", { name: "Selected issues" })?.textContent ?? "no bar"
  ).toContain("2 selected");
  expect(start.getAttribute("aria-disabled")).toBe("true");
  expect(focusedName()).toBe("Starting next…");
  rewrite(rows, "CORE-2", { rank: "000" });
  rewrite(rows, "CORE-3", { rank: "0005" });
  await act(async () => reread.resolve(rows));
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe("Select CORE-2"));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-2");
});

test("Clear selection after the header's select-all focuses the issue marked last by hand", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1"), issue("CORE-2"), issue("CORE-3")], "", { inMain: true });
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("checkbox", { name: "Select every row on this page" }));
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  expect(bar.textContent).toContain("3 selected");
  act(() => within(bar).getByRole("button", { name: "Clear selection" }).focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe("Select CORE-2"));
});

function pressAtBarOn(
  type: "click" | "keydown" | "submit",
  target: Element,
  bar: Element
): { readonly read: boolean | undefined } {
  const heard: { read: boolean | undefined } = { read: undefined };
  const listen = (event: Event) => {
    if (event.target === target) heard.read = pressMadeIn(bar);
  };
  const on: EventTarget = type === "keydown" ? window : document;
  on.addEventListener(type, listen);
  restores.push(() => on.removeEventListener(type, listen));
  return heard;
}

// If this test fails because it is brittle, delete it.
test("Start next confirmed in its question hands the focus to the row now at the place of the row marked last, never to the body", async () => {
  const user = userEvent.setup();
  const writes = answerIssuePatches().mockImplementation(async (key) => savedIssue(key));
  const issues = [
    issue("CORE-0", { labels: ["legion"], priority: 0, rank: "000" }),
    ...queuedIssues(30).map((row) => ({ ...row, priority: 1, resolved_priority: 1 })),
  ];
  const { listing } = table(issues, "?f.priority=1&size=25", { inMain: true });
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: "Select every row on this page" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-12" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-12" }));
  await user.click(screen.getByRole("button", { name: "Select all 30 matching" }));
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  await user.click(barStartNext());
  const asked = await screen.findByRole("dialog", { name: "Start these next?" });
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  const confirm = within(asked).getByRole("button", { name: "Start next" });
  const heard = pressAtBarOn("click", confirm, bar);
  await user.click(confirm);
  await waitFor(() => expect(writes).toHaveBeenCalledTimes(30));
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  await act(async () => reread.resolve(issues.filter(({ key }) => key !== "CORE-12")));
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe("Select CORE-13"));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-13");
  expect(heard.read).toBe(true);
});

test("opening the page's last group, whose heading then goes to the next page with its rows, hands the focus from its fold toggle to the fold toggle of the heading line before it", async () => {
  const user = userEvent.setup();
  const ranked = (priority: number, count: number) =>
    Array.from({ length: count }, (_, at) =>
      issue(`CORE-${priority * 100 + at}`, { priority, resolved_priority: priority })
    );
  table([...ranked(1, 22), ...ranked(2, 10), ...ranked(3, 10)], "?group=priority&size=25", {
    inMain: true,
  });
  for (const fold of [
    "Collapse P1, 22 issues",
    "Collapse P2, 10 issues",
    "Collapse P3, 10 issues",
    "Expand P1, 22 issues",
  ])
    await user.click(await screen.findByRole("button", { name: fold }));
  const last = screen.getByRole("button", { name: "Expand P3, 10 issues" });
  last.focus();
  await user.keyboard("{Enter}");
  await waitFor(() => expect(last.isConnected).toBe(false));
  await waitFor(() => expect(focusedName()).toBe("Expand P2, 10 issues"));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Expand P2, 10 issues");
});

test("leaving the table clears what the bar says it will act on", async () => {
  const user = userEvent.setup();
  const { view } = table([issue("CORE-1")]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
  view.unmount();
  expect(readSelectedIssues()).toEqual([]);
});

test("the status bar has no Done cell while closed issues are unloaded", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1")]);
  const bar = await screen.findByRole("group", { name: "Issues by status" });
  expect(within(bar).queryByText(/Done/)).toBeNull();
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  expect(screen.getByRole("option", { name: "Done, not loaded" })).toBeDefined();
});

function sizeStatusBar(bar: number, names: number) {
  const measured = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches('fieldset[aria-label="Issues by status"]')) return new DOMRect(0, 0, bar, 28);
    if (this.matches('[aria-hidden="true"] > .w-max')) return new DOMRect(0, 0, names, 28);
    return measured.call(this);
  });
  restores.push(() => rect.mockRestore());
}

const TWO_STATUSES = [issue("CORE-1"), issue("CORE-2", { status: "in_progress" })];

const OWN_LAYOUT = {
  key: "own",
  opens: ["key", "title", "status"],
} as const;

for (const [what, layout] of [
  ["a project's bar", undefined],
  ["a bar in a layout of the table's own", OWN_LAYOUT],
] as const) {
  test(`${what} narrower than its names draws the counts alone and the names in a legend`, async () => {
    sizeStatusBar(200, 300);
    table(TWO_STATUSES, "", undefined, { layout });
    const bar = await screen.findByRole("group", { name: "Issues by status" });
    await waitFor(() =>
      expect(
        within(bar)
          .getAllByRole("button")
          .map((segment) => [
            segment.textContent,
            segment.getAttribute("aria-label"),
            segment.title,
          ])
      ).toEqual([
        ["1", "Todo 1", "Todo: 1"],
        ["1", "In progress 1", "In progress: 1"],
      ])
    );
    const legend = legendNames(bar);
    expect(legend?.tagName).toBe("UL");
    expect([...(legend?.children ?? [])].map((item) => item.textContent)).toEqual([
      "Todo",
      "In progress",
    ]);
    expect(legend?.querySelector("span")?.className).toContain("bg-status-todo");
    expect(legend?.className.split(" ")).toEqual(
      expect.arrayContaining(["flex-wrap", "content-start", "md:flex-nowrap"])
    );
    for (const item of legend?.children ?? []) {
      const name = item.lastElementChild?.className.split(" ") ?? [];
      expect(name).toEqual(expect.arrayContaining(["whitespace-nowrap", "md:truncate"]));
      expect(name).not.toContain("truncate");
      expect(item.className.split(" ")).not.toContain("min-w-0");
    }
  });

  test(`${what} its names fit draws each name beside its count, over an empty legend line`, async () => {
    sizeStatusBar(200, 150);
    table(TWO_STATUSES, "", undefined, { layout });
    const bar = await screen.findByRole("group", { name: "Issues by status" });
    await waitFor(() =>
      expect(
        within(bar)
          .getAllByRole("button")
          .map((segment) => segment.textContent)
      ).toEqual(["Todo 1", "In progress 1"])
    );
    const legend = legendNames(bar);
    expect(legend?.tagName).toBe("UL");
    expect(legend?.children).toHaveLength(0);
  });
}

const legendNames = (bar: HTMLElement) => bar.nextElementSibling?.lastElementChild;

const stripLines = () =>
  [...screen.getByTestId(STRIP_TEST_ID).children]
    .filter((line) => !line.classList.contains("invisible"))
    .map((line) =>
      [...line.classList]
        .filter((name) =>
          /^(?:[\w-]+:)*(?:(?:h|mt|mb|leading|overflow)-|text-(?:xs|sm|lg|xl)$)/.test(name)
        )
        .sort()
    );

const legendReserve = () => {
  const legend = screen.getByTestId(STRIP_TEST_ID).lastElementChild;
  const copy = legend?.firstElementChild;
  return {
    cells: [...(legend?.children ?? [])].map((part) =>
      [...part.classList].filter((name) => /^(?:col|row)-start-/.test(name)).sort()
    ),
    copy: [copy?.tagName, copy?.getAttribute("aria-hidden"), copy?.classList.contains("invisible")],
    grid: [...(legend?.classList ?? [])].filter((name) => /^grid/.test(name)).sort(),
    names: [...(copy?.children ?? [])].map((item) =>
      item.lastElementChild?.getAttribute("data-legend-name")
    ),
    text: copy?.textContent,
  };
};

const EVERY_STATUS_NAME = [
  "Triage",
  "Icebox",
  "Backlog",
  "Todo",
  "In progress",
  "Testing",
  "Needs review",
  "Retro",
  "Done",
];

test("the status strip keeps each of its lines' heights while the rest of the issues loads", async () => {
  const advances = [{ id: "ship-it", inherited: false }];
  const rows = Array.from({ length: 201 }, (_, index) => issue(`CORE-${index + 1}`, { advances }));
  const later = Promise.withResolvers<void>();
  table(
    rows,
    "?size=25",
    { whole: later.promise.then(() => rows) },
    { listing: { advances: "ship-it" } }
  );
  try {
    const counts = await screen.findByText(/Loading the rest of the issues… 200 of 201 in\./);
    expect(screen.queryByRole("group", { name: "Issues by status" })).toBeNull();
    const waiting = stripLines();
    expect(waiting).toEqual([
      ["h-7", "mb-2"],
      ["h-11", "md:h-7", "touch-floor:h-11"],
      ["mt-2", "text-xs"],
    ]);
    const reserve = {
      cells: [
        ["col-start-1", "row-start-1"],
        ["col-start-1", "row-start-1"],
      ],
      copy: ["UL", "true", true],
      grid: ["grid", "grid-cols-1"],
      names: EVERY_STATUS_NAME,
      text: "",
    };
    expect(legendReserve()).toEqual(reserve);
    const countsLine = () => screen.getByTestId(STRIP_TEST_ID).firstElementChild?.firstElementChild;
    expect(countsLine()).toBe(counts);
    expect([...counts.classList].sort()).toEqual(["min-w-0", "text-sm", "truncate"]);
    expect(screen.getByText("Filters and sorts wait for every issue.").className).toContain(
      "truncate"
    );
    await act(async () => later.resolve());
    const bar = await screen.findByRole("group", { name: "Issues by status" });
    expect(stripLines()).toEqual(waiting);
    expect(legendReserve()).toEqual(reserve);
    expect(bar.className).not.toContain("flex-wrap");
    expect(legendNames(bar)?.className.split(" ")).toEqual(
      expect.arrayContaining(["flex-wrap", "md:flex-nowrap"])
    );
    expect(countsLine()?.className).toBe(counts.className);
  } finally {
    await act(async () => later.resolve());
  }
});

test("the row's filter panel turns Unclaimed on and the table narrows to it", async () => {
  const user = userEvent.setup();
  const held: IssueSummary["claim"] = {
    actor: { kind: "user", id: "bob" },
    at: "2026-09-10T00:00:00Z",
  };
  table([issue("CORE-1", { claim: held }), issue("CORE-2")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  await setFlag(user, "Unclaimed", "Only");
  await waitFor(() =>
    expect(screen.getByTestId("route-search").textContent).toContain("unclaimed=1")
  );
  await waitFor(() => expect(screen.queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull());
  expect(screen.getByRole("row", { name: "CORE-2 Work CORE-2" })).toBeDefined();
  expect(screen.getByRole("button", { name: "Filter by unclaimed" }).textContent).toBe(
    "UnclaimedOnly"
  );
  expect(screen.getByRole("button", { name: "Filter · 1" })).toBeDefined();
});

test("an open Unclaimed filter follows claim and registry heartbeats in either order", async () => {
  const lastSeen = Date.now() - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 60_000;
  const live = runningAgent({ session_id: "session-one", last_seen: lastSeen });
  const claimed = issue("CORE-1", {
    claim: { actor: { kind: "session", id: live.session_id }, at: "2026-09-24T06:00:00Z" },
    claim_liveness: {
      holder_state: "live",
      last_seen: new Date(lastSeen).toISOString(),
      takeable_at: null,
    },
  });
  const unclaimed = issue("CORE-2");
  const { client, registry } = table([claimed, unclaimed], "?unclaimed=1", {
    agents: Promise.resolve([live]),
  });
  const claimedRow = () => screen.queryByRole("row", { name: "CORE-1 Work CORE-1" });
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await waitFor(() => expect(registry).toHaveBeenCalled());
  expect(claimedRow()).toBeNull();

  registry.mockImplementation(statesOf([{ ...live, state: "unresponsive" }]));
  await act(() => client.refetchQueries({ queryKey: ["agent-states"] }));
  await waitFor(() => expect(claimedRow()).not.toBeNull());

  act(() => {
    client.setQueryData(projectIssuesQuery("CORE", [], true).queryKey, [
      {
        ...claimed,
        claim_liveness: {
          holder_state: "live",
          last_seen: new Date().toISOString(),
          takeable_at: null,
        },
      },
      unclaimed,
    ]);
  });
  await waitFor(() => expect(claimedRow()).toBeNull());
});

test("Claimed by draws no count beside the values the agent registry decides until it answers, and Nobody's from the first", async () => {
  const user = userEvent.setup();
  const registry = Promise.withResolvers<Agent[]>();
  const hidden: IssueSummary["claim"] = {
    actor: { kind: "session", id: "session-hidden", origin: { session_title: "Hidden holder" } },
    at: "2026-09-10T00:00:00Z",
  };
  table([issue("CORE-1"), issue("CORE-2", { claim: hidden })], "", { agents: registry.promise });
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await user.click(screen.getByRole("button", { name: /^Filter Claimed by/ }));
  const claims = () => optionNames(screen.getByRole("listbox", { name: "Claimed by options" }));
  expect(claims()).toHaveLength(3);
  expect(claims().filter((name) => /, \d+ issues?$/.test(name))).toEqual(["Nobody, 1 issue"]);
  registry.resolve([]);
  await waitFor(() => expect(claims()).toContain("Nobody or lapsed, 1 issue"));
});

async function headerOptions(user: UserEvent, header: string): Promise<string[]> {
  await user.click(screen.getByRole("button", { name: new RegExp(`^Filter ${header}`) }));
  const names = optionNames(screen.getByRole("listbox", { name: `${header} options` }));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
  return names;
}

test("with the agent registry refused, the header filters draw every count it does not decide, and none that it decides", async () => {
  const user = userEvent.setup();
  const refused = Promise.reject(new Error("agent list refused"));
  refused.catch(() => undefined);
  const running: IssueSummary["claim"] = {
    actor: { kind: "session", id: "session-running", origin: { session_title: "Running holder" } },
    at: "2026-09-10T00:00:00Z",
  };
  table(
    [
      issue("CORE-1", { assignee: "alice", priority: 1 }),
      issue("CORE-2", { assignee: "bob", priority: 2 }),
      issue("CORE-3", { assignee: "alice", claim: running, priority: 1 }),
    ],
    "?unclaimed=1",
    { agents: refused }
  );
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await screen.findByTestId("unclaimed-unchecked");
  expect(screen.queryByRole("row", { name: "CORE-3 Work CORE-3" })).toBeNull();
  expect(await headerOptions(user, "Assignee")).toEqual(["alice, 1 issue", "bob, 1 issue"]);
  expect(await headerOptions(user, "Priority")).toEqual(["P1, 1 issue", "P2, 1 issue"]);
  const claims = await headerOptions(user, "Claimed by");
  expect(claims).toHaveLength(3);
  expect(claims.filter((name) => /, \d+ issues?$/.test(name))).toEqual(["Nobody, 2 issues"]);
});

test("a later read of a refused agent list keeps the counts it does not decide, and the notice", async () => {
  const user = userEvent.setup();
  const refused = Promise.reject(new Error("agent list refused"));
  refused.catch(() => undefined);
  const held = Promise.withResolvers<Agent[]>();
  const running: IssueSummary["claim"] = {
    actor: { kind: "session", id: "session-running", origin: { session_title: "Running holder" } },
    at: "2026-09-10T00:00:00Z",
  };
  const { client, registry } = table(
    [
      issue("CORE-1", { assignee: "alice", priority: 1 }),
      issue("CORE-2", { assignee: "bob", priority: 2 }),
      issue("CORE-3", { assignee: "alice", claim: running, priority: 1 }),
    ],
    "?unclaimed=1",
    { agents: refused }
  );
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await screen.findByTestId("unclaimed-unchecked");
  expect(await headerOptions(user, "Assignee")).toEqual(["alice, 1 issue", "bob, 1 issue"]);
  registry.mockImplementation(async (sessions, roles) =>
    statesOf(await held.promise)(sessions, roles)
  );
  await act(async () => {
    void client.refetchQueries({ queryKey: ["agent-states"] });
    await Promise.resolve();
  });
  expect(registry).toHaveBeenCalledTimes(2);
  expect(await headerOptions(user, "Assignee")).toEqual(["alice, 1 issue", "bob, 1 issue"]);
  expect(await headerOptions(user, "Priority")).toEqual(["P1, 1 issue", "P2, 1 issue"]);
  expect(screen.getByTestId("unclaimed-unchecked")).toBeTruthy();
  await act(async () => {
    held.resolve([]);
    await held.promise;
  });
});

test("with Nobody or lapsed picked, no header filter draws a count while the agent registry is pending", async () => {
  const user = userEvent.setup();
  const registry = Promise.withResolvers<Agent[]>();
  const quiet: IssueSummary["claim"] = {
    actor: { kind: "session", id: "session-quiet", origin: { session_title: "Quiet holder" } },
    at: "2026-09-10T00:00:00Z",
  };
  table(
    [
      issue("CORE-1", { assignee: "alice", priority: 1 }),
      issue("CORE-2", { assignee: "bob", claim: quiet, priority: 2 }),
    ],
    "?unclaimed=1",
    { agents: registry.promise }
  );
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  for (const header of ["Assignee", "Priority", "Claimed by"]) {
    const names = await headerOptions(user, header);
    expect(names.length).toBeGreaterThan(0);
    for (const name of names) expect(name).not.toMatch(/, \d+ issues?$/);
  }
  registry.resolve([runningAgent({ session_id: "session-quiet", state: "unresponsive" })]);
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  expect(await headerOptions(user, "Assignee")).toEqual(["alice, 1 issue", "bob, 1 issue"]);
  expect(await headerOptions(user, "Priority")).toEqual(["P1, 1 issue", "P2, 1 issue"]);
  expect(await headerOptions(user, "Claimed by")).toContain("Nobody or lapsed, 2 issues");
});

test("Start next says so when every queued row selected already starts next", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockRejectedValue(new Error("Unexpected rank write"));
  restores.push(() => send.mockRestore());
  table([issue("CORE-1", { labels: ["legion"] }), issue("CORE-2", { labels: ["legion"] })]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(within(screen.getByRole("toolbar")).getByRole("button", { name: "Start next" }));
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain("already start next")
  );
  expect(send).not.toHaveBeenCalled();
});

function onLocalStorage<Name extends "getItem" | "setItem">(
  name: Name,
  replacement: (real: Storage[Name]) => Storage[Name]
): () => void {
  const real = localStorage[name];
  const descriptor = { configurable: true, writable: true };
  Object.defineProperty(localStorage, name, { ...descriptor, value: replacement(real) });
  return () => Object.defineProperty(localStorage, name, { ...descriptor, value: real });
}

test("a browser that refuses storage still renders the table and runs an action", async () => {
  const user = userEvent.setup();
  const refuse = (key: string) => {
    if (key.startsWith("dispatch.project-table.")) throw new Error("Storage refused");
  };
  const restoreRead = onLocalStorage("getItem", (read) => (key) => {
    refuse(key);
    return read(key);
  });
  const restoreWrite = onLocalStorage("setItem", (write) => (key, value) => {
    refuse(key);
    write(key, value);
  });
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-2"));
  restores.push(() => {
    restoreRead();
    restoreWrite();
    send.mockRestore();
  });
  table([
    issue("CORE-1", { labels: ["legion"], rank: "A" }),
    issue("CORE-2", { labels: ["legion"], rank: "B" }),
  ]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(within(screen.getByRole("toolbar")).getByRole("button", { name: "Start next" }));
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain("now starts next")
  );
});

function headings(): string[] {
  return [...document.querySelectorAll("tbody tr")]
    .filter((row) => row.querySelector("td[colspan]"))
    .map((row) => (row.textContent ?? "").trim());
}

test.each([
  ["the default Queue sort", ""],
  ["Created ascending", "&sort=created"],
  ["Key descending", "&sort=-key"],
])("grouped by Priority, the headings run P0, P1, P2, P3 under %s", async (_name, sort) => {
  table(
    [
      issue("CORE-1", { labels: ["legion"], priority: 0, rank: "a" }),
      issue("CORE-2", { labels: ["legion"], priority: 1, rank: "b" }),
      issue("CORE-3", { labels: ["legion"], priority: 3, rank: "c" }),
      issue("CORE-4", { labels: ["legion"], priority: 2, rank: "d" }),
    ],
    `?group=priority${sort}`
  );
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  await waitFor(() =>
    expect(headings().map((text) => text.match(/P\d/)?.[0])).toEqual(["P0", "P1", "P2", "P3"])
  );
});

test.each([
  ["the default Queue sort", ""],
  ["Created ascending", "&sort=created"],
  ["Key descending", "&sort=-key"],
])("grouped by Status, the headings run in workflow order under %s", async (_name, sort) => {
  table(
    [
      issue("CORE-1", { labels: ["legion"], status: "needs_review", rank: "a" }),
      issue("CORE-2", { labels: ["legion"], status: "todo", rank: "b" }),
      issue("CORE-3", { labels: ["legion"], status: "in_progress", rank: "c" }),
    ],
    `?group=status&nofilter=1${sort}`
  );
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  await waitFor(() =>
    expect(
      headings().map((text) =>
        ["Todo", "In progress", "Needs review"].find((name) => text.includes(name))
      )
    ).toEqual(["Todo", "In progress", "Needs review"])
  );
});

test.each([
  ["the default Queue sort", "", ["CORE-2", "CORE-4", "CORE-1", "CORE-3"]],
  ["Created ascending", "?sort=created", ["CORE-1", "CORE-2", "CORE-3", "CORE-4"]],
])(
  "a grouping picked from the toolbar orders its headings under %s",
  async (_name, search, ungrouped) => {
    const user = userEvent.setup();
    table(
      [
        issue("CORE-1", { labels: ["legion"], priority: 0, rank: "a", status: "needs_review" }),
        issue("CORE-2", { labels: ["legion"], priority: 1, rank: "b", status: "todo" }),
        issue("CORE-3", { labels: ["legion"], priority: 3, rank: "c", status: "in_progress" }),
        issue("CORE-4", { labels: ["legion"], priority: 2, rank: "d", status: "todo" }),
      ],
      search
    );
    await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
    await groupRowsBy(user, "Priority");
    await waitFor(() =>
      expect(headings().map((text) => text.match(/P\d/)?.[0])).toEqual(["P0", "P1", "P2", "P3"])
    );
    await groupRowsBy(user, "Status");
    await waitFor(() =>
      expect(
        headings().map((text) =>
          ["Todo", "In progress", "Needs review"].find((name) => text.includes(name))
        )
      ).toEqual(["Todo", "In progress", "Needs review"])
    );
    await groupRowsBy(user, "Nothing");
    await waitFor(() => expect(headings()).toEqual([]));
    await waitFor(() =>
      expect(
        [...document.querySelectorAll("[data-issue-row]")].map((row) =>
          row.getAttribute("data-issue-row")
        )
      ).toEqual(ungrouped)
    );
  }
);

// If this test fails because it is brittle, delete it.
test("resizing a column on a phone leaves the saved key and title widths alone", async () => {
  const user = userEvent.setup();
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({ sizing: { key: 200, title: 500 } })
  );
  stubScrollBoxWidth(390);
  table([issue("CORE-1")]);
  const header = await screen.findByRole("columnheader", { name: /Status/ });
  const handle = header.querySelector(".cursor-col-resize");
  if (!handle) throw new Error("The Status column has no resize edge");
  await user.pointer([
    { keys: "[MouseLeft>]", target: handle, coords: { clientX: 100 } },
    { target: document.body, coords: { clientX: 160 } },
    { keys: "[/MouseLeft]", target: document.body, coords: { clientX: 160 } },
  ]);
  await waitFor(() => {
    const saved = JSON.parse(localStorage.getItem("dispatch.project-table.CORE") ?? "{}");
    expect(saved.sizing.status).toBeGreaterThan(128);
  });
  const saved = JSON.parse(localStorage.getItem("dispatch.project-table.CORE") ?? "{}");
  expect(saved.sizing.key).toBe(200);
  expect(saved.sizing.title).toBe(500);
});

// If this test fails because it is brittle, delete it.
test("the List writes a reader's saved layout back under the same key in the same JSON", async () => {
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({
      sizing: { title: 360, name: 200, epic: 240, key: 10, status: 3000, project: 140 },
      order: ["status", "epic", "name", "key", "status", "moved"],
      visibility: {
        labels: false,
        name: false,
        epic: true,
        key: false,
        updated: true,
        advances: true,
      },
      kept: 1,
    })
  );
  table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(localStorage.getItem("dispatch.project-table.CORE")).toBe(
    '{"sizing":{"title":360},"order":["status","key"],"visibility":{"closed":false,"updated":true,"labels":false},"kept":1}'
  );
});

function stubScrollBoxWidth(width: number, edge = 2): void {
  const isBox = (element: Element) => element.getAttribute("data-testid") === "issues-table-scroll";
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return new DOMRect(0, 0, isBox(this) ? width : 100, 40);
  });
  restores.push(() => rect.mockRestore());
  for (const [name, boxWidth] of [
    ["offsetWidth", width],
    ["clientWidth", width - edge],
  ] as const) {
    const original = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get(this: HTMLElement) {
        return isBox(this) ? boxWidth : (original?.get?.call(this) ?? 0);
      },
    });
    restores.push(() => {
      if (original !== undefined) Object.defineProperty(HTMLElement.prototype, name, original);
      else Reflect.deleteProperty(HTMLElement.prototype, name);
    });
  }
}

async function headerLayout(width: number): Promise<string[]> {
  stubScrollBoxWidth(width);
  table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const head = screen.getByRole("table", { name: "Project issues table" }).querySelector("thead");
  return [...(head?.querySelectorAll("th") ?? [])].map((cell) =>
    [
      (cell.textContent ?? "").replace(/[▲▼]|Filter$/g, "") || "-",
      cell.style.width,
      cell.style.left || "-",
    ].join(" ")
  );
}

const UNPINNED_REST = [
  "Status 148px -",
  "Assignee 180px -",
  "Created by 200px -",
  "Labels 200px -",
  "Claimed by 220px -",
  "Open asks 148px -",
  "Created 148px -",
  "- 104px -",
];

// If this test fails because it is brittle, delete it.
test("the List narrows Title and unpins from the right in a 700 px box", async () => {
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({ sizing: { key: 200, title: 500 } })
  );
  expect(await headerLayout(700)).toEqual([
    "- 44px 0px",
    "Priority 140px 44px",
    "Key 200px 184px",
    "Queue 124px -",
    "Title 116px -",
    ...UNPINNED_REST,
  ]);
});

// If this test fails because it is brittle, delete it.
test("the List pins Select, Key and Title on a 390 px phone", async () => {
  expect(await headerLayout(390)).toEqual([
    "- 44px 0px",
    "Key 88px 44px",
    "Title 199.5px 132px",
    "Priority 140px -",
    "Queue 124px -",
    ...UNPINNED_REST,
  ]);
});

test("a stored desktop width reaches the List's header", async () => {
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({ sizing: { assignee: 300, status: 50 } })
  );
  const cells = await headerLayout(1400);
  expect(cells).toContain("Assignee 300px -");
  expect(cells).toContain("Status 148px -");
});

test("the Status filter counts Done once the closed issues are loaded", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1"), issue("CORE-2", { status: "done" })], "?status=done");
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  expect(screen.getByRole("option", { name: "Done, 1 issue" })).toBeDefined();
});

test("picking Done draws no header filter count until the closed issues are read", async () => {
  const user = userEvent.setup();
  const closed = Promise.withResolvers<IssueSummary[]>();
  const rows = [
    issue("CORE-1", { assignee: "alice", priority: 1 }),
    issue("CORE-2", { assignee: "bob", priority: 2 }),
    issue("CORE-3", { assignee: "alice", priority: 1, status: "done" }),
    issue("CORE-4", { assignee: "alice", priority: 1, status: "done" }),
  ];
  table(rows, "", { full: closed.promise });
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  expect(await headerOptions(user, "Assignee")).toEqual(["alice, 1 issue", "bob, 1 issue"]);
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  await user.click(screen.getByRole("option", { name: "Done, not loaded" }));
  await user.keyboard("{Escape}");
  await screen.findByText("Loading closed issues…");
  for (const header of ["Assignee", "Priority"]) {
    const names = await headerOptions(user, header);
    expect(names).toHaveLength(2);
    for (const name of names) expect(name).not.toMatch(/, \d+ issues?$/);
  }
  closed.resolve(rows);
  await screen.findByRole("row", { name: "CORE-3 Work CORE-3" });
  expect(await headerOptions(user, "Assignee")).toEqual(["alice, 3 issues", "bob, 1 issue"]);
  expect(await headerOptions(user, "Priority")).toEqual(["P1, 3 issues", "P2, 1 issue"]);
});

test.each(["bogus", "Done", "in-progress"])(
  "an unknown ?status=%s leaves the table standing, with the value in the filter",
  async (status) => {
    const user = userEvent.setup();
    table([issue("CORE-1"), issue("CORE-2")], `?status=${status}`);
    expect(await screen.findByRole("table", { name: "Project issues table" })).toBeDefined();
    expect(screen.getByRole("searchbox", { name: "Search issues" })).toBeDefined();
    await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
    expect(
      screen.getAllByRole("option", { name: new RegExp(`^${status}`) }).length
    ).toBeGreaterThan(0);
  }
);

test("Start next on a selection larger than the page asks first", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
  restores.push(() => send.mockRestore());
  const rows = [
    issue("CORE-0", { labels: ["legion"], priority: 0, rank: "000" }),
    ...Array.from({ length: 30 }, (_, index) =>
      issue(`CORE-${index + 1}`, {
        labels: ["legion"],
        priority: 1,
        rank: String(index + 1).padStart(3, "0"),
      })
    ),
  ];
  table(rows, "?f.priority=1&size=25");
  await user.click(await screen.findByRole("checkbox", { name: "Select every row on this page" }));
  await user.click(screen.getByRole("button", { name: "Select all 30 matching" }));
  await user.click(
    within(screen.getByRole("toolbar")).getByRole("button", { name: /^Start next$/ })
  );
  const asked = await screen.findByRole("dialog", { name: "Start these next?" });
  expect(asked.textContent).toContain("30 issues");
  expect(send).not.toHaveBeenCalled();
  await user.click(within(asked).getByRole("button", { name: /^Start next$/ }));
  await waitFor(() => expect(send).toHaveBeenCalled());
});

test("Clear filters restores the default view rather than loading every closed issue", async () => {
  const user = userEvent.setup();
  const { listing } = table([issue("CORE-1")], "?q=rank&status=done");
  const clear = await screen.findByRole("button", { name: "Clear filters" });
  const reads = listing.mock.calls.length;
  await user.click(clear);
  await waitFor(() =>
    expect(screen.getByTestId("route-search")?.textContent ?? "").not.toContain("nofilter")
  );
  expect(screen.getByTestId("route-search").textContent).not.toContain("status=");
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  expect(listing.mock.calls.slice(reads).filter(([options]) => options?.open !== true)).toEqual([]);
});

test("a press in the toolbar that sends the List off to read its issues keeps the toolbar, and the focus in it", async () => {
  const user = userEvent.setup();
  const open = Promise.withResolvers<IssueSummary[]>();
  table([issue("CORE-1"), issue("CORE-2", { status: "done" })], "?status=done", {
    open: open.promise,
  });
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await user.click(screen.getByRole("button", { name: "Clear filters" }));
  expect(await screen.findByRole("status", { name: "Loading issues" })).toBeDefined();
  expect(screen.queryByRole("table", { name: "Project issues table" })).toBeNull();
  expect(screen.getByRole("searchbox", { name: "Search issues" })).toBeDefined();
  expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
  const trigger = screen.getByRole("button", { name: "Filter" });
  expect(trigger).toHaveFocus();
  open.resolve([issue("CORE-1")]);
  expect(await screen.findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  expect(trigger).toHaveFocus();
});

test("a column filter press that sends the List off to read its issues leaves the focus on the toolbar", async () => {
  const user = userEvent.setup();
  const open = Promise.withResolvers<IssueSummary[]>();
  table([issue("CORE-1"), issue("CORE-2", { status: "done" })], "?status=done&status=todo", {
    open: open.promise,
    inMain: true,
  });
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  expect(await screen.findByRole("combobox", { name: "Search Status" })).toHaveFocus();
  await user.click(screen.getByRole("option", { name: /^Done/ }));
  expect(await screen.findByRole("status", { name: "Loading issues" })).toBeDefined();
  expect(screen.queryByRole("table", { name: "Project issues table" })).toBeNull();
  await afterFrameAndTasks();
  const view = within(listBar()).getByRole("button", { name: "View" });
  expect(view).toHaveFocus();
  expect(screen.getByRole("link", { name: "Inbox" })).not.toHaveFocus();
  open.resolve([issue("CORE-1")]);
  expect(await screen.findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  expect(view).toHaveFocus();
});

function rowsBehindQueueHead(count: number): IssueSummary[] {
  const queued = {
    advances: [{ id: "ship-it", inherited: false }],
    labels: ["legion"],
    priority: 1,
  };
  return [
    ...Array.from({ length: count }, (_, index) =>
      issue(`CORE-${index + 1}`, { ...queued, rank: `a${String(index + 1).padStart(3, "0")}` })
    ),
    issue(`CORE-${count + 1}`, { ...queued, rank: "B" }),
  ];
}

function firstPageBehindQueueHead() {
  const sent: { path: string; body: unknown }[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    sent.push({ path: request.path, body: request.body });
    return savedIssue(request.path.slice(request.path.lastIndexOf("/") + 1)) as never;
  });
  restores.push(() => send.mockRestore());
  const rows = rowsBehindQueueHead(200);
  const later = Promise.withResolvers<void>();
  table(
    rows,
    "?size=25",
    { whole: later.promise.then(() => rows) },
    { listing: { advances: "ship-it" } }
  );
  return { later, sent };
}

function drawnRow(key: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[${ISSUE_ROW_ATTRIBUTE}="${key}"]`);
  if (row === null) throw new Error(`No row of ${key} is drawn`);
  return row;
}

const issueRowOf = (key: string) => waitFor(() => drawnRow(key));

const rowStartNexts = () =>
  [...document.querySelectorAll(`[${ISSUE_ROW_ATTRIBUTE}] button`)].filter((button) =>
    button.textContent?.startsWith("Start next")
  );

test("no row draws Start next until every issue is in, and then the first page's head starts before the whole queue's head", async () => {
  const user = userEvent.setup();
  const { later, sent } = firstPageBehindQueueHead();
  try {
    await screen.findByText(/Loading the rest of the issues… 200 of 201 in/);
    await issueRowOf("CORE-1");
    expect(rowStartNexts()).toEqual([]);
    await act(async () => later.resolve());
    const start = await waitFor(() =>
      within(drawnRow("CORE-1")).getByRole("button", { name: "Start next" })
    );
    await user.click(start);
    await waitFor(() =>
      expect(sent).toEqual([
        { path: "/api/v1/issues/CORE-1", body: { rank: { before: "CORE-201" } } },
      ])
    );
  } finally {
    await act(async () => later.resolve());
  }
});

test("Start next from the selection bar waits for the whole read before placing the first page's head in the queue", async () => {
  const user = userEvent.setup();
  const { later, sent } = firstPageBehindQueueHead();
  try {
    await screen.findByText(/Loading the rest of the issues… 200 of 201 in/);
    const head = await issueRowOf("CORE-1");
    await user.click(within(head).getByRole("checkbox", { name: "Select CORE-1" }));
    const start = within(screen.getByRole("toolbar", { name: "Selected issues" })).getByRole(
      "button",
      { name: /^Start next/ }
    );
    await user.click(start);
    expect(sent).toEqual([]);
    expect(start).toHaveAttribute("aria-disabled", "true");
    expect(start).toHaveTextContent("once every issue is in");
    await act(async () => later.resolve());
    await waitFor(() => expect(start).not.toHaveAttribute("aria-disabled"));
    await user.click(start);
    await waitFor(() =>
      expect(sent).toEqual([
        { path: "/api/v1/issues/CORE-1", body: { rank: { before: "CORE-201" } } },
      ])
    );
  } finally {
    await act(async () => later.resolve());
  }
});

test("Start next and Next say the issues could not be loaded once the whole read fails, and are busy again on Retry", async () => {
  const user = userEvent.setup();
  const advances = [{ id: "ship-it", inherited: false }];
  const rows = Array.from({ length: 201 }, (_, index) => issue(`CORE-${index + 1}`, { advances }));
  const again = Promise.withResolvers<IssueSummary[]>();
  const { pages } = table(
    rows,
    "?size=25&page=8",
    {
      client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
      whole: Promise.reject(new Error("offline")),
    },
    { listing: { advances: "ship-it" } }
  );
  try {
    await screen.findByRole("button", { name: "Retry loading issues" });
    const mark = document.querySelector<HTMLElement>(`[${ISSUE_ROW_ATTRIBUTE}] input`);
    if (mark === null) throw new Error("No issue row is drawn");
    await user.click(mark);
    const held = [
      screen.getByRole("button", { name: /^Start next/ }),
      screen.getByRole("button", { name: "Next ›" }),
    ];
    for (const button of held) {
      expect(button).toHaveAttribute("aria-disabled", "true");
      expect(button).not.toHaveAttribute("aria-busy");
      expect(button).toHaveAccessibleDescription("Could not load issues.");
    }
    pages.mockImplementation(async (options) =>
      issuePageOf(readsWhole(options) ? await again.promise : rows, options)
    );
    await user.click(screen.getByRole("button", { name: "Retry loading issues" }));
    for (const button of held) {
      await waitFor(() => expect(button).toHaveAttribute("aria-busy", "true"));
      expect(button).not.toHaveAccessibleDescription();
    }
    await act(async () => again.resolve(rows));
    for (const button of held) {
      await waitFor(() => expect(button).not.toHaveAttribute("aria-disabled"));
    }
  } finally {
    await act(async () => again.resolve(rows));
  }
});

test("a row's Start next stays held until the list read again takes it away, and its row keeps the focus", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-2") as never);
  restores.push(() => send.mockRestore());
  const { listing } = table(
    [
      issue("CORE-1", { labels: ["legion"], rank: "B" }),
      issue("CORE-2", { labels: ["legion"], rank: "C" }),
    ],
    "",
    { inMain: true }
  );
  const row = await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const startNext = within(row).getByRole("button", { name: "Start next" });
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  act(() => startNext.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  await afterFrameAndTasks();
  expect(startNext).toHaveAttribute("aria-disabled", "true");
  expect(startNext).toHaveFocus();

  await act(async () =>
    reread.resolve([
      issue("CORE-1", { labels: ["legion"], rank: "B" }),
      issue("CORE-2", { labels: ["legion"], rank: "A" }),
    ])
  );
  const moved = () => screen.getByRole("row", { name: "CORE-2 Work CORE-2" });
  await waitFor(() =>
    expect(within(moved()).queryByRole("button", { name: "Start next" })).toBeNull()
  );
  await afterFrameAndTasks();
  expect(moved().contains(document.activeElement)).toBe(true);
  expect(screen.getByTestId("issues-table-scroll")).not.toHaveFocus();
});

test.each(["a row", "the bar of the selection"] as const)(
  "Start next of %s alone says that it starts while its write is out, and has its own words again once Dispatch refuses it",
  async (place) => {
    const user = userEvent.setup();
    const write = Promise.withResolvers<Issue>();
    const send = spyOn(api, "send").mockImplementation(() => write.promise as never);
    restores.push(() => send.mockRestore());
    table(queuedIssues(3), "", { inMain: true });
    await user.click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
    const inRow = (key: string) =>
      within(screen.getByRole("row", { name: `${key} Work ${key}` })).getByRole("button", {
        name: "Start next",
      });
    const [bar, row, otherRow] = [barStartNext(), inRow("CORE-2"), inRow("CORE-3")];
    const pressed = place === "a row" ? row : bar;
    const beside = [place === "a row" ? bar : row, otherRow];
    expect(pressed).not.toHaveAttribute("aria-busy");
    await pressHeld(user, pressed, {
      busy: { words: "Starting next…" },
      name: "Start next",
      sent: () => send.mock.calls.length,
    });
    expect(pressed).toHaveAttribute("aria-busy", "true");
    for (const held of beside) {
      expect(held).toHaveAttribute("aria-disabled", "true");
      expectWords(held, { words: "Start next" });
    }

    await act(async () =>
      write.reject(new ApiError(403, { error: "Rank refused", code: "FORBIDDEN" }))
    );
    await waitFor(() => expect(pressed).not.toHaveAttribute("aria-disabled"));
    expectWords(pressed, { words: "Start next" });
  }
);

test("a row's Start next refused after an unanswered attempt, whose list read again lands past the request deadline, is let go at that deadline, and its row keeps the focus when the read takes Start next away", async () => {
  const send = spyOn(api, "send")
    .mockImplementationOnce((request, bounds) => {
      bounds.sent?.(request);
      return Promise.reject(new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed")));
    })
    .mockRejectedValueOnce(
      new ApiError(403, { error: "Rank refused", code: "FORBIDDEN" }, undefined, undefined, true)
    );
  restores.push(() => send.mockRestore());
  const { listing } = table(
    [
      issue("CORE-1", { labels: ["legion"], rank: "B" }),
      issue("CORE-2", { labels: ["legion"], rank: "C" }),
    ],
    "",
    { inMain: true }
  );
  const row = await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const startNext = within(row).getByRole("button", { name: "Start next" });
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    act(() => startNext.focus());
    await user.keyboard("{Enter}");
    await tick(1_000);
    expect(send).toHaveBeenCalledTimes(2);
    expect(listing.mock.calls.length).toBeGreaterThan(reads);
    expect(startNext).toHaveFocus();

    await tick(REQUEST_DEADLINE_MS);
    expect(startNext, "Start next is still held past the request deadline").not.toHaveAttribute(
      "aria-disabled"
    );
    expect(startNext).toHaveFocus();

    await tick(10_000);
    await act(async () =>
      reread.resolve([
        issue("CORE-1", { labels: ["legion"], rank: "B" }),
        issue("CORE-2", { labels: ["legion"], rank: "A" }),
      ])
    );
    await tick(100);
    const moved = screen.getByRole("row", { name: "CORE-2 Work CORE-2" });
    expect(within(moved).queryByRole("button", { name: "Start next" })).toBeNull();
    expect(
      document.activeElement ===
        within(moved).getByRole("button", { name: pickNamed("Priority of CORE-2") }),
      `Focus was ${focusedName()}`
    ).toBe(true);
  } finally {
    realClock();
  }
});

test("a row's Start next refused after an unanswered attempt stays held while the list read again is out, and is free once it answers", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send")
    .mockImplementationOnce((request, bounds) => {
      bounds.sent?.(request);
      return Promise.reject(new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed")));
    })
    .mockRejectedValueOnce(
      new ApiError(403, { error: "Rank refused", code: "FORBIDDEN" }, undefined, undefined, true)
    );
  restores.push(() => send.mockRestore());
  const { listing } = table([
    issue("CORE-1", { labels: ["legion"], rank: "B" }),
    issue("CORE-2", { labels: ["legion"], rank: "C" }),
  ]);
  const row = await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const startNext = within(row).getByRole("button", { name: "Start next" });
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  act(() => startNext.focus());
  await user.keyboard("{Enter}");
  expect((await screen.findByRole("alert", {}, { timeout: 5_000 })).textContent).toContain(
    "Rank refused"
  );
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  expect(send).toHaveBeenCalledTimes(2);
  expect(startNext, "Start next was let go while the list read again is out").toHaveAttribute(
    "aria-disabled",
    "true"
  );

  await act(async () =>
    reread.resolve([
      issue("CORE-1", { labels: ["legion"], rank: "B" }),
      issue("CORE-2", { labels: ["legion"], rank: "C" }),
    ])
  );
  await waitFor(() =>
    expect(
      within(screen.getByRole("row", { name: "CORE-2 Work CORE-2" })).getByRole("button", {
        name: "Start next",
      })
    ).not.toHaveAttribute("aria-disabled")
  );
});

test("a row's Start next that Dispatch refuses is free again before the list read again answers", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockRejectedValue(
    new ApiError(403, { error: "Rank refused", code: "FORBIDDEN" })
  );
  restores.push(() => send.mockRestore());
  const { listing } = table([
    issue("CORE-1", { labels: ["legion"], rank: "B" }),
    issue("CORE-2", { labels: ["legion"], rank: "C" }),
  ]);
  const row = await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const startNext = within(row).getByRole("button", { name: "Start next" });
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  act(() => startNext.focus());
  await user.keyboard("{Enter}");
  expect((await screen.findByRole("alert")).textContent).toContain("Rank refused");
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  expect(send).toHaveBeenCalledTimes(1);
  expect(startNext).not.toHaveAttribute("aria-disabled");

  await act(async () =>
    reread.resolve([
      issue("CORE-1", { labels: ["legion"], rank: "B" }),
      issue("CORE-2", { labels: ["legion"], rank: "C" }),
    ])
  );
  expect(
    within(screen.getByRole("row", { name: "CORE-2 Work CORE-2" })).getByRole("button", {
      name: "Start next",
    })
  ).not.toHaveAttribute("aria-disabled");
});

test("offline, a row's Start next whose write landed is free again at the request deadline, and the notice says why", async () => {
  const online = onlineManager.isOnline();
  const answer = Promise.withResolvers<Issue>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  restores.push(() => send.mockRestore());
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { listing } = table(
    [
      issue("CORE-1", { labels: ["legion"], rank: "B" }),
      issue("CORE-2", { labels: ["legion"], rank: "C" }),
    ],
    "",
    { client }
  );
  const row = await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const startNext = within(row).getByRole("button", { name: "Start next" });
  const reads = listing.mock.calls.length;
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    onlineManager.setOnline(false);
    act(() => startNext.focus());
    await user.keyboard("{Enter}");
    await tick(0);
    expect(send).toHaveBeenCalledTimes(1);
    answer.resolve(savedIssue("CORE-2"));
    await tick(1_000);
    expect(
      client
        .getQueryCache()
        .findAll({ queryKey: ["issues"] })
        .some((query) => query.state.fetchStatus === "paused")
    ).toBe(true);
    expect(startNext).toHaveAttribute("aria-disabled", "true");

    await tick(REQUEST_DEADLINE_MS - 2_000);
    expect(startNext).toHaveAttribute("aria-disabled", "true");

    await tick(2_000);
    expect(startNext).not.toHaveAttribute("aria-disabled");
    expect(listing.mock.calls.length).toBe(reads);
    expect(screen.getByRole("alert").textContent).toBe(
      "CORE-2 “Work CORE-2” now starts next. Could not load issues. Dispatch could not be reached."
    );

    act(() => onlineManager.setOnline(true));
    await tick(0);
    expect(listing.mock.calls.length).toBeGreaterThan(reads);
    expect(screen.getByText("CORE-2 “Work CORE-2” now starts next.")).toHaveAttribute(
      "role",
      "status"
    );
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    onlineManager.setOnline(online);
    realClock();
  }
});

test.each(["Finish", "Dismiss"])(
  "the interrupted action's %s hands its focus to the toolbar's View menu, not the search box",
  async (press) => {
    const user = userEvent.setup();
    interruptedBy({
      id: "unfinished",
      kind: "startNext",
      project: "CORE",
      keys: ["CORE-1"],
      writes: {},
    });
    const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
    restores.push(() => send.mockRestore());
    table([issue("CORE-1")], "", { inMain: true });
    const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
    within(recovery).getByRole("button", { name: press }).focus();
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull()
    );
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: /^View/ })).toHaveFocus();
  }
);

test.each([
  ["a heading with no rows left on the page is dropped", 23, "bob"],
  ["a heading showing part of its group counts what is here", 20, "3 of 20 issues"],
])("%s", async (_name, first, expected) => {
  const assigned = (assignee: string, from: number, count: number) =>
    Array.from({ length: count }, (_, index) => issue(`CORE-${from + index}`, { assignee }));
  table([...assigned("alice", 100, first), ...assigned("bob", 200, 20)], "?group=assignee&size=25");
  await screen.findByRole("row", { name: "CORE-100 Work CORE-100" });
  const rows = [...document.querySelectorAll("tbody tr")].filter(
    (row) => row.querySelector("td[colspan]") !== null || row.hasAttribute("data-issue-row")
  );
  const isHeading = (row: Element | undefined) =>
    row !== undefined && row.querySelector("td[colspan]") !== null;
  expect(isHeading(rows.at(-1))).toBe(false);
  for (const [index, row] of rows.entries())
    if (isHeading(row)) expect(isHeading(rows[index + 1])).toBe(false);
  if (expected === "bob") expect(headings().join(" | ")).not.toContain(expected);
  else expect(headings().join(" | ")).toContain(expected);
});

test.each([
  { kind: "newEpic", writes: { create: "made-once" } },
  { kind: "newEpic", target: "CORE-9", writes: {} },
  { kind: "merge", source: "CORE-9", target: "CORE-8", writes: { reopen: "opened-once" } },
])(
  "an unfinished $kind that the browser still holds is dropped with no word, and Start next begins",
  async (kept) => {
    const user = userEvent.setup();
    const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-2") as never);
    restores.push(() => send.mockRestore());
    interruptedBy({
      ...kept,
      id: "unfinished",
      keys: ["CORE-1"],
      project: "CORE",
      startedAt: Date.now(),
    });
    table(queuedIssues(2));
    await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
    expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).queryByRole("status")
    ).toBeNull();
    await user.click(barStartNext());
    await noticeOnceDone("CORE-2 “Work CORE-2” now starts next.");
    expect(send).toHaveBeenCalledTimes(1);
  }
);

test("an action record older than a day is gone, and a new action may begin", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
  restores.push(() => send.mockRestore());
  interruptedBy({
    id: "yesterday",
    kind: "startNext",
    project: "CORE",
    keys: ["CORE-1"],
    startedAt: Date.now() - 25 * 60 * 60 * 1000,
    writes: {},
  });
  table([
    issue("CORE-1", { labels: ["legion"], rank: "b" }),
    issue("CORE-2", { labels: ["legion"], rank: "a" }),
  ]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(
    within(screen.getByRole("toolbar")).getByRole("button", { name: /^Start next$/ })
  );
  await waitFor(() => expect(send).toHaveBeenCalled());
});

test.each([
  {
    end: "retried",
    finishSends: [],
    said: "The retried changes are saved. Finish the interrupted action to complete its remaining steps.",
  },
  { end: "discarded", finishSends: ["CORE-2"], said: "The failed change was discarded." },
])(
  "the refused second move of a Start next, $end in Pending changes, is told beside the interrupted action, and Finish sends what is still missing",
  async ({ end, finishSends, said }) => {
    const user = userEvent.setup();
    const rows = queuedIssues(3);
    const ranks: Record<string, string> = { "CORE-2": "0001", "CORE-3": "0002" };
    const sent: string[] = [];
    answerIssuePatches().mockImplementation(async (key) => {
      sent.push(key);
      if (sent.length === 2) throw new ApiError(403, { code: "FORBIDDEN", error: "refused" });
      rewrite(rows, key, { rank: ranks[key] });
      return savedIssue(key);
    });
    const { client } = table(rows);
    await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
    await user.click(screen.getByRole("checkbox", { name: "Select CORE-3" }));
    await user.click(barStartNext());
    await screen.findByRole("alert");
    expect(sent).toEqual(["CORE-3", "CORE-2"]);
    const refused = writesOf(client)
      .rows()
      .find((write) => write.status === "refused");
    if (!refused) throw new Error("The second move was not refused");
    act(() => {
      if (end === "retried") writesOf(client).retry(refused.id);
      else writesOf(client).discard(refused.id);
    });
    await noticeOnceDone(said);
    const before = sent.length;
    await pressFinish(user);
    await noticeOnceDone("Finished the interrupted action.");
    expect(sent.slice(before)).toEqual([...finishSends]);
    expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
  }
);

function listedKeys(): string[] {
  return screen
    .getAllByRole("row")
    .filter((row) => row.hasAttribute("data-issue-row"))
    .map((row) => row.getAttribute("data-issue-row") ?? "");
}

const priorityRows = [
  issue("ACME-1", { priority: 0 }),
  issue("ACME-3", { priority: 2 }),
  issue("ACME-2", { parent: "ACME-1", resolved_priority: 0, priority_from: "ACME-1" }),
];

test("the List sorts an inherited P0 with its own P0s, above P2", async () => {
  table(priorityRows, "?sort=priority,key");
  await screen.findByRole("row", { name: "ACME-2 Work ACME-2" });
  expect(listedKeys(), "List sorted by Priority").toEqual(["ACME-1", "ACME-2", "ACME-3"]);
});

function sizeVirtualRows(linePx = 64): void {
  const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return this.dataset.index === undefined ? (descriptor?.get?.call(this) ?? 0) : linePx;
    },
  });
  restores.push(() => {
    if (descriptor) Object.defineProperty(HTMLElement.prototype, "offsetHeight", descriptor);
    else Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
  });
}

function scrollListBoxTo(box: HTMLElement, top: number): void {
  act(() => {
    box.scrollTop = top;
    box.dispatchEvent(new Event("scroll"));
  });
}

const sortedPicks = (["Unset", "P3"] as const).flatMap((picked) =>
  (
    [
      ["lands with Dispatch's answer", "answer"],
      ["lands with no answer, drawn by the read the landing starts", "unanswered"],
      ["may have been made, drawn by the read after it", "stopped"],
    ] as const
  ).map(([words, ending]) => [picked, words, ending] as const)
);

test.each([
  ...sortedPicks.map((row) => [...row, "in sight"] as const),
  ["Unset", "lands with Dispatch's answer", "answer", "scrolled away"] as const,
  ["Unset", "lands with Dispatch's answer", "answer", "reader left"] as const,
])(
  "in the List sorted by priority, a pick of %s on the first row that %s (%s) recovers focus with the trigger %s",
  async (picked, _ending, ending, sight) => {
    sizeVirtualRows();
    jest.useFakeTimers();
    try {
      const save = Promise.withResolvers<Issue>();
      const down = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
      const patchIssue = answerIssuePatches().mockImplementation(() =>
        ending === "stopped" ? Promise.reject(down) : save.promise
      );
      restores.push(() => patchIssue.mockRestore());
      const rows = [
        issue("CORE-1", { priority: 1 }),
        ...Array.from({ length: 40 }, (_, index) => issue(`CORE-${index + 2}`, { priority: 2 })),
      ];
      const { client } = table(rows, "?sort=priority,key", { inMain: true });
      const user = userOnFakeClock();
      await tick(100);
      const box = tableBox();
      if (box === null) throw new Error("The List drew no box for its rows");
      const originalScrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
      restores.push(() => {
        if (originalScrollY === undefined) Reflect.deleteProperty(window, "scrollY");
        else Object.defineProperty(window, "scrollY", originalScrollY);
      });
      Object.defineProperty(box, "scrollHeight", { configurable: true, value: rows.length * 64 });
      const scrolledTo: number[] = [];
      const scrollToSpy = spyOn(box, "scrollTo").mockImplementation(
        (options?: ScrollToOptions | number, y?: number) => {
          const top = typeof options === "number" ? y : options?.top;
          if (top !== undefined) scrolledTo.push(top);
        }
      );
      restores.push(() => scrollToSpy.mockRestore());
      expect(listedKeys()[0]).toBe("CORE-1");
      const priority = (key: string) =>
        within(screen.getByRole("row", { name: `${key} Work ${key}` })).getByRole("button", {
          name: pickNamed(`Priority of ${key}`),
        });
      const trigger = priority("CORE-1");
      const triggerBox = spyOn(trigger, "getBoundingClientRect").mockReturnValue(
        new DOMRect(0, 100, 100, 40)
      );
      restores.push(() => triggerBox.mockRestore());
      act(() => priority("CORE-1").focus());
      await user.keyboard("{Enter}");
      await user.keyboard(picked);
      if (picked === "Unset") await user.keyboard("{Enter}");
      const elsewhere = screen.getByRole("link", { name: "Inbox" });
      if (sight === "scrolled away") {
        Object.defineProperty(window, "scrollY", {
          configurable: true,
          value: 900,
          writable: true,
        });
        triggerBox.mockReturnValue(new DOMRect(0, -800, 100, 40));
        act(() => void document.dispatchEvent(new Event("scroll")));
        await tick(100);
        expect(trigger).toHaveFocus();
      } else if (sight === "reader left") {
        act(() => elsewhere.focus());
      }
      const scrolls: unknown[] = [];
      const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
      restores.push(stopWatching);
      const priorScrolls = scrolledTo.length;
      const moves = watchMoves();
      restores.push(moves.restore);
      const level = picked === "Unset" ? null : 3;
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: level }, expect.anything());
      rows[0] = issue("CORE-1", level === null ? {} : { priority: level });
      if (ending === "stopped") {
        await stopTheLateWrite(client);
      } else {
        await tick(2_000);
        await act(async () => {
          if (ending === "answer") {
            save.resolve({ ...savedIssue("CORE-1"), priority: level, resolved_priority: level });
          } else save.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" }));
        });
        await tick(1_000);
      }
      expect(screen.queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull();
      if (sight === "scrolled away") {
        const section = screen.getByRole("region", { name: "Project issues" });
        expect(section).toHaveFocus();
        expect(moves.focused.at(-1)).toEqual({
          options: { preventScroll: true },
          target: section,
        });
        expect(scrolledTo.slice(priorScrolls)).toEqual([]);
        expect(scrolls).toEqual([]);
        const writes = patchIssue.mock.calls.length;
        await user.keyboard("{Enter} ");
        expect(section).toHaveFocus();
        expect(patchIssue).toHaveBeenCalledTimes(writes);
        await user.tab();
        expect(
          within(section).getByRole("group", { name: "Issues by status" }).querySelector("button")
        ).toHaveFocus();
        return;
      }
      if (sight === "reader left") {
        expect(elsewhere).toHaveFocus();
        expect(scrolledTo.slice(priorScrolls)).toEqual([]);
        return;
      }
      const end = rows.length * 64 - 600;
      scrollListBoxTo(box, end);
      await tick(100);
      expect(document.activeElement === priority("CORE-1"), `Focus was ${focusedName()}`).toBe(
        true
      );
      expect(scrolledTo.at(-1)).toBe(end);
    } finally {
      realClock();
    }
  }
);

async function longSortedList() {
  const rows = [
    issue("CORE-1", { priority: 1 }),
    ...Array.from({ length: 40 }, (_, index) => issue(`CORE-${index + 2}`, { priority: 2 })),
  ];
  const { client } = table(rows, "?sort=priority,key&size=100", { inMain: true });
  await tick(100);
  const box = tableBox();
  if (box === null) throw new Error("The List drew no box for its rows");
  Object.defineProperty(box, "scrollHeight", { configurable: true, value: rows.length * 64 });
  const scrolledTo: number[] = [];
  const scrollToSpy = spyOn(box, "scrollTo").mockImplementation(
    (options?: ScrollToOptions | number, y?: number) => {
      const top = typeof options === "number" ? y : options?.top;
      if (top !== undefined) scrolledTo.push(top);
    }
  );
  restores.push(() => scrollToSpy.mockRestore());
  const priority = () =>
    within(screen.getByRole("row", { name: "CORE-1 Work CORE-1" })).getByRole("button", {
      name: pickNamed("Priority of CORE-1"),
    });
  return { box, client, end: rows.length * 64 - 600, priority, rows, scrolledTo };
}

test("in the List sorted by priority, a pick that Dispatch refuses with the list closed takes the focus back with its row, and another person's change after it does not", async () => {
  sizeVirtualRows();
  jest.useFakeTimers();
  try {
    const save = Promise.withResolvers<Issue>();
    const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
    restores.push(() => patchIssue.mockRestore());
    const { box, client, end, priority, rows, scrolledTo } = await longSortedList();
    const user = userOnFakeClock();
    act(() => priority().focus());
    await user.keyboard("{Enter}3");
    await tick(100);
    scrollListBoxTo(box, end);
    await tick(100);
    const picked = priority();
    expect(document.activeElement === picked, `Focus was ${focusedName()}`).toBe(true);
    scrolledTo.length = 0;
    await act(async () => {
      save.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-1 is closed" }));
    });
    await tick(1_000);
    expect(picked).not.toBeInTheDocument();
    expect(scrolledTo.at(-1), "Where the List scrolled to").toBe(0);
    scrollListBoxTo(box, 0);
    await tick(100);
    expect(document.activeElement === priority(), `Focus was ${focusedName()}`).toBe(true);
    scrolledTo.length = 0;
    rows[0] = issue("CORE-1", { priority: 3 });
    await act(() => client.invalidateQueries());
    await tick(1_000);
    expect(scrolledTo, "Where the List scrolled to").toEqual([]);
  } finally {
    realClock();
  }
});

// If this test fails because it is brittle, delete it.
test("a scoped table lists the issues the server answers for the priority, over every project, its first page while its whole read is out", async () => {
  const { listing, pages } = table(
    [
      issue("CORE-1"),
      issue("CORE-2", { advances: [{ id: "PRI-7", inherited: false }] }),
      issue("OPS-3", { advances: [{ id: "PRI-7", inherited: true }] }),
    ],
    "",
    { client: appQueryClient() },
    {
      listing: { advances: "PRI-7" },
      priorityTitles: new Map([["PRI-7", "Ship it"]]),
      stateKey: "w",
    }
  );
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  expect(listedKeys().sort()).toEqual(["CORE-2", "OPS-3"]);
  expect(screen.queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull();
  expect(pageRequests(pages)).toEqual({
    first: [{ advances: ["PRI-7"], open: true, limit: 200, offset: 0 }],
    whole: [{ advances: ["PRI-7"], open: true, limit: 250, offset: 0 }],
  });
  expect(listing).not.toHaveBeenCalled();
  expect(screen.getByRole("table", { name: "Priority issues table" })).toBeDefined();
  expect(screen.queryByRole("table", { name: "Project issues table" })).toBeNull();
  expect(localStorage.getItem("dispatch.project-table.priority-work")).toBe(
    '{"sizing":{},"order":[],"visibility":{"closed":false,"updated":false,"project":false,"advances":false}}'
  );
  expect(localStorage.getItem("dispatch.project-table.priority:PRI-7")).toBeNull();
});

test("a stateKey puts the table's own view under its prefix, and none keeps the bare keys", async () => {
  const user = userEvent.setup();
  const { view } = table([issue("CORE-1", { title: "Sextant" })], "", undefined, {
    stateKey: "advances",
  });
  await user.type(await screen.findByRole("searchbox", { name: "Search issues" }), "sextant");
  await waitFor(() =>
    expect(screen.getByTestId("route-search").textContent).toContain("advances.q=sextant")
  );
  expect(screen.getByTestId("route-search").textContent).not.toContain("&q=");
  view.unmount();
  table([issue("CORE-2", { title: "Astrolabe" })]);
  await user.type(await screen.findByRole("searchbox", { name: "Search issues" }), "astrolabe");
  await waitFor(() =>
    expect(screen.getByTestId("route-search").textContent).toContain("q=astrolabe")
  );
  expect(screen.getByTestId("route-search").textContent).not.toContain("advances.");
});

test("the narrowing row shows the picked issues alone, and its remove gives the table back", async () => {
  const user = userEvent.setup();
  table(
    [issue("CORE-1"), issue("CORE-2"), issue("CORE-3")],
    "?only=CORE-1,CORE-3&onlyLabel=Finished+last+week&nofilter=1"
  );
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-3"]);
  const row = within(await filterPanel(user)).getByRole("button", {
    name: "Remove Showing: Finished last week filter",
  });
  expect(row.textContent).toContain("Finished last week");
  expect(row.textContent).toContain("2 of 2 issues");
  await user.click(row);
  await waitFor(() => expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-2", "CORE-3"]));
  expect(screen.getByTestId("route-search").textContent).not.toContain("only=");
  expect(screen.queryByRole("button", { name: /^Remove Showing: / })).toBeNull();
});

test("the narrowing row counts the picked issues only once the table has loaded them", async () => {
  const user = userEvent.setup();
  const picked = "?only=CORE-1,CORE-3&onlyLabel=Finished+last+week&nofilter=1";
  const count = async () => {
    const row = within(await filterPanel(user)).getByRole("button", {
      name: "Remove Showing: Finished last week filter",
    });
    expect(row.textContent).toContain("ShowingFinished last week");
    return row.textContent?.match(/\d+ of \d+ issues?/)?.[0];
  };
  const open = Promise.withResolvers<IssueSummary[]>();
  const full = Promise.withResolvers<IssueSummary[]>();
  const { view } = table([], picked, { full: full.promise, open: open.promise });
  expect(await screen.findByRole("status", { name: "Loading issues" })).toBeDefined();
  expect(await count()).toBeUndefined();
  open.resolve([issue("CORE-1"), issue("CORE-2")]);
  await screen.findByText("Loading closed issues…");
  expect(await count()).toBeUndefined();
  full.resolve([issue("CORE-1"), issue("CORE-2"), issue("CORE-3", { status: "done" })]);
  await waitFor(async () => expect(await count()).toBe("2 of 2 issues"));
  view.unmount();

  const failing = Promise.withResolvers<IssueSummary[]>();
  table([], picked, {
    full: Promise.withResolvers<IssueSummary[]>().promise,
    open: failing.promise,
  });
  failing.reject(new Error("the listing is down"));
  expect(await screen.findByRole("button", { name: "Retry loading issues" })).toBeDefined();
  expect(await count()).toBeUndefined();
});

test("a column filter is a row of the Filter panel, counted by the trigger, while its column is hidden", async () => {
  const user = userEvent.setup();
  table(
    [
      issue("CORE-1", { labels: ["frontend"] }),
      issue("CORE-2", { labels: ["backend"] }),
      issue("CORE-3", { labels: ["frontend"] }),
    ],
    "?label=frontend"
  );
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-3"]);
  const chip = async () =>
    within(await filterPanel(user)).getByRole("button", { name: "Remove Label: frontend filter" });
  expect(
    within(await filterPanel(user)).getAllByRole("button", { name: /^Remove .* filter$/ }).length
  ).toBe(1);
  expect(await chip()).toBeDefined();
  expect(screen.getByRole("button", { name: "Filter · 1" })).toBeDefined();

  await user.click(screen.getByRole("button", { name: "Columns" }));
  await user.click(screen.getByRole("checkbox", { name: "Labels" }));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("button", { name: /^Filter Labels/ })).toBeNull());
  expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-3"]);
  expect(screen.getByRole("button", { name: "Filter · 1" })).toBeDefined();
  await user.click(await chip());
  await waitFor(() => expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-2", "CORE-3"]));
  expect(screen.getByTestId("route-search").textContent).not.toContain("label=");
  expect(screen.getByRole("button", { name: "Filter" })).toBeDefined();
});

test("the open statuses draw no row, and taking the Status row off goes back to them", async () => {
  const user = userEvent.setup();
  const { listing } = table([issue("CORE-1"), issue("CORE-2", { status: "done" })], "?status=done");
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const chip = within(await filterPanel(user)).getByRole("button", {
    name: "Remove Status: Done filter",
  });
  const reads = listing.mock.calls.length;
  await user.click(chip);
  await waitFor(() =>
    expect(screen.getByTestId("route-search").textContent).not.toContain("status=")
  );
  expect(screen.getByTestId("route-search").textContent).not.toContain("nofilter");
  expect(screen.queryByRole("button", { name: /^Remove Status: / })).toBeNull();
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  expect(listing.mock.calls.slice(reads).filter(([options]) => options?.open !== true)).toEqual([]);
});

test("a project's table offers none of the listing columns", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1")]);
  const list = await screen.findByRole("table", { name: "Project issues table" });
  await within(list).findByRole("row", { name: "CORE-1 Work CORE-1" });
  const headers = within(list)
    .getAllByRole("columnheader")
    .map((header) => header.textContent ?? "");
  for (const name of ["Project", "Advances", "Moved there", "Reason"])
    expect(headers.some((text) => text.startsWith(name))).toBe(false);
  expect(headers.some((text) => text.startsWith("Updated"))).toBe(false);
  await user.click(screen.getByRole("button", { name: "Columns" }));
  expect(screen.getByRole("checkbox", { name: "Updated" })).not.toBeChecked();
  for (const name of ["Project", "Advances", "Moved there", "Reason"])
    expect(screen.queryByRole("checkbox", { name })).toBeNull();
});

test("a priority's work table offers Project and, given the titles, Advances, and never Moved there or Reason", async () => {
  const user = userEvent.setup();
  table(
    [
      issue("CORE-1", {
        advances: [
          { id: "ship-it", inherited: false },
          { id: "keep-it", inherited: true },
        ],
      }),
    ],
    "",
    undefined,
    {
      listing: { advances: "ship-it" },
      priorityTitles: new Map([
        ["ship-it", "Ship it everywhere"],
        ["keep-it", "Keep it running"],
      ]),
      stateKey: "w",
    }
  );
  const list = await screen.findByRole("table", { name: "Priority issues table" });
  await within(list).findByRole("row", { name: "CORE-1 Work CORE-1" });
  const headers = () =>
    within(list)
      .getAllByRole("columnheader")
      .map((header) => header.textContent ?? "");
  await user.click(screen.getByRole("button", { name: "Columns" }));
  for (const name of ["Project", "Advances"])
    expect(screen.getByRole("checkbox", { name })).not.toBeChecked();
  for (const name of ["Moved there", "Reason"])
    expect(screen.queryByRole("checkbox", { name })).toBeNull();
  await user.click(screen.getByRole("checkbox", { name: "Project" }));
  await user.click(screen.getByRole("checkbox", { name: "Advances" }));
  await waitFor(() => expect(headers()).toContain("Advances"));
  for (const name of ["Moved there", "Reason"])
    expect(headers().some((text) => text.startsWith(name))).toBe(false);
  expect(within(list).queryByRole("button", { name: "Filter Project" })).toBeNull();
  const row = within(list).getByRole("row", { name: "CORE-1 Work CORE-1" });
  const cells = within(row).getAllByRole("cell");
  expect(cells[headers().indexOf("Project")]?.textContent).toBe("CORE");
  const chips = within(cells[headers().indexOf("Advances")] as HTMLElement).getAllByRole("link");
  expect(
    chips.map((link) => ({
      drawn: [...link.children].map((part) => part.textContent),
      href: link.getAttribute("href"),
      name: link.getAttribute("aria-label"),
      title: link.getAttribute("title"),
    }))
  ).toEqual([
    {
      drawn: ["#1", "Ship it everywhere"],
      href: "/priorities/ship-it",
      name: "#1 Ship it everywhere",
      title: "Ship it everywhere",
    },
    {
      drawn: ["#2", "Keep it running"],
      href: "/priorities/keep-it",
      name: "#2 Keep it running, inherited",
      title: "Keep it running, inherited from an issue above",
    },
  ]);
});

test("a priority's work table given no titles offers no Advances column", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1", { advances: [{ id: "ship-it", inherited: false }] })], "", undefined, {
    listing: { advances: "ship-it" },
    stateKey: "w",
  });
  const list = await screen.findByRole("table", { name: "Priority issues table" });
  await within(list).findByRole("row", { name: "CORE-1 Work CORE-1" });
  await user.click(screen.getByRole("button", { name: "Columns" }));
  expect(screen.getByRole("checkbox", { name: "Project" })).toBeDefined();
  for (const name of ["Advances", "Moved there", "Reason"])
    expect(screen.queryByRole("checkbox", { name })).toBeNull();
});

test("a listing that names its statuses is read with them alone, never with every closed issue", async () => {
  const { listing } = table([issue("CORE-1")], "?k.status=done", undefined, {
    listing: { advances: "any", statuses: ["backlog", "icebox"], moved: true },
    stateKey: "k",
  });
  await screen.findByRole("table", { name: "Priority issues table" });
  expect(listing).toHaveBeenCalledWith({
    advances: ["any"],
    status: ["backlog", "icebox"],
    moved: true,
    open: true,
  });
  expect(listing.mock.calls.every(([options]) => options?.status !== undefined)).toBe(true);
  expect(screen.queryByText("Loading closed issues…")).toBeNull();
});

async function noticeOnceDone(text: string, region = "Project issues") {
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: region })).getByRole("status").textContent
    ).toContain(text)
  );
}

type PatchSent = readonly [route: "PATCH", key: string, body: unknown];

const ALICES_ACTION = "dispatch.project-table.CORE:alice";

function interruptedBy(action: object) {
  localStorage.setItem(ALICES_ACTION, JSON.stringify({ action }));
}

function interruptedAction(): TableAction | undefined {
  return JSON.parse(localStorage.getItem(ALICES_ACTION) ?? "{}").action;
}

async function pressFinish(user: UserEvent) {
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
}

function rewrite(rows: IssueSummary[], key: string, fields: Partial<IssueSummary>) {
  const at = rows.findIndex((row) => row.key === key);
  const row = rows[at];
  if (row !== undefined) rows[at] = { ...row, ...fields };
}

function refusedWrites(client: QueryClient): string[] {
  return writesOf(client)
    .rows()
    .flatMap((write) => (write.status === "refused" ? [write.label] : []));
}

test("an interrupted Start next is neither shown to another person nor in the way of their own, and stays for the person who began it", async () => {
  const user = userEvent.setup();
  const begun = () => [
    issue("CORE-1", { labels: ["legion"], rank: "A" }),
    issue("CORE-2", { labels: ["legion"], rank: "B" }),
    issue("CORE-3", { labels: ["legion"], rank: "C" }),
  ];
  const steps: PatchSent[] = [
    ["PATCH", "CORE-3", { rank: { before: "CORE-1" } }],
    ["PATCH", "CORE-2", { rank: { before: "CORE-3" } }],
  ];
  const begin = async () => {
    for (const key of ["CORE-2", "CORE-3"]) {
      await user.click(await screen.findByRole("checkbox", { name: `Select ${key}` }));
    }
    await user.click(
      within(screen.getByRole("toolbar")).getByRole("button", { name: "Start next" })
    );
  };
  const answered = () => {
    const sent: PatchSent[] = [];
    answerIssuePatches().mockImplementation(async (key, input) => {
      sent.push(["PATCH", key, input]);
      return savedIssue(key);
    });
    return sent;
  };
  const unanswered = answerIssuePatches().mockReturnValue(Promise.withResolvers<never>().promise);
  const alices = table(begun());
  await begin();
  await waitFor(() => expect(unanswered).toHaveBeenCalledTimes(1));
  alices.view.unmount();
  alices.client.clear();
  window.sessionStorage.clear();

  const bobSent = answered();
  const bobs = table(begun(), "", { login: "bob" });
  await screen.findByRole("table", { name: "Project issues table" });
  expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
  await begin();
  await waitFor(() => expect(bobSent).toEqual(steps));
  expect(screen.queryByRole("alert")).toBeNull();
  bobs.view.unmount();
  bobs.client.clear();

  const aliceSent = answered();
  table(begun());
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(aliceSent).toEqual(steps);
  expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
});

test("an action record that names no person is shown to nobody", async () => {
  const action = { id: "begun", kind: "startNext", project: "CORE", keys: ["CORE-3"], writes: {} };
  localStorage.setItem("dispatch.project-table.CORE", JSON.stringify({ action }));
  table([issue("CORE-3")]);
  await screen.findByRole("row", { name: "CORE-3 Work CORE-3" });
  expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
});

const pressWithEnter = async (user: UserEvent, control: HTMLElement) => {
  act(() => control.focus());
  await user.keyboard("{Enter}");
};

async function startNextSavedBefore(
  order: "before" | "after",
  refused: "getMyState" | "listProjects",
  page?: ReactNode
) {
  const user = userEvent.setup();
  restores.push(emulateChromiumFocusFixup());
  const list = Promise.withResolvers<IssueSummary[]>();
  const patch = answerIssuePatches();
  const rows = [
    issue("CORE-3", { status: "in_progress" }),
    issue("CORE-5", { labels: ["legion"], rank: "a" }),
    issue("CORE-4", { labels: ["legion"], rank: "b" }),
  ];
  const { listing } = table(rows, "", { client: appQueryClient(), inMain: true, page });
  patch.mockImplementation(async () => {
    await frameAndTasks();
    await frameAndTasks();
    if (order === "before") listing.mockReturnValue(list.promise);
    throw new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
  });
  const reads = spyOn(api, refused);
  await screen.findByRole("table", { name: "Project issues table" });
  const read = Promise.withResolvers<never>();
  reads.mockClear();
  reads.mockReturnValue(read.promise);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-4" }));
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  await pressWithEnter(user, within(bar).getByRole("button", { name: "Start next" }));
  await waitFor(() => expect(patch).toHaveBeenCalled());
  await waitFor(() => expect(reads).toHaveBeenCalled());
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  expect(focusedName()).not.toBe("the body");
  await act(async () => read.reject(new ApiError(403, { error: "not yours" })));
  await waitFor(() =>
    expect(screen.queryByRole("table", { name: "Project issues table" })).not.toBeInTheDocument()
  );
  await afterFrameAndTasks();
}

test.each(["before", "after"] as const)(
  "Start next, saved before, hands the focus to the error's place when Dispatch refuses the reader's marks %s it answers the list",
  async (order) => {
    await startNextSavedBefore(order, "getMyState");
    await screen.findByText("Could not load issues.");
    expectReplaced("Could not load issues.");
  }
);

test("on the project's page, Start next, saved before, hands the focus to the error's place when Dispatch refuses the projects read after it", async () => {
  const project = {
    created_at: "2026-09-10T00:00:00Z",
    gated_steps: [],
    key: "CORE",
    name: "Core",
    open_asks: 0,
    proven_sessions: false,
  };
  const projects = spyOn(api, "listProjects").mockResolvedValue([project]);
  const sources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
  answerRequests(
    http.get("/api/v2/issues", () => Response.json({ items: [], limit: 1, offset: 0, total: 0 }))
  );
  restores.push(
    () => projects.mockRestore(),
    () => sources.mockRestore()
  );
  await startNextSavedBefore("before", "listProjects", <ProjectPage />);
  await screen.findByText("Could not load this project.");
  expectReplaced("Could not load this project.");
});

test("Finish of a start next whose rank write was refused sends it again, with no question", async () => {
  const user = userEvent.setup();
  const rows = [
    issue("CORE-2", { labels: ["legion"], rank: "b" }),
    issue("CORE-3", { labels: ["legion"], rank: "a" }),
  ];
  const sent: PatchSent[] = [];
  let refuse = true;
  answerIssuePatches().mockImplementation(async (key, input) => {
    sent.push(["PATCH", key, input]);
    if (refuse) {
      refuse = false;
      throw new ApiError(400, { code: "REFUSED_ONCE", error: "refused once" });
    }
    rewrite(rows, key, { rank: "0" });
    return savedIssue(key);
  });
  const { client } = table(rows);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(
    within(screen.getByRole("toolbar")).getByRole("button", { name: /^Start next$/ })
  );
  await screen.findByRole("alert");
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([["PATCH", "CORE-2", { rank: { before: "CORE-3" } }]]);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(refusedWrites(client)).toEqual([]);
});

test("Finish sends each refused write of its action again", async () => {
  const user = userEvent.setup();
  const rows = ["CORE-3", "CORE-1", "CORE-2"].map((key, at) =>
    issue(key, { labels: ["legion"], rank: `a${at}` })
  );
  let refuse = true;
  const patches = answerIssuePatches().mockImplementation(async (key) => {
    if (refuse) throw new ApiError(400, { code: "REFUSED_ONCE", error: "refused once" });
    rewrite(rows, key, { rank: `0-${key}` });
    return savedIssue(key);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const writes: Record<string, string> = {};
  for (const [key, before] of [
    ["CORE-2", "CORE-3"],
    ["CORE-1", "CORE-2"],
  ] as const) {
    const write = newSendKey();
    writes[key] = write;
    const sent = writesOf(client).run({
      detail: null,
      key: write,
      kind: plainWrite,
      label: `Update ${key} from the issues table`,
      presentation: "indicator",
      request: issuePatchRequest(key, { rank: { before } }),
      target: `issue:${key}`,
    });
    await expect(sent).rejects.toThrow("refused once");
  }
  expect(refusedWrites(client)).toHaveLength(2);
  interruptedBy({
    id: "both",
    keys: ["CORE-1", "CORE-2"],
    kind: "startNext",
    project: "CORE",
    startedAt: Date.now(),
    writes,
  });
  table(rows, "", { client });
  refuse = false;
  patches.mockClear();
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(patches.mock.calls.map(([key]) => key)).toEqual(["CORE-2", "CORE-1"]);
  expect(refusedWrites(client)).toEqual([]);
});

test("a Finish whose table leaves the page while it reads the list writes nothing over a newer interrupted action", async () => {
  const user = userEvent.setup();
  const interrupted = (id: string, key: string) => ({
    id,
    keys: [key],
    kind: "startNext",
    project: "CORE",
    startedAt: Date.now(),
    writes: {},
  });
  const patches = answerIssuePatches();
  interruptedBy(interrupted("first", "CORE-3"));
  const rows = queuedIssues(3);
  const { listing, view } = table(rows);
  await screen.findByRole("region", { name: "Interrupted table action" });
  const read = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => read.promise);
  await pressFinish(user);
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  view.unmount();
  const newer = interrupted("second", "CORE-2");
  interruptedBy(newer);
  await act(async () => read.resolve(rows));
  await afterFrameAndTasks();
  expect(interruptedAction()).toMatchObject(newer);
  expect(patches).not.toHaveBeenCalled();
});

test("a page that fails while Finish reads the whole list ends Finish in an error with no write but the retry, and Finish again sends the rest", async () => {
  const user = userEvent.setup();
  const rows = rowsBehindQueueHead(250);
  const sent: PatchSent[] = [];
  let refuse = true;
  answerIssuePatches().mockImplementation(async (key, input) => {
    sent.push(["PATCH", key, input]);
    if (refuse) {
      refuse = false;
      throw new ApiError(400, { code: "REFUSED_ONCE", error: "refused once" });
    }
    rewrite(rows, key, { rank: `A-${key}` });
    return savedIssue(key);
  });
  const { client, pages } = table(rows, "?size=25", undefined, {
    listing: { advances: "ship-it" },
  });
  await screen.findByRole("group", { name: "Issues by status" });
  for (const key of ["CORE-1", "CORE-2"])
    await user.click(await screen.findByRole("checkbox", { name: `Select ${key}` }));
  await user.click(
    within(screen.getByRole("toolbar", { name: "Selected issues" })).getByRole("button", {
      name: /^Start next$/,
    })
  );
  await screen.findByRole("alert");
  const refused: PatchSent = ["PATCH", "CORE-2", { rank: { before: "CORE-251" } }];
  expect(sent).toEqual([refused]);

  let unread = true;
  pages.mockImplementation(async (options) => {
    if (unread && !options.open && options.offset > 0)
      throw new ApiError(500, { error: "Dispatch could not read it" });
    return issuePageOf(rows, options);
  });
  await pressFinish(user);
  await waitFor(() =>
    expect(screen.getByRole("alert").textContent).toBe("Dispatch could not read it")
  );
  await screen.findByRole("region", { name: "Interrupted table action" });
  expect(sent).toEqual([refused, refused]);
  expect(refusedWrites(client)).toEqual([]);

  unread = false;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.", "Priority issues");
  expect(sent).toEqual([refused, refused, ["PATCH", "CORE-1", { rank: { before: "CORE-2" } }]]);
  await waitFor(() =>
    expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull()
  );
});

const REGISTRY_OPENS = [
  "Priority",
  "Queue",
  "Key",
  "Title",
  "Status",
  "Assignee",
  "Created by",
  "Labels",
  "Claimed by",
  "Open asks",
  "Created",
];

const ticked = (name: string) =>
  screen.getByRole("checkbox", { name }).getAttribute("aria-checked") === "true";

test("a table given the columns it opens with shows those alone, with the row's checkbox, and offers every other one unticked", async () => {
  const user = userEvent.setup();
  table(
    [issue("CORE-1", { advances: [{ id: "ship-it", inherited: false }], status: "backlog" })],
    "",
    undefined,
    {
      layout: {
        key: "backlog",
        opens: ["key", "title", "status", "claim", "updated", "project", "moved"],
      },
      listing: { advances: "ship-it", moved: true },
      priorityTitles: new Map([["ship-it", "Ship it everywhere"]]),
      stateKey: "k",
    }
  );
  const list = await screen.findByRole("table", { name: "Priority issues table" });
  const row = await within(list).findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(within(row).getByRole("checkbox", { name: "Select CORE-1" })).toBeDefined();
  await user.click(screen.getByRole("button", { name: "Columns" }));
  const opened = ["Key", "Title", "Status", "Claimed by", "Updated", "Project", "Moved there"];
  for (const name of opened)
    expect({ name, ticked: ticked(name) }).toEqual({
      name,
      ticked: true,
    });
  const others = REGISTRY_OPENS.filter((name) => !opened.includes(name));
  for (const name of [...others, "Advances"])
    expect({ name, ticked: ticked(name) }).toEqual({
      name,
      ticked: false,
    });
  expect(screen.queryByRole("checkbox", { name: "Reason" })).toBeNull();
  await user.click(screen.getByRole("checkbox", { name: "Advances" }));
  await waitFor(() =>
    expect(
      within(list)
        .getAllByRole("columnheader")
        .some((header) => header.textContent?.startsWith("Advances"))
    ).toBe(true)
  );
});

test("a project's table, given no layout, opens with every registry column but Updated", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1")]);
  const list = await screen.findByRole("table", { name: "Project issues table" });
  const row = await within(list).findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(within(row).getByRole("checkbox", { name: "Select CORE-1" })).toBeDefined();
  await user.click(screen.getByRole("button", { name: "Columns" }));
  for (const name of REGISTRY_OPENS)
    expect({ name, ticked: ticked(name) }).toEqual({
      name,
      ticked: true,
    });
  expect(ticked("Updated")).toBe(false);
});

test("the widths a layout names reach the layout it builds, over the registry's and the listing columns'", () => {
  const built = issueTableLayout(["project", "moved"], ["key", "title", "moved"], {
    claim: { min: 112, size: 112 },
    moved: { min: 104, size: 120 },
  });
  expect([built.sizes?.claim, built.minimums?.claim]).toEqual([112, 112]);
  expect([built.sizes?.moved, built.minimums?.moved]).toEqual([120, 104]);
  expect([built.sizes?.status, built.minimums?.status]).toEqual([
    ISSUE_TABLE_COLUMNS.sizes?.status,
    ISSUE_TABLE_COLUMNS.minimums?.status,
  ]);
  expect([built.sizes?.project, built.minimums?.project]).toEqual([120, 96]);
});

test("a layout's Title fills a desktop box with what the other shown columns and the row's actions leave", () => {
  const narrow = issueTableLayout(["project"], ["key", "title", "status"]);
  expect([narrow.fills, narrow.trailing]).toEqual(["title", 104]);
  const wide = renderHook(() => useTableLayout("fills-narrow", narrow));
  expect(wide.result.current.boxWidth).toBe(1000);
  expect(wide.result.current.responsive.sizing.title).toBe(596);
  wide.unmount();
  const full = renderHook(() =>
    useTableLayout(
      "fills-full",
      issueTableLayout(
        ["project"],
        ["key", "title", "status", "assignee", "claim", "updated", "project"]
      )
    )
  );
  expect(full.result.current.responsive.sizing.title).toBe(116);
  full.unmount();
});

const FITS_NARROW = {
  key: "fits-narrow",
  opens: ["key", "title", "status", "project"],
  rowActions: false,
  widths: {
    key: { min: 96, size: 96 },
    project: { min: 72, size: 72 },
    status: { min: 150, size: 150 },
  },
} as const;

async function narrowHeaders(width: number): Promise<{ cells: string[]; stacked: string[] }> {
  stubScrollBoxWidth(width);
  table([issue("CORE-1", { advances: [{ id: "p", inherited: false }] })], "", undefined, {
    layout: FITS_NARROW,
    listing: { advances: "p" },
  });
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const head = screen.getByRole("table", { name: "Priority issues table" }).querySelector("thead");
  const cells = [...(head?.querySelectorAll("th") ?? [])];
  const name = (cell: Element) => (cell.textContent ?? "").replace(/[▲▼]|Filter$/g, "") || "-";
  return {
    cells: cells.map((cell) => `${name(cell)} ${cell.style.width}`),
    stacked: cells
      .filter((cell) => cell.firstElementChild?.classList.contains("flex-col"))
      .map(name),
  };
}

// If this test fails because it is brittle, delete it.
test("a filling layout that fits a 606 px box lays it out as a desktop's", async () => {
  expect(await narrowHeaders(606)).toEqual({
    cells: ["- 44px", "Key 96px", "Title 242px", "Project 72px", "Status 150px"],
    stacked: [],
  });
});

// If this test fails because it is brittle, delete it.
test("a filling layout's table is as wide as the room inside its box, beside a scrollbar too", async () => {
  for (const [edge, title] of [
    [2, 242],
    [19, 225],
  ] as const) {
    stubScrollBoxWidth(606, edge);
    table([issue("CORE-1", { advances: [{ id: "p", inherited: false }] })], "", undefined, {
      layout: FITS_NARROW,
      listing: { advances: "p" },
    });
    const list = await screen.findByRole("table", { name: "Priority issues table" });
    await within(list).findByRole("row", { name: "CORE-1 Work CORE-1" });
    expect({
      table: list.style.width,
      title: within(list).getByRole("columnheader", { name: /^Title/ }).style.width,
    }).toEqual({ table: `${606 - edge}px`, title: `${title}px` });
    for (const restore of restores.splice(0).reverse()) restore();
    localStorage.clear();
  }
});

// If this test fails because it is brittle, delete it.
test("a layout's pins keep Title pinned in a 606 px box, where the registry's would unpin it", async () => {
  for (const [pins, last] of [
    [undefined, "Key"],
    [["select", "key", "title"], "Title"],
  ] as const) {
    stubScrollBoxWidth(606);
    table([issue("CORE-1", { advances: [{ id: "p", inherited: false }] })], "", undefined, {
      layout: { ...FITS_NARROW, key: `pins-${last}`, ...(pins === undefined ? {} : { pins }) },
      listing: { advances: "p" },
    });
    const list = await screen.findByRole("table", { name: "Priority issues table" });
    await within(list).findByRole("row", { name: "CORE-1 Work CORE-1" });
    const pinned = [...list.querySelectorAll<HTMLElement>("thead th")]
      .filter((cell) => cell.style.left !== "")
      .map((cell) => (cell.textContent ?? "").replace(/[▲▼]|Filter$/g, "") || "-");
    expect(pinned.at(-1)).toBe(last);
    for (const restore of restores.splice(0).reverse()) restore();
    localStorage.clear();
  }
});

// If this test fails because it is brittle, delete it.
test("the same layout in a 390 px phone's box keeps the phone's widths and stacks the headers of Key and Title", async () => {
  expect(await narrowHeaders(390)).toEqual({
    cells: ["- 44px", "Key 88px", "Title 199.5px", "Project 72px", "Status 150px"],
    stacked: ["Key", "Title"],
  });
});

test("a layout that leaves out the row's actions draws no cell for them and gives their width to Title", async () => {
  stubScrollBoxWidth(606);
  const queued = { advances: [{ id: "p", inherited: false }], labels: ["legion"] };
  table([issue("CORE-1", queued), issue("CORE-2", queued)], "", undefined, {
    layout: FITS_NARROW,
    listing: { advances: "p" },
  });
  const list = await screen.findByRole("table", { name: "Priority issues table" });
  const second = await within(list).findByRole("row", { name: "CORE-2 Work CORE-2" });
  const headers = [...list.querySelectorAll("thead th")];
  expect(headers.map((cell) => cell.textContent?.replace(/[▲▼]|Filter$/g, "") || "-")).toEqual([
    "-",
    "Key",
    "Title",
    "Project",
    "Status",
  ]);
  expect(second.querySelectorAll("td").length).toBe(headers.length);
  expect(within(list).queryByRole("button", { name: "Start next" })).toBeNull();
  expect(within(list).getByRole("columnheader", { name: /^Title/ }).style.width).toBe("242px");
  expect(list.style.width).toBe("604px");
});

async function queuedWithBar(count: number) {
  const answers: ((saved: Issue) => void)[] = [];
  const send = spyOn(api, "send").mockImplementation(() => {
    const answer = Promise.withResolvers<Issue>();
    answers.push(answer.resolve);
    return answer.promise as never;
  });
  restores.push(() => send.mockRestore());
  const total = count + 4;
  const { client } = table(
    Array.from({ length: total }, (_, index) =>
      issue(`CORE-${index + 1}`, { labels: ["legion"], rank: String(index).padStart(3, "0") })
    ),
    "",
    { inMain: true }
  );
  await screen.findByRole("row", { name: `CORE-${total} Work CORE-${total}` });
  const marking = userEvent.setup();
  for (let index = total - count + 1; index <= total; index++) {
    await marking.click(screen.getByRole("checkbox", { name: `Select CORE-${index}` }));
  }
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  act(() =>
    within(bar)
      .getByRole("button", { name: /^Start next$/ })
      .focus()
  );
  const answer = async (index: number) => {
    for (let turn = 0; turn < 40 && send.mock.calls.length <= index; turn++) await tick(0);
    const request = send.mock.calls[index]?.[0] as { readonly path: string } | undefined;
    await act(async () => answers[index]?.(savedIssue(request?.path.split("/").at(-1) ?? "")));
    await tick(0);
  };
  return { answer, client };
}

async function startNextInSteps(count: number, stepMs: number): Promise<string> {
  const { answer } = await queuedWithBar(count);
  jest.useFakeTimers();
  try {
    await userOnFakeClock().keyboard("{Enter}");
    for (let step = 0; step < count; step++) {
      await tick(stepMs);
      await answer(step);
    }
    await tick(2_000);
    expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull();
    return focusedName();
  } finally {
    realClock();
  }
}

test("the bar's Start next over three issues at 25 s a step lands on the mark of the row marked last", async () => {
  expect(await startNextInSteps(3, 25_000)).toBe("Select CORE-7");
});

async function startNextOfOneSlowWrite(
  meanwhile: (client: QueryClient) => void = () => undefined
): Promise<{ readonly after: boolean; readonly before: boolean; readonly landed: string }> {
  const { answer, client } = await queuedWithBar(1);
  jest.useFakeTimers();
  try {
    await userOnFakeClock().keyboard("{Enter}");
    await tick(50_000);
    meanwhile(client);
    await tick(9_000);
    const before = pressArmed();
    await tick(2_000);
    const after = pressArmed();
    await tick(9_000);
    await answer(0);
    await tick(2_000);
    expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull();
    return { after, before, landed: focusedName() };
  } finally {
    realClock();
  }
}

test("the bar's Start next whose one write takes 70 s keeps its press until that write lands, and its landing hands the focus on", async () => {
  expect(await startNextOfOneSlowWrite()).toEqual({
    after: true,
    before: true,
    landed: "Select CORE-5",
  });
});

test("another write of the page's while the bar's Start next is out does not move its press's life, so its landing still hands the focus on", async () => {
  const otherWrite = (client: QueryClient) =>
    void writesOf(client)
      .run({
        detail: null,
        key: newSendKey(),
        kind: plainWrite,
        label: "Update CORE-1 from elsewhere",
        presentation: "indicator",
        request: issuePatchRequest("CORE-1", { title: "Elsewhere" }),
        target: "issue:CORE-1",
      })
      .catch(() => undefined);
  expect(await startNextOfOneSlowWrite(otherWrite)).toEqual({
    after: true,
    before: true,
    landed: "Select CORE-5",
  });
});

test("guard: a row's mark clicked as the bar's Start next's first step is answered is not kept live by its second step's write, so a live update that takes that row away leaves the focus on the body", async () => {
  const answers: ((saved: Issue) => void)[] = [];
  const send = spyOn(api, "send").mockImplementation(() => {
    const answer = Promise.withResolvers<Issue>();
    answers.push(answer.resolve);
    return answer.promise as never;
  });
  restores.push(() => send.mockRestore());
  const rows = ["CORE-1", "CORE-2", "CORE-3", "CORE-4"].map((key, index) =>
    issue(key, { labels: ["legion"], rank: String(index).padStart(3, "0") })
  );
  const { client, listing } = table(rows, "", { inMain: true });
  await screen.findByRole("row", { name: "CORE-4 Work CORE-4" });
  const marking = userEvent.setup();
  for (const key of ["CORE-3", "CORE-4"])
    await marking.click(screen.getByRole("checkbox", { name: `Select ${key}` }));
  const mark = screen.getByRole("checkbox", { name: "Select CORE-1" });
  act(() =>
    within(screen.getByRole("toolbar", { name: "Selected issues" }))
      .getByRole("button", { name: /^Start next$/ })
      .focus()
  );
  jest.useFakeTimers();
  try {
    await userOnFakeClock().keyboard("{Enter}");
    await tick(0);
    expect(send).toHaveBeenCalledTimes(1);
    await act(async () => {
      mark.focus();
      mark.click();
      answers[0]?.(savedIssue("CORE-4"));
    });
    const clicked = causedByReader(mark);
    const sent = send.mock.calls.length;
    await tick(0);
    await tick(0);
    const after = { armed: pressArmed(), markLossIsTheReaders: causedByReader(mark) };
    listing.mockImplementation(async () => rows.filter((row) => row.key !== "CORE-1"));
    await act(async () => void client.invalidateQueries({ queryKey: ["issues"] }));
    await tick(0);
    await tick(0);
    expect({
      after,
      clicked,
      focus: focusedName(),
      markDrawn: mark.isConnected,
      sent,
    }).toEqual({
      after: { armed: false, markLossIsTheReaders: false },
      clicked: true,
      focus: "the body",
      markDrawn: false,
      sent: 2,
    });
  } finally {
    realClock();
  }
});

describe("selection bar line pointer focus and List keymap", () => {
  test("j, k and ? answer with focus on the List selection bar's line after a pointer press", async () => {
    const user = userEvent.setup();
    table([issue("CORE-1"), issue("CORE-2"), issue("CORE-3")]);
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
      const secondMark = await screen.findByRole("checkbox", { name: "Select CORE-2" });
      await user.click(secondMark);
      const bar = screen.getByRole("toolbar", { name: "Selected issues" });
      const line = within(bar).getByRole("button", { name: "Clear selection" }).parentElement;
      if (line === null) throw new Error("the selection bar draws no line around its actions");
      expect(line.getAttribute("tabindex")).toBe("-1");
      const focusLineByPointer = () => {
        act(() => {
          line.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
          line.focus();
          line.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
          line.click();
        });
        expect(document.activeElement === line).toBe(true);
      };

      focusLineByPointer();
      await user.keyboard("j");
      expect(screen.getByRole("row", { name: "CORE-1 Work CORE-1" })).toHaveFocus();

      focusLineByPointer();
      await user.keyboard("k");
      expect(screen.getByRole("row", { name: "CORE-3 Work CORE-3" })).toHaveFocus();

      focusLineByPointer();
      await user.keyboard("?");
      expect(helpOpened).toBe(1);
    } finally {
      unregisterHelp();
    }
  });
});

test("Queue places stay hidden while the whole read is held and then show the complete queue order", async () => {
  const advances = [{ id: "ship-it", inherited: false }];
  const rows = Array.from({ length: 200 }, (_, index) =>
    issue(`CORE-${index + 1}`, {
      advances,
      labels: ["legion"],
      rank: `a${String(index + 1).padStart(3, "0")}`,
    })
  );
  rows.push(issue("CORE-201", { advances, labels: ["legion"], rank: "B" }));
  const release = Promise.withResolvers<void>();
  table(
    rows,
    "",
    { whole: release.promise.then(() => rows) },
    {
      listing: { advances: "ship-it" },
      layout: { key: "held-queue-places", opens: ["key", "title", "queue"] },
    }
  );
  try {
    await screen.findByText(/Loading the rest of the issues… 200 of 201 in/);
    const drawn = await waitFor(() => {
      const row = document.querySelector<HTMLElement>("[data-issue-row]");
      if (row === null) throw new Error("No issue row is drawn");
      return row;
    });
    const number = Number(drawn.dataset.issueRow?.slice("CORE-".length));
    expect(screen.queryAllByTitle("Legion starts issues in this order")).toHaveLength(0);
    await act(async () => release.resolve());
    await waitFor(() =>
      expect(within(drawn).getByTitle("Legion starts issues in this order")).toHaveTextContent(
        `#${number + 1}`
      )
    );
  } finally {
    await act(async () => release.resolve());
  }
});
