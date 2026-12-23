import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type {
  ColumnDef,
  ColumnFiltersState,
  GroupingState,
  PaginationState,
  SortingState,
} from "@tanstack/react-table";
// biome-ignore lint/style/noRestrictedImports: each case reads the hand-off right after the press, in the task the press is made in: a press that holds nothing is armed only until a frame and a task after it, and user-event waits a task after every press it makes, which leaves no form for that read.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { disarm } from "../__tests__/armed-press";
import { layOutBar, layOutLine } from "../__tests__/chips-line";
import { DEPLOY_NAMES, DEPLOY_NOUN } from "../__tests__/deploy-table";
import { jump, realClock, settle } from "../__tests__/fake-clock";
import { afterFrameAndTasks } from "../__tests__/frames";
import { panelOf } from "../__tests__/list-picks";
import {
  type FakeLiveSocket,
  installFakeLiveSockets,
  snapshotFrame,
} from "../__tests__/live-socket-harness";
import { answerRegistry } from "../__tests__/registry-states";
import { installResizeObserver } from "../__tests__/scroll-box";
import { ApiError, api } from "../api/client";
import type {
  Agent,
  DeliveryMeasuresResponse,
  DeliveryTimelineWithMeasures,
  Issue,
  IssueDetails,
  IssueSummary,
} from "../api/types";
import { AgentsPage } from "../features/agents/AgentsPage";
import { DeliveryPage } from "../features/delivery/DeliveryPage";
import { idlePriorityWrite, mockHeaderReads } from "../features/issue/header-fixture";
import { IssueHeader } from "../features/issue/IssueHeader";
import { stateForIssue } from "../features/issue/pins";
import { claimIssue } from "../features/issue-page/issue-fixtures";
import { MarginProvider } from "../features/margin/margin-context";
import { IssuesTable } from "../features/project/IssuesTable";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { PendingWritesIndicator } from "../features/writes/PendingWritesIndicator";
import { plainWrite, writesOf } from "../features/writes/write-store";
import { ControlRow } from "./ControlRow";
import { DataTable, DataTableCells, useDataTable } from "./DataTable";
import { DisplayMenu } from "./DisplayMenu";
import { causedByReader } from "./focus-place";
import { PanelTrigger } from "./PanelTrigger";
import { ROW_MARKER } from "./row-marker";
import { SelectionBar } from "./SelectionBar";
import { useTableLayout } from "./table-layout";

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
  disarm();
});

function draw(tree: ReactNode): void {
  const view = render(tree);
  restores.push(() => view.unmount());
}

/**
 * Expects `press` - a click on `control` unless a case names another - to arm the hand-off for
 * `control`: no loss of it was the reader's before the press, and one is right after it, in the
 * task the press was made in (`causedByReader`).
 */
function expectArms(control: Element, press: () => void = () => fireEvent.click(control)): void {
  expect(causedByReader(control)).toBe(false);
  press();
  expect(causedByReader(control)).toBe(true);
}

const ICON = <svg aria-hidden="true" />;

function FilterRow({ names }: { readonly names: readonly string[] }): ReactNode {
  const [on, setOn] = useState(names);
  const [archived, setArchived] = useState(false);
  const [unread, setUnread] = useState(true);
  const [filterOpen, setFilterOpen] = useState(false);
  return (
    <ControlRow
      actions={[
        ...(archived
          ? []
          : [{ icon: ICON, label: "Archive all", onPress: () => setArchived(true) }]),
        ...(unread
          ? [{ icon: ICON, label: "Mark all read", more: true, onPress: () => setUnread(false) }]
          : []),
      ]}
      chips={on.map((label) => ({
        label,
        remove: () => setOn((chips) => chips.filter((chip) => chip !== label)),
      }))}
      clear={on.length === 0 ? undefined : () => setOn([])}
      main={{ icon: ICON, label: "New message", onPress: () => undefined }}
      search={{ label: "Search", onChange: () => undefined, value: "" }}
      trigger={{
        children: () => <p>The fields.</p>,
        count: on.length,
        onOpenChange: setFilterOpen,
        open: filterOpen,
        stacked: true,
      }}
    />
  );
}

const FOUR_CHIPS = { Alpha: 100, Beta: 100, Delta: 100, Gamma: 100 };

