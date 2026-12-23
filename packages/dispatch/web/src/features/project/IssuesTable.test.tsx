import { afterEach, beforeAll, describe, expect, jest, spyOn } from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ComponentProps, ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { controlBar, withCss } from "../../__tests__/chips-line";
import { drawnSize } from "../../__tests__/control-size";
import { realClock, tick } from "../../__tests__/fake-clock";
import { FootFloat } from "../../__tests__/foot-float";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { drawOver, type FocusMove, layRowsOut, watchMoves } from "../../__tests__/laid-out-rows";
import { optionNames, pick, pickNamed } from "../../__tests__/list-picks";
import { statesOf } from "../../__tests__/registry-states";
import { endWindowScroll, installResizeObserver } from "../../__tests__/scroll-box";
import { answerIssuePatches, answerRoute } from "../../__tests__/send-answers";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, issuePatchRequest, REQUEST_DEADLINE_MS } from "../../api/client";
import { boardMoveMutationKey, projectIssuesQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Agent, CreateIssueInput, Issue, IssueDetails, IssueSummary } from "../../api/types";
import { HAND_OFF_CONTAINER_ATTRIBUTE } from "../../components/DataTable";
import { causedByReader, holdHandOff, pressArmed, pressMadeIn } from "../../components/focus-place";
import { SELECTION_BAR_TOP_PROPERTY } from "../../components/SelectionBar";
import { useTableLayout } from "../../components/table-layout";
import { readLayout } from "../../components/table-storage";
import { DOCUMENT_SCROLL_ATTRIBUTE, footPassNow, MARK_ATTRIBUTE } from "../../hooks/useFootInset";
import { newSendKey } from "../../lib/send-key";
import { thePageLeftItThere } from "../doc/readers-place";
import { answerStatusChanges, fixtureRefusal } from "../issue/parent-status/status-change-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { readSelectedIssues } from "../search/bar-scope";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "../shell/keymap";
import { SendExpiredError, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { plainWrite, writesOf } from "../writes/write-store";
import { IssuesTable } from "./IssuesTable";
import { issuePageOf } from "./issue-page-fixture";
import { tableStorageKey } from "./issues-table-action-storage";
import { issueTableLayout } from "./issues-table-columns";
import type { IssueListing } from "./issues-table-data";
import { ISSUE_ROW_ATTRIBUTE, ISSUE_TABLE_COLUMNS } from "./issues-table-model";
import { STRIP_TEST_ID } from "./issues-table-page";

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
    open,
    whole,
    inMain = false,
  }: {
    agents?: Promise<Agent[]>;
    client?: QueryClient;
    full?: Promise<IssueSummary[]>;
    open?: Promise<IssueSummary[]>;
    whole?: Promise<IssueSummary[]>;
    inMain?: boolean;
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
    whole !== undefined && options.advances !== undefined
      ? whole
      : Promise.resolve(answered(options))
  );
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) =>
    issuePageOf(await answered(options), options)
  );
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const registry = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) =>
    statesOf(await (agents ?? []))(sessions, roles)
  );
  const viewer = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    login: "alice",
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
  client.setQueryData(["whoami"], { event_head: "0", login: "alice", kind: "user" });
  const list = <IssuesTable listing={{ project: "CORE" }} {...props} />;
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

test("typed title and every picked label match case-insensitively, as on Board", async () => {
  table(
    [
      issue("CORE-1", { title: "Search both", labels: ["FrontEnd", "BACKEND"] }),
      issue("CORE-2", { title: "Search backend", labels: ["backend"] }),
      issue("CORE-3", { title: "Other", labels: ["frontend", "backend"] }),
    ],
    "?label=frontend&label=backend&f.title=SEARCH"
  );
  await screen.findByRole("row", { name: "CORE-1 Search both" });
  expect(screen.queryByRole("row", { name: "CORE-2 Search backend" })).toBeNull();
  expect(screen.queryByRole("row", { name: "CORE-3 Other" })).toBeNull();
});

test("opening a Labels facet does not pass its values through another column's formatter", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1", { labels: ["frontend"] })]);
  const trigger = await screen.findByRole("button", { name: "Filter Labels" });
  await user.click(trigger);
  expect(await screen.findByRole("combobox", { name: "Search Labels" })).toBeDefined();
  expect(screen.getByRole("option", { name: "frontend, 1 issue" })).toBeDefined();
});

test("a long label shortens to an ellipsis inside its pill, with the whole label as its title", async () => {
  const long = "dispatchlayoutruleaverylonglabelnobreak1";
  table([issue("CORE-1", { labels: [long] })]);
  const row = await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const words = within(row).getByText(long);
  expect(words).toHaveAttribute("title", long);
  expect(words.className).toContain("truncate");
});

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

test("a table rank write is held by the durable store on the issue's write line", async () => {
  const user = userEvent.setup();
  const response = Promise.withResolvers<Response>();
  const send = spyOn(globalThis, "fetch").mockReturnValue(response.promise);
  const { client } = table([
    issue("CORE-1", { labels: ["legion"] }),
    issue("CORE-2", { labels: ["legion"] }),
  ]);
  restores.push(() => send.mockRestore());
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  await user.click(within(screen.getByRole("toolbar")).getByRole("button", { name: "Start next" }));
  await waitFor(() => expect(writesOf(client).rows().length).toBe(1));
  expect(writesOf(client).rows()[0]?.target).toBe("issue:CORE-2");
  expect(writesOf(client).rows()[0]?.login).toBe("alice");
  response.resolve(
    new Response(JSON.stringify(savedIssue("CORE-2")), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    })
  );
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain("now starts next")
  );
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

test("dismissing an interrupted action preserves layout and sends none of its future steps", async () => {
  const user = userEvent.setup();
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({
      sizing: { title: 360 },
      action: {
        id: "unfinished",
        kind: "startNext",
        project: "CORE",
        keys: ["CORE-1"],
        writes: {},
      },
    })
  );
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
  restores.push(() => send.mockRestore());
  table([issue("CORE-1")]);
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Dismiss" }));
  expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull();
  const saved = JSON.parse(localStorage.getItem("dispatch.project-table.CORE") ?? "{}");
  expect(saved.action).toBeUndefined();
  expect(saved.sizing.title).toBe(360);
  expect(send).not.toHaveBeenCalled();
});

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
  const reading = client.fetchQuery(projectIssuesQuery("CORE", [], true));
  await Promise.resolve();
  expect(listing.mock.calls.length).toBe(calls);
  gate.resolve();
  await move;
  await reading;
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
  await user.click(screen.getByRole("button", { name: "Retry loading issues" }));
  expect(await screen.findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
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
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Select CORE-1" }).checked).toBe(
    true
  );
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

test("the Filter panel's chips and the bar's Move to epic draw the List's compact size", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1"), issue("CORE-2")]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  const moveTo = screen.getByRole("button", { name: pickNamed("Move to epic") });
  await user.click(screen.getByRole("button", { name: "Filter" }));
  const chip = (name: string) => drawnSize(screen.getByRole("button", { name }));
  expect({
    moveTo: drawnSize(moveTo),
    needsYou: chip("Needs you"),
    unclaimed: chip("Unclaimed"),
    unread: chip("Unread"),
  }).toEqual({
    moveTo: "compact",
    needsYou: "compact",
    unclaimed: "compact",
    unread: "compact",
  });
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
  await user.click(await screen.findByRole("button", { name: "Epic actions ▾" }));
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
  await user.click(within(source).getByRole("button", { name: "Epic actions ▾" }));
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
  await user.click(within(source).getByRole("button", { name: "Epic actions ▾" }));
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
  await user.click(within(source).getByRole("button", { name: "Epic actions ▾" }));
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
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Select CORE-1" }).checked).toBe(
    true
  );
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
  await user.keyboard("j");
  await user.keyboard("x");
  expect(readSelectedIssues()).toEqual(["CORE-1", "CORE-2"]);
  await user.keyboard("x");
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Select CORE-2" }).checked).toBe(
    false
  );
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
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
  const second = await screen.findByRole<HTMLInputElement>("checkbox", { name: "Select CORE-2" });
  expect(second.checked).toBe(false);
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

test("the List's bar gone with the focus while no issue is marked hands the focus to the first row in sight below the table's head, with no scroll", async () => {
  const user = userEvent.setup();
  table(
    Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`)),
    "",
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: "Select every row on this page" }));
  expect(readSelectedIssues()).toHaveLength(20);
  const head = screen.getByRole("table", { name: "Project issues table" }).querySelector("thead");
  if (head === null) throw new Error("The List drew no table head");
  restores.push(drawOver(head, 60, "[data-issue-row]", 9));
  act(() => screen.getByRole("button", { name: "Clear selection" }).focus());
  const moves = watchMoves();
  restores.push(moves.restore);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  const landing = screen.getByRole("checkbox", { name: `Select ${order[10]}` });
  await waitFor(() => expect(landing).toHaveFocus());
  expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
  expect(moves.scrolled).toEqual([]);
  await afterFrameAndTasks();
  expect(landing).toHaveFocus();
});

test("after a selection that marked a row has ended, a select-all from the table's head marks no issue, so Clear selection lands on the first row in sight, with no scroll", async () => {
  const user = userEvent.setup();
  table(
    Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`)),
    "",
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  const earlier = screen.getByRole("checkbox", { name: `Select ${order[2]}` });
  await user.click(earlier);
  act(() => screen.getByRole("button", { name: "Clear selection" }).focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(earlier).toHaveFocus());
  const box = tableBox();
  if (box === null) throw new Error("The List drew no scroll box");
  const boxRect = spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 1000, 600));
  restores.push(() => boxRect.mockRestore());
  box.style.overflowX = "auto";
  box.style.overflowY = "auto";
  const { moved } = scrollBoxBy(box, () => undefined);
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: "Select every row on this page" }));
  expect(readSelectedIssues()).toHaveLength(20);
  const head = screen.getByRole("table", { name: "Project issues table" }).querySelector("thead");
  if (head === null) throw new Error("The List drew no table head");
  restores.push(drawOver(head, 60, "[data-issue-row]", 9));
  act(() => screen.getByRole("button", { name: "Clear selection" }).focus());
  const moves = watchMoves();
  restores.push(moves.restore);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  const landing = screen.getByRole("checkbox", { name: `Select ${order[10]}` });
  await waitFor(() => expect(focusedName()).toBe(`Select ${order[10]}`));
  expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
  expect(moved).toEqual([]);
  expect(moves.scrolled).toEqual([]);
});

function focusedName(): string {
  const focused = document.activeElement;
  if (focused === null || focused === document.body) return "the body";
  return focused.getAttribute("aria-label") ?? focused.textContent?.trim() ?? focused.tagName;
}

test("under the Epic filter, Take out of epic hands the focus to the row now at the marked rows' place, with no scroll and never the body", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(
    async (request) => savedIssue(request.path.split("/").at(-1) ?? "") as never
  );
  restores.push(() => send.mockRestore());
  const children = Array.from({ length: 20 }, (_, index) =>
    issue(`CORE-${index + 2}`, { parent: "CORE-1" })
  );
  const { listing } = table(
    [issue("CORE-1", { labels: ["epic"], title: "Table epic" }), ...children],
    `?f.epic=${encodeURIComponent("CORE-1 · Table epic")}`,
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-21" });
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  const [last, marked, next] = order.slice(11, 14);
  expect([last, marked, next].includes("CORE-1")).toBe(false);
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  act(() =>
    within(screen.getByRole("toolbar", { name: "Selected issues" }))
      .getByRole("button", { name: "Take out of epic" })
      .focus()
  );
  const moves = watchMoves();
  restores.push(moves.restore);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  await act(async () =>
    reread.resolve([
      issue("CORE-1", { labels: ["epic"], title: "Table epic" }),
      ...children.map((child) =>
        child.key === marked || child.key === last ? issue(child.key) : child
      ),
    ])
  );
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  expect(screen.queryByRole("checkbox", { name: `Select ${last}` })).toBeNull();
  await waitFor(() => expect(focusedName()).toBe(`Select ${next}`));
  const move = moves.focused.at(-1);
  expect(move && `${move.target.getAttribute("aria-label")} ${JSON.stringify(move.options)}`).toBe(
    `Select ${next} {"preventScroll":true}`
  );
  expect(moves.scrolled.map((element) => element.tagName)).toEqual([]);
  await afterFrameAndTasks();
  expect(focusedName()).toBe(`Select ${next}`);
});

