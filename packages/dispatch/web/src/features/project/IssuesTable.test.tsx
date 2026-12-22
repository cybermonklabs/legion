import { afterEach, beforeAll, describe, expect, jest, spyOn } from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ComponentProps, ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { controlBar, withCss } from "../../__tests__/chips-line";
import { holdNotifications } from "../../__tests__/commits";
import { drawnSize } from "../../__tests__/control-size";
import { realClock, tick } from "../../__tests__/fake-clock";
import { FootFloat } from "../../__tests__/foot-float";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { drawOver, type FocusMove, layRowsOut, watchMoves } from "../../__tests__/laid-out-rows";
import { optionNames, pick, pickNamed } from "../../__tests__/list-picks";
import { statesOf } from "../../__tests__/registry-states";
import { endWindowScroll, installResizeObserver } from "../../__tests__/scroll-box";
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
import { issuePageOf } from "./issue-page-fixture";
import { tableStorageKey } from "./issues-table-action-storage";
import { issueTableLayout } from "./issues-table-columns";
import type { IssueListing } from "./issues-table-data";
import { ISSUE_ROW_ATTRIBUTE, ISSUE_TABLE_COLUMNS } from "./issues-table-model";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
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
/** An issue as a Dispatch process of the release before the one that added `created_by` and
 *  `created_at` answers it: neither member is there, nor the due date that came after them. While
 *  a release rolls out, a page of this build reads such a row (the response members rule in
 *  `docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"). */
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
  // Last in, first out: a stub laid over another comes off first, so a row that draws the List
  // twice leaves the `clientHeight` it found.
  for (const restore of restores.splice(0).reverse()) restore();
  localStorage.clear();
});
/** Draws the List over `issues`. `full` answers the listing that holds the closed issues, and
 *  `open` the one that holds the open ones alone, in place of `issues` itself; `agents` answers
 *  the agent registry, an empty one unless the case holds or fills it; `inMain` draws the List in
 *  the shell's main content, after a link that stands for the shell's navigation, as the app
 *  draws it; `client` is the query client the List reads through, a plain one unless the case
 *  needs the app's own; `props` is what a caller other than the project page passes: a listing
 *  of its own, the priorities' titles and the prefix its view is written under. */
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
    /** What every whole read of a priority's work (`advances`) answers, as a table read in pages
     *  reads it beside its first page: a promise the row settles when it lets the read through. */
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
  // The listing route as the server answers it: `open` leaves the closed rows out, and
  // `advances` keeps the issues that carry that relation, whichever project they are in. It
  // answers in the one turn the route's own stand-in always took, which the rows on the fake clock
  // count on: a read whole hands it back as it is.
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
  // A priority's work draws its first page while its whole read is out (`readsInPages`),
  // answered from the same rows, cut where the request names.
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
  // The unit DOM has no layout engine. Supply only the browser's viewport measurements,
  // leaving filtering, rendering, focus and navigation to the actual table.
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

/** Fills in the in-page dialog an epic is named or renamed through, once it opens. */
async function nameTheEpic(user: UserEvent, name: string) {
  const dialog = await screen.findByRole("dialog", { name: /epic/i });
  const field = within(dialog).getByRole("textbox", { name: "Name" });
  await user.clear(field);
  await user.type(field, name);
  await user.click(within(dialog).getByRole("button", { name: /^(Create|Rename) epic$/ }));
}

/** Picks a grouping in the row's display menu, which is where **Group by** lives: the menu is
 *  opened if it is shut, and a choice leaves it open for the next one. */
async function groupRowsBy(user: UserEvent, option: string) {
  const menu = screen.getByRole("button", { name: "View" });
  if (menu.getAttribute("aria-expanded") === "false") await user.click(menu);
  await user.click(screen.getByRole("radio", { name: option }));
}

/** The List's control bar itself: a chip is drawn there and, while the Filter panel is open,
 *  again at the panel's top, which is portalled outside the bar. */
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

// The Layout rule (`web/src/AGENTS.md`), point 2: a label with no break in it shortens inside its
// own pill, with the whole label as its title, rather than running past the Labels cell.
test("a long label shortens to an ellipsis inside its pill, with the whole label as its title", async () => {
  const long = "dispatchlayoutruleaverylonglabelnobreak1";
  table([issue("CORE-1", { labels: [long] })]);
  const row = await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const words = within(row).getByText(long);
  expect(words).toHaveAttribute("title", long);
  expect(words.className).toContain("truncate");
});

// The Layout rule (`web/src/AGENTS.md`), point 3: a row's labels are a list as long as the
// issue's data, so the cell shows ten and one "+N" that shows the rest in place. A row the search
// hides and shows again is drawn from nothing, and the labels the reader opened are still open.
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
  // A query longer than the box ends in an ellipsis, so the whole query is the title's first
  // line, and the box's cap its second.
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
  // On the backlog: the rule needs no epic in work, so the create is the action's first write.
  table([issue("CORE-1", { status: "backlog" })]);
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
  // Held rather than disabled: the name dialog hands the focus back to it.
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
  // On the backlog: the rule needs no epic in work, so the create is the action's first write.
  table([issue("CORE-1", { status: "backlog" })]);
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
  // On the backlog: the rule needs no epic in work, so the create is the action's first write.
  const rows = [issue("CORE-1", { status: "backlog" })];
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

// Every panel the table hangs off a control - a header's filter, Columns, Epic actions - and
// the shared MultiSelect dismiss by one set of rules: a press outside, or Escape, which puts
// focus back on the control that opened it.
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

// A refused change is said in Dispatch's own words. `String` of the refusal would lead them with
// its class's name (`ApiError: `), which means nothing to the reader.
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
  // The flags are behind the row's one filter trigger now, so the reader opens it to read them.
  // It says no count once nothing is on.
  await user.click(screen.getByRole("button", { name: "Filter" }));
  for (const name of ["Needs you", "Unread", "Unclaimed"]) {
    await waitFor(() =>
      expect(screen.getByRole("button", { name }).getAttribute("aria-pressed")).toBe("false")
    );
  }
});

// A search alone needs Clear filters even though the trigger does not count the search.
// The default open-status filter does not need it.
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

// Each control takes its size from the page, comfortable or compact, as a value the page passes.
// The project List is compact, as its row's controls and its bar's steps are, so the chips of its
// Filter panel and its bar's Move to epic draw the compact size's room (`controlPadding.compact`),
// rather than the comfortable size or room of their own.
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

test("the Done facet does not claim an unloaded count is zero", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1"), issue("CORE-2", { status: "done" })]);
  await user.click(await screen.findByRole("button", { name: /^Filter Status/ }));
  expect(screen.getByRole("option", { name: "Done, not loaded" })).toBeDefined();
});

test("loading closed issues retains the open rows and controls, including after a refusal", async () => {
  const user = userEvent.setup();
  const { listing } = table([issue("CORE-1")]);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  const closed = Promise.withResolvers<IssueSummary[]>();
  listing.mockReturnValueOnce(closed.promise);
  // Asking the Status filter for Done is what loads the closed issues; Clear filters goes back
  // to the open view, which needs no second listing.
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  await user.click(screen.getByRole("option", { name: /^Done/ }));
  expect(screen.getByRole("table", { name: "Project issues table" })).toBeDefined();
  expect(screen.getByRole("searchbox", { name: "Search issues" })).toBeDefined();
  closed.reject(new Error("closed listing refused"));
  await screen.findByRole("alert");
  expect(screen.getByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  expect(screen.getByRole("button", { name: "Retry loading closed issues" })).toBeDefined();
});

// The rows' cells are drawn by the column definitions, and a new definition is a new component
// to React: whether the closed issues are loaded is the table's, not a column's, so their arrival
// keeps every cell already drawn, and with it whatever a reader left focused there.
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
  // The selection clears once the list read after the write has settled, and the bar goes then.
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

/** The rows below give the issue a server sent without the two members the lower key, so neither
 *  the key order nor the order they are listed in can stand in for the ordering under test. */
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
  // Created sorts without throwing on the absent time, and keeps that row after the one that
  // carries a time, although its key sorts first.
  expect(
    screen
      .getAllByRole("row")
      .filter((candidate) => candidate.hasAttribute("data-issue-row"))
      .map((candidate) => candidate.getAttribute("data-issue-row"))
  ).toEqual(["CORE-2", "CORE-1"]);
});

test("a row with no created_at stays last when Created is sorted the other way", async () => {
  // A sorting function alone cannot do this: the table orders an absent accessor value before it
  // calls one and then reverses that for a descending sort, so the column says `sortUndefined:
  // "last"`. Two rows without a time keep their own order beside the one that has one.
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
  // The column's filter asks `createdAt` and files a row without a time under Older
  // (`issues-table-model.ts`), the bucket an issue old enough to come from a server of the
  // release before `created_at` would reach anyway, so a reader who picks that age still sees
  // the row. The row that carries a time is today's, so the filter is doing the choosing.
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
  // The childless target epic keeps a heading of its own, so the merge starts from the source's.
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

/** What the table says of a step to `key` the reader stopped in Pending changes: Dispatch may
 *  have saved it, and its Retry there asks again under its key. */
const stoppedStep = (key: string) =>
  stoppedWriteNote(`the change to ${key}`, "saved", {
    method: "PATCH",
    stopped: new SendStoppedError(),
  });

// A step the reader stopped may have moved its issue up: the table does not list it among those
// that did not, and says of it what a stopped write is, rather than the stopped write's own
// words, which are a composer's, of a message.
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

// A move of a merge the reader stopped may have been made: the table says so of it, and that the
// source stays open, rather than the stopped write's own words.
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

// A batch whose stopped changes promise different Retries: one key Dispatch still holds, so its
// Retry asks again under it, and one that ran out, so its Retry is a new write. Each is said with
// its own promise, never both with the first one's.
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

// An epic's create the reader stopped may have made the epic: the table says so, and that its
// Retry in Pending changes asks again under its key, rather than the stopped write's own words.
test("a stopped epic creation says the epic may have been made, not a message's words", async () => {
  const user = userEvent.setup();
  const create = spyOn(api, "createIssue").mockRejectedValue(new SendStoppedError());
  const named = nameTheEpic(user, "Committed once");
  restores.push(() => create.mockRestore());
  // On the backlog: the rule needs no epic in work, so the create is the action's first write.
  table([issue("CORE-1", { status: "backlog" })]);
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
  // The same key on the same row takes the selection back off, as the row's own checkbox does.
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
  // Listed again, the row comes back unselected rather than carrying a hidden mark.
  await user.clear(screen.getByRole("searchbox", { name: "Search issues" }));
  const second = await screen.findByRole<HTMLInputElement>("checkbox", { name: "Select CORE-2" });
  expect(second.checked).toBe(false);
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
});

// Deep in a long List, a press of the reader's takes the two issues they marked off the list,
// so the selection empties and the bar goes while it holds the focus. The row after the issue
// marked last moves up into its place, where the reader can see it, and its checkbox takes the
// focus with no scroll. The first row, nine rows above the window, would scroll the box back to
// its top through `focusRow`. The press is the bar's Take out of epic, by Enter, whose writes
// land and whose read of the list after them no longer lists the two issues. The press arms the
// bar's own hand-off (`armOnPress`), which the action's run holds until its read has settled
// (`perform`), so the bar reads its going as the reader's (`causedByReader`). The same read with
// no press of the reader's is a loss they did not cause, and the focus stays on the page.
test("the List's bar gone with the focus after the issue marked last left the list hands the focus to the row now at its place, with no scroll", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(
    async (request) => savedIssue(request.path.split("/").at(-1) ?? "") as never
  );
  restores.push(() => send.mockRestore());
  const issues = Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`));
  table(issues);
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  // The rows in the order the table draws them, and the three this case reads.
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  const [marked, last, next] = order.slice(11, 14);
  // Each row's checkbox is drawn where its row stands now, 100 px a row, with the tenth row at
  // the window's top: happy-dom lays nothing out, and the hand-off reads what the reader sees.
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
  // The listing answers from `issues`, so the read after the writes no longer lists the two.
  issues.splice(0, issues.length, ...issues.filter(({ key }) => key !== marked && key !== last));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  const landing = screen.getByRole("checkbox", { name: `Select ${next}` });
  await waitFor(() => expect(landing).toHaveFocus());
  expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
  expect(moves.scrolled).toEqual([]);
});

// A select-all from the table's head marks no issue of the reader's own. Deep in a long List,
// Clear selection empties the selection, and the bar goes while it holds the focus. The table's
// sticky head is drawn over the top of the window's first row. The focus goes, with no scroll,
// to the checkbox of the first row the reader can see below the head. The first row, nine rows
// above the window, would scroll the box back to its top through `focusRow`.
test("the List's bar gone with the focus while no issue is marked hands the focus to the first row in sight below the table's head, with no scroll", async () => {
  const user = userEvent.setup();
  // Drawn in the shell's main content, as the app draws it: Clear selection is a press of the
  // reader's, so the bar hands its focus on.
  table(
    Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`)),
    "",
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  // The rows in the order the table draws them.
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  // Each row's checkbox is drawn where its row stands now, 100 px a row, with the tenth row at
  // the window's top: happy-dom lays nothing out, and the hand-off reads what the reader sees.
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: "Select every row on this page" }));
  expect(readSelectedIssues()).toHaveLength(20);
  // The table's head, 60 px tall, over the top of the tenth row, which stands from 0 to 100 px.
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
  // A frame and two tasks on, the focus is still where the bar put it.
  await afterFrameAndTasks();
  expect(landing).toHaveFocus();
});

// A mark belongs to the selection it was made in. The reader marks the third row and presses
// Clear selection, and the focus lands on that row's checkbox. Deep in the List later, a
// select-all from the table's head starts a selection that marks no issue of the reader's own,
// and Clear selection hands the focus on as with no issue marked: to the checkbox of the first
// row in sight below the table's sticky head, with no scroll. The row the earlier selection
// marked, seven rows above the window, would take the focus and scroll the table's box up to it.
test("after a selection that marked a row has ended, a select-all from the table's head marks no issue, so Clear selection lands on the first row in sight, with no scroll", async () => {
  const user = userEvent.setup();
  // Drawn in the shell's main content, as the app draws it: Clear selection is a press of the
  // reader's, so the bar hands its focus on.
  table(
    Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`)),
    "",
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  // The rows in the order the table draws them.
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  // The first selection, in happy-dom's own boxes, where every row reads as in sight.
  const earlier = screen.getByRole("checkbox", { name: `Select ${order[2]}` });
  await user.click(earlier);
  act(() => screen.getByRole("button", { name: "Clear selection" }).focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(earlier).toHaveFocus());
  // Deep in the List: the table's box clips what overflows it, as its `overflow-auto` makes it do
  // in a browser, and its scroll is only noted. happy-dom lays nothing out and does not expand
  // the `overflow` shorthand, so the case gives the box its place and the two values the browser
  // computes, before the rows' boxes below, whose stub of every element's box this one must not
  // take the place of. Each row's checkbox is drawn where its row stands now, 100 px a row, with
  // the tenth row at the window's top.
  const box = tableBox();
  if (box === null) throw new Error("The List drew no scroll box");
  const boxRect = spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 1000, 600));
  restores.push(() => boxRect.mockRestore());
  box.style.overflowX = "auto";
  box.style.overflowY = "auto";
  // Its scroll is only noted: down, a write of its `scrollTop`, and across, a write of its
  // `scrollLeft` (readers-place.ts's moveTheBox).
  const { moved } = scrollBoxBy(box, () => undefined);
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: "Select every row on this page" }));
  expect(readSelectedIssues()).toHaveLength(20);
  // The table's head, 60 px tall, over the top of the tenth row, which stands from 0 to 100 px.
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

/** What holds the focus, as a string a failed assertion prints whole: the body, or the control's
 *  label, else its text. */
function focusedName(): string {
  const focused = document.activeElement;
  if (focused === null || focused === document.body) return "the body";
  return focused.getAttribute("aria-label") ?? focused.textContent?.trim() ?? focused.tagName;
}

// The List under its Epic filter shows one epic's issues. Deep in it, the reader marks two
// adjacent rows, the lower first, and presses the bar's Take out of epic with Enter. The writes
// land, and the list read after them no longer shows the two rows. The bar goes only once that
// read has settled, so its hand-off reads the view the action left: the row after the two has
// moved up into their place, where the reader can see it, and its checkbox takes the focus with
// no scroll. A bar that went as the writes landed found the row marked last still listed and
// focused its checkbox, and the read then took that row out of the view with the focus.
test("under the Epic filter, Take out of epic hands the focus to the row now at the marked rows' place, with no scroll and never the body", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockImplementation(
    async (request) => savedIssue(request.path.split("/").at(-1) ?? "") as never
  );
  restores.push(() => send.mockRestore());
  const children = Array.from({ length: 20 }, (_, index) =>
    issue(`CORE-${index + 2}`, { parent: "CORE-1" })
  );
  // Drawn in the shell's main content, as the app draws it: the bar hands its focus on only while
  // the reader's press is still the cause of its going.
  const { listing } = table(
    [issue("CORE-1", { labels: ["epic"], title: "Table epic" }), ...children],
    `?f.epic=${encodeURIComponent("CORE-1 · Table epic")}`,
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-21" });
  // The rows in the order the table draws them, and the three this case reads: the two it marks
  // and takes out of the epic, the upper one marked last, and the row after them.
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  const [last, marked, next] = order.slice(11, 14);
  expect([last, marked, next].includes("CORE-1")).toBe(false);
  // Each row's checkbox is drawn where its row stands now, 100 px a row, with the tenth row at
  // the window's top: happy-dom lays nothing out, and the hand-off reads what the reader sees.
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
  // The read after the writes, held until the case answers it without the two issues in the epic.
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
  // A frame and two tasks on, the focus is still where the bar put it.
  await afterFrameAndTasks();
  expect(focusedName()).toBe(`Select ${next}`);
});

/** How tall `layTableOut` draws each of the List's rows. */
const TABLE_ROW_PX = 100;

/** The box the List's rows scroll in, as drawn now. */
const tableBox = () => document.querySelector<HTMLElement>('[data-testid="issues-table-scroll"]');

/** The List's rows, in the order the table draws them. */
const drawnRows = () => [...(tableBox()?.querySelectorAll("[data-issue-row]") ?? [])];

/** Scrolls `box`, the List's own, as a browser does where the List's landing scrolls it - down by
 *  a write of its `scrollTop` and across by a write of its `scrollLeft`, which readers-place.ts's
 *  `moveTheBox` makes - handing each move down to `move`, by how far it moves the box, and noting
 *  each move of either kind in `moved`. `place` stands the box where the case puts it, as the
 *  reader's own scroll would, moving and noting nothing. happy-dom scrolls nothing it lays out,
 *  so `move` moves what the case lays out by hand. */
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

/** Where the row of `key` stands from the window's top, as `layTableOut` draws it; undefined
 *  where the table draws no such row. */
const rowTop = (key: string) =>
  document.querySelector(`[data-issue-row="${key}"]`)?.getBoundingClientRect().top;

/** Lays the List's rows down the box they scroll in, `TABLE_ROW_PX` a row in the order the table
 *  draws them, from the box's top less its `scrollTop`, as a reader deep in the List sees them.
 *  The box fills a 600 px window from the page's top. A row, and everything in it, is drawn in the
 *  row's box, and the box's content where its rows run. A point of the window names the row drawn
 *  there (`document.elementFromPoint`). happy-dom lays nothing out and scrolls nothing, and the
 *  List's anchor (`ViewportAnchor`) reads each of these to keep the row in hand where the reader
 *  sees it. Answers the function that gives happy-dom its own answers back. */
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

/** An epic and the twenty issues under it, each listed out of the epic once its write lands,
 *  and `send`, which answers each write. The listing answers from the array the case is given. */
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

/** The box the List's rows scroll in, scrolled five rows down: the rows at 6, 7 and 8 in the
 *  order the table draws them stand at 100, 200 and 300 px, the last at the box's centre. Answers
 *  the box and that order. */
function scrollFiveRowsDown(): { box: HTMLElement; order: string[] } {
  restores.push(layTableOut());
  const box = tableBox();
  if (box === null) throw new Error("The List drew no scroll box");
  box.scrollTop = 5 * TABLE_ROW_PX;
  return { box, order: drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "") };
}

// Deep in the List under its Epic filter, the reader marks two adjacent rows above the row at the
// box's centre and presses the bar's Take out of epic. The list read after the writes no longer
// shows the two rows. The reader asked for them to go, so the rows below them move up into their
// place and the box does not scroll to hold the centre row where it stood: the box's `scrollTop`
// is as it was, and the row after the two stands where the first of them stood.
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

// An action's rows are the reader's to take away only while the action's list read is out. Take
// out of epic with no Epic filter leaves the two issues listed, and the bar's hand-off puts the
// focus on the checkbox of the one marked last. Later a live update takes the other one, above
// it, off the list. Nobody pressed for that, so the box scrolls up by that row's height and the
// focused row stays where the reader sees it.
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
  // The live update: the listing no longer holds `taken`.
  rows.splice(
    rows.findIndex((row) => row.key === taken),
    1
  );
  await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  await waitFor(() => expect(rowTop(taken)).toBeUndefined());
  expect(box.scrollTop).toBe(4 * TABLE_ROW_PX);
  expect(rowTop(kept)).toBe(seen);
});

// The List's own case of the selection bar's row under a list's sticky head
// (`SelectionBar.test.tsx`). The reader marks a row by its checkbox. Then the table's box scrolls
// until that row stands at the box's top, where the table's sticky head covers the top 60 px of
// the checkbox. Clear selection empties the selection, and the bar goes while it holds the focus.
// The issue marked last is still listed, so its checkbox takes the focus (`useLastMarkedPlace`)
// with no scroll of the engine's own. The engine does not see the head, so its own scroll to the
// nearest edge would move nothing. The table's box scrolls up by the least distance that brings
// the checkbox below both the head and the box's own 64 px `scroll-padding-top` (`DataTable`), as
// the browser's own focus scroll in that box would: 64 px, and the checkbox stands whole, 4 px
// below the head.
test("Clear selection hands the focus to the checkbox of the issue marked last under the List's sticky head, and the table's box scrolls it out from under the head by the least distance", async () => {
  const user = userEvent.setup();
  // Drawn in the shell's main content, as the app draws it: Clear selection is a press of the
  // reader's, so the bar hands its focus on.
  table(
    Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 1}`)),
    "",
    { inMain: true }
  );
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  // The reader marks the sixth row the table draws.
  const marked = drawnRows()[5]?.getAttribute("data-issue-row") ?? "";
  const mark = screen.getByRole("checkbox", { name: `Select ${marked}` });
  await user.click(mark);
  const box = tableBox();
  if (box === null) throw new Error("The List drew no scroll box");
  const boxRect = spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 1000, 600));
  restores.push(() => boxRect.mockRestore());
  // The checkbox is at the top of the scrolled box, behind the sticky header.
  let markTop = 0;
  const markRect = spyOn(mark, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(12, markTop, 14, 14)
  );
  restores.push(() => markRect.mockRestore());
  // The box clips what overflows it, as its `overflow-auto` makes it do in a browser. happy-dom
  // applies no utility class and does not expand the `overflow` shorthand, so the case sets the
  // two values the browser computes.
  box.style.overflowX = "auto";
  box.style.overflowY = "auto";
  // The head's cells stick to the box's top, and the first of them is the Select column's. It is
  // 60 px tall and stays at the box's top however far the box scrolls. happy-dom lays out no
  // sticky element, so the case gives the cell its box.
  const selectAll = screen.getByRole("checkbox", { name: "Select every row on this page" });
  const cell = selectAll.closest("th");
  if (cell === null) throw new Error("The List drew no header cell for its Select column");
  const cellBox = spyOn(cell, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 44, 60));
  restores.push(() => cellBox.mockRestore());
  // Model only the checkbox's movement. Other rows need no layout in this case.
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
  // The rows moved down 64 px, and the head stayed: the checkbox's top meets the edge of the box's
  // own scroll padding, 64 px below the box's top and 4 px below the head's bottom.
  expect(mark.getBoundingClientRect().top).toBe(box.getBoundingClientRect().top + 64);
  expect(moves.scrolled).toEqual([]);
});

