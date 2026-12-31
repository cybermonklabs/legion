import { afterEach, beforeAll, describe, expect, jest, spyOn } from "bun:test";
import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts/dispatch-api-constants";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ComponentProps, ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { disarm } from "../../__tests__/armed-press";
import { controlBar } from "../../__tests__/chips-line";
import { holdNotifications } from "../../__tests__/commits";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { layRowsOut, watchMoves } from "../../__tests__/laid-out-rows";
import { optionNames, pick, pickNamed } from "../../__tests__/list-picks";
import { statesOf } from "../../__tests__/registry-states";
import { watchScrolls } from "../../__tests__/scroll-box";
import { answerIssuePatches, answerRoute } from "../../__tests__/send-answers";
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
import {
  boardMoveMutationKey,
  issueQuery,
  projectIssuesQuery,
  userStateQuery,
} from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Agent, CreateIssueInput, Issue, IssueDetails, IssueSummary } from "../../api/types";
import { causedByReader, pressArmed, pressMadeIn } from "../../components/focus-place";
import { useTableLayout } from "../../components/table-layout";
import { newSendKey } from "../../lib/send-key";
import { runningAgent } from "../credentials/agent-fixture";
import { answerStatusChanges, fixtureRefusal } from "../issue/parent-status/status-change-fixtures";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { readSelectedIssues } from "../search/bar-scope";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "../shell/keymap";
import {
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { plainWrite, writesOf } from "../writes/write-store";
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

async function nameTheEpic(user: UserEvent, name: string) {
  const dialog = await screen.findByRole("dialog", { name: /epic/i });
  const field = within(dialog).getByRole("textbox", { name: "Name" });
  await user.clear(field);
  await user.type(field, name);
  await user.click(within(dialog).getByRole("button", { name: /^(Create|Rename) epic$/ }));
}

async function groupRowsBy(user: UserEvent, option: string) {
  const menu = screen.getByRole("button", { name: "View" });
  if (menu.getAttribute("aria-expanded") === "false") await user.click(menu);
  await user.click(screen.getByRole("radio", { name: option }));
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

test("an epic creation committed without an answer never sends parent writes to an unknown issue", async () => {
  const user = userEvent.setup();
  const create = spyOn(api, "createIssue").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  const send = spyOn(api, "send").mockRejectedValue(new Error("Unexpected parent write"));
  const named = nameTheEpic(user, "Made once");
  table([issue("CORE-1")]);
  restores.push(() => {
    create.mockRestore();
    send.mockRestore();
  });
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await named;
  expect((await screen.findByTestId("landed-without-answer")).textContent).toContain(
    "The selected issues have not been moved"
  );
  expect(send).not.toHaveBeenCalled();
  expect(screen.getByRole("button", { name: "New epic from these" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  expect(create.mock.calls.length).toBe(1);
  expect(screen.queryByRole("alert")).toBeNull();
});

test("a possible duplicate offers an explicit force choice rather than forcing the first create", async () => {
  const user = userEvent.setup();
  const calls: CreateIssueInput[] = [];
  const create = spyOn(api, "createIssue").mockImplementation(async (input) => {
    calls.push(input);
    if (!input.force)
      throw new ApiError(409, {
        code: "POSSIBLE_DUPLICATE",
        error: "Possible duplicate of CORE-9",
      });
    return savedIssue("CORE-9");
  });
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1"));
  const named = nameTheEpic(user, "Existing epic");
  table([issue("CORE-1")]);
  restores.push(() => {
    create.mockRestore();
    send.mockRestore();
  });
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await named;
  expect((await screen.findByRole("alert")).textContent).toContain("CORE-9");
  await user.click(screen.getByRole("button", { name: "Create anyway" }));
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain("Made the epic")
  );
  expect(calls.map((input) => input.force)).toEqual([undefined, true]);
});

test("Create anyway is held, not disabled, while another table action runs, and takes the press after it", async () => {
  const user = userEvent.setup();
  const saved = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(() => saved.promise);
  const create = spyOn(api, "createIssue").mockRejectedValue(
    new ApiError(409, { code: "POSSIBLE_DUPLICATE", error: "Possible duplicate of CORE-9" })
  );
  restores.push(() => {
    create.mockRestore();
    patch.mockRestore();
  });
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Platform" }),
      issue("CORE-2", { parent: "CORE-1" }),
    ],
    "?group=epic"
  );
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await nameTheEpic(user, "Existing epic");
  const anyway = await screen.findByRole<HTMLButtonElement>("button", { name: "Create anyway" });
  await user.click(screen.getByRole("button", { name: "Epic actions" }));
  await user.click(screen.getByRole("button", { name: "Rename" }));
  await nameTheEpic(user, "Payments");
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));

  expect(heldNotDisabled(anyway, "Create anyway")).toBe(true);
  act(() => anyway.focus());
  await user.keyboard("{Enter}");
  await user.click(anyway);
  expect(anyway).toHaveFocus();
  expect(create).toHaveBeenCalledTimes(1);

  await act(async () => saved.resolve(savedIssue("CORE-1")));
  await waitFor(() => expect(anyway).not.toHaveAttribute("aria-disabled"));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
});

test("the epic name dialog refuses an empty name, says why on its submit, and takes one once it is typed", async () => {
  const user = userEvent.setup();
  const create = spyOn(api, "createIssue").mockRejectedValue(
    new ApiError(409, { code: "POSSIBLE_DUPLICATE", error: "Possible duplicate of CORE-9" })
  );
  restores.push(() => create.mockRestore());
  table([issue("CORE-1")]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  const dialog = await screen.findByRole("dialog", { name: /epic/i });
  const name = within(dialog).getByRole("textbox", { name: "Name" });
  const submit = within(dialog).getByRole<HTMLButtonElement>("button", { name: "Create epic" });
  expect(name).toHaveFocus();
  await user.keyboard("  {Enter}");
  expect(heldNotDisabled(submit, "Create epic")).toBe(true);
  expect(submit).toHaveAccessibleDescription("Type a name first.");
  expect(submit).toHaveAttribute("title", "Type a name first.");
  const cancel = within(dialog).getByRole("button", { name: "Cancel" });
  await user.tab();
  expect(cancel).toHaveFocus();
  await user.tab();
  expect(name).toHaveFocus();
  await user.tab({ shift: true });
  expect(cancel).toHaveFocus();
  await user.click(submit);
  expect(submit).toHaveFocus();
  await user.keyboard("{Enter}");
  expect(submit).toHaveFocus();
  expect(create).not.toHaveBeenCalled();

  await user.type(name, "Billing");
  expect(submit).not.toHaveAttribute("aria-disabled");
  expect(submit).not.toHaveAttribute("title");
  await user.tab();
  await user.tab();
  expect(submit).toHaveFocus();
  await user.click(name);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
});

test("Merge… is refused and says why until an epic is picked, and then asks", async () => {
  const user = userEvent.setup();
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Source" }),
      issue("CORE-2", { labels: ["epic"], title: "Target" }),
      issue("CORE-3", { parent: "CORE-1" }),
    ],
    "?group=epic"
  );
  const source = (await screen.findByRole("link", { name: "CORE-1 · Source" })).closest("tr");
  if (!source) throw new Error("The source epic has no heading row");
  await user.click(within(source).getByRole("button", { name: "Epic actions" }));
  const merge = screen.getByRole<HTMLButtonElement>("button", { name: "Merge…" });
  expect(heldNotDisabled(merge, "Merge…")).toBe(true);
  expect(merge).toHaveAccessibleDescription("Choose an epic first.");
  expect(merge).toHaveAttribute("title", "Choose an epic first.");
  act(() => merge.focus());
  await user.keyboard("{Enter}");
  await user.click(merge);
  expect(merge).toHaveFocus();
  expect(screen.queryByRole("dialog", { name: "Merge this epic?" })).toBeNull();
  const into = screen.getByRole("button", { name: pickNamed("Merge into another epic") });
  await user.tab({ shift: true });
  expect(into).toHaveFocus();
  expect(merge.tabIndex).toBe(-1);

  await user.click(into);
  await user.click(screen.getByRole("option", { name: "Target" }));
  expect(merge).not.toHaveAttribute("aria-disabled");
  expect(merge).not.toHaveAttribute("title");
  act(() => into.focus());
  await user.tab();
  expect(merge).toHaveFocus();
  await user.click(merge);
  expect(await screen.findByRole("dialog", { name: "Merge this epic?" })).toBeInTheDocument();
});

test("a stopped epic creation retries its committed request under the same key", async () => {
  const user = userEvent.setup();
  const rows = [issue("CORE-1")];
  const created = new Map<string, Issue>();
  const keys: string[] = [];
  let stopped = false;
  const create = spyOn(api, "createIssue").mockImplementation(async (input, bounds) => {
    keys.push(bounds.key);
    bounds.sent?.({ method: "POST", path: "/api/v1/issues", body: input });
    if (!created.has(bounds.key)) {
      const epic = savedIssue("CORE-9");
      created.set(bounds.key, epic);
      rows.push({ ...issue(epic.key), ...epic });
    }
    if (!stopped) {
      stopped = true;
      throw new SendStoppedError();
    }
    return created.get(bounds.key) as Issue;
  });
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    const row = rows.find((value) => request.path.endsWith(value.key));
    if (!row) throw new Error("Missing issue");
    Object.assign(row, request.body);
    return { ...savedIssue(row.key), ...row } as never;
  });
  const named = nameTheEpic(user, "Committed once");
  restores.push(() => {
    create.mockRestore();
    send.mockRestore();
  });
  const { client } = table(rows);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await named;
  await screen.findByRole("alert");
  const refused = writesOf(client)
    .rows()
    .find((write) => write.status === "refused");
  expect(refused).toBeDefined();
  if (!refused) throw new Error("The stopped creation was dropped");
  writesOf(client).retry(refused.id);
  await waitFor(() => expect(keys).toHaveLength(2));
  expect(keys[1]).toBe(keys[0]);
  expect(created.size).toBe(1);
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  const recovery = screen.getByRole("region", { name: "Interrupted table action" });
  expect(recovery.textContent).toContain("not yet adopted");
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() => expect(rows[0]?.parent).toBe("CORE-9"));
  await waitFor(() =>
    expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull()
  );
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
    expect(focusedName()).toBe("Retrying…");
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

test("Retry loading ancestors stays while its read is out, sends one read for two presses, and leaves the focus in the list", async () => {
  const get = spyOn(api, "getIssue").mockRejectedValue(noAnswer());
  restores.push(() => get.mockRestore());
  const { client } = tableOnApp();
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  act(() => {
    client.setQueryData(projectIssuesQuery("CORE", [], true).queryKey, [
      issue("CORE-1", { parent: "CORE-9" }),
    ]);
  });
  const retry = await screen.findByRole("button", { name: "Retry loading ancestors" });
  const read = Promise.withResolvers<IssueDetails>();
  get.mockClear();
  get.mockReturnValue(read.promise);
  await pressHeld(userEvent.setup(), retry, {
    name: "Retry loading ancestors",
    sent: () => get.mock.calls.length,
  });
  expect(retry).toHaveTextContent("Retrying…");

  await act(async () => read.resolve(epicIssue("CORE-9", "Platform", "in_progress") as never));
  await waitFor(() => expect(retry).not.toBeInTheDocument());
  await afterFrameAndTasks();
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

test("a partially refused batch keeps selection and identifies the writes already saved", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send")
    .mockResolvedValueOnce(savedIssue("CORE-1"))
    .mockRejectedValueOnce(new ApiError(403, { error: "refused", code: "FORBIDDEN" }));
  table([issue("CORE-1"), issue("CORE-2")]);
  restores.push(() => send.mockRestore());
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("button", { name: "Take out of epic" }));
  expect((await screen.findByRole("alert")).textContent).toContain("1 of 2 changes saved.");
  expect(screen.getByRole("checkbox", { name: "Select CORE-1" })).toBeChecked();
  expect(screen.getByRole("row", { name: "CORE-1 Work CORE-1" }).getAttribute("data-moved")).toBe(
    "true"
  );
});

test("a refused change's notice says the refusal in Dispatch's words, without the error's name", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockRejectedValue(
    new ApiError(403, { error: "Moves are closed for CORE.", code: "FORBIDDEN" })
  );
  restores.push(() => send.mockRestore());
  table([issue("CORE-1")]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "Take out of epic" }));
  expect((await screen.findByRole("alert")).textContent).toBe(
    "0 of 1 changes saved. Changes not saved: CORE-1. Moves are closed for CORE. Retry each failed change in Pending changes."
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
      expect(screen.getByRole("button", { name }).getAttribute("aria-pressed")).toBe("false")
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

test("an epic's Start all includes queued siblings hidden by a priority filter", async () => {
  const user = userEvent.setup();
  const written: string[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    const key = request.path.split("/").at(-1) ?? "";
    written.push(key);
    return savedIssue(key) as never;
  });
  table(
    [
      issue("CORE-1", { labels: ["epic"] }),
      issue("CORE-2", { parent: "CORE-1", priority: 0, labels: ["legion"] }),
      issue("CORE-3", { parent: "CORE-1", priority: 1, labels: ["legion"] }),
      issue("CORE-9", { labels: ["legion"], rank: "0" }),
    ],
    "?group=epic&f.priority=0"
  );
  restores.push(() => send.mockRestore());
  await user.click(await screen.findByRole("button", { name: "Epic actions" }));
  await user.click(screen.getByRole("button", { name: "Start all its queued issues next" }));
  await waitFor(() => expect(new Set(written)).toEqual(new Set(["CORE-2", "CORE-3"])));
});

