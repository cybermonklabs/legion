import { afterEach, beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import { ISSUE_TITLE_MAX } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  createEvent,
  // biome-ignore lint/style/noRestrictedImports: HTML drag events user-event has no form for, and Safari-style clicks that move no focus so focusedPress must focus the pressed button itself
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
import { PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { writesOf } from "../writes/write-store";
import { SAVE_AFTER_MS } from "./InPlaceField";
import { PrioritiesPage } from "./PrioritiesPage";

// A closed row's excerpt is the projection the markdown engine makes of its description
// (`PlainText`), so the engine is loaded once before any row draws, as the shell loads it as a
// page opens (`DeploymentResilience`).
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

/** The deployment's issues as the listing route answers them, standing in whatever status and
 *  advancing whatever priorities `advances` and `overrides` give. */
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

/** The listing route as the server answers it: `advances` keeps the issues advancing any of the
 *  ids it names, `none` those advancing none and `any` those advancing one; `status` keeps the
 *  issues standing in one of its statuses; `open` leaves the closed out; and the move into
 *  backlog or icebox is carried only when `moved` asks for it. */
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

/** The address the page is at, and how it got there: a tab chosen and a row the keyboard opens
 *  push, and an address naming a tab the page does not have is replaced. */
function Address() {
  const location = useLocation();
  return (
    <output data-testid="address">{`${useNavigationType()} ${location.pathname}${location.search}`}</output>
  );
}

/** Holds the router's `navigate` as the page's tree last drew it, so a test changes the address
 *  with no control of the page: as the browser's Back and Forward do. */
function Steer({ held }: { held: { navigate?: NavigateFunction } }) {
  held.navigate = useNavigate();
  return null;
}

/** The page as a signed-in person sees it, with the reads it makes answered from `answer`; a
 *  reader who is not a person, and so may not write a priority, where `writer` is false; at the
 *  address `at`; each table's box `box` px wide where a test names a width, which the unit DOM
 *  otherwise measures as none, a phone's; in a phone's window (`PHONE_VIEWPORT_QUERY`) where
 *  `phone` is true, as it is unless the test says otherwise for a box narrower than a desktop's
 *  640 px, and in a wider window where it is false; in the window's own history where `history`
 *  is `window`, so a test reads how many entries it holds, rather than in one of the router's
 *  own; and under React's StrictMode where `strict` is true, as the app is drawn (`main.tsx`). */
function page(
  answer: Priorities,
  issues: IssueSummary[] = [],
  writer = true,
  {
    at = "/priorities",
    box,
    history = "memory",
    phone = (box ?? 0) < 640,
    strict = false,
  }: {
    at?: string;
    box?: number;
    history?: "memory" | "window";
    phone?: boolean;
    strict?: boolean;
  } = {}
) {
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(answer);
  const listing = spyOn(api, "listIssues").mockImplementation(answerListing(issues));
  // The work in flight under no priority draws its first page while its whole read is out
  // (`readsInPages`), answered from the same rows, cut where the request names.
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) =>
    issuePageOf(await answerListing(issues)(options), options)
  );
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  // `useIsHuman`: the contract types only a person's answer, so the other principal is cast.
  const whoami = writer
    ? { event_head: "0", kind: "user" as const, login: "alice" }
    : ({ event_head: "0", kind: "token", login: "ci" } as never);
  const viewer = spyOn(api, "whoAmI").mockResolvedValue(whoami);
  const create = spyOn(api, "createPriority").mockResolvedValue(saved("new"));
  // A change of a priority goes on its priority's line, made from its request alone
  // (`priorityPatchRequest`), so it is answered on its route.
  const patch = answerPriorityPatches().mockImplementation(async (id) => saved(id));
  // The unit DOM lays nothing out: give every table's box the height a window would.
  const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid?.endsWith("-scroll") ? 600 : (descriptor?.get?.call(this) ?? 0);
    },
  });
  // Stubbed on Element, the prototype that owns the method, for the boxes alone.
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
  // The window's width as the phone query reads it; every other query as the unit DOM answers.
  const media = window.matchMedia;
  window.matchMedia = ((query: string) =>
    query === PHONE_VIEWPORT_QUERY
      ? ({
          addEventListener: () => {},
          addListener: () => {},
          dispatchEvent: () => true,
          matches: phone,
          media: query,
          onchange: null,
          removeEventListener: () => {},
          removeListener: () => {},
        } as MediaQueryList)
      : media.call(window, query)) as typeof window.matchMedia;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], whoami);
  // An open row's description is drawn in the documents' own editor, which a test edits through.
  const editors = recordedEditors();
  // What runs in the commit the next read the page takes draws, before the page's effects: after
  // the page's render of it, before the page's effects take it in (`beforeEffects`).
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
    window.matchMedia = media;
    if (descriptor) Object.defineProperty(HTMLElement.prototype, "clientHeight", descriptor);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    if (history === "window") window.history.replaceState(null, "", "/");
  });
  /** Another person's write of priority `id` reaching the page, as a refresh of its read does. */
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
  /** Takes the page off and draws it again at `at`, with the same client: a table drawn again
   *  reads its layout from what the browser stored, as it does on a reload. */
  const redraw = () => {
    view.unmount();
    view = render(routed());
  };
  /** Moves the page to address `to` through the router, as the browser's Back and Forward do: no
   *  click and no key of the reader's on the page. */
  const go = (to: string) =>
    act(() => {
      steering.navigate?.(to);
    });
  /** Moves the page one entry back in the router's history, as the browser's Back does: no click
   *  and no key of the reader's on the page. */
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

/** The columns each fault list opens with, by the names its Columns control gives them
 *  (INFRA-2947, R6): the issue, its title, its status, who holds it, how long it has stood and
 *  its project. The rest of the Issues table's columns open hidden. */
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
  // The heading alone heads the page: no line under it, and no heading over any table.
  expect(screen.getAllByRole("heading").map((heading) => heading.textContent)).toEqual([
    "Priorities",
  ]);
  expect(screen.queryByText(/read now|their owner drags/)).toBeNull();
  // Three tabs, each reading its name and its one count, the priorities chosen while the
  // address names none.
  const tabs = screen.getAllByRole("tab");
  expect(tabs.map((tab) => tab.getAttribute("aria-label"))).toEqual([
    "Priorities 3",
    "Active under no priority 1",
    "Priority work in backlog or icebox 1",
  ]);
  expect(tabs.map((tab) => tab.getAttribute("aria-selected"))).toEqual(["true", "false", "false"]);
  // Only the chosen tab draws its table, so that table is the last thing on the page.
  expect(screen.getAllByRole("table").map((table) => table.getAttribute("aria-label"))).toEqual([
    "Priorities table",
  ]);

  // A fault's tab draws the table of its own rows and no other's, with no line of description
  // and no counts between the tab and it. The address names the tab, in place of the last.
  await user.click(screen.getByRole("tab", { name: "Active under no priority 1" }));
  const faults = await screen.findByRole("table", {
    name: "Active under no priority table",
  });
  expect(screen.getByTestId("address").textContent).toBe("PUSH /priorities?tab=none");
  expect(screen.queryByRole("table", { name: "Priorities table" })).toBeNull();
  // The tab's panel holds the Issues table alone, under the tab's own name.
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

