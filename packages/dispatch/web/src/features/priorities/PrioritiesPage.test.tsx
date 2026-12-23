import { afterEach, beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import { ISSUE_TITLE_MAX } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  createEvent,
  // biome-ignore lint/style/noRestrictedImports: the drag of a row onto another below is a drag and a drop, which user-event has no form for
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { StrictMode } from "react";
import {
  BrowserRouter,
  MemoryRouter,
  type NavigateFunction,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";
import { BeforeEffectsOfRead, stepBeforeEffects } from "../../__tests__/before-effects";
import { controlBar, layOutBar } from "../../__tests__/chips-line";
import { countEngineParses, displayTree } from "../../__tests__/display-trees";
import { precedes } from "../../__tests__/document-order";
import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { recordedEditors, writeAtEnd } from "../../__tests__/recorded-editors";
import {
  answerPriorityPatches,
  namesStored,
  PRIORITY_DESCRIPTION_CHANGED,
  PRIORITY_TITLE_CHANGED,
} from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { ApiError, api, priorityPatchRequest } from "../../api/client";
import { prioritiesQuery } from "../../api/queries";
import type { DisplayTree, IssueSummary, Priorities, Priority, PriorityRow } from "../../api/types";
import { textMutedOnCanvas } from "../../theme/classes";
import { DocumentRuntime } from "../doc/runtime";
import { issuePageOf } from "../project/issue-page-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap } from "../shell/keymap";
import { writesOf } from "../writes/write-store";
import { SAVE_AFTER_MS } from "./InPlaceField";
import { PrioritiesPage } from "./PrioritiesPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function priority(id: string, overrides: Partial<PriorityRow> = {}): PriorityRow {
  return {
    id,
    title: `Priority ${id}`,
    description: "",
    owner: "INFRA controller",
    rank: id,
    state: "live",
    made_at: "2026-11-01T00:00:00Z",
    made_by: { kind: "user", id: "alice" },
    work: {
      by_status: null,
      claimed: 0,
      closed_last_7_days: 0,
      newest_event_at: null,
      open_asks: 0,
    },
    ...overrides,
  };
}

function body(overrides: Partial<Priorities> = {}): Priorities {
  return {
    priorities: [],
    work_under_no_priority: { by_project: null, count: 0, issues: null },
    priority_work_parked: { by_priority: null, count: 0, issues: null },
    ...overrides,
  };
}

function issue(
  key: string,
  advances: string[] = [],
  overrides: Partial<IssueSummary> = {}
): IssueSummary {
  return {
    key,
    advances: advances.map((id) => ({ id, inherited: false })),
    advances_revision: 0,
    title: `Work ${key}`,
    status: "in_progress",
    priority: null,
    priority_from: null,
    resolved_priority: null,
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
    closed_at: null,
    created_by: { kind: "user", id: "alice" },
    created_at: "2026-11-01T00:00:00Z",
    updated_at: "2026-11-01T00:00:00Z",
    ...overrides,
  };
}

const saved = (id: string): Priority => ({
  id,
  title: `Priority ${id}`,
  description: "",
  owner: "",
  rank: "n",
  state: "live",
  made_at: "2026-11-01T00:00:00Z",
  made_by: { kind: "user", id: "alice" },
});

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
  localStorage.clear();
});

function answerListing(issues: readonly IssueSummary[]) {
  return async (options: Parameters<typeof api.listIssues>[0] = {}) =>
    issues
      .filter((row) => {
        const ids = (row.advances ?? []).map((relation) => relation.id);
        return (
          (options.advances === undefined ||
            options.advances.some((asked) =>
              asked === "none"
                ? ids.length === 0
                : asked === "any"
                  ? ids.length > 0
                  : ids.includes(asked)
            )) &&
          (options.status === undefined || options.status.includes(row.status)) &&
          (!options.open || row.status !== "done")
        );
      })
      .map(({ moved_at, moved_by, ...row }) =>
        options.moved ? { ...row, moved_at, moved_by } : row
      );
}

function Address() {
  const location = useLocation();
  return (
    <output data-testid="address">{`${useNavigationType()} ${location.pathname}${location.search}`}</output>
  );
}

function Steer({ held }: { held: { navigate?: NavigateFunction } }) {
  held.navigate = useNavigate();
  return null;
}

function page(
  answer: Priorities,
  issues: IssueSummary[] = [],
  writer = true,
  {
    at = "/priorities",
    box,
    history = "memory",
    strict = false,
  }: { at?: string; box?: number; history?: "memory" | "window"; strict?: boolean } = {}
) {
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(answer);
  const listing = spyOn(api, "listIssues").mockImplementation(answerListing(issues));
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) =>
    issuePageOf(await answerListing(issues)(options), options)
  );
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const whoami = writer
    ? { event_head: "0", kind: "user" as const, login: "alice" }
    : ({ event_head: "0", kind: "token", login: "ci" } as never);
  const viewer = spyOn(api, "whoAmI").mockResolvedValue(whoami);
  const create = spyOn(api, "createPriority").mockResolvedValue(saved("new"));
  const patch = answerPriorityPatches().mockImplementation(async (id) => saved(id));
  const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid?.endsWith("-scroll") ? 600 : (descriptor?.get?.call(this) ?? 0);
    },
  });
  const measured = Element.prototype.getBoundingClientRect;
  const rect =
    box === undefined
      ? undefined
      : spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
          this: Element
        ) {
          return this.getAttribute("data-testid")?.endsWith("-scroll") === true
            ? new DOMRect(0, 0, box, 600)
            : measured.call(this);
        });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], whoami);
  const editors = recordedEditors();
  const { beforeEffects, step } = stepBeforeEffects();
  const steering: { navigate?: NavigateFunction } = {};
  const tree = (
    <QueryClientProvider client={client}>
      <DocumentRuntime.Provider value={editors.runtime}>
        <KeymapProvider>
          <PrioritiesPage />
          <Address />
          <Steer held={steering} />
          <BeforeEffectsOfRead read={prioritiesQuery()} step={step} />
        </KeymapProvider>
      </DocumentRuntime.Provider>
    </QueryClientProvider>
  );
  if (history === "window") window.history.replaceState(null, "", at);
  const routed = () => {
    const router =
      history === "window" ? (
        <BrowserRouter>{tree}</BrowserRouter>
      ) : (
        <MemoryRouter initialEntries={[at]}>{tree}</MemoryRouter>
      );
    return strict ? <StrictMode>{router}</StrictMode> : router;
  };
  let view = render(routed());
  restores.push(() => {
    view.unmount();
    client.clear();
    for (const spy of [priorities, listing, pages, state, agents, viewer, create, patch])
      spy.mockRestore();
    rect?.mockRestore();
    if (descriptor) Object.defineProperty(HTMLElement.prototype, "clientHeight", descriptor);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    if (history === "window") window.history.replaceState(null, "", "/");
  });
  const writtenElsewhere = (id: string, overrides: Partial<PriorityRow>) => {
    const written = {
      ...answer,
      priorities: (answer.priorities ?? []).map((row) =>
        row.id === id ? { ...row, ...overrides } : row
      ),
    };
    priorities.mockResolvedValue(written);
    act(() => client.setQueryData(prioritiesQuery().queryKey, written));
  };
  const redraw = () => {
    view.unmount();
    view = render(routed());
  };
  const go = (to: string) =>
    act(() => {
      steering.navigate?.(to);
    });
  const back = () =>
    act(() => {
      steering.navigate?.(-1);
    });
  return {
    back,
    beforeEffects,
    client,
    create,
    editors,
    go,
    listing,
    pages,
    patch,
    priorities,
    redraw,
    writtenElsewhere,
  };
}

const FIFTEEN = body({
  priorities: [
    priority("legion-first", {
      title: "Legion works reliably first",
      description: "The first line.\nThe rest of it, which the row shows when it is open.",
      owner: "INFRA controller",
      work: {
        by_status: { in_progress: 5, testing: 1, needs_review: 1, retro: 0, todo: 9, triage: 3 },
        claimed: 2,
        closed_last_7_days: 22,
        newest_event_at: "2026-11-11T10:00:00Z",
        open_asks: 1,
      },
    }),
    priority("linkage-closure", {
      title: "Linkage closure eval",
      owner: "BET controller",
      work: {
        by_status: { in_progress: 1, backlog: 2, icebox: 1 },
        claimed: 0,
        closed_last_7_days: 2,
        newest_event_at: null,
        open_asks: 0,
      },
    }),
    priority("oss-verify", { title: "OSS Verify", owner: "OSSV controller" }),
  ],
});

const R6_COLUMNS = ["Key", "Title", "Status", "Claimed by", "Updated", "Project"];
const OTHER_COLUMNS = [
  "Priority",
  "Queue",
  "Epic",
  "Assignee",
  "Created by",
  "Labels",
  "Open asks",
  "Created",
];