test("a refused bulk operation retries independently while the other operations land", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  let refused = false;
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    const key = request.path.split("/").at(-1) ?? "";
    sent.push(key);
    if (key === "CORE-2" && !refused) {
      refused = true;
      throw new ApiError(403, { error: "refused", code: "FORBIDDEN" });
    }
    return savedIssue(key) as never;
  });
  restores.push(() => send.mockRestore());
  const { client, listing } = table([issue("CORE-1"), issue("CORE-2"), issue("CORE-3")]);
  await screen.findByRole("checkbox", { name: "Select CORE-1" });
  for (const key of ["CORE-1", "CORE-2", "CORE-3"])
    await user.click(screen.getByRole("checkbox", { name: `Select ${key}` }));
  const before = listing.mock.calls.length;
  await user.click(screen.getByRole("button", { name: "Take out of epic" }));
  await screen.findByRole("alert");
  expect(sent).toEqual(["CORE-1", "CORE-2", "CORE-3"]);
  expect(
    writesOf(client)
      .rows()
      .map((write) => write.label)
  ).toEqual(["Update CORE-2 from the issues table"]);
  expect(listing.mock.calls.length - before).toBe(1);
  const retry = writesOf(client)
    .rows()
    .find((write) => write.status === "refused");
  if (!retry) throw new Error("The refused operation was lost");
  writesOf(client).retry(retry.id);
  await waitFor(() => expect(sent).toEqual(["CORE-1", "CORE-2", "CORE-3", "CORE-2"]));
  await waitFor(() => expect(writesOf(client).rows()).toHaveLength(0));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  expect(
    within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
  ).toContain("All changes saved");
});

test("a live unseen ancestor keeps the same scroll box and marks unknown ancestry on failure", async () => {
  const read = Promise.withResolvers<IssueDetails>();
  const get = spyOn(api, "getIssue").mockReturnValue(read.promise);
  restores.push(() => get.mockRestore());
  const { client } = table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const box = screen.getByTestId("issues-table-scroll");
  box.scrollTop = 200;
  box.scrollLeft = 300;
  act(() => {
    client.setQueryData(projectIssuesQuery("CORE", [], true).queryKey, [
      issue("CORE-1", { parent: "CORE-9" }),
    ]);
  });
  await waitFor(() => expect(get).toHaveBeenCalled());
  expect(screen.getByTestId("issues-table-scroll")).toBe(box);
  expect(box.scrollTop).toBe(200);
  read.reject(new Error("ancestor unreachable"));
  await screen.findByText("Unknown epic");
  expect(screen.getByTestId("issues-table-scroll")).toBe(box);
  expect(box.scrollLeft).toBe(300);
});

test.each([
  ["a refresh of the issues", "with"],
  ["a refresh of the issues", "without"],
  ["the epics above them", "with"],
  ["the epics above them", "without"],
  ["the first read of the issues", "with"],
  ["the first read of the issues", "without"],
] as const)(
  "Retry of %s that failed hands the focus on in the table, %s a connection",
  async (failed, connection) => {
    const parent = failed === "the epics above them" ? "CORE-9" : undefined;
    const get = spyOn(api, "getIssue").mockRejectedValue(new Error("unreachable"));
    restores.push(() => get.mockRestore());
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
      } else if (parent !== undefined) {
        await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
        act(() => {
          client.setQueryData(projectIssuesQuery("CORE", [], true).queryKey, [
            issue("CORE-1", { parent }),
          ]);
        });
      }
      const retry = await screen.findByRole("button", { name: /^Retry/ });
      const answer = Promise.withResolvers<void>();
      listing.mockImplementation(() => answer.promise.then(() => [issue("CORE-1")]));
      get.mockImplementation((key) => answer.promise.then(() => savedIssue(key) as never));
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

test("parent-changing actions skip closed selections and New epic refuses an all-closed selection", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1"));
  const create = spyOn(api, "createIssue").mockRejectedValue(new Error("Unexpected create"));
  restores.push(() => {
    send.mockRestore();
    create.mockRestore();
  });
  table([issue("CORE-1"), issue("CORE-2", { status: "done" })], "?nofilter=1");
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("button", { name: "Take out of epic" }));
  await screen.findByText(/Skipped 1 closed issue/);
  expect(send.mock.calls.map(([request]) => request.path)).toEqual(["/api/v1/issues/CORE-1"]);
  await waitFor(() => expect(screen.queryByRole("toolbar")).toBeNull());
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  expect((await screen.findByRole("alert")).textContent).toContain(
    "Select at least one open issue"
  );
  expect(create).not.toHaveBeenCalled();
  expect(screen.queryByRole("dialog")).toBeNull();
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

test("a refused merge move leaves the source open and does not post the close reason", async () => {
  const user = userEvent.setup();
  const requests: { path: string; body: unknown }[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    requests.push({ path: request.path, body: request.body });
    if (request.path.endsWith("CORE-3")) throw new ApiError(403, { error: "Move refused" });
    return savedIssue("CORE-4") as never;
  });
  const message = spyOn(api, "createMessage").mockRejectedValue(
    new Error("Unexpected close reason")
  );
  restores.push(() => {
    send.mockRestore();
    message.mockRestore();
  });
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Source" }),
      issue("CORE-2", { labels: ["epic"], title: "Target" }),
      issue("CORE-3", { parent: "CORE-1" }),
      issue("CORE-4", { parent: "CORE-1" }),
    ],
    "?group=epic"
  );
  const source = (await screen.findByRole("link", { name: "CORE-1 · Source" })).closest("tr");
  if (!source) throw new Error("The source epic has no heading row");
  await user.click(within(source).getByRole("button", { name: "Epic actions" }));
  await user.click(screen.getByRole("button", { name: pickNamed("Merge into another epic") }));
  await user.click(screen.getByRole("option", { name: "Target" }));
  await user.click(screen.getByRole("button", { name: "Merge…" }));
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: /^Merge$/,
    })
  );
  expect((await screen.findByRole("alert")).textContent).toContain("CORE-3");
  expect(requests.map(({ path }) => path)).toEqual([
    "/api/v1/issues/CORE-1/status-change",
    "/api/v1/issues/CORE-3",
    "/api/v1/issues/CORE-4",
  ]);
  expect(message).not.toHaveBeenCalled();
});

test("ancestor reads have one retry policy rather than multiplying inner and outer retries", async () => {
  const get = spyOn(api, "getIssue").mockRejectedValue(new Error("Unavailable ancestor"));
  restores.push(() => get.mockRestore());
  const { client } = table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  client.setDefaultOptions({ queries: { retry: 2, retryDelay: 1 } });
  act(() => {
    client.setQueryData(projectIssuesQuery("CORE", [], true).queryKey, [
      issue("CORE-1", { parent: "CORE-9" }),
    ]);
  });
  await screen.findByText(/Could not load 1 ancestor;/);
  expect(get.mock.calls.length).toBe(3);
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

const stoppedStep = (key: string) =>
  stoppedWriteNote(`the change to ${key}`, "saved", {
    method: "PATCH",
    stopped: new SendStoppedError(),
  });

// If this test fails because it is brittle, delete it.
test("Start next names a stopped step as unconfirmed, not as an issue that did not move up", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockRejectedValue(new SendStoppedError());
  restores.push(() => send.mockRestore());
  table([
    issue("CORE-1", { labels: ["legion"], rank: "A" }),
    issue("CORE-2", { labels: ["legion"], rank: "B" }),
    issue("CORE-3", { labels: ["legion"], rank: "C" }),
  ]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-3" }));
  await user.click(within(screen.getByRole("toolbar")).getByRole("button", { name: "Start next" }));
  const said = (await screen.findByRole("alert")).textContent;
  expect(said).toContain(
    `Did not move up: CORE-2. 0 of 1 changes saved. ${stoppedStep("CORE-3")} Retry each failed change in Pending changes.`
  );
  expect(said).not.toContain("CORE-3, CORE-2");
});

// If this test fails because it is brittle, delete it.
test("a merge with a stopped move says the move may have been made and the source stays open", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    if (request.path.endsWith("CORE-3")) throw new SendStoppedError();
    return savedIssue("CORE-4") as never;
  });
  restores.push(() => send.mockRestore());
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Source" }),
      issue("CORE-2", { labels: ["epic"], title: "Target" }),
      issue("CORE-3", { parent: "CORE-1" }),
      issue("CORE-4", { parent: "CORE-1" }),
    ],
    "?group=epic"
  );
  const source = (await screen.findByRole("link", { name: "CORE-1 · Source" })).closest("tr");
  if (!source) throw new Error("The source epic has no heading row");
  await user.click(within(source).getByRole("button", { name: "Epic actions" }));
  await user.click(screen.getByRole("button", { name: pickNamed("Merge into another epic") }));
  await user.click(screen.getByRole("option", { name: "Target" }));
  await user.click(screen.getByRole("button", { name: "Merge…" }));
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: /^Merge$/,
    })
  );
  expect((await screen.findByRole("alert")).textContent).toContain(
    `The source epic CORE-1 remains open. 1 of 2 changes saved. ${stoppedStep("CORE-3")} Retry each failed change in Pending changes.`
  );
});

test("a merge with a stopped move and one whose key ran out says each move's own Retry", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    if (request.path.endsWith("/status-change"))
      return { issue: savedIssue("CORE-1"), changed: [] } as never;
    throw request.path.endsWith("CORE-3") ? new SendStoppedError() : new SendExpiredError();
  });
  restores.push(() => send.mockRestore());
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Source" }),
      issue("CORE-2", { labels: ["epic"], title: "Target" }),
      issue("CORE-3", { parent: "CORE-1" }),
      issue("CORE-4", { parent: "CORE-1" }),
    ],
    "?group=epic"
  );
  const source = (await screen.findByRole("link", { name: "CORE-1 · Source" })).closest("tr");
  if (!source) throw new Error("The source epic has no heading row");
  await user.click(within(source).getByRole("button", { name: "Epic actions" }));
  await user.click(screen.getByRole("button", { name: pickNamed("Merge into another epic") }));
  await user.click(screen.getByRole("option", { name: "Target" }));
  await user.click(screen.getByRole("button", { name: "Merge…" }));
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: /^Merge$/,
    })
  );
  expect((await screen.findByRole("alert")).textContent).toContain(
    "The source epic CORE-1 remains open. 0 of 2 changes saved. Dispatch has not confirmed the " +
      "change to CORE-3: it may have been saved. Retry sends it again. If you retry within 24 " +
      "hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new " +
      "write, and it can be saved twice. Dispatch has not confirmed the change to CORE-4: it may " +
      "have been saved. The first try is 24 hours old or more, so a Retry is a new write. It can " +
      "be saved a second time if the first try was. Retry each failed change in Pending changes."
  );
});

// If this test fails because it is brittle, delete it.
test("a stopped epic creation says the epic may have been made, not a message's words", async () => {
  const user = userEvent.setup();
  const create = spyOn(api, "createIssue").mockRejectedValue(new SendStoppedError());
  const named = nameTheEpic(user, "Committed once");
  restores.push(() => create.mockRestore());
  table([issue("CORE-1")]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await named;
  expect((await screen.findByRole("alert")).textContent).toContain(
    `${stoppedWriteNote("the epic “Committed once”", "made", {
      method: "POST",
      stopped: new SendStoppedError(),
    })} Retry it in Pending changes.`
  );
});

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
  const issues = Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`));
  table(issues);
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  const [marked, last, next] = order.slice(11, 14);
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
  act(() =>
    within(screen.getByRole("toolbar", { name: "Selected issues" }))
      .getByRole("button", { name: "Take out of epic" })
      .focus()
  );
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

function epicRows() {
  const rows = [
    issue("CORE-1", { labels: ["epic"], title: "Table epic" }),
    ...Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 2}`, { parent: "CORE-1" })),
  ];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    const key = request.path.split("/").at(-1) ?? "";
    rows.splice(
      rows.findIndex((row) => row.key === key),
      1,
      issue(key)
    );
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