const TABLE_ROW_PX = 100;

const tableBox = () => document.querySelector<HTMLElement>('[data-testid="issues-table-scroll"]');

const drawnRows = () => [...(tableBox()?.querySelectorAll("[data-issue-row]") ?? [])];

function scrollBoxBy(
  box: HTMLElement,
  move: (dy: number) => void
): { moved: ScrollToOptions[]; place: (top: number) => void } {
  const moved: ScrollToOptions[] = [];
  let top = box.scrollTop;
  let left = box.scrollLeft;
  Object.defineProperties(box, {
    scrollLeft: {
      configurable: true,
      get: () => left,
      set: (value: number) => {
        moved.push({ left: value - left });
        left = value;
      },
    },
    scrollTop: {
      configurable: true,
      get: () => top,
      set: (value: number) => {
        moved.push({ top: value - top });
        move(value - top);
        top = value;
      },
    },
  });
  restores.push(() => {
    Reflect.deleteProperty(box, "scrollLeft");
    Reflect.deleteProperty(box, "scrollTop");
  });
  return {
    moved,
    place: (at: number) => {
      top = at;
    },
  };
}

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

test("a live update that takes away, above the row in hand, a row an earlier action changed is still made up for by a scroll", async () => {
  const user = userEvent.setup();
  const rows = epicRows();
  const { client } = table(rows);
  await screen.findByRole("checkbox", { name: "Select CORE-21" });
  const { box, order } = scrollFiveRowsDown();
  const [taken, kept] = order.slice(6, 8) as [string, string];
  expect([taken, kept].includes("CORE-1")).toBe(false);
  await user.click(screen.getByRole("checkbox", { name: `Select ${taken}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${kept}` }));
  await user.click(
    within(screen.getByRole("toolbar", { name: "Selected issues" })).getByRole("button", {
      name: "Take out of epic",
    })
  );
  await waitFor(() => expect(focusedName()).toBe(`Select ${kept}`));
  expect(box.scrollTop).toBe(5 * TABLE_ROW_PX);
  const seen = rowTop(kept);
  rows.splice(
    rows.findIndex((row) => row.key === taken),
    1
  );
  await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  await waitFor(() => expect(rowTop(taken)).toBeUndefined());
  expect(box.scrollTop).toBe(4 * TABLE_ROW_PX);
  expect(rowTop(kept)).toBe(seen);
});