// The List's box is at least its head and its first three drawn rows tall (`table-layout.ts`'s
// `measure`), so rows whose height the action's settle changes change the box. At 390x664 the box
// went from 434 to 414 px a frame after the bar's going, and a landing shown whole in the old box
// stood below the new one. So the List makes its box current right before each landing of the bar's
// hand-off, through `MarkedList`'s `fit`, which the List gives `model.layout.fitHeight`
// (`IssuesTable.tsx`). Here the pager stands far below the window, so the box is its floor: 492 px
// while the action's rows are 150 px tall, 432 once they are 130. The row now at the marked rows'
// place has its checkbox at 480 to 500 then: partly in the old box, and out of the new one.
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
  // Each row is 150 px tall until the action settles and 130 once it has: what the case sets
  // `settled` for. The head is 40 px tall, and the pager stands 1,000 px under the box.
  let settled = false;
  const rowPx = () => (settled ? 130 : 150);
  // The box is as tall as the height the page gives it, in its rect and in its scrollport, which
  // `table()` gives 600 px for every box.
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
  // Where the landing scrolls the box, it writes the box's `scrollTop` (readers-place.ts's
  // moveTheBox), which happy-dom keeps and the rows' boxes above read.
  const order = drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "");
  // The two marked, the upper one last.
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
  // The box as the page lays it out while the action is out: its floor, 40 + 3 x 150 + 2.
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
  // The box the page lays out once the action has settled, as its own resize read finds it.
  act(() => window.dispatchEvent(new Event("resize")));
  expect(box.getBoundingClientRect().height).toBe(432);
  const landed = focused.getBoundingClientRect();
  expect(`${focusedName()} at ${landed.top} to ${landed.bottom}`).toBe(
    `${focusedName()} at ${Math.max(40, landed.top)} to ${Math.min(432, landed.bottom)}`
  );
});

/** Sets happy-dom's window `width` px wide, which its `matchMedia` answers from, and answers the
 *  function that puts the width back. That runs inside `act`: the resize it fires has a List still
 *  drawn measure its box again. */
function windowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width });
  return () => act(() => window_.happyDOM.setViewport({ width: was }));
}

// From `sm` up the List's selection bar stands at the foot, and the List keeps room at its end for
// the bar's whole height and the 1rem under it, never less than 6rem, so its box ends above the
// bar: a bar wrapped onto three lines gets room of its height, and a bar of one line gets 96 px.
// Below `sm` the bar stands under the header, and the List keeps no room at its end for it.
test("from sm up the List keeps room at its end for its selection bar's whole height, never less than 96 px, and below sm none", async () => {
  const user = userEvent.setup();
  restores.push(windowWidth(640));
  // Three lines of 36 px controls, two 8 px gaps between them and the bar's own 4 px padding
  // above and below; happy-dom lays nothing out, so the bar's box is given here, 16 px above the
  // screen's bottom edge, as `sm:bottom-4` stands it.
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
  // The section's bottom padding is Tailwind's rule, from `sm` up only, of the larger of 6rem and
  // the property the bar's foot inset writes, and it has no other: below `sm` it keeps no room.
  // happy-dom's computed `padding-bottom` reads empty with that rule in the document, so the room
  // is read as a browser computes the rule from `sm` up: the larger of 96 px and the property.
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

// From `sm` up the room the List keeps at its end follows its selection bar's band through the
// property the bar's foot inset writes, which resizes nothing the box's own observer watches; so
// the box fits its height again each time that property changes, with no window resize. At
// 640x900 two marked rows wrapped the bar onto two lines, 106 px tall with its top at 778: the
// room grew from 96 to 122 px while the box kept its height, and its last rows stood under the bar.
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
  // happy-dom lays nothing out, so the case gives the boxes: the List's box 200 px down the window
  // at the height the List gives it, its pager's 20 px right under it, and the bar 16 px above the
  // screen's bottom edge, as `sm:bottom-4` stands it, on one line, 42 px, until it wraps onto two,
  // 106 px, as the browsers drew it at 1440 and at 640 px wide.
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
  // The section's bottom padding as a browser computes its rule from `sm` up, the larger of 96 px
  // and the property the bar's foot inset writes: happy-dom's own reads empty with that rule.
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
  // With no bar the room is 96 px, and the box takes the window's 900 px less its own top, its
  // pager and that room.
  const withRoomOf96 = 900 - 200 - 20 - 96;
  expect(boxPx()).toBe(withRoomOf96);
  // The bar is drawn on one line: its band's 58 px is less than the 96 px the room keeps anyway.
  await user.click(mark);
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  expect(property()).toBe("58px");
  expect(boxPx()).toBe(withRoomOf96);
  // It wraps onto two lines, which only its own observer sees: the room grows to 122 px, and the
  // box gives up those 26 px at once.
  barHeight = 106;
  sizes.resize(bar);
  expect(property()).toBe("122px");
  expect(boxPx()).toBe(withRoomOf96 - 26);
  // The reader unmarks the row: the bar goes, its property with it, and the box takes the 26 px
  // back.
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-1" }));
  expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull();
  expect(property()).toBe("");
  expect(boxPx()).toBe(withRoomOf96);
});

// With a float at the foot, the foot pass is still to come as the bar goes. Main holds 100 px of
// end room while the bar is drawn and none after that pass. The List fits its box after the pass
// and before landing on the last marked checkbox, so the box's own read after landing finds the
// same height.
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
  // The foot's pass reads the screen under the float first (`clearScrollers`), and gives main the
  // end room the bar's foot needs: 100 px while the bar is drawn, none once it has gone. happy-dom
  // has no hit test, so the case gives main that room there, as the pass would.
  Object.defineProperty(document, "elementsFromPoint", {
    configurable: true,
    value: () => {
      main.style.paddingBottom = bar() === null ? "" : "100px";
      return [];
    },
  });
  restores.push(() => Reflect.deleteProperty(document, "elementsFromPoint"));
  const float = render(<FootFloat />);
  // Taken away before the List, so no pass is asked for once the case is over.
  restores.push(() => float.unmount());
  await user.click(mark);
  await afterFrameAndTasks();
  expect(main.style.paddingBottom).toBe("100px");
  // The box as the page lays it out with the bar at the foot, as its own resize read finds it.
  act(() => window.dispatchEvent(new Event("resize")));
  expect(boxPx()).toBe(window.innerHeight - 100);
  // The box's height as the landing finds it.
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
  // The box's own read after the landing finds the height it landed against.
  act(() => window.dispatchEvent(new Event("resize")));
  expect(boxPx()).toBe(atLanding);
});

// If the table's scroll box is at its end when the bar goes, removing main's end room would clamp
// the box. The landing scrolls the box off its end, so the early foot pass releases that room.
// The hand-off refits the box and re-checks the landing without waiting for another frame.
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
  // Give main 80 px of end room while the float is up, and measure the box against it.
  await afterFrameAndTasks();
  expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
  expect(main.style.paddingBottom).toBe("80px");
  act(() => window.dispatchEvent(new Event("resize")));
  await afterFrameAndTasks();
  const keptWithRoom = boxPx();
  expect(keptWithRoom).toBe(500);
  // Mark CORE-2 while it stands in view, then move the box to its scroll end so CORE-2 sits
  // 150 px above the sticky head's bottom (340), and take the float away: main keeps its 80 px.
  const liveMark = () => screen.getByRole("checkbox", { name: "Select CORE-2" });
  await user.click(liveMark());
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  liveMark().getBoundingClientRect = () => new DOMRect(10, markTop, 16, 16);
  scrolled.place(2000 - keptWithRoom);
  unmountFloat();
  expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
  expect(main.style.paddingBottom).toBe("80px");
  // Clear selection: the landing scrolls the box 174 px off its end, which brings CORE-2 below the
  // box's own 64 px `scroll-padding-top` (`DataTable`), 364, and not only below the head's bottom,
  // 340. The early foot pass releases main's 80 px room, and the second fitHeight sets the box to
  // 580 px in the landing's own task.
  act(() => within(bar).getByRole("button", { name: "Clear selection" }).focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(focusedName()).toBe("Select CORE-2"));
  expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
  expect(main.style.paddingBottom).toBe("");
  expect(boxPx()).toBe(580);
  expect(liveMark().getBoundingClientRect().top).toBe(364);
  // A resize measure after the landing agrees with that height.
  act(() => window.dispatchEvent(new Event("resize")));
  expect(boxPx()).toBe(580);
});

// A table action's bar stays, held, until the list read after its writes has settled, and goes
// in the commit that lets its controls go. Take out of epic with no Epic filter leaves the two
// issues listed, so the bar's hand-off puts the focus on the checkbox of the issue marked last.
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
  // The read after the writes, held until the case answers it with both issues out of the epic.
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
  // The writes have landed and the read is out: the bar stays, held, with the focus.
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

// The List's twin of `focus-place.test.ts`'s (dr): a Move with only closed issues marked writes
// nothing - the List answers "Only open issues can change epic." - and Move's own press leaves it
// held with no epic staged (`issues-table-page.tsx`). A hold that only says there is nothing to do
// keeps no press live, so a frame and a task on, a live update that takes the marked issues off the
// list and empties the bar is no doing of the reader's: the bar hands the focus nowhere, and it
// stays on the page's body, as after a Move whose writes were refused.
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
  // Another person's live update: the listing no longer holds the two marked issues.
  rows.splice(1, 2);
  await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await afterFrameAndTasks();
  expect(focusedName()).toBe("the body");
  expect(send).not.toHaveBeenCalled();
});

/** React's switch for its warning about an update outside `act`, which Testing Library's own
 *  waits turn off while they let the page's tasks run. */
const reactGlobals = globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean };

// Measured offline at 1440x900: the action's last step runs outside any event of the reader's - the
// turn a write's answer takes, or the read's own bound - so React committed the bar's going at
// normal priority and ran the bar's hand-off, a passive effect, in a later task: the bar went with
// the focus on the page's body, and the next frame still showed the body. The going and the
// hand-off are one render instead, committed in the turn the action ends in, so the focus is on the
// checkbox of the issue marked last the moment the bar goes. Read in that turn alone: the read's
// answer is let through and only the turns it takes are awaited, with no animation frame and no
// task of React's scheduler, which is where a commit at normal priority and its passive effects
// would run. React's own act queue is off for it, so these turns are the page's own.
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
    // Only the turns the read's own answer takes, and no more.
    for (const _ of Array.from({ length: 40 })) await Promise.resolve();
    expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull();
    expect(focusedName()).toBe("Select CORE-2");
  } finally {
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = acting;
  }
  await act(async () => undefined);
});

// Start next over three queued issues writes one step at a time, and each step starts only once
// the one before it is answered, long after the press that began the action. The whole action is
// still that press's, so once the list read after it settles and the bar goes, the bar's hand-off
// puts the focus on the checkbox of the issue marked last, which the list still holds, and never
// on the page's body.
test("Start next over three queued issues from the bar, its steps answered one after another, hands the focus to the issue marked last", async () => {
  const user = userEvent.setup();
  // What answers each step's write, in the order the steps are sent.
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
  // The steps move CORE-10 up first, then CORE-9, then CORE-8.
  for (const [step, key] of ["CORE-10", "CORE-9", "CORE-8"].entries()) {
    await waitFor(() => expect(send).toHaveBeenCalledTimes(step + 1));
    // A frame and two tasks, by when a press whose action had been answered would have ended.
    await afterFrameAndTasks();
    expect(focusedName()).toBe("Start next");
    await act(async () => answers[step]?.(savedIssue(key)));
  }
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe("Select CORE-10"));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-10");
});

/** What `pressMadeIn` answered of `bar` once the page had answered the next `type` event on
 *  `target`, else undefined: whether the press the reader made then (`armHandOff`) holds the bar.
 *  A listener on the document hears a click or a submit after React has run the page's own
 *  handlers for it, and one on the window hears a key after the page's keymap has
 *  (`KeymapProvider`), which closes a dialog on Escape. A form's submit comes after the click on
 *  its submit button, so a submit is read there. */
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

/** Draws the List deep in twenty issues in work and the epic CORE-99 "Platform" on the backlog,
 *  marks two adjacent rows by their checkboxes, the lower first, and presses the bar's Move with
 *  Platform picked: the rule needs that epic in work first, so the List asks before it writes.
 *  Answers the question's dialog and what the case reads: the rows as the List listed them, the
 *  two marked (`last`, the upper one, marked last), the row after them (`next`), the bar, the
 *  listing's spy and what the writes sent. */
async function askedToMoveIntoWork(user: UserEvent) {
  const sent = answerEpicWrites([epicIssue("CORE-99", "Platform", "backlog")]);
  const issues = [
    ...Array.from({ length: 20 }, (_, index) =>
      issue(`CORE-${index + 1}`, { status: "in_progress" })
    ),
    issue("CORE-99", { labels: ["epic"], status: "backlog", title: "Platform" }),
  ];
  // Drawn in the shell's main content, as the app draws it.
  const { listing } = table(issues, "", { inMain: true });
  await screen.findByRole("checkbox", { name: "Select CORE-20" });
  const order = [...document.querySelectorAll("[data-issue-row]")].map(
    (row) => row.getAttribute("data-issue-row") ?? ""
  );
  const [last = "", marked = "", next = ""] = order.slice(11, 14);
  expect([last, marked, next].includes("CORE-99")).toBe(false);
  // Each row's checkbox is drawn where its row stands now, 100 px a row, with the tenth row at
  // the window's top: happy-dom lays nothing out, and the hand-off reads what the reader sees.
  restores.push(layRowsOut("[data-issue-row]", 9));
  await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
  await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
  await pick(user, "Move to epic", "Platform");
  await user.click(screen.getByRole("button", { name: "Move" }));
  const asked = await screen.findByRole("dialog", { name: "Move CORE-99 into work too?" });
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  return { asked, bar, issues, last, listing, marked, next, sent };
}

// The bar's Move to epic asks its question in a dialog (`askTarget`), so the reader's yes is a
// press in that dialog, outside the bar. The question was opened by the bar's own action, so its
// confirm arms the bar's hand-off at the bar's root (`IssuesTable`), as a pick in a list portalled
// out of the bar is: read from the confirm itself, its press holds the bar (`pressMadeIn`). The
// writes land, the list read after them no longer shows the two rows, and the bar goes once that
// read has settled: the focus goes to the checkbox of the row now at the place of the row marked
// last, never to the page's body, and stays there.
test("Move to epic confirmed in its question hands the focus to the row now at the marked rows' place, never to the body", async () => {
  const user = userEvent.setup();
  const { asked, bar, issues, last, listing, marked, next, sent } = await askedToMoveIntoWork(user);
  // The read after the writes, held until the case answers it without the two issues.
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  const confirm = within(asked).getByRole("button", { name: "Move into work too" });
  const heard = pressAtBarOn("click", confirm, bar);
  await user.click(confirm);
  await waitFor(() => expect(sent.filter(([kind]) => kind === "PATCH")).toHaveLength(2));
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  await act(async () => reread.resolve(issues.filter(({ key }) => key !== marked && key !== last)));
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe(`Select ${next}`));
  // A frame and two tasks on, the focus is still where the bar put it.
  await afterFrameAndTasks();
  expect(focusedName()).toBe(`Select ${next}`);
  // Read from the confirm itself, its press held the bar.
  expect(heard.read).toBe(true);
});