test("the page opens on the priorities, and each fault is a tab of its own the address keeps", async () => {
  const user = userEvent.setup();
  page(
    body({
      ...FIFTEEN,
      work_under_no_priority: { by_project: { CORE: 1 }, count: 1, issues: null },
      priority_work_parked: { by_priority: { "linkage-closure": 1 }, count: 1, issues: null },
    }),
    [issue("CORE-1"), issue("CORE-9", ["linkage-closure"], { status: "backlog" })]
  );
  await screen.findByRole("table", { name: "Priorities table" });
  expect(screen.getAllByRole("heading").map((heading) => heading.textContent)).toEqual([
    "Priorities",
  ]);
  expect(screen.queryByText(/read now|their owner drags/)).toBeNull();
  const tabs = screen.getAllByRole("tab");
  expect(tabs.map((tab) => tab.getAttribute("aria-label"))).toEqual([
    "Priorities 3",
    "Active under no priority 1",
    "Priority work in backlog or icebox 1",
  ]);
  expect(tabs.map((tab) => tab.getAttribute("aria-selected"))).toEqual(["true", "false", "false"]);
  expect(screen.getAllByRole("table").map((table) => table.getAttribute("aria-label"))).toEqual([
    "Priorities table",
  ]);

  await user.click(screen.getByRole("tab", { name: "Active under no priority 1" }));
  const faults = await screen.findByRole("table", {
    name: "Active under no priority table",
  });
  expect(screen.getByTestId("address").textContent).toBe("PUSH /priorities?tab=none");
  expect(screen.queryByRole("table", { name: "Priorities table" })).toBeNull();
  expect(within(screen.getByRole("tabpanel")).getByRole("region")).toHaveAccessibleName(
    "Active under no priority"
  );
  expect(screen.queryByText(/advance no priority|\d+ issues? ·/)).toBeNull();
  expect(await within(faults).findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  expect(within(faults).queryByRole("row", { name: "CORE-9 Work CORE-9" })).toBeNull();

  await user.click(screen.getByRole("tab", { name: "Priority work in backlog or icebox 1" }));
  const backlog = await screen.findByRole("table", {
    name: "Priority work in backlog or icebox table",
  });
  expect(screen.getByTestId("address").textContent).toBe("PUSH /priorities?tab=backlog");
  expect(screen.getAllByRole("table")).toEqual([backlog]);
  expect(screen.queryByText(/backlog or the icebox|\d+ issues? ·/)).toBeNull();
  expect(await within(backlog).findByRole("row", { name: "CORE-9 Work CORE-9" })).toBeDefined();
  expect(within(backlog).queryByRole("row", { name: "CORE-1 Work CORE-1" })).toBeNull();

  await user.click(screen.getByRole("tab", { name: "Priorities 3" }));
  expect(await screen.findByRole("table", { name: "Priorities table" })).toBeDefined();
  expect(screen.getByTestId("address").textContent).toBe("PUSH /priorities?tab=order");
});

test("an address naming a fault's tab opens on it", async () => {
  page(FIFTEEN, [issue("CORE-9", ["linkage-closure"], { status: "backlog" })], true, {
    at: "/priorities?tab=backlog",
  });
  expect(
    await screen.findByRole("table", { name: "Priority work in backlog or icebox table" })
  ).toBeDefined();
  expect(screen.getByRole("tab", { name: "Priority work in backlog or icebox 0" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  expect(screen.queryByRole("table", { name: "Priorities table" })).toBeNull();
});

const OLD_TAB = ["p", "arked"].join("");

test("an address naming a tab the page does not have opens on the priorities, and the name leaves the address, where a tab chosen adds an entry", async () => {
  const user = userEvent.setup();
  const entries = window.history.length;
  page(FIFTEEN, [], true, { at: `/priorities?tab=${OLD_TAB}&p.q=linkage`, history: "window" });
  expect(await screen.findByRole("table", { name: "Priorities table" })).toBeDefined();
  expect(screen.getByRole("tab", { name: "Priorities 3" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await waitFor(() =>
    expect(screen.getByTestId("address").textContent).toBe("REPLACE /priorities?p.q=linkage")
  );
  expect(window.history.length).toBe(entries);
  expect(screen.getByRole("row", { name: "#2 Linkage closure eval" })).toBeDefined();
  expect(screen.queryByRole("row", { name: "#1 Legion works reliably first" })).toBeNull();

  await user.click(screen.getByRole("tab", { name: "Active under no priority 0" }));
  expect(
    await screen.findByRole("table", { name: "Active under no priority table" })
  ).toBeDefined();
  expect(screen.getByTestId("address").textContent).toBe("PUSH /priorities?p.q=linkage&tab=none");
  expect(window.history.length).toBe(entries + 1);
});

test("a click on the tab already chosen writes nothing to the address or the history", async () => {
  const user = userEvent.setup();
  const entries = window.history.length;
  page(FIFTEEN, [], true, { at: "/priorities?tab=none", history: "window" });
  expect(
    await screen.findByRole("table", { name: "Active under no priority table" })
  ).toBeDefined();
  const chosen = screen.getByRole("tab", { name: "Active under no priority 0" });
  expect(chosen).toHaveAttribute("aria-selected", "true");

  await user.click(chosen);
  expect(screen.getByTestId("address").textContent).toBe("POP /priorities?tab=none");
  expect(window.history.length).toBe(entries);
});

test("each fault table asks the issue listing for its statuses, and the backlog-or-icebox one for the move", async () => {
  const user = userEvent.setup();
  const { listing, pages } = page(
    FIFTEEN,
    [
      issue("CORE-1"),
      issue("OPS-12", [], { status: "needs_review" }),
      issue("CORE-9", ["linkage-closure"], {
        status: "backlog",
        moved_at: "2026-11-09T12:00:00Z",
        moved_by: { kind: "user", id: "bob" },
      }),
      issue("OPS-4", ["legion-first", "oss-verify"], { status: "icebox" }),
    ],
    true,
    { at: "/priorities?tab=none" }
  );
  const faults = await screen.findByRole("table", {
    name: "Active under no priority table",
  });
  expect(pages).toHaveBeenCalledWith({
    advances: ["none"],
    status: ["in_progress", "testing", "needs_review", "retro"],
    open: true,
    limit: 200,
    offset: 0,
  });
  expect(
    listing.mock.calls
      .filter(([options]) => options?.advances?.includes("none"))
      .map(([options]) => options)
  ).toEqual([
    { advances: ["none"], status: ["in_progress", "testing", "needs_review", "retro"], open: true },
  ]);

  const cellsOf = async (table: HTMLElement, name: string) => {
    const headers = within(table)
      .getAllByRole("columnheader")
      .map((header) => header.textContent ?? "");
    const row = await within(table).findByRole("row", { name });
    const cells = within(row).getAllByRole("cell");
    return (header: string) => {
      const at = headers.findIndex((text) => text.startsWith(header));
      if (at === -1) throw new Error(`no ${header} column`);
      const cell = cells[at];
      if (cell === undefined) throw new Error(`no ${header} cell`);
      return cell;
    };
  };

  const inFlight = await cellsOf(faults, "OPS-12 Work OPS-12");
  expect(inFlight("Project").textContent).toBe("OPS");
  expect(within(inFlight("Updated")).getByRole("time").getAttribute("datetime")).toBe(
    "2026-11-01T00:00:00Z"
  );
  const faultHeaders = within(faults)
    .getAllByRole("columnheader")
    .map((header) => header.textContent ?? "");
  expect(faultHeaders.some((text) => text.startsWith("Advances"))).toBe(false);
  expect(faultHeaders.some((text) => text.startsWith("Moved there"))).toBe(false);
  expect(faultHeaders.some((text) => text.startsWith("Reason"))).toBe(false);

  await user.click(
    within(screen.getByRole("region", { name: "Active under no priority" })).getByRole("button", {
      name: "Columns",
    })
  );
  const menu = screen.getByRole("dialog", { name: "Columns" });
  for (const name of R6_COLUMNS) expect(within(menu).getByRole("checkbox", { name })).toBeChecked();
  for (const name of OTHER_COLUMNS)
    expect(within(menu).getByRole("checkbox", { name })).not.toBeChecked();
  for (const name of ["Advances", "Moved there", "Reason"])
    expect(within(menu).queryByRole("checkbox", { name })).toBeNull();
  await user.keyboard("{Escape}");

  await user.click(screen.getByRole("tab", { name: "Priority work in backlog or icebox 0" }));
  const backlog = await screen.findByRole("table", {
    name: "Priority work in backlog or icebox table",
  });
  await user.click(
    within(screen.getByRole("region", { name: "Priority work in backlog or icebox" })).getByRole(
      "button",
      { name: "Columns" }
    )
  );
  const backlogMenu = screen.getByRole("dialog", { name: "Columns" });
  for (const name of [...R6_COLUMNS.filter((one) => one !== "Updated"), "Advances", "Moved there"])
    expect(within(backlogMenu).getByRole("checkbox", { name })).toBeChecked();
  expect(within(backlogMenu).queryByRole("checkbox", { name: "Reason" })).toBeNull();
  for (const name of ["Updated", ...OTHER_COLUMNS])
    expect(within(backlogMenu).getByRole("checkbox", { name })).not.toBeChecked();
  await user.keyboard("{Escape}");
  expect(listing).toHaveBeenCalledWith({
    advances: ["any"],
    own: true,
    status: ["backlog", "icebox"],
    moved: true,
    open: true,
  });

  const moved = await cellsOf(backlog, "CORE-9 Work CORE-9");
  expect(moved("Project").textContent).toBe("CORE");
  expect(
    within(backlog)
      .getAllByRole("columnheader")
      .some((header) => header.textContent?.startsWith("Updated"))
  ).toBe(false);
  expect(
    within(moved("Advances"))
      .getByRole("link", { name: "#2 Linkage closure eval" })
      .getAttribute("href")
  ).toBe("/priorities/linkage-closure");
  expect(within(moved("Moved there")).getByRole("time").getAttribute("datetime")).toBe(
    "2026-11-09T12:00:00Z"
  );
  expect(moved("Moved there").textContent).toContain("bob");
  expect(within(backlog).getByRole("columnheader", { name: /^Advances/ }).style.width).toBe(
    "160px"
  );
  expect(within(backlog).getAllByRole("columnheader").at(-1)?.textContent).not.toBe("");
  const unrecorded = await cellsOf(backlog, "OPS-4 Work OPS-4");
  const chips = within(unrecorded("Advances")).getAllByRole("link");
  expect(
    chips.map((link) => ({
      drawn: [...link.children].map((part) => part.textContent),
      name: link.getAttribute("aria-label"),
      title: link.getAttribute("title"),
    }))
  ).toEqual([
    {
      drawn: ["#1", "Legion works reliably first"],
      name: "#1 Legion works reliably first",
      title: "Legion works reliably first",
    },
    { drawn: ["#3", "OSS Verify"], name: "#3 OSS Verify", title: "OSS Verify" },
  ]);
  expect(unrecorded("Moved there").textContent).toBe("");
  expect(within(unrecorded("Moved there")).queryByRole("time")).toBeNull();

  const faultReads = listing.mock.calls.filter(([options]) =>
    ["none", "any"].includes(options?.advances?.[0] ?? "")
  );
  expect(faultReads.length).toBeGreaterThan(0);
  expect(faultReads.every(([options]) => options?.status !== undefined)).toBe(true);
});

test("a Priority column shown on a fault list stays shown across a tab switch and the page drawn again", async () => {
  const user = userEvent.setup();
  const { redraw } = page(FIFTEEN, [issue("CORE-1")], true, { at: "/priorities?tab=none" });
  const priorityShown = async () =>
    within(await screen.findByRole("table", { name: "Active under no priority table" }))
      .getAllByRole("columnheader")
      .some((header) => header.textContent?.startsWith("Priority") === true);
  expect(await priorityShown()).toBe(false);
  await user.click(
    within(screen.getByRole("region", { name: "Active under no priority" })).getByRole("button", {
      name: "Columns",
    })
  );
  await user.click(
    within(screen.getByRole("dialog", { name: "Columns" })).getByRole("checkbox", {
      name: "Priority",
    })
  );
  await user.keyboard("{Escape}");
  expect(await priorityShown()).toBe(true);

  await user.click(screen.getByRole("tab", { name: "Priorities 3" }));
  expect(await screen.findByRole("table", { name: "Priorities table" })).toBeDefined();
  await user.click(screen.getByRole("tab", { name: "Active under no priority 0" }));
  expect(await priorityShown()).toBe(true);

  redraw();
  expect(await priorityShown()).toBe(true);
});

test.each([
  ["none", "", "No issue is in flight under no priority."],
  ["none", "&n.q=rollout", "No issues match these filters."],
  ["none", "&n.status=testing", "No issues match these filters."],
  ["backlog", "", "No priority work is in backlog or icebox."],
  ["backlog", "&k.q=rollout", "No issues match these filters."],
  ["backlog", "&k.status=icebox", "No issues match these filters."],
] as const)("an empty fault list at ?tab=%s%s says: %s", async (tab, narrowed, said) => {
  page(FIFTEEN, [], true, { at: `/priorities?tab=${tab}${narrowed}` });
  const list = await screen.findByRole("region", {
    name: tab === "none" ? "Active under no priority" : "Priority work in backlog or icebox",
  });
  expect(await within(list).findByText(said)).toBeDefined();
  for (const other of [
    "No issue is in flight under no priority.",
    "No priority work is in backlog or icebox.",
    "No issues match these filters.",
  ].filter((sentence) => sentence !== said))
    expect(within(list).queryByText(other)).toBeNull();
});

test("with no priority the page says so, and offers a writer the way to add the first", async () => {
  const user = userEvent.setup();
  const { create } = page(body({ empty: "No priority has been written yet." }));
  expect(await screen.findByText("No priority has been written yet.")).toBeDefined();
  expect(screen.queryByRole("table", { name: "Priorities table" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "New priority" }));
  await user.type(screen.getByRole("textbox", { name: "Title of the new priority" }), "First");
  await user.click(screen.getByRole("button", { name: "Add priority" }));
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  expect(create.mock.calls[0]?.[0]).toEqual({ title: "First" });
});

const EMPTY_SAID = "No priority has been written yet.";
const EMPTY = body({ empty: EMPTY_SAID });

const refusedAsExisting = () =>
  new ApiError(409, { code: "PRIORITY_EXISTS", error: "A priority first exists." });

function emptyNewPriority(): HTMLElement {
  return within(screen.getByRole("region", { name: "Priorities empty state" })).getByRole(
    "button",
    { name: "New priority" }
  );
}

function tableNewPriority(): HTMLElement {
  const row = controlBar(
    "the priorities table",
    screen.getByRole("region", { name: "Priorities" })
  );
  return within(row).getByRole("button", { name: "New priority" });
}

async function addFromEmptyPage(user: UserEvent, title: string): Promise<void> {
  await user.click(emptyNewPriority());
  await user.type(
    screen.getByRole("textbox", { name: "Title of the new priority" }),
    `${title}{Enter}`
  );
}

interface PageReads {
  readonly client: QueryClient;
  readonly priorities: { mockResolvedValue(answer: Priorities): unknown };
}

async function firstWrittenElsewhere({ client, priorities }: PageReads): Promise<void> {
  priorities.mockResolvedValue(body({ priorities: [priority("theirs", { title: "Theirs" })] }));
  await act(() => client.invalidateQueries({ queryKey: prioritiesQuery().queryKey }));
  await screen.findByRole("row", { name: "#1 Theirs" });
}

async function landFirst(
  { priorities }: Pick<PageReads, "priorities">,
  held: { resolve(created: Priority): void }
): Promise<void> {
  priorities.mockResolvedValue(body({ priorities: [priority("first", { title: "First" })] }));
  await act(async () => held.resolve(saved("first")));
  await screen.findByRole("row", { name: "#1 First" });
}

test("when More holds New priority, it takes focus after the first Add and after Cancel", async () => {
  const restoreLayout = layOutBar({ width: 390 });
  const user = userEvent.setup();
  const view = page(EMPTY);
  const held = Promise.withResolvers<Priority>();
  view.create.mockImplementationOnce(() => held.promise);
  try {
    await screen.findByText(EMPTY_SAID);
    await addFromEmptyPage(user, "First");
    await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));
    await landFirst(view, held);

    const bar = within(controlBar("the priorities table"));
    const more = bar.getByRole("button", { name: "More" });
    expect(more).toHaveFocus();
    expect(bar.queryByRole("button", { name: "New priority" })).toBeNull();
    await user.click(more);
    await user.click(screen.getByRole("menuitem", { name: "New priority" }));
    const form = screen.getByRole("form", { name: "New priority" });
    await user.click(within(form).getByRole("button", { name: "Cancel" }));
    expect(form).not.toBeInTheDocument();
    expect(more).toHaveFocus();
  } finally {
    restoreLayout();
  }
});

test("the first priority added from the empty page leaves the keyboard focus on the table's New priority", async () => {
  const user = userEvent.setup();
  const { create, priorities } = page(body({ empty: "No priority has been written yet." }));
  create.mockImplementation(async () => {
    priorities.mockResolvedValue(body({ priorities: [priority("first", { title: "First" })] }));
    return saved("first");
  });
  await screen.findByText("No priority has been written yet.");
  await user.click(screen.getByRole("button", { name: "New priority" }));
  await user.type(
    screen.getByRole("textbox", { name: "Title of the new priority" }),
    "First{Enter}"
  );
  await screen.findByRole("row", { name: "#1 First" });
  expect(screen.queryByText("No priority has been written yet.")).toBeNull();
  expect(document.activeElement).toBe(tableNewPriority());
});

test("a first priority Dispatch refuses leaves the empty page and the keyboard focus on its New priority, and another person's first priority then moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const { client, create } = view;
  create.mockRejectedValue(refusedAsExisting());
  await screen.findByText(EMPTY_SAID);
  const opener = screen.getByRole("button", { name: "New priority" });
  await user.click(opener);
  await user.type(
    screen.getByRole("textbox", { name: "Title of the new priority" }),
    "First{Enter}"
  );
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  await waitFor(() =>
    expect(client.getQueryState(prioritiesQuery().queryKey)?.dataUpdateCount).toBe(2)
  );
  expect(screen.getByText(EMPTY_SAID)).toBeDefined();
  expect(screen.queryByRole("table", { name: "Priorities table" })).toBeNull();
  expect(document.activeElement).toBe(opener);

  await firstWrittenElsewhere(view);
  expect(document.activeElement).toBe(document.body);
});

test("a refused Add's share ends though the empty state went before the refusal came, so another person's first priority then moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const { create, go, priorities } = view;
  const held = Promise.withResolvers<Priority>();
  create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  await go("/priorities?tab=none");
  await screen.findByRole("region", { name: "Active under no priority" });
  expect(screen.queryByText(EMPTY_SAID)).toBeNull();
  const reads = priorities.mock.calls.length;
  await act(async () => held.reject(refusedAsExisting()));
  await waitFor(() => expect(priorities.mock.calls.length).toBeGreaterThan(reads));
  await go("/priorities");
  await screen.findByText(EMPTY_SAID);
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(emptyNewPriority());

  await firstWrittenElsewhere(view);
  expect(document.activeElement).toBe(document.body);
});

test("a refusal of a later Add leaves the landing an earlier Add still owes, so the first priority's read puts the focus on the table's New priority", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const { client, create } = view;
  const first = Promise.withResolvers<Priority>();
  create
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(() => Promise.reject(refusedAsExisting()));
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  await addFromEmptyPage(user, "Second");
  await waitFor(() =>
    expect(writesOf(client).rows()).toContainEqual(
      expect.objectContaining({ detail: "Second", status: "refused" })
    )
  );
  expect(document.activeElement).toBe(emptyNewPriority());

  await landFirst(view, first);
  expect(document.activeElement).toBe(tableNewPriority());
});

test("a refusal of an earlier Add takes back its own share while a later Add is still out, so a refusal of both leaves nothing owed and another person's first priority moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const { client, create } = view;
  const first = Promise.withResolvers<Priority>();
  const second = Promise.withResolvers<Priority>();
  create.mockImplementationOnce(() => first.promise).mockImplementationOnce(() => second.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  await addFromEmptyPage(user, "Second");
  await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
  expect(document.activeElement).toBe(emptyNewPriority());
  await act(async () => first.reject(refusedAsExisting()));
  await act(async () => second.reject(refusedAsExisting()));
  await waitFor(() =>
    expect(writesOf(client).rows()).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ detail: "First", status: "refused" }),
        expect.objectContaining({ detail: "Second", status: "refused" }),
      ])
    )
  );
  expect(document.activeElement).toBe(emptyNewPriority());

  await firstWrittenElsewhere(view);
  expect(document.activeElement).toBe(document.body);
});