test("Clear selection hands the focus to the checkbox of the issue marked last under the List's sticky head, and the table's box scrolls it out from under the head by the least distance", async () => {
  const user = userEvent.setup();
  table(
    Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`)),
    "",
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  const marked = drawnRows()[5]?.getAttribute("data-issue-row") ?? "";
  const mark = screen.getByRole("checkbox", { name: `Select ${marked}` });
  await user.click(mark);
  const box = tableBox();
  if (box === null) throw new Error("The List drew no scroll box");
  const boxRect = spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 1000, 600));
  restores.push(() => boxRect.mockRestore());
  let markTop = 0;
  const markRect = spyOn(mark, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(12, markTop, 14, 14)
  );
  restores.push(() => markRect.mockRestore());
  box.style.overflowX = "auto";
  box.style.overflowY = "auto";
  const selectAll = screen.getByRole("checkbox", { name: "Select every row on this page" });
  const cell = selectAll.closest("th");
  if (cell === null) throw new Error("The List drew no header cell for its Select column");
  const cellBox = spyOn(cell, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 44, 60));
  restores.push(() => cellBox.mockRestore());
  const { moved } = scrollBoxBy(box, (dy) => {
    markTop -= dy;
  });
  act(() => screen.getByRole("button", { name: "Clear selection" }).focus());
  const moves = watchMoves();
  restores.push(moves.restore);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(mark).toHaveFocus());
  expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: mark });
  expect(moved).toEqual([{ top: -64 }]);
  expect(mark.getBoundingClientRect().top).toBe(box.getBoundingClientRect().top + 64);
  expect(moves.scrolled).toEqual([]);
});

test("Take out of epic lands its focus wholly in the box the List draws once the action settles", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(
    async (request) => savedIssue(request.path.split("/").at(-1) ?? "") as never
  );
  restores.push(() => send.mockRestore());
  const epic = issue("CORE-1", { labels: ["epic"], title: "Table epic" });
  const children = Array.from({ length: 12 }, (_, index) =>
    issue(`CORE-${index + 2}`, { parent: "CORE-1" })
  );
  const { listing } = table(
    [epic, ...children],
    `?f.epic=${encodeURIComponent("CORE-1 · Table epic")}`,
    {
      inMain: true,
    }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-13" });
  const box = tableBox();
  if (box === null) throw new Error("The List drew no box for its rows");
  box.style.overflowX = "auto";
  box.style.overflowY = "auto";
  let settled = false;
  const rowPx = () => (settled ? 130 : 150);
  const boxPx = () => Number.parseFloat(box.style.height || box.style.maxHeight) || 600;
  Object.defineProperty(box, "clientHeight", { configurable: true, get: boxPx });
  restores.push(() => Reflect.deleteProperty(box, "clientHeight"));
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const height = boxPx();
    if (this === box) return new DOMRect(0, 0, 1000, height);
    if (this instanceof HTMLTableSectionElement && this.tagName === "THEAD" && box.contains(this)) {
      return new DOMRect(0, 0, 1000, 40);
    }
    if (this.getAttribute("data-testid") === "issues-table-pager") {
      return new DOMRect(0, height + 1000, 1000, 100);
    }
    const row = this.closest("[data-issue-row]");
    if (row !== null && box.contains(row)) {
      const top = 40 + drawnRows().indexOf(row) * rowPx() - box.scrollTop;
      if (this instanceof HTMLInputElement) return new DOMRect(12, top + 50, 14, 20);
      return new DOMRect(0, top, 1000, rowPx());
    }
    return real.call(this);
  });
  restores.push(() => rect.mockRestore());
  const point = spyOn(document, "elementFromPoint").mockImplementation((_x, y) => {
    const index = Math.floor((y - 40 + box.scrollTop) / rowPx());
    return y < 40 ? null : (drawnRows()[index] ?? null);
  });
  restores.push(() => point.mockRestore());
  const order = drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "");
  const [last, marked] = order.slice(3, 5);
  await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  act(() =>
    within(screen.getByRole("toolbar", { name: "Selected issues" }))
      .getByRole("button", { name: "Take out of epic" })
      .focus()
  );
  await user.keyboard("{Enter}");
  await waitFor(() => expect(send).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  act(() => window.dispatchEvent(new Event("resize")));
  expect(box.getBoundingClientRect().height).toBe(492);
  await act(async () => {
    settled = true;
    reread.resolve([
      epic,
      ...children.map((child) =>
        child.key === marked || child.key === last ? issue(child.key) : child
      ),
    ]);
  });
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() =>
    expect(document.activeElement?.closest("[data-issue-row]") ?? null).not.toBeNull()
  );
  const focused = document.activeElement;
  if (!(focused instanceof HTMLInputElement)) throw new Error(`The focus is on ${focusedName()}`);
  act(() => window.dispatchEvent(new Event("resize")));
  expect(box.getBoundingClientRect().height).toBe(432);
  const landed = focused.getBoundingClientRect();
  expect(`${focusedName()} at ${landed.top} to ${landed.bottom}`).toBe(
    `${focusedName()} at ${Math.max(40, landed.top)} to ${Math.min(432, landed.bottom)}`
  );
});

function windowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width });
  return () => act(() => window_.happyDOM.setViewport({ width: was }));
}

test("from sm up the List keeps room at its end for its selection bar's whole height, never less than 96 px, and below sm none", async () => {
  const user = userEvent.setup();
  restores.push(windowWidth(640));
  let barHeight = 132;
  const own = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("aria-label") !== "Selected issues") return own.call(this);
    const bottom = window.innerHeight - 16;
    return new DOMRect(8, bottom - barHeight, 344, barHeight);
  });
  restores.push(() => rect.mockRestore());
  table([issue("CORE-1"), issue("CORE-2")]);
  const section = await screen.findByRole("region", { name: "Project issues" });
  expect([...section.classList].filter((name) => name.includes("pb-"))).toEqual([
    `sm:pb-[max(6rem,var(${SELECTION_BAR_TOP_PROPERTY},0px))]`,
  ]);
  const room = () => {
    const bar = Number.parseFloat(
      document.documentElement.style.getPropertyValue(SELECTION_BAR_TOP_PROPERTY)
    );
    return Math.max(96, Number.isNaN(bar) ? 0 : bar);
  };
  expect(room()).toBe(96);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  expect(room()).toBe(148);
  barHeight = 44;
  act(() => window.dispatchEvent(new Event("resize")));
  expect(room()).toBe(96);
});

test("the List's box fits its height again each time its selection bar's band changes the room at its end, with no window resize", async () => {
  const user = userEvent.setup();
  restores.push(windowWidth(640));
  const sizes = installResizeObserver();
  restores.push(() => sizes.restore());
  const innerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 900 });
  restores.push(() => {
    if (innerHeight === undefined) Reflect.deleteProperty(window, "innerHeight");
    else Object.defineProperty(window, "innerHeight", innerHeight);
  });
  let barHeight = 42;
  const ownRect = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const box = tableBox();
    const boxHeight = Number.parseFloat(box?.style.height ?? "");
    if (this === box) return new DOMRect(0, 200, 640, boxHeight);
    if (this.getAttribute("data-testid") === "issues-table-pager") {
      return new DOMRect(0, 200 + boxHeight, 640, 20);
    }
    if (this.getAttribute("aria-label") === "Selected issues") {
      return new DOMRect(8, window.innerHeight - 16 - barHeight, 624, barHeight);
    }
    return ownRect.call(this);
  });
  restores.push(() => rect.mockRestore());
  const ownStyle = window.getComputedStyle;
  const style = spyOn(window, "getComputedStyle").mockImplementation(
    (element: Element, pseudo?: string | null) => {
      const computed = ownStyle.call(window, element, pseudo);
      if (
        element.tagName !== "SECTION" ||
        element.getAttribute("aria-label") !== "Project issues"
      ) {
        return computed;
      }
      const bar = Number.parseFloat(
        document.documentElement.style.getPropertyValue(SELECTION_BAR_TOP_PROPERTY)
      );
      const room = `${Math.max(96, Number.isNaN(bar) ? 0 : bar)}px`;
      return new Proxy(computed, {
        get: (target, key) => (key === "paddingBottom" ? room : Reflect.get(target, key)),
      });
    }
  );
  restores.push(() => style.mockRestore());
  table([issue("CORE-1"), issue("CORE-2")]);
  const mark = await screen.findByRole("checkbox", { name: "Select CORE-1" });
  const box = tableBox();
  if (box === null) throw new Error("The List drew no box for its rows");
  const boxPx = () => Number.parseFloat(box.style.height);
  const property = () =>
    document.documentElement.style.getPropertyValue(SELECTION_BAR_TOP_PROPERTY);
  const withRoomOf96 = 900 - 200 - 20 - 96;
  expect(boxPx()).toBe(withRoomOf96);
  await user.click(mark);
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  expect(property()).toBe("58px");
  expect(boxPx()).toBe(withRoomOf96);
  barHeight = 106;
  sizes.resize(bar);
  expect(property()).toBe("122px");
  expect(boxPx()).toBe(withRoomOf96 - 26);
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-1" }));
  expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull();
  expect(property()).toBe("");
  expect(boxPx()).toBe(withRoomOf96);
});

test("with the foot's pass still to come as the bar goes, the List gives its box its height after that pass and lands against it, and the box keeps that height", async () => {
  const user = userEvent.setup();
  table(
    Array.from({ length: 3 }, (_, index) => issue(`CORE-${index + 1}`)),
    "",
    { inMain: true }
  );
  const mark = await screen.findByRole("checkbox", { name: "Select CORE-2" });
  const box = tableBox();
  const main = document.querySelector("main");
  if (box === null || main === null) throw new Error("The List drew no box in main");
  const boxPx = () => Number.parseFloat(box.style.height || box.style.maxHeight);
  const bar = () => screen.queryByRole("toolbar", { name: "Selected issues" });
  Object.defineProperty(document, "elementsFromPoint", {
    configurable: true,
    value: () => {
      main.style.paddingBottom = bar() === null ? "" : "100px";
      return [];
    },
  });
  restores.push(() => Reflect.deleteProperty(document, "elementsFromPoint"));
  const float = render(<FootFloat />);
  restores.push(() => float.unmount());
  await user.click(mark);
  await afterFrameAndTasks();
  expect(main.style.paddingBottom).toBe("100px");
  act(() => window.dispatchEvent(new Event("resize")));
  expect(boxPx()).toBe(window.innerHeight - 100);
  const realFocus = HTMLElement.prototype.focus;
  let atLanding = Number.NaN;
  const landing = spyOn(mark, "focus").mockImplementation(function (
    this: HTMLElement,
    options?: FocusOptions
  ) {
    atLanding = boxPx();
    realFocus.call(this, options);
  });
  restores.push(() => landing.mockRestore());
  act(() =>
    within(bar() as HTMLElement)
      .getByRole("button", { name: "Clear selection" })
      .focus()
  );
  await user.keyboard("{Enter}");
  await waitFor(() => expect(mark).toHaveFocus());
  expect(main.style.paddingBottom).toBe("");
  expect(atLanding).toBe(window.innerHeight);
  act(() => window.dispatchEvent(new Event("resize")));
  expect(boxPx()).toBe(atLanding);
});

test("when the List's landing scrolls its box off its end, the kept foot room is released and the box holds its kept height in the landing's own task", async () => {
  const user = userEvent.setup();
  const innerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");
  const docScrollTop = document.documentElement.scrollTop;
  document.documentElement.scrollTop = 0;
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 900 });
  restores.push(() => {
    if (innerHeight === undefined) Reflect.deleteProperty(window, "innerHeight");
    else Object.defineProperty(window, "innerHeight", innerHeight);
    document.documentElement.scrollTop = docScrollTop;
  });
  table(
    Array.from({ length: 3 }, (_, index) => issue(`CORE-${index + 1}`)),
    "",
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-2" });
  const box = tableBox();
  const main = document.querySelector("main");
  if (box === null || main === null) throw new Error("The List drew no box in main");
  main.setAttribute(DOCUMENT_SCROLL_ATTRIBUTE, "");
  const line = document.createElement("p");
  line.textContent = "Pager";
  line.getBoundingClientRect = () => new DOMRect(0, 880, 800, 20);
  main.append(line);
  const pager = screen.getByTestId("issues-table-pager");
  const boxPx = () => Number.parseFloat(box.style.height || box.style.maxHeight) || 400;
  box.style.overflowY = "auto";
  Object.defineProperties(box, {
    clientHeight: { configurable: true, get: () => boxPx() },
    scrollHeight: { configurable: true, get: () => 2000 },
  });
  box.getBoundingClientRect = () => new DOMRect(0, 300, 800, boxPx());
  pager.getBoundingClientRect = () => new DOMRect(0, 300 + boxPx(), 800, 20);
  const head = box.querySelector("thead th") as HTMLElement | null;
  if (head === null) throw new Error("The List drew no header cell");
  head.getBoundingClientRect = () => new DOMRect(0, 300, 800, 40);
  let markTop = 190;
  const scrolled = scrollBoxBy(box, (dy) => {
    markTop -= dy;
  });
  let floatNode: HTMLElement | null = null;
  Object.defineProperty(document, "elementsFromPoint", {
    configurable: true,
    value: () => (floatNode === null ? [line] : [floatNode, line]),
  });
  restores.push(() => Reflect.deleteProperty(document, "elementsFromPoint"));
  const float = render(<FootFloat />);
  floatNode = screen.getByTestId("foot-float");
  const unmountFloat = () => {
    if (floatNode === null) return;
    floatNode = null;
    float.unmount();
  };
  restores.push(() => {
    scrolled.place(0);
    unmountFloat();
    footPassNow();
  });
  await afterFrameAndTasks();
  expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
  expect(main.style.paddingBottom).toBe("80px");
  act(() => window.dispatchEvent(new Event("resize")));
  await afterFrameAndTasks();
  const keptWithRoom = boxPx();
  expect(keptWithRoom).toBe(500);
  const liveMark = () => screen.getByRole("checkbox", { name: "Select CORE-2" });
  await user.click(liveMark());
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  liveMark().getBoundingClientRect = () => new DOMRect(10, markTop, 16, 16);
  scrolled.place(2000 - keptWithRoom);
  unmountFloat();
  expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
  expect(main.style.paddingBottom).toBe("80px");
  act(() => within(bar).getByRole("button", { name: "Clear selection" }).focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(focusedName()).toBe("Select CORE-2"));
  expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
  expect(main.style.paddingBottom).toBe("");
  expect(boxPx()).toBe(580);
  expect(liveMark().getBoundingClientRect().top).toBe(364);
  act(() => window.dispatchEvent(new Event("resize")));
  expect(boxPx()).toBe(580);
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

test("a Move with only closed issues marked keeps no press live, and a live update that then empties the bar leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockRejectedValue(new Error("A refused Move writes nothing"));
  restores.push(() => send.mockRestore());
  const rows = [
    issue("CORE-1", { labels: ["epic"], title: "Target" }),
    issue("CORE-2", { status: "done" }),
    issue("CORE-3", { status: "done" }),
    issue("CORE-4"),
  ];
  const { client } = table(rows, "?nofilter=1", { inMain: true });
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  await user.click(within(bar).getByRole("button", { name: pickNamed("Move to epic") }));
  await user.click(screen.getByRole("option", { name: "Target" }));
  const move = within(bar).getByRole("button", { name: /^Move$/ });
  act(() => move.focus());
  await user.keyboard("{Enter}");
  await screen.findByText(/^Only open issues can change epic\./);
  expect(move.getAttribute("aria-disabled")).toBe("true");
  expect(focusedName()).toBe("Move");
  await afterFrameAndTasks();
  rows.splice(1, 2);
  await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await afterFrameAndTasks();
  expect(focusedName()).toBe("the body");
  expect(send).not.toHaveBeenCalled();
});

const reactGlobals = globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean };

test("the bar's going and its hand-off are one render when the action ends outside the reader's event", async () => {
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
  const acting = reactGlobals.IS_REACT_ACT_ENVIRONMENT;
  reactGlobals.IS_REACT_ACT_ENVIRONMENT = false;
  try {
    reread.resolve([epic, issue("CORE-2"), issue("CORE-3")]);
    for (const _ of Array.from({ length: 40 })) await Promise.resolve();
    expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull();
    expect(focusedName()).toBe("Select CORE-2");
  } finally {
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = acting;
  }
  await act(async () => undefined);
});

test("Start next over three queued issues from the bar, its steps answered one after another, hands the focus to the issue marked last", async () => {
  const user = userEvent.setup();
  const answers: ((saved: Issue) => void)[] = [];
  const send = spyOn(api, "send").mockImplementation(() => {
    const answer = Promise.withResolvers<Issue>();
    answers.push(answer.resolve);
    return answer.promise as never;
  });
  restores.push(() => send.mockRestore());
  table(
    Array.from({ length: 10 }, (_, index) =>
      issue(`CORE-${index + 1}`, { labels: ["legion"], rank: String(index).padStart(3, "0") })
    ),
    "",
    { inMain: true }
  );
  await screen.findByRole("row", { name: "CORE-10 Work CORE-10" });
  for (const key of ["CORE-8", "CORE-9", "CORE-10"])
    await user.click(screen.getByRole("checkbox", { name: `Select ${key}` }));
  act(() =>
    within(screen.getByRole("toolbar", { name: "Selected issues" }))
      .getByRole("button", { name: /^Start next$/ })
      .focus()
  );
  await user.keyboard("{Enter}");
  for (const [step, key] of ["CORE-10", "CORE-9", "CORE-8"].entries()) {
    await waitFor(() => expect(send).toHaveBeenCalledTimes(step + 1));
    await afterFrameAndTasks();
    expect(focusedName()).toBe("Start next");
    await act(async () => answers[step]?.(savedIssue(key)));
  }
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe("Select CORE-10"));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-10");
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
  await user.click(screen.getByRole("button", { name: "Move" }));
  const asked = await screen.findByRole("dialog", { name: "Reopen CORE-99 too?" });
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  return { asked, bar, issues, last, listing, marked, next, sent };
}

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

for (const [how, type, on, answer] of [
  [
    "Cancel",
    "click",
    "Cancel",
    (user: UserEvent, asked: HTMLElement) =>
      user.click(within(asked).getByRole("button", { name: "Cancel" })),
  ],
  ["Escape", "keydown", "Reopen it too", (user: UserEvent) => user.keyboard("{Escape}")],
] as const) {
  test(`${how} in the bar's Move to epic question leaves the focus on the bar's Move`, async () => {
    const user = userEvent.setup();
    const { asked, bar, sent } = await askedToReopen(user);
    const heard = pressAtBarOn(type, within(asked).getByRole("button", { name: on }), bar);
    await answer(user, asked);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(heard.read).toBe(false);
    expect(focusedName()).toBe("Move");
    await afterFrameAndTasks();
    expect(focusedName()).toBe("Move");
    expect(screen.getByRole("toolbar", { name: "Selected issues" }).textContent).toContain(
      "2 selected"
    );
    expect(sent).toEqual([["status-change", "CORE-99", reopenDryRun]]);
  });
}

test("Start next over a selection larger than the page, confirmed in its question, hands the focus to the issue marked last", async () => {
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
  table(rows, "?f.priority=1&size=25", { inMain: true });
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-5" }));
  await user.click(screen.getByRole("button", { name: "Select all 30 matching" }));
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  await user.click(within(bar).getByRole("button", { name: /^Start next$/ }));
  const asked = await screen.findByRole("dialog", { name: "Start these next?" });
  const confirm = within(asked).getByRole("button", { name: /^Start next$/ });
  const heard = pressAtBarOn("click", confirm, bar);
  await user.click(confirm);
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe("Select CORE-5"));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-5");
  expect(heard.read).toBe(true);
});

for (const [how, submit] of [
  [
    "a click on Create epic",
    (user: UserEvent, naming: HTMLElement) =>
      user.click(within(naming).getByRole("button", { name: "Create epic" })),
  ],
  ["Enter in the name field", (user: UserEvent) => user.keyboard("{Enter}")],
] as const) {
  test(`New epic from these, named with no question after and submitted by ${how}, hands the focus to the row now at the marked rows' place, never to the body`, async () => {
    const user = userEvent.setup();
    const sent = answerEpicWrites([epicIssue("CORE-10", "Platform", "triage")]);
    const issues = Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 21}`));
    const { listing } = table(issues, "", { inMain: true });
    await screen.findByRole("checkbox", { name: "Select CORE-40" });
    const order = [...document.querySelectorAll("[data-issue-row]")].map(
      (row) => row.getAttribute("data-issue-row") ?? ""
    );
    const [last = "", marked = "", next = ""] = order.slice(11, 14);
    restores.push(layRowsOut("[data-issue-row]", 9));
    await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
    await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
    const bar = screen.getByRole("toolbar", { name: "Selected issues" });
    await user.click(within(bar).getByRole("button", { name: "New epic from these" }));
    const naming = await screen.findByRole("dialog", { name: "Name the new epic" });
    await user.type(within(naming).getByRole("textbox", { name: "Name" }), "Platform");
    const reread = Promise.withResolvers<IssueSummary[]>();
    const reads = listing.mock.calls.length;
    listing.mockImplementation(() => reread.promise);
    const heard = pressAtBarOn("submit", naming, bar);
    await submit(user, naming);
    await waitFor(() => expect(sent.filter(([kind]) => kind === "PATCH")).toHaveLength(2));
    expect(sent[0]).toEqual([
      "create",
      "CORE-10",
      { labels: ["epic"], project: "CORE", title: "Platform" },
    ]);
    expect(screen.queryByRole("dialog")).toBeNull();
    await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
    await act(async () =>
      reread.resolve(issues.filter(({ key }) => key !== marked && key !== last))
    );
    await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
    await waitFor(() => expect(focusedName()).toBe(`Select ${next}`));
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${next}`);
    expect(heard.read).toBe(true);
  });
}

