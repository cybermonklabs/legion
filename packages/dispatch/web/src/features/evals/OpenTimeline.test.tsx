import { afterEach, beforeEach, test as bunTest, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";

import { controlBar } from "../../__tests__/chips-line";
import { deliverySettings } from "../../__tests__/delivery-settings";
import {
  evalItem,
  evalsAnswer,
  openLiveSocket,
  region,
  WINDOW,
} from "../../__tests__/evals-fixture";
import { pickIn } from "../../__tests__/issue-picks";
import {
  optionNames as listOptionNames,
  panelOf,
  pickNamed,
  rows,
  textBoxes,
} from "../../__tests__/list-picks";
import {
  errorFrame,
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import { mergeRow, timelineSnapshot } from "../../__tests__/timeline-fixture";
import { api } from "../../api/client";
import type { EvalKind } from "../../api/queries";
import type {
  DeliveryLiveView,
  DeliverySessionGroup,
  LegionSetting,
  LiveServerFrame,
  LiveSubscribe,
  ProjectTimelineMergeRow,
  ProjectTimelineResponse,
} from "../../api/types";
import { EvalsTab } from "./EvalsTab";

// Port of main's DeliveryPage timeline-control tests onto the Evals tab's merge timeline
// (`OpenTimeline`, inside `TimelineSection`; dispatch://INFRA-2918 spec R6, R13). Each row keeps
// main's assertion over the branch's `project-timeline` live view, URL parameters and timeline
// toggle.

const DAEMON: LegionSetting = {
  created_by: { id: "alice", kind: "user" },
  project: "ACME",
  state_url: "http://127.0.0.1:9",
  updated_at: "2026-10-01T00:00:00Z",
};

// The list view, so rows that do not test the canvas chart mount PRList directly.
const LIST_QUERY = "?mode=list&from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z";
/** The timeline view over the same custom window. */
const TIMELINE_QUERY = "?from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z";
/** The custom window LIST_QUERY and TIMELINE_QUERY name, as the page subscribes it. */
const URL_WINDOW = { from: "2024-06-01T00:00:00Z", to: "2024-06-02T00:00:00Z" };

const emptyCounts = {
  author: {},
  component: {},
  deployed: {},
  issue: {},
  parent_agent: {},
  priority: {},
  repo: {},
  rework: {},
  session: {},
};

const emptyFreshness: ProjectTimelineResponse["freshness"] = {
  last_error: null,
  last_event_at: null,
  last_reconcile_at: null,
  unfetchable_count: 0,
};

const emptyTimeline: ProjectTimelineResponse = {
  color_counts: { author: {}, component: {}, parent_agent: {}, priority: {}, repo: {} },
  components: {},
  facet_counts: emptyCounts,
  freshness: emptyFreshness,
  issue_titles: {},
  items: [],
  limit: 200,
  offset: 0,
  session_groups: [],
  session_pr_counts: {},
  session_titles: {},
  total: 0,
  waiting: [],
  window: URL_WINDOW,
};

const listedPR: ProjectTimelineMergeRow = mergeRow(1, "2024-06-01T01:00:00Z", {
  additions: 12,
  author: "octocat",
  components: ["ACME/api"],
  created_at: "2024-06-01T00:00:00Z",
  deletions: 3,
  deployed_status: "waiting",
  issue: "ACME-1",
  issue_title: "Ship widgets",
  priority: "P0",
  resolved_priority: 0,
  title: "feat: a waiting widget",
});

/** A session group of two sessions, as the page's answer lists it. */
const RELEASE_CREW: DeliverySessionGroup = {
  created_at: "2026-10-11T00:00:00Z",
  created_by: { id: "alice@example.com", kind: "user" },
  id: "g1",
  name: "Release crew",
  sessions: ["s1", "s2"],
  updated_at: "2026-10-11T00:00:00Z",
  updated_by: { id: "alice@example.com", kind: "user" },
};

/** How many pull requests each of `RELEASE_CREW`'s two sessions and one session outside it have,
 *  and their titles, as the page's answer counts and names them. */
const RELEASE_CREW_SESSIONS = {
  session_pr_counts: { s1: 2, s2: 1, s3: 1 },
  session_titles: { s1: "Planner one", s2: "Planner two", s3: "Reviewer" },
};

/** The nine facets as the page names them, in the order its panel lists them. */
const NINE_FACETS = [
  "Repository",
  "Session",
  "Priority",
  "Component",
  "Issue",
  "Parent agent",
  "Author",
  "Rework",
  "Deployed",
];

/** A window whose answer counts a value of every facet, so the panel draws each of them. */
const everyFacet: ProjectTimelineResponse = {
  ...emptyTimeline,
  components: { "ACME/api": { parent: null, title: "Public API" } },
  facet_counts: {
    author: { octocat: 1 },
    component: { "ACME/api": 1 },
    deployed: { waiting: 1 },
    issue: { "ACME-1": 1 },
    parent_agent: { __no_session__: 1 },
    priority: { P0: 1 },
    repo: { "acme/widgets": 1 },
    rework: { value: 1 },
    session: { s1: 1 },
  },
  issue_titles: { "ACME-1": "Ship widgets" },
  items: [listedPR],
  total: 1,
};

/** A window's answer coloured by Parent agent, whose Own colour list offers Release crew with 3
 *  pull requests and Reviewer with 2. */
const colouredByAgent: ProjectTimelineResponse = {
  ...everyFacet,
  color_counts: { ...emptyTimeline.color_counts, parent_agent: { "group:g1": 3, Reviewer: 2 } },
  session_groups: [RELEASE_CREW],
};

/** The router's query string, where a test reads what the page wrote to the URL, and the key of
 *  its location, which every write of the address makes anew, even one of the same query. */
function LocationProbe() {
  const location = useLocation();
  return (
    <output data-key={location.key} data-testid="location">
      {location.search}
    </output>
  );
}

/** The unit DOM lays nothing out, so the box the list's rows scroll in reports a height and
 *  each drawn row its own: without them the table has no window to draw and lists no row. */
function measureList(): () => void {
  const box = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  const row = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "delivery-pr-list" ? 600 : (box?.get?.call(this) ?? 0);
    },
  });
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return this.dataset.prRow === undefined ? (row?.get?.call(this) ?? 0) : 36;
    },
  });
  return () => {
    if (box !== undefined) Object.defineProperty(HTMLElement.prototype, "clientHeight", box);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    if (row !== undefined) Object.defineProperty(HTMLElement.prototype, "offsetHeight", row);
    else Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
  };
}