// A Cancel or an Escape in the bar's Move to epic question writes nothing and arms nothing at the
// bar's root: the dialog closes, gives the focus back to the bar's Move it came from, held now
// that no epic is staged, and the bar stays with both rows marked. Each is read where it lands:
// the click on Cancel, and Escape's keydown on the confirm, which the question focuses as it
// opens.
for (const [how, type, on, answer] of [
  [
    "Cancel",
    "click",
    "Cancel",
    (user: UserEvent, asked: HTMLElement) =>
      user.click(within(asked).getByRole("button", { name: "Cancel" })),
  ],
  ["Escape", "keydown", "Move into work too", (user: UserEvent) => user.keyboard("{Escape}")],
] as const) {
  test(`${how} in the bar's Move to epic question leaves the focus on the bar's Move`, async () => {
    const user = userEvent.setup();
    const { asked, bar, sent } = await askedToMoveIntoWork(user);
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
    expect(sent).toEqual([["status-change", "CORE-99", intoWorkDryRun]]);
  });
}

// A Finish's question (`askOnFinish`) is opened by the interrupted action's Finish under the
// toolbar, never by the bar, so its confirm arms nothing at the bar's root though the bar is drawn
// over a marked row: the press it arms does not hold the bar (`pressMadeIn`).
test("a Finish's question, which no bar action opened, arms nothing at the bar's root when confirmed", async () => {
  const user = userEvent.setup();
  answerEpicWrites([epicIssue("CORE-9", "Platform", "triage")]);
  interruptedBy(madeEpic);
  table(
    [
      issue("CORE-1", { status: "in_progress" }),
      issue("CORE-2"),
      issue("CORE-9", { labels: ["epic"], status: "triage", title: "Platform" }),
    ],
    "",
    { inMain: true }
  );
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-2" }));
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  await pressFinish(user);
  const asked = await screen.findByRole("dialog", { name: "Move CORE-9 into work too?" });
  const confirm = within(asked).getByRole("button", { name: "Move into work too" });
  const heard = pressAtBarOn("click", confirm, bar);
  await user.click(confirm);
  await noticeOnceDone("Finished the interrupted action.");
  expect(heard.read).toBe(false);
});

// The bar's Start next over a selection larger than the page asks first ("Start these next?"),
// a question only the bar opens. Its confirm arms the bar's hand-off at the bar's root, so once
// the rank writes land and the list read after them settles, the bar's going hands the focus to
// the checkbox of the issue marked last, which the list still holds, never to the page's body.
test("Start next over a selection larger than the page, confirmed in its question, hands the focus to the issue marked last", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
  restores.push(() => send.mockRestore());
  const rows = [
    // Ahead of the queue and out of this view's filter, so the selection has somewhere to move.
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
  // A frame and two tasks on, the focus is still where the bar put it.
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-5");
  // Read from the confirm itself, its press held the bar.
  expect(heard.read).toBe(true);
});

// The bar's New epic from these names the epic in a dialog, and where an issue it moves is in
// work it then asks whether the new epic goes into work too: a question the bar's action opened,
// through the name dialog. Its confirm arms the bar's hand-off at the bar's root, so once the
// create, the move into work and the issue's move land and the list read after them settles, the
// bar's going hands the focus to the checkbox of the issue marked last, never to the page's body.
test("New epic from these, its question confirmed after the name dialog, hands the focus to the issue marked last", async () => {
  const user = userEvent.setup();
  answerEpicWrites([epicIssue("CORE-10", "Platform", "triage")]);
  table([issue("CORE-1", { status: "in_progress" }), issue("CORE-2")], "", { inMain: true });
  await newEpicOf(user, "CORE-1", "Platform");
  const asked = await screen.findByRole("dialog", { name: "Move “Platform” into work too?" });
  const bar = screen.getByRole("toolbar", { name: "Selected issues" });
  const confirm = within(asked).getByRole("button", { name: "Move into work too" });
  const heard = pressAtBarOn("click", confirm, bar);
  await user.click(confirm);
  await noticeOnceDone("Made the epic “Platform” from CORE-1 “Work CORE-1”.");
  await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
  await waitFor(() => expect(focusedName()).toBe("Select CORE-1"));
  // A frame and two tasks on, the focus is still where the bar put it.
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-1");
  // Read from the confirm itself, its press held the bar.
  expect(heard.read).toBe(true);
});

// The bar's New epic from these opens its name dialog, and where no issue it moves is in work no
// question follows the name: the reader's submit in that dialog, by a click on Create epic or by
// Enter in the name field, is the press that begins the action, a press outside the bar. The
// dialog was opened by the bar's own action, so its submit arms the bar's hand-off at the bar's
// root (`IssuesTable`): read from the submit itself, its press holds the bar (`pressMadeIn`). The
// create and the two moves land, the list read after them no longer shows the two rows, and the
// bar goes once that read has settled: the focus goes to the checkbox of the row now at the place
// of the row marked last, never to the page's body.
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
    // On the backlog: the rule needs no epic in work, so no question follows the name.
    const issues = Array.from({ length: 20 }, (_, index) =>
      issue(`CORE-${index + 21}`, { status: "backlog" })
    );
    // Drawn in the shell's main content, as the app draws it.
    const { listing } = table(issues, "", { inMain: true });
    await screen.findByRole("checkbox", { name: "Select CORE-40" });
    const order = [...document.querySelectorAll("[data-issue-row]")].map(
      (row) => row.getAttribute("data-issue-row") ?? ""
    );
    const [last = "", marked = "", next = ""] = order.slice(11, 14);
    // Each row's checkbox is drawn where its row stands now, 100 px a row, with the tenth row at
    // the window's top: happy-dom lays nothing out, and the hand-off reads what the reader sees.
    restores.push(layRowsOut("[data-issue-row]", 9));
    await user.click(screen.getByRole("checkbox", { name: `Select ${marked}` }));
    await user.click(screen.getByRole("checkbox", { name: `Select ${last}` }));
    const bar = screen.getByRole("toolbar", { name: "Selected issues" });
    await user.click(within(bar).getByRole("button", { name: "New epic from these" }));
    const naming = await screen.findByRole("dialog", { name: "Name the new epic" });
    await user.type(within(naming).getByRole("textbox", { name: "Name" }), "Platform");
    // The read after the writes, held until the case answers it without the two issues.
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
    // A frame and two tasks on, the focus is still where the bar put it.
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${next}`);
    // Read from the submit itself, its press held the bar.
    expect(heard.read).toBe(true);
  });
}

// The rename dialog is opened by an epic heading's own menu, never by the bar, so its submit arms
// nothing at the bar's root though the bar is drawn over a marked row: the press it arms does not
// hold the bar (`pressMadeIn`).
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
  const actions = await screen.findByRole("button", { name: "Epic actions ▾" });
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
    // The write finishes before the List's query observer renders the new heading.
    await afterFrameAndTasks();
    notifications.tell();
    await screen.findByRole("link", { name: "CORE-1 · Payments" });
  } finally {
    notifications.tell();
  }
  await afterFrameAndTasks();
  expect(actions).not.toBeInTheDocument();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Epic actions ▾" }));
});

// The rename is begun in its dialog, and the dialog's close moves that press to Epic actions
// (`useDialog`). The write follows the press there: out past the press's bound, it keeps the press
// live, so its late landing, whose redraw takes that Epic actions away with its heading's old
// title, hands the focus to the heading's new Epic actions.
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
    const actions = screen.getByRole("button", { name: "Epic actions ▾" });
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
      document.activeElement === screen.getByRole("button", { name: "Epic actions ▾" }),
      `Focus was ${focusedName()}`
    ).toBe(true);
  } finally {
    realClock();
  }
});

test("leaving the table clears what the bar says it will act on", async () => {
  const user = userEvent.setup();
  const { view } = table([issue("CORE-1")]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  expect(readSelectedIssues()).toEqual(["CORE-1"]);
  view.unmount();
  expect(readSelectedIssues()).toEqual([]);
});

// The status bar counts what is loaded. With closed issues unloaded it shows no Done segment at
// all, rather than a cell that reads as a count; the Status filter's own Done option says they
// load when it is picked.
test("the status bar has no Done cell while closed issues are unloaded", async () => {
  const user = userEvent.setup();
  table([issue("CORE-1")]);
  const bar = await screen.findByRole("group", { name: "Issues by status" });
  expect(within(bar).queryByText(/Done/)).toBeNull();
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  expect(screen.getByRole("option", { name: "Done, not loaded" })).toBeDefined();
});

/** The unit DOM lays nothing out: the status bar `bar` px wide, and the hidden copy of its
 *  segments with their names `names` px wide, which the bar is measured against. */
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
const LEGEND_LAYOUT = {
  key: "legend",
  opens: ["key", "title", "status"],
  statusLegend: true,
} as const;

// A table that asks for it (`statusLegend`) draws each segment's count alone where the segments
// with their names are wider than the bar: each still named by its status, to a reader and in
// its tooltip, and the names in a legend under the bar, in the bar's order, each beside a swatch
// of its status's colour.
test("a status bar narrower than its names draws the counts alone and the names in a legend", async () => {
  sizeStatusBar(200, 300);
  table(TWO_STATUSES, "", undefined, { layout: LEGEND_LAYOUT });
  const bar = await screen.findByRole("group", { name: "Issues by status" });
  await waitFor(() =>
    expect(
      within(bar)
        .getAllByRole("button")
        .map((segment) => [segment.textContent, segment.getAttribute("aria-label"), segment.title])
    ).toEqual([
      ["1", "Todo 1", "Todo: 1"],
      ["1", "In progress 1", "In progress: 1"],
    ])
  );
  const legend = bar.nextElementSibling;
  expect(legend?.tagName).toBe("UL");
  expect([...(legend?.children ?? [])].map((item) => item.textContent)).toEqual([
    "Todo",
    "In progress",
  ]);
  expect(legend?.querySelector("span")?.className).toContain("bg-status-todo");
});

// Where the names fit, or where the table does not ask for it, as a project's does not, each
// segment draws its name and its count and no legend stands under the bar.
for (const [what, layout, names] of [
  ["a bar its names fit", LEGEND_LAYOUT, 150],
  ["a project's bar", undefined, 300],
] as const) {
  test(`${what} draws each name beside its count, with no legend`, async () => {
    sizeStatusBar(200, names);
    table(TWO_STATUSES, "", undefined, { layout });
    const bar = await screen.findByRole("group", { name: "Issues by status" });
    await waitFor(() =>
      expect(
        within(bar)
          .getAllByRole("button")
          .map((segment) => segment.textContent)
      ).toEqual(["Todo 1", "In progress 1"])
    );
    expect(bar.nextElementSibling).toBeNull();
  });
}

test("Claimed by picks the issues nobody is working, and ?unclaimed=1 still opens that view", async () => {
  const user = userEvent.setup();
  // A person's claim is never takeable, whatever the agent registry says, so it is held here.
  const held: IssueSummary["claim"] = {
    actor: { kind: "user", id: "bob" },
    at: "2026-09-10T00:00:00Z",
  };
  table([issue("CORE-1", { claim: held }), issue("CORE-2")], "?unclaimed=1");
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  expect(screen.queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull();
  // And no chip loose in the control row: the flag sits behind the row's filter trigger, and
  // the rule is still the Claimed by column's, picked like any other value.
  expect(screen.queryByRole("button", { name: "Unclaimed" })).toBeNull();
  await user.click(screen.getByRole("button", { name: /^Filter Claimed by/ }));
  const picked = screen.getByRole("option", { name: /^Nobody or lapsed/ });
  expect(picked.getAttribute("aria-selected")).toBe("true");
  await user.click(picked);
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
});

// A narrowing that is no column of the table sits behind the row's one filter trigger. Unclaimed is
// `?unclaimed=1` there, which is the Claimed by column's "Nobody or lapsed".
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

// Unknown claimants still count as held, so a premature Nobody-or-lapsed count would omit ended
// claimants. Nobody needs no registry answer because it counts only issues without a claim.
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

/** One header filter's options, by the name each is read out as, with its panel shut after. */
async function headerOptions(user: UserEvent, header: string): Promise<string[]> {
  await user.click(screen.getByRole("button", { name: new RegExp(`^Filter ${header}`) }));
  const names = optionNames(screen.getByRole("listbox", { name: `${header} options` }));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
  return names;
}

// With the agent list refused, the page says it could not check which claims have lapsed, and
// Nobody or lapsed lists the issues no one claims, holding every claim as held. Each header
// filter's count that the registry does not decide draws once the issues answer - Assignee's,
// Priority's and Claimed by's Nobody - and the Claimed by values it decides draw none, never a
// count it has not decided.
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

// The counts the registry does not decide are drawn once its first read has settled on its error,
// and a later read of that list takes none of them away. The rows are the same while that read is
// out - every claim counts as held until a read answers - so nothing the counts stand on has
// changed, and the page goes on saying it could not check which claims have lapsed.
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
  // The shell's next poll of the list: its read is out while the filters are read again.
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
  // The held read lands before the row ends, so what it draws is this row's own.
  await act(async () => {
    held.resolve([]);
    await held.promise;
  });
});

// With Nobody or lapsed picked and the registry's read of the claim holders still pending, the
// listed rows can still change when it answers, so no column draws a count until it settles.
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

// "Select all N matching" is two clicks from every open issue in the project, so a bulk action
// sends a bounded stream rather than one request per row at once.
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

/** Puts what `replacement` makes of the page storage's own `name` method in place of that
 *  method, and returns what puts the real one back. `replacement` is handed the real method, so
 *  it never reads `localStorage[name]` itself, which would find the replacement and call itself.
 *  happy-dom's `localStorage` is a Proxy that copies each method of `Storage.prototype` onto
 *  itself, bound, the first time anything reads it: a spy on the prototype reaches the storage
 *  only when nothing in the process has read that method yet, and then stays its method after
 *  `mockRestore`, a mock that no longer reaches the real method. `Object.defineProperty` passes
 *  the Proxy's trap onto the storage itself, where every later read finds it. */
function onLocalStorage<Name extends "getItem" | "setItem">(
  name: Name,
  replacement: (real: Storage[Name]) => Storage[Name]
): () => void {
  const real = localStorage[name];
  const descriptor = { configurable: true, writable: true };
  Object.defineProperty(localStorage, name, { ...descriptor, value: replacement(real) });
  return () => Object.defineProperty(localStorage, name, { ...descriptor, value: real });
}

// A browser that refuses local storage loses the saved layout and the interrupted-action
// record, and nothing else: no click may throw out of the table.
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

// The box is measured when its contents change height. A scroll alone must read no layout: the
// virtualizer commits on every visible range, and a measurement there is a reflow per row.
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
  // The scroll ends on the table's own timer, inside `act`; its end reads no layout either.
  await endWindowScroll();
  expect(measured.filter((name) => name === "issues-table-scroll" || name === "THEAD")).toEqual([]);
});

// What moves the box's top edge is the content above it, which no row count reports: the box
// and the block above it are observed instead. happy-dom has no `ResizeObserver`, so the stub
// is the geometry — what the table observes, and what a notice appearing there fires.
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
  // A notice appearing above the box changes only that block's size.
  sizes.resize(above);
  expect(measured).toContain("issues-table-scroll");
  measured.length = 0;
  sizes.resize(box);
  expect(measured).toContain("issues-table-scroll");
});

// An epic becomes a heading through the rows that belong to it. Taking the last one out leaves
// it with no heading to be, so it must keep its own row rather than leave the view.
test("an epic left with no children is still a row while grouped by epic", async () => {
  const user = userEvent.setup();
  // The listing answers from this array, so the move takes the child out of the epic there too.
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

// An epic is filterable and searchable in every grouping: grouped by Epic its heading is made
// by the children the table lists, under the same filters and search, so one that leaves the
// epic no child leaves the epic its own row rather than taking it out of the view.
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

/** The group headings on the page, in the order they are drawn. */
function headings(): string[] {
  return [...document.querySelectorAll("tbody tr")]
    .filter((row) => row.querySelector("td[colspan]"))
    .map((row) => (row.textContent ?? "").trim());
}

// A group's place is its column's, not the row sort's: the registry lists the values in the
// order the filter offers them, and the headings read the same way.
test.each([
  ["the default Queue sort", ""],
  ["Created ascending", "&sort=created"],
  ["Key descending", "&sort=-key"],
])("grouped by Priority, the headings run P0, P1, P2, P3 under %s", async (_name, sort) => {
  // Queued rows give each group a number to sum and a rank to sort by, which is what let the
  // row sort carry the headings along with it.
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

// The reader usually arrives ungrouped and picks the grouping from the toolbar, which the
// table must answer as it answers a `?group=` link: TanStack asks for its sorted rows once and
// keeps that answer for the table's life, so the ordering has to read the grouping of the day.
test.each([
  // Ungrouped, the rows are the reader's sort: Queue puts the two queued rows first, and
  // Created leaves rows of one timestamp as they came.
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
    // Ungrouped again, the rows follow the reader's sort alone: no grouping order survives it.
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

// Start all its queued issues next is Start next over an epic's queued children: it moves them
// and says so, rather than leaving the reader to guess whether anything happened.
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

// Finish sends what a refusal left behind under the same bound a bulk action keeps, so a
// 250-row refusal is a stream of eight rather than 250 requests at once.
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

// TanStack hands a resize to the state the reader owns, not to the widths a narrow window
// derives from it, so a drag on a phone leaves the saved desktop key and title widths alone.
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

// A reader's saved layout is read and written back as it always was: under the same key, in the
// same JSON, with a column the table does not have, a pinned column's visibility and a width out
// of bounds dropped, and every other field of the record left where it was. A project's table has
// none of the listing columns, so it writes none of them.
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

// What `in` read on main as a column: a name every object inherits. No app path writes one, so
// only a corrupt record holds it, and it is dropped like any other name the table has no column for.
test("a stored width under an inherited name such as toString is dropped", () => {
  localStorage.setItem("dispatch.project-table.CORE", '{"sizing":{"toString":200,"title":360}}');
  expect(readLayout(tableStorageKey("CORE"), ISSUE_TABLE_COLUMNS).sizing).toEqual({ title: 360 });
});

/** Makes `getBoundingClientRect` report the List's scroll box `width` pixels wide and every other
 *  element 100, each 40 high, until the row ends; and the box's `offsetWidth` and `clientWidth`
 *  its border box and the room inside its borders and beside its scrollbar, `edge` pixels less
 *  (2, its two borders, by default). The spy is on `Element.prototype`, which owns the method:
 *  one on `HTMLElement` would leave an own copy behind that shadows every later spy. The two
 *  widths are getters happy-dom puts on `HTMLElement.prototype`, so they are replaced there and
 *  put back as they were. */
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

/** Each header cell of the List, left to right, as `<its column's words> <width> <the offset a
 *  pinned cell is held at, or ->`, drawn with the scroll box `width` pixels wide. */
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

/** The columns after the pinned ones, at the registry's widths, then the Start next column. */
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

// The List's widths and pins at a desktop box, a box too narrow for every pin, and a phone: the
// registry's starting widths and minimums, Select, Priority, Key and Title pinned within 60% of a
// wide box with Title narrowing first and the rightmost unpinning, and Select, Key and Title
// within 85% of a phone's, Key at its phone width and Title taking what is left.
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

// A width the reader dragged on a desktop is the width the header is drawn at, and a stored one
// below a column's minimum is drawn at the minimum.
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

// The header filters count the rows the table waits on. Before Done is picked, the open issues
// are every one of them, so the filters count them and Done says it is not loaded. Once Done is
// picked and the closed issues are out, a count of the open issues alone would read as every
// issue's, so no filter draws a count until the closed issues answer, and then each counts them.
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

// A Move is nobody's interrupted action. Retried beside one, it reports like any other change
// rather than telling the reader to finish steps it has nothing to do with.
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

// On a resume the server decides whether the reason was posted: the source's own messages,
// compared as the whole sentence the merge builds.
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

// A refused reason the reader discards leaves no write behind, so the record must not go on
// claiming it: Finish posts the reason itself, and only then closes the source.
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

// A status the bundle does not know — a bookmark in another casing, a deploy window — is a filter
// that matches nothing, not a page the reader loses.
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

// A closed `<select>` commits on an arrow key in Chrome on Linux. Neither of the table's
// two destructive lists, Move to epic and Merge into another epic, may write on one, so each
// stages a value for a button to commit. An arrow key on the closed trigger opens its list.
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
  // The staged value is committed by its own button, and only then is anything written.
  await user.click(screen.getByRole("option", { name: "Target" }));
  expect(send).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: /^Move$/ }));
  await waitFor(() => expect(send).toHaveBeenCalled());
});

/** The text boxes in the page now: a list's own box is one that appears when the list opens. */
function textBoxes(): Element[] {
  return [
    ...document.querySelectorAll('input[type="search"], input[type="text"], input:not([type])'),
  ];
}

/** The list a text box narrows: the element it names in `aria-controls`, else the list, dialog
 *  or panel it sits in. Only that list's options count, never a control of the page behind it. */
function listOf(box: Element): HTMLElement {
  const id = box.getAttribute("aria-controls");
  const list =
    (id === null ? null : document.getElementById(id)) ??
    box.closest('[role="listbox"], [role="dialog"], [data-anchored-panel]');
  if (!(list instanceof HTMLElement)) throw new Error("the text box sits in no list");
  return list;
}

/** Every option or button of `list` named `name`: what a reader picks from it, however it is
 *  drawn. */
function picks(list: HTMLElement, name: RegExp): HTMLElement[] {
  return [
    ...within(list).queryAllByRole("option", { name }),
    ...within(list).queryAllByRole("button", { name }),
  ];
}

// Every list of options a reader picks from holds a text box that narrows the options. The List's
// two lists of epics - the selection bar's Move to epic and an epic's own Merge into another epic -
// are such lists: opened, each holds a text box of its own, and a word typed into it leaves only
// the epics that match.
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

// Start next over a selection the reader cannot see all of says how many it will move.
test("Start next on a selection larger than the page asks first", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never);
  restores.push(() => send.mockRestore());
  const rows = [
    // Ahead of the queue and out of this view's filter, so the selection has somewhere to move.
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

// The button named Clear filters goes back to the view the table opens with, which is not "every
// closed issue in the project".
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
  // The press starts a read, and every read after it asks for the open issues alone.
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  expect(listing.mock.calls.slice(reads).filter(([options]) => options?.open !== true)).toEqual([]);
});

// The List draws its toolbar while it reads issues it has not loaded, as the Board draws its
// controls: a press in the toolbar that starts that read leaves the toolbar where it was, with
// the keyboard focus in it, and the skeleton stands in for the table alone. **Clear filters**
// sets every narrowing back, and goes with them, since nothing it sets back differs any more; it
// hands its focus to the bar's filter trigger beside it, which is the rule for it on every page
// (`components/ControlRow.tsx`); what must not happen is the focus dropping to the page's body.
test("a press in the toolbar that sends the List off to read its issues keeps the toolbar, and the focus in it", async () => {
  const user = userEvent.setup();
  // Opened on the closed issues, whose listing answers. The open issues' listing is still out
  // when Clear filters goes back to them.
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
  // Not the page's body, from which a keyboard reader would start again at its first link.
  expect(trigger).toHaveFocus();
  open.resolve([issue("CORE-1")]);
  expect(await screen.findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  expect(trigger).toHaveFocus();
});

// A column filter goes with the table it heads when its press sends the List off to read its
// issues. The pick is the pointer's, whose option keeps the focus in the list's text box, and the
// List stands in the shell's main content: the press inside the list's panel is the reader's own,
// armed at the List's section (`armOnPress`), so the List's own hand-off walks back over the main
// content from the place the panel was opened from. Its walk back reaches the control bar above the
// table, whose last control is the display menu, and never sends the focus out of the main content
// to the shell's navigation, nor to the search box.
test("a column filter press that sends the List off to read its issues leaves the focus on the toolbar", async () => {
  const user = userEvent.setup();
  // Opened on Done and Todo, whose listing answers. Unticking Done goes back to the open issues,
  // whose listing is still out.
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
  // Not the page's body, from which a keyboard reader would start again at its first link, nor
  // that link itself, outside the main content, nor the search box.
  const view = within(listBar()).getByRole("button", { name: "View" });
  expect(view).toHaveFocus();
  expect(screen.getByRole("link", { name: "Inbox" })).not.toHaveFocus();
  open.resolve([issue("CORE-1")]);
  expect(await screen.findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  expect(view).toHaveFocus();
});

/** The 200 queued issues of ship-it's first page, CORE-1 at the head of their queue, and
 *  CORE-201, which the whole read adds: last in the server's rank collation, which can order "a"
 *  before "B", but first in Legion's queue, which compares ranks by byte order. The table shows
 *  pages of 25 rows, so its window draws every row of its page, CORE-1 among them. The whole read
 *  is held until `later` resolves; `sent` collects the writes Start next sends. */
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

/** The row of `key` the table draws now, found by its attribute, since a role query over two
 *  hundred rows is slow; it throws where none is drawn. */
function drawnRow(key: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[${ISSUE_ROW_ATTRIBUTE}="${key}"]`);
  if (row === null) throw new Error(`No row of ${key} is drawn`);
  return row;
}