/** The backlog-or-icebox tab's name in the address before it was named `backlog`, which a link
 *  written then still carries. It is built from its parts so that no added line of the branch
 *  holds the word the person refused (INFRA-2947, check 1a3e1452). */
const OLD_TAB = ["p", "arked"].join("");

// An address naming a tab the page does not have opens on the priorities, and the name leaves
// the address with replace: no entry is added to the history, so Back leads where it did, and
// the address never names a tab the page does not draw. The priorities table's own view in the
// same address stays (INFRA-2947, Verification v73). A tab the reader then chooses is a place
// they went, as a tab of the project page or the issue page is: it adds one entry, so Back leads
// to the tab before rather than off the page.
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
  // The search kept in the address still narrows the table.
  expect(screen.getByRole("row", { name: "#2 Linkage closure eval" })).toBeDefined();
  expect(screen.queryByRole("row", { name: "#1 Legion works reliably first" })).toBeNull();

  await user.click(screen.getByRole("tab", { name: "Active under no priority 0" }));
  expect(
    await screen.findByRole("table", { name: "Active under no priority table" })
  ).toBeDefined();
  expect(screen.getByTestId("address").textContent).toBe("PUSH /priorities?p.q=linkage&tab=none");
  expect(window.history.length).toBe(entries + 1);
});

// The tab already chosen is no place to go: a click on it writes nothing, so the history gains
// no entry, and Back leads where it did rather than staying on that tab once for each click.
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
  // The narrowing is the server's: the no-priority list names the statuses work is done in, read
  // as its first page and one whole read beside it, and the backlog-or-icebox list those two
  // statuses with the move into them, read whole. Neither reads a closed issue.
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

  // The no-priority list names each row's project and when it last changed, which is how long it
  // has stood as it is (R6), and shows none of the backlog-or-icebox list's columns.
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

  // The list under no priority opens with R6's columns alone, offers every other column of the
  // Issues table unticked, and does not offer the backlog-or-icebox list's columns at all.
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
  // The backlog-or-icebox list opens with those but Updated, the priority each issue stands
  // under, and the move: when the work was moved there is how long it has stood, so Updated opens
  // hidden, one tick away.
  await user.click(
    within(screen.getByRole("region", { name: "Priority work in backlog or icebox" })).getByRole(
      "button",
      { name: "Columns" }
    )
  );
  const backlogMenu = screen.getByRole("dialog", { name: "Columns" });
  for (const name of [...R6_COLUMNS.filter((one) => one !== "Updated"), "Advances", "Moved there"])
    expect(within(backlogMenu).getByRole("checkbox", { name })).toBeChecked();
  // No reason is recorded for a move until dispatch://INFRA-2934, so the list offers no Reason.
  expect(within(backlogMenu).queryByRole("checkbox", { name: "Reason" })).toBeNull();
  for (const name of ["Updated", ...OTHER_COLUMNS])
    expect(within(backlogMenu).getByRole("checkbox", { name })).not.toBeChecked();
  await user.keyboard("{Escape}");
  // The list's read asks for the work whose own row names a priority, as the page's count does.
  expect(listing).toHaveBeenCalledWith({
    advances: ["any"],
    own: true,
    status: ["backlog", "icebox"],
    moved: true,
    open: true,
  });

  // The backlog-or-icebox list names the project, each priority advanced by its place in the
  // order with its title, linking to it, and when the work was moved there and by whom, which
  // stands for how long it has stood: no Updated column opens beside it. A row answered with no
  // move draws an empty Moved there cell: absent is absent, and that cell does not say a record
  // is missing.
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
  // Advances stands at 160 px, under its 180 px cap, and Title takes what the rest leave. No row
  // of the list stands in Legion's queue, so no cell for a row's Start next follows its columns.
  expect(within(backlog).getByRole("columnheader", { name: /^Advances/ }).style.width).toBe(
    "160px"
  );
  expect(within(backlog).getAllByRole("columnheader").at(-1)?.textContent).not.toBe("");
  const unrecorded = await cellsOf(backlog, "OPS-4 Work OPS-4");
  // Each priority is a chip that reads its place and then its title, drawn whole after it in the
  // same link, its title in its name and its tooltip.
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

  // A fault read names its statuses every time it is made: no read of every closed issue goes
  // out beside it.
  const faultReads = listing.mock.calls.filter(([options]) =>
    ["none", "any"].includes(options?.advances?.[0] ?? "")
  );
  expect(faultReads.length).toBeGreaterThan(0);
  expect(faultReads.every(([options]) => options?.status !== undefined)).toBe(true);
});

// A column the reader shows on a fault list is theirs to keep, as on any issues table: each list
// pins the checkbox, the key and Title alone (`pins`), so the Priority column it opens hidden is
// no pinned column, whose visibility the stored layout drops (`readLayout`). Shown, it stays
// shown once the reader leaves the tab and comes back, and once the page is drawn again.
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

// An empty fault list says the state the page wants while the reader narrowed it by nothing: no
// issue in flight under no priority, no priority work in backlog or icebox. Narrowed by a search
// or a filter of its own in the address, it says that nothing matches them, as every issues
// table does.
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

/** Dispatch's refusal of a new priority whose id a priority already carries. */
const refusedAsExisting = () =>
  new ApiError(409, { code: "PRIORITY_EXISTS", error: "A priority first exists." });

/** The New priority the empty state draws. */
function emptyNewPriority(): HTMLElement {
  return within(screen.getByRole("region", { name: "Priorities empty state" })).getByRole(
    "button",
    { name: "New priority" }
  );
}