test("the rename dialog, which no bar action opens, arms nothing at the bar's root when submitted", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(
    async (request) => savedIssue(request.path.split("/").at(-1) ?? "") as never
  );
  restores.push(() => send.mockRestore());
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Platform" }),
      issue("CORE-2", { parent: "CORE-1" }),
      issue("CORE-3", { parent: "CORE-1" }),
    ],
    "?group=epic",
    { inMain: true }
  );
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  const heading = screen.getByRole("link", { name: "CORE-1 · Platform" }).closest("tr");
  if (!heading) throw new Error("The epic has no heading row");
  await user.click(within(heading).getByRole("button", { name: "Epic actions ▾" }));
  await user.click(screen.getByRole("button", { name: "Rename" }));
  const naming = await screen.findByRole("dialog", { name: "Rename the epic" });
  const field = within(naming).getByRole("textbox", { name: "Name" });
  await user.clear(field);
  await user.type(field, "Payments");
  const heard = pressAtBarOn("submit", naming, bar);
  await user.click(within(naming).getByRole("button", { name: "Rename epic" }));
  await waitFor(() => expect(send).toHaveBeenCalled());
  expect(heard.read).toBe(false);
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
        .filter((name) => /^(?:[\w-]+:)*(?:h|mt|mb|leading|overflow)-/.test(name))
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
      ["h-7", "leading-7", "mb-2"],
      ["h-11", "md:h-7", "touch-floor:h-11"],
      ["leading-4", "mt-2"],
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
    expect(counts.className).toContain("truncate");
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
    expect(screen.getByTestId(STRIP_TEST_ID).firstElementChild?.className).toContain("truncate");
  } finally {
    await act(async () => later.resolve());
  }
});