test("with no Add of the reader's owed, another person's first priority moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  await screen.findByText(EMPTY_SAID);
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(emptyNewPriority());

  await firstWrittenElsewhere(view);
  expect(document.activeElement).toBe(document.body);
});

test.each([
  ["a click on a blank spot", (user: UserEvent) => user.click(screen.getByText(EMPTY_SAID)), false],
  [
    "a Tab off the page from the empty state's New priority",
    (user: UserEvent) => user.tab(),
    false,
  ],
  ["a Shift+Tab to the chosen tab", (user: UserEvent) => user.tab({ shift: true }), true],
] as const)(
  "%s, the reader's own act while an Add is out, keeps the focus where it put it once the priority is read",
  async (_act, move, onTab) => {
    const user = userEvent.setup();
    const view = page(EMPTY);
    const held = Promise.withResolvers<Priority>();
    view.create.mockImplementationOnce(() => held.promise);
    await screen.findByText(EMPTY_SAID);
    await addFromEmptyPage(user, "First");
    await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));
    expect(document.activeElement).toBe(emptyNewPriority());
    await move(user);
    const place = document.activeElement;
    expect(place).toBe(onTab ? screen.getByRole("tab", { name: "Priorities 0" }) : document.body);

    await landFirst(view, held);
    expect(document.activeElement).toBe(place);
  }
);

