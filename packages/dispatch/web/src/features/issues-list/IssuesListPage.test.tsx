import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { holdNotifications } from "../../__tests__/commits";
import { realClock, tick } from "../../__tests__/fake-clock";
import { issue as issuePick } from "../../__tests__/issue-picks";
import { endWindowScroll, layOutIssuesTable, scrollBoxTo } from "../../__tests__/scroll-box";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, type ListIssuesV2Page, type ListIssuesV2Query } from "../../api/client";
import type { Issue } from "../../api/types";
import { sessionClaim } from "../issue-page/issue-fixtures";
import { KeymapProvider } from "../shell/KeymapProvider";
import { IssuesListPage } from "./IssuesListPage";
import type { ListIssue } from "./list-order";
import type { DeliveryRankAnswer } from "./list-rank";

// The page at `/issues` over its own reads of `GET /api/v2/issues`, each answered here
// (`api.listIssuesV2`): its loading, empty and error states, the columns of a row, and the read
// of the next page when the reader nears the end of the rows it holds.

const restores: (() => void)[] = [];
afterEach(() => {
  // Last in, first out: the page comes off before the measurements it was drawn over.
  for (const restore of restores.splice(0).reverse()) restore();
  localStorage.clear();
});

/** How tall the unit DOM takes every drawn line of the list to be, which the virtualizer
 *  measures it at: the height the table counts a row it has not measured yet at (`useDataTable`'s
 *  `rowHeight`, which the Issues table leaves at its 64 px), so every row stands where the
 *  virtualizer first placed it, measured or not, and a scroll to a row's place shows that row. */
const LINE_PX = 64;

/** One issue of the list as the v2 listing answers it: `CORE-<n>` in the board order of `n`. */
function issue(number: number, overrides: Partial<ListIssue> = {}): ListIssue {
  const key = `CORE-${number}`;
  return {
    key,
    advances: [],
    advances_revision: 0,
    title: `Work ${key}`,
    status: "todo",
    priority: null,
    resolved_priority: null,
    priority_from: null,
    rank: `r${String(number).padStart(4, "0")}`,
    labels: [],
    parent: null,
    blocked_by: [],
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
    last_event_id: null,
    closed_at: null,
    ...overrides,
  };
}

/** The issues `CORE-<from + 1>` to `CORE-<from + count>`. */
function issues(count: number, from = 0): ListIssue[] {
  return Array.from({ length: count }, (_, index) => issue(from + index + 1));
}

/** One answer of the listing, of the list of `total` rows. Every answer of a position read has
 *  offset 0; a later page's first row is the last row of the page before it. */
function page(items: ListIssue[], total: number, limit = 100): ListIssuesV2Page {
  return { items, limit, offset: 0, total, visible_projects: ["CORE"] };
}

/** Draws `entry`, `/issues` unless a row names another address of it, with each read of the list
 *  answered by `answer`, the box laid out 600 px tall and each of its lines `LINE_PX`, as a window
 *  would lay them (happy-dom lays nothing out). Answers the places in the chain the page read, in
 *  order - 0 for a read with no position, else the page after the one whose next-to-last row
 *  `CORE-<n>` the position names, n + 1 a multiple of 100 - and the registry's read, which it must
 *  not make. `client` has no retry unless a row hands it the page's own defaults
 *  (`appQueryClient`). */