/** happy-dom has no canvas, and ECharts throws without a 2D context: a context that accepts every
 *  call lets the timeline mount, though it paints nothing. */
function stubCanvasContext(): () => void {
  const original = HTMLCanvasElement.prototype.getContext;
  const state: Record<string | symbol, unknown> = {};
  const context = new Proxy(state, {
    get(target, key) {
      if (key in target) return target[key];
      if (key === "measureText") return (text: string) => ({ width: text.length * 6 });
      if (key === "getImageData") return () => ({ data: new Uint8ClampedArray(4) });
      return () => ({ addColorStop() {} });
    },
    set(target, key, value) {
      target[key] = value;
      return true;
    },
  });
  HTMLCanvasElement.prototype.getContext = (() => context) as unknown as typeof original;
  return () => {
    HTMLCanvasElement.prototype.getContext = original;
  };
}

let sockets: FakeLiveSockets;
const restores: (() => void)[] = [];
let restoreLayout: (() => void) | undefined;

beforeEach(() => {
  sockets = installFakeLiveSockets();
  const daemon = spyOn(api, "getLegionDaemon").mockResolvedValue(DAEMON);
  const settings = spyOn(api, "getProjectDeliverySettings").mockResolvedValue(
    deliverySettings("ACME")
  );
  const detail = spyOn(api, "getEval").mockResolvedValue({
    compare: null,
    doc_text: null,
    freshness: { refresher_age_seconds: null, rows_updated_at: null },
    items: [],
    limit: 1,
    offset: 0,
    total: 1,
    window: WINDOW,
  });
  restores.push(
    () => daemon.mockRestore(),
    () => settings.mockRestore(),
    () => detail.mockRestore()
  );
});

afterEach(() => {
  sockets.restore();
  restoreLayout?.();
  restoreLayout = undefined;
  for (const restore of restores.splice(0)) restore();
});

/** A row of this file, its page unmounted inside its body rather than in `afterEach`: the
 *  tab's timers are real ones, and Bun gives the event loop a turn between a row's body and
 *  its `afterEach`, where a timer due then would set state with no act scope open. */
const test = (name: string, body: () => Promise<void>): void =>
  bunTest(name, async () => {
    try {
      await body();
    } finally {
      cleanup();
    }
  });