test("a title typed in the empty state's form, opened again while an Add is out, leaves the focus on the table's New priority once the priority is read", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const held = Promise.withResolvers<Priority>();
  view.create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));
  await user.click(emptyNewPriority());
  const title = screen.getByRole("textbox", { name: "Title of the new priority" });
  await user.type(title, "Sec");
  expect(document.activeElement).toBe(title);

  await landFirst(view, held);
  expect(document.activeElement).toBe(tableNewPriority());
});

test("a reader's act between the commit that takes the empty state away and the page's effects keeps the focus where it put it", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const held = Promise.withResolvers<Priority>();
  view.create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));
  expect(document.activeElement).toBe(emptyNewPriority());
  view.beforeEffects(() => screen.getByRole("tab", { name: "Priorities 1" }).focus());

  await landFirst(view, held);
  expect(document.activeElement).toBe(screen.getByRole("tab", { name: "Priorities 1" }));
});

test("a page drawn again while an Add is out owes no landing, so the priority's read moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const held = Promise.withResolvers<Priority>();
  view.create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));
  view.redraw();
  await screen.findByText(EMPTY_SAID);
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(emptyNewPriority());

  await landFirst(view, held);
  expect(document.activeElement).toBe(document.body);
});

test("a Back between the page's tabs while an Add is out owes no landing, so the priority's read moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const held = Promise.withResolvers<Priority>();
  view.create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));
  await user.click(screen.getByRole("tab", { name: "Active under no priority 0" }));
  await screen.findByRole("region", { name: "Active under no priority" });
  await view.back();
  await screen.findByText(EMPTY_SAID);
  expect(screen.getByTestId("address").textContent).toBe("POP /priorities");
  await user.click(screen.getByText(EMPTY_SAID));
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(emptyNewPriority());

  await landFirst(view, held);
  expect(document.activeElement).toBe(document.body);
});

test("a Retry on the read's error screen while an Add is out owes no landing, so the priority it reads moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const { client, priorities } = view;
  const held = Promise.withResolvers<Priority>();
  view.create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));
  expect(document.activeElement).toBe(emptyNewPriority());
  priorities.mockRejectedValue(new Error("The priorities could not be read."));
  await act(() => client.invalidateQueries({ queryKey: prioritiesQuery().queryKey }));
  await screen.findByText("Could not load the priorities.");
  expect(screen.queryByText(EMPTY_SAID)).toBeNull();
  priorities.mockResolvedValue(body({ priorities: [priority("first", { title: "First" })] }));
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await screen.findByRole("row", { name: "#1 First" });

  await landFirst(view, held);
  expect(document.activeElement).toBe(document.body);
});

test("an Add refused after another person's first priority ended its share takes nothing from the next first Add, whose read puts the focus on the table's New priority", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const { client, create, priorities } = view;
  const held = Promise.withResolvers<Priority>();
  create
    .mockImplementationOnce(() => held.promise)
    .mockImplementationOnce(async () => {
      priorities.mockResolvedValue(body({ priorities: [priority("second", { title: "Second" })] }));
      return saved("second");
    });
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  await firstWrittenElsewhere(view);
  const reads = priorities.mock.calls.length;
  await act(async () => held.reject(refusedAsExisting()));
  await waitFor(() => expect(priorities.mock.calls.length).toBeGreaterThan(reads));
  priorities.mockResolvedValue(EMPTY);
  await act(() => client.invalidateQueries({ queryKey: prioritiesQuery().queryKey }));
  await screen.findByText(EMPTY_SAID);

  await addFromEmptyPage(user, "Second");
  await screen.findByRole("row", { name: "#1 Second" });
  expect(document.activeElement).toBe(tableNewPriority());
});

test("under StrictMode the first priority added from the empty page leaves the keyboard focus on the table's New priority", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY, [], true, { strict: true });
  const held = Promise.withResolvers<Priority>();
  view.create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));

  await landFirst(view, held);
  expect(document.activeElement).toBe(tableNewPriority());
});

test("with no priority a reader who may not write one is shown only the sentence", async () => {
  page(body({ empty: "No priority has been written yet." }), [], false);
  expect(await screen.findByText("No priority has been written yet.")).toBeDefined();
  expect(screen.queryByRole("button", { name: "New priority" })).toBeNull();
});

const DESKTOP_BOX = 910;
const PHONE_BOX = 342;