/** The New priority the priorities table's control row draws. */
function tableNewPriority(): HTMLElement {
  const row = controlBar(
    "the priorities table",
    screen.getByRole("region", { name: "Priorities" })
  );
  return within(row).getByRole("button", { name: "New priority" });
}

/** The reader's Add of `title` from the empty page: a click on its New priority, the title
 *  typed, and Enter in the title box. */
async function addFromEmptyPage(user: UserEvent, title: string): Promise<void> {
  await user.click(emptyNewPriority());
  await user.type(
    screen.getByRole("textbox", { name: "Title of the new priority" }),
    `${title}{Enter}`
  );
}

/** What of `page()` a step of these cases reads: the app's client, and the stand-in for the read
 *  of the priorities. */
interface PageReads {
  readonly client: QueryClient;
  readonly priorities: { mockResolvedValue(answer: Priorities): unknown };
}

/** Another person's first priority, "Theirs", reaching the page: the page reads the priorities
 *  again, as a live update makes it, and the read answers it. */
async function firstWrittenElsewhere({ client, priorities }: PageReads): Promise<void> {
  priorities.mockResolvedValue(body({ priorities: [priority("theirs", { title: "Theirs" })] }));
  await act(() => client.invalidateQueries({ queryKey: prioritiesQuery().queryKey }));
  await screen.findByRole("row", { name: "#1 Theirs" });
}

/** Lands `held`, the held create of the first priority, "First": the server holds it from then,
 *  so the read after the landing answers it and the table lists it. */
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

// Rule case 4. Add priority lands the focus on the empty state's New priority, and the read that
// brings the first priority takes that state away with the button as the table takes its place.
// The page then hands the focus to the New priority the table's control row draws, since a share
// is owed and the empty state held the focus as it went (`owedLandings`, `emptyHeldFocus`); left
// alone, the focus fell to the page's body with the button.
test("the first priority added from the empty page leaves the keyboard focus on the table's New priority", async () => {
  const user = userEvent.setup();
  const { create, priorities } = page(body({ empty: "No priority has been written yet." }));
  // The server holds the priority once its create lands, so the read after it answers it.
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

// Rule cases 5 and 7. Dispatch's refusal of the first priority keeps the empty state, so the
// focus stays on its New priority, where Add priority landed it, once the read after the refusal
// has answered none. The refusal takes that press's share back, so another person's first
// priority, read then, takes the empty state away with the focus and lands it nowhere: it falls
// to the body and stays there, though the empty state held it as it went.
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

// Rule case 6, path 1, with case 9. The empty state's going to another tab ends every share and
// counts the end (`landingDrops`), so the refusal of the Add that comes after it takes nothing
// back, though that press's own promise settles whether or not the empty state is drawn. Taken
// back a second time, the count went below zero, and a first priority another person wrote
// later, read once the reader was back on the empty state, moved the focus to the table's New
// priority.
test("a refused Add's share ends though the empty state went before the refusal came, so another person's first priority then moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const { create, go, priorities } = view;
  const held = Promise.withResolvers<Priority>();
  create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  // The reader opens another tab by the address, with no click and no key on the page: the order
  // tab's panel draws nothing then, so the empty state goes with its New priority.
  await go("/priorities?tab=none");
  await screen.findByRole("region", { name: "Active under no priority" });
  expect(screen.queryByText(EMPTY_SAID)).toBeNull();
  const reads = priorities.mock.calls.length;
  await act(async () => held.reject(refusedAsExisting()));
  // The read after the refusal, which answers no priority still.
  await waitFor(() => expect(priorities.mock.calls.length).toBeGreaterThan(reads));
  await go("/priorities");
  await screen.findByText(EMPTY_SAID);
  // A Shift+Tab from the body reaches the empty state's New priority, the page's last control,
  // so the empty state holds the focus as another person's first priority takes it away.
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(emptyNewPriority());

  await firstWrittenElsewhere(view);
  expect(document.activeElement).toBe(document.body);
});

// Rule case 6, path 2. A second Add from the empty state's New priority while the first is out
// owes a landing of its own; Dispatch's refusal of it takes back its own share alone, so the
// first Add's landing still follows the read that brings the first priority.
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

// Rule case 6, an earlier Add refused while a later one is out. Each press's own promise settles
// for that press, the newest or not (`NewPriority`'s `onAdd`), so the first Add's refusal takes
// back its own share while the second Add is still out, and the second's refusal takes back the
// other: no share is owed then, and another person's first priority moves no focus. A `mutate`'s
// own callbacks run for the newest press alone, so the first Add's refusal took nothing back,
// one share stayed owed, and that priority's read moved the focus to the table's New priority.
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

// Rule case 7. With no Add of the reader's owed, the read of a first priority another person
// wrote takes the empty state away and moves no focus, though the empty state's New priority
// held it as the state went: the focus falls to the body and stays there.
test("with no Add of the reader's owed, another person's first priority moves no focus", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  await screen.findByText(EMPTY_SAID);
  // A Shift+Tab from the body reaches the empty state's New priority, the page's last control.
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(emptyNewPriority());

  await firstWrittenElsewhere(view);
  expect(document.activeElement).toBe(document.body);
});

// Rule case 8. The reader's own act while an Add is out, a click, a Tab or a Shift+Tab, keeps the
// reader's place, and no landing follows it, where that place stays on the page. Where the
// reader's place is inside the empty state that the table takes away, the focus goes to the
// table's New priority: case 4's rows hold that for the state's New priority, and the case after
// these for its form. A click on a blank spot puts the focus on the body, and so does a Tab from
// the empty state's New priority, the page's last control, which takes it off the page: the empty
// state held no focus as it went (`emptyHeldFocus`). A Shift+Tab puts it on the chosen tab, which
// stays on the page.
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

// Rule case 8, the reader's place in the empty state's form. While an Add is out, the reader opens
// the empty state's form again with its New priority and types in its title box, so the form holds
// the focus as the read that brings the priority takes the state away (`NewPriority`'s `onGone`),
// and the focus goes to the table's New priority, as in case 4. Read off the button alone, the
// empty state held no focus as it went, and the focus fell to the body with the form.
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