/** The row of `key`, once the table draws it. */
const issueRowOf = (key: string) => waitFor(() => drawnRow(key));

/** The Start next buttons the drawn rows hold. */
const rowStartNexts = () =>
  [...document.querySelectorAll(`[${ISSUE_ROW_ATTRIBUTE}] button`)].filter((button) =>
    button.textContent?.startsWith("Start next")
  );

// Neither a row nor the selection bar may choose a predecessor from the first page's partial
// queue, whose head is not the whole queue's. No row draws Start next until every issue is in -
// not the head of the partial queue, nor any row behind it - and then the rows draw it from the
// whole queue: CORE-1 draws it, and starts before CORE-201.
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

// The selection bar's Start next waits for the whole read and says so: pressed over the head of
// the first page's queue before then, it writes nothing; once every issue is in, it places that
// issue before the whole queue's head.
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

// A row's own Start next is held (`aria-disabled`, `heldPress`) from its press until the list
// read again moves its issue up the queue and takes the Start next away: it keeps the focus while
// its write is out, and its going is the reader's doing, so the focus goes to a control of that
// row, never to the table's box. With the hold ended at the write's answer, before that read, the
// Start next's going read as a live update's, and the focus went to the box.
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
  // The read after the write, held until the test answers it with CORE-2 at the queue's head.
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