test("a row counts the work in flight, waiting and in backlog or icebox, shows its newest event, and what closed when asked", async () => {
  const user = userEvent.setup();
  page(FIFTEEN, [], true, { box: DESKTOP_BOX });
  const row = await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  const texts = (of: HTMLElement) =>
    within(of)
      .getAllByRole("cell")
      .map((cell) => cell.textContent);
  expect(
    screen.getAllByRole("columnheader").map((header) => header.textContent?.replace("Filter", ""))
  ).toEqual([
    "#▲",
    "Priority",
    "Owner",
    "Active",
    "Triage, Todo",
    "Backlog, icebox",
    "Newest event",
  ]);
  expect(texts(row).slice(3, 6)).toEqual(["7", "12", "0"]);
  expect(within(row).getByRole("time").getAttribute("datetime")).toBe("2026-11-11T10:00:00Z");
  for (const [at, name] of ["Active", "Triage, Todo", "Backlog, icebox"].entries()) {
    const header = screen.getByRole("columnheader", { name: new RegExp(`^${name}`) });
    const words = within(header).getByRole("button", { name });
    const cell = within(row).getAllByRole("cell")[3 + at]?.firstElementChild;
    expect({
      cell: cell?.className.split(" ").slice(0, 2),
      edge: words.parentElement?.className.split(" ").includes("justify-end"),
      name,
      width: header.style.width,
      words: words.className,
    }).toEqual({
      cell: ["block", "text-right"],
      edge: true,
      name,
      width: "76px",
      words: "flex min-w-0 items-center gap-1 text-right",
    });
  }
  const newest = screen.getByRole("columnheader", { name: /^Newest event/ });
  expect([
    newest.style.width,
    within(newest).getByRole("button", { name: "Newest event" }).className,
  ]).toEqual(["104px", "flex min-w-0 items-center gap-1 text-left"]);

  await user.click(
    within(screen.getByRole("region", { name: "Priorities" })).getByRole("button", {
      name: "Columns",
    })
  );
  const menu = screen.getByRole("dialog", { name: "Columns" });
  expect(within(menu).getByRole("checkbox", { name: "Newest event" })).toBeChecked();
  await user.click(within(menu).getByRole("checkbox", { name: "Closed, 7 days" }));
  expect(texts(row).slice(3, 7)).toEqual(["7", "12", "0", "22"]);
  const second = screen.getByRole("row", { name: "#2 Linkage closure eval" });
  expect(texts(second).slice(3)).toEqual(["1", "0", "3", "2", "Never"]);
});

test("on a phone the table draws the place and one cell, which names the owner, the counts and the newest event", async () => {
  page(FIFTEEN, [], true, { box: PHONE_BOX });
  const row = await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  expect(
    screen.getAllByRole("columnheader").map((header) => {
      const line = header.firstElementChild?.className.split(" ") ?? [];
      return {
        filter: within(header).queryAllByTitle(/^Filter/).length > 0,
        name: header.textContent?.replace("Filter", ""),
        oneLine: !line.includes("flex-col") && !line.includes("justify-end"),
        width: header.style.width,
      };
    })
  ).toEqual([
    { filter: false, name: "#▲", oneLine: true, width: "76px" },
    { filter: true, name: "Priority", oneLine: true, width: `${PHONE_BOX - 76}px` },
  ]);
  expect(
    within(screen.getByRole("region", { name: "Priorities" })).queryByRole("button", {
      name: "Columns",
    })
  ).toBeNull();
  const divided = (cell: HTMLElement) => cell.className.split(" ").includes("border-r");
  expect(screen.getAllByRole("columnheader").map(divided)).toEqual([false, false]);
  const cells = within(row).getAllByRole("cell");
  const [place, title] = cells;
  if (place === undefined || title === undefined) throw new Error("the row draws no two cells");
  expect(cells).toHaveLength(2);
  expect(cells.map(divided)).toEqual([false, false]);
  expect(
    within(place)
      .getAllByRole("button")
      .map((button) => button.getAttribute("aria-label"))
  ).toEqual([
    "Move #1 Legion works reliably first: drag it, or press the up and down arrows",
    "Open #1 Legion works reliably first",
  ]);
  const phoneLine = (cell: HTMLElement | undefined) => cell?.firstElementChild?.lastElementChild;
  expect(phoneLine(title)?.textContent).toStartWith(
    "INFRA controller · Active 7 · Triage, Todo 12 · Backlog, icebox 0 · "
  );
  expect(within(title).getByRole("time").getAttribute("datetime")).toBe("2026-11-11T10:00:00Z");
  const second = screen.getByRole("row", { name: "#2 Linkage closure eval" });
  expect(phoneLine(within(second).getAllByRole("cell")[1])?.textContent).toBe(
    "BET controller · Active 1 · Triage, Todo 0 · Backlog, icebox 3 · Never"
  );
});

test("on a phone held sideways the place and the title take the whole box", async () => {
  page(FIFTEEN, [], true, { box: 560 });
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  expect(screen.getAllByRole("columnheader").map((header) => header.style.width)).toEqual([
    "76px",
    `${560 - 76}px`,
  ]);
});

test("the start of a description shows on a closed row, its lines run together in two lines at most, and the whole of it when it opens", async () => {
  const user = userEvent.setup();
  const { editors } = page(FIFTEEN, [issue("CORE-1", ["legion-first"]), issue("CORE-2")]);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  const excerpt = await screen.findByText(
    "The first line. The rest of it, which the row shows when it is open."
  );
  expect(excerpt.className.split(" ")).toContain("line-clamp-2");
  await user.click(screen.getByRole("button", { name: "Open #1 Legion works reliably first" }));
  const { box } = await editors.named("Description of #1");
  expect(box.classList.contains("ProseMirror")).toBe(true);
  expect(box.textContent).toBe(
    "The first line. The rest of it, which the row shows when it is open."
  );
});

test("a closed row runs a description's paragraphs together, a reference read as its key", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Ship the parser",
  });
  page(
    body({
      priorities: [
        priority("local-testing", {
          description:
            "Start with dispatch://CORE-1.\n\nEvery reader of **this** deployment reaches the same corpus.",
          title: "Local testing is one command",
        }),
      ],
    })
  );
  restores.push(() => summary.mockRestore());
  const row = await screen.findByRole("row", { name: "#1 Local testing is one command" });
  const excerpt = await within(row).findByText(
    "Start with CORE-1. Every reader of this deployment reaches the same corpus."
  );
  expect(excerpt.className.split(" ")).toContain("line-clamp-2");
});

test("a closed row draws its description's excerpt from the tree the priorities read sends", async () => {
  const tree = displayTree("The **opening** line, from the tree.\n\nThe rest of it.");
  const parses = countEngineParses();
  restores.push(parses.restore);
  page(
    body({
      priorities: [
        priority("legion-first", {
          description: "The **opening** line.\n\nThe rest of it.",
          description_tree: tree,
          title: "Legion works reliably first",
        }),
      ],
    })
  );
  const row = await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  expect(
    await within(row).findByText("The opening line, from the tree. The rest of it.")
  ).toBeDefined();
  expect(parses.count()).toBe(0);
});

test("a closed row's excerpt names its references from the priorities read and reads none of them", async () => {
  const never = () => new Promise<never>(() => {});
  const reads = [
    spyOn(api, "getIssueSummary").mockImplementation(never),
    spyOn(api, "getAsk").mockImplementation(never),
    spyOn(api, "getComment").mockImplementation(never),
  ];
  restores.push(() => {
    for (const read of reads) read.mockRestore();
  });
  const alice = { id: "alice", kind: "user" as const };
  page(
    body({
      priorities: [
        priority("cites", {
          description:
            "The method is dispatch://CORE-1/ask/ask-1, as dispatch://CORE-1/comment/c-1 says, after CORE-2.",
          description_references: [
            {
              author: alice,
              gone: false,
              kind: "ask",
              name: "Which way?",
              ref: "dispatch://CORE-1/ask/ask-1",
            },
            {
              author: alice,
              gone: false,
              kind: "comment",
              name: "The brief.",
              ref: "dispatch://CORE-1/comment/c-1",
            },
            {
              gone: false,
              kind: "issue",
              name: "Fix it",
              ref: "dispatch://CORE-2",
              status: "todo",
            },
          ],
          title: "Cites three",
        }),
      ],
    })
  );
  const row = await screen.findByRole("row", { name: "#1 Cites three" });
  expect(
    await within(row).findByText(
      "The method is CORE-1 · question by alice, as CORE-1 · comment by alice says, after CORE-2."
    )
  ).toBeDefined();
  expect(reads.map((read) => read.mock.calls.length)).toEqual([0, 0, 0]);
});

const NESTED = `${"*a ".repeat(101)}b${" c*".repeat(101)}`;

const NESTED_TREE: DisplayTree = {
  content: [{ content: [{ text: NESTED, type: "text" }], type: "paragraph" }],
  type: "doc",
};

test("a closed row's excerpt is drawn from the server's tree of its description, and nothing on the page parses it", async () => {
  const parses = countEngineParses();
  restores.push(parses.restore);
  page(
    body({
      priorities: [
        priority("nested", {
          description: NESTED,
          description_tree: NESTED_TREE,
          title: "Nested past the bound",
        }),
      ],
    })
  );
  const row = await screen.findByRole("row", { name: "#1 Nested past the bound" });
  const excerpt = await within(row).findByText(`${NESTED.slice(0, 400)}…`);
  expect(excerpt.className.split(" ")).toContain("line-clamp-2");
  expect(parses.count()).toBe(0);
});