test("ControlRow: a chip's ×, pressed on its glyph, arms the bar's hand-off", () => {
  draw(<FilterRow names={["Alpha", "Beta"]} />);
  const chip = screen.getByRole("button", { name: "Remove Beta filter" });
  const glyph = within(chip).getByText("×");
  // The arm is read in the task the click is made in, which user-event's own click waits past.
  expectArms(chip, () => fireEvent.click(glyph));
});

test("ControlRow: Clear filters arms the bar's hand-off", () => {
  draw(<FilterRow names={["Alpha", "Beta"]} />);
  expectArms(screen.getByRole("button", { name: "Clear filters" }));
});

test("ControlRow: +N more arms the bar's hand-off", () => {
  restores.push(layOutLine({ width: 300 }, FOUR_CHIPS));
  draw(<FilterRow names={["Alpha", "Beta", "Gamma", "Delta"]} />);
  expectArms(screen.getByRole("button", { name: "2 more filters" }));
});

test("ControlRow: a chip in the panel +N more opens arms the bar's hand-off", async () => {
  const user = userEvent.setup();
  restores.push(layOutLine({ width: 300 }, FOUR_CHIPS));
  draw(<FilterRow names={["Alpha", "Beta", "Gamma", "Delta"]} />);
  await user.click(screen.getByRole("button", { name: "2 more filters" }));
  const panel = screen.getByRole("dialog", { name: "2 more filters" });
  expectArms(within(panel).getByRole("button", { name: "Remove Delta filter" }));
});

test("ControlRow: a chip in the Filter panel arms the bar's hand-off", async () => {
  const user = userEvent.setup();
  draw(<FilterRow names={["Alpha", "Beta"]} />);
  await user.click(screen.getByRole("button", { name: "Filter · 2" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  expectArms(within(panel).getByRole("button", { name: "Remove Alpha filter" }));
});

test("ControlRow: a page's action in the bar's line, which goes once it has run, arms the bar's hand-off", () => {
  draw(<FilterRow names={[]} />);
  expectArms(screen.getByRole("button", { name: "Archive all" }));
});

test("ControlRow: an item of More - Mark all read, kept there, and an action the narrow bar moved there - arms the hand-off on More", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  restores.push(() => sizes.restore());
  restores.push(layOutBar({ width: 390 }));
  draw(<FilterRow names={[]} />);
  for (const name of ["Archive all", "Mark all read"]) {
    const more = screen.getByRole("button", { name: "More" });
    await user.click(more);
    const item = within(screen.getByRole("menu", { name: "More" })).getByRole("menuitem", {
      name,
    });
    await afterFrameAndTasks();
    // The arm is read in the task the click is made in, which user-event's own click waits past.
    expectArms(more, () => fireEvent.click(item));
    disarm();
  }
});

interface Deploy {
  readonly id: string;
  readonly service: string;
}

const DEPLOY_COLUMNS: ColumnDef<Deploy>[] = [
  { accessorFn: (row) => row.id, enableColumnFilter: false, header: "Deploy", id: "deploy" },
  { accessorFn: (row) => row.service, enableColumnFilter: false, header: "Service", id: "service" },
];

function Deploys(): ReactNode {
  const [sorting, setSorting] = useState<SortingState>([]);
  const [grouping, setGrouping] = useState<GroupingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const [globalFilter, setGlobalFilter] = useState("");
  const [pagination, setPagination] = useState<PaginationState>({ pageIndex: 0, pageSize: 25 });
  const [rolledBack, setRolledBack] = useState<ReadonlySet<string>>(new Set());
  const layout = useTableLayout("inventory-deploys", {
    ids: ["deploy", "service"],
    rowAttribute: "data-deploy-row",
  });
  const state = { columnFilters, globalFilter, grouping, pagination, sorting };
  const model = useDataTable<Deploy>({
    columns: DEPLOY_COLUMNS,
    getRowId: (row) => row.id,
    layout,
    names: DEPLOY_NAMES,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: setGlobalFilter,
    onGroupingChange: setGrouping,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rows: [
      { id: "d1", service: "billing" },
      { id: "d2", service: "search" },
    ],
    state,
    viewKey: JSON.stringify(state),
  });
  return (
    <DataTable
      empty="No deploys match."
      filterCounts={new Map()}
      label="Deploys"
      model={model}
      noun={DEPLOY_NOUN}
      onOpenFilterChange={() => undefined}
      openFilter={undefined}
      renderGroup={() => null}
      renderRow={({ row, index, measure }) => (
        <tr data-deploy-row={row.id} data-index={index} key={row.id} ref={measure} tabIndex={-1}>
          <DataTableCells
            row={row}
            trailing={
              rolledBack.has(row.id) ? null : (
                <button
                  onClick={() => setRolledBack((done) => new Set(done).add(row.id))}
                  type="button"
                >
                  Roll back {row.id}
                </button>
              )
            }
          />
        </tr>
      )}
      scrollTestId="inventory-deploys-scroll"
      trailingWidth={104}
    />
  );
}

function scrollBoxHeight(testId: string): void {
  const height = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === testId ? 600 : (height?.get?.call(this) ?? 0);
    },
  });
  restores.push(() => {
    if (height) Object.defineProperty(HTMLElement.prototype, "clientHeight", height);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    localStorage.clear();
  });
}