test("a bulk action whose list read takes rows out of the view above the row in hand leaves the box's scrollTop as it was, and the rows below move up", async () => {
  const user = userEvent.setup();
  const rows = epicRows();
  table(rows, `?f.epic=${encodeURIComponent("CORE-1 · Table epic")}`);
  await screen.findByRole("checkbox", { name: "Select CORE-21" });
  const { box, order } = scrollFiveRowsDown();
  const [first, second, next] = order.slice(6, 9) as [string, string, string];
  const place = rowTop(first);
  await user.click(screen.getByRole("checkbox", { name: `Select ${first}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${second}` }));
  await user.click(
    within(screen.getByRole("toolbar", { name: "Selected issues" })).getByRole("button", {
      name: "Take out of epic",
    })
  );
  await waitFor(() => expect(rowTop(first)).toBeUndefined());
  expect(rowTop(second)).toBeUndefined();
  expect(box.scrollTop).toBe(5 * TABLE_ROW_PX);
  expect(rowTop(next)).toBe(place);
});

test("Take out of epic whose issues stay listed keeps the bar held until the list read again settles, then focuses the checkbox of the issue marked last", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(
    async (request) => savedIssue(request.path.split("/").at(-1) ?? "") as never
  );
  restores.push(() => send.mockRestore());
  const epic = issue("CORE-1", { labels: ["epic"], title: "Table epic" });
  const { listing } = table(
    [epic, issue("CORE-2", { parent: "CORE-1" }), issue("CORE-3", { parent: "CORE-1" })],
    "",
    { inMain: true }
  );
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  const takeOut = within(bar).getByRole("button", { name: "Take out of epic" });
  act(() => takeOut.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  await afterFrameAndTasks();
  expect(
    screen.queryByRole("toolbar", { name: "Selected issues" })?.textContent ?? "no bar"
  ).toContain("2 selected");
  expect(takeOut.getAttribute("aria-disabled")).toBe("true");
  expect(focusedName()).toBe("Take out of epic");
  await act(async () => reread.resolve([epic, issue("CORE-2"), issue("CORE-3")]));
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

async function askedToReopen(user: UserEvent) {
  const sent = answerEpicWrites([epicIssue("CORE-99", "Platform", "done")]);
  const issues = [
    ...Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`)),
    issue("CORE-99", { labels: ["epic"], status: "backlog", title: "Platform" }),
  ];
  const { client, listing } = table(issues, "", { inMain: true });
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  const [last = "", marked = "", next = ""] = order.slice(11, 14);
  expect([last, marked, next].includes("CORE-99")).toBe(false);
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
  await pick(user, "Move to epic", "Platform");
  await closeOncePicked(user, client, issues, "CORE-99", "Platform");
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  await user.click(screen.getByRole("button", { name: "Move" }));
  const asked = await screen.findByRole("dialog", { name: "Reopen CORE-99 too?" });
  return { asked, bar, issues, last, listing, marked, next, sent };
}

// If this test fails because it is brittle, delete it.
test("Move to epic confirmed in its question hands the focus to the row now at the marked rows' place, never to the body", async () => {
  const user = userEvent.setup();
  const { asked, bar, issues, last, listing, marked, next, sent } = await askedToReopen(user);
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  const confirm = within(asked).getByRole("button", { name: "Reopen it too" });
  const heard = pressAtBarOn("click", confirm, bar);
  await user.click(confirm);
  await waitFor(() => expect(sent.filter(([kind]) => kind === "PATCH")).toHaveLength(2));
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  await act(async () => reread.resolve(issues.filter(({ key }) => key !== marked && key !== last)));
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe(`Select ${next}`));
  await afterFrameAndTasks();
  expect(focusedName()).toBe(`Select ${next}`);
  expect(heard.read).toBe(true);
});

test("leaving the table clears what the bar says it will act on", async () => {
  const user = userEvent.setup();
  const { view } = table([issue("CORE-1")]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
  view.unmount();
  expect(readSelectedIssues()).toEqual([]);
});

test("Rename epic hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const saved = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(() => saved.promise);
  const stopFixup = emulateChromiumFocusFixup();
  restores.push(() => patch.mockRestore(), stopFixup);
  const rows = [
    issue("CORE-1", { labels: ["epic"], title: "Platform" }),
    issue("CORE-2", { parent: "CORE-1" }),
  ];
  table(rows, "?group=epic", { inMain: true });
  const actions = await screen.findByRole("button", { name: "Epic actions" });
  await user.click(actions);
  await user.click(screen.getByRole("button", { name: "Rename" }));
  const dialog = await screen.findByRole("dialog", { name: "Rename the epic" });
  const name = within(dialog).getByRole("textbox", { name: "Name" });
  await user.clear(name);
  await user.type(name, "Payments");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(patch).toHaveBeenCalled());
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  await afterFrameAndTasks();
  expect(document.activeElement).toBe(actions);

  const notifications = holdNotifications();
  try {
    rows[0] = issue("CORE-1", { labels: ["epic"], title: "Payments" });
    await act(async () => saved.resolve({ ...savedIssue("CORE-1"), ...rows[0] }));
    await afterFrameAndTasks();
    notifications.tell();
    await screen.findByRole("link", { name: "CORE-1 · Payments" });
  } finally {
    notifications.tell();
  }
  await afterFrameAndTasks();
  expect(actions).not.toBeInTheDocument();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Epic actions" }));
});

test("Rename epic submitted in its dialog hands the focus on when its write lands past the press's bound", async () => {
  jest.useFakeTimers();
  try {
    const saved = Promise.withResolvers<Issue>();
    const patch = answerIssuePatches().mockImplementation(() => saved.promise);
    const stopFixup = emulateChromiumFocusFixup();
    restores.push(() => patch.mockRestore(), stopFixup);
    const rows = [
      issue("CORE-1", { labels: ["epic"], title: "Platform" }),
      issue("CORE-2", { parent: "CORE-1" }),
    ];
    table(rows, "?group=epic", { inMain: true });
    const user = userOnFakeClock();
    await tick(100);
    const actions = screen.getByRole("button", { name: "Epic actions" });
    act(() => actions.focus());
    await user.keyboard("{Enter}");
    act(() => screen.getByRole("button", { name: "Rename" }).focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Rename the epic" });
    const name = within(dialog).getByRole("textbox", { name: "Name" });
    act(() => name.focus());
    await user.clear(name);
    await user.type(name, "Payments");
    await user.keyboard("{Enter}");
    expect(patch).toHaveBeenCalledWith("CORE-1", { title: "Payments" }, expect.anything());
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(actions);
    await tick(SEND_DEADLINE_MS + REQUEST_DEADLINE_MS + 10_000, 5_000);
    rows[0] = issue("CORE-1", { labels: ["epic"], title: "Payments" });
    await act(async () => saved.resolve({ ...savedIssue("CORE-1"), ...rows[0] }));
    await tick(2_000);
    expect(screen.getByRole("link", { name: "CORE-1 · Payments" })).toBeInTheDocument();
    expect(actions).not.toBeInTheDocument();
    expect(
      document.activeElement === screen.getByRole("button", { name: "Epic actions" }),
      `Focus was ${focusedName()}`
    ).toBe(true);
  } finally {
    realClock();
  }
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
  await user.click(screen.getByRole("button", { name: "Filter" }));
  await user.click(screen.getByRole("button", { name: "Unclaimed" }));
  await waitFor(() =>
    expect(screen.getByTestId("route-search").textContent).toContain("unclaimed=1")
  );
  await waitFor(() => expect(screen.queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull());
  expect(screen.getByRole("row", { name: "CORE-2 Work CORE-2" })).toBeDefined();
  expect(within(listBar()).getByRole("button", { name: "Remove Unclaimed filter" })).toBeDefined();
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

test("an open epic is an ordinary row, and a group heading only when grouped by Epic", async () => {
  const user = userEvent.setup();
  table([
    issue("CORE-1", { labels: ["epic"], title: "Platform" }),
    issue("CORE-2", { parent: "CORE-1" }),
  ]);
  await screen.findByRole("row", { name: "CORE-1 Platform" });
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-1" }));
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
  await groupRowsBy(user, "Epic");
  await waitFor(() => expect(screen.queryByRole("row", { name: "CORE-1 Platform" })).toBeNull());
  expect(screen.getByRole("link", { name: "CORE-1 · Platform" })).toBeDefined();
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

test("a bulk action keeps at most eight writes in flight", async () => {
  const user = userEvent.setup();
  const gates: (() => void)[] = [];
  let running = 0;
  let peak = 0;
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    running += 1;
    peak = Math.max(peak, running);
    const gate = Promise.withResolvers<void>();
    gates.push(gate.resolve);
    await gate.promise;
    running -= 1;
    return savedIssue(request.path.split("/").at(-1) ?? "CORE-1") as never;
  });
  restores.push(() => send.mockRestore());
  const keys = Array.from({ length: 20 }, (_, index) => `CORE-${index + 1}`);
  table(keys.map((key) => issue(key, { parent: null })));
  await screen.findByRole("checkbox", { name: "Select CORE-1" });
  await user.click(screen.getByRole("checkbox", { name: "Select every row on this page" }));
  await user.click(screen.getByRole("button", { name: "Take out of epic" }));
  await waitFor(() => expect(gates.length).toBe(8));
  for (let index = 0; index < keys.length; index += 1) {
    await waitFor(() => expect(gates.length).toBeGreaterThan(index));
    gates[index]?.();
  }
  await waitFor(() => expect(send.mock.calls.length).toBe(keys.length));
  expect(peak).toBeLessThanOrEqual(8);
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

test("an epic left with no children is still a row while grouped by epic", async () => {
  const user = userEvent.setup();
  const rows = [
    issue("CORE-1", { labels: ["epic"], title: "Source" }),
    issue("CORE-2", { parent: "CORE-1" }),
  ];
  const send = spyOn(api, "send").mockImplementation(async () => {
    rows[1] = issue("CORE-2");
    return savedIssue("CORE-2") as never;
  });
  restores.push(() => send.mockRestore());
  table(rows, "?group=epic");
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("button", { name: "Take out of epic" }));
  const row = await screen.findByRole("row", { name: "CORE-1 Source" });
  expect(within(row).getByRole("checkbox", { name: "Select CORE-1" })).toBeDefined();
});

test("an epic whose children a status filter hides keeps its own row while grouped by epic", async () => {
  table(
    [
      issue("CORE-1", { labels: ["epic"], status: "triage", title: "Telemetry rollout" }),
      issue("CORE-2", { parent: "CORE-1", status: "todo", title: "Wire the exporter" }),
    ],
    "?group=epic&status=triage"
  );
  expect(await screen.findByRole("row", { name: "CORE-1 Telemetry rollout" })).toBeDefined();
  expect(screen.queryByRole("row", { name: "CORE-2 Wire the exporter" })).toBeNull();
});

test("a Labels filter of epic shows the epics while grouped by epic", async () => {
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Telemetry rollout" }),
      issue("CORE-2", { parent: "CORE-1", title: "Wire the exporter" }),
    ],
    "?group=epic&label=epic&nofilter=1"
  );
  expect(await screen.findByRole("row", { name: "CORE-1 Telemetry rollout" })).toBeDefined();
  expect(screen.queryByRole("row", { name: "CORE-2 Wire the exporter" })).toBeNull();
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

test("Start all its queued issues next moves the epic's queued children and reports it", async () => {
  const user = userEvent.setup();
  const sent: { path: string; body: unknown }[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    sent.push({ path: request.path, body: request.body });
    return savedIssue("CORE-3") as never;
  });
  restores.push(() => send.mockRestore());
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Queue epic" }),
      issue("CORE-2", { labels: ["legion"], rank: "a", title: "Ahead of the epic" }),
      issue("CORE-3", { labels: ["legion"], parent: "CORE-1", rank: "b", title: "Behind" }),
    ],
    "?group=epic"
  );
  const heading = (await screen.findByRole("link", { name: "CORE-1 · Queue epic" })).closest("tr");
  if (!heading) throw new Error("The epic has no heading row");
  await user.click(within(heading).getByRole("button", { name: "Epic actions" }));
  await user.click(screen.getByRole("button", { name: "Start all its queued issues next" }));
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain("now starts next")
  );
  expect(sent).toEqual([{ path: "/api/v1/issues/CORE-3", body: { rank: { before: "CORE-2" } } }]);
});

test("Finish retries a refused action's writes eight at a time", async () => {
  const user = userEvent.setup();
  let inFlight = 0;
  let peak = 0;
  let refuse = true;
  const held: (() => void)[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    if (request.path.endsWith("/status-change"))
      return { issue: savedIssue("CORE-98"), changed: [] } as never;
    if (refuse) throw new ApiError(403, { error: "refused", code: "FORBIDDEN" });
    inFlight += 1;
    peak = Math.max(peak, inFlight);
    const holding = Promise.withResolvers<void>();
    held.push(holding.resolve);
    await holding.promise;
    inFlight -= 1;
    return savedIssue("CORE-1") as never;
  });
  restores.push(() => send.mockRestore());
  const children = Array.from({ length: 20 }, (_, index) =>
    issue(`CORE-${index + 1}`, { parent: "CORE-98" })
  );
  const { client } = table(
    [
      issue("CORE-98", { labels: ["epic"], title: "Merge source" }),
      issue("CORE-99", { labels: ["epic"], title: "Merge target" }),
      ...children,
    ],
    "?group=epic"
  );
  const heading = (await screen.findByRole("link", { name: "CORE-98 · Merge source" })).closest(
    "tr"
  );
  if (!heading) throw new Error("The source epic has no heading row");
  await user.click(within(heading).getByRole("button", { name: "Epic actions" }));
  await user.click(screen.getByRole("button", { name: pickNamed("Merge into another epic") }));
  await user.click(screen.getByRole("option", { name: "Merge target" }));
  await user.click(screen.getByRole("button", { name: "Merge…" }));
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: /^Merge$/,
    })
  );
  await screen.findByRole("alert");
  refuse = false;
  expect(
    writesOf(client)
      .rows()
      .filter((write) => write.status === "refused").length
  ).toBeGreaterThan(8);
  const interrupted = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(interrupted).getByRole("button", { name: "Finish" }));
  await waitFor(() => expect(inFlight).toBe(8));
  expect(peak).toBe(8);
  for (const resolve of held.splice(0)) resolve();
  await waitFor(() => expect(peak).toBe(8));
});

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
      sizing: { title: 360, name: 200, key: 10, status: 3000, project: 140 },
      order: ["status", "name", "key", "status", "moved"],
      visibility: { labels: false, name: false, key: false, updated: true, advances: true },
      kept: 1,
    })
  );
  table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(localStorage.getItem("dispatch.project-table.CORE")).toBe(
    '{"sizing":{"title":360},"order":["status","key"],"visibility":{"updated":true,"labels":false},"kept":1}'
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
  "Epic 220px -",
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
    JSON.stringify({ sizing: { epic: 300, status: 50 } })
  );
  const cells = await headerLayout(1400);
  expect(cells).toContain("Epic 300px -");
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

test("a retried Move reports in the ordinary wording while an action waits to be finished", async () => {
  const user = userEvent.setup();
  interruptedBy({
    id: "waiting",
    kind: "startNext",
    project: "CORE",
    keys: ["CORE-2"],
    writes: {},
  });
  let refused = false;
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    if (!refused) {
      refused = true;
      throw new ApiError(403, { error: "refused", code: "FORBIDDEN" });
    }
    return savedIssue(request.path.split("/").at(-1) ?? "CORE-1") as never;
  });
  restores.push(() => send.mockRestore());
  const { client } = table([issue("CORE-1"), issue("CORE-2", { labels: ["legion"] })]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "Take out of epic" }));
  await screen.findByRole("alert");
  const retry = writesOf(client)
    .rows()
    .find((write) => write.status === "refused");
  if (!retry) throw new Error("The refused move was lost");
  writesOf(client).retry(retry.id);
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain("All changes saved")
  );
  expect(screen.getByRole("region", { name: "Interrupted table action" })).toBeDefined();
});

test("a resumed merge posts no second reason when the source already holds it", async () => {
  const user = userEvent.setup();
  const paths: string[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    paths.push(request.path);
    return savedIssue("CORE-1") as never;
  });
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([
    { message: { body: "Merged into CORE-2 (“Target”) from the issues table." } },
  ] as never);
  restores.push(() => {
    send.mockRestore();
    messages.mockRestore();
  });
  interruptedBy({
    id: "merging",
    kind: "merge",
    project: "CORE",
    keys: [],
    source: "CORE-1",
    target: "CORE-2",
    writes: {},
  });
  table([
    issue("CORE-1", { labels: ["epic"], title: "Source" }),
    issue("CORE-2", { labels: ["epic"], title: "Target" }),
  ]);
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() =>
    expect(paths).toEqual(["/api/v1/issues/CORE-1/status-change", "/api/v1/issues/CORE-1"])
  );
  expect(paths.some((path) => path.endsWith("/messages"))).toBe(false);
});

test("a resumed merge whose discarded reason never landed posts it before closing", async () => {
  const user = userEvent.setup();
  const paths: string[] = [];
  let refuseReason = true;
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    paths.push(request.path);
    if (refuseReason && request.path.endsWith("/messages"))
      throw new ApiError(403, { error: "Message refused", code: "FORBIDDEN" });
    return savedIssue("CORE-1") as never;
  });
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([]);
  restores.push(() => {
    send.mockRestore();
    messages.mockRestore();
  });
  const { client } = table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Source" }),
      issue("CORE-2", { labels: ["epic"], title: "Target" }),
    ],
    "?group=epic"
  );
  const source = (await screen.findByRole("link", { name: "CORE-1 · Source" })).closest("tr");
  if (!source) throw new Error("The source epic has no heading row");
  await user.click(within(source).getByRole("button", { name: "Epic actions" }));
  await user.click(screen.getByRole("button", { name: pickNamed("Merge into another epic") }));
  await user.click(screen.getByRole("option", { name: "Target" }));
  await user.click(screen.getByRole("button", { name: "Merge…" }));
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: /^Merge$/,
    })
  );
  await screen.findByRole("alert");
  const refused = writesOf(client)
    .rows()
    .find((write) => write.status === "refused");
  if (!refused) throw new Error("The merge reason was not refused");
  act(() => {
    writesOf(client).discard(refused.id);
  });
  refuseReason = false;
  await waitFor(() => expect(interruptedAction()?.writes.reason).toBeUndefined());
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() =>
    expect(paths).toEqual([
      "/api/v1/issues/CORE-1/status-change",
      "/api/v1/issues/CORE-1/messages",
      "/api/v1/issues/CORE-1/status-change",
      "/api/v1/issues/CORE-1/messages",
      "/api/v1/issues/CORE-1",
    ])
  );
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

test("an arrow key on the move or merge list's trigger writes nothing", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-3") as never);
  restores.push(() => send.mockRestore());
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Source" }),
      issue("CORE-2", { labels: ["epic"], title: "Target" }),
      issue("CORE-3", { parent: "CORE-1" }),
    ],
    "?group=epic"
  );
  const source = (await screen.findByRole("link", { name: "CORE-1 · Source" })).closest("tr");
  if (!source) throw new Error("The source epic has no heading row");
  await user.click(within(source).getByRole("button", { name: "Epic actions" }));
  const merge = screen.getByRole("button", { name: pickNamed("Merge into another epic") });
  merge.focus();
  await user.keyboard("{ArrowDown}");
  expect(merge).toHaveAttribute("aria-expanded", "true");
  expect(send).not.toHaveBeenCalled();
  expect(screen.queryByRole("dialog", { name: "Merge this epic?" })).toBeNull();
  await user.keyboard("{Escape}");

  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
  const move = screen.getByRole("button", { name: pickNamed("Move to epic") });
  move.focus();
  await user.keyboard("{ArrowDown}");
  expect(move).toHaveAttribute("aria-expanded", "true");
  expect(send).not.toHaveBeenCalled();
  await user.click(screen.getByRole("option", { name: "Target" }));
  expect(send).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: /^Move$/ }));
  await waitFor(() => expect(send).toHaveBeenCalled());
});

function textBoxes(): Element[] {
  return [
    ...document.querySelectorAll('input[type="search"], input[type="text"], input:not([type])'),
  ];
}

function listOf(box: Element): HTMLElement {
  const id = box.getAttribute("aria-controls");
  const list =
    (id === null ? null : document.getElementById(id)) ??
    box.closest('[role="listbox"], [role="dialog"], [data-anchored-panel]');
  if (!(list instanceof HTMLElement)) throw new Error("the text box sits in no list");
  return list;
}

function picks(list: HTMLElement, name: RegExp): HTMLElement[] {
  return [
    ...within(list).queryAllByRole("option", { name }),
    ...within(list).queryAllByRole("button", { name }),
  ];
}

test("the List's Move to epic and Merge into another epic each hold a text box that narrows the epics", async () => {
  const user = userEvent.setup();
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Source" }),
      issue("CORE-2", { labels: ["epic"], title: "Target" }),
      issue("CORE-4", { labels: ["epic"], title: "Rollout" }),
      issue("CORE-3", { parent: "CORE-1" }),
    ],
    "?group=epic"
  );
  const source = (await screen.findByRole("link", { name: "CORE-1 · Source" })).closest("tr");
  if (!source) throw new Error("The source epic has no heading row");
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
  for (const [name, open] of [
    ["Move to epic", async () => undefined],
    [
      "Merge into another epic",
      async () => {
        await user.click(within(source).getByRole("button", { name: "Epic actions" }));
      },
    ],
  ] as const) {
    await open();
    const before = new Set(textBoxes());
    const control = screen.getByLabelText(name);
    await user.click(control);
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, `${name} holds no text box of its own`).toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    await user.type(own[0] as HTMLElement, "Targ");
    await waitFor(() =>
      expect(picks(list, /Rollout/), `"Targ" leaves Rollout in ${name}`).toHaveLength(0)
    );
    expect(picks(list, /Target/).length, `"Targ" takes Target out of ${name}`).toBeGreaterThan(0);
    await user.keyboard("{Escape}");
  }
});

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

test("a row's Start next says it is busy while its write is out", async () => {
  const user = userEvent.setup();
  const write = Promise.withResolvers<Issue>();
  const send = spyOn(api, "send").mockImplementation(() => write.promise as never);
  restores.push(() => send.mockRestore());
  table(
    [
      issue("CORE-1", { labels: ["legion"], rank: "B" }),
      issue("CORE-2", { labels: ["legion"], rank: "C" }),
    ],
    "",
    { inMain: true }
  );
  const row = await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const startNext = within(row).getByRole("button", { name: "Start next" });
  expect(startNext).not.toHaveAttribute("aria-busy");
  await user.click(startNext);
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
  expect(startNext).toHaveAttribute("aria-busy", "true");
  expect(startNext).toHaveAttribute("aria-disabled", "true");
  await act(async () => write.resolve(savedIssue("CORE-2")));
  await afterFrameAndTasks();
});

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
  ["renamed", { title: "Payments and billing" }],
  ["closed", { status: "done" as const }],
])("a resumed merge whose target was %s posts no second reason", async (_name, change) => {
  const user = userEvent.setup();
  const paths: string[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    paths.push(request.path);
    return savedIssue("CORE-1") as never;
  });
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([
    { message: { body: "Merged into CORE-2 (“Payments”) from the issues table." } },
  ] as never);
  restores.push(() => {
    send.mockRestore();
    messages.mockRestore();
  });
  interruptedBy({
    id: "merging",
    kind: "merge",
    project: "CORE",
    keys: [],
    source: "CORE-1",
    target: "CORE-2",
    reasonBody: "Merged into CORE-2 (“Payments”) from the issues table.",
    writes: {},
  });
  table([
    issue("CORE-1", { labels: ["epic"], title: "Source" }),
    issue("CORE-2", { labels: ["epic"], title: "Payments", ...change }),
  ]);
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() =>
    expect(paths).toEqual(["/api/v1/issues/CORE-1/status-change", "/api/v1/issues/CORE-1"])
  );
  expect(paths.some((path) => path.endsWith("/messages"))).toBe(false);
});

test("a loaded epic stays when a later read of it gets no answer, and is unknown when Dispatch refuses it", async () => {
  const get = spyOn(api, "getIssue").mockImplementation(
    async (key: string) => ({ ...savedIssue(key), labels: ["epic"], title: `Epic ${key}` }) as never
  );
  restores.push(() => get.mockRestore());
  const { client } = table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  act(() => {
    client.setQueryData(projectIssuesQuery("CORE", [], true).queryKey, [
      issue("CORE-1", { parent: "CORE-9" }),
    ]);
  });
  await screen.findByText(/Epic CORE-9/u);
  const readAgain = (error: Error) => {
    get.mockRejectedValue(error);
    return act(async () => {
      await client.invalidateQueries({ queryKey: issueQuery("CORE-9").queryKey });
      await client.invalidateQueries({ queryKey: ["issue-ancestors"] });
    });
  };
  const reads = get.mock.calls.length;
  await readAgain(noAnswer());
  expect(get.mock.calls.length).toBeGreaterThan(reads);
  expect(screen.getByText(/Epic CORE-9/u)).toBeVisible();
  expect(screen.queryByText(/^Could not load/u)).toBeNull();

  await readAgain(refusal());
  expect(screen.queryByText(/Epic CORE-9/u)).toBeNull();
  expect(screen.getByText("Unknown epic")).toBeVisible();
  expect(screen.getByText(/^Could not load 1 ancestor;/u)).toBeVisible();
});

test("one unreadable ancestor leaves every other row its epic", async () => {
  const get = spyOn(api, "getIssue").mockImplementation(async (key: string) =>
    key === "CORE-99"
      ? Promise.reject(new Error("404 NOT_FOUND"))
      : ({ ...savedIssue(key), labels: ["epic"], title: `Epic ${key}` } as never)
  );
  restores.push(() => get.mockRestore());
  const { client } = table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  act(() => {
    client.setQueryData(
      projectIssuesQuery("CORE", [], true).queryKey,
      Array.from({ length: 12 }, (_, index) =>
        issue(`CORE-${index + 1}`, { parent: index === 0 ? "CORE-99" : `CORE-${100 + index}` })
      )
    );
  });
  expect((await screen.findByRole("alert")).textContent).toContain("Could not load 1 ancestor");
  await waitFor(() => expect(screen.getAllByText("Unknown epic").length).toBe(1));
});

test.each([
  ["a heading with no rows left on the page is dropped", 24, "Epic two"],
  ["a heading showing part of its group counts what is here", 20, "3 of 20 issues"],
])("%s", async (_name, first, expected) => {
  const epics = [
    issue("CORE-1", { labels: ["epic"], title: "Epic one" }),
    issue("CORE-2", { labels: ["epic"], title: "Epic two" }),
  ];
  const leaves = [
    ...Array.from({ length: first }, (_, index) =>
      issue(`CORE-1${String(index).padStart(2, "0")}`, { parent: "CORE-1" })
    ),
    ...Array.from({ length: 20 }, (_, index) =>
      issue(`CORE-2${String(index).padStart(2, "0")}`, { parent: "CORE-2" })
    ),
  ];
  table([...epics, ...leaves], "?group=epic&size=25");
  await screen.findByRole("row", { name: "CORE-100 Work CORE-100" });
  const rows = [...document.querySelectorAll("tbody tr")].filter(
    (row) => row.querySelector("td[colspan]") !== null || row.hasAttribute("data-issue-row")
  );
  const isHeading = (row: Element | undefined) =>
    row !== undefined && row.querySelector("td[colspan]") !== null;
  expect(isHeading(rows.at(-1))).toBe(false);
  for (const [index, row] of rows.entries())
    if (isHeading(row)) expect(isHeading(rows[index + 1])).toBe(false);
  if (expected === "Epic two") expect(headings().join(" | ")).not.toContain(expected);
  else expect(headings().join(" | ")).toContain(expected);
});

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

test("Finish completes when a refused write was retried from Pending changes", async () => {
  const user = userEvent.setup();
  let refuse = true;
  const send = spyOn(api, "send").mockImplementation(async () => {
    if (refuse) throw new ApiError(403, { error: "refused", code: "FORBIDDEN" });
    return savedIssue("CORE-2") as never;
  });
  restores.push(() => send.mockRestore());
  const { client } = table([
    issue("CORE-1", { labels: ["epic"], title: "Epic" }),
    issue("CORE-2", { labels: ["legion"], rank: "b" }),
    issue("CORE-3", { labels: ["legion"], rank: "a" }),
  ]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(
    within(screen.getByRole("toolbar")).getByRole("button", { name: /^Start next$/ })
  );
  await screen.findByRole("alert");
  refuse = false;
  const refused = writesOf(client)
    .rows()
    .find((write) => write.status === "refused");
  if (!refused) throw new Error("The rank write was not refused");
  act(() => {
    writesOf(client).retry(refused.id);
  });
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() =>
    expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull()
  );
});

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

async function longSortedList(own = 1, others: readonly number[] = [2]) {
  const rows = [
    issue("CORE-1", { priority: own }),
    ...others.flatMap((priority, level) =>
      Array.from({ length: 40 }, (_, index) =>
        issue(`CORE-${level * 40 + index + 2}`, { priority })
      )
    ),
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
    '{"sizing":{},"order":[],"visibility":{"updated":false,"project":false,"advances":false}}'
  );
  expect(localStorage.getItem("dispatch.project-table.priority:PRI-7")).toBeNull();
});

test("a scoped table offers no epic action, because an epic belongs to a project", async () => {
  const user = userEvent.setup();
  table(
    [
      issue("CORE-2", { advances: [{ id: "PRI-7", inherited: false }] }),
      issue("OPS-3", { advances: [{ id: "PRI-7", inherited: false }] }),
    ],
    "",
    undefined,
    { listing: { advances: "PRI-7" }, stateKey: "w" }
  );
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(screen.getByRole("checkbox", { name: "Select OPS-3" }));
  expect(screen.queryByRole("button", { name: "New epic from these" })).toBeNull();
  expect(screen.getByRole("button", { name: "Start next" })).toBeDefined();
  expect(screen.getByRole("button", { name: "Take out of epic" })).toBeDefined();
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

test("the narrowing chip shows the picked issues alone, and its remove gives the table back", async () => {
  const user = userEvent.setup();
  table(
    [issue("CORE-1"), issue("CORE-2"), issue("CORE-3")],
    "?only=CORE-1,CORE-3&onlyLabel=Finished+last+week&nofilter=1"
  );
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-3"]);
  const chip = screen.getByRole("button", { name: "Remove Showing: Finished last week filter" });
  expect(chip).toHaveAttribute("aria-pressed", "true");
  expect(chip.textContent).toContain("Finished last week");
  expect(chip.textContent).toContain("2 of 2 issues");
  await user.click(chip);
  await waitFor(() => expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-2", "CORE-3"]));
  expect(screen.getByTestId("route-search").textContent).not.toContain("only=");
  expect(screen.queryByRole("button", { name: /^Remove Showing: / })).toBeNull();
});

test("the narrowing chip counts the picked issues only once the table has loaded them", async () => {
  const picked = "?only=CORE-1,CORE-3&onlyLabel=Finished+last+week&nofilter=1";
  const count = () => {
    const chip = screen.getByRole("button", { name: "Remove Showing: Finished last week filter" });
    expect(chip.textContent).toContain("Showing: Finished last week");
    return chip.textContent?.match(/\d+ of \d+ issues?/)?.[0];
  };
  const open = Promise.withResolvers<IssueSummary[]>();
  const full = Promise.withResolvers<IssueSummary[]>();
  const { view } = table([], picked, { full: full.promise, open: open.promise });
  expect(await screen.findByRole("status", { name: "Loading issues" })).toBeDefined();
  expect(count()).toBeUndefined();
  open.resolve([issue("CORE-1"), issue("CORE-2")]);
  await screen.findByText("Loading closed issues…");
  expect(count()).toBeUndefined();
  full.resolve([issue("CORE-1"), issue("CORE-2"), issue("CORE-3", { status: "done" })]);
  await waitFor(() => expect(count()).toBe("2 of 2 issues"));
  view.unmount();

  const failing = Promise.withResolvers<IssueSummary[]>();
  table([], picked, {
    full: Promise.withResolvers<IssueSummary[]>().promise,
    open: failing.promise,
  });
  failing.reject(new Error("the listing is down"));
  expect(await screen.findByRole("button", { name: "Retry loading issues" })).toBeDefined();
  expect(count()).toBeUndefined();
});

test("a column filter is a chip of the row, counted by the trigger, while its column is hidden", async () => {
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
  const chip = () => screen.getByRole("button", { name: "Remove Label: frontend filter" });
  expect(screen.getAllByRole("button", { name: /^Remove .* filter$/ }).length).toBe(1);
  expect(chip()).toBeDefined();
  expect(screen.getByRole("button", { name: "Filter · 1" })).toBeDefined();

  await user.click(screen.getByRole("button", { name: "Columns" }));
  await user.click(screen.getByRole("checkbox", { name: "Labels" }));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("button", { name: /^Filter Labels/ })).toBeNull());
  expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-3"]);
  expect(screen.getByRole("button", { name: "Filter · 1" })).toBeDefined();
  await user.click(chip());
  await waitFor(() => expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-2", "CORE-3"]));
  expect(screen.getByTestId("route-search").textContent).not.toContain("label=");
  expect(screen.getByRole("button", { name: "Filter" })).toBeDefined();
});

test("the open statuses draw no chip, and taking a Status chip off goes back to them", async () => {
  const user = userEvent.setup();
  const { listing } = table([issue("CORE-1"), issue("CORE-2", { status: "done" })], "?status=done");
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const chip = screen.getByRole("button", { name: "Remove Status: Done filter" });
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

function epicIssue(key: string, title: string, status: string): Issue {
  return {
    ...savedIssue(key),
    closed_at: status === "done" ? "2026-09-10T00:00:00Z" : null,
    labels: ["epic"],
    status,
    title,
  };
}

type EpicWrite = readonly [
  route: "create" | "message" | "PATCH" | "status-change",
  key: string,
  body: unknown,
];

function answerMergeReasons(sent: EpicWrite[]) {
  answerRoute<(key: string, body: unknown) => Promise<unknown>>(
    "POST",
    "/api/v1/issues/*/messages"
  ).mockImplementation(async (key, body) => {
    sent.push(["message", key, body]);
    return {};
  });
}

function answerEpicWrites(epics: readonly Issue[]): EpicWrite[] {
  const sent: EpicWrite[] = [];
  const held = (key: string) => epics.find((epic) => epic.key === key) ?? savedIssue(key);
  answerStatusChanges().mockImplementation(async (key, input) => {
    sent.push(["status-change", key, input]);
    const now = held(key);
    const moved: Issue = { ...now, closed_at: null, status: "in_progress" };
    const entry = { key, parent: null, previous_last_seq: now.last_seq, status: "in_progress" };
    return input.dry_run
      ? { changed: [entry], issue: now }
      : { changed: [{ ...entry, issue: moved }], issue: moved };
  });
  answerIssuePatches().mockImplementation(async (key, input) => {
    sent.push(["PATCH", key, input]);
    return savedIssue(key);
  });
  answerMergeReasons(sent);
  const create = spyOn(api, "createIssue").mockImplementation(async (input) => {
    sent.push(["create", "CORE-10", input]);
    return held("CORE-10");
  });
  restores.push(() => create.mockRestore());
  return sent;
}

const reopenDryRun = { dry_run: true, status: "in_progress" };
const reopen = { status: "in_progress" };
const sourceDoneDryRun = { dry_run: true, status: "done" };

async function moveToEpic(user: UserEvent, key: string, epic: string) {
  await user.click(await screen.findByRole("checkbox", { name: `Select ${key}` }));
  await pick(user, "Move to epic", epic);
  await user.click(screen.getByRole("button", { name: "Move" }));
}

async function newEpicOf(user: UserEvent, key: string, title: string) {
  await user.click(await screen.findByRole("checkbox", { name: `Select ${key}` }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await nameTheEpic(user, title);
}

async function mergeInto(
  user: UserEvent,
  source: string,
  target: string,
  picked?: () => Promise<void>
) {
  const link = await screen.findByRole("link", { name: new RegExp(`^${source} · `) });
  const heading = link.closest("tr");
  if (!heading) throw new Error(`The epic ${source} has no heading row`);
  const trigger = within(heading).getByRole("button", { name: "Epic actions" });
  await user.click(trigger);
  await pick(user, "Merge into another epic", target);
  await picked?.();
  await user.click(screen.getByRole("button", { name: "Merge…" }));
  return { heading, trigger };
}

async function noticeOnceDone(text: string, region = "Project issues") {
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: region })).getByRole("status").textContent
    ).toContain(text)
  );
}

interface EpicActionCase {
  readonly action: string;
  readonly rows: () => IssueSummary[];
  readonly search: string;
  readonly run: (user: UserEvent) => Promise<void>;
  readonly sent: EpicWrite[];
}

const quietActions: (EpicActionCase & { readonly said: string })[] = [
  {
    action: "Move to epic",
    rows: () => [
      issue("CORE-1", { status: "in_progress" }),
      issue("CORE-9", { labels: ["epic"], status: "backlog", title: "Platform" }),
    ],
    search: "",
    run: (user: UserEvent) => moveToEpic(user, "CORE-1", "Platform"),
    said: "Moved CORE-1 “Work CORE-1” to the epic “Platform”.",
    sent: [["PATCH", "CORE-1", { parent: "CORE-9" }]],
  },
  {
    action: "New epic",
    rows: () => [issue("CORE-1", { status: "in_progress" })],
    search: "",
    run: (user: UserEvent) => newEpicOf(user, "CORE-1", "Platform"),
    said: "Made the epic “Platform” from CORE-1 “Work CORE-1”.",
    sent: [
      ["create", "CORE-10", { labels: ["epic"], project: "CORE", title: "Platform" }],
      ["PATCH", "CORE-1", { parent: "CORE-10" }],
    ],
  },
  {
    action: "Merge",
    rows: () => [
      issue("CORE-1", { labels: ["epic"], status: "backlog", title: "Source" }),
      issue("CORE-2", { labels: ["epic"], status: "backlog", title: "Target" }),
      issue("CORE-3", { parent: "CORE-1", status: "in_progress" }),
    ],
    search: "?group=epic",
    run: async (user: UserEvent) => {
      await mergeInto(user, "CORE-1", "Target");
      await user.click(
        within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole(
          "button",
          { name: "Merge" }
        )
      );
    },
    said: "Merged “Source” into “Target”.",
    sent: [
      ["status-change", "CORE-1", sourceDoneDryRun],
      ["PATCH", "CORE-3", { parent: "CORE-2" }],
      ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
      ["PATCH", "CORE-1", { status: "done" }],
    ],
  },
];

test.each(quietActions)(
  "$action over an issue in progress under an open epic asks no reopen question",
  async (action) => {
    const user = userEvent.setup();
    const sent = answerEpicWrites([
      epicIssue("CORE-2", "Target", "backlog"),
      epicIssue("CORE-9", "Platform", "backlog"),
      epicIssue("CORE-10", "Platform", "triage"),
    ]);
    table(action.rows(), action.search);
    await action.run(user);
    await noticeOnceDone(action.said);
    expect(sent).toEqual(action.sent);
  }
);

async function closeOncePicked(
  user: UserEvent,
  client: QueryClient,
  rows: IssueSummary[],
  key: string,
  title: string
) {
  rewrite(rows, key, { closed_at: "2026-09-10T00:00:00Z", status: "done" });
  await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  await user.click(screen.getByRole("button", { name: pickNamed("Move to epic") }));
  await waitFor(() => expect(screen.queryByRole("option", { name: title })).toBeNull());
  await user.keyboard("{Escape}");
}

test.each([
  ["the open listing", ""],
  ["every issue", "?nofilter=1"],
])(
  "Move to epic into an epic closed since it was picked asks to reopen it, over %s",
  async (_listing, search) => {
    const user = userEvent.setup();
    const sent = answerEpicWrites([epicIssue("CORE-9", "Platform", "done")]);
    const rows = [
      issue("CORE-1"),
      issue("CORE-9", { labels: ["epic"], status: "backlog", title: "Platform" }),
    ];
    const { client } = table(rows, search);
    await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
    const trigger = screen.getByRole("button", { name: pickNamed("Move to epic") });
    await pick(user, "Move to epic", "Platform");
    expect(within(trigger).getByText("Platform")).toHaveAttribute("title", "Platform");
    await closeOncePicked(user, client, rows, "CORE-9", "Platform");
    await user.click(screen.getByRole("button", { name: "Move" }));
    const dialog = await screen.findByRole("dialog", { name: "Reopen CORE-9 too?" });
    expect(dialog.textContent).toContain(
      "The epic CORE-9 “Platform” is done. A done epic holds no open issue. Before the move, Dispatch makes these changes:"
    );
    expect(within(dialog).getByRole("list", { name: "Changes" }).textContent).toBe(
      "CORE-9 “Platform” moves to In progress"
    );
    await user.click(within(dialog).getByRole("button", { name: "Reopen it too" }));
    await noticeOnceDone("Moved CORE-1 “Work CORE-1” to the epic");
    expect(sent).toEqual([
      ["status-change", "CORE-9", reopenDryRun],
      ["status-change", "CORE-9", reopen],
      ["PATCH", "CORE-1", { parent: "CORE-9" }],
    ]);
  }
);

test("Move to epic into an epic moved under a closed issue and closed since it was picked names each closed issue above it as above the epic in its question to reopen it", async () => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([]);
  const epic = { ...epicIssue("CORE-9", "Platform", "done"), parent: "CORE-8" };
  const changed = [
    { key: "CORE-9", parent: "CORE-8", previous_last_seq: 2, status: "in_progress" },
    { key: "CORE-8", parent: "ROOT-1", previous_last_seq: 2, status: "in_progress" },
    { key: "ROOT-1", parent: null, previous_last_seq: 2, status: "in_progress" },
  ];
  answerStatusChanges().mockImplementation(async (key, input) => {
    sent.push(["status-change", key, input]);
    if (input.dry_run) return { changed, issue: epic };
    const moved: Issue = { ...epic, closed_at: null, status: "in_progress" };
    return {
      changed: changed.map((entry) => ({
        ...entry,
        issue: {
          ...savedIssue(entry.key),
          closed_at: null,
          parent: entry.parent,
          status: entry.status,
        },
      })),
      issue: moved,
    };
  });
  const rows = [
    issue("CORE-1"),
    issue("CORE-8", { status: "in_progress", title: "Roadmap" }),
    issue("CORE-9", { labels: ["epic"], status: "backlog", title: "Platform" }),
  ];
  const { client } = table(rows, "?nofilter=1");
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await pick(user, "Move to epic", "Platform");
  rewrite(rows, "CORE-8", { closed_at: "2026-09-10T00:00:00Z", status: "done" });
  rewrite(rows, "CORE-9", { parent: "CORE-8" });
  await closeOncePicked(user, client, rows, "CORE-9", "Platform");
  await user.click(screen.getByRole("button", { name: "Move" }));
  const dialog = await screen.findByRole("dialog", { name: "Reopen CORE-9 too?" });
  expect(
    within(within(dialog).getByRole("list", { name: "Changes" }))
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual([
    "CORE-9 “Platform” moves to In progress",
    "CORE-8 “Roadmap”, above CORE-9, moves to In progress",
    "ROOT-1, above CORE-9, moves to In progress",
  ]);
  await user.click(within(dialog).getByRole("button", { name: "Reopen it too" }));
  await noticeOnceDone("Moved CORE-1 “Work CORE-1” to the epic");
  expect(sent).toEqual([
    ["status-change", "CORE-9", reopenDryRun],
    ["status-change", "CORE-9", reopen],
    ["PATCH", "CORE-1", { parent: "CORE-9" }],
  ]);
});

test("Move to epic's question to reopen an epic closed since it was picked, cancelled, writes nothing", async () => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([epicIssue("CORE-9", "Platform", "done")]);
  const rows = [
    issue("CORE-1"),
    issue("CORE-9", { labels: ["epic"], status: "backlog", title: "Platform" }),
  ];
  const { client } = table(rows);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await pick(user, "Move to epic", "Platform");
  await closeOncePicked(user, client, rows, "CORE-9", "Platform");
  await user.click(screen.getByRole("button", { name: "Move" }));
  const dialog = await screen.findByRole("dialog", { name: "Reopen CORE-9 too?" });
  await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent).toEqual([["status-change", "CORE-9", reopenDryRun]]);
  expect(
    within(screen.getByRole("region", { name: "Project issues" })).queryByRole("status")
  ).toBeNull();
});

const madeEpic = {
  id: "made",
  kind: "newEpic",
  project: "CORE",
  keys: ["CORE-1"],
  target: "CORE-9",
  writes: {},
};

const mergeBegun = {
  id: "merging",
  kind: "merge",
  project: "CORE",
  keys: ["CORE-3"],
  source: "CORE-1",
  target: "CORE-2",
  writes: {},
};

function mergeRows(status: string): IssueSummary[] {
  return [
    issue("CORE-1", { labels: ["epic"], status: "in_progress", title: "Source" }),
    issue("CORE-2", { labels: ["epic"], status, title: "Target" }),
    issue("CORE-3", { parent: "CORE-1", status: "in_progress" }),
  ];
}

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

test.each([
  ["", madeEpic],
  [", stored by an older page with the epic's name,", { ...madeEpic, title: "Platform" }],
])(
  "Finish of a New epic cut off after its create%s adopts an issue in progress with no question",
  async (_stored, record) => {
    const user = userEvent.setup();
    const sent = answerEpicWrites([epicIssue("CORE-9", "Platform", "triage")]);
    interruptedBy(record);
    table([
      issue("CORE-1", { status: "in_progress" }),
      issue("CORE-9", { labels: ["epic"], status: "triage", title: "Platform" }),
    ]);
    await pressFinish(user);
    await noticeOnceDone("Finished the interrupted action.");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(sent).toEqual([["PATCH", "CORE-1", { parent: "CORE-9" }]]);
  }
);

test("Finish of a merge whose target closed since refuses, as New epic's Finish refuses a closed epic, and writes nothing", async () => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([epicIssue("CORE-2", "Target", "done")]);
  interruptedBy(mergeBegun);
  table(mergeRows("done"));
  await pressFinish(user);
  expect((await screen.findByRole("alert")).textContent).toBe(
    "The target epic CORE-2 is unavailable or closed. The source epic CORE-1 remains open, and its issues have not moved to it."
  );
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent).toEqual([]);
  expect(screen.getByRole("region", { name: "Interrupted table action" })).toBeDefined();
});

test("Finish of a merge whose target is on the backlog finishes it with no question", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("backlog");
  const sent = answerEpicWrites([epicIssue("CORE-2", "Target", "backlog")]);
  answerIssuePatches().mockImplementation(async (key, input) => {
    sent.push(["PATCH", key, input]);
    if (input.parent !== undefined) rewrite(rows, key, { parent: input.parent });
    return savedIssue(key);
  });
  const messages = spyOn(api, "listIssueMessages").mockResolvedValue([]);
  restores.push(() => messages.mockRestore());
  interruptedBy(mergeBegun);
  table(rows);
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent).toEqual([
    ["status-change", "CORE-1", sourceDoneDryRun],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
});

test("Finish of a merge whose issue's move was refused, its target on the backlog, sends that move again with no question", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("backlog");
  const sent = answerOnRows(rows, ["PATCH CORE-3"]);
  const { client } = table(rows, "?group=epic");
  await mergeInto(user, "CORE-1", "Target");
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: "Merge",
    })
  );
  await screen.findByRole("alert");
  expect(sent).toEqual([
    ["status-change", "CORE-1", sourceDoneDryRun],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
  ]);
  expect(refusedWrites(client)).toEqual(["Update CORE-3 from the issues table"]);
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent.slice(before)).toEqual([
    ["status-change", "CORE-1", sourceDoneDryRun],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
  expect(refusedWrites(client)).toEqual([]);
});

function rewrite(rows: IssueSummary[], key: string, fields: Partial<IssueSummary>) {
  const at = rows.findIndex((row) => row.key === key);
  const row = rows[at];
  if (row !== undefined) rows[at] = { ...row, ...fields };
}

function answerOnRows(rows: IssueSummary[], refusedOnce: readonly string[] = []): EpicWrite[] {
  const sent: EpicWrite[] = [];
  answerMergeReasons(sent);
  const refusing = new Set(refusedOnce);
  const refuse = (write: string) => {
    if (refusing.delete(write))
      throw new ApiError(400, { code: "REFUSED_ONCE", error: `${write} refused once` });
  };
  answerStatusChanges().mockImplementation(async (key, input) => {
    sent.push(["status-change", key, input]);
    const row = rows.find((candidate) => candidate.key === key);
    const now = epicIssue(key, row?.title ?? `Work ${key}`, row?.status ?? "triage");
    const entry = { key, parent: null, previous_last_seq: now.last_seq, status: "in_progress" };
    if (input.dry_run) return { changed: [entry], issue: now };
    refuse(`status-change ${key}`);
    rewrite(rows, key, { status: "in_progress" });
    const moved: Issue = { ...now, closed_at: null, status: "in_progress" };
    return { changed: [{ ...entry, issue: moved }], issue: moved };
  });
  answerIssuePatches().mockImplementation(async (key, input) => {
    sent.push(["PATCH", key, input]);
    refuse(`PATCH ${key}`);
    rewrite(rows, key, {
      ...(input.parent === undefined ? {} : { parent: input.parent }),
      ...(typeof input.status === "string" ? { status: input.status } : {}),
    });
    return savedIssue(key);
  });
  const create = spyOn(api, "createIssue").mockImplementation(async (input) => {
    sent.push(["create", "CORE-10", input]);
    refuse("create CORE-10");
    const title = input.title ?? "";
    rows.push(issue("CORE-10", { labels: ["epic"], status: "triage", title }));
    return epicIssue("CORE-10", title, "triage");
  });
  restores.push(() => create.mockRestore());
  const messages = spyOn(api, "listIssueMessages").mockImplementation(
    async (key) =>
      sent.flatMap(([route, at, body]) =>
        route === "message" && at === key ? [{ message: body }] : []
      ) as never
  );
  restores.push(() => messages.mockRestore());
  return sent;
}

function refusedWrites(client: QueryClient): string[] {
  return writesOf(client)
    .rows()
    .flatMap((write) => (write.status === "refused" ? [write.label] : []));
}

test.each([
  {
    begin: async (user: UserEvent) => {
      for (const key of ["CORE-2", "CORE-3"]) {
        await user.click(await screen.findByRole("checkbox", { name: `Select ${key}` }));
      }
      await user.click(
        within(screen.getByRole("toolbar")).getByRole("button", { name: "Start next" })
      );
    },
    kind: "Start next",
    rows: () => [
      issue("CORE-1", { labels: ["legion"], rank: "A" }),
      issue("CORE-2", { labels: ["legion"], rank: "B" }),
      issue("CORE-3", { labels: ["legion"], rank: "C" }),
    ],
    steps: [
      ["PATCH", "CORE-3", { rank: { before: "CORE-1" } }],
      ["PATCH", "CORE-2", { rank: { before: "CORE-3" } }],
    ],
  },
  {
    begin: async (user: UserEvent) => {
      await mergeInto(user, "CORE-1", "Target");
      const asked = await screen.findByRole("dialog", { name: "Merge this epic?" });
      await user.click(within(asked).getByRole("button", { name: "Merge" }));
    },
    kind: "Merge",
    rows: () => mergeRows("in_progress"),
    steps: [
      ["status-change", "CORE-1", sourceDoneDryRun],
      ["PATCH", "CORE-3", { parent: "CORE-2" }],
      ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
      ["PATCH", "CORE-1", { status: "done" }],
    ],
  },
] satisfies {
  begin: (user: UserEvent) => Promise<void>;
  kind: string;
  rows: () => IssueSummary[];
  steps: EpicWrite[];
}[])(
  "an interrupted $kind is neither shown to another person nor in the way of their own, and stays for the person who began it",
  async ({ begin, rows, steps }) => {
    const user = userEvent.setup();
    const search = "?group=epic";
    answerStatusChanges().mockResolvedValue({ changed: [], issue: savedIssue("CORE-1") });
    const unanswered = answerIssuePatches().mockReturnValue(Promise.withResolvers<never>().promise);
    const alices = table(rows(), search);
    await begin(user);
    await waitFor(() => expect(unanswered).toHaveBeenCalledTimes(1));
    alices.view.unmount();
    alices.client.clear();
    window.sessionStorage.clear();

    const bobsRows = rows();
    const bobSent = answerOnRows(bobsRows);
    const bobs = table(bobsRows, search, { login: "bob" });
    await screen.findByRole("table", { name: "Project issues table" });
    expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
    await begin(user);
    await waitFor(() => expect(bobSent).toEqual(steps));
    expect(screen.queryByRole("alert")).toBeNull();
    bobs.view.unmount();
    bobs.client.clear();

    const alicesRows = rows();
    const aliceSent = answerOnRows(alicesRows);
    table(alicesRows, search);
    await pressFinish(user);
    await noticeOnceDone("Finished the interrupted action.");
    expect(aliceSent).toEqual(steps);
    expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
  }
);

test("an action record that names no person is shown to nobody", async () => {
  localStorage.setItem("dispatch.project-table.CORE", JSON.stringify({ action: mergeBegun }));
  table(mergeRows("in_progress"));
  await screen.findByRole("row", { name: "CORE-3 Work CORE-3" });
  expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
});

test("Finish of a merge whose close of its source was refused closes the source only once an issue added under it since has moved", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("in_progress");
  const sent = answerOnRows(rows, ["PATCH CORE-1"]);
  const { client } = table(rows, "?group=epic");
  await mergeInto(user, "CORE-1", "Target");
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: "Merge",
    })
  );
  await screen.findByRole("alert");
  expect(refusedWrites(client)).toEqual(["Update CORE-1 from the issues table"]);
  rows.push(issue("CORE-4", { parent: "CORE-1", status: "in_progress" }));
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([
    ["status-change", "CORE-1", { status: "done", dry_run: true }],
    ["PATCH", "CORE-4", { parent: "CORE-2" }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
  expect(refusedWrites(client)).toEqual([]);
});

test("Finish of a merge whose refused move waits on a target closed since refuses, and writes nothing", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("in_progress");
  const sent = answerOnRows(rows, ["PATCH CORE-3"]);
  const { client } = table(rows, "?group=epic");
  await mergeInto(user, "CORE-1", "Target");
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: "Merge",
    })
  );
  await screen.findByRole("alert");
  rewrite(rows, "CORE-2", { status: "done" });
  const before = sent.length;
  await pressFinish(user);
  await waitFor(() =>
    expect(screen.getByRole("alert").textContent).toBe(
      "The target epic CORE-2 is unavailable or closed. The source epic CORE-1 remains open, and its issues have not moved to it."
    )
  );
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent.slice(before)).toEqual([]);
  expect(refusedWrites(client)).toEqual(["Update CORE-3 from the issues table"]);
  expect(screen.getByRole("region", { name: "Interrupted table action" })).toBeDefined();
});

test("Finish of a merge whose source closed since drops its refused reopen of the target from Pending changes", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("backlog");
  const sent = answerOnRows(rows, ["status-change CORE-2"]);
  const { client } = table(rows, "?group=epic&nofilter=1");
  await mergeInto(user, "CORE-1", "Target", async () => {
    rewrite(rows, "CORE-2", { closed_at: "2026-09-10T00:00:00Z", status: "done" });
    await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  });
  const asked = await screen.findByRole("dialog", { name: "Reopen CORE-2 too?" });
  expect(asked.textContent).toContain(
    "1 open issue moves from CORE-1 “Source” to CORE-2 “Target”, and CORE-1 closes as done. The epic CORE-2 “Target” is done. A done epic holds no open issue. Before the merge, Dispatch makes these changes:"
  );
  await user.click(within(asked).getByRole("button", { name: "Reopen it too" }));
  await screen.findByRole("alert");
  expect(sent).toEqual([
    ["status-change", "CORE-2", reopenDryRun],
    ["status-change", "CORE-1", { status: "done", dry_run: true }],
    ["status-change", "CORE-2", reopen],
  ]);
  expect(refusedWrites(client)).toEqual(["Reopen CORE-2 from the issues table"]);
  rewrite(rows, "CORE-1", { status: "done" });
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([]);
  expect(refusedWrites(client)).toEqual([]);
});

test.each([
  {
    where: "first, before the target's",
    rows: () => mergeRows("in_progress"),
    drawnLast: false,
    source: "CORE-1",
    target: "CORE-2",
  },
  {
    where: "last, with no group after it",
    rows: () => [
      issue("CORE-1", { labels: ["epic"], status: "in_progress", title: "Target" }),
      issue("CORE-2", { labels: ["epic"], status: "in_progress", title: "Source" }),
      issue("CORE-3", { parent: "CORE-2", status: "in_progress" }),
    ],
    drawnLast: true,
    source: "CORE-2",
    target: "CORE-1",
  },
])(
  "an epic group's Merge, its group drawn $where, hands the focus from its Epic actions to the Epic actions of the heading line now at their place, else of the one before it, once its heading line goes, never to the body",
  async (merge) => {
    const user = userEvent.setup();
    const rows = merge.rows();
    answerOnRows(rows);
    table(rows, "?group=epic", { inMain: true });
    await screen.findByRole("link", { name: new RegExp(`^${merge.source} · `) });
    const toggles = screen.getAllByRole("button", { name: /^(Collapse|Expand) / });
    const { heading: source, trigger } = await mergeInto(user, merge.source, "Target");
    expect(toggles.at(-1)?.closest("tr") === source).toBe(merge.drawnLast);
    const landed: EventTarget[] = [];
    const note = ({ target }: FocusEvent) => {
      if (target !== null) landed.push(target);
    };
    document.addEventListener("focusin", note);
    restores.push(() => document.removeEventListener("focusin", note));
    const question = await screen.findByRole("dialog", { name: "Merge this epic?" });
    expect(within(source).queryByRole("button", { name: "Epic actions" })).toBeNull();
    await user.click(within(question).getByRole("button", { name: "Merge" }));
    await noticeOnceDone("Merged “Source” into “Target”.");
    await waitFor(() => expect(trigger.isConnected).toBe(false));
    expect(landed.includes(trigger)).toBe(true);
    const target = screen
      .getByRole("link", { name: new RegExp(`^${merge.target} · `) })
      .closest("tr");
    await waitFor(() => expect(focusedName()).toBe("Epic actions"));
    expect(target?.contains(document.activeElement)).toBe(true);
    await afterFrameAndTasks();
    expect(target?.contains(document.activeElement)).toBe(true);
  }
);

const savedBefore = new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });

const pressWithEnter = async (user: UserEvent, control: HTMLElement) => {
  act(() => control.focus());
  await user.keyboard("{Enter}");
};

async function pressInBar(user: UserEvent, key: string, name: string): Promise<void> {
  await user.click(await screen.findByRole("checkbox", { name: `Select ${key}` }));
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  await pressWithEnter(user, within(bar).getByRole("button", { name }));
}

async function pressInEpicActions(user: UserEvent, name: string): Promise<void> {
  const heading = (await screen.findByRole("link", { name: /^CORE-1 · / })).closest("tr");
  if (heading === null) throw new Error("The epic CORE-1 has no heading row");
  await pressWithEnter(user, within(heading).getByRole("button", { name: "Epic actions" }));
  await pressWithEnter(user, screen.getByRole("button", { name }));
}

async function nameWithEnter(user: UserEvent, title: string, name: string): Promise<void> {
  const dialog = await screen.findByRole("dialog", { name: title });
  const field = within(dialog).getByRole("textbox", { name: "Name" });
  await waitFor(() => expect(field).toHaveFocus());
  await user.clear(field);
  await user.keyboard(`${name}{Enter}`);
}

const TABLE_PRESSES = {
  "Start next": ["", (user: UserEvent) => pressInBar(user, "CORE-4", "Start next")],
  "Move to epic": [
    "",
    async (user: UserEvent) => {
      await user.click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
      await pick(user, "Move to epic", "Target");
      await pressWithEnter(user, screen.getByRole("button", { name: "Move" }));
    },
  ],
  "Take out of epic": ["", (user: UserEvent) => pressInBar(user, "CORE-3", "Take out of epic")],
  "New epic from these": [
    "",
    async (user: UserEvent) => {
      await pressInBar(user, "CORE-3", "New epic from these");
      await nameWithEnter(user, "Name the new epic", "Platform");
    },
  ],
  "Rename epic": [
    "?group=epic",
    async (user: UserEvent) => {
      await pressInEpicActions(user, "Rename");
      await nameWithEnter(user, "Rename the epic", "Payments");
    },
  ],
  "Start all its queued issues next": [
    "?group=epic",
    (user: UserEvent) => pressInEpicActions(user, "Start all its queued issues next"),
  ],
  "Merge into another epic": [
    "?group=epic",
    async (user: UserEvent) => {
      await mergeInto(user, "CORE-1", "Target");
      const question = await screen.findByRole("dialog", { name: "Merge this epic?" });
      await afterFrameAndTasks();
      await pressWithEnter(user, within(question).getByRole("button", { name: "Merge" }));
    },
  ],
} as const;

async function actionSavedBefore(
  name: keyof typeof TABLE_PRESSES,
  order: "before" | "after",
  refused: "getMyState" | "listProjects",
  page?: ReactNode
) {
  const user = userEvent.setup();
  restores.push(emulateChromiumFocusFixup());
  const [search, press] = TABLE_PRESSES[name];
  answerEpicWrites([
    epicIssue("CORE-1", "Source", "in_progress"),
    epicIssue("CORE-2", "Target", "in_progress"),
    epicIssue("CORE-10", "Platform", "in_progress"),
  ]);
  spyOn(api, "createIssue").mockImplementation(async () => {
    await frameAndTasks();
    await frameAndTasks();
    return epicIssue("CORE-10", "Platform", "in_progress");
  });
  const list = Promise.withResolvers<IssueSummary[]>();
  const patch = answerIssuePatches();
  const rows = [
    issue("CORE-1", { labels: ["epic"], status: "in_progress", title: "Source" }),
    issue("CORE-2", { labels: ["epic"], status: "in_progress", title: "Target" }),
    issue("CORE-3", { parent: "CORE-1", status: "in_progress" }),
    issue("CORE-5", { labels: ["legion"], rank: "a" }),
    issue("CORE-4", { labels: ["legion"], parent: "CORE-1", rank: "b" }),
  ];
  const { listing } = table(rows, search, { client: appQueryClient(), inMain: true, page });
  patch.mockImplementation(async () => {
    await frameAndTasks();
    await frameAndTasks();
    if (order === "before") listing.mockReturnValue(list.promise);
    throw savedBefore;
  });
  const reads = spyOn(api, refused);
  await screen.findByRole("table", { name: "Project issues table" });
  await screen.findByRole("checkbox", { name: "Select CORE-3" });
  const read = Promise.withResolvers<never>();
  reads.mockClear();
  reads.mockReturnValue(read.promise);
  await press(user);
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

test.each(
  (Object.keys(TABLE_PRESSES) as (keyof typeof TABLE_PRESSES)[]).flatMap(
    (name) =>
      [
        [name, "before"],
        [name, "after"],
      ] as const
  )
)(
  "%s, saved before, hands the focus to the error's Retry when Dispatch refuses the reader's marks %s it answers the list",
  async (name, order) => {
    await actionSavedBefore(name, order, "getMyState");
    await screen.findByRole("button", { name: "Retry loading issues" });
    expect(focusedName()).toBe("Retry loading issues");
  }
);

test.each(Object.keys(TABLE_PRESSES) as (keyof typeof TABLE_PRESSES)[])(
  "on the project's page, %s, saved before, hands the focus to the error's Retry when Dispatch refuses the projects read after it",
  async (name) => {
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
    restores.push(
      () => projects.mockRestore(),
      () => sources.mockRestore()
    );
    await actionSavedBefore(name, "before", "listProjects", <ProjectPage />);
    await screen.findByRole("button", { name: "Retry" });
    expectReplaced("Could not load this project.");
  }
);

async function mergeDrawnBeforeClose(
  user: UserEvent,
  { drawnLast = false, extraRows = [] }: { drawnLast?: boolean; extraRows?: IssueSummary[] } = {}
) {
  const [sourceKey, targetKey] = drawnLast ? ["CORE-2", "CORE-1"] : ["CORE-1", "CORE-2"];
  const titles: Record<string, string> = { [sourceKey]: "Source", [targetKey]: "Target" };
  const epic = (key: string) =>
    issue(key, { labels: ["epic"], status: "in_progress", title: titles[key] });
  const rows = [
    epic("CORE-1"),
    epic("CORE-2"),
    issue("CORE-3", { parent: sourceKey, status: "in_progress" }),
    ...extraRows,
  ];
  const sent = answerOnRows(rows);
  const closing = Promise.withResolvers<void>();
  answerIssuePatches().mockImplementation(async (key, input) => {
    sent.push(["PATCH", key, input]);
    if (input.status === "done") await closing.promise;
    rewrite(rows, key, {
      ...(input.parent === undefined ? {} : { parent: input.parent }),
      ...(typeof input.status === "string" ? { status: input.status } : {}),
    });
    return savedIssue(key);
  });
  const { client } = table(rows, "?group=epic", { inMain: true });
  const { heading: source, trigger } = await mergeInto(user, sourceKey, "Target");
  const lineOf = (key: string) =>
    screen.getByRole("link", { name: new RegExp(`^${key} · `) }).closest("tr");
  const landed: Element[] = [];
  const note = ({ target }: FocusEvent) => {
    if (target instanceof Element) landed.push(target);
  };
  document.addEventListener("focusin", note);
  restores.push(() => document.removeEventListener("focusin", note));
  const question = await screen.findByRole("dialog", { name: "Merge this epic?" });
  await user.click(within(question).getByRole("button", { name: "Merge" }));
  await waitFor(() => expect(sent).toContainEqual(["PATCH", "CORE-3", { parent: targetKey }]));
  await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  await waitFor(() =>
    expect(lineOf(targetKey)?.nextElementSibling?.getAttribute("data-issue-row")).toBe("CORE-3")
  );
  expect(source.nextElementSibling?.getAttribute("data-issue-row")).toBe(sourceKey);
  const [first, second] = drawnLast ? [lineOf(targetKey), source] : [source, lineOf(targetKey)];
  expect(first?.nextElementSibling?.nextElementSibling).toBe(second);
  expect(landed.includes(trigger)).toBe(true);
  expect(document.activeElement).toBe(trigger);
  const letClose = async () => {
    closing.resolve();
    await noticeOnceDone("Merged “Source” into “Target”.");
    await waitFor(() => expect(trigger.isConnected).toBe(false));
  };
  return { landed, letClose, lineOf, trigger };
}

test("an epic group's Merge whose moves the list draws before the source closes hands the focus from the source's Epic actions to the Epic actions of the target's heading line, now at their place, never to the column head or the body", async () => {
  const user = userEvent.setup();
  const { landed, letClose, lineOf, trigger } = await mergeDrawnBeforeClose(user);
  await letClose();
  const target = lineOf("CORE-2");
  await waitFor(() => expect(focusedName()).toBe("Epic actions"));
  expect(target?.contains(document.activeElement)).toBe(true);
  await afterFrameAndTasks();
  expect(target?.contains(document.activeElement)).toBe(true);
  const handedOn = landed.slice(landed.indexOf(trigger) + 1);
  expect(handedOn.filter((element) => element.closest("thead") !== null)).toEqual([]);
});

test("a merge whose source fails its checks after the moves shows Dispatch's reason", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("in_progress");
  rewrite(rows, "CORE-1", { progress: { tasks: null, children: { done: 1, total: 2 } } });
  const sent = answerOnRows(rows);
  const message = "The release check stopped passing.";
  answerStatusChanges().mockImplementation(async (key, input) => {
    sent.push(["status-change", key, input]);
    if (rows.find((row) => row.key === "CORE-3")?.parent === "CORE-2") {
      throw new ApiError(409, { code: "ISSUE_CHECKS_NOT_PASSING", error: message });
    }
    return { issue: savedIssue(key), changed: [] };
  });
  table(rows, "?group=epic");
  await mergeInto(user, "CORE-1", "Target");
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: "Merge",
    })
  );

  expect((await screen.findByRole("alert")).textContent).toBe(
    `The source epic CORE-1 remains open: ${message}`
  );
  expect(sent).toEqual([
    ["status-change", "CORE-1", sourceDoneDryRun],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["status-change", "CORE-1", sourceDoneDryRun],
  ]);
});

test.each([
  ["before it moves an issue", false],
  ["after the moves", true],
] as const)(
  "a merge whose source another change closed %s says the source is already closed",
  async (_when, afterMoves) => {
    const user = userEvent.setup();
    const rows = mergeRows("in_progress");
    rewrite(rows, "CORE-1", { progress: { tasks: null, children: { done: 1, total: 2 } } });
    const sent = answerOnRows(rows);
    const message = "issue is closed";
    answerStatusChanges().mockImplementation(async (key, input) => {
      sent.push(["status-change", key, input]);
      if (!afterMoves || rows.find((row) => row.key === "CORE-3")?.parent === "CORE-2") {
        throw new ApiError(409, { code: "ISSUE_CLOSED", error: message });
      }
      return { issue: savedIssue(key), changed: [] };
    });
    table(rows, "?group=epic");
    await mergeInto(user, "CORE-1", "Target");
    await user.click(
      within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
        name: "Merge",
      })
    );

    expect((await screen.findByRole("alert")).textContent).toBe(
      `The source epic CORE-1 is already closed, so the table did not close it: ${message}`
    );
    const moved: EpicWrite[] = [
      ["PATCH", "CORE-3", { parent: "CORE-2" }],
      ["status-change", "CORE-1", sourceDoneDryRun],
    ];
    expect(sent).toEqual([
      ["status-change", "CORE-1", sourceDoneDryRun],
      ...(afterMoves ? moved : []),
    ]);
  }
);

test("a merge whose source holds an open child in another project names the child with its project and closes nothing, whatever the rule's setting, on its first run and on Finish, until the child has moved", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("in_progress");
  rewrite(rows, "CORE-1", { progress: { tasks: null, children: { done: 0, total: 2 } } });
  const sent = answerOnRows(rows);
  answerStatusChanges().mockImplementation(async (key, input) => {
    sent.push(["status-change", key, input]);
    throw fixtureRefusal("conflict");
  });
  const said =
    "The source epic CORE-1 remains open: ACME-5 “Child in work” (project ACME) still needs to move.";
  table(rows, "?group=epic");
  await mergeInto(user, "CORE-1", "Target");
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: "Merge",
    })
  );
  expect((await screen.findByRole("alert")).textContent).toBe(said);
  expect(sent).toEqual([
    ["status-change", "CORE-1", sourceDoneDryRun],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["status-change", "CORE-1", sourceDoneDryRun],
  ]);
  expect(screen.getByRole("region", { name: "Interrupted table action" })).toBeDefined();

  const checks: EpicWrite[] = [
    ["status-change", "CORE-1", sourceDoneDryRun],
    ["status-change", "CORE-1", sourceDoneDryRun],
  ];
  let before = sent.length;
  await pressFinish(user);
  await waitFor(() => expect(sent.slice(before)).toEqual(checks));
  await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(said));
  expect(await screen.findByRole("region", { name: "Interrupted table action" })).toBeDefined();
  expect(sent.slice(before)).toEqual(checks);

  rewrite(rows, "CORE-1", { progress: { tasks: null, children: { done: 0, total: 0 } } });
  before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([
    ["status-change", "CORE-1", sourceDoneDryRun],
    ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
});

test("a merge whose source holds a closed child over an open issue in another project names that issue with its project, and posts no reason and closes nothing", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("in_progress");
  rewrite(rows, "CORE-1", { progress: { tasks: null, children: { done: 1, total: 2 } } });
  const sent = answerOnRows(rows);
  const conflict = fixtureRefusal("conflict");
  const below = new ApiError(409, {
    changed: [],
    code: conflict.code,
    error: conflict.message,
    issues: [{ key: "ACME-6", relation: "descendant", status: "todo", title: "Open grandchild" }],
  });
  answerStatusChanges().mockImplementation(async (key, input) => {
    sent.push(["status-change", key, input]);
    throw below;
  });
  answerIssuePatches().mockImplementation(async (key, input) => {
    sent.push(["PATCH", key, input]);
    if (key === "CORE-1") throw below;
    rewrite(rows, key, input.parent === undefined ? {} : { parent: input.parent });
    if (key === "CORE-3")
      rewrite(rows, "CORE-1", { progress: { tasks: null, children: { done: 1, total: 1 } } });
    return savedIssue(key);
  });
  table(rows, "?group=epic");
  await mergeInto(user, "CORE-1", "Target");
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: "Merge",
    })
  );
  expect((await screen.findByRole("alert")).textContent).toBe(
    "The source epic CORE-1 remains open: ACME-6 “Open grandchild” (project ACME) still needs to move."
  );
  expect(sent).toEqual([
    ["status-change", "CORE-1", sourceDoneDryRun],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["status-change", "CORE-1", sourceDoneDryRun],
  ]);
});

test("Finish of a New epic whose adoption of an issue in progress was refused sends it again with no question", async () => {
  const user = userEvent.setup();
  const rows = [issue("CORE-1", { status: "in_progress" })];
  const sent = answerOnRows(rows, ["PATCH CORE-1"]);
  const { client } = table(rows);
  await newEpicOf(user, "CORE-1", "Platform");
  await screen.findByRole("alert");
  expect(sent).toEqual([
    ["create", "CORE-10", { labels: ["epic"], project: "CORE", title: "Platform" }],
    ["PATCH", "CORE-1", { parent: "CORE-10" }],
  ]);
  expect(refusedWrites(client)).toEqual(["Update CORE-1 from the issues table"]);
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent.slice(before)).toEqual([["PATCH", "CORE-1", { parent: "CORE-10" }]]);
  expect(refusedWrites(client)).toEqual([]);
});

test("Finish of a New epic whose create was refused sends the create again, then adopts the issue in progress, with no question", async () => {
  const user = userEvent.setup();
  const rows = [issue("CORE-1", { status: "in_progress" })];
  const sent = answerOnRows(rows, ["create CORE-10"]);
  const { client } = table(rows);
  await newEpicOf(user, "CORE-1", "Platform");
  await screen.findByRole("alert");
  expect(refusedWrites(client)).toEqual(["Create epic “Platform”"]);
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent.slice(before)).toEqual([
    ["create", "CORE-10", { labels: ["epic"], project: "CORE", title: "Platform" }],
    ["PATCH", "CORE-1", { parent: "CORE-10" }],
  ]);
  expect(refusedWrites(client)).toEqual([]);
});

test("Finish of a start next whose rank write was refused sends it again, with no question", async () => {
  const user = userEvent.setup();
  const rows = [
    issue("CORE-2", { labels: ["legion"], rank: "b" }),
    issue("CORE-3", { labels: ["legion"], rank: "a" }),
  ];
  const sent: EpicWrite[] = [];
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

test("a page that fails while Finish reads the whole list ends Finish in an error with no write but the retry, and Finish again sends the rest", async () => {
  const user = userEvent.setup();
  const rows = rowsBehindQueueHead(250);
  const sent: EpicWrite[] = [];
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
  const refused: EpicWrite = ["PATCH", "CORE-2", { rank: { before: "CORE-251" } }];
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
  "Epic",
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

async function narrowHeaders(width: number): Promise<{ cells: string[]; stacked: boolean }> {
  stubScrollBoxWidth(width);
  table([issue("CORE-1", { advances: [{ id: "p", inherited: false }] })], "", undefined, {
    layout: FITS_NARROW,
    listing: { advances: "p" },
  });
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const head = screen.getByRole("table", { name: "Priority issues table" }).querySelector("thead");
  const cells = [...(head?.querySelectorAll("th") ?? [])];
  const title = cells.find((cell) => cell.textContent?.startsWith("Title"));
  return {
    cells: cells.map(
      (cell) =>
        `${(cell.textContent ?? "").replace(/[▲▼]|Filter$/g, "") || "-"} ${cell.style.width}`
    ),
    stacked: title?.firstElementChild?.classList.contains("flex-col") ?? true,
  };
}

// If this test fails because it is brittle, delete it.
test("a filling layout that fits a 606 px box lays it out as a desktop's", async () => {
  expect(await narrowHeaders(606)).toEqual({
    cells: ["- 44px", "Key 96px", "Title 242px", "Project 72px", "Status 150px"],
    stacked: false,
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
test("the same layout in a 390 px phone's box keeps the phone's widths and stacks Title's header", async () => {
  expect(await narrowHeaders(390)).toEqual({
    cells: ["- 44px", "Key 88px", "Title 199.5px", "Project 72px", "Status 150px"],
    stacked: true,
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
