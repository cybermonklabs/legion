import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the bare touch a row's drag starts from, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { api, type ListIssuesV2Page } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { AuthenticatedUser } from "../../api/types";
import { IssuesTable } from "../project/IssuesTable";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { IssuesListPage } from "./IssuesListPage";
import type { ListIssue } from "./list-order";
import type { DeliveryRankAnswer } from "./list-rank";

// The shared Force start control on the rows of `/issues` (`ForceStartControl`, drawn by
// `IssueRow` for the Issues list across projects alone): which signed-in answers show it, the
// create a row's control sends and the result it shows, a press on it that stays its own, and
// the project table, which draws none.

// The project table's rows draw through the shared renderer, whose Markdown engine loads lazily,
// and the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: (() => void)[] = [];
afterEach(() => {
  // Last in, first out: the page comes off before the measurements it was drawn over.
  for (const restore of restores.splice(0).reverse()) restore();
  localStorage.clear();
});

const ID = "01234567-0000-4000-8000-000000000001";
const KEYS = ["CORE-1", "CORE-2", "CORE-3"];
const signedIn: AuthenticatedUser = {
  event_head: "0",
  kind: "user",
  login: "operator@example.com",
};
const granted: AuthenticatedUser = { ...signedIn, force_start: true };
const createPath = (key: string) => `/api/v2/issues/${key}/force-start-requests`;

/** One issue as the listings answer it: `CORE-<n>` in the board order of `n`. */
function issue(number: number): ListIssue {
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
    closed_at: null,
  };
}

const ISSUES = KEYS.map((_, index) => issue(index + 1));

/** The route the page is at, which a row that opened would change. */
function RouteShown(): ReactNode {
  const location = useLocation();
  return <output data-testid="route">{location.pathname}</output>;
}

/** A query client holding `user` as the signed-in answer AuthGate read. */
function signedInAs(user: AuthenticatedUser): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, user);
  return client;
}

/** Gives the box 600 px and each drawn line 64 px, as a window would lay them out (happy-dom
 *  lays nothing out), so the virtualizer draws every row. */
function layOut(): void {
  for (const name of ["clientHeight", "offsetHeight"] as const) {
    const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get() {
        if (this.dataset.testid === "issues-table-scroll") return 600;
        if (name === "offsetHeight" && this.dataset.index !== undefined) return 64;
        return descriptor?.get?.call(this) ?? 0;
      },
    });
    restores.push(() => {
      if (descriptor) Object.defineProperty(HTMLElement.prototype, name, descriptor);
      else Reflect.deleteProperty(HTMLElement.prototype, name);
    });
  }
}

/** Draws `/issues` over `CORE-1` to `CORE-3`, in board order, through `client`. The sign-in read
 *  is answered with the grant, so a row that read it again would find it (`authRead`). */