test("DataTable: a row's own action arms the table's hand-off", async () => {
  scrollBoxHeight("inventory-deploys-scroll");
  draw(<Deploys />);
  expectArms(await screen.findByRole("button", { name: "Roll back d2" }));
});

function AuthorPanel(): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <PanelTrigger label="Filter" onOpenChange={setOpen} open={open}>
      {() => <button type="button">Author</button>}
    </PanelTrigger>
  );
}

test("PanelTrigger: a control in the panel arms the panel's hand-off", async () => {
  const user = userEvent.setup();
  draw(<AuthorPanel />);
  await user.click(screen.getByRole("button", { name: "Filter" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  expectArms(within(panel).getByRole("button", { name: "Author" }));
});

function ViewMenu({
  closeOnChoice = false,
  onChoice = () => undefined,
}: {
  readonly closeOnChoice?: boolean;
  readonly onChoice?: (value: string) => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <DisplayMenu
      closeOnChoice={closeOnChoice}
      label="View"
      onOpenChange={setOpen}
      open={open}
      sections={[
        {
          id: "sort",
          label: "Sort by",
          onChange: onChoice,
          onChosenPress: onChoice,
          options: [
            { label: "Newest first", value: "newest" },
            { label: "Urgency", value: "urgency" },
          ],
          value: "urgency",
        },
      ]}
    />
  );
}

test("DisplayMenu: a choice in its panel, made through PanelTrigger, arms the panel's hand-off", async () => {
  const user = userEvent.setup();
  draw(<ViewMenu />);
  await user.click(screen.getByRole("button", { name: "View" }));
  expectArms(screen.getByRole("radio", { name: "Newest first" }));
});

test.each(["pointer", "Enter", "Space", "ArrowUp"] as const)(
  "DisplayMenu: a closeOnChoice choice does not arm the panel's hand-off: %s",
  async (press) => {
    const user = userEvent.setup();
    const choices: { armed: boolean; value: string }[] = [];
    const noteChoice = (value: string) => {
      const panel = screen.getByRole("dialog", { name: "View" });
      choices.push({ armed: causedByReader(panel), value });
    };
    draw(<ViewMenu closeOnChoice onChoice={noteChoice} />);
    await user.click(screen.getByRole("button", { name: "View" }));
    const panel = screen.getByRole("dialog", { name: "View" });
    expect(causedByReader(panel)).toBe(false);
    if (press === "pointer") {
      await user.click(screen.getByRole("radio", { name: "Newest first" }));
    } else if (press === "Enter") {
      act(() => screen.getByRole("radio", { name: "Newest first" }).focus());
      await user.keyboard("{Enter}");
    } else {
      await user.keyboard(press === "Space" ? " " : "{ArrowUp}");
    }
    expect(choices).toEqual([{ armed: false, value: press === "Space" ? "urgency" : "newest" }]);
  }
);

function MarkedRows(): ReactNode {
  return (
    <>
      {["CORE-1", "CORE-2", "CORE-3"].map((key) => (
        <div key={key} {...ROW_MARKER}>
          <input aria-label={`Select ${key}`} type="checkbox" />
        </div>
      ))}
      <SelectionBar count={1} label="Selected rows" marked={() => []} returnFocus={() => null}>
        <button type="button">Clear selection</button>
      </SelectionBar>
    </>
  );
}

test("SelectionBar: an action of the bar arms the bar's hand-off", () => {
  draw(<MarkedRows />);
  expectArms(screen.getByRole("button", { name: "Clear selection" }));
});

test("SelectionBar: a row's mark, outside the bar, arms the bar's hand-off while the bar is drawn", () => {
  draw(<MarkedRows />);
  expectArms(screen.getByRole("checkbox", { name: "Select CORE-2" }));
});

function EscapableBar(): ReactNode {
  const [count, setCount] = useState(1);
  return (
    <>
      {["CORE-1", "CORE-2", "CORE-3"].map((key) => (
        <div key={key} {...ROW_MARKER}>
          <input aria-label={`Select ${key}`} type="checkbox" />
        </div>
      ))}
      <SelectionBar
        count={count}
        label="Selected rows"
        marked={() => []}
        returnFocus={() => screen.getByRole("checkbox", { name: "Select CORE-2" })}
      >
        <button
          onKeyDown={(event) => {
            if (event.key === "Escape") setCount(0);
          }}
          type="button"
        >
          Move to
        </button>
      </SelectionBar>
    </>
  );
}

// Escape empties hands the focus to what the page names, not to the body.
test("SelectionBar: Escape from a control inside the bar arms the bar's hand-off, and the bar it empties hands the focus to what returnFocus names", () => {
  draw(<EscapableBar />);
  const move = screen.getByRole("button", { name: "Move to" });
  act(() => move.focus());
  expectArms(move, () => fireEvent.keyDown(move, { key: "Escape" }));
  expect(screen.queryByRole("toolbar")).toBeNull();
  expect(screen.getByRole("checkbox", { name: "Select CORE-2" })).toHaveFocus();
});

async function drawPendingWrites(): Promise<void> {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  draw(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  const writes = writesOf(client);
  const verdict = new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });
  act(() => {
    for (const [label, write] of [
      ["CORE-1 set to done", () => Promise.reject(verdict)],
      ["CORE-2 set to done", () => new Promise<never>(() => undefined)],
    ] as const) {
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label,
          method: "PATCH",
          presentation: "indicator",
          write,
        })
        .catch(() => undefined);
    }
  });
  await jump(SEND_DEADLINE_MS);
}