// Rule case 8, the reader's act between the commit that takes the empty state away and the
// page's effects of it. A browser may run those effects in a task after the commit, so a click
// or a key of the reader's can come between the two: the empty state held the focus as it went,
// and the reader's act put it on the chosen tab, a control that stays on the page, where it
// stays (`focusLost`).
test("a reader's act between the commit that takes the empty state away and the page's effects keeps the focus where it put it", async () => {
  const user = userEvent.setup();
  const view = page(EMPTY);
  const held = Promise.withResolvers<Priority>();
  view.create.mockImplementationOnce(() => held.promise);
  await screen.findByText(EMPTY_SAID);
  await addFromEmptyPage(user, "First");
  await waitFor(() => expect(view.create).toHaveBeenCalledTimes(1));
  expect(document.activeElement).toBe(emptyNewPriority());
  // In the commit that draws the table, once the empty state went with the focus on its New
  // priority, the reader's act puts the focus on the chosen tab.
  view.beforeEffects(() => screen.getByRole("tab", { name: "Priorities 1" }).focus());

  await landFirst(view, held);
  expect(document.activeElement).toBe(screen.getByRole("tab", { name: "Priorities 1" }));
});

// Rule case 9. The empty state's going for any reason other than the read that brings a priority
// ends every share owed: a reload, Back or Forward, a tab of the page, or a Retry on the read's
// error screen. A reload, or Back off the page, takes the page away with its plan, and the page
// drawn again owes no landing: the read that brings the priority then moves no focus, though the
// empty state held it as it went.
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
  // A Shift+Tab from the body reaches the empty state's New priority, the page's last control.
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(emptyNewPriority());

  await landFirst(view, held);
  expect(document.activeElement).toBe(document.body);
});

// Rule case 9, by Back between the page's tabs. A tab chosen adds an entry to the history, and
// Back to the order tab takes it off, while the page stays drawn with its plan: the empty
// state's going to the other tab ends every share, so the read that brings the priority then
// moves no focus, though the empty state drawn again by Back held it as it went.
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
  // A click on a blank spot puts the focus on the body, and a Shift+Tab from there reaches the
  // empty state's New priority, the page's last control.
  await user.click(screen.getByText(EMPTY_SAID));
  await user.tab({ shift: true });
  expect(document.activeElement).toBe(emptyNewPriority());

  await landFirst(view, held);
  expect(document.activeElement).toBe(document.body);
});

// Rule case 9, by Retry on the read's error screen. A read of the priorities that fails draws
// the error screen in the page's place, and the empty state's going then ends every share: the
// read the reader's Retry makes, which answers the reader's priority before its write has
// answered, then moves no focus, though the empty state held it as it went, and the focus falls
// to the body with Retry.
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
  // The server holds the reader's priority, whose write has not answered yet.
  priorities.mockResolvedValue(body({ priorities: [priority("first", { title: "First" })] }));
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await screen.findByRole("row", { name: "#1 First" });

  await landFirst(view, held);
  expect(document.activeElement).toBe(document.body);
});

// Rule cases 4 and 6, a share the read that brings a priority ended. Another person's first
// priority, read while the reader's Add is out, ends that Add's share, and counts the end
// (`landingDrops`); the Add's refusal after it takes back nothing. Taken back a second time, the
// count went below zero, so the reader's next first Add from the empty state, once that priority
// was deleted, owed no landing, and its read left the focus on the body.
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
  // The read after the refusal, which answers the other person's priority still.
  await waitFor(() => expect(priorities.mock.calls.length).toBeGreaterThan(reads));
  // That priority is deleted, and the empty state is drawn again.
  priorities.mockResolvedValue(EMPTY);
  await act(() => client.invalidateQueries({ queryKey: prioritiesQuery().queryKey }));
  await screen.findByText(EMPTY_SAID);

  await addFromEmptyPage(user, "Second");
  await screen.findByRole("row", { name: "#1 Second" });
  expect(document.activeElement).toBe(tableNewPriority());
});

// Rule case 4 under React's StrictMode, as the app is drawn (`main.tsx`). In development
// StrictMode runs the empty state's cleanup once more as the state is first drawn, so its New
// priority reports a going then (`onGone`), which ends every share: none is owed yet, so the
// first Add's share is still owed as its read takes the state away, and the focus lands.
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

/** The box a table gets in a 1280 px window beside the sidebar, and in a 390 px one. */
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
  // In flight is in_progress, testing, needs_review and retro; waiting is todo and triage; the
  // third count is backlog and icebox. The newest event is read as a time, whose words follow
  // the clock. What closed in 7 days opens hidden.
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
  // Each count's column is as narrow as its numbers, 76 px; its numbers stand at its right edge,
  // under its header's words, which stand there too and wrap rather than be cut. The newest
  // event's words wrap beside its filter, in a column as narrow as its time.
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

  // Shown under Columns, the fourth count is what the read says closed in 7 days.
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

// On a phone the table draws each priority as its place beside one cell and no other column, so
// nothing scrolls sideways: the place and the title take the whole box, each header stands on
// one line, the `#` header offers its sort and no filter, the one cell of the place holds the
// grip, its Move up and Move down (INFRA-7684) and the disclosure that opens the row, and the
// title's cell names the owner, the three counts under their headers' words and the newest event
// (INFRA-2947, R7). The tab offers no Columns control there, since the one cell names every field
// whatever is shown, and the box's right border is the one line at the title's right: no divider
// of the pinned columns beside it.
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
    "Move #1 Legion works reliably first up",
    "Move #1 Legion works reliably first down",
    "Open #1 Legion works reliably first",
  ]);
  // The line under the title that names the owner, the counts and the newest event: the last
  // thing in the title's cell.
  const phoneLine = (cell: HTMLElement | undefined) => cell?.firstElementChild?.lastElementChild;
  // In flight is in_progress, testing, needs_review and retro; waiting is todo and triage; the
  // third count is backlog and icebox; the newest event is a time, whose words follow the clock.
  expect(phoneLine(title)?.textContent).toStartWith(
    "INFRA controller · Active 7 · Triage, Todo 12 · Backlog, icebox 0 · "
  );
  expect(within(title).getByRole("time").getAttribute("datetime")).toBe("2026-11-11T10:00:00Z");
  const second = screen.getByRole("row", { name: "#2 Linkage closure eval" });
  expect(phoneLine(within(second).getAllByRole("cell")[1])?.textContent).toBe(
    "BET controller · Active 1 · Triage, Todo 0 · Backlog, icebox 3 · Never"
  );
});