// A row's Start next whose first attempt got no answer, and whose attempt after it Dispatch
// refused, ended without Dispatch's verdict (`refusedByDispatch` is false): the first may have
// landed unseen. The List's hold through the list read again has its own bound, the request
// deadline (`useReadBound`), and the read lands past it, so Start next is let go then. The read
// still lands inside the press's bound from the write's end, so its taking Start next away, as it
// draws CORE-2 started next, is the reader's doing: the focus goes on in the row rather than to
// the page's body.
test("a row's Start next refused after an unanswered attempt, whose list read again lands past the request deadline, is let go at that deadline, and its row keeps the focus when the read takes Start next away", async () => {
  const send = spyOn(api, "send")
    .mockRejectedValueOnce(new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed")))
    .mockRejectedValueOnce(new ApiError(403, { error: "Rank refused", code: "FORBIDDEN" }));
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
  // The read after the write, held until the test answers it with CORE-2 at the queue's head.
  const reread = Promise.withResolvers<IssueSummary[]>();
  const reads = listing.mock.calls.length;
  listing.mockImplementation(() => reread.promise);
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    act(() => startNext.focus());
    await user.keyboard("{Enter}");
    // The retry after the unanswered attempt waits the first backoff (`FIRST_BACKOFF_MS`), a
    // second; the refusal ends the write then.
    await tick(1_000);
    expect(send).toHaveBeenCalledTimes(2);
    expect(listing.mock.calls.length).toBeGreaterThan(reads);
    expect(startNext).toHaveFocus();

    await tick(REQUEST_DEADLINE_MS);
    expect(startNext, "Start next is still held past the request deadline").not.toHaveAttribute(
      "aria-disabled"
    );
    expect(startNext).toHaveFocus();

    // Ten seconds on: past the request deadline, inside the press's bound from the write's end.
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

// The counterpart of a refusal that is Dispatch's verdict (below): a row's Start next refused after
// an attempt that got no answer may have changed the list, so the action holds its controls
// through the list read again (`perform`'s `mayHaveChanged`) - Start next stays held while that
// read is out - and lets them go once it answers, here with the queue unchanged.
test("a row's Start next refused after an unanswered attempt stays held while the list read again is out, and is free once it answers", async () => {
  const user = userEvent.setup();
  const send = spyOn(api, "send")
    .mockRejectedValueOnce(new NetworkError("/api/v1/issues/CORE-2", new TypeError("Failed")))
    .mockRejectedValueOnce(new ApiError(403, { error: "Rank refused", code: "FORBIDDEN" }));
  restores.push(() => send.mockRestore());
  const { listing } = table([
    issue("CORE-1", { labels: ["legion"], rank: "B" }),
    issue("CORE-2", { labels: ["legion"], rank: "C" }),
  ]);
  const row = await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  const startNext = within(row).getByRole("button", { name: "Start next" });
  // The read after the refusal, held until the test answers it with the queue unchanged.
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

// A row's Start next whose write Dispatch refuses changed nothing, so the list read again after it
// has nothing to take away: the Start next is free again at the refusal, while that read is still
// out, rather than held through it.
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
  // The read after the refusal, held until the test answers it with the queue unchanged.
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

// `DispatchQueryClient` answers the invalidation of the idle list after an action with the list's
// own fetch, which TanStack pauses while the browser is offline, and no request deadline runs
// while a fetch is paused. So the List's hold through that read has a timer of its own, the
// request deadline (`REQUEST_DEADLINE_MS`): a row's Start next whose write landed offline is free
// again then, and the notice says, after what the action did, that the list is not read yet and
// why. Once the network returns, the list is read and the notice says what the action did alone.
test("offline, a row's Start next whose write landed is free again at the request deadline, and the notice says why", async () => {
  const online = onlineManager.isOnline();
  // The write's answer, held until the case moves the clock, so what it sets off runs in `act`.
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

    // The write landed within the second before, which is when the hold's timer started.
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

// Offline, the List's Take out of epic lands its write, and the list read after it is paused until
// the network returns. The action holds the bar through that read until the request deadline
// (`REQUEST_DEADLINE_MS`), counted from the write's landing, which is past the write deadline
// counted from the press. The read is part of the press's action, so the bar's going then is the
// reader's doing: the bar goes in the commit that lets the action's controls go, and its hand-off
// puts the focus on the checkbox of the issue marked last, which the list still holds. From the
// press to that commit the focus stays on Take out of epic, and it is never on the page's body.
test("offline, Take out of epic whose list read never settles hands the focus to the marked issue's checkbox at the request deadline, never to the body", async () => {
  const online = onlineManager.isOnline();
  // The write's answer, held until the case moves the clock, so what it sets off runs in `act`.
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
    // Where the focus is at every half second from the press while the bar stays, until 2 s past
    // the request deadline at the most.
    const focused = new Set<string>();
    for (let waited = 0; bar() !== null && waited <= REQUEST_DEADLINE_MS + 2_000; waited += 500) {
      focused.add(focusedName());
      await tick(500);
    }
    expect(bar()?.textContent ?? "no bar").toBe("no bar");
    expect([...focused]).toEqual(["Take out of epic"]);
    expect(focusedName()).toBe("Select CORE-2");
    // Half a second on, the focus is still there.
    await tick(500);
    expect(focusedName()).toBe("Select CORE-2");

    act(() => onlineManager.setOnline(true));
    await tick(0);
  } finally {
    onlineManager.setOnline(online);
    realClock();
  }
});

// The List names the rows its action changed as leaving while the action or the read after it is
// out (`useIssueTableActions`'s `leaving`), and its bar's hand-off reads that name. Under the Epic
// filter, offline, the read after Take out of epic outlives its bound, so the bar goes at the
// request deadline while the issue taken out is still listed: the landing is owed then, and the
// commit of the read that drops that issue makes it, on the row now at its place. A landing made at
// the deadline would stand on the issue taken out, and its going would drop the focus onto the
// page's body.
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
    // The read is still paused, so the issue taken out is still listed.
    expect(screen.queryByRole("checkbox", { name: "Select CORE-3" })).not.toBeNull();

    // The network returns, and the read drops CORE-3 from the epic.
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

/** Gives each drawn row of the List its measured height so the 600 px virtualizer window draws
 *  only the rows near its scroll position, and restores the descriptor after the case. */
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

/** Moves the List's scroll box to `top` and fires `scroll`, as a browser does when scrolling the
 *  virtualizer's window. */
function scrollListBoxTo(box: HTMLElement, top: number): void {
  act(() => {
    box.scrollTop = top;
    box.dispatchEvent(new Event("scroll"));
  });
}

/** Draws a List of 50 issues, marks CORE-1, scrolls the box until the virtualizer no longer draws
 *  CORE-1, and presses Clear selection with Enter: CORE-1 is still listed, so the bar's going has
 *  the table draw it and land on its mark (`drawRow`) while the table's own stop holds the focus.
 *  The box holds `scrollTo` as a browser's smooth scroll does, so CORE-1 is drawn only once the
 *  case scrolls the box to the last top it was asked for. Answers the box and those tops. */
async function clearSelectionWithMarkUndrawn() {
  sizeVirtualRows();
  const user = userEvent.setup();
  const rows = Array.from({ length: 50 }, (_, index) => issue(`CORE-${index + 1}`));
  table(rows, "", { inMain: true });
  await screen.findByRole("checkbox", { name: "Select CORE-1" });
  const box = tableBox();
  if (box === null) throw new Error("The List drew no box for its rows");
  // Hold `scrollTo` as a browser's smooth/async scroll: the virtualizer asks to scroll back to
  // CORE-1, and the scroll event that draws CORE-1 comes only when the case sends it.
  const scrolledTo: number[] = [];
  const scrollToSpy = spyOn(box, "scrollTo").mockImplementation(
    (options?: ScrollToOptions | number, y?: number) => {
      const top = typeof options === "number" ? y : options?.top;
      if (top !== undefined) scrolledTo.push(top);
    }
  );
  restores.push(() => scrollToSpy.mockRestore());

  // Mark CORE-1, then scroll far enough down that the virtualizer drops CORE-1 from the DOM.
  await user.click(screen.getByRole("checkbox", { name: "Select CORE-1" }));
  scrollListBoxTo(box, 2_500);
  expect(screen.queryByRole("checkbox", { name: "Select CORE-1" })).toBeNull();

  // Clear selection from the bar: CORE-1 is listed but undrawn, so `drawRow` asks `focusRow` to
  // scroll to it and owes its canceller while the table's own stop holds the focus.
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

// When the table's landing on a listed, undrawn row is pending (`DataTableModel.focusRow`), a wheel
// of the reader's own cancels it before the row is drawn, so drawing the row later never pulls the
// focus back to it.
test("a wheel while the List's table is drawing an undrawn row cancels its pending landing", async () => {
  const { box, scrolledTo } = await clearSelectionWithMarkUndrawn();

  // The reader's own wheel arrives before CORE-1 is drawn and cancels the pending landing.
  document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));

  // Even when the box scrolls back and draws CORE-1 later, focus never goes to CORE-1.
  scrollListBoxTo(box, scrolledTo.at(-1) ?? 0);
  expect(screen.getByRole("checkbox", { name: "Select CORE-1" })).toBeInTheDocument();
  expect(focusedName()).not.toBe("Select CORE-1");
  expect(focusedName()).toBe("Project issues table");
});

// Clear selection is the reader's own act, so its hand-off to the row marked last stays while that
// row is listed but undrawn: the table's pending landing on it (`DataTableModel.focusRow`) starts
// with the focus already on the table's stop, outlives the bar's own hold there, and lands on the
// row's checkbox once the box scrolls back and draws it. Only an act of the reader's after the
// press ends that landing, as the wheel's case above shows.
test("Clear selection lands on the checkbox of the undrawn row marked last once the List's table draws it", async () => {
  const { box, scrolledTo } = await clearSelectionWithMarkUndrawn();

  // With no act of the reader's since the press, the box scrolls back and draws CORE-1.
  scrollListBoxTo(box, scrolledTo.at(-1) ?? 0);
  expect(screen.getByRole("checkbox", { name: "Select CORE-1" })).toBeInTheDocument();
  expect(focusedName()).toBe("Select CORE-1");
});

// Offline, a table action whose list read outlives its bound drops the bar while the changed rows
// are still named as leaving (state Owed). When the read settles with the row marked last still
// listed but outside the virtualizer's drawn window, the delayed landing asks the table to draw
// that row and lands on its checkbox, never staying on the table's stop or dropping to the body.
test("offline, Take out of epic whose list read outlives its bound lands on an undrawn marked row once the read settles", async () => {
  sizeVirtualRows();
  const online = onlineManager.isOnline();
  const answer = Promise.withResolvers<Issue>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  restores.push(() => send.mockRestore());
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const epic = issue("CORE-1", { labels: ["epic"], title: "Table epic" });
  // No Epic filter, so Take out of epic keeps CORE-2 listed after the read settles.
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
  // Scroll down so CORE-2 leaves the virtualizer's drawn window before the action starts.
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
    // The read is still paused, so CORE-2 is still named as leaving (Owed), and nothing has asked
    // the table to scroll to CORE-2 yet.
    expect(scrolledTo).toEqual([]);
    expect(focusedName()).toBe("Project issues table");

    // The network returns and the read settles with CORE-2 still listed (outside the epic) and
    // still undrawn. The delayed landing calls `drawRow`, which scrolls the box to draw CORE-2.
    listing.mockImplementation(async () => [epic, issue("CORE-2"), ...rows.slice(2)]);
    act(() => onlineManager.setOnline(true));
    for (let waited = 0; scrolledTo.length === 0 && waited <= 5_000; waited += 250) {
      await tick(250);
    }
    expect(scrolledTo.length).toBeGreaterThan(0);
    // The box scrolls to where the virtualizer asked and draws CORE-2; `focusRow` lands on it.
    scrollListBoxTo(box, scrolledTo.at(-1) ?? 0);
    expect(screen.getByRole("checkbox", { name: "Select CORE-2" })).toBeInTheDocument();
    expect(focusedName()).toBe("Select CORE-2");
  } finally {
    onlineManager.setOnline(online);
    realClock();
  }
});

// A table action that saved one of its changes and was refused the other keeps its selection, so
// its bar stays and no hand-off runs then. It changed the list all the same, so the List names the
// issue it saved as leaving, but only while the action and the read after it are out
// (`useIssueTableActions`'s `leaving`): the issue is still listed once they are over, outside the
// epic, and is staying. So when the reader then clears the selection, nothing is leaving: the
// landing is made at once on the checkbox of the issue marked last, and nothing is owed after it,
// so a wheel of theirs moves no focus. A name that outlived the action would owe that landing
// instead, and the wheel would take the focus off the checkbox the hand-off parked it on.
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
  // The action is over once it lets its controls go, after the read of the list that draws the
  // change it saved. The issue it saved is the one it named as moved.
  const clear = () => within(bar()).getByRole("button", { name: "Clear selection" });
  await waitFor(() => expect(clear().getAttribute("aria-disabled")).not.toBe("true"));
  expect(screen.getByRole("checkbox", { name: "Select CORE-3" }).closest("tr")?.dataset.moved).toBe(
    "true"
  );
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Select CORE-2" }).checked).toBe(
    true
  );

  await user.click(clear());
  // The landing waits for the foot's own pass alone (`hooks/useFootInset.ts`), not for a name.
  await afterFrameAndTasks();
  expect(screen.queryByRole("toolbar", { name: "Selected issues" })).toBeNull();
  expect(focusedName()).toBe("Select CORE-2");
  document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
  await afterFrameAndTasks();
  expect(focusedName()).toBe("Select CORE-2");
});

// The List names rows as leaving from the reader's press, before the writes answer. Under the
// Epic filter, the reader starts Take out of epic on two rows and unticks them while the writes
// are out. A click can either leave focus on the mark or leave it with the bar, where the bar's
// going drops it to the body and the hand-off parks it on the mark. Either way the mark holds
// focus during the writes, and once the two rows go, focus lands on the row now at their place.
// Naming the rows only when the writes answer would let focus fall to the body when they go.
for (const [how, untick] of [
  [
    "a click that leaves the focus on the mark",
    (user: UserEvent, mark: HTMLElement) => user.click(mark),
  ],
  [
    "a click that leaves the focus where it was, as WebKit's does",
    async (_user: UserEvent, mark: HTMLElement) =>
      act(() => {
        mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        mark.click();
      }),
  ],
] as const) {
  test(`with Take out of epic's writes held and both marks then unticked by ${how}, the List names the rows from the press and the focus ends on the checkbox of the row now at their place`, async () => {
    const user = userEvent.setup();
    const rows = [
      issue("CORE-1", { labels: ["epic"], title: "Table epic" }),
      ...Array.from({ length: 20 }, (_, index) => issue(`CORE-${index + 2}`, { parent: "CORE-1" })),
    ];
    // Each write, by its issue, held until the case lets it through: then the listing holds that
    // issue out of the epic, and the write answers. The list read after the last answer, which
    // holds neither issue in the epic, takes the two rows out of the view together.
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
    // The two rows the reader marks, the upper one last, and the row after them.
    const order = drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "");
    const [upper = "", lower = "", next = ""] = order.slice(11, 14);
    expect([upper, lower, next].includes("CORE-1")).toBe(false);
    // Each row's checkbox is drawn where its row stands now, 100 px a row, with the tenth row at
    // the window's top: happy-dom lays nothing out, and the hand-off reads what the reader sees.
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
    for (const mark of marks) await untick(user, mark);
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

/** Resolves after a task, once a `setTimeout(…, 0)` queued before it has run. */
function afterTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

/** The checkbox of the List's row `key`. */
function listMark(key: string): HTMLElement {
  return screen.getByRole("checkbox", { name: `Select ${key}` });
}

/** The key of the List's row that holds the focus, else null. */
function focusedRow(): string | null {
  return (
    document.activeElement?.closest("[data-issue-row]")?.getAttribute("data-issue-row") ?? null
  );
}

/** The List with Take out of epic's writes held over two marked rows (`holdTakeOut`). */
interface HeldTakeOut {
  /** The row above the two marked, which the action keeps. */
  readonly before: string;
  /** The upper of the two marked rows, marked last. */
  readonly last: string;
  /** Lets every held write through, and waits until the list read after them has taken the two
   *  rows out of the view, where the List's filter takes them out of it. A second call lets
   *  nothing more through. */
  readonly letGo: () => Promise<void>;
  /** Every focus the page asks for and every element it scrolls into view, from before the
   *  press (`watchMoves`). */
  readonly moves: { readonly focused: readonly FocusMove[]; readonly scrolled: readonly Element[] };
  /** The row after the two, which stands at their place once they have gone. */
  readonly next: string;
  /** The lower of the two marked rows. */
  readonly other: string;
}

/** The List under its Epic filter, deep in the epic's twenty issues, laid out 100 px a row with
 *  the tenth at the window's top, as a reader deep in it sees it; two adjacent rows marked, the
 *  lower first, and the bar's Take out of epic pressed with Enter, each of its writes held until
 *  `letGo`. The List names the two rows leaving from that press, and the bar stays up over them
 *  while the writes are out. With `filtered` false the List shows every issue, so the rows the
 *  action takes out of the epic stay listed; with `queued` every issue is in Legion's queue, so
 *  each row draws a Start next of its own, which the action holds while it runs. */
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
  // Each write, by its issue, held until `letGo`: then the listing holds that issue out of the
  // epic, and the write answers.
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

/** `holdTakeOut`, and both marks then unticked by a click that leaves the focus where it was, on
 *  the bar's Take out of epic, as WebKit's does: the bar goes with the focus, and its hand-off
 *  parks the focus on the checkbox of the row marked last, which the action is taking away, and
 *  owes its landing until the two rows have gone. */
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

/** What the reader does over the List while its writes are held. */
type ListReader = (user: UserEvent, held: HeldTakeOut) => Promise<void>;

// The selection bar's hand-off over the project List, one rule at a time, each act of the reader's
// sent as an engine sends it (`useLastMarkedPlace`'s doc states each rule). Take out of epic under
// the Epic filter takes the marked rows out of the view once its writes and the read after them
// land, and its writes are held here, so the rows stay listed and named leaving for as long as a
// case needs. The two rows marked are the upper, marked last, and the lower, and the row after
// them is the one at their place once they have gone.
describe("the selection bar's hand-off over the List, by each rule and each kind of the reader's act", () => {
  // Owed, parked: the bar goes while the press's rows are still listed, so no place is the place
  // yet. The focus its going dropped onto the body is parked on the checkbox of the row marked
  // last, which the reader can see, with no scroll, and nothing else is focused until the rows go.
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

  // Landed: once the press's rows have gone and the foot's pass has run, the landing is made
  // once, on the checkbox of the row now at the place of the row marked last, with no scroll.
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

  // Handed on: a move of the page's own, made after the landing was owed, to a control that
  // stays, ends the landing unmade: the focus stays where the page put it once the rows go.
  test("Handed on: the page's own move of the focus to a row that stays, while the landing is owed, ends it unmade", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    act(() => listMark(held.before).focus());
    await held.letGo();
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${held.before}`);
  });

  // The act's end stands: with no Epic filter the rows the action takes out of the epic stay
  // listed. The reader's wheel over the parked checkbox is read while its row is named leaving,
  // so the landing is owed again with that row; once no row is named leaving that row is still
  // listed with the focus in it, so it did not go: nothing lands, and nothing is focused again.
  test("the act's end stands: a wheel over the parked checkbox of a row the action then keeps listed lands nothing once no row is named leaving", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user, false);
    act(() => {
      listMark(held.last).dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    });
    await act(afterTask);
    const from = held.moves.focused.length;
    await held.letGo();
    // The action is over once it lets its controls go, after the read that draws its change.
    await waitFor(() => expect(listMark(held.last).closest("tr")?.dataset.moved).toBe("true"));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(focusedName()).toBe(`Select ${held.last}`);
    expect(held.moves.focused.slice(from).map((move) => move.target.tagName)).toEqual([]);
  });

  // A dialog the bar opened: the bar's Move to epic asks its question in a dialog, outside the
  // bar, and the press that confirms it - Enter on its confirm here, a key with its own keyup -
  // counts as a press in the bar, so the bar's going once the action's read settles is the
  // reader's doing, and its hand-off lands at the place of the row marked last. Its Cancel and
  // Escape count for nothing (`in the bar's Move to epic question leaves the focus on the bar's
  // Move`, above).
  test("a dialog the bar opened: Enter on the Move to epic question's confirm counts as a press in the bar, and the focus lands on the row now at the marked rows' place", async () => {
    const user = userEvent.setup();
    const { asked, issues, last, listing, marked, next, sent } = await askedToMoveIntoWork(user);
    const reread = Promise.withResolvers<IssueSummary[]>();
    const reads = listing.mock.calls.length;
    listing.mockImplementation(() => reread.promise);
    act(() => within(asked).getByRole("button", { name: "Move into work too" }).focus());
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

  // The landing keeps the box's own scroll padding: the List's box keeps 64 px at its top
  // (`DataTable`), under its 60 px sticky head. The row now at the marked rows' place has its
  // checkbox from 50 to 64 px down the box, partly under the head, so the landing scrolls it by
  // the least distance that brings it below the larger of the head's bottom and that padding: 14
  // px, to 64, not 10, to the head's bottom.
  test("the landing keeps the box's own scroll padding: the checkbox now at the marked rows' place, partly under the sticky head, is scrolled to the box's 64 px padding by the least distance", async () => {
    const user = userEvent.setup();
    const held = await holdTakeOut(user);
    // Both marks unticked by clicks that leave the focus on the checkbox of the row marked last.
    await user.click(listMark(held.other));
    await user.click(listMark(held.last));
    await waitFor(() => expect(screen.queryByRole("toolbar")).not.toBeInTheDocument());
    const box = tableBox();
    if (box === null) throw new Error("The List drew no scroll box");
    const cell = listMark("every row on this page").closest("th");
    if (cell === null) throw new Error("The List drew no header cell for its Select column");
    const landing = listMark(held.next);
    let markTop = 50;
    // Each of the three is drawn in a box of its own, given on the element itself: the rows'
    // boxes are a spy on every element's (`layRowsOut`), and a spy on one element's method that
    // spy already stands in for would change it for every element.
    const drawn: readonly (readonly [Element, () => DOMRect])[] = [
      [box, () => new DOMRect(0, 0, 1000, 600)],
      // The head's cells stick to the box's top, the Select column's first, 60 px tall.
      [cell, () => new DOMRect(0, 0, 44, 60)],
      [landing, () => new DOMRect(12, markTop, 14, 14)],
    ];
    for (const [element, rect] of drawn) {
      Object.defineProperty(element, "getBoundingClientRect", { configurable: true, value: rect });
      restores.push(() => Reflect.deleteProperty(element, "getBoundingClientRect"));
    }
    // The box clips what overflows it, as its `overflow-auto` makes it do in a browser.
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

  // A press on a control the bar's running action holds in a marked row counts as the bar's:
  // Take out of epic's writes hold every row's Start next, and a click on a marked row's one, as
  // WebKit's puts the focus on the row around it, takes nothing but the hold. The bar's press
  // stays the cause, and once the writes land and the bar goes with the two rows, the focus lands
  // at their place.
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

  // Cancelled: the reader's own act ends what is owed, and is read once the page has answered it.
  // Where it leaves the focus in a row named leaving - the parked checkbox, or the other marked
  // row a key moved it to - or on the body because the control it was on went with its row, the
  // landing stays owed, and is made on the row at the marked rows' place once they have gone.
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

  // The same rule's other side: an act that leaves the focus on the body by the reader's own doing
  // - a press on a blank part of the page - ends what is owed, and so does an act whose wait a
  // window blur ended unread: nothing lands once the rows go, and the focus is on the body.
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

  // When the act is read: each act is read once the page has answered it, and nothing lands
  // between the act and that read. Here the press's rows go before the read is due, which drops
  // the focus onto the body from the control the act left it on: nothing lands until the read,
  // and the read, finding that control gone with its row, makes the landing.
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

  // A key pressed with Meta is read a task after its keydown, since macOS sends no keyup for a
  // key released while Meta is held: ⌘C on the parked checkbox, its keyup never coming, leaves
  // the focus in the leaving row, so the landing is owed again and made once the rows go.
  test("When the act is read: ⌘C, whose keyup never comes, is read a task after its keydown, and the landing is made once the rows go", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    metaKeyDown(listMark(held.last), "c", "KeyC");
    await act(afterTask);
    await held.letGo();
    await waitFor(() => expect(focusedName()).toBe(`Select ${held.next}`));
  });

  // A modifier pressed alone is no act: Shift held on the parked checkbox ends nothing, so the
  // rows that go while it is held are landed at once, before its keyup.
  test("When the act is read: Shift held alone is no act, and the rows that go while it is held are landed at once", async () => {
    const user = userEvent.setup();
    const held = await owedTakeOut(user);
    await user.keyboard("{Shift>}");
    await held.letGo();
    await waitFor(() => expect(focusedName()).toBe(`Select ${held.next}`));
    await user.keyboard("{/Shift}");
  });

  // A wheel is read one task after it, once the page has answered it: here the focus leaves the
  // parked checkbox for the body in the wheel's own task, as the reader's own doing, so the read
  // finds it there with the checkbox still in the page, and nothing is owed. A read in the wheel's
  // own dispatch would find the focus in the leaving row and owe the landing again.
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

  // A window blur ends a press's wait unread: the press ended what was owed, and its pointerup
  // after the blur reads nothing, so the rows' going lands nothing.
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

  // Remembered: while the bar is up and nothing is owed, a focus in a row named leaving is
  // remembered from the focus events. The writes land, and the read after them takes the two rows
  // away, the focus with them onto the body, and then the bar: the remembered control has left
  // the page, so the bar's going owes the landing, made at the marked rows' place.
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

  // While no landing of the bar's is owed, the table's own hand-off answers a focus a row took
  // with it under a press on a marked row's mark, as it always has (`yieldMarkPressTo`): nothing
  // of the bar's is out, the reader unticks the row marked last by a click, the bar staying over
  // the other mark, and within the frame and the task that click keeps its press live for, a live
  // update takes that row off the list. The focus goes where the table's hand-off hands it, back
  // from the row's place to the Priority of the row before it, and not to the body.
  test("with no landing of the bar's owed, a click on a marked row's mark whose row a live update then takes away hands the focus on by the table's own hand-off", async () => {
    const user = userEvent.setup();
    const rows = Array.from({ length: 6 }, (_, index) => issue(`CORE-${index + 2}`));
    const { client } = table(rows, "?nofilter=1", { inMain: true });
    await screen.findByRole("checkbox", { name: "Select CORE-7" });
    const order = drawnRows().map((row) => row.getAttribute("data-issue-row") ?? "");
    const [before = "", last = "", other = ""] = order.slice(1, 4);
    await user.click(listMark(other));
    await user.click(listMark(last));
    // The live update: the listing no longer holds the row marked last.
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

// When a write sent again by Finish is refused or stopped, its row stops being named as leaving.
// Here a refused Start next keeps CORE-2 marked, then Finish sends the rank write again and it
// stops. Finish is still waiting for the list read, but unticking CORE-2 while the bar holds focus
// lands on its checkbox without leaving a landing owed: a wheel then moves no focus.
test("a write Finish sends again that is stopped ends its issue's name at once, so the bar's going lands on the issue marked last and owes nothing", async () => {
  const user = userEvent.setup();
  const rows = [
    issue("CORE-2", { labels: ["legion"], rank: "b" }),
    issue("CORE-3", { labels: ["legion"], rank: "a" }),
  ];
  // The first rank write is refused, and the one Finish sends again is stopped.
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
  // The list read after the Finish, held: the Finish is out until it answers.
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

// A notice's button that takes the notice away hands the focus on, never to the page's body: to
// the control now at its place among the List's notices, else the one before it, else, by the
// List's own walk back over the main content, to the toolbar's nearest control before the notices
// that takes no typed text, the View menu, and never into the search box.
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
    // On the backlog: the parent-status rule needs no epic in work, so the create is the action's
    // first write.
    table([issue("CORE-1", { status: "backlog" })], "", { inMain: true });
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
      // The write the press sent lands, and the focus stays where it went.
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

/** The List drawn in the shell's main content with two notices under its toolbar: the interrupted
 *  action's first, with Finish and Dismiss, and the unanswered epic's after it, with Dismiss. A New
 *  epic from CORE-1 whose create Dispatch made and lost its answer to draws both, since it leaves
 *  the action to be finished. */
async function twoNotices(user: UserEvent) {
  const create = spyOn(api, "createIssue").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  restores.push(() => create.mockRestore());
  const named = nameTheEpic(user, "Made once");
  // On the backlog: the rule needs no epic in work, so the create is the action's first write.
  const { client } = table([issue("CORE-1", { status: "backlog" })], "", { inMain: true });
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await named;
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  const unanswered = await screen.findByTestId("landed-without-answer");
  return { client, recovery, unanswered };
}

// Each notice under the List's toolbar is a container of its own for the List's hand-off: a
// control a commit takes out of a notice that stays hands the focus on inside that notice, by the
// place rule, and never to the control of the next notice, which a walk over the notices together
// finds at the lost control's place. No notice of the List takes one of its controls away while it
// stays, so the case takes the interrupted action's Dismiss out of the page itself, after the
// reader's Enter on it armed the hand-off and while what answers that press is held out, and the
// List then draws again with a new read of the reader's read state, as it would draw a notice that
// dropped that control. The control left at its place in that notice is none, so the focus goes to
// the one before it, Finish.
test("a control taken out of a notice that stays hands the focus to the one before it in that notice, never to the next notice's", async () => {
  const user = userEvent.setup();
  const { client, recovery, unanswered } = await twoNotices(user);
  const dismiss = within(recovery).getByRole("button", { name: "Dismiss" });
  act(() => dismiss.focus());
  // The reader's Enter arms the hand-off at the List's section before the button's click would
  // run; what answers it is held out from there.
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

// The interrupted action's notice goes with the reader's Enter on its Dismiss, while the unanswered
// epic's notice after it stays. The notice that went holds no control left, so the List's
// hand-off walks back over the main content from where it stood (`walkBackInRegion`), by the place
// rule: the control now at that place is the unanswered epic's Dismiss, which stands in no row, as
// the lost Dismiss stood in none, so it takes the focus, and no control before the place does.
test("a notice that goes while the next one stays walks the focus back from where it stood, to the next notice's Dismiss now at its place", async () => {
  const user = userEvent.setup();
  const { recovery, unanswered } = await twoNotices(user);
  act(() => within(recovery).getByRole("button", { name: "Dismiss" }).focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(recovery.isConnected).toBe(false));
  expect(unanswered.isConnected).toBe(true);
  await waitFor(() => expect(focusedName()).toBe("Dismiss"));
  expect(unanswered.contains(document.activeElement)).toBe(true);
  // A frame and two tasks on, the focus is still there.
  await afterFrameAndTasks();
  expect(unanswered.contains(document.activeElement)).toBe(true);
});

// The sentence a merge posted is kept with the record, so a target renamed or closed before Finish
// cannot make the resume post a second one.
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

// A parent this reader cannot read costs its own rows their epic, and nothing else.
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

// A page never ends with a heading whose rows all start on the next one, and a heading that shows
// part of its group says how much of it is here.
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
  // No heading stands last, and none is followed straight by another heading.
  const isHeading = (row: Element | undefined) =>
    row !== undefined && row.querySelector("td[colspan]") !== null;
  expect(isHeading(rows.at(-1))).toBe(false);
  for (const [index, row] of rows.entries())
    if (isHeading(row)) expect(isHeading(rows[index + 1])).toBe(false);
  if (expected === "Epic two") expect(headings().join(" | ")).not.toContain(expected);
  else expect(headings().join(" | ")).toContain(expected);
});

// The steps of a start-next are known before the first write, so the store is written once. Three
// issues move up, because with one a record written once per issue is the same two writes.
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
  // The notice follows the last rank write and the record's dismissal, so no write of the
  // action lands after it.
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain("3 issues now start next")
  );
  expect(send).toHaveBeenCalledTimes(3);
  const records = written.filter((value) => value.includes('"kind":"startNext"'));
  // One write to begin the action and one for its whole batch of keys, not one per issue.
  expect(records.length).toBe(2);
});

// A record a tab left behind a day ago is not this reader's unfinished work.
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

// A refused write the reader retried in Pending changes answers no second retry, and Finish must
// not sit waiting for an outcome that will never come.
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
  // The reader retries it themselves, so Finish finds a write already on its way.
  act(() => {
    writesOf(client).retry(refused.id);
  });
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
  await waitFor(() =>
    expect(screen.queryByRole("region", { name: "Interrupted table action" })).toBeNull()
  );
});

// A collapsed group keeps its heading however few of its rows the page holds: the heading is
// the only way back to them.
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
  // The heading is still there, and still reads the group's own count.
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
  // Where the reader has scrolled to: nothing of the page's own left the box here.
  box.scrollTop = 400;
  expect(thePageLeftItThere(box)).toBe(false);

  // Clearing the filters lists different issues, so the list starts again at its own top. That
  // is the page moving what it draws, written through the one call that records it
  // (`putTheBoxAt`, `features/doc/readers-place.ts`), so a landing correction watching the same
  // box goes on watching rather than reading the list's own scroll as the reader taking it over
  // (`refocus-when-settled.ts`).
  await user.click(screen.getByRole("button", { name: "Clear filters" }));

  await waitFor(() => expect(box.scrollTop).toBe(0));
  expect(thePageLeftItThere(box)).toBe(true);

  // The reader scrolls the list themselves, and the box stands where the page did not leave it.
  box.scrollTop = 250;
  expect(thePageLeftItThere(box)).toBe(false);
});

/** The issue keys the table is listing, in the order the rows stand in. */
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

/** A pick from CORE-1's own Priority in the List sorted by priority that sorts CORE-1 last, past
 *  the forty rows at P2: Unset, which sorts as no priority, or P3, and how its write ends, by what
 *  draws CORE-1 there. */
const sortedPicks = (["Unset", "P3"] as const).flatMap((picked) =>
  (
    [
      ["lands with Dispatch's answer", "answer"],
      ["lands with no answer, drawn by the read the landing starts", "unanswered"],
      ["may have been made, drawn by the read after it", "stopped"],
    ] as const
  ).map(([words, ending]) => [picked, words, ending] as const)
);

// Sorted by priority, CORE-1 at its own P1 heads the List, and the pick sorts it past the forty
// rows at P2, out of the window the table draws: P3 as the pick is shown, Unset as what draws it
// lands. The focus follows the row: the table scrolls to it and its own Priority trigger takes the
// focus, not the trigger now at its old place and not the body. The box holds `scrollTo` as a
// browser's smooth scroll does, so the row is drawn once the case scrolls the box where the table
// asked.
test.each(sortedPicks)(
  "in the List sorted by priority, a pick of %s on the first row that %s hands the focus to that row's own Priority trigger past the drawn window",
  async (picked, _ending, ending) => {
    sizeVirtualRows();
    jest.useFakeTimers();
    try {
      const save = Promise.withResolvers<Issue>();
      // A write the reader stops is tried until then: each attempt here fails.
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
      // happy-dom lays nothing out: the box scrolls as far as its 41 rows of 64 px reach.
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
      act(() => priority("CORE-1").focus());
      await user.keyboard("{Enter}");
      await user.keyboard(picked);
      await user.keyboard("{Enter}");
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
      // The box's end, where CORE-1 now stands last: the table asks the box to scroll there.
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

test("a scoped table lists the issues the server answers for the priority, over every project, its first page while its whole read is out", async () => {
  const { listing, pages } = table(
    [
      issue("CORE-1"),
      issue("CORE-2", { advances: [{ id: "PRI-7", inherited: false }] }),
      issue("OPS-3", { advances: [{ id: "PRI-7", inherited: true }] }),
    ],
    "",
    // The app's own query client, so the reads counted below are the ones the page sends.
    { client: appQueryClient() },
    // A scoped table that names no layout, the fallback: the priority's own listing, no project
    // and the priorities' titles. `PriorityPage` passes the same with a layout and key of its own
    // (`priority-page-work`).
    {
      listing: { advances: "PRI-7" },
      priorityTitles: new Map([["PRI-7", "Ship it"]]),
      stateKey: "w",
    }
  );
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  expect(listedKeys().sort()).toEqual(["CORE-2", "OPS-3"]);
  expect(screen.queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull();
  // The narrowing is the server's, and it names no project: a priority belongs to none. The
  // priority's work is read as its first page, in the server's order, and exactly one whole read
  // of the same open listing beside it.
  expect(pages.mock.calls.map(([options]) => options)).toEqual([
    { advances: ["PRI-7"], open: true, limit: 200, offset: 0 },
  ]);
  expect(listing.mock.calls.map(([options]) => options)).toEqual([
    { advances: ["PRI-7"], open: true },
  ]);
  // The table is named for what it lists rather than for a project it does not stand on.
  expect(screen.getByRole("table", { name: "Priority issues table" })).toBeDefined();
  expect(screen.queryByRole("table", { name: "Project issues table" })).toBeNull();
  // The fallback's one stored layout, shared by every scoped table that names no layout, under
  // no key that names a priority; `PriorityPage` keeps its own key (`priority-page-work`). It has
  // Project and Advances, both hidden until the reader shows them, and no Moved there or Reason,
  // since its listing asks for no move.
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
  // The selection is of two projects, so no epic could hold it and none is offered; what each
  // issue can be written one at a time still is.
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
  // The project page passes no stateKey, so the address it publishes is the bare one.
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
  // Named as every other chip of the row is, and wearing the selected fill they wear.
  const chip = screen.getByRole("button", { name: "Remove Showing: Finished last week filter" });
  expect(chip).toHaveAttribute("aria-pressed", "true");
  expect(chip.textContent).toContain("Finished last week");
  expect(chip.textContent).toContain("2 of 2 issues");
  await user.click(chip);
  await waitFor(() => expect(listedKeys().sort()).toEqual(["CORE-1", "CORE-2", "CORE-3"]));
  expect(screen.getByTestId("route-search").textContent).not.toContain("only=");
  expect(screen.queryByRole("button", { name: /^Remove Showing: / })).toBeNull();
});

// The toolbar is drawn while the issues load and after their read fails, so the chip counts what
// it shows only once the table holds every row it waits on: a count of the empty listing, or of
// the open issues alone while the closed ones are out, would read as picked issues that are not
// there.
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
  // The open issues are in and the closed ones still out. One picked issue is closed, so a count
  // now would say one of two.
  open.resolve([issue("CORE-1"), issue("CORE-2")]);
  await screen.findByText("Loading closed issues…");
  expect(count()).toBeUndefined();
  full.resolve([issue("CORE-1"), issue("CORE-2"), issue("CORE-3", { status: "done" })]);
  await waitFor(() => expect(count()).toBe("2 of 2 issues"));
  view.unmount();

  // A read that fails leaves the chip naming its narrowing beside the error, with no count.
  const failing = Promise.withResolvers<IssueSummary[]>();
  table([], picked, {
    full: Promise.withResolvers<IssueSummary[]>().promise,
    open: failing.promise,
  });
  failing.reject(new Error("the listing is down"));
  expect(await screen.findByRole("button", { name: "Retry loading issues" })).toBeDefined();
  expect(count()).toBeUndefined();
});

// Every narrowing that is on is visible and removable from the control row, whatever set it. A
// column filter is set on that column's header, and the reader may hide the column with the columns
// menu - which leaves the filter narrowing the list with no header to show it - so the row draws a
// chip for it either way.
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
  // One chip for the one narrowing, in the words the Board gives `?label=` too, since both
  // views read that parameter.
  const chip = () => screen.getByRole("button", { name: "Remove Label: frontend filter" });
  expect(screen.getAllByRole("button", { name: /^Remove .* filter$/ }).length).toBe(1);
  expect(chip()).toBeDefined();
  expect(screen.getByRole("button", { name: "Filter · 1" })).toBeDefined();

  // Hidden, the column takes its header and its filter control off the page; the chip is then
  // the one place the narrowing shows, and it still takes it off.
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

// The statuses the List opens with are no narrowing of the reader's: a link leaves them out and
// Clear filters goes back to them, so they draw no chip. A status the reader picked does, and
// taking that chip off goes back to the open statuses rather than asking the server for every
// closed issue in the project.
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
  // The press starts a read, and every read after it asks for the open issues alone.
  await waitFor(() => expect(listing.mock.calls.length).toBeGreaterThan(reads));
  expect(listing.mock.calls.slice(reads).filter(([options]) => options?.open !== true)).toEqual([]);
});

// The listing columns exist only where they mean something: a project's own table would name its
// own project on every row, it is given no priority's title, and its listing carries no move, so
// it neither shows nor offers any of the four.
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
  // Nor does it show Updated, which the fault lists open with shown: a project's table opens
  // with it hidden, as it always has.
  expect(headers.some((text) => text.startsWith("Updated"))).toBe(false);
  await user.click(screen.getByRole("button", { name: "Columns" }));
  expect(screen.getByRole("checkbox", { name: "Updated" })).not.toBeChecked();
  for (const name of ["Project", "Advances", "Moved there", "Reason"])
    expect(screen.queryByRole("checkbox", { name })).toBeNull();
});

// The work under one priority is every project's, so its table offers the Project column; given
// the priorities' titles it offers Advances, which names each by its place in the order and its
// title; and its listing asks for no move, so it never offers Moved there, nor Reason, which says
// why a move was made. Both open hidden, for the reader to show.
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
  // A listing column names a row's value and does not sort, filter or group by it: the
  // address keeps only the registry's columns (`issues-table-model.ts`).
  expect(within(list).queryByRole("button", { name: "Filter Project" })).toBeNull();
  const row = within(list).getByRole("row", { name: "CORE-1 Work CORE-1" });
  const cells = within(row).getAllByRole("cell");
  expect(cells[headers().indexOf("Project")]?.textContent).toBe("CORE");
  // Each priority is a chip reading its place in the order and then its title, whole, in one link
  // to its page, its title in its name and its tooltip; one the issue inherits from an issue
  // above says so in both.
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

// Without the titles a priority's work table has no Advances column: it could name each
// priority only by its id, which is no name to a reader.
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

// A fault list names the statuses it holds, and the server answers every row of it in one read:
// even a Status filter that picks Done reads no closed issue beside it.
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

// New epic, Move to epic and Merge keep each parent's status in line with its children's. Moving an
// issue in work under an epic that is not in work, or any open issue under a done epic, first asks
// to move the epic into work, listing each change that makes. A yes sends that status change, then
// the action's own writes. A Cancel writes nothing.

/** An epic as Dispatch answers it, at `status`. */
function epicIssue(key: string, title: string, status: string): Issue {
  return {
    ...savedIssue(key),
    closed_at: status === "done" ? "2026-09-10T00:00:00Z" : null,
    labels: ["epic"],
    status,
    title,
  };
}

/** One write an epic action sent: the route it took, the issue it names, and its body. */
type EpicWrite = readonly [
  route: "create" | "message" | "PATCH" | "status-change",
  key: string,
  body: unknown,
];

/** Answers each merge reason an action posts, and lists it in `sent`. */
function answerMergeReasons(sent: EpicWrite[]) {
  answerRoute<(key: string, body: unknown) => Promise<unknown>>(
    "POST",
    "/api/v1/issues/*/messages"
  ).mockImplementation(async (key, body) => {
    sent.push(["message", key, body]);
    return {};
  });
}

/**
 * Answers every write an epic action can make, and lists each in the order the page sent it: a
 * create (the epic CORE-10), each request of the status-change route (a dry run answers the epic
 * it names as `epics` holds it, and a change moves that epic into work), each issue `PATCH`, and
 * each merge reason.
 */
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

const intoWorkDryRun = { dry_run: true, include_parent: true, status: "in_progress" };
const intoWork = { include_parent: true, status: "in_progress" };

/** Selects `key` and presses Move with the epic titled `epic` picked in the selection bar's list,
 *  which names each epic by its title. */
async function moveToEpic(user: UserEvent, key: string, epic: string) {
  await user.click(await screen.findByRole("checkbox", { name: `Select ${key}` }));
  await pick(user, "Move to epic", epic);
  await user.click(screen.getByRole("button", { name: "Move" }));
}

/** Selects `key` and makes a new epic named `title` of it from the selection bar. */
async function newEpicOf(user: UserEvent, key: string, title: string) {
  await user.click(await screen.findByRole("checkbox", { name: `Select ${key}` }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  await nameTheEpic(user, title);
}

/** Presses Merge… for the epic `source` into the epic titled `target`, from the source's heading:
 *  its list names each epic by its title. */
async function mergeInto(user: UserEvent, source: string, target: string) {
  const link = await screen.findByRole("link", { name: new RegExp(`^${source} · `) });
  const heading = link.closest("tr");
  if (!heading) throw new Error(`The epic ${source} has no heading row`);
  await user.click(within(heading).getByRole("button", { name: "Epic actions ▾" }));
  await pick(user, "Merge into another epic", target);
  await user.click(screen.getByRole("button", { name: "Merge…" }));
}

/** What the table says once an action ends. */
async function noticeOnceDone(text: string) {
  await waitFor(() =>
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).getByRole("status").textContent
    ).toContain(text)
  );
}

test("Move to epic of an issue in work to an epic on the backlog asks, and on yes moves the epic into work before the issue", async () => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([epicIssue("CORE-9", "Platform", "backlog")]);
  table([
    issue("CORE-1", { status: "in_progress" }),
    issue("CORE-9", { labels: ["epic"], status: "backlog", title: "Platform" }),
  ]);
  await moveToEpic(user, "CORE-1", "Platform");
  const dialog = await screen.findByRole("dialog", { name: "Move CORE-9 into work too?" });
  expect(dialog.textContent).toContain(
    "CORE-1 “Work CORE-1” is in work, and the epic CORE-9 “Platform” is not. An epic stays in work while an issue under it is in work. Before the move, Dispatch makes these changes:"
  );
  expect(within(dialog).getByRole("list", { name: "Changes" }).textContent).toBe(
    "CORE-9 “Platform” moves to In progress"
  );
  expect(sent).toEqual([["status-change", "CORE-9", intoWorkDryRun]]);
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Moved CORE-1 “Work CORE-1” to the epic “Platform”.");
  expect(sent).toEqual([
    ["status-change", "CORE-9", intoWorkDryRun],
    ["status-change", "CORE-9", intoWork],
    ["PATCH", "CORE-1", { parent: "CORE-9" }],
  ]);
});

test("New epic over an issue in work asks before its create, and on yes makes the epic, moves it into work, then the issue", async () => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([epicIssue("CORE-10", "Platform", "triage")]);
  table([issue("CORE-1", { status: "in_progress" })]);
  await newEpicOf(user, "CORE-1", "Platform");
  const dialog = await screen.findByRole("dialog", { name: "Move “Platform” into work too?" });
  expect(dialog.textContent).toContain(
    "CORE-1 “Work CORE-1” is in work, and a new epic is not. An epic stays in work while an issue under it is in work. Dispatch makes the epic and then makes this change:"
  );
  expect(within(dialog).getByRole("list", { name: "Changes" }).textContent).toBe(
    "“Platform” moves to In progress"
  );
  // A new epic is no issue yet, so the question needs no dry run.
  expect(sent).toEqual([]);
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Made the epic “Platform” from CORE-1 “Work CORE-1”.");
  expect(sent).toEqual([
    ["create", "CORE-10", { labels: ["epic"], project: "CORE", title: "Platform" }],
    ["status-change", "CORE-10", intoWork],
    ["PATCH", "CORE-1", { parent: "CORE-10" }],
  ]);
});

test("Merge of an epic holding an issue in work into an epic on the backlog asks once, and on yes moves the target into work before the merge's writes", async () => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([epicIssue("CORE-2", "Target", "backlog")]);
  table(
    [
      issue("CORE-1", { labels: ["epic"], status: "in_progress", title: "Source" }),
      issue("CORE-2", { labels: ["epic"], status: "backlog", title: "Target" }),
      issue("CORE-3", { parent: "CORE-1", status: "in_progress" }),
    ],
    "?group=epic"
  );
  await mergeInto(user, "CORE-1", "Target");
  // The one question says what the merge does, and what it changes first.
  const dialog = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  expect(dialog.textContent).toContain(
    "1 open issue moves from CORE-1 “Source” to CORE-2 “Target”, and CORE-1 closes as done. CORE-3 “Work CORE-3” is in work, and the epic CORE-2 “Target” is not."
  );
  expect(screen.queryByRole("dialog", { name: "Merge this epic?" })).toBeNull();
  expect(sent).toEqual([["status-change", "CORE-2", intoWorkDryRun]]);
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Merged “Source” into “Target”.");
  expect(sent).toEqual([
    ["status-change", "CORE-2", intoWorkDryRun],
    ["status-change", "CORE-2", intoWork],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
});

/** One epic action of a table of cases: what the table lists, at which address, how the action
 *  is driven, and the writes it has sent once it is done. */
interface EpicActionCase {
  readonly action: string;
  readonly rows: () => IssueSummary[];
  readonly search: string;
  readonly run: (user: UserEvent) => Promise<void>;
  readonly sent: EpicWrite[];
}

/** Each epic action over an issue in work, driven up to the question it asks (`question`), with
 *  the one write it has sent by then: the dry run, or none for a new epic, which is no issue yet. */
const askingActions: (EpicActionCase & { readonly question: string })[] = [
  {
    action: "Move to epic",
    rows: () => [
      issue("CORE-1", { status: "in_progress" }),
      issue("CORE-9", { labels: ["epic"], status: "backlog", title: "Platform" }),
    ],
    search: "",
    run: (user: UserEvent) => moveToEpic(user, "CORE-1", "Platform"),
    question: "Move CORE-9 into work too?",
    sent: [["status-change", "CORE-9", intoWorkDryRun]],
  },
  {
    action: "New epic",
    rows: () => [issue("CORE-1", { status: "in_progress" })],
    search: "",
    run: (user: UserEvent) => newEpicOf(user, "CORE-1", "Platform"),
    question: "Move “Platform” into work too?",
    sent: [],
  },
  {
    action: "Merge",
    rows: () => [
      issue("CORE-1", { labels: ["epic"], status: "in_progress", title: "Source" }),
      issue("CORE-2", { labels: ["epic"], status: "backlog", title: "Target" }),
      issue("CORE-3", { parent: "CORE-1", status: "in_progress" }),
    ],
    search: "?group=epic",
    run: (user: UserEvent) => mergeInto(user, "CORE-1", "Target"),
    question: "Move CORE-2 into work too?",
    sent: [["status-change", "CORE-2", intoWorkDryRun]],
  },
];

test.each(askingActions)("$action's question, cancelled, writes nothing", async (action) => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([
    epicIssue("CORE-2", "Target", "backlog"),
    epicIssue("CORE-9", "Platform", "backlog"),
    epicIssue("CORE-10", "Platform", "triage"),
  ]);
  table(action.rows(), action.search);
  await action.run(user);
  const dialog = await screen.findByRole("dialog", { name: action.question });
  await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
  expect(screen.queryByRole("dialog")).toBeNull();
  // Nothing was written: the dry run, where the action sends one, is its one request.
  expect(sent).toEqual(action.sent);
  expect(
    within(screen.getByRole("region", { name: "Project issues" })).queryByRole("status")
  ).toBeNull();
});

/** Each epic action over issues none of which is in work, which asks nothing, and the writes it
 *  makes as it did before the rule. */
const quietActions: (EpicActionCase & { readonly said: string })[] = [
  {
    action: "Move to epic",
    rows: () => [
      issue("CORE-1", { status: "backlog" }),
      issue("CORE-9", { labels: ["epic"], status: "backlog", title: "Platform" }),
    ],
    search: "",
    run: (user: UserEvent) => moveToEpic(user, "CORE-1", "Platform"),
    said: "Moved CORE-1 “Work CORE-1” to the epic “Platform”.",
    sent: [["PATCH", "CORE-1", { parent: "CORE-9" }]],
  },
  {
    action: "New epic",
    rows: () => [issue("CORE-1", { status: "backlog" })],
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
      issue("CORE-3", { parent: "CORE-1", status: "backlog" }),
    ],
    search: "?group=epic",
    // A merge closes an issue, so it still asks its own question.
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

test.each(quietActions)("$action with no issue in work sends no dry run", async (action) => {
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
});

// An epic that closes once the reader picked it: the open listing (the default view) leaves it
// out, so the page cannot tell its status and asks Dispatch, while a listing of every issue reads it
// done. Either way the move asks to reopen it, with no issue in work.
test.each([
  ["the open listing", ""],
  ["every issue", "?nofilter=1"],
])(
  "Move to epic into an epic closed since it was picked asks to reopen it, over %s",
  async (_listing, search) => {
    const user = userEvent.setup();
    const sent = answerEpicWrites([epicIssue("CORE-9", "Platform", "done")]);
    // The listing answers from this array, so the epic's close below reaches the table's next read.
    const rows = [
      issue("CORE-1", { status: "backlog" }),
      issue("CORE-9", { labels: ["epic"], status: "backlog", title: "Platform" }),
    ];
    const { client } = table(rows, search);
    await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
    const trigger = screen.getByRole("button", { name: pickNamed("Move to epic") });
    await pick(user, "Move to epic", "Platform");
    // The closed picker may end the epic's title in an ellipsis, so its whole title is the title.
    expect(within(trigger).getByText("Platform")).toHaveAttribute("title", "Platform");
    // The epic closes while it is picked, and the list offers it no more.
    rows[1] = issue("CORE-9", { labels: ["epic"], status: "done", title: "Platform" });
    await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
    await user.click(trigger);
    await waitFor(() => expect(screen.queryByRole("option", { name: "Platform" })).toBeNull());
    await user.keyboard("{Escape}");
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
      ["status-change", "CORE-9", intoWorkDryRun],
      ["status-change", "CORE-9", intoWork],
      ["PATCH", "CORE-1", { parent: "CORE-9" }],
    ]);
  }
);

// An action a reload cut off, finished later: the epic it moves issues under may have left work or
// closed meanwhile. Finish asks the action's own question before it moves a not-in-work epic into
// work, and a Cancel writes nothing; it refuses a closed one, as it never reopens an epic unasked.

/** A New epic a reload cut off after its create, with CORE-1 still to adopt into CORE-9. */
const madeEpic = {
  id: "made",
  kind: "newEpic",
  project: "CORE",
  keys: ["CORE-1"],
  target: "CORE-9",
  writes: {},
};

/** A merge of CORE-1 into CORE-2 a reload cut off once it began, before any of its writes. */
const mergeBegun = {
  id: "merging",
  kind: "merge",
  project: "CORE",
  keys: ["CORE-3"],
  source: "CORE-1",
  target: "CORE-2",
  writes: {},
};

/** The table `mergeBegun` stopped on: the source in work, its issue CORE-3 in work, and the target
 *  at `status` now. */
function mergeRows(status: string): IssueSummary[] {
  return [
    issue("CORE-1", { labels: ["epic"], status: "in_progress", title: "Source" }),
    issue("CORE-2", { labels: ["epic"], status, title: "Target" }),
    issue("CORE-3", { parent: "CORE-1", status: "in_progress" }),
  ];
}

/** Stores `action` as the table's interrupted action, as a reload finds it. */
function interruptedBy(action: object) {
  localStorage.setItem("dispatch.project-table.CORE", JSON.stringify({ action }));
}

/** Presses Finish on the interrupted action. */
async function pressFinish(user: UserEvent) {
  const recovery = await screen.findByRole("region", { name: "Interrupted table action" });
  await user.click(within(recovery).getByRole("button", { name: "Finish" }));
}

test("Finish of a New epic cut off after its create asks before it moves the epic into work, and on yes moves it before it adopts an issue in work", async () => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([epicIssue("CORE-9", "Platform", "triage")]);
  interruptedBy(madeEpic);
  table([
    issue("CORE-1", { status: "in_progress" }),
    issue("CORE-9", { labels: ["epic"], status: "triage", title: "Platform" }),
  ]);
  await pressFinish(user);
  const dialog = await screen.findByRole("dialog", { name: "Move CORE-9 into work too?" });
  expect(dialog.textContent).toContain(
    "CORE-1 “Work CORE-1” is in work, and the epic CORE-9 “Platform” is not. An epic stays in work while an issue under it is in work. Before the move, Dispatch makes these changes:"
  );
  expect(sent).toEqual([["status-change", "CORE-9", intoWorkDryRun]]);
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent).toEqual([
    ["status-change", "CORE-9", intoWorkDryRun],
    ["status-change", "CORE-9", intoWork],
    ["PATCH", "CORE-1", { parent: "CORE-9" }],
  ]);
});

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