function renderTab(query = LIST_QUERY): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  restoreLayout = measureList();
  render(
    <MemoryRouter initialEntries={[`/projects/ACME/evals${query}`]}>
      <QueryClientProvider client={queryClient}>
        <EvalsTab project="ACME" />
        <LocationProbe />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function currentSearch(): URLSearchParams {
  return new URLSearchParams(screen.getByTestId("location").textContent ?? "");
}

const openSocket = (): Promise<FakeLiveSocket> => openLiveSocket(sockets);

function serve(socket: FakeLiveSocket, frame: LiveServerFrame): void {
  act(() => socket.receive(frame));
}

/** Opens the merge timeline section and waits for its first project-timeline subscription. */
async function openTimeline(user: UserEvent, socket: FakeLiveSocket): Promise<LiveSubscribe> {
  await user.click(screen.getByRole("button", { name: "Show the merge timeline" }));
  return waitFor(() => {
    const frame = socket
      .subscribes()
      .filter((sent) => sent.view.kind === "project-timeline")
      .at(-1);
    if (frame === undefined) throw new Error("no project-timeline view was subscribed");
    return frame;
  });
}

/** The newest subscribe frame of `view`'s kind, once it subscribes `view`. */
function subscriptionTo(socket: FakeLiveSocket, view: DeliveryLiveView): Promise<LiveSubscribe> {
  return waitFor(() => {
    const frame = socket.subscribed(view.kind);
    expect(frame.view).toEqual(view);
    return frame;
  });
}

/** Opens the merge timeline and serves `body` as its first snapshot. */
async function answered(user: UserEvent, body: ProjectTimelineResponse): Promise<FakeLiveSocket> {
  const socket = await openSocket();
  const { sub } = await openTimeline(user, socket);
  serve(socket, timelineSnapshot(sub, body));
  return socket;
}

/** The one panel the merge timeline's filter trigger opens. */
async function openFilterPanel(user: UserEvent): Promise<void> {
  const section = region("Merge timeline");
  const trigger = within(section).getByRole("button", { name: /^Filter(?: · \d+)?$/ });
  if (trigger.getAttribute("aria-expanded") !== "true") await user.click(trigger);
}

/** A facet of that panel, by the concept it picks from. */
async function panelFacet(user: UserEvent, label: string): Promise<HTMLElement> {
  await openFilterPanel(user);
  return screen.getByRole("button", { name: new RegExp(`^${label}: `) });
}

/** The options of an open filter, by the name each is read out as (`<value>, <n> PR(s)`). */
function optionNames(listbox: string): (string | null)[] {
  return within(screen.getByRole("listbox", { name: listbox }))
    .getAllByRole("option")
    .map((option) => option.getAttribute("aria-label"));
}

/** The trigger and every chip of the merge timeline's control bar, by the name each is read out
 *  as: read in the bar itself, since a chip is drawn there and, while the Filter panel is open,
 *  again at the panel's top, which is portalled outside the bar. */
function rowControls(): string[] {
  return within(controlBar("the merge timeline", region("Merge timeline")))
    .getAllByRole("button", { name: /^(Filter(?: · \d+)?|Remove .* filter)$/ })
    .map((button) => button.getAttribute("aria-label") ?? button.textContent ?? "");
}

/** Each option of the list `trigger` opens, named `listbox`, by the name it is read out as. */
async function openedOptionNames(
  user: UserEvent,
  trigger: HTMLElement,
  listbox: string
): Promise<string[]> {
  await user.click(trigger);
  const names = listOptionNames(screen.getByRole("listbox", { name: listbox }));
  await user.keyboard("{Escape}");
  return names;
}

/** Each option of the panel's `facet` (`openedOptionNames`). */
async function facetOptionNames(user: UserEvent, facet: string): Promise<string[]> {
  return openedOptionNames(user, await panelFacet(user, facet), `${facet} options`);
}

/** Each value a List column's header filter offers (`openedOptionNames`). */
function columnOptionNames(user: UserEvent, column: string): Promise<string[]> {
  return openedOptionNames(
    user,
    within(region("Merge timeline")).getByRole("button", { name: new RegExp(`^Filter ${column}`) }),
    `${column} options`
  );
}

/** Each agent the Own colour list offers (`openedOptionNames`). */
function ownColourNames(user: UserEvent): Promise<string[]> {
  return openedOptionNames(
    user,
    within(region("Merge timeline")).getByRole("button", { name: /^Own colour and lane: / }),
    "Own colour and lane options"
  );
}

/** Each session the session-groups editor lists under "Sessions in this window", by its text. */
async function editorSessions(user: UserEvent): Promise<string[]> {
  await openFilterPanel(user);
  await user.click(screen.getByRole("button", { name: "Edit groups" }));
  const editor = within(screen.getByRole("dialog", { name: "Session groups" }));
  const sessions = within(editor.getByRole("list", { name: "Sessions in this window" }))
    .getAllByRole("listitem")
    .map((row) => (row.textContent ?? "").replace(/\s+/gu, " ").trim());
  await user.click(editor.getByRole("button", { name: "Close session groups" }));
  return sessions;
}

/** Titles of the visible rows in the List view's table. */
async function listTitles(): Promise<(string | null | undefined)[]> {
  const list = within(region("Merge timeline")).getByRole("table", {
    name: "Merged pull requests",
  });
  return (await within(list).findAllByRole("row"))
    .slice(1)
    .map((row) => (row instanceof HTMLTableRowElement ? row.cells[3]?.textContent : undefined));
}

// 1.
test("while a facet pick waits for its snapshot, the header and freshness keep the last answer's time, never the epoch", async () => {
  const user = userEvent.setup();
  renderTab();
  const socket = await openSocket();
  const evalsFrames = await waitFor(() => {
    const dropped = new Set(socket.unsubscribes().map((frame) => frame.sub));
    const held = socket
      .subscribes()
      .filter((frame) => frame.view.kind === "evals" && !dropped.has(frame.sub));
    expect(held.length).toBe(4);
    return held;
  });
  for (const frame of evalsFrames) {
    const kind = new URLSearchParams("query" in frame.view ? frame.view.query : "").get(
      "kind"
    ) as EvalKind;
    serve(
      socket,
      snapshotFrame(frame.sub, {
        ...evalsAnswer([evalItem(`${kind}-eval`, kind, [])]),
        ...(kind === "delivery" ? { delivery_freshness: emptyFreshness } : {}),
      })
    );
  }
  const { sub } = await openTimeline(user, socket);
  serve(
    socket,
    timelineSnapshot(sub, {
      ...emptyTimeline,
      facet_counts: { ...emptyCounts, priority: { P0: 1 } },
      items: [listedPR],
      total: 1,
    })
  );
  await screen.findByTestId("evals-days");
  await screen.findByRole("region", { name: "Source freshness" });

  await user.click(await panelFacet(user, "Priority"));
  await user.click(
    within(screen.getByRole("listbox", { name: "Priority options" })).getByRole("option", {
      name: /^P0/,
    })
  );
  const picked = await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "priority=P0&limit=200",
    window: URL_WINDOW,
  });

  // The previous answer stays on screen while the new view's snapshot is out.
  expect(screen.getByTestId("evals-days").textContent).not.toContain("1970");
  const row = screen.getByRole("region", { name: "Source freshness" });
  expect(row.querySelector('[data-source="dispatch"]')?.textContent).toMatch(
    /^Dispatch \d+ s ago$/
  );
  await act(async () => {
    serve(socket, timelineSnapshot(picked.sub, { ...emptyTimeline, items: [listedPR], total: 1 }));
  });
});