for (const press of ["Stop trying", "Retry", "Discard"]) {
  test(`PendingWritesIndicator: ${press} arms the panel's hand-off`, async () => {
    jest.useFakeTimers();
    restores.push(realClock);
    await drawPendingWrites();
    expectArms(within(screen.getByTestId("pending-writes")).getByRole("button", { name: press }));
    await act(() => settle());
  });
}

function mainContent(): HTMLElement {
  const navigation = document.createElement("a");
  navigation.href = "/";
  navigation.textContent = "Inbox";
  const main = document.createElement("main");
  document.body.append(navigation, main);
  restores.push(() => {
    main.remove();
    navigation.remove();
  });
  return main;
}

function drawPage(page: ReactNode, url: string, client = plainClient()): () => void {
  const view = render(
    <MemoryRouter initialEntries={[url]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>{page}</KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>,
    { container: mainContent() }
  );
  let unmounted = false;
  const unmount = () => {
    if (unmounted) return;
    unmounted = true;
    view.unmount();
    client.clear();
  };
  restores.push(unmount);
  return unmount;
}

function plainClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function answering(...spies: { mockRestore(): void }[]): void {
  restores.push(() => {
    for (const spy of spies) spy.mockRestore();
  });
}

const now = Date.now();

const AGENTS = [
  {
    capabilities: ["aside", "btw"],
    dir: "/workspaces/planner",
    host: "build-host",
    last_activity: new Date(now - 60_000).toISOString(),
    last_seen: now - 30_000,
    machine_id: "build-host",
    open_asks: 0,
    roles: ["planner"],
    session_id: "planner-session",
    state: "running",
    title: "Planner",
  },
  {
    capabilities: ["aside"],
    dir: "/workspaces/reviewer",
    host: "review-host",
    last_activity: new Date(now - 10 * 60_000).toISOString(),
    last_seen: now - 5 * 60_000,
    machine_id: "review-host",
    open_asks: 0,
    roles: [],
    session_id: "reviewer-session",
    state: "running",
    title: "Reviewer",
  },
] satisfies Agent[];

async function drawAgents(): Promise<HTMLElement> {
  answering(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "listAgents").mockResolvedValue(AGENTS),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({})
  );
  drawPage(<AgentsPage />, "/agents");
  const region = await screen.findByRole("region", { name: "Agents" });
  await within(region).findByRole("heading", { name: "Planner" });
  return region;
}