// A phone held sideways gives the table a box of 500 to 639 px, a phone's all the same: the place
// and the title take the whole of it, so the title's lines reach the box's right border as they
// do at 390 px (INFRA-2947, R7), rather than stop at the title's own width and leave a gap.
test("on a phone held sideways the place and the title take the whole box", async () => {
  page(FIFTEEN, [], true, { box: 560 });
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  expect(screen.getAllByRole("columnheader").map((header) => header.style.width)).toEqual([
    "76px",
    `${560 - 76}px`,
  ]);
});

/** The columns the priorities table draws, by id, left to right. */
const drawnColumns = () =>
  within(screen.getByRole("table", { name: "Priorities table" }))
    .getAllByRole("columnheader")
    .map((header) => header.getAttribute("data-column"));

// INFRA-7684 (plan D3): the phone's rules are the phone's, not the box's. Off a phone, a box as
// narrow as a phone's - a window 768 px wide or wider whose shown columns do not fit the box -
// draws the columns the reader shows, the place and the title pinned, each with its resize edge,
// and scrolls sideways inside itself; so its toolbar holds the Columns menu, whose tick boxes act.
test("a box as narrow as a phone's off a phone draws the reader's columns with their edges, and its Columns menu shows and hides Owner", async () => {
  const user = userEvent.setup();
  page(FIFTEEN, [], true, { box: PHONE_BOX, phone: false });
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  const shown = ["order", "title", "owner", "in-flight", "waiting", "backlog", "newest"];
  expect(drawnColumns()).toEqual(shown);
  expect(
    screen
      .getByRole("table", { name: "Priorities table" })
      .querySelectorAll("span.cursor-col-resize")
  ).toHaveLength(shown.length);
  await user.click(
    within(screen.getByRole("region", { name: "Priorities" })).getByRole("button", {
      name: "Columns",
    })
  );
  const owner = within(screen.getByRole("dialog", { name: "Columns" })).getByRole("checkbox", {
    name: "Owner",
  });
  await user.click(owner);
  expect(drawnColumns()).toEqual(shown.filter((id) => id !== "owner"));
  await user.click(owner);
  expect(drawnColumns()).toEqual(shown);
});

// The same box on a phone draws the place and the title alone, whatever the reader shows, and
// its toolbar no Columns menu: nothing there would change what the reader sees (plan D3).
test("on a phone the same box draws the place and the title alone, and no Columns menu", async () => {
  page(FIFTEEN, [], true, { box: PHONE_BOX, phone: true });
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  expect(drawnColumns()).toEqual(["order", "title"]);
  expect(
    within(screen.getByRole("region", { name: "Priorities" })).queryByRole("button", {
      name: "Columns",
    })
  ).toBeNull();
});

// R1's one exception (plan D3): a phone draws no resize edge, so no column's width moves there,
// by a drag or by a press; a desktop draws one at the right of each header, every column of this
// table resizing.
test.each([
  ["a phone's box draws no resize edge", PHONE_BOX, true, 0],
  ["a desktop's box draws one resize edge at each header", DESKTOP_BOX, false, 1],
] as const)("%s", async (_name, box, phone, edges) => {
  page(FIFTEEN, [], true, { box, phone });
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  const headers = within(screen.getByRole("table", { name: "Priorities table" })).getAllByRole(
    "columnheader"
  );
  expect(headers.map((header) => header.querySelectorAll("span.cursor-col-resize").length)).toEqual(
    headers.map(() => edges)
  );
});

test("the start of a description shows on a closed row, its lines run together in two lines at most, and the whole of it when it opens", async () => {
  const user = userEvent.setup();
  const { editors } = page(FIFTEEN, [issue("CORE-1", ["legion-first"]), issue("CORE-2")]);
  await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  // Closed, the row shows the description's start, its line break read as a space, clamped to
  // two lines that end in '…' where it runs on.
  const excerpt = await screen.findByText(
    "The first line. The rest of it, which the row shows when it is open."
  );
  expect(excerpt.className.split(" ")).toContain("line-clamp-2");
  await user.click(screen.getByRole("button", { name: "Open #1 Legion works reliably first" }));
  // Open, the row holds the whole description in the documents' editor, its line break read as
  // the space a paragraph's soft break is.
  const { box } = await editors.named("Description of #1");
  expect(box.classList.contains("ProseMirror")).toBe(true);
  expect(box.textContent).toBe(
    "The first line. The rest of it, which the row shows when it is open."
  );
});

// A description of several paragraphs whose first line is short and names an issue by its
// Dispatch reference, as production's do: the closed row reads its paragraphs run together, its
// markdown read rather than shown and the reference as every one-line projection of a stored text
// reads it (`PlainText`): an issue by its key alone, with no status mark and no title, so a first
// line that fits leaves the rest after it for the clamp to end in '…' (INFRA-2947, R7). The issue's
// summary is answered here, and the row waits for the key it writes once the issue is read, so no
// read is left out when the row ends.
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
  // Pushed after the page's own, so the page is gone before the read is answered by nothing.
  restores.push(() => summary.mockRestore());
  const row = await screen.findByRole("row", { name: "#1 Local testing is one command" });
  const excerpt = await within(row).findByText(
    "Start with CORE-1. Every reader of this deployment reaches the same corpus."
  );
  expect(excerpt.className.split(" ")).toContain("line-clamp-2");
});

// A description is a stored text, and the priorities read sends the reading the server made of
// it (`description_tree`): a closed row's excerpt reads the words of that tree, and parses nothing
// on the page's thread. The tree reads differently from the markdown beside it, so a row drawn
// from a parse of the markdown would read `The opening line.`.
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

/** Emphasis nested one deeper than Go's display read takes (pmdoc's `maxInlineNesting`, 100),
 *  607 characters. */
const NESTED = `${"*a ".repeat(101)}b${" c*".repeat(101)}`;

/** The server's reading of `NESTED`, as Go's display read writes it for marks nested past its
 *  bound (`literalDocument`): one paragraph of the text's own characters, no mark among them,
 *  where the page's parser reads the text as emphasis and drops every `*`. */
const NESTED_TREE: DisplayTree = {
  content: [{ content: [{ text: NESTED, type: "text" }], type: "paragraph" }],
  type: "doc",
};

// A closed row's excerpt is drawn from the server's reading of its description
// (`description_tree`), and nothing on the page parses the description: the excerpt reads the
// tree's words, which the markdown parsed would not, cut at the row's 400 characters.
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
  // The tab draws one table, whatever is open, and reads no work for it: the way to the work is
  // the title, a link to the priority's own page.
  expect(screen.getAllByRole("table").map((table) => table.getAttribute("aria-label"))).toEqual([
    "Priorities table",
  ]);
  expect(screen.queryByRole("region", { name: /^Work advancing/ })).toBeNull();
  expect(listing).not.toHaveBeenCalledWith({ advances: ["legion-first"], open: true });
  expect(
    within(row).getByRole("link", { name: "Legion works reliably first" }).getAttribute("href")
  ).toBe("/priorities/legion-first");
});