// 2.
test("colouring by Parent agent offers the values to give their own colour and lane, kept in the URL", async () => {
  const user = userEvent.setup();
  renderTab(`${LIST_QUERY}&colorBy=parentAgent&agents=group%3Ag1&agents=group%3Ag1`);
  await answered(user, {
    ...emptyTimeline,
    color_counts: {
      ...emptyTimeline.color_counts,
      parent_agent: { "group:g1": 3, Reviewer: 2, __no_session__: 1 },
    },
    session_groups: [RELEASE_CREW],
  });

  const trigger = await screen.findByRole("button", { name: "Own colour and lane: 1 chosen" });
  await user.click(trigger);
  const listbox = within(screen.getByRole("listbox", { name: "Own colour and lane options" }));
  expect(listbox.getAllByRole("option").map((option) => option.getAttribute("aria-label"))).toEqual(
    ["Release crew, 3 PRs", "Reviewer, 2 PRs"]
  );
  await user.click(listbox.getByRole("option", { name: /^Reviewer/ }));
  await waitFor(() => expect(currentSearch().getAll("agents")).toEqual(["group:g1", "Reviewer"]));

  const colorBy = screen.getByLabelText("Color merges by");
  await pickIn(user, () => colorBy, "Repository");
  expect(screen.queryByRole("button", { name: /^Own colour and lane/ })).not.toBeInTheDocument();
});

// 3.
test("the Color merges by list opens with a text box, a typed word narrows the choices, and a pick colours by it", async () => {
  const user = userEvent.setup();
  renderTab();
  await answered(user, emptyTimeline);
  const colorBy = await screen.findByRole("button", { name: pickNamed("Color merges by") });
  expect(colorBy).toHaveAccessibleName("Color merges by Repository");
  const boxes = textBoxes().length;
  await user.click(colorBy);
  const panel = panelOf(colorBy);
  expect(textBoxes().length).toBe(boxes + 1);
  expect(within(panel).getByRole("combobox", { name: "Search color choices" })).toHaveFocus();
  await user.keyboard("agent");
  expect(rows(panel)).toEqual(["Parent agent"]);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(currentSearch().get("colorBy")).toBe("parentAgent"));
  expect(colorBy).toHaveAccessibleName("Color merges by Parent agent");
  expect(colorBy).toHaveFocus();
  // Parent agent offers its values their own colour and lane.
  expect(screen.getByRole("button", { name: /^Own colour and lane/ })).toBeDefined();
});

// 4.
test("a pick of the choice Color merges by shows writes nothing to the address", async () => {
  const user = userEvent.setup();
  renderTab();
  await answered(user, emptyTimeline);
  const colorBy = await screen.findByRole("button", { name: pickNamed("Color merges by") });
  const location = screen.getByTestId("location");
  const before = location.getAttribute("data-key");
  await user.click(colorBy);
  await user.keyboard("{Enter}");
  expect(screen.queryByRole("listbox")).toBeNull();
  expect(colorBy).toHaveAccessibleName("Color merges by Repository");
  expect(colorBy).toHaveFocus();
  expect(location.getAttribute("data-key")).toBe(before);
});

// 5.
test("a facet pick leaves the window rolling: it writes no from or to, and subscribes by the preset", async () => {
  const user = userEvent.setup();
  renderTab("?mode=list");
  const socket = await answered(user, {
    ...emptyTimeline,
    facet_counts: { ...emptyCounts, priority: { P0: 1 } },
  });
  await user.click(await panelFacet(user, "Priority"));
  await user.click(
    within(screen.getByRole("listbox", { name: "Priority options" })).getByRole("option", {
      name: /^P0/,
    })
  );
  await waitFor(() => expect(currentSearch().getAll("priority")).toEqual(["P0"]));
  expect(currentSearch().has("from")).toBe(false);
  expect(currentSearch().has("to")).toBe(false);
  await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "priority=P0&limit=200",
    window: { preset: 28 },
  });
});

// 6.
test("a brush window narrows the merges shown but the waiting line still counts what waits before it", async () => {
  const user = userEvent.setup();
  const restoreCanvas = stubCanvasContext();
  try {
    renderTab(`${TIMELINE_QUERY}&ws=2024-06-01T06%3A00%3A00Z&we=2024-06-01T12%3A00%3A00Z`);
    await answered(user, {
      ...emptyTimeline,
      // Merged 28 days before the window and not shipped: the server's `waiting`.
      waiting: [{ deployed_at: null, merged_at: "2024-05-04T00:00:00Z" }],
      // Merged inside the window at 01:00, before the brush, and still waiting.
      items: [listedPR],
      total: 1,
    });
    const chart = await screen.findByRole("img", { name: /^Delivery timeline/ });
    expect(chart.getAttribute("aria-label")).toContain(
      "0 merged pull requests, 2 waiting to deploy at the start"
    );
  } finally {
    cleanup();
    restoreCanvas();
  }
});