test("opening a row shows its description and no work: the work is on the priority's own page", async () => {
  const user = userEvent.setup();
  const { editors, listing } = page(FIFTEEN, [issue("CORE-1", ["legion-first"]), issue("OPS-3")]);
  const row = await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  await user.click(screen.getByRole("button", { name: "Open #1 Legion works reliably first" }));
  await editors.named("Description of #1");
  expect(screen.getAllByRole("table").map((table) => table.getAttribute("aria-label"))).toEqual([
    "Priorities table",
  ]);
  expect(screen.queryByRole("region", { name: /^Work advancing/ })).toBeNull();
  expect(listing).not.toHaveBeenCalledWith({ advances: ["legion-first"], open: true });
  expect(
    within(row).getByRole("link", { name: "Legion works reliably first" }).getAttribute("href")
  ).toBe("/priorities/legion-first");
});

test("a person who may write adds a priority from the bar's New priority, whose form stands under the bar", async () => {
  const user = userEvent.setup();
  const { create } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  const bar = controlBar(
    "the priorities table",
    screen.getByRole("region", { name: "Priorities" })
  );
  expect(within(bar).getByRole("searchbox", { name: "Search priorities" })).toHaveAttribute(
    "placeholder",
    "Search priorities"
  );
  const action = within(bar).getByRole("button", { name: "New priority" });
  expect(action).toHaveAttribute("data-control", "bar-action");
  await user.click(action);
  const form = screen.getByRole("form", { name: "New priority" });
  expect(bar.contains(form)).toBe(false);
  expect(precedes(bar, form)).toBe(true);
  await user.type(
    screen.getByRole("textbox", { name: "Title of the new priority" }),
    "Spend ruthlessly"
  );
  await user.click(screen.getByRole("button", { name: "Add priority" }));
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  expect(create.mock.calls[0]?.[0]).toEqual({ title: "Spend ruthlessly" });
  expect(screen.queryByRole("form", { name: "New priority" })).toBeNull();
  expect(action).toHaveFocus();
});

test("the New priority title holds no more than an issue title may, so no longer title is sent", async () => {
  const user = userEvent.setup();
  const { create } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  await user.click(screen.getByRole("button", { name: "New priority" }));
  const title = screen.getByRole("textbox", {
    name: "Title of the new priority",
  }) as HTMLInputElement;
  expect(title.maxLength).toBe(ISSUE_TITLE_MAX);
  await user.click(title);
  await user.paste("t".repeat(ISSUE_TITLE_MAX + 1));
  await user.click(screen.getByRole("button", { name: "Add priority" }));
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  expect(create.mock.calls[0]?.[0]).toEqual({ title: "t".repeat(ISSUE_TITLE_MAX) });
});

test.each([
  ["the table's control row at 1280 px", FIFTEEN, DESKTOP_BOX],
  ["the table's control row at 390 px", FIFTEEN, PHONE_BOX],
  ["the empty page", EMPTY, undefined],
] as const)(
  "Cancel in %s closes the New priority form and puts the focus back on New priority",
  async (_where, answer, box) => {
    const user = userEvent.setup();
    page(answer, [], true, { box });
    await screen.findByRole("region", {
      name: answer === EMPTY ? "Priorities empty state" : "Priorities",
    });
    const opener = await screen.findByRole("button", { name: "New priority" });
    await user.click(opener);
    const form = screen.getByRole("form", { name: "New priority" });
    await user.click(within(form).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("form", { name: "New priority" })).toBeNull();
    expect(document.activeElement).toBe(opener);
  }
);

test.each([
  ["Enter in the title box", async (user: UserEvent) => user.keyboard("{Enter}")],
  [
    "a click on Add priority",
    async (user: UserEvent) => user.click(screen.getByRole("button", { name: "Add priority" })),
  ],
  [
    "Space on Add priority",
    async (user: UserEvent) => {
      await user.tab();
      expect(document.activeElement).toBe(screen.getByRole("button", { name: "Add priority" }));
      await user.keyboard(" ");
    },
  ],
] as const)(
  "Add priority by %s closes the New priority form, sends its title and puts the focus back on New priority",
  async (_way, press) => {
    const user = userEvent.setup();
    const { client, create } = page(FIFTEEN);
    await screen.findByRole("row", { name: "#1 Legion works reliably first" });
    const opener = screen.getByRole("button", { name: "New priority" });
    await user.click(opener);
    const form = screen.getByRole("form", { name: "New priority" });
    await user.type(
      within(form).getByRole("textbox", { name: "Title of the new priority" }),
      "Spend ruthlessly"
    );
    await press(user);
    expect(screen.queryByRole("form", { name: "New priority" })).toBeNull();
    await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    expect(create.mock.calls[0]?.[0]).toEqual({ title: "Spend ruthlessly" });
    await waitFor(() =>
      expect(client.getQueryState(prioritiesQuery().queryKey)?.dataUpdateCount).toBe(2)
    );
    expect(document.activeElement).toBe(opener);
  }
);

test("a blank title keeps the New priority form open and the focus in its title box", async () => {
  const user = userEvent.setup();
  const { create } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  await user.click(screen.getByRole("button", { name: "New priority" }));
  const form = screen.getByRole("form", { name: "New priority" });
  const title = within(form).getByRole("textbox", { name: "Title of the new priority" });
  await user.type(title, "   {Enter}");
  expect(screen.getByRole("form", { name: "New priority" })).toBe(form);
  expect(document.activeElement).toBe(title);
  expect(
    (within(form).getByRole("button", { name: "Add priority" }) as HTMLButtonElement).disabled
  ).toBe(true);
  expect(create).not.toHaveBeenCalled();
});

test("an Add Dispatch refuses in the control row keeps the keyboard focus on its New priority", async () => {
  const user = userEvent.setup();
  const { client, create } = page(FIFTEEN);
  create.mockRejectedValue(refusedAsExisting());
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  const opener = screen.getByRole("button", { name: "New priority" });
  await user.click(opener);
  await user.type(
    screen.getByRole("textbox", { name: "Title of the new priority" }),
    "Spend ruthlessly{Enter}"
  );
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  await waitFor(() =>
    expect(client.getQueryState(prioritiesQuery().queryKey)?.dataUpdateCount).toBe(2)
  );
  expect(writesOf(client).rows()).toContainEqual(
    expect.objectContaining({ detail: "Spend ruthlessly", status: "refused" })
  );
  expect(document.activeElement).toBe(opener);
});