test("Claimed by picks the issues nobody is working, and ?unclaimed=1 still opens that view", async () => {
  const user = userEvent.setup();
  const held: IssueSummary["claim"] = {
    actor: { kind: "user", id: "bob" },
    at: "2026-09-10T00:00:00Z",
  };
  table([issue("CORE-1", { claim: held }), issue("CORE-2")], "?unclaimed=1");
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  expect(screen.queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Unclaimed" })).toBeNull();
  await user.click(screen.getByRole("button", { name: /^Filter Claimed by/ }));
  const picked = screen.getByRole("option", { name: /^Nobody or lapsed/ });
  expect(picked.getAttribute("aria-selected")).toBe("true");
  await user.click(picked);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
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

test("Claimed by draws no count beside the values the agent registry decides until it answers, and Nobody's from the first", async () => {
  const user = userEvent.setup();
  const registry = Promise.withResolvers<Agent[]>();
  const gone: IssueSummary["claim"] = {
    actor: { kind: "session", id: "session-gone", origin: { session_title: "Gone holder" } },
    at: "2026-09-10T00:00:00Z",
  };
  table([issue("CORE-1"), issue("CORE-2", { claim: gone })], "", { agents: registry.promise });
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await user.click(screen.getByRole("button", { name: /^Filter Claimed by/ }));
  const claims = () => optionNames(screen.getByRole("listbox", { name: "Claimed by options" }));
  expect(claims()).toHaveLength(3);
  expect(claims().filter((name) => /, \d+ issues?$/.test(name))).toEqual(["Nobody, 1 issue"]);
  registry.resolve([]);
  await waitFor(() => expect(claims()).toContain("Nobody or lapsed, 2 issues"));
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
  const gone: IssueSummary["claim"] = {
    actor: { kind: "session", id: "session-gone", origin: { session_title: "Gone holder" } },
    at: "2026-09-10T00:00:00Z",
  };
  table(
    [
      issue("CORE-1", { assignee: "alice", priority: 1 }),
      issue("CORE-2", { assignee: "bob", claim: gone, priority: 2 }),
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
  registry.resolve([]);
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

test("a scroll alone does no layout reads for the table's own box", async () => {
  table([issue("CORE-1"), issue("CORE-2")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const box = screen.getByTestId("issues-table-scroll");
  const measured: string[] = [];
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    measured.push(
      this instanceof HTMLElement ? (this.dataset.testid ?? this.tagName) : this.tagName
    );
    return new DOMRect(0, 0, 1000, 600);
  });
  restores.push(() => rect.mockRestore());
  act(() => {
    box.dispatchEvent(new Event("scroll", { bubbles: false }));
    window.dispatchEvent(new Event("scroll"));
  });
  await endWindowScroll();
  expect(measured.filter((name) => name === "issues-table-scroll" || name === "THEAD")).toEqual([]);
});

test("the box is measured through an observer over itself and the content above it", async () => {
  const sizes = installResizeObserver();
  restores.push(() => sizes.restore());
  table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const box = screen.getByTestId("issues-table-scroll");
  const above = screen.getByRole("region", { name: "Project issues" }).firstElementChild;
  if (!above) throw new Error("The table has no content above it");
  const measured: string[] = [];
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    measured.push(
      this instanceof HTMLElement ? (this.dataset.testid ?? this.tagName) : this.tagName
    );
    return new DOMRect(0, 0, 1000, 600);
  });
  restores.push(() => rect.mockRestore());
  sizes.resize(above);
  expect(measured).toContain("issues-table-scroll");
  measured.length = 0;
  sizes.resize(box);
  expect(measured).toContain("issues-table-scroll");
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
  await user.click(within(heading).getByRole("button", { name: "Epic actions ▾" }));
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
  const send = spyOn(api, "send").mockImplementation(async () => {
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
  await user.click(within(heading).getByRole("button", { name: "Epic actions ▾" }));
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

test("the List stores a reader's first layout with Updated hidden and no listing column", async () => {
  table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  expect(localStorage.getItem("dispatch.project-table.CORE")).toBe(
    '{"sizing":{},"order":[],"visibility":{"updated":false}}'
  );
});

test("a stored width under an inherited name such as toString is dropped", () => {
  localStorage.setItem("dispatch.project-table.CORE", '{"sizing":{"toString":200,"title":360}}');
  expect(readLayout(tableStorageKey("CORE"), ISSUE_TABLE_COLUMNS).sizing).toEqual({ title: 360 });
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

test("the List draws its columns at the registry's widths and pins at 1400 px", async () => {
  expect(await headerLayout(1400)).toEqual([
    "- 44px 0px",
    "Priority 140px 44px",
    "Key 108px 184px",
    "Title 380px 292px",
    "Queue 124px -",
    ...UNPINNED_REST,
  ]);
});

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
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({
      action: { id: "waiting", kind: "startNext", project: "CORE", keys: ["CORE-2"], writes: {} },
    })
  );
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
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({
      action: {
        id: "merging",
        kind: "merge",
        project: "CORE",
        keys: [],
        source: "CORE-1",
        target: "CORE-2",
        writes: {},
      },
    })
  );
  table([
    issue("CORE-1", { labels: ["epic"], title: "Source" }),
    issue("CORE-2", { labels: ["epic"], title: "Target" }),
  ]);
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() => expect(paths).toEqual(["/api/v1/issues/CORE-1"]));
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
  await user.click(within(source).getByRole("button", { name: "Epic actions ▾" }));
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
  await waitFor(() =>
    expect(
      JSON.parse(localStorage.getItem("dispatch.project-table.CORE") ?? "{}").action?.writes.reason
    ).toBeUndefined()
  );
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() =>
    expect(paths).toEqual([
      "/api/v1/issues/CORE-1/messages",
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
  await user.click(within(source).getByRole("button", { name: "Epic actions ▾" }));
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
        await user.click(within(source).getByRole("button", { name: "Epic actions ▾" }));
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

function firstPageBehindQueueHead() {
  const sent: { path: string; body: unknown }[] = [];
  const send = spyOn(api, "send").mockImplementation(async (request) => {
    sent.push({ path: request.path, body: request.body });
    return savedIssue(request.path.slice(request.path.lastIndexOf("/") + 1)) as never;
  });
  restores.push(() => send.mockRestore());
  const advances = [{ id: "ship-it", inherited: false }];
  const rows = Array.from({ length: 200 }, (_, index) =>
    issue(`CORE-${index + 1}`, {
      advances,
      labels: ["legion"],
      priority: 1,
      rank: `a${String(index + 1).padStart(3, "0")}`,
    })
  );
  rows.push(issue("CORE-201", { advances, labels: ["legion"], priority: 1, rank: "B" }));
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

test("offline, Take out of epic whose list read never settles hands the focus to the marked issue's checkbox at the request deadline, never to the body", async () => {
  const online = onlineManager.isOnline();
  const answer = Promise.withResolvers<Issue>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  restores.push(() => send.mockRestore());
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Table epic" }),
      issue("CORE-2", { parent: "CORE-1" }),
    ],
    "",
    { client, inMain: true }
  );
  await userEvent.setup().click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  const bar = () => screen.queryByRole("toolbar", { name: "Selected issues" });
  const takeOut = within(bar() as HTMLElement).getByRole("button", { name: "Take out of epic" });
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    onlineManager.setOnline(false);
    act(() => takeOut.focus());
    await user.keyboard("{Enter}");
    await tick(0);
    expect(send).toHaveBeenCalledTimes(1);
    answer.resolve(savedIssue("CORE-2"));
    const focused = new Set<string>();
    for (let waited = 0; bar() !== null && waited <= REQUEST_DEADLINE_MS + 2_000; waited += 500) {
      focused.add(focusedName());
      await tick(500);
    }
    expect(bar()?.textContent ?? "no bar").toBe("no bar");
    expect([...focused]).toEqual(["Take out of epic"]);
    expect(focusedName()).toBe("Select CORE-2");
    await tick(500);
    expect(focusedName()).toBe("Select CORE-2");

    act(() => onlineManager.setOnline(true));
    await tick(0);
  } finally {
    onlineManager.setOnline(online);
    realClock();
  }
});

test("offline, Take out of epic under the Epic filter whose list read outlives its bound lands on the row at the issue's place once the read drops it", async () => {
  const online = onlineManager.isOnline();
  const answer = Promise.withResolvers<Issue>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  restores.push(() => send.mockRestore());
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const epic = issue("CORE-1", { labels: ["epic"], title: "Table epic" });
  const children = ["CORE-2", "CORE-3", "CORE-4"].map((key) => issue(key, { parent: "CORE-1" }));
  const { listing } = table(
    [epic, ...children],
    `?f.epic=${encodeURIComponent("CORE-1 · Table epic")}`,
    {
      client,
      inMain: true,
    }
  );
  await userEvent.setup().click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
  const bar = () => screen.queryByRole("toolbar", { name: "Selected issues" });
  const takeOut = within(bar() as HTMLElement).getByRole("button", { name: "Take out of epic" });
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    onlineManager.setOnline(false);
    act(() => takeOut.focus());
    await user.keyboard("{Enter}");
    await tick(0);
    expect(send).toHaveBeenCalledTimes(1);
    answer.resolve(savedIssue("CORE-3"));
    for (let waited = 0; bar() !== null && waited <= REQUEST_DEADLINE_MS + 2_000; waited += 500) {
      await tick(500);
    }
    expect(bar()?.textContent ?? "no bar").toBe("no bar");
    expect(screen.queryByRole("checkbox", { name: "Select CORE-3" })).not.toBeNull();

    listing.mockImplementation(async () => [
      epic,
      issue("CORE-2", { parent: "CORE-1" }),
      issue("CORE-3"),
      issue("CORE-4", { parent: "CORE-1" }),
    ]);
    act(() => onlineManager.setOnline(true));
    for (
      let waited = 0;
      screen.queryByRole("checkbox", { name: "Select CORE-3" }) !== null && waited <= 5_000;
      waited += 250
    ) {
      await tick(250);
    }
    expect(screen.queryByRole("checkbox", { name: "Select CORE-3" })).toBeNull();
    expect(focusedName()).toBe("Select CORE-4");
  } finally {
    onlineManager.setOnline(online);
    realClock();
  }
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

async function clearSelectionWithMarkUndrawn() {
  sizeVirtualRows();
  const user = userEvent.setup();
  const rows = Array.from({ length: 50 }, (_, index) => issue(`CORE-${index + 1}`));
  table(rows, "", { inMain: true });
  await screen.findByRole("checkbox", { name: "Select CORE-1" });
  const box = tableBox();
  if (box === null) throw new Error("The List drew no box for its rows");
  const scrolledTo: number[] = [];
  const scrollToSpy = spyOn(box, "scrollTo").mockImplementation(
    (options?: ScrollToOptions | number, y?: number) => {
      const top = typeof options === "number" ? y : options?.top;
      if (top !== undefined) scrolledTo.push(top);
    }
  );
  restores.push(() => scrollToSpy.mockRestore());

  await user.click(screen.getByRole("checkbox", { name: "Select CORE-1" }));
  scrollListBoxTo(box, 2_500);
  expect(screen.queryByRole("checkbox", { name: "Select CORE-1" })).toBeNull();

  const clear = within(screen.getByRole("toolbar", { name: "Selected issues" })).getByRole(
    "button",
    { name: "Clear selection" }
  );
  act(() => clear.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).toBeNull());
  expect(scrolledTo.length).toBeGreaterThan(0);
  expect(screen.queryByRole("checkbox", { name: "Select CORE-1" })).toBeNull();
  expect(focusedName()).toBe("Project issues table");
  return { box, scrolledTo };
}

test("a wheel while the List's table is drawing an undrawn row cancels its pending landing", async () => {
  const { box, scrolledTo } = await clearSelectionWithMarkUndrawn();

  document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));

  scrollListBoxTo(box, scrolledTo.at(-1) ?? 0);
  expect(screen.getByRole("checkbox", { name: "Select CORE-1" })).toBeInTheDocument();
  expect(focusedName()).not.toBe("Select CORE-1");
  expect(focusedName()).toBe("Project issues table");
});

test("Clear selection lands on the checkbox of the undrawn row marked last once the List's table draws it", async () => {
  const { box, scrolledTo } = await clearSelectionWithMarkUndrawn();

  scrollListBoxTo(box, scrolledTo.at(-1) ?? 0);
  expect(screen.getByRole("checkbox", { name: "Select CORE-1" })).toBeInTheDocument();
  expect(focusedName()).toBe("Select CORE-1");
});

test("offline, Take out of epic whose list read outlives its bound lands on an undrawn marked row once the read settles", async () => {
  sizeVirtualRows();
  const online = onlineManager.isOnline();
  const answer = Promise.withResolvers<Issue>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  restores.push(() => send.mockRestore());
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const epic = issue("CORE-1", { labels: ["epic"], title: "Table epic" });
  const rows = [
    epic,
    issue("CORE-2", { parent: "CORE-1" }),
    ...Array.from({ length: 48 }, (_, index) => issue(`CORE-${index + 3}`)),
  ];
  const { listing } = table(rows, "", { client, inMain: true });
  await screen.findByRole("checkbox", { name: "Select CORE-2" });
  const box = tableBox();
  if (box === null) throw new Error("The List drew no box for its rows");
  const scrolledTo: number[] = [];
  const scrollToSpy = spyOn(box, "scrollTo").mockImplementation(
    (options?: ScrollToOptions | number, y?: number) => {
      const top = typeof options === "number" ? y : options?.top;
      if (top !== undefined) scrolledTo.push(top);
    }
  );
  restores.push(() => scrollToSpy.mockRestore());

  await userEvent.setup().click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  scrollListBoxTo(box, 2_500);
  expect(screen.queryByRole("checkbox", { name: "Select CORE-2" })).toBeNull();

  const bar = () => screen.queryByRole("toolbar", { name: "Selected issues" });
  const takeOut = within(bar() as HTMLElement).getByRole("button", { name: "Take out of epic" });
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    onlineManager.setOnline(false);
    act(() => takeOut.focus());
    await user.keyboard("{Enter}");
    await tick(0);
    expect(send).toHaveBeenCalledTimes(1);
    answer.resolve(savedIssue("CORE-2"));
    const focusedWhileWaiting = new Set<string>();
    for (let waited = 0; bar() !== null && waited <= REQUEST_DEADLINE_MS + 2_000; waited += 500) {
      focusedWhileWaiting.add(focusedName());
      await tick(500);
    }
    expect(bar()?.textContent ?? "no bar").toBe("no bar");
    expect(focusedWhileWaiting).not.toContain("the body");
    expect(scrolledTo).toEqual([]);
    expect(focusedName()).toBe("Project issues table");

    listing.mockImplementation(async () => [epic, issue("CORE-2"), ...rows.slice(2)]);
    act(() => onlineManager.setOnline(true));
    for (let waited = 0; scrolledTo.length === 0 && waited <= 5_000; waited += 250) {
      await tick(250);
    }
    expect(scrolledTo.length).toBeGreaterThan(0);
    scrollListBoxTo(box, scrolledTo.at(-1) ?? 0);
    expect(screen.getByRole("checkbox", { name: "Select CORE-2" })).toBeInTheDocument();
    expect(focusedName()).toBe("Select CORE-2");
  } finally {
    onlineManager.setOnline(online);
    realClock();
  }
});

test("after a partly refused Take out of epic, Clear selection lands on the issue marked last and owes nothing", async () => {
  const user = userEvent.setup();
  answerIssuePatches().mockImplementation(async (key) => {
    if (key === "CORE-3") return savedIssue(key);
    throw new ApiError(403, { error: "Parent refused", code: "FORBIDDEN" });
  });
  table(
    [
      issue("CORE-1", { labels: ["epic"], title: "Table epic" }),
      issue("CORE-2", { parent: "CORE-1" }),
      issue("CORE-3", { parent: "CORE-1" }),
    ],
    "",
    { inMain: true }
  );
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-3" }));
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-2" }));
  const bar = () => screen.getByRole("toolbar", { name: "Selected issues" });
  await user.click(within(bar()).getByRole("button", { name: "Take out of epic" }));
  expect((await screen.findByRole("alert")).textContent).toContain("1 of 2 changes saved.");
  const clear = () => within(bar()).getByRole("button", { name: "Clear selection" });
  await waitFor(() => expect(clear().getAttribute("aria-disabled")).not.toBe("true"));
  expect(screen.getByRole("checkbox", { name: "Select CORE-3" }).closest("tr")?.dataset.moved).toBe(
    "true"
  );
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Select CORE-2" }).checked).toBe(
    true
  );

  await user.click(clear());
  await afterFrameAndTasks();
  expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull();
  expect(focusedName()).toBe("Select CORE-2");
  document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-2");
});

test("with Take out of epic's writes held and both marks then unticked by a click that leaves the focus on the mark, the List names the rows from the press and the focus ends on the checkbox of the row now at their place", async () => {
  const user = userEvent.setup();
  const rows = [
    issue("CORE-1", { labels: ["epic"], title: "Table epic" }),
    ...Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 2}`, { parent: "CORE-1" })),
  ];
  const held = new Map<string, () => void>();
  const send = spyOn(api, "send").mockImplementation((request) => {
    const key = request.path.split("/").at(-1) ?? "";
    const answer = Promise.withResolvers<Issue>();
    held.set(key, () => {
      rows.splice(
        rows.findIndex((row) => row.key === key),
        1,
        issue(key)
      );
      answer.resolve(savedIssue(key));
    });
    return answer.promise as never;
  });
  restores.push(() => send.mockRestore());
  table(rows, `?f.epic=${encodeURIComponent("CORE-1 · Table epic")}`, { inMain: true });
  await screen.findByRole("checkbox", { name: "Select CORE-21" });
  const order = drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "");
  const [upper = "", lower = "", next = ""] = order.slice(11, 14);
  expect([upper, lower, next].includes("CORE-1")).toBe(false);
  restores.push(layRowsOut("[data-issue-row]", 9));
  const marks = [lower, upper].map((key) =>
    screen.getByRole("checkbox", { name: `Select ${key}` })
  );
  for (const mark of marks) await user.click(mark);
  act(() =>
    within(screen.getByRole("toolbar", { name: "Selected issues" }))
      .getByRole("button", { name: "Take out of epic" })
      .focus()
  );
  await user.keyboard("{Enter}");
  await waitFor(() => expect([...held.keys()].sort()).toEqual([lower, upper].sort()));
  for (const mark of marks) await user.click(mark);
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  expect(focusedName()).toBe(`Select ${upper}`);
  await act(async () => {
    for (const answer of held.values()) answer();
  });
  await waitFor(() =>
    expect(screen.queryByRole("checkbox", { name: `Select ${upper}` })).toBeNull()
  );
  expect(screen.queryByRole("checkbox", { name: `Select ${lower}` })).toBeNull();
  await waitFor(() => expect(focusedName()).toBe(`Select ${next}`));
  await afterFrameAndTasks();
  expect(focusedName()).toBe(`Select ${next}`);
});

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

function metaKeyDown(target: Element, key: string, code: string): void {
  act(() => {
    target.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, code: "MetaLeft", key: "Meta", metaKey: true })
    );
    target.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, code, key, metaKey: true }));
  });
}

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

function afterTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

function listMark(key: string): HTMLElement {
  return screen.getByRole("checkbox", { name: `Select ${key}` });
}

function focusedRow(): string | null {
  return (
    document.activeElement?.closest("[data-issue-row]")?.getAttribute("data-issue-row") ?? null
  );
}

interface HeldTakeOut {
  readonly before: string;
  readonly last: string;
  readonly letGo: () => Promise<void>;
  readonly moves: { readonly focused: readonly FocusMove[]; readonly scrolled: readonly Element[] };
  readonly next: string;
  readonly other: string;
}

async function holdTakeOut(
  user: UserEvent,
  { filtered = true, queued = false }: { filtered?: boolean; queued?: boolean } = {}
): Promise<HeldTakeOut> {
  const rows = [
    issue("CORE-1", { labels: ["epic"], title: "Table epic" }),
    ...Array.from({ length: 20 }, (_, index) =>
      issue(`CORE-${index + 2}`, { labels: queued ? ["legion"] : [], parent: "CORE-1" })
    ),
  ];
  const held = new Map<string, () => void>();
  const send = spyOn(api, "send").mockImplementation((request) => {
    const key = request.path.split("/").at(-1) ?? "";
    const answer = Promise.withResolvers<Issue>();
    held.set(key, () => {
      rows.splice(
        rows.findIndex((row) => row.key === key),
        1,
        issue(key)
      );
      answer.resolve(savedIssue(key));
    });
    return answer.promise as never;
  });
  restores.push(() => send.mockRestore());
  table(rows, filtered ? `?f.epic=${encodeURIComponent("CORE-1 · Table epic")}` : "", {
    inMain: true,
  });
  await screen.findByRole("checkbox", { name: "Select CORE-21" });
  const order = drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "");
  const [before = "", last = "", other = "", next = ""] = order.slice(10, 14);
  expect([before, last, other, next].includes("CORE-1")).toBe(false);
  restores.push(layRowsOut("[data-issue-row]", 9));
  const moves = watchMoves();
  restores.push(moves.restore);
  await user.click(listMark(other));
  await user.click(listMark(last));
  act(() =>
    within(screen.getByRole("toolbar", { name: "Selected issues" }))
      .getByRole("button", { name: "Take out of epic" })
      .focus()
  );
  await user.keyboard("{Enter}");
  await waitFor(() => expect([...held.keys()].sort()).toEqual([last, other].sort()));
  const letGo = async () => {
    const answers = [...held.values()];
    held.clear();
    await act(async () => {
      for (const answer of answers) answer();
    });
    if (filtered) {
      await waitFor(() =>
        expect(screen.queryByRole("checkbox", { name: `Select ${last}` })).toBeNull()
      );
    }
  };
  return { before, last, letGo, moves, next, other };
}

async function owedTakeOut(user: UserEvent, filtered = true): Promise<HeldTakeOut> {
  const held = await holdTakeOut(user, { filtered });
  for (const key of [held.other, held.last]) {
    const mark = listMark(key);
    act(() => {
      mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      mark.click();
    });
  }
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe(`Select ${held.last}`));
  return held;
}

type ListReader = (user: UserEvent, held: HeldTakeOut) => Promise<void>;

describe("the selection bar's hand-off over the List, by each rule and each kind of the reader's act", () => {
  test("Owed: the bar gone while its rows are listed parks the focus on the checkbox of the row marked last, with no scroll", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    const parkedOn = held.moves.focused.at(-1);
    expect(
      parkedOn &&
        `${parkedOn.target.getAttribute("aria-label")} ${JSON.stringify(parkedOn.options)}`
    ).toBe(`Select ${held.last} {"preventScroll":true}`);
    const from = held.moves.focused.length;
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${held.last}`);
    expect(held.moves.focused.length).toBe(from);
    expect(held.moves.scrolled.map((element) => element.tagName)).toEqual([]);
  });

  test("Landed: once the two rows have gone, the focus lands once on the checkbox of the row now at their place, with no scroll", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    const from = held.moves.focused.length;
    await held.letGo();
    await waitFor(() => expect(focusedName()).toBe(`Select ${held.next}`));
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${held.next}`);
    expect(
      held.moves.focused
        .slice(from)
        .map((move) => `${move.target.getAttribute("aria-label")} ${JSON.stringify(move.options)}`)
    ).toEqual([`Select ${held.next} {"preventScroll":true}`]);
    expect(held.moves.scrolled.map((element) => element.tagName)).toEqual([]);
    expect(tableBox()?.scrollTop).toBe(0);
  });

  test("Handed on: the page's own move of the focus to a row that stays, while the landing is owed, ends it unmade", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    act(() => listMark(held.before).focus());
    await held.letGo();
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${held.before}`);
  });

  test("the act's end stands: a wheel over the parked checkbox of a row the action then keeps listed lands nothing once no row is named leaving", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user, false);
    act(() => {
      listMark(held.last).dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    });
    await act(afterTask);
    const from = held.moves.focused.length;
    await held.letGo();
    await waitFor(() => expect(listMark(held.last).closest("tr")?.dataset.moved).toBe("true"));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${held.last}`);
    expect(held.moves.focused.slice(from).map((move) => move.target.tagName)).toEqual([]);
  });

  test("a dialog the bar opened: Enter on the Move to epic question's confirm counts as a press in the bar, and the focus lands on the row now at the marked rows' place", async () => {
    const user = userEvent.setup();
    const { asked, issues, last, listing, marked, next, sent } = await askedToReopen(user);
    const reread = Promise.withResolvers<IssueSummary[]>();
    const reads = listing.mock.calls.length;
    listing.mockImplementation(() => reread.promise);
    act(() => within(asked).getByRole("button", { name: "Reopen it too" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(sent.filter(([kind]) => kind === "PATCH")).toHaveLength(2));
    await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
    await act(async () =>
      reread.resolve(issues.filter(({ key }) => key !== marked && key !== last))
    );
    await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
    await waitFor(() => expect(focusedName()).toBe(`Select ${next}`));
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${next}`);
  });

  test("the landing keeps the box's own scroll padding: the checkbox now at the marked rows' place, partly under the sticky head, is scrolled to the box's 64 px padding by the least distance", async () => {
    const user = userEvent.setup();
    const held = await holdTakeOut(user);
    await user.click(listMark(held.other));
    await user.click(listMark(held.last));
    await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
    const box = tableBox();
    if (box === null) throw new Error("The List drew no scroll box");
    const cell = listMark("every row on this page").closest("th");
    if (cell === null) throw new Error("The List drew no header cell for its Select column");
    const landing = listMark(held.next);
    let markTop = 50;
    const drawn: readonly (readonly [Element, () => DOMRect])[] = [
      [box, () => new DOMRect(0, 0, 1000, 600)],
      [cell, () => new DOMRect(0, 0, 44, 60)],
      [landing, () => new DOMRect(12, markTop, 14, 14)],
    ];
    for (const [element, rect] of drawn) {
      Object.defineProperty(element, "getBoundingClientRect", { configurable: true, value: rect });
      restores.push(() => Reflect.deleteProperty(element, "getBoundingClientRect"));
    }
    box.style.overflowX = "auto";
    box.style.overflowY = "auto";
    const { moved } = scrollBoxBy(box, (dy) => {
      markTop -= dy;
    });
    await held.letGo();
    await waitFor(() => expect(landing).toHaveFocus());
    expect(moved).toEqual([{ top: -14 }]);
    expect(landing.getBoundingClientRect().top).toBe(64);
  });

  test("a press on a marked row's Start next, which Take out of epic holds, counts as the bar's: the focus lands at the marked rows' place once they go", async () => {
    const user = userEvent.setup();
    const held = await holdTakeOut(user, { queued: true });
    const row = listMark(held.last).closest<HTMLElement>("tr");
    if (row === null) throw new Error(`${held.last} stands in no row`);
    const startNext = within(row).getByRole("button", { name: "Start next" });
    expect(startNext.getAttribute("aria-disabled")).toBe("true");
    await pressFor100ms(startNext, row, "pointerup");
    await held.letGo();
    await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
    await waitFor(() => expect(focusedName()).toBe(`Select ${held.next}`));
  });

  const stillOwed: readonly (readonly [string, ListReader])[] = [
    [
      "j from the parked checkbox into the other leaving row, a key with its own keyup",
      async (user, held) => {
        await user.keyboard("j");
        await act(afterTask);
        expect(focusedRow()).toBe(held.other);
      },
    ],
    [
      "⌘C on the parked checkbox, whose keyup never comes",
      async (_user, held) => {
        metaKeyDown(listMark(held.last), "c", "KeyC");
        await act(afterTask);
      },
    ],
    [
      "a press on the parked checkbox that the engine cancels",
      async (_user, held) => {
        const mark = listMark(held.last);
        await pressFor100ms(mark, mark, "pointercancel");
        await act(afterTask);
      },
    ],
    [
      "a wheel over the parked checkbox",
      async (_user, held) => {
        act(() => {
          listMark(held.last).dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        });
        await act(afterTask);
      },
    ],
    [
      "j into the other leaving row, whose rows then go with the engine's focusout before the key's keyup (Chromium, WebKit)",
      async (user, held) => {
        await user.keyboard("{j>}");
        restores.push(blurOnRemoval());
        await held.letGo();
        expect(document.activeElement).toBe(document.body);
        await user.keyboard("{/j}");
      },
    ],
    [
      "j into the other leaving row, whose rows then go with no focusout before the key's keyup (Firefox)",
      async (user, held) => {
        await user.keyboard("{j>}");
        await held.letGo();
        expect(document.activeElement).toBe(document.body);
        await user.keyboard("{/j}");
      },
    ],
  ];
  for (const [what, reader] of stillOwed) {
    test(`Cancelled: ${what} leaves the focus in a leaving row, or on the body its control left, so the landing stays owed and is made at the marked rows' place`, async () => {
      const user = userEvent.setup();
      const held = await owedTakeOut(user);
      await reader(user, held);
      await held.letGo();
      await waitFor(() => expect(focusedName()).toBe(`Select ${held.next}`));
      await afterFrameAndTasks();
      expect(focusedName()).toBe(`Select ${held.next}`);
    });
  }

  const ended: readonly (readonly [string, ListReader])[] = [
    [
      "a press held 100 ms on a blank part of the page, then its click",
      () => pressFor100ms(document.body, null, "pointerup"),
    ],
    [
      "j into the other leaving row with a window blur before its keyup",
      async (user) => {
        await user.keyboard("{j>}");
        act(() => {
          window.dispatchEvent(new Event("blur"));
        });
        await user.keyboard("{/j}");
        await act(afterTask);
      },
    ],
  ];
  for (const [what, reader] of ended) {
    test(`Cancelled: ${what} ends what is owed, and nothing lands once the rows go`, async () => {
      const user = userEvent.setup();
      const held = await owedTakeOut(user);
      await reader(user, held);
      await held.letGo();
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(focusedName()).toBe("the body");
    });
  }

  const readLate: readonly (readonly [string, ListReader, ListReader])[] = [
    [
      "j is read a task after its own keyup",
      (user) => user.keyboard("{j>}"),
      (user) => user.keyboard("{/j}"),
    ],
    [
      "a press held 100 ms is read a task after its pointerup, and its click",
      async (_user, held) => {
        act(() => {
          listMark(held.last).dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        });
        await act(() => Bun.sleep(100));
      },
      async () => {
        act(() => {
          document.body.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
          document.body.click();
        });
      },
    ],
    [
      "a press the engine cancels is read a task after its pointercancel",
      async (_user, held) => {
        act(() => {
          listMark(held.last).dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        });
      },
      async () => {
        act(() => {
          document.body.dispatchEvent(new PointerEvent("pointercancel", { bubbles: true }));
        });
      },
    ],
    [
      "a press whose checkbox leaves the page with the engine's focusout is heard at its pointerup on the document (Chromium, WebKit)",
      async (_user, held) => {
        act(() => {
          listMark(held.last).dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        });
        restores.push(blurOnRemoval());
      },
      async (_user, held) => {
        act(() => {
          listMark(held.next).dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        });
      },
    ],
    [
      "a press whose checkbox leaves the page with no focusout is heard at its pointerup on the document (Firefox)",
      async (_user, held) => {
        act(() => {
          listMark(held.last).dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        });
      },
      async (_user, held) => {
        act(() => {
          listMark(held.next).dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        });
      },
    ],
  ];
  for (const [what, first, answer] of readLate) {
    test(`When the act is read: ${what}, and the rows that go before then land nothing until it`, async () => {
      const user = userEvent.setup();
      const held = await owedTakeOut(user);
      await first(user, held);
      await held.letGo();
      await afterFrameAndTasks();
      expect(focusedName()).toBe("the body");
      await answer(user, held);
      await waitFor(() => expect(focusedName()).toBe(`Select ${held.next}`));
      await afterFrameAndTasks();
      expect(focusedName()).toBe(`Select ${held.next}`);
    });
  }

  test("When the act is read: Shift held alone is no act, and the rows that go while it is held are landed at once", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    await user.keyboard("{Shift>}");
    await held.letGo();
    await waitFor(() => expect(focusedName()).toBe(`Select ${held.next}`));
    await user.keyboard("{/Shift}");
  });

  test("When the act is read: a wheel is read a task after it, so a focus moved onto the body in its own task ends what is owed", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    const mark = listMark(held.last);
    act(() => {
      mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
      mark.blur();
    });
    await act(afterTask);
    await held.letGo();
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(focusedName()).toBe("the body");
  });

  test("When the act is read: a window blur between a press's pointerdown and its pointerup ends the wait unread, and nothing lands once the rows go", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    const mark = listMark(held.last);
    act(() => {
      mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      window.dispatchEvent(new Event("blur"));
      mark.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
    });
    await act(afterTask);
    await held.letGo();
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(focusedName()).toBe("the body");
  });

  const remembered: readonly (readonly [string, ListReader])[] = [
    [
      "j from the row above into the row marked last, a key with its own keyup",
      async (user, held) => {
        act(() => listMark(held.before).focus());
        await user.keyboard("j");
        expect(focusedRow()).toBe(held.last);
      },
    ],
    [
      "⌘C on the checkbox of the row marked last, whose keyup never comes",
      async (_user, held) => {
        act(() => listMark(held.last).focus());
        metaKeyDown(listMark(held.last), "c", "KeyC");
        await act(afterTask);
      },
    ],
    [
      "a press held 100 ms on the checkbox of the row marked last, whose click unticks it",
      async (_user, held) => {
        const mark = listMark(held.last);
        await pressFor100ms(mark, mark, "pointerup");
        expect(mark).not.toBeChecked();
        expect(screen.getByRole("toolbar", { name: "Selected issues" })).toBeInTheDocument();
      },
    ],
    [
      "a press on the checkbox of the row marked last that the engine cancels",
      async (_user, held) => {
        const mark = listMark(held.last);
        await pressFor100ms(mark, mark, "pointercancel");
      },
    ],
    [
      "a wheel over the focused checkbox of the row marked last",
      async (_user, held) => {
        const mark = listMark(held.last);
        act(() => mark.focus());
        act(() => {
          mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        });
        await act(afterTask);
      },
    ],
    [
      "the focused checkbox of the row marked last taken out of the page with the engine's focusout (Chromium, WebKit)",
      async (_user, held) => {
        act(() => listMark(held.last).focus());
        restores.push(blurOnRemoval());
      },
    ],
    [
      "the focused checkbox of the row marked last taken out of the page with no focusout (Firefox)",
      async (_user, held) => {
        act(() => listMark(held.last).focus());
      },
    ],
    [
      "a window blur with the focus on the checkbox of the row marked last",
      async (_user, held) => {
        act(() => listMark(held.last).focus());
        act(() => {
          window.dispatchEvent(new Event("blur"));
        });
      },
    ],
  ];
  for (const [what, reader] of remembered) {
    test(`Remembered: ${what} while the bar is up is remembered, and the bar's going with that row owes the landing at the marked rows' place`, async () => {
      const user = userEvent.setup();
      const held = await holdTakeOut(user);
      await reader(user, held);
      expect(screen.getByRole("toolbar", { name: "Selected issues" })).toBeInTheDocument();
      await held.letGo();
      await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
      await waitFor(() => expect(focusedName()).toBe(`Select ${held.next}`));
      await afterFrameAndTasks();
      expect(focusedName()).toBe(`Select ${held.next}`);
    });
  }

  test("with no landing of the bar's owed, a click on a marked row's mark whose row a live update then takes away hands the focus on by the table's own hand-off", async () => {
    const user = userEvent.setup();
    const rows = Array.from({ length: 6 }, (_, index) => issue(`CORE-${index + 2}`));
    const { client } = table(rows, "?nofilter=1", { inMain: true });
    await screen.findByRole("checkbox", { name: "Select CORE-7" });
    const order = drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "");
    const [before = "", last = "", other = ""] = order.slice(1, 4);
    await user.click(listMark(other));
    await user.click(listMark(last));
    rows.splice(
      rows.findIndex((row) => row.key === last),
      1
    );
    const mark = listMark(last);
    act(() => {
      mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      mark.focus();
      mark.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
      mark.click();
    });
    expect(mark).not.toBeChecked();
    expect(screen.getByRole("toolbar", { name: "Selected issues" })).toBeInTheDocument();
    await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
    await waitFor(() =>
      expect(screen.queryByRole("checkbox", { name: `Select ${last}` })).toBeNull()
    );
    expect(`${focusedRow()} ${focusedName()}`).toBe(`${before} Priority`);
  });
});