// 7.
test("a facet's options sort by count, read placeholders in words, and say a parent includes its sub-components", async () => {
  const user = userEvent.setup();
  renderTab();
  await answered(user, {
    ...emptyTimeline,
    components: {
      "ACME/api": { parent: "ACME/platform", title: "Public API" },
      "ACME/api-auth": { parent: "ACME/api", title: "API auth" },
      "ACME/platform": { parent: null, title: "The platform" },
    },
    facet_counts: {
      ...emptyCounts,
      component: { "ACME/api": 2, "ACME/platform": 1, __no_component__: 3, __no_issue__: 4 },
      parent_agent: { "Agent 1": 2, __no_session__: 5 },
    },
    items: [listedPR],
    total: 1,
  });

  await user.click(await panelFacet(user, "Component"));
  expect(optionNames("Component options")).toEqual([
    "No issue, 4 PRs",
    "No component, 3 PRs",
    "Public API (includes 1 sub-component), 2 PRs",
    "The platform (includes 2 sub-components), 1 PR",
  ]);

  // Parent agent is a column of the list, so its values are offered on that column's header,
  // counted by the same answer.
  await user.keyboard("{Escape}");
  await user.click(screen.getByRole("button", { name: "Filter Parent agent" }));
  expect(optionNames("Parent agent options")).toEqual(["No session, 5 PRs", "Agent 1, 2 PRs"]);
});

// 8.
test("a facet's trigger names the facet and what is picked", async () => {
  const user = userEvent.setup();
  renderTab(`${LIST_QUERY}&component=ACME%2Fapi`);
  await answered(user, {
    ...emptyTimeline,
    components: { "ACME/api": { parent: null, title: "Public API" } },
    facet_counts: { ...emptyCounts, component: { "ACME/api": 1 }, repo: { "acme/widgets": 1 } },
    items: [listedPR],
    total: 1,
  });

  expect(await panelFacet(user, "Component")).toHaveAttribute(
    "aria-label",
    "Component: 1 selected"
  );
  expect(await panelFacet(user, "Repository")).toHaveAttribute(
    "aria-label",
    "Repository: Any repository"
  );
  // A picked value is a chip of the bar, which takes it off again.
  await user.click(
    within(controlBar("the merge timeline", region("Merge timeline"))).getByRole("button", {
      name: "Remove Component: Public API filter",
    })
  );
  await waitFor(() => expect(currentSearch().has("component")).toBe(false));
});

// 9.
test("a group's Parent agent value reads as its name, and Edit groups opens the editor", async () => {
  const user = userEvent.setup();
  renderTab();
  await answered(user, {
    ...emptyTimeline,
    facet_counts: { ...emptyCounts, parent_agent: { "group:g1": 3, Reviewer: 1 } },
    items: [listedPR],
    session_groups: [RELEASE_CREW],
    total: 1,
    ...RELEASE_CREW_SESSIONS,
  });

  await user.click(screen.getByRole("button", { name: "Filter Parent agent" }));
  expect(optionNames("Parent agent options")).toEqual(["Release crew, 3 PRs", "Reviewer, 1 PR"]);
  await user.keyboard("{Escape}");

  await openFilterPanel(user);
  await user.click(screen.getByRole("button", { name: "Edit groups" }));
  expect(screen.getByRole("dialog", { name: "Session groups" })).toBeDefined();
});

// 10.
test("the list's sort is a parameter of the address: absent until set, and it orders the rows it names", async () => {
  const user = userEvent.setup();
  const shipped: ProjectTimelineMergeRow = {
    ...listedPR,
    author: "aardvark",
    id: "acme/widgets#2",
    merged_at: "2024-06-01T00:30:00Z",
    number: 2,
    title: "feat: a shipped widget",
    url: "https://github.com/acme/widgets/pull/2",
  };
  renderTab();
  await answered(user, { ...emptyTimeline, items: [listedPR, shipped], total: 2 });

  // The list opens newest merge first, and says nothing about it in the address.
  expect(await listTitles()).toEqual(["feat: a waiting widget", "feat: a shipped widget"]);
  expect(currentSearch().has("sort")).toBe(false);

  await user.click(screen.getByRole("button", { name: /^Author/ }));
  await waitFor(() => expect(currentSearch().get("sort")).toBe("author"));
  expect(await listTitles()).toEqual(["feat: a shipped widget", "feat: a waiting widget"]);
});

// 11.
test("a link naming a sort opens the list in that order, and the facets it names narrow it", async () => {
  const user = userEvent.setup();
  renderTab(`${LIST_QUERY}&sort=-author&author=octocat`);
  const socket = await openSocket();
  const { sub } = await openTimeline(user, socket);
  await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "author=octocat&limit=200",
    window: URL_WINDOW,
  });
  serve(
    socket,
    timelineSnapshot(sub, {
      ...emptyTimeline,
      facet_counts: { ...emptyCounts, author: { octocat: 2 } },
      items: [
        listedPR,
        {
          ...listedPR,
          author: "zebra",
          id: "acme/widgets#3",
          merged_at: "2024-06-01T00:10:00Z",
          number: 3,
          title: "feat: a third widget",
          url: "https://github.com/acme/widgets/pull/3",
        },
      ],
      total: 2,
    })
  );

  // Author, descending: the reload reads the order out of the address rather than the default.
  expect(await listTitles()).toEqual(["feat: a third widget", "feat: a waiting widget"]);
  // And the column's own filter says what the address asked the server for.
  expect(screen.getByRole("button", { name: "Filter Author: 1 picked" })).toBeDefined();
});