function drawList(client: QueryClient) {
  layOut();
  const list = spyOn(api, "listIssuesV2").mockResolvedValue({
    items: ISSUES,
    limit: 100,
    offset: 0,
    total: ISSUES.length,
    visible_projects: ["CORE"],
  } satisfies ListIssuesV2Page);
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
  const authRead = spyOn(api, "whoAmI").mockResolvedValue(granted);
  const view = render(
    <MemoryRouter initialEntries={["/issues"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <RouteShown />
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
    authRead.mockRestore();
  });
  return { authRead };
}

/** The rows the list draws now, by key. */
const drawnKeys = () =>
  [...document.querySelectorAll("[data-issue-key]")].map((row) =>
    row.getAttribute("data-issue-key")
  );

function listRow(key: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-issue-key="${key}"]`);
  if (row === null) throw new Error(`the list drew no row for ${key}`);
  return row;
}

const forceStarts = () => screen.queryAllByRole("button", { name: /^Force start / });

/** The head cells the table draws after its columns: the room it keeps for a row's control. */
const trailingHeads = () =>
  screen
    .getByRole("table", { name: "Issues table" })
    .querySelectorAll("thead th:not([data-column])");

/** Answers each Force start create, by its path, when the row says how. */
function holdCreates() {
  const answers = new Map<string, (answer: unknown) => void>();
  const send = spyOn(api, "send").mockImplementation((request) => {
    const { promise, resolve } = Promise.withResolvers<unknown>();
    answers.set(request.path, resolve);
    return promise as never;
  });
  restores.push(() => send.mockRestore());
  const sent = () => send.mock.calls.map(([{ body, method, path }]) => ({ body, method, path }));
  const answer = async (key: string, result: object) => {
    const resolve = answers.get(createPath(key));
    if (resolve === undefined) throw new Error(`no Force start create for ${key} is out`);
    await act(async () => resolve({ issue: key, request_id: ID, ...result }));
  };
  return { answer, send, sent };
}

/** The result a row's control shows, in the cell the control is drawn in. */
function resultOf(control: HTMLElement): Promise<HTMLElement> {
  const cell = control.closest("td");
  if (cell === null) throw new Error("the control is drawn in no cell of its row");
  return within(cell).findByRole("status");
}

test("a granted answer shows one Force start control on each List row, from the cached answer", async () => {
  const { authRead } = drawList(signedInAs(granted));
  await waitFor(() => expect(drawnKeys()).toEqual(KEYS));
  for (const key of KEYS) {
    const controls = within(listRow(key)).getAllByRole("button", { name: /^Force start / });
    expect(controls.map((control) => control.getAttribute("aria-label"))).toEqual([
      `Force start ${key}`,
    ]);
  }
  expect(forceStarts()).toHaveLength(KEYS.length);
  expect(trailingHeads()).toHaveLength(1);
  // Every row's control observes the answer AuthGate read; none reads it again.
  expect(authRead).not.toHaveBeenCalled();
});

for (const [label, seed] of [
  ["an answer without the grant", async () => signedInAs({ ...signedIn, force_start: false })],
  ["an answer from a server without the field", async () => signedInAs(signedIn)],
  [
    "a failed sign-in read, over the grant it had cached",
    async () => {
      const client = signedInAs(granted);
      const failed = spyOn(api, "whoAmI").mockRejectedValue(new Error("sign-in read failed"));
      await client.fetchQuery(whoAmIQuery()).catch(() => undefined);
      failed.mockRestore();
      expect(client.getQueryState(whoAmIQuery().queryKey)?.status).toBe("error");
      expect(client.getQueryData<AuthenticatedUser>(whoAmIQuery().queryKey)).toEqual(granted);
      return client;
    },
  ],
] as const) {
  test(`${label} shows no Force start control on any List row and keeps no room for one`, async () => {
    drawList(await seed());
    await waitFor(() => expect(drawnKeys()).toEqual(KEYS));
    expect(forceStarts()).toEqual([]);
    expect(trailingHeads()).toHaveLength(0);
  });
}

test("a click on a row's control sends that row's create alone and shows the daemon's result in that row", async () => {
  const creates = holdCreates();
  drawList(signedInAs(granted));
  await waitFor(() => expect(drawnKeys()).toEqual(KEYS));
  const control = within(listRow("CORE-2")).getByRole("button", { name: "Force start CORE-2" });
  await userEvent.setup().click(control);
  await waitFor(() => expect(creates.send).toHaveBeenCalledTimes(1));
  expect(creates.sent()).toEqual([{ body: {}, method: "POST", path: createPath("CORE-2") }]);
  await creates.answer("CORE-2", {
    code: "DEPENDENCY_UNFINISHED",
    message: "CORE-1 is not done.",
    state: "refused",
  });
  const result = await resultOf(control);
  expect(result.textContent).toContain("Refused: DEPENDENCY_UNFINISHED: CORE-1 is not done.");
  expect(result.textContent).toContain(ID);
  expect(result.textContent).not.toContain("Started.");
  for (const key of ["CORE-1", "CORE-3"]) {
    expect(within(listRow(key)).queryByText(/Refused|Started|Pending/)).toBeNull();
  }
  // The create is the only write: no rank or other change of a row went with it.
  expect(creates.sent()).toHaveLength(1);
  expect(drawnKeys()).toEqual(KEYS);
});

test("a press on a row's control is the control's own: it lifts, moves, opens and selects no row", async () => {
  const creates = holdCreates();
  drawList(signedInAs(granted));
  await waitFor(() => expect(drawnKeys()).toEqual(KEYS));
  const row = listRow("CORE-2");
  // In board order the whole row is the grip of its drag (`SortableListRow`).
  expect(row).toHaveAttribute("data-list-drag-handle", "CORE-2");
  const control = within(row).getByRole("button", { name: "Force start CORE-2" });
  // What the row's drag announces once it picks a row up: dnd-kit's own words, which
  // `ListMoveRows` keeps.
  const lifted = () => screen.queryByText(/^Picked up draggable item/) !== null;
  // A touch held past the 150 ms that starts the row's drag (`ListMoveRows`): a bare touch, which
  // user-event has no form for.
  fireEvent.touchStart(control, { touches: [{ clientX: 10, clientY: 10 }] });
  await act(() => Bun.sleep(200));
  expect(lifted(), "the touch lifted the row").toBe(false);
  expect(row.style.transform, "the touch moved the row").toBe("");
  fireEvent.touchEnd(control, { changedTouches: [{ clientX: 10, clientY: 10 }] });
  const user = userEvent.setup();
  // A mouse press that wanders 70 px while held, far past the 8 px that starts the row's drag.
  await user.pointer([
    { keys: "[MouseLeft>]", target: control, coords: { x: 10, y: 10 } },
    { target: control, coords: { x: 10, y: 40 } },
    { target: control, coords: { x: 10, y: 80 } },
  ]);
  expect(lifted(), "the mouse press lifted the row").toBe(false);
  expect(row.style.transform, "the mouse press moved the row").toBe("");
  await user.pointer({ keys: "[/MouseLeft]", target: control });
  // The press was the control's: its click sent the create, which a drag would have swallowed.
  await waitFor(() => expect(creates.sent()).toHaveLength(1));
  // Enter on another row's control presses that control, and opens no row.
  const other = within(listRow("CORE-3")).getByRole("button", { name: "Force start CORE-3" });
  act(() => other.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(creates.sent()).toHaveLength(2));
  expect(creates.sent()).toEqual([
    { body: {}, method: "POST", path: createPath("CORE-2") },
    { body: {}, method: "POST", path: createPath("CORE-3") },
  ]);
  expect(drawnKeys()).toEqual(KEYS);
  expect(lifted()).toBe(false);
  expect(screen.getByTestId("route").textContent).toBe("/issues");
  // The List selects no row, and neither press marked one.
  expect(document.querySelectorAll('[aria-selected="true"]')).toHaveLength(0);
  await creates.answer("CORE-2", { state: "started" });
  await creates.answer("CORE-3", { state: "started" });
  expect((await resultOf(control)).textContent).toContain("Started.");
});

test("the project table draws no Force start control, even for a granted answer", async () => {
  layOut();
  const client = signedInAs(granted);
  const listing = spyOn(api, "listIssues").mockResolvedValue(ISSUES);
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const registry = spyOn(api, "listAgents").mockResolvedValue([]);
  const authRead = spyOn(api, "whoAmI").mockResolvedValue(granted);
  // As `ProjectPage` draws it.
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE/issues"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssuesTable listing={{ project: "CORE" }} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  restores.push(() => {
    view.unmount();
    client.clear();
    listing.mockRestore();
    state.mockRestore();
    registry.mockRestore();
    authRead.mockRestore();
  });
  // Every row drawn, in whatever order the project's view sorts them.
  await waitFor(() =>
    expect(
      [...document.querySelectorAll("[data-issue-row]")]
        .map((row) => row.getAttribute("data-issue-row"))
        .sort()
    ).toEqual(KEYS)
  );
  expect(forceStarts()).toEqual([]);
});