test("a write Finish sends again that is stopped ends its issue's name at once, so the bar's going lands on the issue marked last and owes nothing", async () => {
  const user = userEvent.setup();
  const rows = [
    issue("CORE-2", { labels: ["legion"], rank: "b" }),
    issue("CORE-3", { labels: ["legion"], rank: "a" }),
  ];
  let patches = 0;
  answerIssuePatches().mockImplementation(async () => {
    patches += 1;
    if (patches === 1) throw new ApiError(400, { code: "REFUSED_ONCE", error: "refused once" });
    throw new SendStoppedError();
  });
  const { listing } = table(rows, "", { inMain: true });
  const mark = await screen.findByRole("checkbox", { name: "Select CORE-2" });
  await user.click(mark);
  const bar = () => screen.queryByRole("toolbar", { name: "Selected issues" });
  await user.click(within(bar() as HTMLElement).getByRole("button", { name: /^Start next$/ }));
  await screen.findByRole("alert");
  await afterFrameAndTasks();
  const reread = Promise.withResolvers<IssueSummary[]>();
  listing.mockImplementation(() => reread.promise);
  await pressFinish(user);
  await waitFor(() => expect(patches).toBe(2));
  await afterFrameAndTasks();
  const clear = within(bar() as HTMLElement).getByRole("button", { name: "Clear selection" });
  expect(clear.getAttribute("aria-disabled")).toBe("true");
  act(() => clear.focus());
  act(() => {
    mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    mark.click();
  });
  await afterFrameAndTasks();
  expect(bar()).toBeNull();
  expect(focusedName()).toBe("Select CORE-2");
  document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-2");
  await act(async () => reread.resolve([...rows]));
});