// 12.
test("a sort naming no column of the list opens it newest merge first, and a column it names keeps its order", async () => {
  const user = userEvent.setup();
  const older: ProjectTimelineMergeRow = {
    ...listedPR,
    author: "aardvark",
    id: "acme/widgets#2",
    merged_at: "2024-06-01T00:30:00Z",
    number: 2,
    title: "feat: an older widget",
    url: "https://github.com/acme/widgets/pull/2",
  };

  // An id no column has, and a column's header in place of its id: both are dropped, and the
  // answer, which lists the older merge first, is drawn in the page's opening order.
  renderTab(`${LIST_QUERY}&sort=foo,-Merged`);
  await answered(user, { ...emptyTimeline, items: [older, listedPR], total: 2 });
  expect(await listTitles()).toEqual(["feat: a waiting widget", "feat: an older widget"]);
  expect(screen.getByRole("columnheader", { name: /^Merged/ })).toHaveAttribute(
    "aria-sort",
    "descending"
  );
  cleanup();
  restoreLayout?.();
  restoreLayout = undefined;

  // Beside an unknown id, the column the address names still orders the list.
  renderTab(`${LIST_QUERY}&sort=foo,-author`);
  await answered(user, { ...emptyTimeline, items: [older, listedPR], total: 2 });
  expect(await listTitles()).toEqual(["feat: a waiting widget", "feat: an older widget"]);
  expect(screen.getByRole("columnheader", { name: /^Author/ })).toHaveAttribute(
    "aria-sort",
    "descending"
  );
});

// 13.
test("on the Timeline a link's facets each draw a chip, counted on the trigger, and a chip's press takes its value off", async () => {
  const user = userEvent.setup();
  const restoreCanvas = stubCanvasContext();
  try {
    renderTab(`${TIMELINE_QUERY}&author=octocat&deployed=waiting&issue=ACME-1`);
    await answered(user, everyFacet);
    await screen.findByRole("img", { name: /^Delivery timeline/ });
    expect(rowControls()).toEqual([
      "Filter · 3",
      "Remove Issue: ACME-1 \u2014 Ship widgets filter",
      "Remove Author: octocat filter",
      "Remove Deployed: waiting filter",
    ]);
    await user.click(screen.getByRole("button", { name: "Remove Author: octocat filter" }));
    await waitFor(() => expect(currentSearch().has("author")).toBe(false));
    expect(currentSearch().getAll("deployed")).toEqual(["waiting"]);
    expect(rowControls()).toEqual([
      "Filter · 2",
      "Remove Issue: ACME-1 \u2014 Ship widgets filter",
      "Remove Deployed: waiting filter",
    ]);
  } finally {
    cleanup();
    restoreCanvas();
  }
});

// 14.
test("in the List a value picked on a column's header draws its chip in the row, and the chip's press takes it off the header", async () => {
  const user = userEvent.setup();
  renderTab();
  const socket = await answered(user, everyFacet);
  await user.click(await screen.findByRole("button", { name: "Filter Author" }));
  await user.click(
    within(screen.getByRole("listbox", { name: "Author options" })).getByRole("option", {
      name: /^octocat/,
    })
  );
  await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "author=octocat&limit=200",
    window: URL_WINDOW,
  });
  await user.keyboard("{Escape}");
  expect(screen.getByRole("button", { name: "Filter Author: 1 picked" })).toBeDefined();
  expect(rowControls()).toEqual(["Filter · 1", "Remove Author: octocat filter"]);

  await user.click(screen.getByRole("button", { name: "Remove Author: octocat filter" }));
  await waitFor(() => expect(currentSearch().has("author")).toBe(false));
  expect(screen.getByRole("button", { name: "Filter Author" })).toBeDefined();
  // In the control bar's look the trigger says its count only while a narrowing is on.
  expect(rowControls()).toEqual(["Filter"]);
  // In the List the five stay on their headers: the panel holds the four that are no column.
  await openFilterPanel(user);
  expect(
    within(screen.getByRole("dialog", { name: "Filter" }))
      .getAllByRole("button", { name: /^[^:]+: Any / })
      .map((trigger) => trigger.getAttribute("aria-label")?.split(":")[0])
  ).toEqual(NINE_FACETS.slice(0, 4));
});