test("Finish of a merge whose target left work asks the merge's question, and on yes moves the target into work, then finishes the merge", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("backlog");
  const sent = answerEpicWrites([epicIssue("CORE-2", "Target", "backlog")]);
  // The listing answers from `rows`, so the move of CORE-3 reaches the merge's next read of it.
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
  const dialog = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  expect(dialog.textContent).toContain(
    "1 open issue moves from CORE-1 “Source” to CORE-2 “Target”, and CORE-1 closes as done. CORE-3 “Work CORE-3” is in work, and the epic CORE-2 “Target” is not."
  );
  expect(sent).toEqual([["status-change", "CORE-2", intoWorkDryRun]]);
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent).toEqual([
    ["status-change", "CORE-2", intoWorkDryRun],
    ["status-change", "CORE-2", intoWork],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
});

// A merge whose move of an issue in work was refused once its target was in work leaves that move
// to Finish. Another writer then takes the target out of work. Finish asks the merge's question
// before it writes anything (the table asks whatever the setting), so its first request is the
// target's dry run and no move of the issue goes out while the question is open. With the setting
// off, a move sent first would put the issue in work under an epic on the backlog, unasked.
test("Finish of a merge whose issue's move was refused, its target since out of work, asks before it sends that move again", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("backlog");
  const sent = answerEpicWrites([epicIssue("CORE-2", "Target", "backlog")]);
  let refuse = true;
  answerIssuePatches().mockImplementation(async (key, input) => {
    sent.push(["PATCH", key, input]);
    if (refuse && key === "CORE-3") {
      refuse = false;
      throw new ApiError(400, { code: "REFUSED_ONCE", error: "refused once" });
    }
    return savedIssue(key);
  });
  table(rows, "?group=epic");
  const heading = (await screen.findByRole("link", { name: "CORE-1 · Source" })).closest("tr");
  if (!heading) throw new Error("The source epic has no heading row");
  await user.click(within(heading).getByRole("button", { name: "Epic actions ▾" }));
  await pick(user, "Merge into another epic", "Target");
  await user.click(screen.getByRole("button", { name: "Merge…" }));
  const asked = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  await user.click(within(asked).getByRole("button", { name: "Move into work too" }));
  await screen.findByRole("alert");
  expect(sent).toEqual([
    ["status-change", "CORE-2", intoWorkDryRun],
    ["status-change", "CORE-2", intoWork],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
  ]);
  // The target is out of work again: the listing and the dry run both read it on the backlog.
  const before = sent.length;
  await pressFinish(user);
  await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  expect(sent.slice(before)).toEqual([["status-change", "CORE-2", intoWorkDryRun]]);
});