function selectAll(region: HTMLElement): HTMLElement {
  return within(region).getByRole("checkbox", { name: "Select all matching agents" });
}

test("AgentsPage: the header's select-all arms the header's hand-off", async () => {
  const region = await drawAgents();
  expectArms(selectAll(region));
});

test("AgentsPage: the header's Clear selection arms the header's hand-off", async () => {
  const user = userEvent.setup();
  const region = await drawAgents();
  await user.click(selectAll(region));
  expectArms(within(region).getByRole("button", { name: "Clear selection" }));
});

test("AgentsPage: Clear selection hands its focus to the select-all checkbox, and with no row matching walks back to the Filter button", async () => {
  const user = userEvent.setup();
  const region = await drawAgents();
  const header = selectAll(region);
  const search = within(region).getByRole("searchbox", { name: "Search agents" });
  const clear = () => within(region).getByRole("button", { name: "Clear selection" });
  await user.click(header);
  act(() => clear().focus());
  await user.keyboard("{Enter}");
  expect(within(region).queryByRole("button", { name: "Clear selection" })).toBeNull();
  expect(header).toHaveFocus();
  await user.click(header);
  await user.click(search);
  await user.paste("nothing matches this");
  await waitFor(() => expect(header).toBeDisabled());
  act(() => clear().focus());
  await user.keyboard("{Enter}");
  expect(within(region).queryByRole("button", { name: "Clear selection" })).toBeNull();
  await waitFor(() => expect(within(region).getByRole("button", { name: "Filter" })).toHaveFocus());
  expect(search).not.toHaveFocus();
  expect(screen.getByRole("link", { name: "Inbox" })).not.toHaveFocus();
});

const DELIVERY_URL =
  "/delivery?mode=list&from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z";
const BRUSHED_URL = `${DELIVERY_URL}&ws=${encodeURIComponent("2024-06-01T06:00:00.000Z")}&we=${encodeURIComponent("2024-06-01T12:00:00.000Z")}`;

const EMPTY_FRESHNESS: DeliveryTimelineWithMeasures["freshness"] = {
  last_error: null,
  last_event_at: null,
  last_reconcile_at: null,
  unfetchable_count: 0,
};

const EMPTY_MEASURES: DeliveryMeasuresResponse = {
  window: { from: "2024-06-01T00:00:00Z", to: "2024-06-02T00:00:00Z" },
  computed_at: "2024-06-02T00:00:00Z",
  measures: {
    deploy_frequency: {
      successful_deploys: 0,
      deploys_with_prs: 0,
      per_day: 0,
      with_prs_per_day: 0,
    },
    lead_time: {
      merge_to_production: { median_minutes: null, p90_minutes: null, max_minutes: null },
      first_commit_to_production: { median_minutes: null, p90_minutes: null, max_minutes: null },
      opened_to_production: { median_minutes: null, p90_minutes: null, max_minutes: null },
      opened_to_merge: { median_minutes: null, p90_minutes: null, max_minutes: null },
    },
    change_failure_rate: {
      per_pr: { confirmed: 0, pending: 0, rejected: 0, reverts: 0, total: 0, rate: 0 },
      per_deploy: {
        confirmed: 0,
        pending: 0,
        rejected: 0,
        reverts: 0,
        total: 0,
        rate: 0,
        confirmed_or_pending: 0,
        upper_bound_rate: 0,
      },
    },
    time_to_restore: { median_minutes: null },
    rework_share: 0,
    deploy_run_success: { concluded: 0, reached_production: 0, cancelled: 0, rate: null },
    daily: [],
  },
  flags_source: "none",
  unowned_p0: [],
  targets: {
    deploys_per_day: 20,
    change_failure_rate: 0.05,
    merge_to_production_minutes: 45,
    opened_to_merge_median_minutes: 60,
    deploy_run_success_rate: 0.9,
    unowned_p0: 0,
  },
  status: {
    deploys_per_day: false,
    change_failure_rate: null,
    change_failure_rate_upper_bound: null,
    merge_to_production_median: null,
    merge_to_production: null,
    opened_to_merge: null,
    deploy_run_success: null,
    unowned_p0: true,
  },
  freshness: EMPTY_FRESHNESS,
};