test.each(["Finish", "Dismiss"])(
  "the interrupted action's %s hands its focus to the toolbar's View menu, not the search box",
  async (press) => {
    const user = userEvent.setup();
    localStorage.setItem(
      "dispatch.project-table.CORE",
      JSON.stringify({
        action: {
          id: "unfinished",
          kind: "startNext",
          project: "CORE",
          keys: ["CORE-1"],
          writes: {},
        },
      })
    );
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

test.each(["Create anyway", "Cancel new epic"])(
  "the possible duplicate's %s hands its focus to the toolbar's View menu, not the search box",
  async (press) => {
    const user = userEvent.setup();
    const create = spyOn(api, "createIssue").mockImplementation(async (input) => {
      if (!input.force)
        throw new ApiError(409, {
          code: "POSSIBLE_DUPLICATE",
          error: "Possible duplicate of CORE-9",
        });
      return savedIssue("CORE-9");
    });
    const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1"));
    const named = nameTheEpic(user, "Existing epic");
    table([issue("CORE-1")], "", { inMain: true });
    restores.push(() => {
      create.mockRestore();
      send.mockRestore();
    });
    await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
    await user.click(screen.getByRole("button", { name: "New epic from these" }));
    await named;
    const duplicate = await screen.findByRole("alert");
    within(duplicate).getByRole("button", { name: press }).focus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("button", { name: press })).toBeNull();
    await afterFrameAndTasks();
    const view = screen.getByRole("button", { name: /^View/ });
    expect(view).toHaveFocus();
    if (press === "Create anyway") {
      await waitFor(() =>
        expect(
          within(screen.getByRole("region", { name: "Project issues" })).getByRole("status")
            .textContent
        ).toContain("Made the epic")
      );
      expect(view).toHaveFocus();
    }
  }
);

async function twoNotices(user: UserEvent) {
  const create = spyOn(api, "createIssue").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  restores.push(() => create.mockRestore());
  const named = nameTheEpic(user, "Made once");
  const { client } = table([issue("CORE-1")], "", { inMain: true });
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await named;
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  const unanswered = await screen.findByTestId("landed-without-answer");
  return { client, recovery, unanswered };
}

test("a control taken out of a notice that stays hands the focus to the one before it in that notice, never to the next notice's", async () => {
  const user = userEvent.setup();
  const { client, recovery, unanswered } = await twoNotices(user);
  const dismiss = within(recovery).getByRole("button", { name: "Dismiss" });
  act(() => dismiss.focus());
  act(() => {
    dismiss.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Enter" }));
  });
  const answered = holdHandOff();
  restores.push(answered);
  act(() => dismiss.remove());
  await act(async () => {
    client.setQueryData(userStateQuery().queryKey, { "CORE-1": { last_read_seq: 1 } } as never);
  });
  await waitFor(() => expect(focusedName()).toBe("Finish"));
  expect(recovery.contains(document.activeElement)).toBe(true);
  expect(unanswered.contains(document.activeElement)).toBe(false);
  answered();
});

test("a notice that goes while the next one stays walks the focus back from where it stood, to the next notice's Dismiss now at its place", async () => {
  const user = userEvent.setup();
  const { recovery, unanswered } = await twoNotices(user);
  act(() => within(recovery).getByRole("button", { name: "Dismiss" }).focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(recovery.isConnected).toBe(false));
  expect(unanswered.isConnected).toBe(true);
  await waitFor(() => expect(focusedName()).toBe("Dismiss"));
  expect(unanswered.contains(document.activeElement)).toBe(true);
  await afterFrameAndTasks();
  expect(unanswered.contains(document.activeElement)).toBe(true);
});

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
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({
      action: {
        id: "merging",
        kind: "merge",
        project: "CORE",
        keys: [],
        source: "CORE-1",
        target: "CORE-2",
        reasonBody: "Merged into CORE-2 (“Payments”) from the issues table.",
        writes: {},
      },
    })
  );
  table([
    issue("CORE-1", { labels: ["epic"], title: "Source" }),
    issue("CORE-2", { labels: ["epic"], title: "Payments", ...change }),
  ]);
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() => expect(paths).toEqual(["/api/v1/issues/CORE-1"]));
  expect(paths.some((path) => path.endsWith("/messages"))).toBe(false);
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

test("Start next writes the store once for the whole batch", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
  restores.push(() => send.mockRestore());
  const rows = Array.from({ length: 10 }, (_, index) =>
    issue(`CORE-${index + 1}`, { labels: ["legion"], rank: String(index).padStart(3, "0") })
  );
  table(rows);
  await screen.findByRole("row", { name: "CORE-10 Work CORE-10" });
  for (const key of ["CORE-8", "CORE-9", "CORE-10"])
    await user.click(screen.getByRole("checkbox", { name: `Select ${key}` }));
  const written: string[] = [];
  restores.push(
    onLocalStorage("setItem", (write) => (key, value) => {
      written.push(value);
      write(key, value);
    })
  );
  await user.click(
    within(screen.getByRole("toolbar")).getByRole("button", { name: /^Start next$/ })
  );
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain("3 issues now start next")
  );
  expect(send).toHaveBeenCalledTimes(3);
  const records = written.filter((value) => value.includes('"kind":"startNext"'));
  expect(records.length).toBe(2);
});

test("an action record older than a day is gone, and a new action may begin", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
  restores.push(() => send.mockRestore());
  localStorage.setItem(
    "dispatch.project-table.CORE",
    JSON.stringify({
      action: {
        id: "yesterday",
        kind: "startNext",
        project: "CORE",
        keys: ["CORE-1"],
        startedAt: Date.now() - 25 * 60 * 60 * 1000,
        writes: {},
      },
    })
  );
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

test("a collapsed group keeps its heading and reopens", async () => {
  const user = userEvent.setup();
  table(
    [
      issue("CORE-1", { status: "backlog", title: "Alpha" }),
      issue("CORE-2", { status: "todo", title: "Bravo" }),
    ],
    "?group=status"
  );
  await screen.findByRole("row", { name: "CORE-2 Bravo" });
  const todo = screen.getByRole("button", { name: /Todo.*1 issue/ });
  await user.click(todo);
  await waitFor(() => expect(screen.queryByRole("row", { name: "CORE-2 Bravo" })).toBeNull());
  const collapsed = screen.getByRole("button", { name: /Todo.*1 issue/ });
  expect(collapsed.textContent).not.toContain("0 of");
  await user.click(collapsed);
  expect(await screen.findByRole("row", { name: "CORE-2 Bravo" })).toBeDefined();
});

test("the list put back at its own start when the controls change is the page's own move", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1", { open_asks: 2 })], "?needs-you=1&unread=1&unclaimed=1");
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const box = screen.getByTestId("issues-table-scroll");
  box.scrollTop = 400;
  expect(thePageLeftItThere(box)).toBe(false);

  await user.click(screen.getByRole("button", { name: "Clear filters" }));

  await waitFor(() => expect(box.scrollTop).toBe(0));
  expect(thePageLeftItThere(box)).toBe(true);

  box.scrollTop = 250;
  expect(thePageLeftItThere(box)).toBe(false);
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

test("the List's Priority column shows the inherited level and links its source", async () => {
  table(priorityRows);
  const row = await screen.findByRole("row", { name: "ACME-2 Work ACME-2" });
  const picker = within(row).getByRole("button", { name: pickNamed("Priority of ACME-2") });
  const cell = picker.closest("td");
  expect(cell, "List Priority cell for ACME-2").toHaveTextContent("P0 · from ACME-1");
  if (cell === null) throw new Error("List Priority cell missing");
  expect(
    within(cell).getByRole("link", { name: "ACME-1" }),
    "List Priority source"
  ).toHaveAttribute("href", "/issues/ACME-1");
});

test("the List sorts an inherited P0 with its own P0s, above P2", async () => {
  table(priorityRows, "?sort=priority,key");
  await screen.findByRole("row", { name: "ACME-2 Work ACME-2" });
  expect(listedKeys(), "List sorted by Priority").toEqual(["ACME-1", "ACME-2", "ACME-3"]);
});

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
  expect(pages.mock.calls.map(([options]) => options)).toEqual([
    { advances: ["PRI-7"], open: true, limit: 200, offset: 0 },
  ]);
  expect(listing.mock.calls.map(([options]) => options)).toEqual([
    { advances: ["PRI-7"], open: true },
  ]);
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
  await user.click(within(heading).getByRole("button", { name: "Epic actions ▾" }));
  await pick(user, "Merge into another epic", target);
  await picked?.();
  await user.click(screen.getByRole("button", { name: "Merge…" }));
}

async function noticeOnceDone(text: string) {
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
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
      ["PATCH", "CORE-3", { parent: "CORE-2" }],
      ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
      ["PATCH", "CORE-1", { status: "done" }],
    ],
  },
];