// 15.
test("before its first answer the row draws the link's chips and its count, from the address alone", async () => {
  const user = userEvent.setup();
  renderTab(`${LIST_QUERY}&author=octocat&issue=ACME-1&rework=rework`);
  const socket = await openSocket();
  await openTimeline(user, socket);

  // Nothing has answered: the chips are the address's own, an issue reading as the key the
  // address spells, since no title has been read for it.
  expect(await screen.findByText("Merge timeline: loading…")).toBeDefined();
  expect(rowControls()).toEqual([
    "Filter · 3",
    "Remove Issue: ACME-1 filter",
    "Remove Author: octocat filter",
    "Remove Rework: rework filter",
  ]);

  // A chip's press takes its value off while the page is still reading.
  await user.click(screen.getByRole("button", { name: "Remove Author: octocat filter" }));
  await waitFor(() => expect(currentSearch().has("author")).toBe(false));
  expect(currentSearch().get("issue")).toBe("ACME-1");

  // Once the answer is in - the one the press subscribed, since taking a value off asks
  // Dispatch again - a value the answer names reads in its words.
  const { sub } = await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "issue=ACME-1&rework=rework&limit=200",
    window: URL_WINDOW,
  });
  serve(socket, timelineSnapshot(sub, everyFacet));
  await waitFor(() =>
    expect(rowControls()).toEqual([
      "Filter · 2",
      "Remove Issue: ACME-1 \u2014 Ship widgets filter",
      "Remove Rework: rework filter",
    ])
  );
});

// 16.
test("after a first read that failed the row still draws the link's chips", async () => {
  const user = userEvent.setup();
  renderTab(`${LIST_QUERY}&author=octocat`);
  const socket = await openSocket();
  const { sub } = await openTimeline(user, socket);
  serve(socket, errorFrame(sub, "INTERNAL", "the timeline is down"));
  expect(await screen.findByText("Merge timeline: could not load.")).toBeDefined();
  expect(rowControls()).toEqual(["Filter · 1", "Remove Author: octocat filter"]);
});

// 17.
test("an address value every object inherits draws no inherited count in the Filter panel", async () => {
  const user = userEvent.setup();
  renderTab(`${LIST_QUERY}&priority=constructor`);
  const socket = await openSocket();
  const { sub } = await openTimeline(user, socket);
  await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "priority=constructor&limit=200",
    window: URL_WINDOW,
  });
  serve(socket, timelineSnapshot(sub, everyFacet));
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  const names = await facetOptionNames(user, "Priority");
  expect(names.filter((name) => name.startsWith("constructor"))).toEqual(["constructor, 0 PRs"]);
});

// 18.
test("an unknown facet value beside a known one reaches the subscription with it, and each draws its chip", async () => {
  const user = userEvent.setup();
  renderTab(
    `${LIST_QUERY}&priority=P9&priority=P0&rework=constructor&rework=rework&deployed=waiting&deployed=bogus`
  );
  const socket = await openSocket();
  const { sub } = await openTimeline(user, socket);
  await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query:
      "priority=P9&priority=P0&rework=constructor&rework=rework&deployed=waiting&deployed=bogus&limit=200",
    window: URL_WINDOW,
  });
  serve(socket, timelineSnapshot(sub, everyFacet));
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(rowControls()).toEqual([
    "Filter · 6",
    "Remove Priority: P9 filter",
    "Remove Priority: P0 filter",
    "Remove Rework: constructor filter",
    "Remove Rework: rework filter",
    "Remove Deployed: waiting filter",
    "Remove Deployed: bogus filter",
  ]);
});

// 19.
test("the count says it is counting while a new filter's read is out, and shows the answer's number again", async () => {
  const user = userEvent.setup();
  renderTab();
  const socket = await answered(user, everyFacet);
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();

  await user.click(await screen.findByRole("button", { name: "Filter Author" }));
  await user.click(
    within(screen.getByRole("listbox", { name: "Author options" })).getByRole("option", {
      name: /^octocat/,
    })
  );
  const { sub } = await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "author=octocat&limit=200",
    window: URL_WINDOW,
  });
  // The previous answer is still on screen (`keepPreviousData`), so its number is not this
  // filter's and no number is drawn.
  await screen.findByText("Counting PRs in current filter/window…");
  expect(screen.queryByText(/^\d+ PRs? in current filter\/window$/)).toBeNull();

  serve(socket, timelineSnapshot(sub, { ...everyFacet, items: [], total: 0 }));
  expect(await screen.findByText("0 PRs in current filter/window")).toBeDefined();
});

// 20.
test("while a pick's read is out the Filter panel's other facets draw no count beside a value, and the answer's counts once it is in", async () => {
  const user = userEvent.setup();
  renderTab();
  const socket = await answered(user, everyFacet);
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(await facetOptionNames(user, "Priority")).toEqual(["P0, 1 PR"]);

  await user.click(await panelFacet(user, "Repository"));
  await user.click(
    within(screen.getByRole("listbox", { name: "Repository options" })).getByRole("option", {
      name: /^acme\/widgets/,
    })
  );
  const { sub } = await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "repo=acme%2Fwidgets&limit=200",
    window: URL_WINDOW,
  });
  // The first answer is still on screen while the pick's read is out.
  await screen.findByText("Counting PRs in current filter/window…");
  expect(await facetOptionNames(user, "Priority")).toEqual(["P0"]);

  serve(
    socket,
    timelineSnapshot(sub, {
      ...everyFacet,
      facet_counts: { ...everyFacet.facet_counts, priority: { P0: 1, P1: 2 } },
    })
  );
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(await facetOptionNames(user, "Priority")).toEqual(["P1, 2 PRs", "P0, 1 PR"]);
});