// Every Finish below starts from a stored action holding a refused write. Finish waits on what is
// in flight and sends nothing again until the kind's guard has answered: the guard asks the
// action's own question where the moves it still makes need the epic in work, a Cancel writes
// nothing, and a step the guard decides afresh (the move into work, a merge's close of its
// source) is never sent again, its refused write gone from Pending changes once the guard goes on.

/** Changes `key` in `rows`, which the table's listing answers from, so its next read finds it. */
function rewrite(rows: IssueSummary[], key: string, fields: Partial<IssueSummary>) {
  const at = rows.findIndex((row) => row.key === key);
  const row = rows[at];
  if (row !== undefined) rows[at] = { ...row, ...fields };
}

/**
 * Answers every write an epic action makes as Dispatch does over `rows`, which the table's listing
 * answers from, and makes each write there, so the listing and the dry run read after it find it:
 * a dry run answers its epic as `rows` hold it, a move into work puts the epic in work, a `PATCH`
 * sets the parent or the status it names, a create adds the epic CORE-10 in triage, and an issue's
 * messages are the reasons posted to it. The first write of each of `refusedOnce` (`"PATCH
 * CORE-3"`, `"status-change CORE-2"`, `"create CORE-10"`) is refused. Lists each write in the order
 * the page sent it, as `answerEpicWrites` does.
 */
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

/** The label of each write that stands refused in Pending changes. */
function refusedWrites(client: QueryClient): string[] {
  return writesOf(client)
    .rows()
    .flatMap((write) => (write.status === "refused" ? [write.label] : []));
}