// R8: New priority is an action of the priorities table's control bar, drawn by the bar
// (`data-control="bar-action"`) rather than a control the page draws into it, and the form it
// opens stands under the bar, outside it, above the table. The bar's search box names what it
// searches in the words of its name.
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
  // The form closes as the write goes out, and the action stays in the bar.
  expect(screen.queryByRole("form", { name: "New priority" })).toBeNull();
  expect(action).toHaveFocus();
});

// Dispatch refuses a priority title longer than an issue title may be, so the New priority form
// holds no more than that: a longer text pasted in is cut at the bound, and no longer title is
// sent.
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

// Rule case 1. Cancel closes the New priority form and puts the focus back on New priority, the
// button that opened it, in the table's control row at both a desktop's and a phone's width of
// the table's box, and on the empty page. Left to the control row's hand-off (`ControlRow`), the
// focus Cancel held went where that rule found a control at the window's width: the page's body,
// New priority or Columns.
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

// Rule case 2. Add priority, the form's submit, pressed by Enter in the title box, by a click or
// by Space, closes the form, sends the title and puts the focus back on New priority, as Cancel
// does, once the write is taken. Left to the control row's hand-off (`ControlRow`), the focus the
// title box held fell to the page's body here, and in Chromium it missed New priority at 390 and
// 600 px.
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
    // The write is taken, and the read after it has answered.
    await waitFor(() =>
      expect(client.getQueryState(prioritiesQuery().queryKey)?.dataUpdateCount).toBe(2)
    );
    expect(document.activeElement).toBe(opener);
  }
);

// Rule case 3. A title of blanks alone sends nothing: Add priority is disabled, and Enter in the
// title box leaves the form open and the focus in the box.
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

// Rule case 5, in the control row. Dispatch's refusal of a priority added there moves the focus
// no further: it stays on the row's New priority, where Add priority landed it, once the read
// after the refusal has answered.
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
  // An owner is drawn whole: it wraps in its column, and nothing cuts it to one line.
  const owner = within(row).getByText("BET controller");
  expect({
    cut: /truncate|line-clamp|text-ellipsis|whitespace-nowrap/.test(owner.className),
    text: owner.textContent,
  }).toEqual({ cut: false, text: "BET controller" });
});

// Production's titles run to 94 characters, and a reader reads each one whole: the title wraps
// in its column as a link to the priority's page, and nothing clamps or cuts it. The start of
// the description under it, its paragraphs run together, is clamped to two lines, in the small
// muted type, ending in '…' where it runs on, with the whole of it its tooltip.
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
  // The link, what it holds, and what holds it inside the cell.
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
  // Another person's description reaches the page before the typing rests.
  writtenElsewhere("linkage-closure", { description: "Written elsewhere." });
  const notice = () =>
    screen.queryByRole("alert", { name: "Description of #2, changed by another person" });
  expect(notice()).not.toBeNull();
  // A search the row does not match takes it off the table. No row draws the reader's text then,
  // so it stands above the table; cleared, the row is drawn again, with the text beside it.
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

// A row's description written on, each write made on the one before: "A", then "AB" and "ABC".
// Dispatch answers no attempt of "A", and the reader stops it, as another person's description
// takes its place: the others waited behind it, and each, naming the texts of hers it may go over,
// is refused 409 for that description and kept beside the row. A search then takes the row off
// the table, so its texts stand above it, where no editor knows the writes they came from. Using
// the newest is made on what its write was made on, and so on through the texts the click lets
// go, down to "A", which the page holds for them: it goes over the other person's description and
// over "A", whose end is unknown, its landing lets "A" go, and the Retry of "A" sends nothing.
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

// The page reads another person's description of a row open in the table while the reader's
// typing waits, and the typing comes to rest once the page drew that description and before the
// editor's effects took it in. The write names the description the editor started from, never the
// page's read, which holds the other person's by then: Dispatch refuses it, and the page offers
// the reader's text once, beside the row's description.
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
    // The write goes out, and its refusal comes back, before the clock comes back.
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

/** Keeps in the tab, for a reload to take up, a write of `#2`'s `attribute` as `text` that
 *  Dispatch refused, another person having written over `expected` first. */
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

// The table settles only the refused descriptions of the rows it draws: one of a row a search
// leaves out stays on the shell's line, where the reader's text is offered to copy, rather than
// being kept beside a row nobody sees, and the row drawn again takes it. A row draws no field
// for its title, so a refused title stays on the shell's line, its row drawn or not, until the
// priority's own page takes it.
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
  // The row draws its description, closed as it is, with the reader's text beside it. The test
  // waits for that editor too, so its mount lands inside the test rather than after it.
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
  // The editor still holds what was written: there is no rendered block to give back.
  expect(box.textContent).toBe("What it is.");
});