const EMPTY_TIMELINE: DeliveryTimelineWithMeasures = {
  color_counts: { repo: {}, author: {}, priority: {}, component: {}, parent_agent: {} },
  components: {},
  facet_counts: {
    repo: {},
    parent_agent: {},
    session: {},
    issue: {},
    priority: {},
    component: {},
    author: {},
    rework: {},
    deployed: {},
  },
  freshness: EMPTY_FRESHNESS,
  issue_titles: {},
  measures: EMPTY_MEASURES,
  prs: [],
  runs: [],
  session_groups: [],
  session_pr_counts: {},
  session_titles: {},
  waiting: [],
  window: { from: "2024-06-01T00:00:00Z", to: "2024-06-02T00:00:00Z" },
};

async function drawDelivery(url: string): Promise<() => void> {
  const sockets = installFakeLiveSockets();
  restores.push(() => sockets.restore());
  const unmount = drawPage(<DeliveryPage />, url);
  await waitFor(() => expect(sockets.sockets.length).toBeGreaterThan(0));
  const socket: FakeLiveSocket = sockets.latest();
  act(() => socket.open());
  const timeline = await waitFor(() => socket.subscribed("timeline"));
  act(() => socket.receive(snapshotFrame(timeline.sub, EMPTY_TIMELINE)));
  return unmount;
}

test("DeliveryPage: the header's clear brush window arms the header's hand-off", async () => {
  const unmount = await drawDelivery(BRUSHED_URL);
  try {
    expectArms(await screen.findByRole("button", { name: "clear brush window" }));
  } finally {
    unmount();
  }
});

test("DeliveryPage: a pick in the header's Window list arms the header's hand-off", async () => {
  const user = userEvent.setup();
  const unmount = await drawDelivery(DELIVERY_URL);
  try {
    const trigger = await screen.findByLabelText("Window");
    await user.click(trigger);
    expectArms(await within(panelOf(trigger)).findByRole("option", { name: "Last 84 days" }));
  } finally {
    unmount();
  }
});

const CLAIMED: IssueDetails = {
  ...claimIssue,
  artifacts: [],
  children: [],
  claim: { actor: { id: "alice", kind: "user" }, at: "2026-09-24T06:00:00Z" },
  design_gates: [],
  holder_state: null,
  last_seen: null,
  open_asks: [],
  progress: { tasks: null, children: null },
  referenced_by_count: 0,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  takeable_at: null,
};