// 21.
test("while a pick's read is out a List column's filter draws no count beside a value, and the answer's counts once it is in", async () => {
  const user = userEvent.setup();
  renderTab();
  const socket = await answered(user, everyFacet);
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(await columnOptionNames(user, "Author")).toEqual(["octocat, 1 PR"]);

  await user.click(screen.getByRole("button", { name: "Filter Issue" }));
  await user.click(
    within(screen.getByRole("listbox", { name: "Issue options" })).getByRole("option", {
      name: /^ACME-1/,
    })
  );
  const { sub } = await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "issue=ACME-1&limit=200",
    window: URL_WINDOW,
  });
  await user.keyboard("{Escape}");
  // The first answer is still on screen while the pick's read is out.
  await screen.findByText("Counting PRs in current filter/window…");
  expect(await columnOptionNames(user, "Author")).toEqual(["octocat"]);

  serve(
    socket,
    timelineSnapshot(sub, {
      ...everyFacet,
      facet_counts: { ...everyFacet.facet_counts, author: { hubot: 2, octocat: 1 } },
    })
  );
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(await columnOptionNames(user, "Author")).toEqual(["hubot, 2 PRs", "octocat, 1 PR"]);
});

// 22.
test("while a new facet's or search's read is out in the same window the Own colour list keeps each agent's count", async () => {
  const user = userEvent.setup();
  const counted = ["Release crew, 3 PRs", "Reviewer, 2 PRs"];
  renderTab(`${LIST_QUERY}&colorBy=parentAgent`);
  const socket = await answered(user, colouredByAgent);
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(await ownColourNames(user)).toEqual(counted);

  await user.click(screen.getByRole("button", { name: "Filter Author" }));
  await user.click(
    within(screen.getByRole("listbox", { name: "Author options" })).getByRole("option", {
      name: /^octocat/,
    })
  );
  const { sub } = await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "author=octocat&limit=200",
    window: URL_WINDOW,
  });
  await user.keyboard("{Escape}");
  // The first answer is still on screen while the pick's read is out.
  await screen.findByText("Counting PRs in current filter/window…");
  expect(await ownColourNames(user)).toEqual(counted);

  serve(socket, timelineSnapshot(sub, colouredByAgent));
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  await user.type(screen.getByLabelText("Search pull requests"), "widget");
  await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "q=widget&author=octocat&limit=200",
    window: URL_WINDOW,
  });
  // The pick's answer is still on screen while the search's read is out.
  await screen.findByText("Counting PRs in current filter/window…");
  expect(await ownColourNames(user)).toEqual(counted);
});

// 23.
test("while a new window's read is out the Own colour list draws no count beside an agent, and the new window's counts once it is in", async () => {
  const user = userEvent.setup();
  renderTab(`${LIST_QUERY}&colorBy=parentAgent`);
  const socket = await answered(user, colouredByAgent);
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(await ownColourNames(user)).toEqual(["Release crew, 3 PRs", "Reviewer, 2 PRs"]);

  await pickIn(user, () => screen.getByLabelText("Window"), "Last 7 days");
  const { sub } = await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "limit=200",
    window: { preset: 7 },
  });
  // The first window's answer is still on screen while the new window's read is out.
  await screen.findByText("Counting PRs in current filter/window…");
  expect(await ownColourNames(user)).toEqual(["Release crew", "Reviewer"]);

  serve(
    socket,
    timelineSnapshot(sub, {
      ...colouredByAgent,
      color_counts: {
        ...emptyTimeline.color_counts,
        parent_agent: { "group:g1": 1, Reviewer: 4 },
      },
    })
  );
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(await ownColourNames(user)).toEqual(["Reviewer, 4 PRs", "Release crew, 1 PR"]);
});

// 24.
test("while a new facet's or search's read is out in the same window the session-groups editor keeps each session's count", async () => {
  const user = userEvent.setup();
  const crewWindow: ProjectTimelineResponse = {
    ...everyFacet,
    session_groups: [RELEASE_CREW],
    ...RELEASE_CREW_SESSIONS,
  };
  const counted = [
    expect.stringMatching(/^Planner one\b.*\b2 PRs · Release crew$/u),
    expect.stringMatching(/^Planner two\b.*\b1 PR · Release crew$/u),
    expect.stringMatching(/^Reviewer\b.*\b1 PR$/u),
  ];
  renderTab();
  const socket = await answered(user, crewWindow);
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  expect(await editorSessions(user)).toEqual(counted);

  await user.click(await panelFacet(user, "Repository"));
  await user.click(
    within(screen.getByRole("listbox", { name: "Repository options" })).getByRole("option", {
      name: /^acme\/widgets/,
    })
  );
  const { sub } = await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "repo=acme%2Fwidgets&limit=200",
    window: URL_WINDOW,
  });
  // The first answer is still on screen while the pick's read is out.
  await screen.findByText("Counting PRs in current filter/window…");
  expect(await editorSessions(user)).toEqual(counted);

  serve(socket, timelineSnapshot(sub, crewWindow));
  expect(await screen.findByText("1 PR in current filter/window")).toBeDefined();
  await user.type(screen.getByLabelText("Search pull requests"), "widget");
  await subscriptionTo(socket, {
    kind: "project-timeline",
    project: "ACME",
    query: "q=widget&repo=acme%2Fwidgets&limit=200",
    window: URL_WINDOW,
  });
  // The pick's answer is still on screen while the search's read is out.
  await screen.findByText("Counting PRs in current filter/window…");
  expect(await editorSessions(user)).toEqual(counted);
});