test("a title is a link to the priority's own page, where it is renamed, and no field", async () => {
  page(FIFTEEN);
  const row = await screen.findByRole("row", { name: "#2 Linkage closure eval" });
  expect(within(row).getByRole("link", { name: "Linkage closure eval" }).getAttribute("href")).toBe(
    "/priorities/linkage-closure"
  );
  expect(within(row).queryByRole("textbox")).toBeNull();
  expect(screen.getByRole("columnheader", { name: /^#/ })).toBeDefined();
  const owner = within(row).getByText("BET controller");
  expect({
    cut: /truncate|line-clamp|text-ellipsis|whitespace-nowrap/.test(owner.className),
    text: owner.textContent,
  }).toEqual({ cut: false, text: "BET controller" });
});

test("a 94-character title shows whole on its row, with no clamp and no cut", async () => {
  const long =
    "Every Legion phase worker reaches a merged pull request without a person's hands in between it";
  expect(long.length).toBe(94);
  const summary = "A phase worker that finishes its phase hands the next one a head it can act on.";
  page(
    body({
      priorities: [
        priority("phase-workers", { description: `${summary}\n\nThe rest.`, title: long }),
      ],
    })
  );
  const row = await screen.findByRole("row", { name: `#1 ${long}` });
  const link = within(row).getByRole("link", { name: long });
  expect(link.textContent).toBe(long);
  const cell = link.closest("td");
  const around: Element[] = [];
  for (let at = link.parentElement; at !== null && at !== cell; at = at.parentElement)
    around.push(at);
  for (const element of [link, ...link.querySelectorAll("*"), ...around]) {
    const classes = element.getAttribute("class") ?? "";
    expect({ classes, cut: /line-clamp|truncate|text-ellipsis/.test(classes) }).toEqual({
      classes,
      cut: false,
    });
  }
  const line = await within(row).findByTitle(`${summary} The rest.`);
  expect(line.textContent).toBe(`${summary} The rest.`);
  expect(line.className).toBe(`line-clamp-2 break-words text-xs ${textMutedOnCanvas}`);
});

test("the reader's description kept beside a row outlives the row leaving the table, and is written when they use it", async () => {
  const user = userEvent.setup();
  const { editors, patch, writtenElsewhere } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#2 Linkage closure eval" });
  await user.click(screen.getByRole("button", { name: "Open #2 Linkage closure eval" }));
  const { handle } = await editors.named("Description of #2");
  handle.view.focus();
  writeAtEnd(handle, "Mine.");
  writtenElsewhere("linkage-closure", { description: "Written elsewhere." });
  const notice = () =>
    screen.queryByRole("alert", { name: "Description of #2, changed by another person" });
  expect(notice()).not.toBeNull();
  const search = screen.getByRole("searchbox", { name: "Search priorities" });
  await user.type(search, "OSS");
  await waitFor(() =>
    expect(screen.queryByRole("row", { name: "#2 Linkage closure eval" })).toBeNull()
  );
  expect(notice()).not.toBeNull();
  await user.clear(search);
  await editors.named("Description of #2");
  const kept = notice();
  if (kept === null) throw new Error("no notice beside the description drawn again");
  expect(within(kept).getByText(/Mine\./)).toBeDefined();
  expect(patch).not.toHaveBeenCalled();
  await user.click(within(kept).getByRole("button", { name: "Use my text" }));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual([
    "linkage-closure",
    { description: "Mine.\n", expected: { description: "Written elsewhere." } },
  ]);
});

test("Use my text of a row's description above the table, the row not drawn, is made on the stopped write its texts were made on, which its landing lets go", async () => {
  const user = userEvent.setup();
  const { client, editors, patch, priorities } = page(FIFTEEN);
  let stored = "";
  patch.mockImplementation(async (id, input) => {
    if (input.description === "A\n") {
      throw new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
    }
    if (!namesStored(input.expected?.description, stored)) throw PRIORITY_DESCRIPTION_CHANGED;
    stored = input.description ?? stored;
    return { ...saved(id), description: stored };
  });
  priorities.mockImplementation(async () => ({
    ...FIFTEEN,
    priorities: (FIFTEEN.priorities ?? []).map((row) =>
      row.id === "linkage-closure" ? { ...row, description: stored } : row
    ),
  }));
  await screen.findByRole("row", { name: "#2 Linkage closure eval" });
  await user.click(screen.getByRole("button", { name: "Open #2 Linkage closure eval" }));
  const { handle } = await editors.named("Description of #2");
  await onFakeClock(async () => {
    for (const end of ["A", "B", "C"]) {
      handle.view.focus();
      writeAtEnd(handle, end);
      act(() => handle.view.dom.blur());
    }
    stored = "Their description.\n";
    await stopTheLateWrite(client);
  });
  const writes = writesOf(client);
  const [stopped] = writes.rows();
  expect(stopped).toMatchObject({ detail: { text: "A\n" }, status: "refused" });
  const named = "Description of #2, changed by another person";
  await screen.findByRole("alert", { name: named });
  await user.type(screen.getByRole("searchbox", { name: "Search priorities" }), "OSS");
  await waitFor(() =>
    expect(screen.queryByRole("row", { name: "#2 Linkage closure eval" })).toBeNull()
  );
  const notice = screen.getByRole("alert", { name: named });
  const [newest, older] = within(notice).getAllByRole("button", { name: "Use this text" });
  expect(older).toBeDefined();
  if (newest === undefined) throw new Error("no Use this text above the table");
  await user.click(newest);
  await waitFor(() =>
    expect(patch.mock.calls.at(-1)?.slice(0, 2)).toEqual([
      "linkage-closure",
      { description: "ABC\n", expected: { description: ["Their description.\n", "A\n"] } },
    ])
  );
  await waitFor(() => expect(sessionStorage.getItem(`dispatch.write:${stopped?.key}`)).toBeNull());
  const sent = patch.mock.calls.length;
  act(() => writes.retry(stopped?.id ?? 0));
  await waitFor(() => expect(writes.rows()).toEqual([]));
  expect(patch).toHaveBeenCalledTimes(sent);
});

test("a description written on an open row once the page read another person's, before the editor took it in, names the description the editor started from, and is offered once", async () => {
  const user = userEvent.setup();
  const { beforeEffects, client, editors, patch, writtenElsewhere } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#2 Linkage closure eval" });
  await user.click(screen.getByRole("button", { name: "Open #2 Linkage closure eval" }));
  const { box, handle } = await editors.named("Description of #2");
  handle.view.focus();
  patch.mockRejectedValueOnce(PRIORITY_DESCRIPTION_CHANGED);
  await onFakeClock(async () => {
    writeAtEnd(handle, "Mine.");
    beforeEffects(() => jest.advanceTimersByTime(SAVE_AFTER_MS));
    writtenElsewhere("linkage-closure", { description: "Written elsewhere." });
    await act(async () => {
      await settle();
    });
  });
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual([
    "linkage-closure",
    { description: "Mine.\n", expected: { description: "" } },
  ]);
  await waitFor(() =>
    expect(writesOf(client).rows()).toMatchObject([
      { claimed: true, detail: { text: "Mine.\n" }, sent: true, status: "refused" },
    ])
  );
  const notices = await screen.findAllByRole("alert", {
    name: "Description of #2, changed by another person",
  });
  expect(notices).toHaveLength(1);
  expect(within(notices[0] as HTMLElement).getAllByText(/Mine\./)).toHaveLength(1);
  expect(box.textContent).toBe("Written elsewhere.");
  expect(patch).toHaveBeenCalledTimes(1);
});

function keepRefused(key: string, attribute: "description" | "title", text: string, expected = "") {
  const input =
    attribute === "title"
      ? { expected: { title: expected }, title: text }
      : { description: text, expected: { description: expected } };
  sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried: "PATCH",
      detail: { attribute, expected, id: "linkage-closure", text },
      key,
      kind: "priority-text",
      label: `${attribute === "title" ? "Rename" : "Description of"} the priority “Linkage closure eval”`,
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now(),
      request: priorityPatchRequest("linkage-closure", input),
      sent: true,
      state: {
        refusal: {
          code: "PRIORITY_CHANGED",
          kind: "api",
          message:
            attribute === "title"
              ? PRIORITY_TITLE_CHANGED.message
              : PRIORITY_DESCRIPTION_CHANGED.message,
          status: 409,
        },
        status: "refused",
      },
      target: "priority:linkage-closure",
      version: 1,
    })
  );
}

test("a refused description of a row the table does not draw stays on the shell's line, the row drawn again takes it, and a refused title stays there", async () => {
  const user = userEvent.setup();
  const { client, editors } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#2 Linkage closure eval" });
  const search = screen.getByRole("searchbox", { name: "Search priorities" });
  await user.type(search, "OSS");
  await waitFor(() =>
    expect(screen.queryByRole("row", { name: "#2 Linkage closure eval" })).toBeNull()
  );
  keepRefused("resumed-description", "description", "Mine.");
  keepRefused("resumed-rename", "title", "Linkage closure eval, mine", "Linkage closure eval");
  const writes = writesOf(client);
  act(() => writes.resume("alice"));
  const row = (key: string) => writes.rows().find((write) => write.key === key);
  expect(row("resumed-description")).toMatchObject({ claimed: false, status: "refused" });
  expect(row("resumed-rename")).toMatchObject({ claimed: false, status: "refused" });
  expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  await user.clear(search);
  await waitFor(() =>
    expect(row("resumed-description")).toMatchObject({ claimed: true, status: "refused" })
  );
  const kept = await screen.findByRole("alert", {
    name: "Description of #2, changed by another person",
  });
  await editors.named("Description of #2");
  expect(within(kept).getByText("Mine.")).toBeDefined();
  expect(row("resumed-rename")).toMatchObject({ claimed: false, status: "refused" });
  expect(screen.queryByRole("alert", { name: /^Title of/ })).toBeNull();
});

test("a description is written on the open row: the empty editor under the prompt that says none is", async () => {
  const user = userEvent.setup();
  const { editors, patch } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#3 OSS Verify" });
  await user.click(screen.getByRole("button", { name: "Open #3 OSS Verify" }));
  const { box, handle } = await editors.named("Description of #3");
  expect(screen.getByText("No description is written. Write one below.")).toBeDefined();
  expect(box.textContent).toBe("");
  handle.view.focus();
  writeAtEnd(handle, "What it is.", "it");
  await user.tab();
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual([
    "oss-verify",
    { description: "What **it** is.\n", expected: { description: "" } },
  ]);
  expect(box.textContent).toBe("What it is.");
});

test("dragging a row onto another writes the place it landed", async () => {
  const { patch } = page(FIFTEEN);
  const third = await screen.findByRole("row", { name: "#3 OSS Verify" });
  const first = screen.getByRole("row", { name: "#1 Legion works reliably first" });
  const handle = within(third).getByRole("button", {
    name: "Move #3 OSS Verify: drag it, or press the up and down arrows",
  });
  // Firefox starts no drag that carries nothing, and says it is a move.
  const setData = mock(() => {});
  const start = createEvent.dragStart(handle, { dataTransfer: { setData } }) as DragEvent;
  fireEvent(handle, start);
  expect(setData).toHaveBeenCalledWith("text/plain", "oss-verify");
  expect(start.dataTransfer?.effectAllowed).toBe("move");
  // user-event has no form for a drag over a row either; the row it is over takes a move.
  const over = createEvent.dragOver(first, { dataTransfer: {} }) as DragEvent;
  fireEvent(first, over);
  expect(over.dataTransfer?.dropEffect).toBe("move");
  expect(over.defaultPrevented).toBe(true);
  // browser open the id it carries.
  const drop = createEvent.drop(first, { dataTransfer: {} });
  fireEvent(first, drop);
  expect(drop.defaultPrevented).toBe(true);
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual([
    "oss-verify",
    { rank: { before: "legion-first" } },
  ]);
});