test.each(quietActions)(
  "$action over an issue in progress under an open epic asks no reopen question and sends no status change",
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

function interruptedBy(action: object) {
  localStorage.setItem("dispatch.project-table.CORE", JSON.stringify({ action }));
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
  expect(sent).toEqual([["PATCH", "CORE-3", { parent: "CORE-2" }]]);
  expect(refusedWrites(client)).toEqual(["Update CORE-3 from the issues table"]);
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent.slice(before)).toEqual([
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
    await mergeInto(user, merge.source, "Target");
    const source = screen
      .getByRole("link", { name: new RegExp(`^${merge.source} · `) })
      .closest("tr");
    if (!source) throw new Error("The source epic has no heading row");
    const trigger = within(source).getByRole("button", { name: "Epic actions ▾" });
    const toggles = screen.getAllByRole("button", { name: /^(Collapse|Expand) / });
    expect(toggles.at(-1)?.closest("tr") === source).toBe(merge.drawnLast);
    const landed: EventTarget[] = [];
    const note = ({ target }: FocusEvent) => {
      if (target !== null) landed.push(target);
    };
    document.addEventListener("focusin", note);
    restores.push(() => document.removeEventListener("focusin", note));
    const question = await screen.findByRole("dialog", { name: "Merge this epic?" });
    await user.click(within(question).getByRole("button", { name: "Merge" }));
    await noticeOnceDone("Merged “Source” into “Target”.");
    await waitFor(() => expect(trigger.isConnected).toBe(false));
    expect(landed.includes(trigger)).toBe(true);
    const target = screen
      .getByRole("link", { name: new RegExp(`^${merge.target} · `) })
      .closest("tr");
    await waitFor(() => expect(focusedName()).toBe("Epic actions ▾"));
    expect(target?.contains(document.activeElement)).toBe(true);
    await afterFrameAndTasks();
    expect(target?.contains(document.activeElement)).toBe(true);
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
  await mergeInto(user, sourceKey, "Target");
  const lineOf = (key: string) =>
    screen.getByRole("link", { name: new RegExp(`^${key} · `) }).closest("tr");
  const source = lineOf(sourceKey);
  if (!source) throw new Error("The source epic has no heading row");
  const trigger = within(source).getByRole("button", { name: "Epic actions ▾" });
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
  await waitFor(() => expect(focusedName()).toBe("Epic actions ▾"));
  expect(target?.contains(document.activeElement)).toBe(true);
  await afterFrameAndTasks();
  expect(target?.contains(document.activeElement)).toBe(true);
  const handedOn = landed.slice(landed.indexOf(trigger) + 1);
  expect(handedOn.filter((element) => element.closest("thead") !== null)).toEqual([]);
});

test("merging the last epic group before No epic focuses the No epic heading's toggle", async () => {
  const user = userEvent.setup();
  const { landed, letClose, lineOf, trigger } = await mergeDrawnBeforeClose(user, {
    drawnLast: true,
    extraRows: [issue("CORE-4")],
  });
  const name = "Collapse No epic, 1 issue";
  const toggle = screen.getByRole("button", { name });
  const heading = toggle.closest("tr");
  if (heading === null) throw new Error("No epic has no heading row");
  const source = lineOf("CORE-2");
  if (!source) throw new Error("The source epic has no heading row");
  expect(source.nextElementSibling?.nextElementSibling).toBe(heading);
  expect(heading.nextElementSibling).toHaveAttribute("data-issue-row", "CORE-4");
  const rect = spyOn(toggle, "getBoundingClientRect").mockReturnValue(new DOMRect(16, 48, 160, 32));
  restores.push(() => rect.mockRestore());

  await letClose();
  expect(heading.getAttribute("data-index")).toBe(source.getAttribute("data-index"));
  await waitFor(() => expect(focusedName()).toBe(name));
  await afterFrameAndTasks();
  expect(toggle).toHaveFocus();
  const handedOn = landed.slice(landed.indexOf(trigger) + 1);
  expect(handedOn.filter((element) => element.closest("thead") !== null)).toEqual([]);
});

test("an epic group's Merge, its group drawn last, whose draw of the moves takes its Epic actions out of sight with no scroll, hands the focus to the Epic actions of the target's heading line before it, in sight, never to the body", async () => {
  const user = userEvent.setup();
  restores.push(withCss('[data-testid="issues-table-scroll"]{overflow-x:auto;overflow-y:auto}'));
  const { letClose, lineOf, trigger } = await mergeDrawnBeforeClose(user, { drawnLast: true });
  const box = tableBox();
  const target = lineOf("CORE-1");
  if (box === null || target === null) throw new Error("The List drew no box, or no target line");
  const scrolled = { box: box.scrollTop, window: window.scrollY };
  const targetActions = within(target).getByRole("button", { name: "Epic actions ▾" });
  for (const [element, drawn] of [
    [box, new DOMRect(0, -8, 390, 400)],
    [targetActions, new DOMRect(280, 200, 100, 44)],
    [trigger, new DOMRect(280, 500, 100, 44)],
  ] as const) {
    const rect = spyOn(element, "getBoundingClientRect").mockReturnValue(drawn);
    restores.push(() => rect.mockRestore());
  }
  await afterFrameAndTasks();
  const moves = watchMoves();
  restores.push(moves.restore);
  await letClose();
  await waitFor(() => expect(focusedName()).toBe("Epic actions ▾"));
  expect(lineOf("CORE-1")?.contains(document.activeElement)).toBe(true);
  await afterFrameAndTasks();
  expect(lineOf("CORE-1")?.contains(document.activeElement)).toBe(true);
  expect(moves.scrolled).toEqual([]);
  expect({ box: box.scrollTop, window: window.scrollY }).toEqual(scrolled);
});

test("an epic group's Merge whose heading line goes with no heading line in sight to take the focus hands it from the source's Epic actions to the List's own stop, its named table, with no scroll, never to the column head or the body", async () => {
  const user = userEvent.setup();
  const { landed, letClose, trigger } = await mergeDrawnBeforeClose(user);
  const stop = screen.getByRole("table", { name: "Project issues table" });
  const box = tableBox();
  if (box === null) throw new Error("The List drew no scroll box");
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.closest(`tbody [${HAND_OFF_CONTAINER_ATTRIBUTE}]`) === null
      ? real.call(this)
      : new DOMRect(0, window.innerHeight + 1000, 200, 48);
  });
  restores.push(() => rect.mockRestore());
  const moves = watchMoves();
  restores.push(moves.restore);
  const scrollTop = box.scrollTop;
  await letClose();
  await waitFor(() => expect(document.activeElement).toBe(stop));
  expect(moves.focused.filter(({ target }) => target === stop)).toEqual([
    { options: { preventScroll: true }, target: stop },
  ]);
  expect(moves.scrolled).toEqual([]);
  expect(box.scrollTop).toBe(scrollTop);
  await afterFrameAndTasks();
  expect(document.activeElement).toBe(stop);
  const handedOn = landed.slice(landed.indexOf(trigger) + 1);
  expect(handedOn.filter((element) => element.closest("thead") !== null)).toEqual([]);
});

const sourceDoneDryRun = { dry_run: true, status: "done" };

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
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["status-change", "CORE-1", sourceDoneDryRun],
  ]);
  expect(screen.getByRole("region", { name: "Interrupted table action" })).toBeDefined();

  let before = sent.length;
  await pressFinish(user);
  await waitFor(() =>
    expect(sent.slice(before)).toEqual([["status-change", "CORE-1", sourceDoneDryRun]])
  );
  await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(said));
  expect(await screen.findByRole("region", { name: "Interrupted table action" })).toBeDefined();
  expect(sent.slice(before)).toEqual([["status-change", "CORE-1", sourceDoneDryRun]]);

  rewrite(rows, "CORE-1", { progress: { tasks: null, children: { done: 0, total: 0 } } });
  before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([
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
  (screen.getByRole("checkbox", { name }) as HTMLInputElement).checked;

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

test("a project's table keeps the registry's opening set, sizes and minimums", () => {
  const built = issueTableLayout([]);
  expect(built.ids).toEqual(ISSUE_TABLE_COLUMNS.ids);
  expect(built.hiddenByDefault).toEqual(ISSUE_TABLE_COLUMNS.hiddenByDefault);
  expect(built.sizes).toEqual(ISSUE_TABLE_COLUMNS.sizes);
  expect(built.minimums).toEqual(ISSUE_TABLE_COLUMNS.minimums);
  expect(built.fills).toBeUndefined();
  const { result, unmount } = renderHook(() => useTableLayout("fills-none", built));
  expect(result.current.boxWidth).toBe(1000);
  expect(result.current.responsive.sizing.title).toBe(380 - (672 - 600));
  unmount();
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

test("a filling layout that fits a 606 px box lays it out as a desktop's", async () => {
  expect(await narrowHeaders(606)).toEqual({
    cells: ["- 44px", "Key 96px", "Title 242px", "Project 72px", "Status 150px"],
    stacked: false,
  });
});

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

test("the bar's Start next over ten issues at 7 s a step lands on the mark of the row marked last", async () => {
  expect(await startNextInSteps(10, 7_000)).toBe("Select CORE-14");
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

test("the bar's Start next whose one write takes 70 s ends its press 60 s after that write began", async () => {
  expect(await startNextOfOneSlowWrite()).toEqual({
    after: false,
    before: true,
    landed: "the body",
  });
});

test("another write of the page's while the bar's Start next is out does not count the press's bound again", async () => {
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
    after: false,
    before: true,
    landed: "the body",
  });
});

test("a row's mark clicked as another row's Start next is answered is not kept live by that action's list read", async () => {
  const answer = Promise.withResolvers<Issue>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  restores.push(() => send.mockRestore());
  const { listing } = table(
    ["CORE-1", "CORE-2", "CORE-3", "CORE-4"].map((key, index) =>
      issue(key, { labels: ["legion"], rank: String(index).padStart(3, "0") })
    ),
    "",
    { inMain: true }
  );
  const row = await screen.findByRole("row", { name: "CORE-3 Work CORE-3" });
  const startNext = within(row).getByRole("button", { name: "Start next" });
  const mark = screen.getByRole("checkbox", { name: "Select CORE-1" });
  jest.useFakeTimers();
  try {
    act(() => startNext.focus());
    await userOnFakeClock().keyboard("{Enter}");
    await tick(0);
    expect(send).toHaveBeenCalledTimes(1);
    listing.mockImplementation(() => new Promise<never>(() => undefined));
    await act(async () => {
      mark.click();
      answer.resolve(savedIssue("CORE-3"));
    });
    const clicked = causedByReader(mark);
    await tick(0);
    await tick(0);
    const after = { armed: pressArmed(), markLossIsTheReaders: causedByReader(mark) };
    await tick(REQUEST_DEADLINE_MS);
    expect({ after, clicked }).toEqual({
      after: { armed: false, markLossIsTheReaders: false },
      clicked: true,
    });
  } finally {
    realClock();
  }
});

test("a Finish whose writes sent again outlast the bound together, each sent within it, keeps its press live", async () => {
  const user = userEvent.setup();
  let refuse = true;
  const send = spyOn(api, "send").mockImplementation(async () => {
    if (refuse) throw new ApiError(403, { error: "refused", code: "FORBIDDEN" });
    const answered = Promise.withResolvers<void>();
    setTimeout(answered.resolve, 25_000);
    await answered.promise;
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
    "?group=epic",
    { inMain: true }
  );
  const heading = (await screen.findByRole("link", { name: "CORE-98 · Merge source" })).closest(
    "tr"
  );
  if (!heading) throw new Error("The source epic has no heading row");
  await user.click(within(heading).getByRole("button", { name: "Epic actions ▾" }));
  await user.click(screen.getByRole("button", { name: pickNamed("Merge into another epic") }));
  await user.click(screen.getByRole("option", { name: "Merge target" }));
  await user.click(screen.getByRole("button", { name: "Merge…" }));
  await user.click(
    within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole("button", {
      name: /^Merge$/,
    })
  );
  await screen.findByRole("alert");
  const refused = writesOf(client)
    .rows()
    .filter((write) => write.status === "refused").length;
  refuse = false;
  const interrupted = await screen.findByRole("region", { name: "Interrupted table action" });
  act(() => within(interrupted).getByRole("button", { name: "Finish" }).focus());
  const sentBefore = send.mock.calls.length;
  jest.useFakeTimers();
  try {
    await userOnFakeClock().keyboard("{Enter}");
    await tick(70_000);
    expect({
      armed: pressArmed(),
      refused,
      sentAgain: send.mock.calls.length - sentBefore,
    }).toEqual({
      armed: true,
      refused: 20,
      sentAgain: 20,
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