test("IssueHeader: Release arms the Attention group's hand-off", async () => {
  restores.push(mockHeaderReads());
  answering(
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "releaseIssueClaim").mockReturnValue(new Promise(() => undefined))
  );
  drawPage(
    <MarginProvider>
      <IssueHeader
        documentArtifact={undefined}
        isClosed={false}
        issue={CLAIMED}
        priorityWrite={idlePriorityWrite}
        state={stateForIssue(undefined, CLAIMED.key)}
      />
    </MarginProvider>,
    `/issues/${CLAIMED.key}`
  );
  expectArms(await screen.findByRole("button", { name: `Release the claim on ${CLAIMED.key}` }));
  await act(() => settle());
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

function drawList(issues: IssueSummary[], search = "", open?: Promise<IssueSummary[]>): void {
  const registry = answerRegistry([]);
  answering(
    spyOn(api, "listIssues").mockImplementation(async (options = {}) => {
      if (options.open && open) return open;
      return issues.filter((each) => !options.open || each.status !== "done");
    }),
    spyOn(api, "getMyState").mockResolvedValue({}),
    registry.listAgents,
    registry.listAgentStates,
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" })
  );
  scrollBoxHeight("issues-table-scroll");
  const client = plainClient();
  client.setQueryData(["whoami"], { event_head: "0", login: "alice", kind: "user" });
  drawPage(<IssuesTable listing={{ project: "CORE" }} />, `/projects/CORE/issues${search}`, client);
}

async function openStatusFilter(user: UserEvent, open?: Promise<IssueSummary[]>) {
  drawList(
    [issue("CORE-1"), issue("CORE-2", { status: "done" })],
    "?status=done&status=todo",
    open
  );
  await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  const box = await screen.findByRole("combobox", { name: "Search Status" });
  expect(box).toHaveFocus();
  return box;
}

test("the List: a column filter's trigger in the table's head arms the List's hand-off", async () => {
  drawList([issue("CORE-1")]);
  expectArms(await screen.findByRole("button", { name: /^Filter Status/ }));
});

test("the List: a pick in a column filter's list, portalled out of the List, arms the List's hand-off", async () => {
  const user = userEvent.setup();
  await openStatusFilter(user);
  expectArms(screen.getByRole("option", { name: /^Done/ }));
});

test("the List: a column filter pick made by Enter in its text box arms the List's hand-off", async () => {
  const user = userEvent.setup();
  const box = await openStatusFilter(user);
  await user.paste("Done");
  // The arm is read in the task the key is pressed in, which user-event's keyboard waits past.
  expectArms(box, () => fireEvent.keyDown(box, { key: "Enter" }));
});

async function interruptedList(): Promise<HTMLElement> {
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
  answering(spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1") as never));
  drawList([issue("CORE-1")]);
  return screen.findByRole("region", { name: "Interrupted table action" });
}

async function duplicateEpicList(user: UserEvent): Promise<HTMLElement> {
  answering(
    spyOn(api, "createIssue").mockImplementation(async (input) => {
      if (!input.force) {
        throw new ApiError(409, {
          code: "POSSIBLE_DUPLICATE",
          error: "Possible duplicate of CORE-9",
        });
      }
      return savedIssue("CORE-9");
    }),
    spyOn(api, "send").mockResolvedValue(savedIssue("CORE-1"))
  );
  drawList([issue("CORE-1")]);
  await user.click(await screen.findByRole("checkbox", { name: "Select CORE-1" }));
  await user.click(screen.getByRole("button", { name: "New epic from these" }));
  const dialog = await screen.findByRole("dialog", { name: /epic/i });
  await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Existing epic");
  await user.click(within(dialog).getByRole("button", { name: "Create epic" }));
  return screen.findByRole("alert");
}

async function noticeSettled(region: HTMLElement): Promise<void> {
  await waitFor(() => expect(region.isConnected).toBe(false));
  await act(() => settle());
}

for (const press of ["Finish", "Dismiss"]) {
  test(`the List: the interrupted action's ${press} arms the List's hand-off`, async () => {
    const recovery = await interruptedList();
    expectArms(within(recovery).getByRole("button", { name: press }));
    await noticeSettled(recovery);
  });
}

for (const press of ["Create anyway", "Cancel new epic"]) {
  test(`the List: the possible duplicate's ${press} arms the List's hand-off`, async () => {
    const user = userEvent.setup();
    const duplicate = await duplicateEpicList(user);
    expectArms(within(duplicate).getByRole("button", { name: press }));
    await noticeSettled(duplicate);
  });
}

for (const way of ["a pointer's pick", "Enter in its text box"]) {
  test(`the List: a column filter pick by ${way} that sends the List to read its issues walks back to the toolbar's View menu`, async () => {
    const user = userEvent.setup();
    const open = Promise.withResolvers<IssueSummary[]>();
    await openStatusFilter(user, open.promise);
    if (way === "a pointer's pick") {
      await user.click(screen.getByRole("option", { name: /^Done/ }));
    } else {
      await user.paste("Done");
      await user.keyboard("{Enter}");
    }
    await screen.findByRole("status", { name: "Loading issues" });
    expect(screen.queryByRole("table", { name: "Project issues table" })).toBeNull();
    const view = screen.getByRole("button", { name: /^View/ });
    await waitFor(() => expect(view).toHaveFocus());
    expect(screen.getByRole("link", { name: "Inbox" })).not.toHaveFocus();
    open.resolve([issue("CORE-1")]);
    await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
    expect(view).toHaveFocus();
  });
}

for (const press of ["Finish", "Dismiss"]) {
  test(`the List: the interrupted action's ${press} hands its focus to the toolbar's View menu`, async () => {
    const user = userEvent.setup();
    const recovery = await interruptedList();
    act(() => within(recovery).getByRole("button", { name: press }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(recovery.isConnected).toBe(false));
    await waitFor(() => expect(screen.getByRole("button", { name: /^View/ })).toHaveFocus());
    await noticeSettled(recovery);
  });
}

for (const press of ["Create anyway", "Cancel new epic"]) {
  test(`the List: the possible duplicate's ${press} hands its focus to the toolbar's View menu`, async () => {
    const user = userEvent.setup();
    const duplicate = await duplicateEpicList(user);
    act(() => within(duplicate).getByRole("button", { name: press }).focus());
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("button", { name: press })).toBeNull();
    await waitFor(() => expect(screen.getByRole("button", { name: /^View/ })).toHaveFocus());
    await noticeSettled(duplicate);
  });
}