function drawList(
  answer: (place: number) => Promise<ListIssuesV2Page>,
  client: QueryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  entry = "/issues"
) {
  const places: number[] = [];
  const list = spyOn(api, "listIssuesV2").mockImplementation(async (sent) => {
    const { after } = sent as ListIssuesV2Query;
    const place = after === undefined ? 0 : (Number(after.split("-").at(-1)) + 1) / 100;
    places.push(place);
    return answer(place);
  });
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  // Rank reads are schema-valid setup here, not evidence of server rank behavior.
  const ranks = spyOn(api, "readDeliveryRank").mockImplementation(
    async (keys): Promise<DeliveryRankAnswer> => ({
      order: keys.map((key) => ({
        issue: key,
        inherits: false,
        rank_chain: [],
        rank_inputs: [],
        done_boundary: [],
      })),
      stack_lending: [],
      read_at: "2026-09-10T00:00:00Z",
    })
  );
  const laidOut = layOutIssuesTable({ box: 600, row: LINE_PX });
  const view = render(
    <MemoryRouter initialEntries={[entry]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssuesListPage />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  restores.push(() => {
    view.unmount();
    client.clear();
    list.mockRestore();
    agents.mockRestore();
    ranks.mockRestore();
    laidOut();
  });
  return { agents, client, places };
}

/** The rows the list draws now, by key. */
const drawnKeys = () =>
  [...document.querySelectorAll("[data-issue-key]")].map((row) =>
    row.getAttribute("data-issue-key")
  );

test("the list shows its loading state while its first page is out, then its rows", async () => {
  const answer = Promise.withResolvers<ListIssuesV2Page>();
  drawList(() => answer.promise);
  expect(await screen.findByRole("status", { name: "Loading issues" })).toBeInTheDocument();
  expect(screen.getByRole("heading", { level: 1, name: "Issues" })).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
  expect(drawnKeys()).toEqual([]);
  await act(async () => answer.resolve(page(issues(3), 3)));
  await waitFor(() => expect(drawnKeys()).toEqual(["CORE-1", "CORE-2", "CORE-3"]));
  expect(screen.queryByRole("status", { name: "Loading issues" })).not.toBeInTheDocument();
});

test("a view with no rows says so and draws no row", async () => {
  drawList(async () => page([], 0));
  expect(await screen.findByText("No issues in this view.")).toBeInTheDocument();
  expect(screen.getByRole("table", { name: "Issues table" })).toBeInTheDocument();
  expect(drawnKeys()).toEqual([]);
  expect(screen.queryByRole("status", { name: "Loading issues" })).not.toBeInTheDocument();
});

test("a first page that fails shows the error with its retry, and the retry shows the rows", async () => {
  let failing = true;
  const { places } = drawList(async () => {
    if (failing) throw new ApiError(500, { error: "the list read failed" });
    return page(issues(2), 2);
  });
  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent("Could not load issues.");
  expect(drawnKeys()).toEqual([]);
  failing = false;
  await userEvent
    .setup()
    .click(within(alert).getByRole("button", { name: "Retry loading issues" }));
  await waitFor(() => expect(drawnKeys()).toEqual(["CORE-1", "CORE-2"]));
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  expect(places).toEqual([0, 0]);
});

// The app's defaults give a failed read two quick retries, 500 ms apart (`queryRetry`); the
// list's page read takes none, so its error state's Retry is what asks again, once a press.
test("under the app's defaults a first page that fails is one request, its error offers Retry, and each press is one request", async () => {
  jest.useFakeTimers();
  try {
    let failing = true;
    const { places } = drawList(async () => {
      if (failing) throw new ApiError(500, { error: "the list read failed" });
      return page(issues(2), 2);
    }, appQueryClient());
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load issues.");
    // Past both retries the app's defaults would make.
    await tick(5_000);
    expect(places).toEqual([0]);
    const user = userOnFakeClock();
    await user.click(within(alert).getByRole("button", { name: "Retry loading issues" }));
    await tick(5_000);
    expect(places).toEqual([0, 0]);
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load issues.");
    failing = false;
    await user.click(
      within(screen.getByRole("alert")).getByRole("button", { name: "Retry loading issues" })
    );
    await waitFor(() => expect(drawnKeys()).toEqual(["CORE-1", "CORE-2"]));
    expect(places).toEqual([0, 0, 0]);
  } finally {
    realClock();
  }
});

test("a row shows its status, key, title, labels, project, priority, holder and age, and no other column", async () => {
  const claimed = issue(1, {
    claim: sessionClaim,
    created_at: "2026-09-01T12:00:00Z",
    labels: ["api", "ready"],
    open_asks: 2,
    parent: "CORE-9",
    priority: 1,
    resolved_priority: 1,
    status: "in_progress",
  });
  const { agents, client } = drawList(async () => page([claimed, issue(2)], 2));
  const table = await screen.findByRole("table", { name: "Issues table" });
  await waitFor(() => expect(drawnKeys()).toEqual(["CORE-1", "CORE-2"]));
  const columns = [...table.querySelectorAll("thead th[data-column]")].map((header) =>
    header.getAttribute("data-column")
  );
  expect([...columns].sort()).toEqual([
    "claim",
    "created",
    "key",
    "labels",
    "priority",
    "project",
    "status",
    "title",
  ]);
  // No header sorts or filters: the server orders and narrows the rows.
  expect(within(table).queryAllByRole("button", { name: /^Sort|filter/i })).toEqual([]);

  const row = table.querySelector<HTMLElement>('[data-issue-key="CORE-1"]');
  if (row === null) throw new Error("the list drew no row for CORE-1");
  expect(row.tagName).toBe("TR");
  // Named by its cells, so the reader hears the status, labels, project and holder too.
  expect(row).not.toHaveAttribute("aria-label");
  const cells = [...row.querySelectorAll(":scope > td")];
  const cell = (column: string) => {
    const found = cells[columns.indexOf(column)];
    if (found === undefined) throw new Error(`the row has no ${column} cell`);
    return found as HTMLElement;
  };
  expect(cell("status")).toHaveTextContent("In progress");
  expect(within(cell("key")).getByRole("link", { name: "CORE-1" })).toHaveAttribute(
    "href",
    "/issues/CORE-1"
  );
  const title = within(cell("title")).getByRole("link", {
    name: `${claimed.key} ${claimed.title}`,
  });
  expect(title.textContent).toBe(claimed.title);
  expect(title).toHaveAttribute("href", `/issues/${claimed.key}`);
  expect(cell("labels")).toHaveTextContent("api");
  expect(cell("labels")).toHaveTextContent("ready");
  expect(cell("project")).toHaveTextContent(/^CORE$/);
  expect(within(cell("priority")).getByRole("button", { name: /Priority of CORE-1/ })).toBeTruthy();
  expect(cell("priority")).toHaveTextContent("P1");
  expect(cell("claim")).toHaveTextContent("Claimed by Implementer");
  expect(cell("created").querySelector('time[datetime="2026-09-01T12:00:00Z"]')).not.toBeNull();
  // No checkbox, no unread mark, and none of the asks, parent or progress the refresh rule does
  // not keep current.
  expect(within(row).queryByRole("checkbox")).toBeNull();
  expect(row.querySelector('[title="Unread"]')).toBeNull();
  expect(within(row).queryByRole("link", { name: "CORE-9" })).toBeNull();
  // The holder is named from the registry's cache: no read of the registry, and no poll.
  expect(agents).not.toHaveBeenCalled();
  expect(
    client
      .getQueryCache()
      .find({ queryKey: ["agents"] })
      ?.isActive() ?? false
  ).toBe(false);
});

test("only the first row's title text carries the list's Element Timing", async () => {
  drawList(async () => page(issues(3), 3));
  await waitFor(() => expect(drawnKeys()).toEqual(["CORE-1", "CORE-2", "CORE-3"]));
  const timed = [...document.querySelectorAll("[elementtiming]")];
  expect(timed.map((element) => element.getAttribute("elementtiming"))).toEqual([
    "issues-list-first-row",
  ]);
  expect(timed[0]?.textContent).toBe("Work CORE-1");
  expect(timed[0]?.closest("[data-issue-key]")).toHaveAttribute("data-issue-key", "CORE-1");
  expect(timed[0]?.children.length).toBe(0);
});

test("nearing the end of the rows held reads the next page once, and nothing once the last page is in", async () => {
  // The second page starts with the first page's last row, CORE-100, and reads 101 rows.
  const { places } = drawList(async (place) =>
    place === 0 ? page(issues(100), 150) : page(issues(51, 99), 150, 101)
  );
  const table = await screen.findByRole("table", { name: "Issues table" });
  await waitFor(() => expect(drawnKeys()[0]).toBe("CORE-1"));
  const box = screen.getByTestId("issues-table-scroll");
  // Rows 40 to 49 in view: 50 held rows below them, more than 20.
  scrollBoxTo(box, 40 * LINE_PX);
  await endWindowScroll();
  expect(places).toEqual([0]);
  // Rows 80 to 89 in view: within 20 of the last row held.
  scrollBoxTo(box, 80 * LINE_PX);
  await endWindowScroll();
  await waitFor(() => expect(places).toEqual([0, 1]));
  await waitFor(() => expect(table).toHaveAttribute("aria-rowcount", String(1 + 150)));
  // The last of the 150 rows in view, with no page after it.
  scrollBoxTo(box, 140 * LINE_PX);
  await endWindowScroll();
  expect(places).toEqual([0, 1]);
});

test("nearing the end of a list whose first page holds its every row reads nothing more", async () => {
  const { places } = drawList(async () => page(issues(100), 100));
  const table = await screen.findByRole("table", { name: "Issues table" });
  await waitFor(() => expect(table).toHaveAttribute("aria-rowcount", String(1 + 100)));
  scrollBoxTo(screen.getByTestId("issues-table-scroll"), 86 * LINE_PX);
  await endWindowScroll();
  expect(places).toEqual([0]);
});

// A refetch of a held page sets the list fetching, and a near-end call made then is refused; the
// table makes that call once per count of rows held, so the list makes it again itself once the
// refetch settles.
test("nearing the end of the rows held while a held page reads again reads the next page once that read settles, and not before", async () => {
  // The second page starts with the first page's last row, CORE-100, and reads 101 rows.
  const refetch = Promise.withResolvers<ListIssuesV2Page>();
  let firstPageReads = 0;
  const { client, places } = drawList(async (place) => {
    if (place !== 0) return page(issues(51, 99), 150, 101);
    firstPageReads += 1;
    return firstPageReads === 1 ? page(issues(100), 150) : refetch.promise;
  });
  const table = await screen.findByRole("table", { name: "Issues table" });
  await waitFor(() => expect(drawnKeys()[0]).toBe("CORE-1"));
  // An event's read of the first page, held out.
  act(() => void client.invalidateQueries({ queryKey: ["issues-list"] }));
  await waitFor(() => expect(places).toEqual([0, 0]));
  // Rows 80 to 89 in view: within 20 of the last row held, while the first page reads again.
  scrollBoxTo(screen.getByTestId("issues-table-scroll"), 80 * LINE_PX);
  await endWindowScroll();
  expect(places).toEqual([0, 0]);
  await act(async () => refetch.resolve(page(issues(100), 150)));
  await waitFor(() => expect(places).toEqual([0, 0, 1]));
  await waitFor(() => expect(table).toHaveAttribute("aria-rowcount", String(1 + 150)));
});

/**
 * Moves `key` one row by Shift+`direction` in the list grouped by status, and answers every
 * offset its box was scrolled to. CORE-1 to CORE-9 are todo and CORE-10 to CORE-13 in progress:
 * lines 0 to 9, the todo heading and its rows, `LINE_PX` each, fill the 600 px box from its top;
 * line 10 is the in-progress heading and lines 11 to 14 its rows, drawn below the box in the
 * window's overscan. A line below the box is scrolled into view with its end at the box's bottom
 * edge (`align: "auto"`): to its end less 600. The press runs as in a browser: the cache's
 * observers hear of the placement a task later (`holdNotifications`), after the press's own
 * render of its announcement.
 */
async function scrollsOfMove(key: string, direction: "J" | "K"): Promise<unknown[]> {
  const rows = [...issues(9), ...issues(4, 9).map((row) => ({ ...row, status: "in_progress" }))];
  const gate = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(() => gate.promise);
  restores.push(() => patch.mockRestore());
  const { client } = drawList(
    async () => page(rows, rows.length),
    undefined,
    "/issues?group=status"
  );
  await waitFor(() => expect(drawnKeys()).toContain(key));
  const box = screen.getByTestId("issues-table-scroll");
  Object.defineProperty(box, "scrollHeight", { configurable: true, value: 60 + 15 * LINE_PX });
  const scrollTo = spyOn(box, "scrollTo").mockImplementation(() => {});
  restores.push(() => scrollTo.mockRestore());
  const row = document.querySelector<HTMLElement>(`[data-issue-key="${key}"]`);
  if (row === null) throw new Error(`the list drew no row for ${key}`);
  act(() => row.focus());
  const notices = holdNotifications();
  try {
    await userEvent.setup().keyboard(`{Shift>}${direction}{/Shift}`);
  } finally {
    notices.tell();
  }
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  const tops = scrollTo.mock.calls.map(([options]) => (options as ScrollToOptions).top);
  await act(async () => gate.resolve({ ...issuePick, key }));
  await waitFor(() => expect(client.getMutationCache().findAll({ status: "pending" })).toEqual([]));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  return tops;
}

// Shift+K on CORE-11 makes it the first row of its group, whose heading line `DataTable` keeps
// with that first row: the move scrolls to the row's own line, 11, not to the heading's, 10.
test("a move that makes a row below the view the first of its group scrolls its own line into view, not its group's heading", async () => {
  expect([...new Set(await scrollsOfMove("CORE-11", "K"))]).toEqual([12 * LINE_PX - 600]);
});

// Shift+J on CORE-11 moves it from line 12 to line 13: the move scrolls to the line the row
// stands at once the move is drawn, not the line it left, which would leave it below the view.
test("a move of a row below the view scrolls the line it moved to into view", async () => {
  expect([...new Set(await scrollsOfMove("CORE-11", "J"))]).toEqual([14 * LINE_PX - 600]);
});