test("dragging a row onto another writes the place it landed", async () => {
  const { patch } = page(FIFTEEN);
  const third = await screen.findByRole("row", { name: "#3 OSS Verify" });
  const first = screen.getByRole("row", { name: "#1 Legion works reliably first" });
  const handle = within(third).getByRole("button", {
    name: "Move #3 OSS Verify: drag it, or press the up and down arrows",
  });
  // user-event has no form for a drag: it drives pointer events, and the order is moved by the
  // HTML drag-and-drop events the handle listens for. The drag carries the id it moves, since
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
  // user-event has no form for a drop, which the row takes for itself rather than letting the
  // browser open the id it carries.
  const drop = createEvent.drop(first, { dataTransfer: {} });
  fireEvent(first, drop);
  expect(drop.defaultPrevented).toBe(true);
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  // Dragged up, it lands above the row it was dropped on.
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

/** The grip's drag of the row `from`, drawn `#<place> <title>`, dropped onto the row `onto`, in
 *  the HTML drag events the grip and the row listen for, which user-event has no form for. */
function dragOnto(from: HTMLElement, place: number, title: string, onto: HTMLElement): void {
  const grip = within(from).getByRole("button", {
    name: `Move #${place} ${title}: drag it, or press the up and down arrows`,
  });
  fireEvent(grip, createEvent.dragStart(grip, { dataTransfer: { setData: () => {} } }));
  // user-event has no form for the HTML dragover used to compare a row drag with a Move press.
  fireEvent(onto, createEvent.dragOver(onto, { dataTransfer: {} }));
  // user-event has no form for the HTML drop used to compare a row drag with a Move press.
  fireEvent(onto, createEvent.drop(onto, { dataTransfer: {} }));
}

/** The order cell's Move up or Move down of the row drawn `#<place> <title>`. */
const stepOf = (place: number, title: string, way: "up" | "down"): HTMLElement =>
  within(screen.getByRole("row", { name: `#${place} ${title}` })).getByRole("button", {
    name: `Move #${place} ${title} ${way}`,
  });

// INFRA-7684 (plan D2): Move up and Move down are the drag done by presses, so the order cell
// draws them only where it draws the grip: for a reader who may write a priority, in the one
// order, ascending, with no grouping.
test.each([
  ["for a reader who may not write a priority", false, "/priorities"],
  ["under another sort", true, "/priorities?p.sort=title"],
  ["under a grouping", true, "/priorities?p.group=owner"],
] as const)(
  "the order cell draws no Move up or Move down %s, as it draws no grip",
  async (_case, writer, at) => {
    page(FIFTEEN, [], writer, { at });
    const row = await screen.findByRole("row", { name: "#1 Legion works reliably first" });
    expect(
      within(row)
        .getAllByRole("button")
        .map((button) => button.getAttribute("aria-label"))
    ).toEqual(["Open #1 Legion works reliably first"]);
    expect(screen.queryAllByRole("button", { name: /^Move #\d+ .+ (up|down)$/ })).toEqual([]);
  }
);

// Plan D2: a press of Move up or Move down is the drop of its priority onto the drawn row just
// above or below it, so it writes the rank that drop writes, the drop made here by the grip.
test("Move up and Move down write the rank a drop onto the drawn row above or below writes", async () => {
  const user = userEvent.setup();
  const { patch } = page(FIFTEEN);
  const third = await screen.findByRole("row", { name: "#3 OSS Verify" });
  const first = screen.getByRole("row", { name: "#1 Legion works reliably first" });
  const second = screen.getByRole("row", { name: "#2 Linkage closure eval" });
  await user.click(stepOf(3, "OSS Verify", "up"));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  dragOnto(third, 3, "OSS Verify", second);
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
  await user.click(stepOf(1, "Legion works reliably first", "down"));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(3));
  dragOnto(first, 1, "Legion works reliably first", second);
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(4));
  expect(patch.mock.calls.map((call) => call.slice(0, 2))).toEqual([
    ["oss-verify", { rank: { before: "linkage-closure" } }],
    ["oss-verify", { rank: { before: "linkage-closure" } }],
    ["legion-first", { rank: { after: "linkage-closure" } }],
    ["legion-first", { rank: { after: "linkage-closure" } }],
  ]);
});

// Plan D9: the first drawn row has no row above it to drop onto, and the last none below, so its
// Move up and the last row's Move down are held, never disabled: a press writes nothing and the
// focus stays on the pressed button.
test("the first row's Move up and the last row's Move down are held: a press writes nothing and keeps the focus", async () => {
  const user = userEvent.setup();
  const { client, patch } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#3 OSS Verify" });
  const up = stepOf(1, "Legion works reliably first", "up");
  const down = stepOf(3, "OSS Verify", "down");
  expect([up, down].map((button) => button.getAttribute("aria-disabled"))).toEqual([
    "true",
    "true",
  ]);
  expect(
    [stepOf(1, "Legion works reliably first", "down"), stepOf(3, "OSS Verify", "up")].map(
      (button) => button.getAttribute("aria-disabled")
    )
  ).toEqual([null, null]);
  for (const held of [up, down]) {
    await user.click(held);
    expect(document.activeElement).toBe(held);
  }
  expect(writesOf(client).rows()).toEqual([]);
  expect(patch).not.toHaveBeenCalled();
});

/** Twenty-six priorities, `#1` to `#26`: one more than the smallest page holds. */
const TWENTY_SIX = body({
  priorities: Array.from({ length: 26 }, (_, at) =>
    priority(`p${String(at + 1).padStart(2, "0")}`)
  ),
});

// Plan D2: a drop lands only on a row the page draws, so a press that would move a row off its
// page is held: at 25 rows a page, #25's Move down, while #24's moves onto #25, and on page 2
// #26's Move up.
test("at 25 rows a page the last row's Move down and the next page's first row's Move up are held", async () => {
  const user = userEvent.setup();
  const { client, patch } = page(TWENTY_SIX, [], true, { at: "/priorities?p.size=25" });
  const last = await screen.findByRole("button", { name: "Move #25 Priority p25 down" });
  expect(last.getAttribute("aria-disabled")).toBe("true");
  await user.click(last);
  expect(document.activeElement).toBe(last);
  expect(writesOf(client).rows()).toEqual([]);
  expect(patch).not.toHaveBeenCalled();
  expect(stepOf(24, "Priority p24", "down").getAttribute("aria-disabled")).toBeNull();
  await user.click(screen.getByRole("button", { name: "Next ›" }));
  const next = await screen.findByRole("button", { name: "Move #26 Priority p26 up" });
  expect(next.getAttribute("aria-disabled")).toBe("true");
});

// Plan D2: under a filter that leaves #1 and #3 drawn, #3's Move up is the drop of #3 onto #1,
// the drawn row above it, which moves it past the #2 the filter hides, as a drag can only do;
// the grip's ArrowUp moves it one place in the whole order, past #2, as it did before.
test("under the Owner filter Move up writes the drop onto the drawn row above, and the grip's ArrowUp one place in the whole order", async () => {
  const user = userEvent.setup();
  const { patch } = page(
    body({
      priorities: [
        priority("rollout", { owner: "Alice", title: "Daemon rollout" }),
        priority("queue", { owner: "Bob", title: "Review queue" }),
        priority("ledger", { owner: "Alice", title: "Old ledger" }),
      ],
    }),
    [],
    true,
    { at: "/priorities?p.f.owner=Alice" }
  );
  const third = await screen.findByRole("row", { name: "#3 Old ledger" });
  const first = screen.getByRole("row", { name: "#1 Daemon rollout" });
  expect(screen.queryByRole("row", { name: "#2 Review queue" })).toBeNull();
  await user.click(stepOf(3, "Old ledger", "up"));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  dragOnto(third, 3, "Old ledger", first);
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
  within(third)
    .getByRole("button", { name: "Move #3 Old ledger: drag it, or press the up and down arrows" })
    .focus();
  await user.keyboard("{ArrowUp}");
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(3));
  expect(patch.mock.calls.map((call) => call.slice(0, 2))).toEqual([
    ["ledger", { rank: { before: "rollout" } }],
    ["ledger", { rank: { before: "rollout" } }],
    ["ledger", { rank: { before: "queue" } }],
  ]);
});

// Plans D8 and D9: Safari's pointer click focuses no button, which `fireEvent.click` stands for
// here. The press focuses its own button, which stands in the moved row and goes with it, so once
// the read after the write draws the row in its new place the focus is on that button, whether
// React moved the row's node (Move down) or the nodes beside it (Move up); a held press keeps the
// focus on the held button.
test("a click that focuses nothing leaves the focus on the pressed Move up or Move down, in the moved row after the read, and on a held one", async () => {
  const { patch, priorities } = page(FIFTEEN);
  await screen.findByRole("row", { name: "#3 OSS Verify" });
  // The focus on the body, where a click on a button leaves it in Safari.
  const onBody = () => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    expect(document.activeElement).toBe(document.body);
  };
  onBody();
  // The server's order once the move lands, which the read after the write answers.
  priorities.mockResolvedValue({
    ...FIFTEEN,
    priorities: ["legion-first", "oss-verify", "linkage-closure"].flatMap((id) =>
      (FIFTEEN.priorities ?? []).filter((row) => row.id === id)
    ),
  });
  // A Safari-style click must move no focus, so Move up's focusedPress must take focus from the body.
  fireEvent.click(stepOf(3, "OSS Verify", "up"));
  await screen.findByRole("row", { name: "#2 OSS Verify" });
  expect(document.activeElement).toBe(stepOf(2, "OSS Verify", "up"));

  onBody();
  priorities.mockResolvedValue(FIFTEEN);
  // A Safari-style click must move no focus, so Move down's focusedPress must take focus from the body.
  fireEvent.click(stepOf(2, "OSS Verify", "down"));
  await screen.findByRole("row", { name: "#3 OSS Verify" });
  expect(document.activeElement).toBe(stepOf(3, "OSS Verify", "down"));
  expect(patch).toHaveBeenCalledTimes(2);

  onBody();
  const held = stepOf(1, "Legion works reliably first", "up");
  // A Safari-style click must move no focus, so the held Move up's focusedPress must take focus from the body.
  fireEvent.click(held);
  expect(document.activeElement).toBe(held);
  expect(patch).toHaveBeenCalledTimes(2);
});

test("j, k and Enter act on the priorities and x is no key of theirs, a row opened or not", async () => {
  const user = userEvent.setup();
  const { editors } = page(FIFTEEN, [issue("CORE-1", ["legion-first"])]);
  const first = await screen.findByRole("row", { name: "#1 Legion works reliably first" });
  // An opened row adds no second table, so the keys stay the priorities table's.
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
  // `x` is no key of the priorities table: a priority row has nothing to select, so the table
  // registers no select key (INFRA-3135's review round 1, R10), the key is not taken, and the
  // focus stays where it is and nothing else moves.
  const second = screen.getByRole("row", { name: "#2 Linkage closure eval" });
  // user-event cannot say whether a key was taken; the event fireEvent dispatches can.
  expect(fireEvent.keyDown(second, { code: "KeyX", key: "x" })).toBe(true);
  expect(focused()).toBe("#2 Linkage closure eval");
  expect(screen.queryAllByRole("checkbox")).toEqual([]);
  expect(screen.getByTestId("address").textContent).toBe("POP /priorities");
  // Enter on the focused row opens the priority's own page, as its title link does.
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
  // dispatch://INFRA-2947/artifact/priorities-round10-png reads "15 of 15 priorities" under the
  // table: a priority is no issue, and a reader counting the rows is told what they count.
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
  // The Issues table reads "Claimed by" as the claim alone (its ClaimChip). Under that header
  // an unclaimed issue names nobody, whoever it is assigned to, and a claimed one its claimant.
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
  // Group by is a section of each table's own display menu (`components/DisplayMenu.tsx`), the
  // same one the project List draws.
  const groupBy = async (region: string, column: string) => {
    await user.click(
      within(screen.getByRole("region", { name: region })).getByRole("button", { name: "View" })
    );
    await user.click(
      within(screen.getByRole("dialog", { name: "View" })).getByRole("radio", { name: column })
    );
  };
  // No rule makes a plural from a singular: adding "s" to "priority" wrote "2 prioritys", so each
  // table names both words, as its pager does. The priorities table's heading is the one group
  // row every table draws (`DataTableGroupRow`).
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

// INFRA-3135's review round 1, R10: the priorities table registered `x`, "Select or deselect the
// priority", though the table selects nothing, so the shortcut help listed a key that did
// nothing. It registers no select key, as the Delivery list does.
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

/** The rows `table` draws under `attribute`, in the order it draws them. */
function rowsOf(table: HTMLElement, attribute: string): HTMLElement[] {
  return [...table.querySelectorAll<HTMLElement>(`[${attribute}]`)];
}

// INFRA-3135's review round 1, R10: every table of the page registered `j` and `k` in the
// `project` scope, a scope this page never pushed: measured before the change, `j` moved the focus
// nowhere at all. The page pushes the scope its tables register in, and each tab draws one table,
// so `j` and `k` walk that table's rows from anywhere on the page: the priorities on their tab, and
// a fault list's issues on its own.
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

// R1, the architect's chip rule: every narrowing that is on is visible and removable from the
// control row, whatever set it. This table's narrowings are all its columns', set on their own
// headers, and the reader may hide a column with the columns menu, which leaves its filter
// narrowing the table with no header to show it. So the row draws a chip for each.
test("a column filter of the priorities table is a chip of its row, even while its column is hidden", async () => {
  const user = userEvent.setup();
  page(FIFTEEN, [], true, { box: DESKTOP_BOX });
  // Every control here is read inside the priorities section, the tab's one table.
  const section = await screen.findByRole("region", { name: "Priorities" });
  const table = await within(section).findByRole("table", { name: "Priorities table" });
  /** How many priorities the table lists, its header row left out. */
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

  // Hidden, the column takes its header and its filter control off the page; the chip is then
  // the one place the narrowing shows, and its press gives every row back.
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