test("the keyboard moves a priority one place, as the drag does", async () => {
  const user = userEvent.setup();
  const { patch } = page(FIFTEEN);
  const first = await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  within(first)
    .getByRole("button", {
      name: "Move #1 Legion works reliably first: drag it, or press the up and down arrows",
    })
    .focus();
  await user.keyboard("{ArrowDown}");
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual([
    "legion-first",
    { rank: { after: "linkage-closure" } },
  ]);
});

test("j, k and Enter act on the priorities and x is no key of theirs, a row opened or not", async () => {
  const user = userEvent.setup();
  const { editors } = page(FIFTEEN, [issue("CORE-1", ["legion-first"])]);
  const first = await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  await user.click(screen.getByRole("button", { name: "Open #1 Legion works reliably first" }));
  await editors.named("Description of #1");
  const focused = () => document.activeElement?.getAttribute("aria-label");
  first.focus();
  await user.keyboard("j");
  expect(focused()).toBe("#2 Linkage closure eval");
  await user.keyboard("j");
  expect(focused()).toBe("#3 OSS Verify");
  await user.keyboard("k");
  expect(focused()).toBe("#2 Linkage closure eval");
  const second = screen.getByRole("row", { name: "#2 Linkage closure eval" });
  // user-event cannot say whether a key was taken; the event fireEvent dispatches can.
  expect(fireEvent.keyDown(second, { code: "KeyX", key: "x" })).toBe(true);
  expect(focused()).toBe("#2 Linkage closure eval");
  expect(screen.queryAllByRole("checkbox")).toEqual([]);
  expect(screen.getByTestId("address").textContent).toBe("POP /priorities");
  await user.keyboard("{Enter}");
  expect(screen.getByTestId("address").textContent).toBe("PUSH /priorities/linkage-closure");
});

test("the table's own view is in the address under its prefix", async () => {
  const user = userEvent.setup();
  page(FIFTEEN);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  await user.type(screen.getByRole("searchbox", { name: "Search priorities" }), "linkage");
  await waitFor(() =>
    expect(screen.queryByRole("row", { name: "#1 Legion works reliably first" })).toBeNull()
  );
  expect(screen.getByRole("row", { name: "#2 Linkage closure eval" })).toBeDefined();
});

test("the page carries no estimate, no forecast, no percentage and no written status", async () => {
  page(FIFTEEN);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  const text = document.body.textContent ?? "";
  expect(/\d+%/.test(text)).toBe(false);
  expect(/estimate|forecast|on track|at risk/i.test(text)).toBe(false);
});

test("the priorities table counts its rows as priorities, as the agreed page reads", async () => {
  page(FIFTEEN);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  expect(screen.getByText("3 of 3 priorities")).toBeDefined();
  expect(screen.queryByText("3 of 3 issues")).toBeNull();
});

test("a fault row tells no reader that an issue nobody claims is claimed", async () => {
  page(
    FIFTEEN,
    [
      issue("CORE-1", [], { assignee: "alice" }),
      issue("CORE-2", [], {
        assignee: "alice",
        claim: { actor: { kind: "user", id: "bob" }, at: "2026-11-10T00:00:00Z" },
      }),
    ],
    true,
    { at: "/priorities?tab=none" }
  );
  const faults = await screen.findByRole("table", {
    name: "Active under no priority table",
  });
  await within(faults).findByRole("row", { name: "CORE-1 Work CORE-1" });
  const headers = within(faults)
    .getAllByRole("columnheader")
    .map((header) => header.textContent ?? "");
  const claimedBy = headers.findIndex((header) => header.includes("Claimed by"));
  expect(claimedBy).not.toBe(-1);
  const cellUnder = (key: string) =>
    within(within(faults).getByRole("row", { name: `${key} Work ${key}` })).getAllByRole("cell")[
      claimedBy
    ]?.textContent ?? "";
  expect(cellUnder("CORE-1")).not.toContain("alice");
  expect(cellUnder("CORE-2")).toContain("bob");
});

test("a grouped table counts each group in the plural its rows are called by", async () => {
  const user = userEvent.setup();
  page(
    body({
      priorities: [
        priority("legion-first", { title: "Legion works reliably first" }),
        priority("oss-verify", { title: "OSS Verify" }),
      ],
      work_under_no_priority: { by_project: { CORE: 2 }, count: 2, issues: null },
    }),
    [issue("CORE-1"), issue("CORE-2")]
  );
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  const groupBy = async (region: string, column: string) => {
    await user.click(
      within(screen.getByRole("region", { name: region })).getByRole("button", { name: "View" })
    );
    await user.click(
      within(screen.getByRole("dialog", { name: "View" })).getByRole("radio", { name: column })
    );
  };
  await groupBy("Priorities", "Owner");
  expect(
    await screen.findByRole("button", { name: "Collapse INFRA controller, 2 priorities" })
  ).toBeDefined();
  await user.click(screen.getByRole("tab", { name: "Active under no priority 2" }));
  await screen.findByRole("row", { name: "CORE-1 Work CORE-1" });
  await groupBy("Active under no priority", "Status");
  expect(
    await screen.findByRole("button", { name: "Collapse In progress, 2 issues" })
  ).toBeDefined();
});

test("the priorities table registers no select key, so the shortcut help lists no x for it", async () => {
  page(FIFTEEN);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  expect(
    appKeymap
      .describe()
      .filter((entry) => entry.id.startsWith("priorities-"))
      .map((entry) => [entry.id, entry.keys])
  ).toEqual([
    ["priorities-next", ["j"]],
    ["priorities-previous", ["k"]],
    ["priorities-open", ["o"]],
    ["priorities-open-enter", ["Enter"]],
  ]);
});

function rowsOf(table: HTMLElement, attribute: string): HTMLElement[] {
  return [...table.querySelectorAll<HTMLElement>(`[${attribute}]`)];
}

test("j and k walk the table of the tab chosen from anywhere on the page", async () => {
  const user = userEvent.setup();
  page(
    body({
      ...FIFTEEN,
      work_under_no_priority: { by_project: { CORE: 2 }, count: 2, issues: null },
    }),
    [issue("CORE-1"), issue("CORE-2")]
  );
  const priorities = await screen.findByRole("table", { name: "Priorities table" });
  await within(priorities).findByRole("row", { name: "#1 Legion works reliably first" });
  const priorityRows = rowsOf(priorities, "data-priority-row");
  await user.keyboard("j");
  expect(priorityRows[0], "j from the page, on the Priorities tab").toHaveFocus();
  await user.keyboard("j");
  expect(priorityRows[1], "a second j").toHaveFocus();
  await user.keyboard("k");
  expect(priorityRows[0], "k").toHaveFocus();

  await user.click(screen.getByRole("tab", { name: "Active under no priority 2" }));
  const faults = await screen.findByRole("table", { name: "Active under no priority table" });
  await within(faults).findByRole("row", { name: "CORE-2 Work CORE-2" });
  const faultRows = rowsOf(faults, "data-issue-row");
  await user.keyboard("j");
  expect(faultRows[0], "j from the fault tab's own tab button").toHaveFocus();
  await user.keyboard("j");
  expect(faultRows[1], "a second j on the fault tab").toHaveFocus();
});

test("a column filter of the priorities table is a chip of its row, even while its column is hidden", async () => {
  const user = userEvent.setup();
  page(FIFTEEN, [], true, { box: DESKTOP_BOX });
  const section = await screen.findByRole("region", { name: "Priorities" });
  const table = await within(section).findByRole("table", { name: "Priorities table" });
  const listed = () => within(table).getAllByRole("row").length - 1;
  const before = listed();

  await user.click(within(table).getByRole("button", { name: "Filter Owner" }));
  await user.click(await screen.findByRole("option", { name: /^BET controller/ }));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(listed()).toBe(1));
  expect(within(table).getByRole("row", { name: /Linkage closure eval/ })).toBeDefined();
  const chip = () =>
    within(section).getByRole("button", { name: "Remove Owner: BET controller filter" });
  expect(chip()).toBeDefined();

  await user.click(within(section).getByRole("button", { name: "Columns" }));
  await user.click(screen.getByRole("checkbox", { name: "Owner" }));
  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(within(table).queryByRole("button", { name: "Filter Owner" })).toBeNull()
  );
  expect(listed()).toBe(1);
  await user.click(chip());
  await waitFor(() => expect(listed()).toBe(before));
  expect(screen.queryByRole("button", { name: /^Remove Owner: / })).toBeNull();
});

test("no header of the priorities table is longer than 16 characters, whichever columns show", async () => {
  const user = userEvent.setup();
  page(FIFTEEN, [], true, { box: DESKTOP_BOX });
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  await user.click(
    within(screen.getByRole("region", { name: "Priorities" })).getByRole("button", {
      name: "Columns",
    })
  );
  await user.click(screen.getByRole("checkbox", { name: "Closed, 7 days" }));
  await user.keyboard("{Escape}");
  const headers = screen
    .getAllByRole("columnheader")
    .map((header) => (header.textContent ?? "").replace(/Filter|[▲▼]/g, "").trim());
  expect(headers).toContain("Closed, 7 days");
  for (const header of headers)
    expect({ header, long: header.length > 16 }).toEqual({
      header,
      long: false,
    });
});