test("Finish of a merge whose refused move waits on a target since out of work: a Cancel writes nothing and keeps the refused move, and a yes moves the target into work, then the issue, then posts the reason and closes the source", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("backlog");
  const sent = answerOnRows(rows, ["PATCH CORE-3"]);
  const { client } = table(rows, "?group=epic");
  await mergeInto(user, "CORE-1", "Target");
  const asked = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  await user.click(within(asked).getByRole("button", { name: "Move into work too" }));
  await screen.findByRole("alert");
  // Another writer takes the target out of work again.
  rewrite(rows, "CORE-2", { status: "backlog" });
  const before = sent.length;
  await pressFinish(user);
  const cancelled = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  await user.click(within(cancelled).getByRole("button", { name: "Cancel" }));
  expect(await screen.findByRole("region", { name: "Interrupted table action" })).toBeDefined();
  expect(sent.slice(before)).toEqual([["status-change", "CORE-2", intoWorkDryRun]]);
  expect(refusedWrites(client)).toEqual(["Update CORE-3 from the issues table"]);
  await pressFinish(user);
  const dialog = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([
    ["status-change", "CORE-2", intoWorkDryRun],
    ["status-change", "CORE-2", intoWorkDryRun],
    ["status-change", "CORE-2", intoWork],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
  expect(refusedWrites(client)).toEqual([]);
});

test("Finish of a merge whose move of its target into work was refused asks again, and a yes makes one move into work in place of the refused one", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("backlog");
  const sent = answerOnRows(rows, ["status-change CORE-2"]);
  const { client } = table(rows, "?group=epic");
  await mergeInto(user, "CORE-1", "Target");
  const asked = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  await user.click(within(asked).getByRole("button", { name: "Move into work too" }));
  await screen.findByRole("alert");
  expect(refusedWrites(client)).toEqual(["Move CORE-2 into work from the issues table"]);
  const before = sent.length;
  await pressFinish(user);
  const dialog = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  expect(sent.slice(before)).toEqual([["status-change", "CORE-2", intoWorkDryRun]]);
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([
    ["status-change", "CORE-2", intoWorkDryRun],
    ["status-change", "CORE-2", intoWork],
    ["PATCH", "CORE-3", { parent: "CORE-2" }],
    ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
  // The refused move into work is gone from Pending changes: the one Finish made took its place.
  expect(refusedWrites(client)).toEqual([]);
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
  // Another writer puts a new issue under the source.
  rows.push(issue("CORE-4", { parent: "CORE-1", status: "in_progress" }));
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  // The reason was posted before the close was refused, so it is not posted again.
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

// A merge whose move of its target into work was refused leaves that move in Pending changes. The
// source then closes by another writer, so Finish has no merge left to finish, and it drops the
// refused move there: a Retry of it would move the target into work with no merge to need it.
test("Finish of a merge whose source closed since drops its refused move of the target into work from Pending changes", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("backlog");
  const sent = answerOnRows(rows, ["status-change CORE-2"]);
  // Every issue: the source stays a row of the listing once it closes.
  const { client } = table(rows, "?group=epic&nofilter=1");
  await mergeInto(user, "CORE-1", "Target");
  const asked = await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  await user.click(within(asked).getByRole("button", { name: "Move into work too" }));
  await screen.findByRole("alert");
  expect(refusedWrites(client)).toEqual(["Move CORE-2 into work from the issues table"]);
  // Another writer closes the source.
  rewrite(rows, "CORE-1", { status: "done" });
  const before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([]);
  expect(refusedWrites(client)).toEqual([]);
});

// An epic group's Merge: the confirmation hands the focus back to the source's Epic actions, and
// the list read after the merge takes the source's heading line away with them once the epic's
// last issue has moved out. The confirm armed the hand-off at those actions too, and the table
// counts a group's heading line as a row for its hand-off, so the focus goes to the heading line
// now at the source line's place among the table's heading lines, else to the one before it, at
// the Epic actions' place in that line: its own Epic actions. A source group drawn first leaves its
// place to the target's heading line, drawn after it; the last group, with no group after it,
// hands the focus to the line before it, the target's. Never the page's body.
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
    // Where the source's group is drawn: the last heading line is its, or the target's.
    const toggles = screen.getAllByRole("button", { name: /^(Collapse|Expand) / });
    expect(toggles.at(-1)?.closest("tr") === source).toBe(merge.drawnLast);
    // Each element the focus lands on from the confirm on.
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
    // The confirmation handed the focus back to the source's Epic actions before their line went.
    expect(landed.includes(trigger)).toBe(true);
    const target = screen
      .getByRole("link", { name: new RegExp(`^${merge.target} · `) })
      .closest("tr");
    await waitFor(() => expect(focusedName()).toBe("Epic actions ▾"));
    expect(target?.contains(document.activeElement)).toBe(true);
    // A frame and two tasks on, the focus is still there.
    await afterFrameAndTasks();
    expect(target?.contains(document.activeElement)).toBe(true);
  }
);

/**
 * An epic group's Merge of "Source" into "Target" in the order the browser draws it: the merge's
 * moves land, and the list is read again before the source closes, as the live update a landed
 * write sends reads it. That read draws the source's issue under the target's heading line while
 * the source's line still stands, the source epic's own row under it now that no issue is. The
 * source is CORE-1, whose group the List draws first, before the target CORE-2's; with `drawnLast`,
 * it is CORE-2, whose group the List draws after the target CORE-1's, so the read draws the
 * source's issue above the source's line. The source's close waits until the case lets it go
 * (`letClose`), and the read after it takes the source's line and that row away together, so the
 * line drawn after them, if any, moves up into their place. Answers the source's Epic actions
 * (`trigger`), which hold the focus the confirm handed back, each element the focus lands on from
 * the confirm on (`landed`), the heading line of an epic by its key (`lineOf`), and `letClose`,
 * which ends once the merge is over and the source's line has gone.
 */
async function mergeDrawnBeforeClose(
  user: UserEvent,
  { drawnLast = false, extraRows = [] }: { drawnLast?: boolean; extraRows?: IssueSummary[] } = {}
) {
  const [sourceKey, targetKey] = drawnLast ? ["CORE-2", "CORE-1"] : ["CORE-1", "CORE-2"];
  // `mergeRows("in_progress")`, with the source and the target as `sourceKey` and `targetKey` say.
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
  // A route answered later answers first, so this one takes every `PATCH` from `answerOnRows`'s.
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
  // The read the live update of the landed move makes, while the close waits.
  await act(() => client.invalidateQueries({ queryKey: ["issues"] }));
  // The target's line with CORE-3 under it, and the source's line with the source epic's own row
  // under it: the source's first, then the target's, or the target's first where the source's
  // group is drawn last.
  await waitFor(() =>
    expect(lineOf(targetKey)?.nextElementSibling?.getAttribute("data-issue-row")).toBe("CORE-3")
  );
  expect(source.nextElementSibling?.getAttribute("data-issue-row")).toBe(sourceKey);
  const [first, second] = drawnLast ? [lineOf(targetKey), source] : [source, lineOf(targetKey)];
  expect(first?.nextElementSibling?.nextElementSibling).toBe(second);
  // The confirm handed the focus back to the source's Epic actions, which still hold it.
  expect(landed.includes(trigger)).toBe(true);
  expect(document.activeElement).toBe(trigger);
  const letClose = async () => {
    closing.resolve();
    await noticeOnceDone("Merged “Source” into “Target”.");
    await waitFor(() => expect(trigger.isConnected).toBe(false));
  };
  return { landed, letClose, lineOf, trigger };
}

// The read after the close leaves the target's line at the lost line's place, and no control of
// the lost line stands there, so the walk back over the main content from that place reached the
// table's column head first: the focus landed on "Filter Created". The heading line now at the
// lost line's place takes it instead, at the lost control's place in its own line: the target's
// Epic actions (`mergeDrawnBeforeClose`).
test("an epic group's Merge whose moves the list draws before the source closes hands the focus from the source's Epic actions to the Epic actions of the target's heading line, now at their place, never to the column head or the body", async () => {
  const user = userEvent.setup();
  const { landed, letClose, lineOf, trigger } = await mergeDrawnBeforeClose(user);
  await letClose();
  const target = lineOf("CORE-2");
  await waitFor(() => expect(focusedName()).toBe("Epic actions ▾"));
  expect(target?.contains(document.activeElement)).toBe(true);
  // A frame and two tasks on, the focus is still there, and no control of the column head took
  // it on the way.
  await afterFrameAndTasks();
  expect(target?.contains(document.activeElement)).toBe(true);
  const handedOn = landed.slice(landed.indexOf(trigger) + 1);
  expect(handedOn.filter((element) => element.closest("thead") !== null)).toEqual([]);
});

// The step inside a line: No epic sorts after both epics, so it is directly after the source
// when the source is the last epic. Once the source closes, the No epic heading takes its place.
// That line has no Epic actions or epic link, so its earlier control, the toggle, takes the focus.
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

// The same Merge with the source's group drawn last, as the browser row draws it at 390x664
// (`e2e/table-controls-interactions.e2e.ts`). The read before the close draws the source's issue under the
// target's heading line, above the source's line, and the source epic's own row under the
// source's line. Measured in the browser, that draw took the source's Epic actions, which hold the
// focus, 153 px down, from 347..391 px to 500..544 px, below the bottom of the List's box, which
// stands from -8 to 392 px, with no scroll: the page's `scrollY` stayed 513 and the box's
// `scrollTop` 20. A move of the page's own draw is no scroll of the reader's (`readSight`), so the
// close's loss of those actions is handed on, to the Epic actions of the target's heading line, the
// line before the source's, which is in sight. Read as a scroll of the reader's, the loss left the
// focus on the body.
test("an epic group's Merge, its group drawn last, whose draw of the moves takes its Epic actions out of sight with no scroll, hands the focus to the Epic actions of the target's heading line before it, in sight, never to the body", async () => {
  const user = userEvent.setup();
  // The List's box scrolls (`overflow-auto`) and clips the rows it holds, but happy-dom loads none
  // of the app's CSS, so the case gives the box its overflow. It does so in a style sheet, which
  // holds from the box's first draw: the case can reach the box only once the confirm has handed
  // the focus back (`mergeDrawnBeforeClose`), and by then the press has read which boxes clip the
  // focused actions, the only boxes it reads after (`sightOfFocused`), so an inline style given
  // there would come too late. happy-dom does not expand the `overflow` shorthand.
  restores.push(withCss('[data-testid="issues-table-scroll"]{overflow-x:auto;overflow-y:auto}'));
  const { letClose, lineOf, trigger } = await mergeDrawnBeforeClose(user, { drawnLast: true });
  const box = tableBox();
  const target = lineOf("CORE-1");
  if (box === null || target === null) throw new Error("The List drew no box, or no target line");
  const scrolled = { box: box.scrollTop, window: window.scrollY };
  // The draw of the moves, as the browser lays it out: happy-dom lays nothing out. The target's
  // Epic actions stand in sight, and the source's below the box's bottom.
  const targetActions = within(target).getByRole("button", { name: "Epic actions ▾" });
  for (const [element, drawn] of [
    [box, new DOMRect(0, -8, 390, 400)],
    [targetActions, new DOMRect(280, 200, 100, 44)],
    [trigger, new DOMRect(280, 500, 100, 44)],
  ] as const) {
    const rect = spyOn(element, "getBoundingClientRect").mockReturnValue(drawn);
    restores.push(() => rect.mockRestore());
  }
  // The armed press reads what the reader can see of the focused actions at its next frame.
  await afterFrameAndTasks();
  const moves = watchMoves();
  restores.push(moves.restore);
  await letClose();
  await waitFor(() => expect(focusedName()).toBe("Epic actions ▾"));
  expect(lineOf("CORE-1")?.contains(document.activeElement)).toBe(true);
  // A frame and two tasks on, the focus is still there, and nothing scrolled.
  await afterFrameAndTasks();
  expect(lineOf("CORE-1")?.contains(document.activeElement)).toBe(true);
  expect(moves.scrolled).toEqual([]);
  expect({ box: box.scrollTop, window: window.scrollY }).toEqual(scrolled);
});

// The same Merge with the target's heading line, the one now at the lost line's place and the only
// one left, out of the reader's sight: no heading line the focus could go to is in sight, so the
// List's own stop, its named table, takes it with no scroll (`DataTable`'s `headingAtPlace`). With
// no such stop the walk back over the main content from the place reached the column head first.
test("an epic group's Merge whose heading line goes with no heading line in sight to take the focus hands it from the source's Epic actions to the List's own stop, its named table, with no scroll, never to the column head or the body", async () => {
  const user = userEvent.setup();
  const { landed, letClose, trigger } = await mergeDrawnBeforeClose(user);
  const stop = screen.getByRole("table", { name: "Project issues table" });
  const box = tableBox();
  if (box === null) throw new Error("The List drew no scroll box");
  // Every heading line the table draws, and each control in one, drawn below the window's
  // bottom: happy-dom lays nothing out, and every other element keeps its own box, in sight.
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
  // Focused with no scroll of the engine's own, and nothing scrolled after.
  expect(moves.focused.filter(({ target }) => target === stop)).toEqual([
    { options: { preventScroll: true }, target: stop },
  ]);
  expect(moves.scrolled).toEqual([]);
  expect(box.scrollTop).toBe(scrollTop);
  // A frame and two tasks on, the focus is still there, and no control of the column head took
  // it on the way.
  await afterFrameAndTasks();
  expect(document.activeElement).toBe(stop);
  const handedOn = landed.slice(landed.indexOf(trigger) + 1);
  expect(handedOn.filter((element) => element.closest("thead") !== null)).toEqual([]);
});

/** The dry run of a merge's close of its source CORE-1. */
const sourceDoneDryRun = { dry_run: true, status: "done" };

// A child of a merge's source can be in another project, which this table does not list, so the
// merge does not move it. Before the close, the listing read again still counts it under the
// source, and Dispatch's dry run of the close names it: Dispatch answers that dry run as the rule
// is on, whatever its setting. The merge names the child with its project, and posts no reason and
// closes nothing: with the rule off the close would land over the open child, and with the rule on
// it would be refused after the reason, so the absence of `PATCH CORE-1` in `sent` covers both
// settings. Finish does the same until the child has moved out, then posts the reason and closes
// the source.
test("a merge whose source holds an open child in another project names the child with its project and closes nothing, whatever the rule's setting, on its first run and on Finish, until the child has moved", async () => {
  const user = userEvent.setup();
  const rows = mergeRows("in_progress");
  // CORE-1 has two children: CORE-3, which the table lists, and ACME-5, which it does not. Each
  // refusal of CORE-1's close is the recorded one (`conflict`), which names ACME-5, of the project
  // ACME, as an open child.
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

  // The reader moves ACME-5 out of CORE-1 in its own project.
  rewrite(rows, "CORE-1", { progress: { tasks: null, children: { done: 0, total: 0 } } });
  before = sent.length;
  await pressFinish(user);
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([
    ["message", "CORE-1", { body: "Merged into CORE-2 (“Target”) from the issues table." }],
    ["PATCH", "CORE-1", { status: "done" }],
  ]);
});

test("Finish of a New epic whose refused adoption waits on an epic since out of work: a Cancel writes nothing, and a yes moves the epic into work, then adopts the issue", async () => {
  const user = userEvent.setup();
  const rows = [issue("CORE-1", { status: "in_progress" })];
  const sent = answerOnRows(rows, ["PATCH CORE-1"]);
  const { client } = table(rows);
  await newEpicOf(user, "CORE-1", "Platform");
  const asked = await screen.findByRole("dialog", { name: "Move “Platform” into work too?" });
  await user.click(within(asked).getByRole("button", { name: "Move into work too" }));
  await screen.findByRole("alert");
  expect(sent).toEqual([
    ["create", "CORE-10", { labels: ["epic"], project: "CORE", title: "Platform" }],
    ["status-change", "CORE-10", intoWork],
    ["PATCH", "CORE-1", { parent: "CORE-10" }],
  ]);
  // Another writer takes the new epic out of work.
  rewrite(rows, "CORE-10", { status: "backlog" });
  const before = sent.length;
  await pressFinish(user);
  const cancelled = await screen.findByRole("dialog", { name: "Move CORE-10 into work too?" });
  await user.click(within(cancelled).getByRole("button", { name: "Cancel" }));
  expect(await screen.findByRole("region", { name: "Interrupted table action" })).toBeDefined();
  expect(sent.slice(before)).toEqual([["status-change", "CORE-10", intoWorkDryRun]]);
  expect(refusedWrites(client)).toEqual(["Update CORE-1 from the issues table"]);
  await pressFinish(user);
  const dialog = await screen.findByRole("dialog", { name: "Move CORE-10 into work too?" });
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([
    ["status-change", "CORE-10", intoWorkDryRun],
    ["status-change", "CORE-10", intoWorkDryRun],
    ["status-change", "CORE-10", intoWork],
    ["PATCH", "CORE-1", { parent: "CORE-10" }],
  ]);
  expect(refusedWrites(client)).toEqual([]);
});

test("Finish of a New epic whose create was refused asks the first run's question before it sends the create again: a Cancel writes nothing, and a yes makes the epic, moves it into work, then adopts", async () => {
  const user = userEvent.setup();
  const rows = [issue("CORE-1", { status: "in_progress" })];
  const sent = answerOnRows(rows, ["create CORE-10"]);
  const { client } = table(rows);
  await newEpicOf(user, "CORE-1", "Platform");
  const asked = await screen.findByRole("dialog", { name: "Move “Platform” into work too?" });
  await user.click(within(asked).getByRole("button", { name: "Move into work too" }));
  await screen.findByRole("alert");
  expect(refusedWrites(client)).toEqual(["Create epic “Platform”"]);
  const before = sent.length;
  await pressFinish(user);
  // The epic is no issue yet, so the question is the first run's, from the listing, with no dry run.
  const cancelled = await screen.findByRole("dialog", { name: "Move “Platform” into work too?" });
  expect(cancelled.textContent).toContain(
    "CORE-1 “Work CORE-1” is in work, and a new epic is not. An epic stays in work while an issue under it is in work. Dispatch makes the epic and then makes this change:"
  );
  await user.click(within(cancelled).getByRole("button", { name: "Cancel" }));
  expect(await screen.findByRole("region", { name: "Interrupted table action" })).toBeDefined();
  expect(sent.slice(before)).toEqual([]);
  expect(refusedWrites(client)).toEqual(["Create epic “Platform”"]);
  await pressFinish(user);
  const dialog = await screen.findByRole("dialog", { name: "Move “Platform” into work too?" });
  expect(sent.slice(before)).toEqual([]);
  await user.click(within(dialog).getByRole("button", { name: "Move into work too" }));
  await noticeOnceDone("Finished the interrupted action.");
  expect(sent.slice(before)).toEqual([
    ["create", "CORE-10", { labels: ["epic"], project: "CORE", title: "Platform" }],
    ["status-change", "CORE-10", intoWork],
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
    // The rank write puts the issue at the head of the queue, where the next read finds it.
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

/** Each interrupted action whose epic Finish finds not in work while an issue it still moves is,
 *  with the question Finish asks of it. */
const finishingActions = [
  {
    action: "New epic",
    record: madeEpic,
    rows: () => [
      issue("CORE-1", { status: "in_progress" }),
      issue("CORE-9", { labels: ["epic"], status: "triage", title: "Platform" }),
    ],
    epic: epicIssue("CORE-9", "Platform", "triage"),
    question: "Move CORE-9 into work too?",
  },
  {
    action: "merge",
    record: mergeBegun,
    rows: () => mergeRows("backlog"),
    epic: epicIssue("CORE-2", "Target", "backlog"),
    question: "Move CORE-2 into work too?",
  },
];

test.each(finishingActions)(
  "Finish of a $action whose epic is not in work, its question cancelled, writes nothing and keeps the action",
  async ({ epic, question, record, rows }) => {
    const user = userEvent.setup();
    const sent = answerEpicWrites([epic]);
    interruptedBy(record);
    table(rows());
    await pressFinish(user);
    const dialog = await screen.findByRole("dialog", { name: question });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    // The action stays to be finished, and the dry run is the one request Finish sent.
    expect(await screen.findByRole("region", { name: "Interrupted table action" })).toBeDefined();
    expect(sent).toEqual([["status-change", epic.key, intoWorkDryRun]]);
    expect(
      within(screen.getByRole("region", { name: "Project issues" })).queryByRole("status")
    ).toBeNull();
  }
);

// The table going away while Finish's question is open ends the Finish, as a Cancel does: nothing
// more is written, and nothing is left waiting on a dialog nobody can see.
test("Finish's question, open when the table goes away, ends the Finish and writes nothing", async () => {
  const user = userEvent.setup();
  const sent = answerEpicWrites([epicIssue("CORE-2", "Target", "backlog")]);
  interruptedBy(mergeBegun);
  const { client, view } = table(mergeRows("backlog"));
  await pressFinish(user);
  await screen.findByRole("dialog", { name: "Move CORE-2 into work too?" });
  const invalidated = spyOn(client, "invalidateQueries");
  restores.push(() => invalidated.mockRestore());
  view.unmount();
  // Finish has ended: its last step reads the issues again.
  await waitFor(() => expect(invalidated).toHaveBeenCalledWith({ queryKey: ["issues"] }));
  expect(sent).toEqual([["status-change", "CORE-2", intoWorkDryRun]]);
  expect(JSON.parse(localStorage.getItem("dispatch.project-table.CORE") ?? "{}").action?.id).toBe(
    "merging"
  );
});

/** The registry's columns a project's table opens with, by the names the Columns control gives
 *  them: every one but Updated. With the row's checkbox, which no reader hides, that is 13. */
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

/** Whether the Columns control, once open, ticks the column it names `name`. */
const ticked = (name: string) =>
  (screen.getByRole("checkbox", { name }) as HTMLInputElement).checked;

// A fault list of the priorities page opens with only the columns it is given (the
// backlog-or-icebox list's set here: the issue, its project, its status, who holds it, how long it
// has stood, and the move), so it fits a desktop window. Every other column is one tick away under
// Columns, and no table offers a Reason column until a reason is recorded.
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
  // `x` selects with the row's checkbox, which no reader can hide or show, so it stays.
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
  // Ticked, a column the layout opened hidden is drawn.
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
  // A column it names no width for keeps its own.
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
  // Its Title fills nothing: in the 1000 px box a table starts with, it gives up only what keeps
  // the pinned columns (select 44, priority 140, key 108, title 380) within 60% of the box.
  expect(built.fills).toBeUndefined();
  const { result, unmount } = renderHook(() => useTableLayout("fills-none", built));
  expect(result.current.boxWidth).toBe(1000);
  expect(result.current.responsive.sizing.title).toBe(380 - (672 - 600));
  unmount();
});

// A table given a layout - a fault list of the priorities page - fits a desktop box: its Title
// takes the width the other shown columns and the row's actions (104 px) leave inside the box's
// borders and beside its scrollbar, never below its 116 px minimum. One sizing path: the layout
// declares it (`fills`) and `useTableLayout` applies it.
test("a layout's Title fills a desktop box with what the other shown columns and the row's actions leave", () => {
  const narrow = issueTableLayout(["project"], ["key", "title", "status"]);
  expect([narrow.fills, narrow.trailing]).toEqual(["title", 104]);
  const wide = renderHook(() => useTableLayout("fills-narrow", narrow));
  expect(wide.result.current.boxWidth).toBe(1000);
  // Select 44, key 108 and status 148 shown, and the row's actions, in a box not yet measured,
  // whose borders read as nothing: 1000 - 404.
  expect(wide.result.current.responsive.sizing.title).toBe(596);
  wide.unmount();
  // With more shown than leave Title its minimum, it stays at that minimum.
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

/** A layout that opens the columns a priority's work table opens, at set widths, where that
 *  table fits them to what they hold, which the unit DOM lays out at no width: in a box 606 px
 *  wide, the box that page leaves its work table beside the margin at 1280 px, it draws no row's
 *  actions (`rowActions`), so select 44, key 96, status 150 and project 72 leave Title 242 of the
 *  604 px inside the box's two borders, past its 116 px minimum. */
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

/** Each header cell of a table of `FITS_NARROW` drawn in a box `width` pixels wide, left to
 *  right, as `<its column's words> <width>`, and whether Title's header stacks its name over its
 *  filter. */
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

// A box narrower than 640 px is a desktop's where a layout that fills it fits it with Title at
// its minimum: every column keeps its desktop width, Title takes what they leave, and its header
// reads its name and its filter on one line, as every header does. A phone's box, which those
// columns cannot fit, keeps the phone's widths, and there Title's header stacks.
test("a filling layout that fits a 606 px box lays it out as a desktop's", async () => {
  expect(await narrowHeaders(606)).toEqual({
    cells: ["- 44px", "Key 96px", "Title 242px", "Project 72px", "Status 150px"],
    stacked: false,
  });
});

// The 20 px a narrow box keeps for its borders and a scrollbar is no gap in the table's lines:
// Title takes the room inside the box, so the table is exactly as wide as the box's own inner
// width and its header and rows reach the border, with two borders (604 px of 606) or with a
// classic 17 px scrollbar beside them too (587 px), which no sideways scrollbar then follows.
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

// The registry's pins are select, Priority, key and Title within 60% of a desktop's box, and
// count the Priority column a work table opens hidden: in a 606 px box that leaves Title no room,
// so the divider falls after the key. A layout that pins the checkbox, the key and Title keeps
// Title pinned there, its divider after Title, as each fault list's is at 1280 px.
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

// `rowActions: false` leaves the row's actions out of a table whose listing holds rows they act
// on: the queue's second row, which a table with them offers Start next on, draws no cell after
// its columns, nor does the header, and the table is its columns' width alone. Title takes the
// 104 px the actions take where they are drawn (`ROW_ACTIONS_WIDTH`): 138 + 104 in the 604 px
// inside a 606 px box's borders.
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

/** The List of `count + 4` issues in Legion's queue, with its last `count` marked, the row at the
 *  end marked last, and the focus on the bar's Start next. Answers a way to answer the List's
 *  write number `index` (from 0) with its issue once it has gone out (`answer`), and the query
 *  client the List reads through. */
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

/** The bar's Start next over the last `count` of `count + 4` queued issues, on the fake clock:
 *  the action writes one step at a time, and each step's write is answered `stepMs` after it went
 *  out. Answers where the focus rests once the last step and the list read after it are answered
 *  and the bar has gone. */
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

// The bar's Start next writes one step at a time, each step a write that lands within its
// deadline (`runStartNext`), and its whole run holds the press that began it (`perform`). Each
// write the action begins counts that press's bound from there (`actionWriteBegins`), so a run
// whose steps together outlast the bound counted from the press alone is still the press's when
// its last step lands: the bar goes with the selection as the list read after it settles, and its
// hand-off puts the focus on the mark of the row marked last, which Start next leaves listed.
// Three issues at 25 s a step take 75 s in all.
test("the bar's Start next over three issues at 25 s a step lands on the mark of the row marked last", async () => {
  expect(await startNextInSteps(3, 25_000)).toBe("Select CORE-7");
});

// The same of ten issues at 7 s a step, 70 s in all.
test("the bar's Start next over ten issues at 7 s a step lands on the mark of the row marked last", async () => {
  expect(await startNextInSteps(10, 7_000)).toBe("Select CORE-14");
});

/** The bar's Start next over one queued issue, whose one write is answered 70 s after it went
 *  out, on the fake clock; `meanwhile` runs 50 s after the press. Answers whether the press is
 *  armed a second short of the bound counted from that write (`ACTION_BOUND_MS`, 60 s) and a
 *  second past it, and where the focus rests once the write is answered and the bar has gone. */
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

// The press follows its write: the bar's Start next over one issue whose write takes 70 s keeps
// its press live while that write is out, past the bound that would count from the press or the
// write's start, so the bar's going once the write lands is the press's doing, and the bar's
// hand-off lands the focus on the mark of the row marked last.
test("the bar's Start next whose one write takes 70 s keeps its press until that write lands, and its landing hands the focus on", async () => {
  expect(await startNextOfOneSlowWrite()).toEqual({
    after: true,
    before: true,
    landed: "Select CORE-5",
  });
});

// Another write of the page's, sent through the same writes 50 s after the press while the
// action's one write is still out, is none of the action's and moves nothing of its press's life:
// the press is still the reader's when the action's write lands, so the landing hands the focus on.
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

// A write's hold takes the press the write began under. The reader presses CORE-3's own Start
// next, whose write is out, and clicks CORE-1's mark as that write is answered, in the same task:
// the click is the reader's next act, which ends the Start next's press, and the action's hold
// through the list read after its write (`perform`'s `holdThrough`) is that ended press's, so it
// keeps nothing live. The mark's press ends a frame and a task after its click, as a press alone
// does. A hold that took the press armed as the answer came, the mark's, would keep the mark's
// press live until the read's bound, 30 s on (`REQUEST_DEADLINE_MS`).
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
    // The list read after the action never settles, so its hold runs to its bound.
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

// Each write of a List action is made under the press the action began under (`perform`), not the
// press armed as that write goes out. The reader presses the bar's Start next over two issues and
// clicks CORE-1's mark, outside the bar, as its first step is answered, in the same task: the
// click is the reader's next act, which ends the Start next's press, and the second step goes out
// under that ended press, so it keeps nothing live. The mark's press ends a frame and a task after
// its click, as a press alone does. So a live update that then takes CORE-1 away with the focus
// on its mark, while the second step is still out, is no doing of the reader's, and the focus
// stays on the page's body. A write made under the press armed as it went out, the mark's, would
// keep the mark's press live while that write is out, and the List would pull the focus from the
// lost mark to a control of its own.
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

// Finish sends a refused action's writes again eight at a time (`WRITES_IN_FLIGHT`), and each is
// a write of the Finish's own: each counts the bound of the press that began the Finish from its
// send (`issues-table-recovery.ts`'s `settle`, `actionWriteBegins`). A merge's twenty refused
// moves, each answered 25 s after it is sent again, go in three runs, at 0 s, 25 s and 50 s: 75 s
// in all, each sent within the bound of the one before. So 70 s after the press, with the last
// run still out, the press is still live. Its bound counted once, from the press or from the first
// run, would have ended it at 60 s.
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

// With the selection bar drawn and focus on the bar's `tabindex="-1"` line after a pointer press
// on empty space, the List's `j` and `k` keys (through `useRowKeymap`) and global `?` answer as
// they do with focus on the page's body or the bar's root.
describe("selection bar line pointer focus and List keymap", () => {
  test("j, k and ? answer with focus on the List selection bar's line after a pointer press", async () => {
    const user = userEvent.setup();
    table([issue("CORE-1"), issue("CORE-2"), issue("CORE-3")]);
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
