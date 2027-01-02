import {
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  mock,
  setSystemTime,
  spyOn,
  test,
} from "bun:test";
import type {
  IssueTimeline,
  TimelineChildIssue,
  TimelineRun,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";
import { contrastRatio } from "@legion/design/checks/contrast";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { displayTree } from "../../../__tests__/display-trees";
import { jump, onFakeClock } from "../../../__tests__/fake-clock";
import { graphNode } from "../../../__tests__/graph-fixture";
import { ApiError, api } from "../../../api/client";
import { noteDispatchTime } from "../../../api/dispatch-clock";
import { lostConnectionReads } from "../../../api/event-refresh";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { refreshQueries } from "../../../api/query-refresh";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { appKeymap, useKeymapScope } from "../../../hooks/keymap";
import { PAGE_COLORS, pageFocusedRow, pageTimelineMeter } from "../../../theme/classes";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { installFakeParseWorker, restoreParseWorker } from "../../refs/parse-worker-fixture";
import { PLAN_WORDS } from "../page-words";
import { SHAPE_MIN_WIDTH } from "../plan-filter/GanttTimeMarks";
import { treeEnterKey } from "../tree-entry";
import { Timeline, type TimelineProps } from "./Timeline";
import {
  CLAIM_DROPPED_LOOK,
  CLAIM_STEP_LOOK,
  CLOSED_LOOK,
  childIssueHref,
  DOCUMENT_LOOK,
  LATE_LOOK,
  MERGED_LOOK,
  ROLE_LOOK,
} from "./TimelineRows";
import {
  childIssue,
  childTask,
  hoursFromNow,
  pullRequest,
  statusSpan,
  TIMELINE_KEY,
  TIMELINE_NOW,
  timelineDocument,
  timelineRead,
  timelineRun,
  timelineTask,
} from "./timeline-fixture";
import { TIMELINE_WORDS } from "./timeline-words";

const HOUR = 3_600_000;
const MINUTE = 60_000;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  setSystemTime(TIMELINE_NOW);
});

afterEach(() => {
  setSystemTime();
});

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function timelineTree(props: Omit<TimelineProps, "issueKey">, client: QueryClient): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssueScope />
          <Timeline issueKey={TIMELINE_KEY} {...props} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function renderTimeline(
  read: IssueTimeline | undefined,
  props: Omit<TimelineProps, "issueKey"> = {},
  client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  })
): RenderResult {
  if (read !== undefined) client.setQueryData(issueTimelineQuery(TIMELINE_KEY).queryKey, read);
  if (client.getQueryData(issueMilestonesQuery(TIMELINE_KEY).queryKey) === undefined) {
    client.setQueryData(issueMilestonesQuery(TIMELINE_KEY).queryKey, []);
  }
  return render(timelineTree(props, client));
}

function day(at: number): string {
  return new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" }).format(at);
}

function days(from: number, to: number): string {
  return new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" }).formatRange(
    from,
    to
  );
}

function when(hours: number): string {
  const at = TIMELINE_NOW + hours * HOUR;
  const clock = new Intl.DateTimeFormat("en-GB", {
    hour: "2-digit",
    hourCycle: "h23",
    minute: "2-digit",
  });
  return `${day(at)} ${clock.format(at)}`;
}

function iso(at: number): string {
  return new Date(at).toISOString();
}

function headMark(view: RenderResult, mark: "due" | "finish" | "now"): HTMLElement | null {
  return view.container.querySelector<HTMLElement>(`[data-plan-head] span[data-plan-${mark}]`);
}

function headDay(date: string): string {
  return new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" }).format(
    Date.parse(`${date}T12:00:00`)
  );
}

function placeOf(mark: HTMLElement | null | undefined): number {
  if (mark === null || mark === undefined) return Number.NaN;
  if (mark.style.right !== "") return 100 - Number.parseFloat(mark.style.right);
  const left = /-?[\d.]+/.exec(mark.style.left);
  return left === null ? Number.NaN : Number.parseFloat(left[0]);
}

function plannedMinutes(row: Element): number | undefined {
  const bar = row.querySelector("[data-plan-bar]");
  if (bar === null) return undefined;
  const at = (name: string) => Date.parse(bar.getAttribute(name) ?? "");
  return (at("data-to") - at("data-from")) / MINUTE;
}

function percentOf(css: string): number {
  const found = /-?[\d.]+/.exec(css);
  return found === null ? Number.NaN : Number.parseFloat(found[0]);
}

function axisPercent(at: number): number {
  const bar = [...document.querySelectorAll<HTMLElement>("[data-plan-bar]")].find(
    (shape) => shape.style.left !== ""
  );
  if (bar === undefined) return Number.NaN;
  const from = Date.parse(bar.getAttribute("data-from") ?? "");
  const to = Date.parse(bar.getAttribute("data-to") ?? "");
  return percentOf(bar.style.left) + ((at - from) / (to - from)) * percentOf(bar.style.width);
}

function trackRects(keys: readonly string[]) {
  return spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const key = this.closest("[data-timeline-task]")?.getAttribute("data-timeline-task");
    const index = key === undefined || key === null ? -1 : keys.indexOf(key);
    if (index === -1) return DOMRect.fromRect({ height: 600, width: 1300, x: 0, y: 0 });
    const top = 100 + 50 * index;
    const at = this.getAttribute("data-at");
    const left =
      at !== null
        ? axisPercent(Date.parse(at))
        : this instanceof HTMLElement
          ? percentOf(this.style.left)
          : Number.NaN;
    if (Number.isNaN(left) || this.closest("[data-plan-track]") === null) {
      return DOMRect.fromRect({ height: 40, width: 1000, x: 300, y: top });
    }
    const width = this instanceof HTMLElement ? percentOf(this.style.width) : Number.NaN;
    return DOMRect.fromRect({
      height: 10,
      width: Number.isNaN(width) ? 0 : 10 * width,
      x: 300 + 10 * left,
      y: top + 14,
    });
  });
}

function linkPaths(view: RenderResult): string {
  return [...view.container.querySelectorAll("svg [data-plan-link]")]
    .map((path) => path.getAttribute("d") ?? "")
    .join("");
}

function rowOf(view: RenderResult, key: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(`[data-timeline-task="${key}"]`);
  if (row === null) throw new Error(`the timeline draws no row for ${key}`);
  return row;
}

function detailLines(row: Element): string[] {
  return [...row.querySelectorAll("[data-timeline-detail] > span")].map(
    (line) => line.textContent ?? ""
  );
}

function focusedRow(): string | null {
  return document.activeElement?.getAttribute("data-timeline-task") ?? null;
}

function shutOf(view: RenderResult, key: string): boolean | undefined {
  return rowOf(view, key).querySelector("[data-timeline-detail]")?.classList.contains("sr-only");
}

const WORKED = timelineRead([
  timelineTask("a", {
    done_at: hoursFromNow(-20),
    estimate_minutes: 180,
    runs: [
      timelineRun("implement", -30, -26),
      timelineRun("test", -26, -25, { result: "failed" }),
      timelineRun("implement", -25, -22, { attempt: 2 }),
      timelineRun("test", -22, -21, { attempt: 2 }),
    ],
  }),
  timelineTask("b", {
    estimate_minutes: 600,
    needs: ["a"],
    runs: [timelineRun("review", -5, -4, { result: "failed" }), timelineRun("implement", -3, null)],
  }),
  timelineTask("c", { estimate_minutes: 120, needs: ["b"] }),
  timelineTask("d", { estimate_minutes: null }),
  timelineTask("e", { needs: ["d"] }),
  timelineTask("x", {
    estimate_minutes: null,
    in_plan: false,
    label: "Other work",
    runs: [timelineRun("merge", -2, null)],
  }),
]);

test("each row says its state, its hours against its estimate, its agents and when it is expected by", () => {
  const view = renderTimeline(WORKED);
  try {
    const keys = ["a", "b", "c", "d", "e", "x"];
    expect(
      keys.map((key) => rowOf(view, key).querySelector(".sr-only")?.textContent ?? null)
    ).toEqual([
      "Done: ",
      "Under way: ",
      "Not started: ",
      "Not started: ",
      "Not started: ",
      "Under way: ",
    ]);
    expect(
      keys.map(
        (key) => rowOf(view, key).querySelector("[data-timeline-hours]")?.textContent ?? null
      )
    ).toEqual([
      "took 9h, 3h expected",
      "4h of 10h expected",
      "2h expected",
      PLAN_WORDS.no_estimate,
      "1h expected",
      `2h · ${TIMELINE_WORDS.not_in_plan}`,
    ]);
    expect(
      ["a", "b"].map((key) =>
        rowOf(view, key)
          .querySelector("[data-timeline-hours] b")
          ?.classList.contains("text-page-failed")
      )
    ).toEqual([true, false]);
    expect(
      ["a", "b"].map(
        (key) => rowOf(view, key).querySelectorAll(`.${pageTimelineMeter.split(" ")[0]}`).length
      )
    ).toEqual([0, 1]);
    const says = (key: string) => rowOf(view, key).textContent ?? "";
    const facts = (key: string) =>
      rowOf(view, key).querySelector("[data-timeline-facts]")?.textContent ?? null;
    expect(["a", "b", "c"].map(facts)).toEqual([
      `${day(TIMELINE_NOW - 20 * HOUR)} · took 9h, 3h expected`,
      `by ${day(TIMELINE_NOW + 6 * HOUR)} · 4h of 10h expected`,
      `by ${day(TIMELINE_NOW + 8 * HOUR)} · 2h expected`,
    ]);
    expect(
      keys.map((key) => detailLines(rowOf(view, key)).filter((line) => / agents?$/.test(line)))
    ).toEqual([["4 agents"], ["2 agents"], [], [], [], ["1 agent"]]);
    for (const key of ["d", "e", "x"]) expect(says(key)).not.toContain("by ");
    expect(
      ["c", "d", "e", "x"].map((key) =>
        says(key).includes(TIMELINE_WORDS.no_date_estimate("Task d"))
      )
    ).toEqual([false, false, true, false]);
    expect(
      keys.map((key) => {
        const bar = rowOf(view, key).querySelector("[data-plan-bar]");
        return bar === null ? null : [bar.getAttribute("data-from"), bar.getAttribute("data-to")];
      })
    ).toEqual([
      null,
      [iso(TIMELINE_NOW), iso(TIMELINE_NOW + 6 * HOUR)],
      [iso(TIMELINE_NOW + 6 * HOUR), iso(TIMELINE_NOW + 8 * HOUR)],
      null,
      null,
      null,
    ]);
    expect(
      rowOf(view, "x")
        .querySelector('[role="img"][aria-label^="Merge"]')
        ?.getAttribute("aria-label")
    ).toBe(`Merge 2h, started ${when(-2)}, still running`);
    expect(view.container.querySelector("[data-timeline-agents]")?.textContent).toBe(
      `${TIMELINE_WORDS.agents}${TIMELINE_WORDS.agents_now(2, 2)}`
    );
  } finally {
    view.unmount();
  }
});

test("the agents strip says the most agents at one moment, whatever the zoom draws, and how many work now", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([
      timelineTask("early", {
        done_at: hoursFromNow(-119),
        runs: [
          timelineRun("implement", -120, -119.8),
          timelineRun("test", -119.95, -119.85),
          timelineRun("review", -119.9, -119.88),
        ],
      }),
      timelineTask("late", { runs: [timelineRun("implement", -1, null)] }),
    ])
  );
  try {
    const says = () => view.container.querySelector("[data-timeline-agents] span + span");
    expect(
      view
        .getByRole("button", { name: TIMELINE_WORDS.zooms.four_days })
        .getAttribute("aria-pressed")
    ).toBe("true");
    expect(says()?.textContent).toBe(TIMELINE_WORDS.agents_now(1, 3));
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.zooms.all }));
    expect(says()?.textContent).toBe(TIMELINE_WORDS.agents_now(1, 3));
  } finally {
    view.unmount();
  }
});

test("a sent back sign is orange on a task still open and grey on a finished one", () => {
  const view = renderTimeline(WORKED);
  try {
    expect(
      ["a", "b"].map((key) => {
        const sign = rowOf(view, key).querySelector("[data-timeline-sign]");
        return [
          sign?.textContent,
          sign?.classList.contains("text-page-waiting-text"),
          sign?.classList.contains("text-page-muted"),
        ];
      })
    ).toEqual([
      ["sent back 1×", false, true],
      ["sent back 1×", true, false],
    ]);
    expect(rowOf(view, "c").querySelector("[data-timeline-sign]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a pull request mark is a link named by its number, title and state, and a document mark links to the document", () => {
  const view = renderTimeline(
    timelineRead([], {
      outputs: [
        pullRequest(7, { first_review_at: hoursFromNow(-1) }),
        pullRequest(8, { draft: true }),
        pullRequest(10, { awaits_first_review: false }),
        pullRequest(11),
        pullRequest(9, { merged_at: hoursFromNow(-1), state: "merged" }),
        timelineDocument("spec-md", -3),
      ],
    })
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.hasAttribute("data-timeline-outputs")
      )
    ).toEqual([true]);
    expect(
      [...view.container.querySelectorAll("[data-timeline-key] li")].map(
        (entry) => entry.textContent
      )
    ).toEqual([
      TIMELINE_WORDS.pr_waits_key,
      TIMELINE_WORDS.pr_open_key,
      TIMELINE_WORDS.merged_key,
      TIMELINE_WORDS.document_key,
    ]);
    const outputs = view.container.querySelector("[data-timeline-outputs]");
    expect(outputs?.textContent).toContain(TIMELINE_WORDS.outputs);
    expect(
      [...(outputs?.querySelectorAll("a") ?? [])].map((link) => [
        link.textContent,
        link.getAttribute("href"),
      ])
    ).toEqual([
      ["#7 Change 7, reviewed", "https://github.com/example/repo/pull/7"],
      ["#8 Change 8, draft", "https://github.com/example/repo/pull/8"],
      ["#10 Change 10, open", "https://github.com/example/repo/pull/10"],
      ["#11 Change 11, waits for a first review", "https://github.com/example/repo/pull/11"],
      [`#9 Change 9, merged ${day(TIMELINE_NOW - HOUR)}`, "https://github.com/example/repo/pull/9"],
      [
        `Document spec-md, ${day(TIMELINE_NOW - 3 * HOUR)}`,
        `/issues/${TIMELINE_KEY}/artifacts/spec-md`,
      ],
    ]);
  } finally {
    view.unmount();
  }
});

test("the first zoom is 4 days for work that began earlier, All draws the rest, and a Changed span fades the rows with nothing new", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([
      timelineTask("old", {
        done_at: hoursFromNow(-190),
        runs: [timelineRun("implement", -200, -190)],
      }),
      timelineTask("new", { runs: [timelineRun("implement", -2, null)] }),
    ])
  );
  try {
    const pressed = (name: string) =>
      view.getByRole("button", { name }).getAttribute("aria-pressed");
    const oldRun = () => rowOf(view, "old").querySelector('[role="img"][aria-label^="Implement"]');
    expect(pressed(TIMELINE_WORDS.zooms.four_days)).toBe("true");
    expect(oldRun()).toBeNull();
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.zooms.all }));
    expect(oldRun()?.getAttribute("aria-label")).toBe(
      `Implement 10h, started ${when(-200)}, ended ${when(-190)}, passed`
    );

    const faded = () =>
      ["old", "new"].map((key) => rowOf(view, key).hasAttribute("data-timeline-quiet"));
    expect(faded()).toEqual([false, false]);
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.since.day }));
    expect(faded()).toEqual([true, false]);
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.since.off }));
    expect(faded()).toEqual([false, false]);
  } finally {
    view.unmount();
  }
});

test("each row of time choices has its label before it, below 40rem the second reads Changed in the last with its Show all drawn as All, and below 24rem it reads Changed", () => {
  const read = timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -2, null)] })]);
  const rowsOf = (view: RenderResult) =>
    [...view.container.querySelectorAll("section[data-timeline] fieldset")].map((set) => ({
      label: set.parentElement?.firstChild?.textContent ?? null,
      name: set.getAttribute("aria-label"),
      parts: [...set.querySelectorAll("button")].map((part) => [
        part.textContent,
        part.getAttribute("aria-label") ?? part.textContent,
      ]),
    }));
  const wide = renderTimeline(read);
  try {
    expect(rowsOf(wide)).toEqual([
      {
        label: "Time shown",
        name: "Time shown",
        parts: [
          ["All", "All"],
          ["2 weeks", "2 weeks"],
          ["4 days", "4 days"],
        ],
      },
      {
        label: "Only what changed in the last",
        name: "Only what changed in the last",
        parts: [
          ["Show all", "Show all"],
          ["day", "day"],
          ["3 days", "3 days"],
          ["week", "week"],
        ],
      },
    ]);
  } finally {
    wide.unmount();
  }
  for (const [widths, label] of [
    [["(width < 40rem)"], "Changed in the last"],
    [["(width < 40rem)", "(width < 24rem)"], "Changed"],
  ] as const) {
    const media = spyOn(window, "matchMedia").mockImplementation(
      (query: string) =>
        ({
          addEventListener: () => {},
          addListener: () => {},
          dispatchEvent: () => true,
          matches: (widths as readonly string[]).includes(query),
          media: query,
          onchange: null,
          removeEventListener: () => {},
          removeListener: () => {},
        }) as MediaQueryList
    );
    const narrow = renderTimeline(read);
    try {
      expect(rowsOf(narrow).map((row) => row.label)).toEqual(["Time shown", label]);
      expect(rowsOf(narrow)[1]).toMatchObject({
        name: "Only what changed in the last",
        parts: [
          ["All", "Show all"],
          ["day", "day"],
          ["3 days", "3 days"],
          ["week", "week"],
        ],
      });
    } finally {
      narrow.unmount();
      media.mockRestore();
    }
  }
});

test("the row that holds the focus draws the page's focused-row highlight and no outline, and a row without the focus draws neither", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(timelineRead([timelineTask("t1"), timelineTask("t2")]));
  try {
    const highlighted = () =>
      ["t1", "t2"].filter((key) => rowOf(view, key).className.includes(pageFocusedRow));
    expect(highlighted(), "a row draws the highlight before any focus").toEqual([]);
    expect(rowOf(view, "t1").className.split(" "), "a row draws the browser's outline").toContain(
      "outline-none"
    );
    act(() => rowOf(view, "t1").focus());
    expect(highlighted(), "the focused row does not draw the highlight").toEqual(["t1"]);
    await user.keyboard("j");
    expect(focusedRow()).toBe("t2");
    expect(highlighted(), "the highlight does not follow the focus").toEqual(["t2"]);
    act(() => rowOf(view, "t2").blur());
    expect(highlighted(), "a row keeps the highlight after the focus left the timeline").toEqual(
      []
    );
  } finally {
    view.unmount();
  }
});

test("work that began within 4 days opens on All, and the due date draws its flag", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -2, null)] })], {
      due_date: "2026-11-26",
    })
  );
  try {
    expect(
      view.getByRole("button", { name: TIMELINE_WORDS.zooms.all }).getAttribute("aria-pressed")
    ).toBe("true");
    expect(headMark(view, "due")?.textContent).toBe(`Due ${headDay("2026-11-26")}`);
  } finally {
    view.unmount();
  }
});

test("an open issue with no due date draws no due flag", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -2, null)] })])
  );
  try {
    expect(view.container.querySelector("[data-plan-due]")).toBeNull();
    expect(headMark(view, "now")?.textContent).toBe(TIMELINE_WORDS.now);
  } finally {
    view.unmount();
  }
});

const CLOSED = timelineRead(
  [
    timelineTask("a", {
      done_at: hoursFromNow(-60),
      runs: [timelineRun("implement", -70, -62), timelineRun("test", -62, -61)],
    }),
    timelineTask("b", {
      estimate_minutes: 600,
      needs: ["a"],
      runs: [
        timelineRun("review", -55, -54, { result: "failed" }),
        timelineRun("implement", -53, null),
      ],
    }),
    timelineTask("c", { estimate_minutes: 120, needs: ["b"] }),
    timelineTask("d", { estimate_minutes: null }),
    timelineTask("e", { needs: ["d"] }),
    timelineTask("old", {
      done_at: hoursFromNow(-100),
      runs: [timelineRun("implement", -110, -100)],
    }),
    timelineTask("x", {
      estimate_minutes: null,
      in_plan: false,
      runs: [timelineRun("merge", -50, null)],
    }),
  ],
  { closed_at: hoursFromNow(-48), due_date: "2026-11-26" }
);

test("a closed issue's timeline ends at its closing, forecasts nothing, keeps its open tasks open, and stays put as the clock moves", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(CLOSED);
  let drawn: string | undefined;
  try {
    drawn = view.container.querySelector("[data-timeline]")?.innerHTML;
    const closing = headMark(view, "now");
    expect(closing?.textContent).toBe(TIMELINE_WORDS.closed);
    expect(placeOf(closing)).toBeCloseTo(100 / 1.03, 6);
    expect(view.container.querySelector("[data-plan-due]")).toBeNull();
    const keys = ["a", "b", "c", "d", "e", "old", "x"];
    expect(keys.map((key) => rowOf(view, key).querySelector(".sr-only")?.textContent)).toEqual([
      "Done: ",
      "Under way: ",
      "Not started: ",
      "Not started: ",
      "Not started: ",
      "Done: ",
      "Under way: ",
    ]);
    const says = (key: string) => rowOf(view, key).textContent ?? "";
    for (const key of keys) {
      expect(says(key)).not.toContain("by ");
      expect(says(key)).not.toContain("no date");
    }
    expect(view.container.querySelector("[data-plan-bar]")).toBeNull();
    expect(view.container.querySelector("[data-timeline-key]")?.textContent).not.toContain(
      TIMELINE_WORDS.still_expected_key
    );
    const sign = rowOf(view, "b").querySelector("[data-timeline-sign]");
    expect([sign?.textContent, sign?.classList.contains("text-page-muted")]).toEqual([
      "sent back 1×",
      true,
    ]);
    expect(
      ["b", "x"].flatMap((key) =>
        [...rowOf(view, key).querySelectorAll('[role="img"][aria-label]')].map((mark) =>
          mark.getAttribute("aria-label")
        )
      )
    ).toEqual([
      "No step running",
      `Review 1h, started ${when(-55)}, ended ${when(-54)}, sent back`,
      `Implement 5h, started ${when(-53)}`,
      `Merge 2h, started ${when(-50)}`,
    ]);
    expect(rowOf(view, "b").querySelector("[data-timeline-hours]")?.textContent).toBe(
      "6h of 10h expected"
    );
    expect(view.container.querySelector("[data-timeline-agents]")?.textContent).toBe(
      `${TIMELINE_WORDS.agents}${TIMELINE_WORDS.agents_most(2)}`
    );

    const faded = () => keys.filter((key) => rowOf(view, key).hasAttribute("data-timeline-quiet"));
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.since.day }));
    expect(faded()).toEqual(["c", "d", "e", "old"]);
  } finally {
    view.unmount();
  }
  setSystemTime(TIMELINE_NOW + 30 * HOUR);
  const later = renderTimeline({ ...CLOSED, as_of: hoursFromNow(30) });
  try {
    expect(later.container.querySelector("[data-timeline]")?.innerHTML).toBe(drawn);
  } finally {
    later.unmount();
  }
});

test("Tab enters the rows at their one tab stop, j, k, Home and End move between rows, and f reaches a row's runs and links", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([
      timelineTask("t1"),
      timelineTask("t2", {
        outputs: [pullRequest(4)],
        runs: [timelineRun("implement", -2, null)],
      }),
      timelineTask("t3"),
    ])
  );
  try {
    const stops = () =>
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-timeline-task")
      );
    expect(stops()).toEqual(["t1"]);
    const link = rowOf(view, "t2").querySelector<HTMLElement>("a[href]");
    expect(link?.tabIndex).toBe(-1);
    await user.tab();
    expect(focusedRow()).toBe("t1");
    await user.keyboard("j");
    expect([focusedRow(), ...stops()]).toEqual(["t2", "t2"]);
    await user.keyboard("f");
    expect(document.activeElement?.getAttribute("aria-label")).toBe(
      `Implement 2h, started ${when(-2)}, still running`
    );
    await user.keyboard("f");
    expect(document.activeElement).toBe(link);
    await user.keyboard("{End}");
    expect(focusedRow()).toBe("t3");
    await user.keyboard("k");
    expect(focusedRow()).toBe("t2");
    await user.keyboard("{Home}");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("k");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.body);
    expect(stops()).toEqual(["t1"]);
  } finally {
    view.unmount();
  }
});

test("a key pressed on a row whose focus leaves the chart and comes back before the key's turn ends does not open the row's details", () => {
  const view = renderTimeline(timelineRead([timelineTask("t1"), timelineTask("t2")]));
  const outside = document.body.appendChild(document.createElement("button"));
  try {
    const row = rowOf(view, "t1");
    act(() => row.focus());
    expect(shutOf(view, "t1"), "a focus that no key moved opened t1's details").toBe(true);
    act(() => {
      row.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "M", shiftKey: true }));
      outside.focus();
      row.focus();
    });
    expect(focusedRow()).toBe("t1");
    expect(
      shutOf(view, "t1"),
      "the focus that came back to t1 from outside the chart opened its details as a key move"
    ).toBe(true);
  } finally {
    outside.remove();
    view.unmount();
  }
});

test("the work not tied to a task is a row after the tasks that j reaches, and its links are out of the tab order like a row's own", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { outputs: [pullRequest(4)] })], {
      outputs: [timelineDocument("spec-md", -3), pullRequest(5)],
    })
  );
  try {
    const links = [
      ...view.container.querySelectorAll<HTMLElement>("[data-timeline-outputs] a[href]"),
    ];
    expect(links.map((link) => [link.textContent, link.tabIndex])).toEqual([
      [`Document spec-md, ${day(TIMELINE_NOW - 3 * HOUR)}`, -1],
      ["#5 Change 5, waits for a first review", -1],
    ]);
    act(() => rowOf(view, "t1").focus());
    await user.keyboard("j");
    expect(document.activeElement?.hasAttribute("data-timeline-outputs")).toBe(true);
    await user.tab();
    expect(links).not.toContain(document.activeElement);
    expect(view.container.contains(document.activeElement)).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a row the caller lands on is handed to it, and a row that is not drawn is not", () => {
  const landed = mock((_row: HTMLElement, _key: string) => {});
  const read = timelineRead([timelineTask("t1"), timelineTask("t2")]);
  const view = renderTimeline(read, { land: "t2", onLand: landed });
  try {
    expect(landed.mock.calls.map(([row, key]) => [row === rowOf(view, "t2"), key])).toEqual([
      [true, "t2"],
    ]);
  } finally {
    view.unmount();
  }
  landed.mockClear();
  const hidden = renderTimeline(read, { land: "t2", onLand: landed, only: new Set(["t1"]) });
  try {
    expect(hidden.container.querySelectorAll("[data-timeline-task]")).toHaveLength(1);
    expect(landed).not.toHaveBeenCalled();
  } finally {
    hidden.unmount();
  }
});

test("a row the caller lands on inside a fold opens the fold below its own row, which stays open once the landing is over and closes on a press", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const keys = ["a", "b", "c", "d", "e", "f"];
  const read = timelineRead(keys.map((key) => timelineTask(key, { estimate_minutes: null })));
  const landed = mock((row: HTMLElement, _key: string) => row.focus());
  const view = renderTimeline(read, { land: "c", onLand: landed }, client);
  try {
    expect(
      landed.mock.calls.map(([row, key]) => [row.getAttribute("data-timeline-task"), key])
    ).toEqual([["c", "c"]]);
    view.rerender(timelineTree({ onLand: landed }, client));
    const shown = () =>
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      );
    expect(shown()).toEqual(["+a", ...keys]);
    expect(focusedRow()).toBe("c");
    await userEvent.setup().click(rowOf(view, "+a"));
    expect(shown()).toEqual(["+a"]);
    expect(rowOf(view, "+a").getAttribute("aria-expanded")).toBe("false");
  } finally {
    view.unmount();
  }
});

test("while its read runs the timeline draws an empty busy tree that can hold the focus", () => {
  const read = spyOn(api, "getIssueTimeline").mockReturnValue(new Promise<never>(() => {}));
  const view = renderTimeline(undefined);
  try {
    const tree = view.container.querySelector<HTMLElement>('[role="tree"]');
    expect(tree?.getAttribute("aria-busy")).toBe("true");
    expect(tree?.getAttribute("aria-label")).toBe(TIMELINE_WORDS.tasks);
    act(() => tree?.focus());
    expect(document.activeElement).toBe(tree);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a refused read says so with a Retry that reads the timeline again", async () => {
  const read = spyOn(api, "getIssueTimeline").mockRejectedValue(new Error("refused"));
  const view = renderTimeline(undefined);
  try {
    await waitFor(() => expect(view.container.textContent).toContain(TIMELINE_WORDS.unreadable));
    read.mockResolvedValue(timelineRead([timelineTask("t1")]));
    await act(async () => view.getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(rowOf(view, "t1")).toBeTruthy());
    expect(read).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

function timelineSection(view: RenderResult): HTMLElement {
  const section = view.container.querySelector<HTMLElement>("section[data-timeline]");
  if (section === null) throw new Error("the page draws no timeline");
  return section;
}

function pageSays(view: RenderResult): string {
  const named = [...view.container.querySelectorAll("[title], [aria-label]")].flatMap((part) => [
    part.getAttribute("title") ?? "",
    part.getAttribute("aria-label") ?? "",
  ]);
  return [view.container.textContent ?? "", ...named].join("\n");
}

function freshClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

const READ_AGAIN = timelineRead([
  timelineTask("a", {
    label: "Write the parser.",
    outputs: [pullRequest(4)],
    runs: [timelineRun("implement", -3, -1)],
  }),
  ...["b", "c", "d", "e", "f", "g"].map((key) => timelineTask(key, { estimate_minutes: null })),
  timelineTask("z", { label: "Ship it.", needs: ["g"] }),
]);

test("after the connection is lost the timeline draws nothing of the answer read before, says it loads and keeps its height, and then gives back the focused row, the open folds and the open details", async () => {
  const user = userEvent.setup();
  const again = Promise.withResolvers<IssueTimeline>();
  const client = freshClient();
  const view = renderTimeline(READ_AGAIN, {}, client);
  const fetched = spyOn(api, "getIssueTimeline").mockReturnValue(again.promise);
  const measured = spyOn(timelineSection(view), "getBoundingClientRect").mockReturnValue(
    DOMRect.fromRect({ height: 480, width: 900 })
  );
  try {
    await user.click(rowOf(view, "+b"));
    const track = rowOf(view, "a").querySelector("[data-timeline-track]");
    if (track === null) throw new Error("row a draws no track");
    await user.click(track);
    expect([focusedRow(), shutOf(view, "a")]).toEqual(["a", false]);
    expect(rowOf(view, "a").querySelector("a[href]"), "row a holds no link").not.toBeNull();
    const rows = [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
      row.getAttribute("data-timeline-task")
    );
    expect(rows).toEqual(["a", "+b", "b", "c", "d", "e", "f", "g", "z"]);
    const before = ["Write the parser", "Implement", TIMELINE_WORDS.agents, "Change 4"];
    expect(before.filter((words) => !pageSays(view).includes(words))).toEqual([]);
    expect(view.container.querySelectorAll("[data-timeline-run]").length).toBeGreaterThan(0);

    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(fetched).toHaveBeenCalledTimes(1));
    const reading = timelineSection(view);
    expect(
      before.filter((words) => pageSays(view).includes(words)),
      "the page still draws the answer read before"
    ).toEqual([]);
    expect(
      view.container.querySelectorAll(
        "[data-timeline-task], [data-timeline-run], [data-timeline-agents]"
      )
    ).toHaveLength(0);
    expect(view.getByRole("status").textContent).toBe(TIMELINE_WORDS.loading);
    expect(view.getByRole("tree", { name: TIMELINE_WORDS.tasks }).getAttribute("aria-busy")).toBe(
      "true"
    );
    expect(reading.style.minHeight).toBe("480px");
    expect(document.activeElement, "the focus did not move to the timeline").toBe(reading);

    await act(async () => again.resolve(READ_AGAIN));
    await waitFor(() => expect(focusedRow()).toBe("a"));
    expect(
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      ),
      "the fold the reader opened is shut"
    ).toEqual(rows);
    expect(shutOf(view, "a"), "the details the reader opened are shut").toBe(false);
    expect(timelineSection(view)).toBe(reading);
    expect(reading.style.minHeight).toBe("");
    expect(view.queryByRole("status")).toBeNull();
  } finally {
    view.unmount();
    fetched.mockRestore();
    measured.mockRestore();
  }
});

test("a timeline read again without the row that held the focus leaves the focus on the timeline", async () => {
  const user = userEvent.setup();
  const client = freshClient();
  const view = renderTimeline(READ_AGAIN, {}, client);
  const fetched = spyOn(api, "getIssueTimeline").mockResolvedValue(
    timelineRead(READ_AGAIN.tasks.filter((task) => task.key !== "z"))
  );
  try {
    await user.click(rowOf(view, "z"));
    expect(focusedRow()).toBe("z");
    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() =>
      expect(view.container.querySelector('[data-timeline-task="a"]')).not.toBeNull()
    );
    expect(fetched).toHaveBeenCalledTimes(1);
    expect(view.container.querySelector('[data-timeline-task="z"]')).toBeNull();
    expect(document.activeElement, "the focus left the timeline").toBe(timelineSection(view));
  } finally {
    view.unmount();
    fetched.mockRestore();
  }
});

test("a child issue that finished while the timeline was read again gives the focus to the shut fold of the finished children", async () => {
  const user = userEvent.setup();
  const client = freshClient();
  const finished = childIssue("C-1", "done", { closed_at: hoursFromNow(-5) });
  const view = renderTimeline(
    timelineRead([], {
      child_issues: [
        childIssue("A-1", "testing", { spans: [statusSpan("testing", -6, null)] }),
        finished,
      ],
    }),
    {},
    client
  );
  const fetched = spyOn(api, "getIssueTimeline").mockResolvedValue(
    timelineRead([], {
      child_issues: [childIssue("A-1", "done", { closed_at: hoursFromNow(-1) }), finished],
    })
  );
  try {
    await user.click(rowOf(view, "#A-1"));
    expect(focusedRow()).toBe("#A-1");
    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(fetched).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(focusedRow()).toBe("+#finished"));
    expect(rowOf(view, "+#finished").getAttribute("aria-expanded")).toBe("false");
    expect(view.container.querySelector('[data-timeline-task="#A-1"]')).toBeNull();
  } finally {
    view.unmount();
    fetched.mockRestore();
  }
});

test("a task that joined a shut run of tasks not started while the timeline was read again gives the focus to that run's row", async () => {
  const user = userEvent.setup();
  const client = freshClient();
  const view = renderTimeline(
    timelineRead(READ_AGAIN.tasks.filter((task) => task.key !== "g")),
    {},
    client
  );
  const fetched = spyOn(api, "getIssueTimeline").mockResolvedValue(READ_AGAIN);
  try {
    await user.click(rowOf(view, "d"));
    expect(focusedRow()).toBe("d");
    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(fetched).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(focusedRow()).toBe("+b"));
    expect(rowOf(view, "+b").getAttribute("aria-expanded")).toBe("false");
  } finally {
    view.unmount();
    fetched.mockRestore();
  }
});

test("a run that held the focus before the timeline was read again has it back where the answer still draws it, and else its row has it", async () => {
  const implement = timelineRun("implement", -5, -3);
  const tested = timelineRun("test", -3, -1);
  for (const [answer, back] of [
    [[implement, tested], "the run"],
    [[implement], "the row"],
  ] as const) {
    const client = freshClient();
    const view = renderTimeline(
      timelineRead([timelineTask("a", { runs: [implement, tested] })]),
      {},
      client
    );
    const fetched = spyOn(api, "getIssueTimeline").mockResolvedValue(
      timelineRead([timelineTask("a", { runs: [...answer] })])
    );
    try {
      const runs = () => [...rowOf(view, "a").querySelectorAll<HTMLElement>("[data-timeline-run]")];
      expect(runs()).toHaveLength(2);
      const focused = runs()[1] as HTMLElement;
      const name = focused.getAttribute("aria-label");
      act(() => focused.focus());
      act(() => refreshQueries(client, lostConnectionReads));
      await waitFor(() => expect(fetched).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(runs()).toHaveLength(answer.length));
      await waitFor(() =>
        expect(
          document.activeElement?.hasAttribute("data-timeline-run")
            ? ["the run", document.activeElement.getAttribute("aria-label")]
            : ["the row", focusedRow()]
        ).toEqual(back === "the run" ? ["the run", name] : ["the row", "a"])
      );
    } finally {
      view.unmount();
      fetched.mockRestore();
    }
  }
});

test("a timeline read again does not land again on the row the page asked for", async () => {
  const client = freshClient();
  const landed: string[] = [];
  const view = renderTimeline(
    READ_AGAIN,
    { land: "a", onLand: (_row, key) => landed.push(key) },
    client
  );
  const fetched = spyOn(api, "getIssueTimeline").mockResolvedValue(READ_AGAIN);
  try {
    expect(landed).toEqual(["a"]);
    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(view.queryByRole("status")).not.toBeNull());
    await waitFor(() =>
      expect(view.container.querySelector('[data-timeline-task="a"]')).not.toBeNull()
    );
    expect(fetched).toHaveBeenCalledTimes(1);
    expect(landed).toEqual(["a"]);
  } finally {
    view.unmount();
    fetched.mockRestore();
  }
});

test("a timeline read again that is refused draws no row of the answer before, only the failed line and its Retry", async () => {
  const user = userEvent.setup();
  const client = freshClient();
  const view = renderTimeline(READ_AGAIN, {}, client);
  const fetched = spyOn(api, "getIssueTimeline").mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "forbidden" })
  );
  try {
    await user.click(rowOf(view, "z"));
    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(view.container.textContent).toContain(TIMELINE_WORDS.unreadable));
    expect(view.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(
      view.container.querySelectorAll("[data-timeline-task], [data-timeline-run]")
    ).toHaveLength(0);
    expect(pageSays(view)).not.toContain("Write the parser");
  } finally {
    view.unmount();
    fetched.mockRestore();
  }
});

test("a timeline read again that is refused gives the focus it held to the Retry, and takes none it did not hold", async () => {
  for (const held of [true, false]) {
    const user = userEvent.setup();
    const client = freshClient();
    const view = renderTimeline(READ_AGAIN, {}, client);
    const fetched = spyOn(api, "getIssueTimeline").mockRejectedValue(
      new ApiError(403, { code: "FORBIDDEN", error: "forbidden" })
    );
    try {
      await user.click(rowOf(view, "z"));
      if (!held) act(() => (document.activeElement as HTMLElement).blur());
      await act(async () => {});
      act(() => refreshQueries(client, lostConnectionReads));
      const retry = await view.findByRole("button", { name: "Retry" });
      expect(document.activeElement === retry, `the Retry has the focus: ${held}`).toBe(held);
      expect(document.activeElement === document.body || document.activeElement === retry).toBe(
        true
      );
    } finally {
      view.unmount();
      fetched.mockRestore();
    }
  }
});

test("a refused read after the timeline went takes no focus the reader has since given elsewhere", async () => {
  const user = userEvent.setup();
  const client = freshClient();
  const view = renderTimeline(READ_AGAIN, {}, client);
  const refused = Promise.withResolvers<IssueTimeline>();
  const fetched = spyOn(api, "getIssueTimeline").mockReturnValue(refused.promise);
  const elsewhere = document.createElement("button");
  elsewhere.textContent = "Elsewhere";
  document.body.append(elsewhere);
  try {
    await user.click(rowOf(view, "z"));
    act(() => {
      void client.resetQueries({ queryKey: issueTimelineQuery(TIMELINE_KEY).queryKey });
    });
    await waitFor(() => expect(view.container.querySelector("[data-timeline]")).toBeNull());
    act(() => elsewhere.focus());
    await act(async () => {
      refused.reject(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }));
      await refused.promise.catch(() => undefined);
    });
    await view.findByRole("button", { name: "Retry" });
    expect(document.activeElement).toBe(elsewhere);
  } finally {
    view.unmount();
    fetched.mockRestore();
    elsewhere.remove();
  }
});

test("the now line, a running run, its hours and what is still expected move when a minute passes", async () => {
  await onFakeClock(async () => {
    setSystemTime(TIMELINE_NOW);
    noteDispatchTime(TIMELINE_NOW);
    const view = renderTimeline(
      timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -0.5, null)] })])
    );
    try {
      const row = rowOf(view, "t1");
      const says = () => [
        row.querySelector('[role="img"][aria-label^="Implement"]')?.getAttribute("aria-label"),
        row.querySelector("[data-timeline-hours]")?.textContent,
        plannedMinutes(row),
      ];
      const nowPlace = () => placeOf(headMark(view, "now"));
      expect(says()).toEqual([
        `Implement 30m, started ${when(-0.5)}, still running`,
        "30m of 1h expected",
        30,
      ]);
      const before = nowPlace();
      await jump(MINUTE);
      expect(says()).toEqual([
        `Implement 31m, started ${when(-0.5)}, still running`,
        "31m of 1h expected",
        29,
      ]);
      expect(nowPlace()).toBeGreaterThan(before);
    } finally {
      view.unmount();
    }
  });
});

test.each([
  ["six hours fast", 6],
  ["ten minutes slow", -1 / 6],
])(
  "on a reader's clock %s the timeline's now is Dispatch's time of the read and what passed since",
  async (_clock, off) => {
    setSystemTime(TIMELINE_NOW + off * HOUR);
    const read = spyOn(api, "getIssueTimeline").mockResolvedValue(
      timelineRead([
        timelineTask("t1", { estimate_minutes: 120, runs: [timelineRun("implement", -1, null)] }),
      ])
    );
    const view = renderTimeline(undefined);
    try {
      await waitFor(() => expect(rowOf(view, "t1")).toBeTruthy());
      const row = rowOf(view, "t1");
      expect([
        row.querySelector('[role="img"][aria-label^="Implement"]')?.getAttribute("aria-label"),
        row.querySelector("[data-timeline-hours]")?.textContent,
        row.querySelector("[data-timeline-track] > .sr-only")?.textContent,
        Math.round(plannedMinutes(row) ?? Number.NaN),
      ]).toEqual([
        `Implement 1h, started ${when(-1)}, still running`,
        "1h of 2h expected",
        TIMELINE_WORDS.still_expected("1h"),
        60,
      ]);
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
);

test("the timeline registers its one tab stop and the outline's keys under the outline's ids", () => {
  const view = renderTimeline(timelineRead([timelineTask("t1")]));
  try {
    const enter = treeEnterKey({ entry: { armed: true }, moveTo: () => {}, rows: () => [] }).id;
    const issueKeys = appKeymap.describe().filter((binding) => binding.scope === "issue");
    const keysOf = (id: string) =>
      issueKeys.filter((binding) => binding.id === id).map((binding) => [...binding.keys]);
    expect(
      [
        enter,
        "tree-next",
        "tree-previous",
        "tree-first",
        "tree-last",
        "tree-link",
        "tree-edit",
        "tree-leave",
      ].map((id) => [id, keysOf(id)])
    ).toEqual([
      [enter, [["Tab", "Shift+Tab"]]],
      ["tree-next", [["j", "ArrowDown"]]],
      ["tree-previous", [["k", "ArrowUp"]]],
      ["tree-first", [["Home"]]],
      ["tree-last", [["End"]]],
      ["tree-link", [["f"]]],
      ["tree-edit", [["Enter"]]],
      ["tree-leave", [["Escape"]]],
    ]);
  } finally {
    view.unmount();
  }
});

test("Escape on a row's link gives the focus back to its row, and Escape on the row leaves the timeline", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { outputs: [pullRequest(4)] }), timelineTask("t2")])
  );
  try {
    act(() => rowOf(view, "t1").focus());
    await user.keyboard("f");
    expect(document.activeElement).toBe(rowOf(view, "t1").querySelector("a[href]"));
    await user.keyboard("{Escape}");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});

test("a started task with no estimate says no estimate, not that it waits for its need's estimate", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("y", { estimate_minutes: null }),
      timelineTask("x", {
        estimate_minutes: null,
        needs: ["y"],
        runs: [timelineRun("implement", -1, null)],
      }),
    ])
  );
  try {
    const row = rowOf(view, "x");
    expect(row.querySelector("[data-timeline-hours]")?.textContent).toBe(
      `1h · ${PLAN_WORDS.no_estimate}`
    );
    expect(row.textContent).not.toContain("no date");
    expect(row.textContent).not.toContain("by ");
  } finally {
    view.unmount();
  }
});

test("a run with no length is drawn at the narrowest width, and one that starts after now says when it starts and not that it runs", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", 0.05, null)] })])
  );
  try {
    const bar = rowOf(view, "t1").querySelector<HTMLElement>(
      '[role="img"][aria-label^="Implement"]'
    );
    const place = bar?.parentElement;
    expect([bar?.getAttribute("aria-label"), place?.style.width, place?.style.minWidth]).toEqual([
      `Implement 0m, starts ${when(0.05)}`,
      "0%",
      SHAPE_MIN_WIDTH,
    ]);
  } finally {
    view.unmount();
  }
});

test("each key that moves the focus brings its row on screen below the page's fixed head", async () => {
  const user = userEvent.setup();
  const keys = Array.from({ length: 200 }, (_unused, index) => `t${index}`);
  const view = renderTimeline(timelineRead(keys.map((key) => timelineTask(key))));
  const head = document.documentElement.style;
  head.setProperty("--issue-identity-height", "120px");
  const at = (row: Element, top: number) =>
    spyOn(row, "getBoundingClientRect").mockReturnValue(
      DOMRect.fromRect({ height: 40, width: 1000, x: 0, y: top })
    );
  const scrolls = spyOn(window, "scrollBy").mockImplementation(() => {});
  const placed = [at(rowOf(view, "t199"), 12_900), at(rowOf(view, "t0"), 20)];
  try {
    await user.tab();
    expect(focusedRow()).toBe("t0");
    scrolls.mockClear();
    await user.keyboard("{End}");
    expect(focusedRow()).toBe("t199");
    expect(scrolls.mock.calls.map(([, down]) => (down as number) > 12_000)).toEqual([true]);
    scrolls.mockClear();
    await user.keyboard("{Home}");
    expect(focusedRow()).toBe("t0");
    expect(scrolls.mock.calls.map(([, down]) => (down as number) < 0)).toEqual([true]);
  } finally {
    for (const spy of placed) spy.mockRestore();
    scrolls.mockRestore();
    head.removeProperty("--issue-identity-height");
    view.unmount();
  }
});

test("a key that opens a row's detail brings the opened row on screen, not the shut one", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(timelineRead([timelineTask("t0"), timelineTask("t1")]));
  const head = document.documentElement.style;
  head.setProperty("--issue-identity-height", "120px");
  const top = window.innerHeight - 100;
  const placed = spyOn(rowOf(view, "t1"), "getBoundingClientRect").mockImplementation(() =>
    DOMRect.fromRect({ height: shutOf(view, "t1") ? 40 : 400, width: 1000, x: 0, y: top })
  );
  const scrolls = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    await user.tab();
    expect(focusedRow()).toBe("t0");
    scrolls.mockClear();
    await user.keyboard("j");
    expect(focusedRow()).toBe("t1");
    expect(shutOf(view, "t1")).toBe(false);
    expect(scrolls.mock.calls.map(([, down]) => (down as number) > 300)).toEqual([true]);
  } finally {
    placed.mockRestore();
    scrolls.mockRestore();
    head.removeProperty("--issue-identity-height");
    view.unmount();
  }
});

test("a pull request with no time at all keeps its link at now, and draws no wait", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("t1", {
        outputs: [pullRequest(7, { opened_at: null })],
        runs: [timelineRun("implement", -1, null)],
      }),
    ])
  );
  try {
    const row = rowOf(view, "t1");
    expect(row.querySelector("a[href]")?.textContent).toBe("#7 Change 7, waits for a first review");
    expect(row.querySelector(".border-page-decision")).toBeNull();
    expect(row.querySelector(".bg-page-decision")).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("a merged pull request whose merge time is missing is called merged", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("t1", {
        outputs: [
          pullRequest(5, {
            first_review_at: hoursFromNow(-2),
            merged_at: null,
            opened_at: hoursFromNow(-3),
            state: "merged",
          }),
        ],
      }),
    ])
  );
  try {
    expect(rowOf(view, "t1").querySelector("a[href]")?.textContent).toBe("#5 Change 5, merged");
  } finally {
    view.unmount();
  }
});

test("a claim plan's task draws each step from its own start to its own end, with no run and no role, and a step marked done with no start as a point at its end", () => {
  const step = (
    number: number,
    name: string,
    state: "not started" | "running" | "done" | "dropped",
    from: number | null,
    to: number | null
  ) => ({
    ended_at: to === null ? null : hoursFromNow(to),
    name,
    started_at: from === null ? null : hoursFromNow(from),
    state,
    step: number,
  });
  const view = renderTimeline(
    timelineRead([
      timelineTask("claim/build", {
        claim: {
          started_at: hoursFromNow(-5),
          state: "under_way",
          steps: [
            step(1, "Try", "dropped", -5, -4),
            step(2, "Write", "done", -3, -2),
            step(3, "Record", "done", null, -2),
            step(4, "Check", "running", -1, null),
            step(5, "Ship", "not started", null, null),
            step(6, "Tidy", "done", -4, null),
          ],
          task_id: "build",
        },
        label: "build",
      }),
    ])
  );
  try {
    const row = rowOf(view, "claim/build");
    expect(row.querySelectorAll("[data-timeline-run]")).toHaveLength(0);
    const marks = [...row.querySelectorAll<HTMLElement>("[data-timeline-claim-step]")];
    expect(
      marks.map((mark) => [mark.dataset.timelineClaimStep, mark.getAttribute("aria-label")])
    ).toEqual([
      ["1", `Try 1h, started ${when(-5)}, ended ${when(-4)}, dropped`],
      ["2", `Write 1h, started ${when(-3)}, ended ${when(-2)}`],
      ["3", `Record, done ${when(-2)}, start not known`],
      ["4", `Check 1h, started ${when(-1)}, still running`],
      ["6", `Tidy, started ${when(-4)}, done, end not known`],
    ]);
    const widths = marks.map((mark) => Number.parseFloat(mark.parentElement?.style.width ?? ""));
    expect(widths.map((width) => width > 0)).toEqual([true, true, false, true, false]);
    expect(widths[2]).toBe(0);
    const roleLooks = Object.values(ROLE_LOOK).map((look) => look.split(" ")[0] ?? look);
    expect(
      marks.map((mark) => [
        mark.className.includes(CLAIM_DROPPED_LOOK),
        mark.className.includes(CLAIM_STEP_LOOK),
        roleLooks.some((look) => mark.classList.contains(look)),
      ])
    ).toEqual([
      [true, false, false],
      [false, true, false],
      [false, true, false],
      [false, true, false],
      [false, true, false],
    ]);
  } finally {
    view.unmount();
  }
});

test("two runs of one task at the same time each keep a lane of the row's height, and each names itself on hover and on focus", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([
      timelineTask("t1", {
        runs: [timelineRun("implement", -2, 0), timelineRun("review", -2, 0)],
      }),
    ])
  );
  try {
    const runs = [...rowOf(view, "t1").querySelectorAll<HTMLElement>("[data-timeline-run]")];
    const names = [
      `Implement 2h, started ${when(-2)}, ended ${when(0)}, passed`,
      `Review 2h, started ${when(-2)}, ended ${when(0)}, passed`,
    ];
    expect(runs.map((run) => [run.getAttribute("aria-label"), run.title, run.tabIndex])).toEqual(
      names.map((name) => [name, name, -1])
    );
    expect(
      runs.map((run) => [run.parentElement?.style.marginTop, run.parentElement?.style.height])
    ).toEqual([
      ["0px", "5px"],
      ["5px", "5px"],
    ]);
    expect(
      runs.map((run) => run.parentElement?.querySelector("[data-timeline-run-name]")?.textContent)
    ).toEqual(names);
    await user.tab();
    await user.keyboard("f");
    expect(document.activeElement).toBe(runs[0] ?? null);
    await user.keyboard("f");
    expect(document.activeElement).toBe(runs[1] ?? null);
  } finally {
    view.unmount();
  }
});

test("only the chain that makes the issue late is red, with its dates and an entry in the key; another bar past the due date keeps the still expected look", () => {
  const view = renderTimeline(
    timelineRead(
      [
        timelineTask("d1", {
          done_at: hoursFromNow(-8),
          runs: [timelineRun("implement", -10, -8)],
        }),
        timelineTask("d2", { done_at: hoursFromNow(-7), runs: [timelineRun("implement", -9, -7)] }),
        timelineTask("t1", { estimate_minutes: 48 * 60 }),
        timelineTask("t3", { estimate_minutes: 24 * 60 }),
      ],
      { due_date: "2026-11-25" }
    )
  );
  try {
    const bar = (key: string) => rowOf(view, key).querySelector<HTMLElement>("[data-plan-bar]");
    const said = (key: string) =>
      rowOf(view, key).querySelector("[data-timeline-track] > .sr-only")?.textContent;
    expect(bar("t1")?.hasAttribute("data-plan-late")).toBe(true);
    expect(said("t1")).toBe("Still expected, 48h, makes the issue late");
    expect(rowOf(view, "t1").querySelector(".text-page-failed")?.textContent).toBe(
      `by ${day(TIMELINE_NOW + 48 * HOUR)}`
    );
    expect(bar("t3")?.hasAttribute("data-plan-late")).toBe(false);
    expect(said("t3")).toBe("Still expected, 24h");
    expect(rowOf(view, "t3").querySelector(".text-page-failed")).toBeNull();
    expect(view.container.querySelector("[data-timeline-key]")?.textContent).toContain(
      TIMELINE_WORDS.makes_late_key
    );
  } finally {
    view.unmount();
  }
});

test("a forecast that ends by the due date draws nothing red", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { estimate_minutes: 60 })], { due_date: "2026-11-27" })
  );
  try {
    expect(rowOf(view, "t1").querySelector("[data-plan-bar]")).not.toBeNull();
    expect(view.container.querySelector("[data-plan-late]")).toBeNull();
    expect(rowOf(view, "t1").querySelector(".text-page-failed")).toBeNull();
    expect(view.container.querySelector("[data-timeline-key]")?.textContent).not.toContain(
      TIMELINE_WORDS.makes_late_key
    );
  } finally {
    view.unmount();
  }
});

test("a task with no date names the task it waits for and why that one has none, its title cut to fit", () => {
  const long = "Rank the results by how often each word appears in a document";
  const view = renderTimeline(
    timelineRead([
      timelineTask("future", { label: "Future", needs: ["future"] }),
      timelineTask("lone", { estimate_minutes: null, label: "Lone", needs: ["lone"] }),
      timelineTask("a", { label: "Build", needs: ["b"] }),
      timelineTask("b", { label: "Check", needs: ["a"] }),
      timelineTask("after", { label: "After", needs: ["b"] }),
      timelineTask("rank", { estimate_minutes: null, label: long }),
      timelineTask("show", { label: "Show", needs: ["rank"] }),
      timelineTask("other", { estimate_minutes: null, in_plan: false, label: "Other work" }),
      timelineTask("then", { label: "Then", needs: ["other"] }),
      timelineTask("p", { estimate_minutes: null, label: "Pack", needs: ["q"] }),
      timelineTask("q", { label: "Quote", needs: ["p"] }),
    ])
  );
  try {
    const says = (key: string) =>
      rowOf(view, key).querySelector("[data-timeline-undated]")?.textContent;
    expect(["future", "lone", "a", "b", "after", "show", "then", "p", "q"].map(says)).toEqual([
      "no date: waits for itself",
      "no date: waits for itself",
      "no date: waits in a circle with Check",
      "no date: waits in a circle with Build",
      "no date: waits for Check, which waits in a circle",
      "no date: waits for Rank the results by how often each word…, which has no estimate",
      "no date: waits for Other work, which is not in the plan",
      "no date: waits in a circle with Quote",
      "no date: waits in a circle with Pack",
    ]);
    expect(rowOf(view, "lone").querySelector("[data-timeline-hours]")?.textContent).toBe(
      PLAN_WORDS.no_estimate
    );
    expect(view.container.querySelector('[aria-label^="Still expected"]')).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the agents strip says in one sentence the most agents at once, the number now and the hours its runs took", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("t1", {
        runs: [timelineRun("implement", -3, -1), timelineRun("test", -2, null)],
      }),
    ])
  );
  try {
    expect(
      view.container
        .querySelector('[data-plan-strip="agents"] [role=img]')
        ?.getAttribute("aria-label")
    ).toBe("Legion's agents: up to 2 at once, 1 now, 4h of running time in all.");
  } finally {
    view.unmount();
  }
});

test("an arrow goes to each task that waits, upward as well as downward", () => {
  const keys = ["a", "b", "c"];
  const rects = trackRects(keys);
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { needs: ["c"] }),
      timelineTask("b", { needs: ["a"] }),
      timelineTask("c", {}),
    ])
  );
  try {
    const d = linkPaths(view);
    const arrows = [...d.matchAll(/M[\d.]+ ([\d.]+)H[\d.]+V([\d.]+)/g)].map(([, from, to]) =>
      Number(to) > Number(from) ? "down" : "up"
    );
    expect(arrows.sort()).toEqual(["down", "up"]);
  } finally {
    view.unmount();
    rects.mockRestore();
  }
});

test("one arrow runs from the bar of the need that ends last into the start of the waiting task's bar, with one tip, and a task with no bar gets none", () => {
  const keys = ["a", "b", "c", "d"];
  const rects = trackRects(keys);
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { estimate_minutes: 60 }),
      timelineTask("b", { estimate_minutes: 120 }),
      timelineTask("c", { needs: ["a", "b"] }),
      timelineTask("d", { estimate_minutes: null, needs: ["a"] }),
    ])
  );
  try {
    const d = linkPaths(view);
    const lines = [...d.matchAll(/M(-?\d+) (-?\d+)H(-?\d+)V(-?\d+)/g)].map(([, ...xy]) =>
      xy.map(Number)
    );
    const tips = [...d.matchAll(/M(-?\d+) (-?\d+)L(-?\d+) (-?\d+)L/g)].map(([, , , x, y]) => [
      Number(x),
      Number(y),
    ]);
    const bar = (key: string) => rowOf(view, key).querySelector<HTMLElement>("[data-plan-bar]");
    const start = Math.round(300 + 10 * percentOf(bar("c")?.style.left ?? "") + 4);
    const ends = ["a", "b"].map((key) => {
      const need = bar(key)?.style;
      return Math.round(300 + 10 * (percentOf(need?.left ?? "") + percentOf(need?.width ?? "")));
    });
    expect(ends[0]).toBeLessThan(ends[1] ?? 0);
    expect(bar("d")).toBeNull();
    expect(lines).toEqual([[ends[1], 169, start, 213]]);
    expect(tips).toEqual([[start, 213]]);
  } finally {
    view.unmount();
    rects.mockRestore();
  }
});

test("a closed issue reopened in an open page reads its hours from Dispatch's time at once, not at the next minute", async () => {
  await onFakeClock(async () => {
    setSystemTime(TIMELINE_NOW);
    noteDispatchTime(TIMELINE_NOW);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const read = timelineRead(
      [timelineTask("t1", { runs: [timelineRun("implement", -1, null)] })],
      { closed_at: hoursFromNow(0) }
    );
    const view = renderTimeline(read, {}, client);
    try {
      const name = () =>
        rowOf(view, "t1")
          .querySelector('[role="img"][aria-label^="Implement"]')
          ?.getAttribute("aria-label");
      expect(name()).toBe(`Implement 1h, started ${when(-1)}`);
      await jump(HOUR);
      act(() => {
        client.setQueryData(issueTimelineQuery(TIMELINE_KEY).queryKey, {
          ...read,
          closed_at: null,
        });
      });
      expect(name()).toBe(`Implement 2h, started ${when(-1)}, still running`);
    } finally {
      view.unmount();
    }
  });
});

test("a run's name on focus stays inside its track, whichever side of the run it starts on", async () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -3, -2)] })])
  );
  const rects = spyOn(Element.prototype, "getBoundingClientRect");
  try {
    const run = rowOf(view, "t1").querySelector<HTMLElement>("[data-timeline-run]");
    const label = run?.parentElement?.querySelector<HTMLElement>("[data-timeline-run-name]");
    if (run === null || run === undefined || label === null || label === undefined) {
      throw new Error("the row draws no run with a name");
    }
    const placed = (x: number, width: number) => {
      rects.mockImplementation(function (this: Element) {
        return this === label
          ? DOMRect.fromRect({ height: 12, width, x, y: 0 })
          : DOMRect.fromRect({ height: 40, width: 370, x: 10, y: 0 });
      });
      act(() => run.blur());
      act(() => run.focus());
      return [label.style.transform, label.style.maxWidth];
    };
    expect(placed(-117, 330)).toEqual(["translateX(127px)", "370px"]);
    expect(placed(210, 330)).toEqual(["translateX(-160px)", "370px"]);
    expect(placed(40, 200)).toEqual(["", "370px"]);
  } finally {
    rects.mockRestore();
    view.unmount();
  }
});

test("a task that has not started names what it waits for on every width: the need it starts after, and how many more", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { estimate_minutes: 60, label: "Index" }),
      timelineTask("b", {
        estimate_minutes: 120,
        label: "Rank the results by how often each word appears in a document",
      }),
      timelineTask("c", { label: "Show", needs: ["a", "b"] }),
      timelineTask("d", {
        label: "Cache",
        needs: ["a"],
        runs: [timelineRun("implement", -1, null)],
      }),
      timelineTask("e", { done_at: hoursFromNow(-2), label: "Done before" }),
      timelineTask("f", { label: "After done", needs: ["e"] }),
      timelineTask("g", { label: "After index", needs: ["a"] }),
    ])
  );
  try {
    const waits = (key: string) => rowOf(view, key).querySelector("[data-timeline-waits]");
    expect(["c", "d", "f", "g"].map((key) => waits(key)?.textContent ?? null)).toEqual([
      "waits for Rank the results by how often each word… and 1 more",
      null,
      null,
      "waits for Index",
    ]);
    expect(waits("c")?.className).not.toMatch(/hidden/);
  } finally {
    view.unmount();
  }
});

test("a pull request with no dates to draw keeps its link in the row's words", () => {
  const url = (number: number) => `https://github.com/example/repo/pull/${number}`;
  const view = renderTimeline(
    timelineRead(
      [
        timelineTask("t1", {
          outputs: [
            pullRequest(5, { opened_at: null }),
            pullRequest(6, { opened_at: null, state: "merged" }),
            pullRequest(7, { closed_at: hoursFromNow(-1), opened_at: null, state: "closed" }),
          ],
        }),
      ],
      { outputs: [pullRequest(8, { opened_at: null, state: "merged" })] }
    )
  );
  try {
    const worded = (root: Element | null) =>
      [...(root?.querySelectorAll("[data-timeline-links] a[href]") ?? [])].map((link) => [
        link.textContent,
        link.getAttribute("href"),
      ]);
    expect(worded(rowOf(view, "t1"))).toEqual([
      ["#6 Change 6, merged", url(6)],
      ["#7 Change 7, closed", url(7)],
    ]);
    expect(
      [...rowOf(view, "t1").querySelectorAll("[data-timeline-track] a[href]")].map(
        (link) => link.textContent
      )
    ).toEqual(["#5 Change 5, waits for a first review"]);
    expect(worded(view.container.querySelector("[data-timeline-outputs]"))).toEqual([
      ["#8 Change 8, merged", url(8)],
    ]);
  } finally {
    view.unmount();
  }
});

test("a task's name is the first sentence of its line as plain words, in its row and the words of the tasks that wait for it, with the whole line as its title", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", {
        estimate_minutes: 60,
        label: "Wire **the** [harness](https://example.com/harness) up with `make`",
      }),
      timelineTask("b", { label: "Read the rows", needs: ["a"] }),
      timelineTask("c", { estimate_minutes: null, label: "_Sketch_ the notes" }),
      timelineTask("d", { label: "Send the notes", needs: ["c"] }),
      timelineTask("e", {
        label:
          'Task 3. Build the **seL4** image, e.g. for QEMU. Read "Rules for every part" first.',
      }),
      timelineTask("f", { label: "Fix v1.2 parsing! Then ship" }),
    ])
  );
  try {
    const name = (key: string) => rowOf(view, key).querySelector<HTMLElement>("[data-author-text]");
    expect(["a", "b", "c", "d", "e", "f"].map((key) => name(key)?.textContent)).toEqual([
      "Wire the harness up with make",
      "Read the rows",
      "Sketch the notes",
      "Send the notes",
      "Task 3. Build the seL4 image, e.g. for QEMU.",
      "Fix v1.2 parsing!",
    ]);
    expect(name("e")?.title).toBe(
      'Task 3. Build the seL4 image, e.g. for QEMU. Read "Rules for every part" first.'
    );
    expect(name("a")?.title).toBe("Wire the harness up with make");
    expect(rowOf(view, "b").querySelector("[data-timeline-waits]")?.textContent).toBe(
      TIMELINE_WORDS.waits_for("Wire the harness up with make", 0)
    );
    expect(rowOf(view, "d").textContent).toContain(
      TIMELINE_WORDS.no_date_estimate("Sketch the notes")
    );
    expect(view.container.querySelector("[data-timeline]")?.textContent).not.toMatch(
      /[*_`[\]]|https:/
    );
  } finally {
    view.unmount();
  }
});

test("one line under the switches says when the issue is expected to finish, with no history one date that is late once past the due date, its late words never broken, and how many tasks have no estimate and how many have no date and are not counted, in one sentence", () => {
  const tasks = [
    timelineTask("a", { estimate_minutes: 30 * 60 }),
    timelineTask("b", { estimate_minutes: 24 * 60, needs: ["a"] }),
    timelineTask("c", { estimate_minutes: null }),
    timelineTask("d", { done_at: hoursFromNow(-1), estimate_minutes: null }),
    timelineTask("x", { estimate_minutes: null, in_plan: false }),
  ];
  const end = TIMELINE_NOW + 54 * HOUR;
  const lineOf = (read: IssueTimeline) => {
    const view = renderTimeline(read);
    try {
      const line = view.container.querySelector("[data-timeline-finish]");
      const lines = line?.parentElement;
      const next = lines?.nextElementSibling;
      const seen = line?.cloneNode(true) as Element | undefined;
      for (const hidden of seen?.querySelectorAll(".sr-only") ?? []) hidden.remove();
      return {
        late: line?.querySelector(".text-page-failed")?.textContent ?? null,
        unbroken:
          line?.querySelector(".text-page-failed")?.classList.contains("inline-block") ?? null,
        place: [
          lines?.previousElementSibling?.querySelector('[role="group"], button') !== null &&
            (lines?.firstElementChild?.hasAttribute("data-timeline-counts") ?? false),
          (next?.querySelector("[data-timeline-key-button]") ?? null) !== null &&
            (next?.nextElementSibling?.hasAttribute("data-timeline-key") ?? false),
        ],
        words: seen?.textContent ?? null,
      };
    } finally {
      view.unmount();
    }
  };
  const dueDay = (at: number) => new Date(at).toLocaleDateString("en-CA");
  const before = day(end - 2 * 24 * HOUR);
  expect(lineOf(timelineRead(tasks, { due_date: dueDay(end - 2 * 24 * HOUR) }))).toEqual({
    late: TIMELINE_WORDS.finish_late(before),
    place: [true, true],
    unbroken: true,
    words: `${TIMELINE_WORDS.finish(day(end))}. ${TIMELINE_WORDS.finish_late(before)} ${TIMELINE_WORDS.finish_uncounted(1, 0)}`,
  });
  expect(lineOf(timelineRead(tasks, { due_date: dueDay(end) }))).toMatchObject({
    late: null,
    words: `${TIMELINE_WORDS.finish(day(end))}. ${TIMELINE_WORDS.finish_uncounted(1, 0)}`,
  });
  expect(lineOf(timelineRead(tasks.slice(0, 2))).words).toBe(`${TIMELINE_WORDS.finish(day(end))}.`);
  expect(lineOf(timelineRead([tasks[2] ?? timelineTask("c")])).words).toBeNull();
  expect(lineOf(timelineRead(tasks, { closed_at: hoursFromNow(0) })).words).toBeNull();
  const blocked = [
    childTask("CHILD-2", "t1"),
    timelineTask("e", { estimate_minutes: 60, needs: ["CHILD-2/t1"] }),
  ];
  expect(lineOf(timelineRead([...tasks.slice(0, 2), ...blocked])).words).toBe(
    `${TIMELINE_WORDS.finish(day(end))}. 1 task has no date and is not counted.`
  );
  expect(
    lineOf(timelineRead([...tasks, ...blocked], { due_date: dueDay(end - 2 * 24 * HOUR) }))
  ).toMatchObject({
    late: TIMELINE_WORDS.finish_late(before),
    words: `${TIMELINE_WORDS.finish(day(end))}. ${TIMELINE_WORDS.finish_late(before)} 1 task has no estimate, and 1 task has no date and is not counted.`,
  });
  expect(TIMELINE_WORDS.finish_uncounted(2, 0)).toBe("2 tasks have no estimate.");
  expect(TIMELINE_WORDS.finish_uncounted(0, 3)).toBe("3 tasks have no date and are not counted.");
  expect(TIMELINE_WORDS.finish_uncounted(2, 2)).toBe(
    "2 tasks have no estimate, and 2 tasks have no date and are not counted."
  );
});

test("with history the finish gives the range its quartiles make, may be late in the normal colours while the due date falls inside it, and is late and red only once the early end is past it", () => {
  const ratio = { median: 1, project: "CORE", q25: 0.5, q75: 2, tasks: 18 };
  const dueDay = (at: number) => new Date(at).toLocaleDateString("en-CA");
  const working = (estimate: number) =>
    timelineTask("a", {
      estimate_minutes: estimate * 60,
      runs: [timelineRun("implement", -1, null)],
    });
  const seen = (extra: Partial<IssueTimeline>, estimate = 30) =>
    withHeadWidth(1000, () => {
      const view = renderTimeline(
        timelineRead([working(estimate)], { estimate_ratio: ratio, ...extra })
      );
      try {
        const line = view.container.querySelector("[data-timeline-finish]");
        const lines = [...view.container.querySelectorAll("[data-plan-finish-line]")];
        const label = headMark(view, "finish");
        return {
          bars: view.container.querySelectorAll(`.${LATE_LOOK.split(" ")[0]}`).length > 0,
          detail:
            view.container.querySelector("[data-timeline-finish-detail]")?.textContent ?? null,
          key: view.container.querySelector("[data-timeline-key]")?.textContent ?? "",
          label: label?.textContent ?? null,
          red: [
            line?.querySelector(".text-page-failed")?.textContent ?? null,
            lines.length > 0 && lines.every((one) => one.classList.contains("border-page-failed")),
            label?.classList.contains("text-page-failed") ?? null,
            rowOf(view, "a").querySelector("[data-timeline-facts] .text-page-failed") !== null,
          ],
          words: line?.textContent ?? null,
        };
      } finally {
        view.unmount();
      }
    });
  const early = TIMELINE_NOW + 14 * HOUR;
  const middle = TIMELINE_NOW + 29 * HOUR;
  const last = TIMELINE_NOW + 59 * HOUR;
  expect([early, middle, last].map((at) => new Date(at).toISOString().slice(5, 10))).toEqual([
    "11-25",
    "11-26",
    "11-27",
  ]);
  const about = `${TIMELINE_WORDS.finish(day(middle))} (${days(early, last)}).`;
  const calm = [null, false, false, false];
  expect(seen({})).toMatchObject({
    bars: false,
    detail: `${TIMELINE_WORDS.finish_history("CORE", 1, TIMELINE_WORDS.finish_range(18, 0.5, 2))} ${TIMELINE_WORDS.finish_range_dates} ${TIMELINE_WORDS.finish_at_once(1)}`,
    label: TIMELINE_WORDS.finish_edge(day(middle)),
    red: calm,
    words: about,
  });
  const inside = seen({ due_date: dueDay(middle) });
  expect(inside).toMatchObject({
    bars: false,
    red: calm,
    words: `${about} ${TIMELINE_WORDS.finish_may_be_late(day(middle))}`,
  });
  expect(inside.key).not.toContain(TIMELINE_WORDS.makes_late_key);
  expect(seen({ due_date: dueDay(early) })).toMatchObject({
    red: calm,
    words: `${about} ${TIMELINE_WORDS.finish_may_be_late(day(early))}`,
  });
  expect(seen({ due_date: dueDay(last) })).toMatchObject({ red: calm, words: about });
  const beforeMiddle = seen({ due_date: dueDay(early) }, 31);
  expect(beforeMiddle).toMatchObject({
    bars: false,
    red: calm,
    words: `${about} ${TIMELINE_WORDS.finish_may_be_late(day(early))}`,
  });
  expect(beforeMiddle.key).not.toContain(TIMELINE_WORDS.makes_late_key);
  const past = seen({ due_date: dueDay(early - 24 * HOUR) });
  expect(past).toMatchObject({
    bars: true,
    red: [TIMELINE_WORDS.finish_late(day(early - 24 * HOUR)), true, true, true],
    words: `${about} ${TIMELINE_WORDS.finish_late(day(early - 24 * HOUR))}`,
  });
  expect(past.key).toContain(TIMELINE_WORDS.makes_late_key);
  const short = seen({ due_date: dueDay(TIMELINE_NOW - 24 * HOUR) }, 2);
  expect(short.words).toBe(
    `${TIMELINE_WORDS.finish(day(TIMELINE_NOW + HOUR))}. ${TIMELINE_WORDS.finish_late(day(TIMELINE_NOW - 24 * HOUR))}`
  );
  expect(short.detail).not.toContain(TIMELINE_WORDS.finish_range_dates);
});

test("arrows drawn on Dispatch's clock settle in one drawing while the clock runs between renders", () => {
  noteDispatchTime(TIMELINE_NOW);
  const rects = trackRects(["a", "b"]);
  let view: RenderResult | undefined;
  try {
    view = renderTimeline(
      timelineRead(
        [
          timelineTask("a", { runs: [timelineRun("implement", -40, -39)] }),
          timelineTask("b", { needs: ["a"] }),
        ],
        { due_date: "2026-11-28" }
      )
    );
    expect(linkPaths(view)).toMatch(/^M/);
  } finally {
    view?.unmount();
    rects.mockRestore();
  }
});

const SURFACES = new Set(["page-paper", "page-mark", "page-hair", "page-line", "page-step-tint"]);

function pageColorsOf(root: Element): { marks: Set<string>; words: Set<string>; faded: string[] } {
  const marks = new Set<string>();
  const words = new Set<string>();
  const faded: string[] = [];
  for (const element of [root, ...root.querySelectorAll("*")]) {
    for (const name of element.getAttribute("class")?.split(/\s+/) ?? []) {
      if (/(^|:)opacity-/.test(name)) faded.push(name);
      const color = /^(?:[a-z-]+:)?(bg|border(?:-[a-z])?|stroke|text)-(page-[a-z-]+)$/.exec(name);
      if (color === null || color[2] === undefined) continue;
      if (color[1] === "text" && !(element instanceof SVGElement)) words.add(color[2]);
      else if (!SURFACES.has(color[2])) marks.add(color[2]);
    }
  }
  return { faded, marks, words };
}

test("every mark of the timeline stands out at 3:1 and its words at 4.5:1 on the page in both themes, rows with nothing new among them", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead(
      [
        timelineTask("a", {
          done_at: hoursFromNow(-40),
          outputs: [
            pullRequest(3, {
              first_review_at: hoursFromNow(-42),
              merged_at: hoursFromNow(-41),
              opened_at: hoursFromNow(-43),
              state: "merged",
            }),
            timelineDocument("a.md", -42),
          ],
          runs: [
            timelineRun("plan", -50, -49),
            timelineRun("implement", -49, -45, { result: "stopped" }),
            timelineRun("test", -45, -44, { result: "failed" }),
            timelineRun("review", -44, -43),
            timelineRun("accept", -43, -42),
            timelineRun("merge", -42, -41),
          ],
        }),
        timelineTask("b", {
          estimate_minutes: 60,
          outputs: [pullRequest(4)],
          runs: [timelineRun("implement", -3, null)],
        }),
        timelineTask("c", { estimate_minutes: 48 * 60, needs: ["b"] }),
      ],
      { due_date: "2026-11-25" }
    )
  );
  try {
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.since.day }));
    expect(rowOf(view, "a").hasAttribute("data-timeline-quiet")).toBe(true);
    const chart = view.container.querySelector("[data-timeline]");
    if (chart === null) throw new Error("the timeline draws no chart");
    const { faded, marks, words } = pageColorsOf(chart);
    expect(faded).toEqual([]);
    expect(
      [...marks]
        .filter((name) => ["page-quiet", "page-question", "page-failed"].includes(name))
        .sort()
    ).toEqual(["page-failed", "page-question", "page-quiet"]);
    expect(words.has("page-quiet")).toBe(true);
    const low = (names: Set<string>, least: number) =>
      [...names].flatMap((name) => {
        const color = PAGE_COLORS[name as keyof typeof PAGE_COLORS];
        if (color === undefined) return [`${name}: no such page colour`];
        const paper = PAGE_COLORS["page-paper"];
        return (["light", "dark"] as const).flatMap((theme) => {
          const ratio = contrastRatio(color[theme].oklch, paper[theme].oklch);
          return ratio >= least ? [] : [`${name} ${theme} ${ratio.toFixed(2)}`];
        });
      });
    expect([...low(marks, 3), ...low(words, 4.5)]).toEqual([]);
  } finally {
    view.unmount();
  }
});

const RATIO = { median: 3.3, project: "CORE", q25: 2, q75: 5, tasks: 40 };

test("expected hours scale the written estimate by the project's history, and the row says where they come from", () => {
  const tasks = [
    timelineTask("a", {
      estimate_minutes: 600,
      runs: [timelineRun("implement", -14, null)],
    }),
    timelineTask("b", { estimate_minutes: 60, needs: ["a"] }),
  ];
  const hoursOf = (read: IssueTimeline, key: string) => {
    const view = renderTimeline(read);
    try {
      const hours = rowOf(view, key).querySelector("[data-timeline-hours]");
      return {
        detail: detailLines(rowOf(view, key)),
        title: hours?.getAttribute("title") ?? null,
        words: hours?.textContent ?? null,
      };
    } finally {
      view.unmount();
    }
  };
  expect(hoursOf(timelineRead(tasks, { estimate_ratio: RATIO }), "a")).toEqual({
    detail: [
      "The agent's estimate of the work: 10h. With reviews, repairs and waits, CORE tasks take 3.3 times that.",
      "1 agent",
    ],
    title:
      "The agent's estimate of the work: 10h. With reviews, repairs and waits, CORE tasks take 3.3 times that.",
    words: "14h of 33h expected",
  });
  expect(hoursOf(timelineRead(tasks, { estimate_ratio: null }), "a")).toMatchObject({
    title: "The agent's estimate of the work: 10h.",
    words: "14h of 10h expected",
  });
  expect(hoursOf(timelineRead(tasks, { estimate_ratio: RATIO }), "b").words).toBe("3.3h expected");
});

test("the finish line opens, by pointer or by keyboard, where its hours come from, how far the history spreads and how many tasks it lets run at once", async () => {
  const user = userEvent.setup();
  const tasks = [
    timelineTask("a", { runs: [timelineRun("implement", -2, null)] }),
    timelineTask("b", { runs: [timelineRun("test", -1, null)] }),
    timelineTask("c", { needs: ["a"] }),
  ];
  const detailOf = async (read: IssueTimeline, keyboard: boolean) => {
    const view = renderTimeline(read);
    try {
      const button = view.container.querySelector<HTMLElement>("[data-timeline-finish-button]");
      const detail = view.container.querySelector("[data-timeline-finish-detail]");
      const state = () => [button?.getAttribute("aria-expanded"), detail?.hasAttribute("hidden")];
      const before = [...state(), button?.getAttribute("aria-controls") === detail?.id];
      if (keyboard) {
        act(() => button?.focus());
        await user.keyboard("{Enter}");
      } else if (button !== null) await user.click(button);
      return { after: state(), before, words: detail?.textContent ?? null };
    } finally {
      view.unmount();
    }
  };
  expect(await detailOf(timelineRead(tasks, { estimate_ratio: RATIO }), false)).toEqual({
    after: ["true", false],
    before: ["false", true, true],
    words:
      "With reviews, repairs and waits, CORE tasks take 3.3 times the agent's estimate (40 finished tasks; half of them took 2 to 5 times). The dates in brackets use this range. At most 2 tasks at once, as so far.",
  });
  expect(await detailOf(timelineRead([timelineTask("a")]), true)).toEqual({
    after: ["true", false],
    before: ["false", true, true],
    words: "Hours as the agents wrote them, no history yet. One task at a time.",
  });
});

test("a line above the finish counts the tasks finished, started and not started, leaving out a count of none", () => {
  const countsOf = (read: IssueTimeline) => {
    const view = renderTimeline(read);
    try {
      return view.container.querySelector("[data-timeline-counts]")?.textContent ?? null;
    } finally {
      view.unmount();
    }
  };
  expect(
    countsOf(
      timelineRead([
        timelineTask("a", { done_at: hoursFromNow(-2) }),
        timelineTask("b", { runs: [timelineRun("implement", -1, null)] }),
        timelineTask("c", { runs: [timelineRun("plan", -3, -2)] }),
        timelineTask("d", { estimate_minutes: null, needs: ["d"] }),
        timelineTask("x", { in_plan: false, runs: [timelineRun("review", -1, null)] }),
      ])
    )
  ).toBe("1 finished, 2 started, 2 not started.");
  expect(countsOf(timelineRead([timelineTask("a", { done_at: hoursFromNow(-2) })]))).toBe(
    "1 finished."
  );
  expect(countsOf(timelineRead([], { outputs: [timelineDocument("a.md", -2)] }))).toBeNull();
  expect(TIMELINE_WORDS.counts(0, 5, 0)).toBe("5 started.");
});

test("a task whose only runs are planning has not started, and a quiet task says how many days nothing ran", async () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { runs: [timelineRun("plan", -30, -29)] }),
      timelineTask("b", {
        runs: [timelineRun("plan", -500, -499), timelineRun("implement", -400, -384)],
      }),
      timelineTask("c", { runs: [timelineRun("implement", -20, -19)] }),
    ])
  );
  try {
    await userEvent.setup().click(view.getByRole("button", { name: TIMELINE_WORDS.zooms.all }));
    expect(
      ["a", "b", "c"].map((key) => [
        rowOf(view, key).querySelector(".sr-only")?.textContent,
        rowOf(view, key).querySelector("[data-timeline-idle]")?.textContent ?? null,
        rowOf(view, key).querySelectorAll(`[aria-label="${TIMELINE_WORDS.no_step}"]`).length,
      ])
    ).toEqual([
      ["Not started: ", null, 0],
      ["Under way: ", "nothing for 16 days", 1],
      ["Under way: ", null, 1],
    ]);
    expect(["a", "b"].map((key) => detailLines(rowOf(view, key)).at(-1))).toEqual([
      "The agent's estimate of the work: 1h.",
      "2 agents",
    ]);
    const line = rowOf(view, "b").querySelector<HTMLElement>(
      `[aria-label="${TIMELINE_WORDS.no_step}"]`
    );
    const implement = rowOf(view, "b").querySelector<HTMLElement>('[aria-label^="Implement"]');
    const shape = implement?.parentElement?.style;
    expect(shape?.left).toMatch(/%$/);
    expect(
      Math.abs(
        percentOf(line?.style.left ?? "") -
          percentOf(shape?.left ?? "") -
          percentOf(shape?.width ?? "")
      )
    ).toBeLessThan(1e-6);
  } finally {
    view.unmount();
  }
});

test("an open run whose session is unknown is an agent at work, counted by its agent's name", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", {
        runs: [
          timelineRun("implement", -2, null, { agent: "builder", session_id: "" }),
          timelineRun("test", -1, null, { agent: "checker", session_id: "" }),
        ],
      }),
    ])
  );
  try {
    expect(rowOf(view, "a").textContent).toContain("2 agents");
    expect(view.container.querySelector("[data-timeline-agents]")?.textContent).toContain(
      `${TIMELINE_WORDS.agents}2 now`
    );
  } finally {
    view.unmount();
  }
});

test("a failed step that does not send the task back says failed in its name", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", {
        runs: [
          timelineRun("implement", -5, -4, { result: "failed" }),
          timelineRun("accept", -3, -2, { result: "failed" }),
          timelineRun("review", -2, -1, { result: "failed" }),
        ],
      }),
    ])
  );
  try {
    expect(
      [...rowOf(view, "a").querySelectorAll("[data-timeline-run]")].map((mark) =>
        mark.getAttribute("aria-label")
      )
    ).toEqual([
      `Implement 1h, started ${when(-5)}, ended ${when(-4)}, failed`,
      `Accept 1h, started ${when(-3)}, ended ${when(-2)}, failed`,
      `Review 1h, started ${when(-2)}, ended ${when(-1)}, sent back`,
    ]);
    expect(rowOf(view, "a").querySelector("[data-timeline-sign]")?.textContent).toBe(
      "sent back 1×"
    );
  } finally {
    view.unmount();
  }
});

test("a waiting task names every need it waits for, one to a line, on hover and in its detail, which opens on the reader's press or key and not on a focus the code sets", async () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { label: "Write the parser." }),
      timelineTask("b", { done_at: hoursFromNow(-1), label: "Pick the format." }),
      timelineTask("c", { label: "Check the input." }),
      timelineTask("d", { label: "Ship it. Then tell people.", needs: ["a", "b", "c"] }),
    ])
  );
  try {
    await waitFor(() =>
      expect(rowOf(view, "d").querySelector("[title]")?.getAttribute("title")).toBe(
        "Ship it. Then tell people.\nWaits for:\nWrite the parser\nCheck the input"
      )
    );
    const detail = rowOf(view, "d").querySelector("[data-timeline-detail]");
    expect([...(detail?.querySelectorAll("li") ?? [])].map((need) => need.textContent)).toEqual([
      "Write the parser",
      "Check the input",
    ]);
    expect(detailLines(rowOf(view, "d"))).toEqual([
      "Waits for:",
      "The agent's estimate of the work: 1h.",
    ]);
    expect(rowOf(view, "d").querySelector("[data-timeline-waits]")?.textContent).toBe(
      `${TIMELINE_WORDS.waits_for("Check the input", 0)}${TIMELINE_WORDS.waits_for_more(1)}`
    );
    act(() => rowOf(view, "d").focus());
    expect(shutOf(view, "d"), "a focus the code sets opens no detail").toBe(true);
    const user = userEvent.setup();
    await user.click(rowOf(view, "d").querySelector("[data-timeline-track]") ?? rowOf(view, "d"));
    expect(shutOf(view, "d"), "a press opens the row's detail").toBe(false);
    await user.keyboard("{ArrowUp}");
    expect(focusedRow()).toBe("c");
    expect([shutOf(view, "c"), shutOf(view, "d")], "a key moves the detail with the focus").toEqual(
      [false, true]
    );
    expect(rowOf(view, "a").querySelector("[title]")?.getAttribute("title")).toBe(
      "Write the parser."
    );
  } finally {
    view.unmount();
  }
});

test("a task the limit holds back says in its detail whose end lets it start", async () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { estimate_minutes: 60 }),
      timelineTask("b", { estimate_minutes: 60 }),
    ])
  );
  try {
    const detail = (key: string) =>
      rowOf(view, key).querySelector("[data-timeline-detail]")?.textContent ?? "";
    await waitFor(() => expect(detail("b")).toContain(TIMELINE_WORDS.starts_when("Task a", 1)));
    expect(detail("a")).not.toContain(TIMELINE_WORDS.starts_when("Task b", 1));
  } finally {
    view.unmount();
  }
});

test("pointing at a row or moving focus into it draws an arrow from each need it waits for", async () => {
  noteDispatchTime(TIMELINE_NOW);
  const rects = trackRects(["a", "b", "c"]);
  let view: RenderResult | undefined;
  try {
    view = renderTimeline(
      timelineRead([
        timelineTask("a", { estimate_minutes: 120 }),
        timelineTask("b", { estimate_minutes: 60 }),
        timelineTask("c", { needs: ["a", "b"] }),
      ])
    );
    const shown = view;
    const arrows = () => linkPaths(shown).match(/H/g)?.length ?? 0;
    expect(arrows()).toBe(1);
    const user = userEvent.setup();
    await user.hover(rowOf(shown, "c"));
    await waitFor(() => expect(arrows()).toBe(2));
    await user.unhover(rowOf(shown, "c"));
    await waitFor(() => expect(arrows()).toBe(1));
    act(() => rowOf(shown, "c").focus());
    await waitFor(() => expect(arrows()).toBe(2));
    act(() => rowOf(shown, "a").focus());
    await waitFor(() => expect(arrows()).toBe(1));
  } finally {
    view?.unmount();
    rects.mockRestore();
  }
});

test("a task that three or more open tasks wait for says how many, and a done one or one with fewer says nothing", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a"),
      timelineTask("b", { done_at: hoursFromNow(-1) }),
      timelineTask("c"),
      ...["w1", "w2", "w3"].map((key) => timelineTask(key, { needs: ["a", "b", "a"] })),
      timelineTask("w4", { done_at: hoursFromNow(-1), needs: ["a", "c"] }),
      timelineTask("w5", { needs: ["c"] }),
      timelineTask("w6", { needs: ["c"] }),
    ])
  );
  try {
    expect(
      ["a", "b", "c"].map(
        (key) => rowOf(view, key).querySelector("[data-timeline-waited]")?.textContent ?? null
      )
    ).toEqual(["3 tasks wait for this", null, null]);
  } finally {
    view.unmount();
  }
});

test("a waiting task says what it waits for without an estimate too, and once only where its missing date names the same task", async () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { label: "Write the parser." }),
      timelineTask("b", { estimate_minutes: null, label: "Pick the format." }),
      timelineTask("c", { estimate_minutes: null, label: "Check the input.", needs: ["a"] }),
      timelineTask("d", { label: "Ship it.", needs: ["b"] }),
      timelineTask("e", { label: "Tell people.", needs: ["b", "a"] }),
      timelineTask("f", {
        label: "Rest.",
        needs: ["a"],
        runs: [timelineRun("implement", -1, null)],
      }),
    ])
  );
  try {
    await waitFor(() => expect(rowOf(view, "a").textContent).toContain("Write the parser."));
    const says = (key: string) =>
      rowOf(view, key).querySelector("[data-timeline-waits]")?.textContent ?? null;
    expect(["c", "d", "e", "f"].map(says)).toEqual([
      "waits for Write the parser",
      null,
      null,
      null,
    ]);
    expect(
      ["d", "e"].map(
        (key) => rowOf(view, key).querySelector("[data-timeline-undated]")?.textContent ?? null
      )
    ).toEqual([
      TIMELINE_WORDS.no_date_estimate("Pick the format."),
      TIMELINE_WORDS.no_date_estimate("Pick the format."),
    ]);
  } finally {
    view.unmount();
  }
});

function withHeadWidth<T>(width: number, run: () => T): T {
  const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return DOMRect.fromRect({
      height: 24,
      width: this.hasAttribute("data-plan-track") ? width : 0,
      x: 0,
      y: 0,
    });
  });
  let held: T | undefined;
  try {
    held = run();
    return held;
  } finally {
    if (held instanceof Promise) void held.finally(() => rects.mockRestore());
    else rects.mockRestore();
  }
}

test("the finish is a line through every row and words on a line of their own in the head that end at it, red when late", () => {
  const dueDay = (at: number) => new Date(at).toLocaleDateString("en-CA");
  const chartOf = (read: IssueTimeline) => {
    const view = renderTimeline(read);
    try {
      const label = headMark(view, "finish");
      const lines = [
        ...view.container.querySelectorAll<HTMLElement>(
          "[data-plan-bar-row] [data-plan-finish-line]"
        ),
      ];
      return {
        ends:
          label !== null &&
          lines.every((line) => line.getAttribute("data-at") === label.getAttribute("data-at")),
        label: label?.textContent ?? null,
        lines: [
          lines.length > 1,
          new Set(lines.map((line) => line.getAttribute("data-at"))).size,
          lines.every((line) => line.classList.contains("border-page-failed")),
          lines.every((line) => line.classList.contains("border-page-step")),
        ],
        red: label?.classList.contains("text-page-failed") ?? null,
        words: view.container.querySelector("[data-timeline-finish]")?.textContent ?? null,
      };
    } finally {
      view.unmount();
    }
  };
  const working = (estimate: number) =>
    timelineTask("a", {
      estimate_minutes: estimate * 60,
      runs: [timelineRun("implement", -1, null)],
    });
  const rows = (estimate: number) => [working(estimate), timelineTask("b", { needs: ["a"] })];
  const far = TIMELINE_NOW + 30 * HOUR;
  expect(chartOf(timelineRead(rows(30)))).toEqual({
    ends: true,
    label: TIMELINE_WORDS.finish_edge(day(far)),
    lines: [true, 1, false, true],
    red: false,
    words: expect.stringContaining(TIMELINE_WORDS.finish(day(far))),
  });
  expect(chartOf(timelineRead(rows(30), { due_date: dueDay(TIMELINE_NOW) }))).toMatchObject({
    ends: true,
    lines: [true, 1, true, false],
    red: true,
  });
});

test("an arrow that would turn down within 5 pixels of the due, finish or now line turns 5 pixels right of it", () => {
  const rects = trackRects(["a", "b"]);
  let view: RenderResult | undefined;
  try {
    const due = new Date(TIMELINE_NOW).toLocaleDateString("en-CA");
    view = renderTimeline(
      timelineRead(
        [
          timelineTask("a", { estimate_minutes: 294 }),
          timelineTask("b", { estimate_minutes: 600, needs: ["a"] }),
        ],
        { due_date: due }
      )
    );
    const turns = [...linkPaths(view).matchAll(/H(-?\d+)/g)].map((turn) => Number(turn[1]));
    const dueLine = rowOf(view, "a").querySelector<HTMLElement>("[data-plan-due]");
    const dueX = 300 + 10 * axisPercent(Date.parse(dueLine?.getAttribute("data-at") ?? ""));
    const planned = rowOf(view, "b").querySelector<HTMLElement>("[data-plan-bar]");
    const startX = Math.round(300 + 10 * percentOf(planned?.style.left ?? "") + 4);
    expect(Math.abs(startX - dueX), "the arrow would turn on the due line").toBeLessThan(5);
    expect(turns).toHaveLength(1);
    expect(turns.every((turn) => turn - dueX >= 5)).toBe(true);
  } finally {
    view?.unmount();
    rects.mockRestore();
  }
});

test("an arrow leaves its bar at the bar's right end and goes down, and does not run back along the bar to a start before that end", () => {
  const rects = trackRects(["a", "b"]);
  let view: RenderResult | undefined;
  try {
    view = renderTimeline(
      timelineRead([
        timelineTask("a", {
          estimate_minutes: 20 * 60,
          runs: [timelineRun("implement", -2, null)],
        }),
        timelineTask("b", {
          estimate_minutes: 10 * 60,
          needs: ["a"],
          runs: [timelineRun("implement", -1, null)],
        }),
      ])
    );
    const path = /^M(\d+) (\d+)H(\d+)V/.exec(linkPaths(view));
    expect(path, linkPaths(view)).not.toBeNull();
    expect(Number(path?.[3])).toBeGreaterThan(Number(path?.[1]));
  } finally {
    view?.unmount();
    rects.mockRestore();
  }
});

test("a zoom that leaves the finish or the due date outside names each at that edge, and pressing a name opens All", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([timelineTask("a", { estimate_minutes: 20 * 24 * 60 })], {
      due_date: "2026-12-31",
    })
  );
  const edges = (shown: RenderResult) =>
    [...shown.container.querySelectorAll("[data-plan-head] [data-plan-edge]")].map((edge) => [
      edge.getAttribute("data-plan-edge"),
      edge.textContent,
    ]);
  try {
    expect(edges(view)).toEqual([]);
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.zooms.four_days }));
    const finish = TIMELINE_WORDS.finish_edge(day(TIMELINE_NOW + 20 * 24 * HOUR));
    expect(edges(view)).toEqual([
      ["right", `Due ${headDay("2026-12-31")} ›`],
      ["right", `${finish} ›`],
    ]);
    await user.click(view.getByRole("button", { name: `${finish} ›` }));
    expect(
      view.getByRole("button", { name: TIMELINE_WORDS.zooms.all }).getAttribute("aria-pressed")
    ).toBe("true");
    expect(edges(view)).toEqual([]);
  } finally {
    view.unmount();
  }
  const before = renderTimeline(
    timelineRead(
      [
        timelineTask("a", {
          runs: [timelineRun("implement", -200, -199), timelineRun("test", -2, null)],
        }),
      ],
      { due_date: "2026-11-10" }
    )
  );
  try {
    expect(edges(before)).toEqual([["left", `‹ Due ${headDay("2026-11-10")}`]]);
  } finally {
    before.unmount();
  }
});

test("the agents strip draws its columns within its own track, a shorter one on a phone", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("a", { runs: [timelineRun("implement", -2, null)] })])
  );
  try {
    const strip = view.container.querySelector('[data-plan-strip="agents"] [role="img"]');
    expect(strip?.className).toContain("[--strip:46px]");
    expect(strip?.className).toContain("max-[761px]:[--strip:34px]");
    const columns = [...(strip?.querySelectorAll("i") ?? [])].flatMap(
      (column) => column.getAttribute("style")?.match(/height: ([^;]+)/)?.[1] ?? []
    );
    expect(columns).toContain("calc(var(--strip) * 1)");
    expect(columns.filter((height) => !height.startsWith("calc(var(--strip)"))).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("rows follow the order the page gives, the rest after them, and j and k follow the rows", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(timelineRead(["a", "b", "c", "d"].map((key) => timelineTask(key))), {
    order: ["c", "gone", "a"],
  });
  try {
    expect(
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      )
    ).toEqual(["c", "a", "b", "d"]);
    await user.tab();
    expect(focusedRow()).toBe("c");
    await user.keyboard("j");
    expect(focusedRow()).toBe("a");
    await user.keyboard("j");
    expect(focusedRow()).toBe("b");
    await user.keyboard("k");
    expect(focusedRow()).toBe("a");
  } finally {
    view.unmount();
  }
});

test("a row's details open for a press of the main button that lifts where it went down, and not for a press dragged off the row, a drag along it or another button", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(timelineRead([timelineTask("a"), timelineTask("b")]));
  try {
    const track = rowOf(view, "a").querySelector<HTMLElement>("[data-timeline-track]");
    if (track === null) throw new Error("the row draws no track");
    const press = async (to: { x: number; y: number; target: Element }) => {
      await user.pointer([
        { coords: { clientX: 100, clientY: 100 }, keys: "[MouseLeft>]", target: track },
        { coords: { clientX: to.x, clientY: to.y }, target: to.target },
        { coords: { clientX: to.x, clientY: to.y }, keys: "[/MouseLeft]", target: to.target },
      ]);
    };
    await press({ target: document.body, x: 100, y: 400 });
    expect(shutOf(view, "a"), "a press dragged off the row opens no details").toBe(true);
    await press({ target: track, x: 160, y: 100 });
    expect(shutOf(view, "a"), "a drag along the row opens no details").toBe(true);
    await user.pointer({ keys: "[MouseRight]", target: track });
    expect(shutOf(view, "a"), "another button opens no details").toBe(true);
    await press({ target: track, x: 102, y: 101 });
    expect(shutOf(view, "a"), "a press that moves a little opens the details").toBe(false);
  } finally {
    view.unmount();
  }
});

test("a press opens a row's details while words it did not select stay selected, and not when it ends a selection of its own", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(timelineRead([timelineTask("a"), timelineTask("b")]));
  try {
    const track = rowOf(view, "a").querySelector<HTMLElement>("[data-timeline-track]");
    const words = rowOf(view, "b").querySelector<HTMLElement>("[data-node-words]");
    if (track === null || words === null) throw new Error("the rows draw no track or no words");
    track.addEventListener("mousedown", (event) => event.preventDefault());
    const press = { coords: { clientX: 100, clientY: 100 }, target: track };
    await user.pointer({ ...press, keys: "[MouseLeft>]" });
    act(() => window.getSelection()?.selectAllChildren(words));
    await user.pointer({ ...press, keys: "[/MouseLeft]" });
    expect(shutOf(view, "a"), "a press that ends a selection opens the details").toBe(true);
    await user.pointer({ ...press, keys: "[MouseLeft]" });
    expect(shutOf(view, "a"), "words selected before the press stop it opening the details").toBe(
      false
    );
  } finally {
    window.getSelection()?.removeAllRanges();
    view.unmount();
  }
});

test("a task no longer in the plan stands after every task of the plan, in the read's order, whatever order the page gives", () => {
  const ran = (key: string, from: number) =>
    timelineTask(key, { in_plan: false, runs: [timelineRun("implement", from, from + 1)] });
  const view = renderTimeline(
    timelineRead([timelineTask("t2"), ran("x", -5), ran("t1", -3), timelineTask("t3")]),
    { order: ["t1", "t3", "t2"] }
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      )
    ).toEqual(["t3", "t2", "x", "t1"]);
  } finally {
    view.unmount();
  }
});

test("a run of never-started tasks with no estimate is one row that a press, Space or Enter opens below it, focus moving to its first task, and that closes again the same ways", async () => {
  const user = userEvent.setup();
  const idle = ["b", "c", "d", "e", "f", "g", "h"].map((key) =>
    timelineTask(key, { estimate_minutes: null, ...(key === "b" ? { needs: ["a"] } : {}) })
  );
  const read = timelineRead([timelineTask("a"), ...idle, timelineTask("z")]);
  const keysOf = (view: RenderResult) =>
    [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
      row.getAttribute("data-timeline-task")
    );
  const view = renderTimeline(read);
  try {
    expect(keysOf(view)).toEqual(["a", "+b", "z"]);
    const fold = rowOf(view, "+b");
    expect([
      fold.textContent,
      fold.getAttribute("role"),
      fold.getAttribute("aria-expanded"),
    ]).toEqual(["7 tasks, not started, no estimate", "treeitem", "false"]);
    await user.tab();
    await user.keyboard("j");
    expect(focusedRow()).toBe("+b");
    await user.keyboard("{Enter}");
    expect(keysOf(view)).toEqual(["a", "+b", "b", "c", "d", "e", "f", "g", "h", "z"]);
    expect(rowOf(view, "+b").getAttribute("aria-expanded")).toBe("true");
    await waitFor(() => expect(focusedRow()).toBe("b"));
    expect(shutOf(view, "b"), "the focus the fold moves after Enter opens no detail").toBe(true);
    await user.keyboard("k");
    expect(focusedRow()).toBe("+b");
    await user.keyboard("{Enter}");
    expect(keysOf(view)).toEqual(["a", "+b", "z"]);
    expect([focusedRow(), rowOf(view, "+b").getAttribute("aria-expanded")]).toEqual([
      "+b",
      "false",
    ]);
  } finally {
    view.unmount();
  }
  const pressed = renderTimeline(read);
  try {
    await user.click(rowOf(pressed, "+b"));
    expect(keysOf(pressed)).toHaveLength(10);
    await waitFor(() => expect(focusedRow()).toBe("b"));
    expect(shutOf(pressed, "b"), "the focus the fold moves after a press opens no detail").toBe(
      true
    );
    await user.click(rowOf(pressed, "+b"));
    expect(keysOf(pressed)).toEqual(["a", "+b", "z"]);
  } finally {
    pressed.unmount();
  }
  const spaced = renderTimeline(read);
  try {
    act(() => rowOf(spaced, "+b").focus());
    await user.keyboard(" ");
    expect(keysOf(spaced)).toHaveLength(10);
    act(() => rowOf(spaced, "+b").focus());
    await user.keyboard(" ");
    expect(keysOf(spaced)).toHaveLength(3);
  } finally {
    spaced.unmount();
  }
  const landed = renderTimeline(read, { land: "e" });
  try {
    expect(keysOf(landed)).toHaveLength(10);
    await user.click(rowOf(landed, "+b"));
    expect(keysOf(landed)).toEqual(["a", "+b", "z"]);
  } finally {
    landed.unmount();
  }
  const ordered = renderTimeline(read, { order: ["a", "b", "z", "c"] });
  try {
    expect(keysOf(ordered)).toEqual(["a", "b", "z", "+c"]);
  } finally {
    ordered.unmount();
  }
});

test("outputs with no task that would touch draw as columns of merged pull requests, counted beside them, each column named on hover, on focus and to a screen reader", async () => {
  const user = userEvent.setup();
  const merged = Array.from({ length: 30 }, (_unused, index) =>
    pullRequest(100 + index, {
      first_review_at: hoursFromNow(-30 + index * 0.2),
      merged_at: hoursFromNow(-30 + index * 0.2),
      opened_at: hoursFromNow(-31 + index * 0.2),
      state: "merged",
    })
  );
  const documents = Array.from({ length: 1200 }, (_unused, index) =>
    timelineDocument(`note-${index}.md`, -20 + (index % 10) * 0.1)
  );
  const read = timelineRead([], {
    outputs: [...merged, ...documents, timelineDocument("late.md", -0.05)],
  });
  await withHeadWidth(1000, async () => {
    const view = renderTimeline(read);
    try {
      const row = view.container.querySelector("[data-timeline-outputs]");
      expect(row?.querySelector("[data-timeline-count]")?.textContent).toBe(
        "30 pull requests, 1,201 documents"
      );
      expect(row?.querySelector("[data-timeline-links]")).toBeNull();
      const columns = [...(row?.querySelectorAll<HTMLElement>("[data-timeline-column]") ?? [])];
      expect(columns.length).toBeGreaterThan(1);
      const names = columns.map((column) => column.getAttribute("aria-label") ?? "");
      expect(names.every((name) => / to .*: /.test(name))).toBe(true);
      expect(names.some((name) => name.endsWith("documents"))).toBe(true);
      expect(names.some((name) => /\d+ pull requests? merged/.test(name))).toBe(true);
      expect(columns.map((column) => column.title)).toEqual(names);
      const heights = columns.map((column) => column.style.height);
      expect(heights).toContain("100%");
      expect(
        columns.every(
          (column) =>
            column.style.minHeight === "2px" &&
            (column.style.height === "2px"
              ? column.classList.contains(DOCUMENT_LOOK.split(" ")[0] ?? "")
              : /^[\d.]+%$/.test(column.style.height) &&
                column.classList.contains(MERGED_LOOK.split(" ")[0] ?? ""))
        )
      ).toBe(true);
      const keyWords = [...view.container.querySelectorAll("[data-timeline-key] li")].map(
        (entry) => entry.textContent
      );
      expect(keyWords.filter((words) => words === TIMELINE_WORDS.merged_key)).toHaveLength(1);
      expect(keyWords).toContain(TIMELINE_WORDS.document_key);
      const nowAt = placeOf(headMark(view, "now"));
      const ends = columns.map((column) => {
        const stretch = column.parentElement?.style;
        return (
          Number.parseFloat(stretch?.left ?? "NaN") + Number.parseFloat(stretch?.width ?? "NaN")
        );
      });
      expect(
        ends.every((end) => end <= nowAt + 1e-9),
        `ends ${ends.at(-1)}, now ${nowAt}`
      ).toBe(true);
      const widths = columns.map((column) =>
        Number.parseFloat(column.parentElement?.style.width ?? "NaN")
      );
      expect(
        widths.every((width) => Math.abs(width - (widths[0] ?? Number.NaN)) < 1e-6),
        `widths ${widths.join(", ")}`
      ).toBe(true);
      expect(10 * (widths[0] ?? 0) >= 8 - 1e-6, `width ${widths[0]}%`).toBe(true);
      expect(columns.map((column) => column.tabIndex).filter((index) => index === 0)).toHaveLength(
        1
      );
      expect(columns[0]?.nextElementSibling?.className).toContain("group-hover:block");
      expect(columns[0]?.nextElementSibling?.className).toContain("group-focus-within:block");
      act(() => columns[0]?.focus());
      await user.keyboard("{ArrowRight}");
      expect(document.activeElement).toBe(columns[1] ?? null);
      await user.keyboard("{End}");
      expect(document.activeElement).toBe(columns.at(-1) ?? null);
      expect(columns.at(-1)?.tabIndex).toBe(0);
    } finally {
      view.unmount();
    }
  });
  await withHeadWidth(1000, async () => {
    const view = renderTimeline(
      timelineRead([], { outputs: [timelineDocument("a.md", -20), timelineDocument("b.md", -2)] })
    );
    try {
      expect(view.container.querySelector("[data-timeline-column]")).toBeNull();
      expect(view.container.querySelector("[data-timeline-key]")?.textContent).not.toContain(
        TIMELINE_WORDS.merged_key
      );
      expect(
        view.container.querySelectorAll(
          '[data-timeline-outputs] a, [data-timeline-outputs] [role="img"]'
        )
      ).toHaveLength(2);
    } finally {
      view.unmount();
    }
  });
});

test("on a phone the key waits behind a Key button that opens and closes it", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([timelineTask("a", { runs: [timelineRun("implement", -2, null)] })])
  );
  try {
    const button = view.container.querySelector<HTMLElement>("[data-timeline-key-button]");
    const key = view.container.querySelector("[data-timeline-key]");
    expect(button?.parentElement?.className).toContain("min-[762px]:hidden");
    expect([button?.getAttribute("aria-expanded"), button?.getAttribute("aria-controls")]).toEqual([
      "false",
      key?.id,
    ]);
    expect(key?.className).toContain("max-[761px]:hidden");
    await user.click(button as HTMLElement);
    expect(button?.getAttribute("aria-expanded")).toBe("true");
    expect(key?.className).not.toContain("max-[761px]:hidden");
    await user.click(button as HTMLElement);
    expect(key?.className).toContain("max-[761px]:hidden");
  } finally {
    view.unmount();
  }
});

test("a moving child issue is a row with its title as a link, its status with its time in it, its key and its tasks from two on, a quiet line once it has started, and its tasks in its details; child tasks have no rows", async () => {
  const view = renderTimeline(
    timelineRead(
      [
        timelineTask("a", { runs: [timelineRun("implement", -1, null)] }),
        timelineTask("b", { estimate_minutes: null }),
        childTask("INFRA-3571", "t1", {
          estimate_minutes: 120,
          label: "Prove the parser.",
          needs: ["t2", `${TIMELINE_KEY}/a`],
        }),
        childTask("INFRA-3571", "t2", { estimate_minutes: null, label: "Write the lemma." }),
        timelineTask("c", { estimate_minutes: 60, needs: ["INFRA-3571/t1"] }),
      ],
      {
        child_issues: [
          childIssue("INFRA-3571", "testing", {
            runs: [],
            spans: [statusSpan("in_progress", -60, -30), statusSpan("testing", -20, null)],
            tasks: 2,
            title: "Parser proofs",
          }),
          childIssue("INFRA-3573", "in_progress", { tasks: 1 }),
          childIssue("INFRA-3572", "needs_review", {
            runs: [],
            spans: [statusSpan("needs_review", -300, null)],
          }),
        ],
      }
    )
  );
  try {
    await waitFor(() =>
      expect(rowOf(view, "c").querySelector("[data-timeline-undated]")?.textContent).toBe(
        TIMELINE_WORDS.no_date_child("Prove the parser.", "INFRA-3571")
      )
    );
    expect(
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      )
    ).toEqual(["b", "a", "c", "#INFRA-3572", "#INFRA-3571", "#INFRA-3573"]);
    const row = rowOf(view, "#INFRA-3571");
    expect(row.getAttribute("data-timeline-child")).toBe("INFRA-3571");
    const link = row.querySelector("a[data-timeline-issue]");
    expect([link?.textContent, link?.getAttribute("href")]).toEqual([
      "Parser proofs",
      childIssueHref("INFRA-3571") ?? "no link",
    ]);
    const children = ["#INFRA-3571", "#INFRA-3572", "#INFRA-3573"];
    expect(
      children.map((key) => rowOf(view, key).querySelector("[data-timeline-status]")?.textContent)
    ).toEqual([
      "Testing for 20 hours · INFRA-3571 · 2 tasks",
      "Needs review for 12 days · INFRA-3572",
      "In progress · INFRA-3573",
    ]);
    expect(
      children.map((key) =>
        [...rowOf(view, key).querySelectorAll('[role="img"][aria-label]')].map((mark) =>
          mark.getAttribute("aria-label")
        )
      )
    ).toEqual([[TIMELINE_WORDS.no_step], [TIMELINE_WORDS.no_step], []]);
    expect(
      [...row.querySelectorAll("[data-timeline-detail] li")].map((line) => line.textContent)
    ).toEqual([
      "Prove the parser · 2h estimate · waits for Write the lemma and 1 more",
      "Write the lemma",
    ]);
    expect(rowOf(view, "#INFRA-3572").querySelector("[data-timeline-detail]")).toBeNull();
    expect(view.container.querySelector('[data-timeline-task="INFRA-3571/t1"]')).toBeNull();
    expect(view.container.querySelector("[data-timeline-counts]")?.textContent).toBe(
      "Tasks: 1 started, 2 not started. All issues under it: 3 started. 1 of the 3 started ones has been in the same status for more than 4 days."
    );
    const key = [...view.container.querySelectorAll("[data-timeline-key] li")].map(
      (entry) => entry.textContent
    );
    expect(key).toContain(TIMELINE_WORDS.no_step);
    expect(
      key.filter((entry) => ["In progress", "Testing", "Needs review"].includes(entry ?? ""))
    ).toEqual([]);
    expect(view.container.querySelector("[data-timeline-key]")?.textContent).not.toContain(
      TIMELINE_WORDS.closed_key
    );
    expect(view.container.querySelector("[data-timeline-finish]")?.textContent).toContain(
      TIMELINE_WORDS.finish_uncounted(1, 1)
    );
  } finally {
    view.unmount();
  }
});

test("the children not started fold into one row, the finished into one row with their close days and a mark per day as high as its count up to 10, and each opens to its rows below it and closes again, the finished newest first", async () => {
  const user = userEvent.setup();
  const read = timelineRead([], {
    child_issues: [
      childIssue("B-2", "backlog"),
      childIssue("B-1", "todo"),
      childIssue("C-2", "done", { closed_at: hoursFromNow(-50) }),
      childIssue("C-3", "done", { closed_at: hoursFromNow(-5) }),
      childIssue("C-1", "done", { closed_at: hoursFromNow(-5) }),
    ],
  });
  const view = renderTimeline(read);
  try {
    expect(rowOf(view, "+#not_started").textContent).toBe("2 issues not started");
    const finished = rowOf(view, "+#finished");
    expect(finished.textContent).toBe(
      `3 issues finished, ${days(TIMELINE_NOW - 50 * HOUR, TIMELINE_NOW - 5 * HOUR)}`
    );
    const marks = [...finished.querySelectorAll<HTMLElement>("[data-timeline-closed]")];
    expect(
      marks.map((mark) => [
        mark.getAttribute("title"),
        mark.style.height,
        mark.className.includes(CLOSED_LOOK),
      ])
    ).toEqual([
      [`${day(TIMELINE_NOW - 50 * HOUR)}: 1 finished`, "50%", true],
      [`${day(TIMELINE_NOW - 5 * HOUR)}: 2 finished`, "100%", true],
    ]);
    const key = view.container.querySelector("[data-timeline-key]")?.textContent ?? "";
    expect([key.includes("Issues finished"), key.includes("In progress")]).toEqual([true, false]);
    expect(view.container.querySelector("[data-timeline-counts]")?.textContent).toBe(
      "All issues under it: 3 finished, 2 not started."
    );
    await user.click(finished);
    const shown = () =>
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      );
    expect(shown()).toEqual(["+#not_started", "+#finished", "#C-1", "#C-3", "#C-2"]);
    expect(focusedRow()).toBe("#C-1");
    expect([
      rowOf(view, "+#finished").getAttribute("aria-expanded"),
      rowOf(view, "+#finished").querySelectorAll("[data-timeline-closed]").length,
    ]).toEqual(["true", 2]);
    expect(rowOf(view, "#C-1").querySelector("[data-timeline-status]")?.textContent).toBe(
      `Done ${day(TIMELINE_NOW - 5 * HOUR)} · C-1`
    );
    expect(rowOf(view, "#C-1").querySelector("[data-timeline-facts]")?.textContent).toBe("");
    expect(rowOf(view, "#C-1").querySelectorAll('[role="img"][aria-label]')).toHaveLength(0);
    await user.click(rowOf(view, "+#finished"));
    expect(shown()).toEqual(["+#not_started", "+#finished"]);
    expect(rowOf(view, "+#finished").getAttribute("aria-expanded")).toBe("false");
  } finally {
    view.unmount();
  }
  const entered = renderTimeline(read);
  try {
    act(() => rowOf(entered, "+#not_started").focus());
    await user.keyboard("{Enter}");
    expect(focusedRow()).toBe("#B-1");
    expect(
      ["#B-1", "#B-2"].map(
        (key) => rowOf(entered, key).querySelector("[data-timeline-status]")?.textContent
      )
    ).toEqual(["Todo · B-1", "Backlog · B-2"]);
  } finally {
    entered.unmount();
  }
  const many = renderTimeline(
    timelineRead([], {
      child_issues: [
        childIssue("C-1", "done", { closed_at: hoursFromNow(-50) }),
        ...Array.from({ length: 20 }, (_unused, index) =>
          childIssue(`D-${index}`, "done", { closed_at: hoursFromNow(-5) })
        ),
      ],
    })
  );
  try {
    expect(
      [...rowOf(many, "+#finished").querySelectorAll<HTMLElement>("[data-timeline-closed]")].map(
        (mark) => mark.style.height
      )
    ).toEqual(["10%", "100%"]);
  } finally {
    many.unmount();
  }
});

test("a child closed on the day the issue closed keeps its close mark inside the axis", () => {
  const view = renderTimeline(
    timelineRead([], {
      child_issues: [childIssue("C-1", "done", { closed_at: hoursFromNow(-15.3) })],
      closed_at: hoursFromNow(-15),
    })
  );
  try {
    const marks = rowOf(view, "+#finished").querySelectorAll<HTMLElement>("[data-timeline-closed]");
    expect([...marks].map((mark) => Number.parseFloat(mark.style.left))).toEqual([
      expect.any(Number),
    ]);
    const left = Number.parseFloat(marks[0]?.style.left ?? "");
    expect(left >= 0 && left <= 100).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a child in retro or in a status the page does not know has started and shows its status word with no time, and a child whose span in its status has ended shows no time and no warning", () => {
  const view = renderTimeline(
    timelineRead([], {
      child_issues: [
        childIssue("R-1", "retro"),
        childIssue("T-1", "testing", { spans: [statusSpan("testing", -168, -160)] }),
        childIssue("U-1", "anything" as never),
        childIssue("D-1", "done", { closed_at: hoursFromNow(-2) }),
      ],
    })
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      )
    ).toEqual(["#R-1", "#T-1", "#U-1", "+#finished"]);
    expect(
      ["#R-1", "#T-1"].map(
        (key) => rowOf(view, key).querySelector("[data-timeline-status]")?.textContent
      )
    ).toEqual(["Retro · R-1", "Testing · T-1"]);
    expect(rowOf(view, "#U-1").querySelector("[data-timeline-status]")?.textContent).toBe(
      "anything · U-1"
    );
    expect(view.container.querySelector("[data-timeline-counts]")?.textContent).toBe(
      "All issues under it: 1 finished, 3 started."
    );
  } finally {
    view.unmount();
  }
});

test("a press on a child's row focuses it to show its tasks, a press on its title opens the child issue, and Enter on its row opens and shuts its details", async () => {
  const user = userEvent.setup();
  function Where(): ReactNode {
    return <output data-where="">{useLocation().pathname}</output>;
  }
  const drawn = () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    client.setQueryData(
      issueTimelineQuery(TIMELINE_KEY).queryKey,
      timelineRead(
        [timelineTask("a"), childTask("INFRA-3571", "t1", { label: "Prove the parser." })],
        { child_issues: [childIssue("INFRA-3571", "testing", { tasks: 1 })] }
      )
    );
    return render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <IssueScope />
            <Timeline issueKey={TIMELINE_KEY} />
            <Where />
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  };
  const where = (view: RenderResult) =>
    view.container.querySelector("[data-where]")?.textContent ?? null;
  const pressed = drawn();
  try {
    const row = rowOf(pressed, "#INFRA-3571");
    const status = row.querySelector("[data-timeline-status]");
    if (status === null) throw new Error("the child's row says no status");
    await user.click(status);
    expect(focusedRow()).toBe("#INFRA-3571");
    expect(where(pressed)).toBe("/");
    await waitFor(() =>
      expect(row.querySelector("[data-timeline-detail] li")?.textContent).toBe(
        "Prove the parser · 1h estimate"
      )
    );
    const link = row.querySelector("a[data-timeline-issue]");
    if (link !== null) await user.click(link);
    expect(where(pressed)).toBe(childIssueHref("INFRA-3571") ?? "no link");
  } finally {
    pressed.unmount();
  }
  const entered = drawn();
  try {
    const row = rowOf(entered, "#INFRA-3571");
    act(() => row.focus());
    await user.keyboard("{Enter}");
    expect([where(entered), row.querySelector("[data-timeline-open]") !== null]).toEqual([
      "/",
      true,
    ]);
    await user.keyboard("{Enter}");
    expect([where(entered), row.querySelector("[data-timeline-open]") !== null]).toEqual([
      "/",
      false,
    ]);
  } finally {
    entered.unmount();
  }
});

test("with only children the counts line names them, says how many the read left out and once that their times could not be read, the rows then have no bars, and a filtered chart shows no child", () => {
  const read = timelineRead([], {
    child_issues: [
      childIssue("A-1", "testing", { spans: null }),
      childIssue("C-1", "done", { closed_at: hoursFromNow(-3), spans: null }),
    ],
    omitted_child_issues: 4,
  });
  const view = renderTimeline(read);
  try {
    expect(view.container.querySelector("[data-timeline-counts]")?.textContent).toBe(
      "All issues under it: 1 finished, 1 started. 4 more issues under it are left out. The times of the issues under it could not be read."
    );
    const row = rowOf(view, "#A-1");
    expect(row.querySelector("[data-timeline-status]")?.textContent).toBe("Testing · A-1");
    expect(row.querySelectorAll('[role="img"][aria-label]')).toHaveLength(0);
  } finally {
    view.unmount();
  }
  const filtered = renderTimeline(read, { only: new Set(["a"]) });
  try {
    expect(
      filtered.container.querySelector("[data-timeline-child], [data-timeline-children]")
    ).toBeNull();
  } finally {
    filtered.unmount();
  }
  expect([
    TIMELINE_WORDS.children_omitted(1),
    TIMELINE_WORDS.children_not_started(1),
    TIMELINE_WORDS.children_finished(1, "3 Dec"),
    TIMELINE_WORDS.children_finished(2, undefined),
    TIMELINE_WORDS.in_status_for("Testing", 90),
    TIMELINE_WORDS.in_status_for("Testing", 30),
    TIMELINE_WORDS.in_status_for("Testing", 24 * 60),
    TIMELINE_WORDS.children_long(12, 13, 4),
    TIMELINE_WORDS.children_long(1, 13, 4),
    TIMELINE_WORDS.children_long(13, 13, 4),
    TIMELINE_WORDS.children_long(1, 1, 4),
  ]).toEqual([
    "1 more issue under it is left out.",
    "1 issue not started",
    "1 issue finished, 3 Dec",
    "2 issues finished",
    "Testing for 1 hour",
    "Testing for under an hour",
    "Testing for 1 day",
    "12 of the 13 started ones have been in the same status for more than 4 days.",
    "1 of the 13 started ones has been in the same status for more than 4 days.",
    "All 13 started ones have been in the same status for more than 4 days.",
    "The started one has been in the same status for more than 4 days.",
  ]);
});

test("the axis starts at the first child span when it is earlier than every own run, and a window switch cuts the child's line too", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([timelineTask("a", { runs: [timelineRun("implement", -2, -1)] })], {
      child_issues: [
        childIssue("A-1", "testing", { runs: [], spans: [statusSpan("testing", -300, null)] }),
      ],
    })
  );
  try {
    const left = () =>
      Number.parseFloat(
        rowOf(view, "#A-1").querySelector<HTMLElement>(`[aria-label="${TIMELINE_WORDS.no_step}"]`)
          ?.style.left ?? "-1"
      );
    expect(left()).toBeGreaterThan(0);
    expect(left()).toBeLessThan(5);
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.zooms.four_days }));
    expect(left()).toBe(0);
  } finally {
    view.unmount();
  }
});

test("the page says how many tasks the read left out and that it has no finish date, a task done with no time is finished with no date, a retrospective counts no hours, and a failed history read says so", () => {
  const view = renderTimeline(
    timelineRead(
      [
        timelineTask("a", {
          done: true,
          runs: [
            timelineRun("implement", -4, -2),
            timelineRun("review", -2, -1, { retrospective: true }),
          ],
        }),
        timelineTask("b"),
      ],
      { omitted_tasks: 12, signs_incomplete: true }
    )
  );
  try {
    expect(view.container.querySelector("[data-timeline-counts]")?.textContent).toBe(
      "1 finished, 1 not started. 12 more tasks are left out."
    );
    const row = rowOf(view, "a");
    expect(row.querySelector(".sr-only")?.textContent).toBe("Done: ");
    expect(row.querySelector("[data-timeline-facts]")?.textContent).toBe("took 2h, 1h expected");
    expect(row.querySelectorAll("[data-timeline-run]")).toHaveLength(2);
    expect(rowOf(view, "b").querySelector("[data-timeline-hours]")?.getAttribute("title")).toBe(
      "The agent's estimate of the work: 1h. The history could not be read."
    );
    expect(view.container.querySelector("[data-timeline-finish]")?.textContent).toBe(
      "No finish date: 12 tasks are not shown."
    );
    expect(TIMELINE_WORDS.omitted(1)).toBe("1 more task is left out.");
  } finally {
    view.unmount();
  }
});

test("a row's words stand on two lines at most until its details open", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(timelineRead([timelineTask("a"), timelineTask("b")]));
  try {
    const words = (key: string) => rowOf(view, key).querySelector("[data-node-words]");
    expect(words("a")?.classList.contains("line-clamp-2")).toBe(true);
    await user.click(rowOf(view, "a").querySelector("[data-timeline-track]") ?? rowOf(view, "a"));
    expect(shutOf(view, "a")).toBe(false);
    expect(words("a")?.classList.contains("line-clamp-2")).toBe(false);
    expect(words("b")?.classList.contains("line-clamp-2")).toBe(true);
  } finally {
    view.unmount();
  }
});

test("with no order handed over, the rows keep the plan's order: each task after the tasks it needs", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("c", { needs: ["b"] }),
      timelineTask("b", { needs: ["a"] }),
      timelineTask("a"),
      timelineTask("d"),
    ])
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      )
    ).toEqual(["a", "b", "c", "d"]);
  } finally {
    view.unmount();
  }
});

test("an arrow runs right from the end of the need, turns down at a right angle and ends in a head on the waiting bar", () => {
  const rects = trackRects(["a", "b"]);
  let view: RenderResult | undefined;
  try {
    view = renderTimeline(
      timelineRead([
        timelineTask("a", { estimate_minutes: 120 }),
        timelineTask("b", { estimate_minutes: 120, needs: ["a"] }),
      ])
    );
    const path = /^M(\d+) (\d+)H(\d+)V(\d+)M(\d+) (\d+)L(\d+) (\d+)L(\d+) (\d+)$/.exec(
      linkPaths(view)
    );
    expect(path, linkPaths(view)).not.toBeNull();
    const [x1, y1, x, end, leftX, head, tipX, tipY, rightX, rightHead] = (path ?? [])
      .slice(1)
      .map(Number);
    const need = rowOf(view, "a").querySelector<HTMLElement>("[data-plan-bar]");
    const waiting = rowOf(view, "b").querySelector<HTMLElement>("[data-plan-bar]");
    const needEnd =
      300 + 10 * (percentOf(need?.style.left ?? "") + percentOf(need?.style.width ?? ""));
    expect(x1).toBe(Math.round(needEnd));
    expect(y1).toBe(119);
    expect(x).toBe(Math.round(300 + 10 * percentOf(waiting?.style.left ?? "") + 4));
    expect(end).toBe(163);
    expect([leftX, head, tipX, tipY, rightX, rightHead]).toEqual([
      (x ?? 0) - 3,
      159,
      x,
      163,
      (x ?? 0) + 3,
      159,
    ]);
  } finally {
    view?.unmount();
    rects.mockRestore();
  }
});

test("a started child's quiet line begins at its first status span, not where its present status began", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("a", { runs: [timelineRun("implement", -10, -9)] })], {
      child_issues: [
        childIssue("A-1", "testing", {
          runs: [],
          spans: [statusSpan("in_progress", -10, -6), statusSpan("testing", -6, null)],
        }),
      ],
    })
  );
  try {
    const idle = rowOf(view, "#A-1").querySelector<HTMLElement>(
      `[aria-label="${TIMELINE_WORDS.no_step}"]`
    );
    const run = rowOf(view, "a").querySelector<HTMLElement>(
      '[role="img"][aria-label^="Implement"]'
    );
    const left = (mark: HTMLElement | null | undefined) =>
      percentOf(mark?.style.left || mark?.parentElement?.style.left || "");
    expect(Number.isNaN(left(run))).toBe(false);
    expect(Math.abs(left(idle) - left(run))).toBeLessThan(1e-9);
  } finally {
    view.unmount();
  }
});

test("while a task with no estimate runs in the only slot, the finish line says there is no expected finish and why", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { estimate_minutes: null, runs: [timelineRun("implement", -2, null)] }),
      timelineTask("b", { estimate_minutes: 60 }),
    ])
  );
  try {
    expect(view.container.querySelector("[data-timeline-finish]")?.textContent).toBe(
      "No finish date: a running task has no expected day, and one task runs at once."
    );
  } finally {
    view.unmount();
  }
});

test("when the children's runs were not read, a started child draws no quiet line and the counts say so; when they were read and are none, it draws one", () => {
  const spans = [statusSpan("in_progress", -48, null)];
  const drawn = (runs: [] | null) => {
    const view = renderTimeline(
      timelineRead([], {
        child_issues: [childIssue("A-1", "in_progress", { runs, spans })],
        folded_agent_spans: runs,
        signs_incomplete: runs === null ? true : undefined,
      })
    );
    try {
      return [
        rowOf(view, "#A-1").querySelectorAll(`[aria-label="${TIMELINE_WORDS.no_step}"]`).length,
        view.container
          .querySelector("[data-timeline-counts]")
          ?.textContent?.includes(TIMELINE_WORDS.child_runs_failed),
      ];
    } finally {
      view.unmount();
    }
  };
  expect([drawn(null), drawn([])]).toEqual([
    [0, true],
    [1, false],
  ]);
});

test("the quiet line marks only the time no step ran: none under a run that runs to now, and one mark for each gap between runs", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { runs: [timelineRun("implement", -5, null)] }),
      timelineTask("b", {
        runs: [timelineRun("implement", -10, -8), timelineRun("test", -3, null)],
      }),
    ])
  );
  try {
    const marks = (key: string) => [
      ...rowOf(view, key).querySelectorAll<HTMLElement>(`[aria-label="${TIMELINE_WORDS.no_step}"]`),
    ];
    expect(marks("a")).toHaveLength(0);
    const gaps = marks("b");
    expect(gaps).toHaveLength(1);
    const place = (mark: HTMLElement | null | undefined) => {
      const style = mark?.style.left ? mark.style : mark?.parentElement?.style;
      const left = percentOf(style?.left ?? "");
      return [left, left + percentOf(style?.width ?? "")];
    };
    const implement = rowOf(view, "b").querySelector<HTMLElement>('[aria-label^="Implement"]');
    const test = rowOf(view, "b").querySelector<HTMLElement>('[aria-label^="Test"]');
    const [gapFrom, gapTo] = place(gaps[0]);
    expect(Math.abs((gapFrom ?? 0) - (place(implement)[1] ?? 0))).toBeLessThan(1e-6);
    expect(Math.abs((gapTo ?? 0) - (place(test)[0] ?? 0))).toBeLessThan(1e-6);
  } finally {
    view.unmount();
  }
});

test("a running task with an estimate but no expected day holds the only slot too, and the finish line says it has no expected day, not no estimate", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", {
        estimate_minutes: 60,
        needs: ["a"],
        runs: [timelineRun("implement", -2, null)],
      }),
      timelineTask("b", { estimate_minutes: 60 }),
    ])
  );
  try {
    expect(view.container.querySelector("[data-timeline-finish]")?.textContent).toBe(
      "No finish date: a running task has no expected day, and one task runs at once."
    );
  } finally {
    view.unmount();
  }
});

test("the quiet line leaves a planning run alone: none between runs that planning joins, and one each side of a planning run in a gap", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", {
        runs: [
          timelineRun("implement", -10, -5),
          timelineRun("plan", -5, -3),
          timelineRun("test", -3, null),
        ],
      }),
      timelineTask("b", {
        runs: [
          timelineRun("implement", -10, -8),
          timelineRun("plan", -6, -5),
          timelineRun("test", -3, null),
        ],
      }),
    ])
  );
  try {
    expect(
      ["a", "b"].map(
        (key) =>
          rowOf(view, key).querySelectorAll(`[aria-label="${TIMELINE_WORDS.no_step}"]`).length
      )
    ).toEqual([0, 2]);
  } finally {
    view.unmount();
  }
});

test("a finish at the midnight that ends the due day is late, and one a minute before it is not", () => {
  const midnight = new Date(2026, 10, 26).getTime();
  const finishLine = (minutes: number) => {
    const view = renderTimeline(
      timelineRead([timelineTask("a", { estimate_minutes: minutes })], { due_date: "2026-11-25" })
    );
    try {
      return view.container.querySelector("[data-timeline-finish]")?.textContent;
    } finally {
      view.unmount();
    }
  };
  const minutes = (midnight - TIMELINE_NOW) / MINUTE;
  expect(finishLine(minutes)).toBe(
    `${TIMELINE_WORDS.finish(day(midnight))}. ${TIMELINE_WORDS.finish_late(day(midnight - 1))}`
  );
  expect(finishLine(minutes - 1)).toBe(`${TIMELINE_WORDS.finish(day(midnight - MINUTE))}.`);
});

test("when the read leaves tasks or issues under it out, the issue has no finish date and no finish line, and says why", () => {
  const dueDay = (at: number) => new Date(at).toLocaleDateString("en-CA");
  const seen = (extra: Partial<IssueTimeline>) =>
    withHeadWidth(1000, () => {
      const view = renderTimeline(
        timelineRead([timelineTask("a", { estimate_minutes: 120 })], extra)
      );
      try {
        return [
          view.container.querySelector("[data-timeline-finish]")?.textContent,
          headMark(view, "finish") !== null,
        ];
      } finally {
        view.unmount();
      }
    });
  expect(seen({})).toEqual([`${TIMELINE_WORDS.finish(day(TIMELINE_NOW + 2 * HOUR))}.`, true]);
  expect(seen({ omitted_tasks: 1 })).toEqual(["No finish date: 1 task is not shown.", false]);
  expect(seen({ omitted_tasks: 12 })[0]).toBe("No finish date: 12 tasks are not shown.");
  expect(seen({ omitted_child_issues: 2 })).toEqual([
    "No finish date: 2 child issues are not shown.",
    false,
  ]);
  expect(seen({ omitted_child_issues: 1, omitted_tasks: 3 })[0]).toBe(
    "No finish date: 3 tasks and 1 child issue are not shown."
  );
  expect(seen({ due_date: dueDay(TIMELINE_NOW - 24 * HOUR), omitted_tasks: 1 })[0]).toBe(
    `No finish date: 1 task is not shown. ${TIMELINE_WORDS.finish_late(day(TIMELINE_NOW - 24 * HOUR))}`
  );
});

test("when the children's runs or the outside writes were not read too, the page cannot tell a failed history from a short one and says only what is true of both", async () => {
  const user = userEvent.setup();
  const words = async (extra: Partial<IssueTimeline>) => {
    const view = renderTimeline(
      timelineRead([timelineTask("b")], {
        child_issues: [childIssue("A-1", "in_progress", { spans: [] })],
        signs_incomplete: true,
        ...extra,
      })
    );
    try {
      const button = view.container.querySelector<HTMLElement>("[data-timeline-finish-button]");
      if (button !== null) await user.click(button);
      return [
        view.container.querySelector("[data-timeline-finish-detail]")?.textContent,
        rowOf(view, "b").querySelector("[data-timeline-hours]")?.getAttribute("title"),
      ];
    } finally {
      view.unmount();
    }
  };
  expect(await words({ folded_agent_spans: null })).toEqual([
    `${TIMELINE_WORDS.finish_estimates_only} ${TIMELINE_WORDS.finish_at_once(1, true)} ${TIMELINE_WORDS.finish_sooner}`,
    "The agent's estimate of the work: 1h.",
  ]);
  expect(
    await words({ child_issues: [childIssue("A-1", "in_progress", { runs: [], spans: [] })] })
  ).toEqual([
    `${TIMELINE_WORDS.finish_history_failed} ${TIMELINE_WORDS.finish_one_at_once}`,
    `The agent's estimate of the work: 1h. ${TIMELINE_WORDS.expected_history_failed}`,
  ]);
  const unread = [
    `${TIMELINE_WORDS.finish_estimates_only} ${TIMELINE_WORDS.finish_one_at_once}`,
    "The agent's estimate of the work: 1h.",
  ];
  expect(
    await words({
      child_issues: [childIssue("A-1", "in_progress", { runs: [], spans: [] })],
      outside_writes: null,
    })
  ).toEqual(unread);
  expect(await words({ child_issues: [], outside_writes: null })).toEqual(unread);
});

test("the agents strip says not known when the children's runs were not read, and at least when it lacks older spans or the read left out some of a child's runs", () => {
  const own = [
    timelineTask("a", { runs: [timelineRun("implement", -3, null)] }),
    timelineTask("b", { runs: [timelineRun("test", -2, null, { session_id: "other" })] }),
  ];
  const strip = (extra: Partial<IssueTimeline>) => {
    const view = renderTimeline(timelineRead(own, extra));
    try {
      const track = view.container.querySelector('[data-plan-strip="agents"] [role="img"]');
      return {
        facts: view.container.querySelector("[data-timeline-agents] span + span")?.textContent,
        name: track?.getAttribute("aria-label")?.split(",")[0],
        slices: track?.querySelectorAll("i").length ?? null,
      };
    } finally {
      view.unmount();
    }
  };
  const child = childIssue("A-1", "in_progress", { spans: [] });
  const known = strip({ child_issues: [{ ...child, runs: [] }] });
  expect(known).toMatchObject({
    facts: TIMELINE_WORDS.agents_now(2, 2),
    name: "Legion's agents: up to 2 at once",
  });
  expect(known.slices).toBeGreaterThan(0);
  expect(
    strip({
      child_issues: [{ ...child, runs: null }],
      folded_agent_spans: null,
      signs_incomplete: true,
    })
  ).toEqual({
    facts: TIMELINE_WORDS.agents_not_known,
    name: TIMELINE_WORDS.agents_strip_not_known,
    slices: 0,
  });
  const atLeast = {
    facts: TIMELINE_WORDS.agents_now(2, 2, true),
    name: "Legion's agents: at least 2 at once",
  };
  expect(
    strip({ child_issues: [{ ...child, runs: [] }], omitted_folded_agent_spans: 3 })
  ).toMatchObject(atLeast);
  const cut = Array.from({ length: 200 }, (_, index) =>
    timelineRun("implement", -400 + index, -399.5 + index, { session_id: `cut-${index}` })
  );
  expect(strip({ child_issues: [{ ...child, omitted_runs: 0, runs: cut }] })).toMatchObject({
    facts: TIMELINE_WORDS.agents_now(2, 2),
    name: "Legion's agents: up to 2 at once",
  });
  expect(
    strip({ child_issues: [{ ...child, omitted_runs: 1, runs: cut.slice(0, 150) }] })
  ).toMatchObject(atLeast);
  expect(TIMELINE_WORDS.agents_now(2, 2, true)).toBe("at least 2 now, at least 2 at once");
});

test("a fold of earlier runs, more tasks it waits for or more child tasks keeps the focus on its button as it opens and shuts", async () => {
  const user = userEvent.setup();
  const seven = Array.from({ length: 7 }, (_, index) => index + 1);
  const view = renderTimeline(
    timelineRead(
      [
        timelineTask("a", {
          runs: seven.map((index) => timelineRun("implement", -20 + 2 * index, -19 + 2 * index)),
        }),
        ...seven.map((index) => timelineTask(`n${index}`, { estimate_minutes: 30 })),
        timelineTask("w", { needs: seven.map((index) => `n${index}`) }),
        ...seven.map((index) => childTask("A-1", `c${index}`, { label: `Child task ${index}.` })),
      ],
      {
        child_issues: [
          childIssue("A-1", "in_progress", {
            runs: [],
            spans: [statusSpan("in_progress", -5, null)],
            tasks: 7,
          }),
        ],
      }
    )
  );
  try {
    const folds: [string, string, number][] = [
      ["a", TIMELINE_WORDS.more_runs(4), 7],
      ["w", TIMELINE_WORDS.more_needs(4), 7],
      ["#A-1", TIMELINE_WORDS.more_tasks(4), 7],
    ];
    const seen = [];
    for (const [key, words, all] of folds) {
      const row = rowOf(view, key);
      act(() => row.focus());
      await user.keyboard("{Enter}");
      await user.tab();
      const button = document.activeElement;
      const listed = () =>
        [...(button?.closest("ul")?.children ?? [])].filter(
          (line) => line.querySelector("button") === null
        ).length;
      const before = [button?.textContent, listed()];
      await user.keyboard("{Enter}");
      const opened = [
        document.activeElement === button,
        button?.getAttribute("aria-expanded"),
        listed(),
      ];
      await user.keyboard("{Enter}");
      const shut = [
        document.activeElement === button,
        button?.getAttribute("aria-expanded"),
        listed(),
      ];
      seen.push({ before, opened, shut });
      expect(before).toEqual([words, 3]);
      expect(opened).toEqual([true, "true", all]);
    }
    expect(seen.map(({ shut }) => shut)).toEqual(folds.map(() => [true, "false", 3]));
  } finally {
    view.unmount();
  }
});

test("the agents strip says at least when the read left issues under it out, and its hours after at least are rounded down", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("a", { runs: [timelineRun("implement", -(11 + 2 / 3), null)] })], {
      child_issues: [childIssue("A-1", "in_progress", { runs: [], spans: [] })],
      omitted_child_issues: 1,
    })
  );
  try {
    expect(view.container.querySelector("[data-timeline-agents] span + span")?.textContent).toBe(
      TIMELINE_WORDS.agents_now(1, 1, true)
    );
    expect(
      view.container
        .querySelector('[data-plan-strip="agents"] [role="img"]')
        ?.getAttribute("aria-label")
    ).toBe(TIMELINE_WORDS.agents_strip(1, 1, "11h", true));
  } finally {
    view.unmount();
  }
});

test("the agents strip says at least when the read left tasks out, whose runs it lacks", () => {
  const strip = (omitted: number) => {
    const view = renderTimeline(
      timelineRead([timelineTask("a", { runs: [timelineRun("implement", -3, null)] })], {
        omitted_tasks: omitted,
      })
    );
    try {
      return view.container.querySelector("[data-timeline-agents] span + span")?.textContent;
    } finally {
      view.unmount();
    }
  };
  expect([strip(0), strip(1)]).toEqual([
    TIMELINE_WORDS.agents_now(1, 1),
    TIMELINE_WORDS.agents_now(1, 1, true),
  ]);
});

test("a row's name is its title, state, hours and date, and its runs stay in its details and its track", async () => {
  const seven = Array.from({ length: 7 }, (_, index) => index + 1);
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", {
        label: "Write the parser.",
        runs: seven.map((index) => timelineRun("implement", -20 + 2 * index, -19 + 2 * index)),
      }),
    ])
  );
  try {
    const row = rowOf(view, "a");
    const name = [
      row.querySelector("[data-node-words]")?.textContent,
      row.querySelector("[data-plan-facts]")?.textContent,
    ].join(" ");
    expect(name).not.toContain("Implement");
    expect(name.length).toBeLessThan(120);
    expect(view.getByRole("treeitem", { name })).toBe(row);
    expect(row.querySelectorAll('[role="img"][aria-label^="Implement"]')).toHaveLength(7);
    await userEvent.setup().click(row);
    expect(row.querySelector("[data-timeline-detail]")?.textContent).toContain(
      TIMELINE_WORDS.more_runs(4)
    );
  } finally {
    view.unmount();
  }
});

test("a started child whose read left some runs out draws no quiet line, and one with none left out draws its gaps", () => {
  const drawn = (omitted: number) => {
    const view = renderTimeline(
      timelineRead([], {
        child_issues: [
          childIssue("A-1", "in_progress", {
            omitted_runs: omitted,
            runs: [timelineRun("implement", -20, -19)],
            spans: [statusSpan("in_progress", -48, null)],
          }),
        ],
        folded_agent_spans: [],
        omitted_folded_agent_spans: omitted,
      })
    );
    try {
      return rowOf(view, "#A-1").querySelectorAll(`[aria-label="${TIMELINE_WORDS.no_step}"]`)
        .length;
    } finally {
      view.unmount();
    }
  };
  expect([drawn(1), drawn(0)]).toEqual([0, 2]);
});

test("under a words filter the one row drawn keeps the forecast the whole plan gives it, after a need that is not drawn, and draws no arrow", () => {
  const rects = trackRects(["a", "b"]);
  const read = timelineRead([
    timelineTask("a", { estimate_minutes: 120 }),
    timelineTask("b", { needs: ["a"] }),
  ]);
  const drawn = (only?: ReadonlySet<string>) => {
    const view = renderTimeline(read, only === undefined ? {} : { only });
    try {
      const bar = view.container.querySelector('[data-timeline-task="b"] [data-plan-bar]');
      return {
        arrows: view.container.querySelectorAll("svg [data-plan-link]").length,
        bar: [bar?.getAttribute("data-from"), bar?.getAttribute("data-to")],
        rows: [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
          row.getAttribute("data-timeline-task")
        ),
      };
    } finally {
      view.unmount();
    }
  };
  try {
    const bar = [iso(TIMELINE_NOW + 2 * HOUR), iso(TIMELINE_NOW + 3 * HOUR)];
    expect(drawn()).toEqual({ arrows: 1, bar, rows: ["a", "b"] });
    expect(drawn(new Set(["b"]))).toEqual({ arrows: 0, bar, rows: ["b"] });
  } finally {
    rects.mockRestore();
  }
});

test("a task's name reads a Dispatch reference in its line by the name of what it points to", async () => {
  const block = "dispatch://CORE-2/spec#b-r1";
  const text = "Drain the queue";
  const references = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({
      block_id: "r1",
      document: "dispatch://CORE-2/spec",
      id: "CORE-2/spec#r1",
      issue_key: "CORE-2",
      kind: "block",
      project: "CORE",
      ref: block,
      text,
      text_tree: displayTree(text),
    }),
  });
  const view = renderTimeline(
    timelineRead([timelineTask("a", { label: `Ship after ${block} lands` })])
  );
  try {
    await waitFor(() =>
      expect(rowOf(view, "a").querySelector("[data-timeline-name]")?.textContent).toBe(
        `Ship after ${text} lands`
      )
    );
  } finally {
    view.unmount();
    references.mockRestore();
  }
});

test("a row lets go of its highlight and its heavier arrows at once when the focus leaves the timeline, and after a press on another control only once the press ends", async () => {
  const user = userEvent.setup();
  const rects = trackRects(["a", "b"]);
  const elsewhere = document.body.appendChild(document.createElement("button"));
  elsewhere.textContent = "Elsewhere";
  const view = renderTimeline(
    timelineRead([timelineTask("a"), timelineTask("b", { needs: ["a"] })])
  );
  try {
    const marked = () => ({
      arrows: [...view.container.querySelectorAll("svg [data-plan-link]")].map((arrow) =>
        arrow.getAttribute("stroke-width")
      ),
      highlighted: ["a", "b"].filter((key) => rowOf(view, key).className.includes(pageFocusedRow)),
    });
    const resting = { arrows: ["1.4"], highlighted: [] };
    const onB = { arrows: ["2"], highlighted: ["b"] };
    expect(marked()).toEqual(resting);
    act(() => rowOf(view, "b").focus());
    expect(marked()).toEqual(onB);
    await user.pointer({ keys: "[MouseLeft>]", target: elsewhere });
    expect(document.activeElement).toBe(elsewhere);
    expect(marked(), "the row let go while the press was held").toEqual(onB);
    await user.pointer({ keys: "[/MouseLeft]", target: elsewhere });
    expect(marked(), "the row kept its look once the press ended").toEqual(resting);
    act(() => rowOf(view, "b").focus());
    expect(marked()).toEqual(onB);
    act(() => elsewhere.focus());
    expect(marked(), "the row kept its look after the focus left").toEqual(resting);
  } finally {
    view.unmount();
    elsewhere.remove();
    rects.mockRestore();
  }
});

test("a waiting task draws no need and no waits for line while its need has no name, and draws both once the need is named", async () => {
  const worker = installFakeParseWorker();
  const long = `Index the words. ${"Every word of every document goes in. ".repeat(60)}`;
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { label: long }),
      timelineTask("b", { label: "Rank", needs: ["a"] }),
    ])
  );
  try {
    const said = () => ({
      needs: [...rowOf(view, "b").querySelectorAll("[data-timeline-detail] li")].map(
        (line) => line.textContent
      ),
      waits: rowOf(view, "b").querySelector("[data-timeline-waits]")?.textContent ?? null,
      waitsForAll: rowOf(view, "b").textContent?.includes(TIMELINE_WORDS.waits_for_all),
    });
    await act(() => worker.waitForRequests(1));
    expect(said()).toEqual({ needs: [], waits: null, waitsForAll: false });
    await act(() => worker.answer(0));
    await waitFor(() =>
      expect(said()).toEqual({
        needs: [TIMELINE_WORDS.need("Index the words.")],
        waits: TIMELINE_WORDS.waits_for("Index the words.", 0),
        waitsForAll: true,
      })
    );
  } finally {
    view.unmount();
    restoreParseWorker();
  }
});

test("in the reader's zone the head's ticks stand on the reader's clock across a local midnight, which names its date", () => {
  const zone = process.env.TZ;
  process.env.TZ = "America/Los_Angeles";
  try {
    const view = renderTimeline(
      timelineRead([
        timelineTask("a", {
          done_at: hoursFromNow(-2),
          runs: [timelineRun("implement", -14, -2)],
        }),
      ])
    );
    try {
      const ticks = [...view.container.querySelectorAll("[data-plan-head] [data-plan-tick]")].map(
        (tick) => [tick.getAttribute("data-at"), tick.textContent]
      );
      expect(ticks).toEqual([
        ["2026-11-23T23:00:00.000Z", "15:00"],
        ["2026-11-24T02:00:00.000Z", "18:00"],
        ["2026-11-24T05:00:00.000Z", "21:00"],
        ["2026-11-24T08:00:00.000Z", "Nov 24"],
        ["2026-11-24T11:00:00.000Z", "03:00"],
        ["2026-11-24T14:00:00.000Z", "06:00"],
        ["2026-11-24T17:00:00.000Z", "09:00"],
      ]);
    } finally {
      view.unmount();
    }
  } finally {
    if (zone === undefined) delete process.env.TZ;
    else process.env.TZ = zone;
  }
});

test("in a larger root font the head row draws at most one tick for each 3 rem of its axis column, and never more than 12, less a first tick whose words would stand before the column's start", () => {
  let width = 0;
  const canvas = spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation((() => ({
    font: "",
    measureText: (text: string) => ({ width: text.length }),
  })) as unknown as HTMLCanvasElement["getContext"]);
  const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return DOMRect.fromRect({
      height: 24,
      width: this.parentElement?.hasAttribute("data-plan-head") ? width : 0,
      x: 0,
      y: 0,
    });
  });
  const rootFont = document.documentElement.style.fontSize;
  const read = timelineRead([
    timelineTask("a", { done_at: hoursFromNow(-2), runs: [timelineRun("implement", -60, -2)] }),
  ]);
  const ticksAt = (font: string, column: number) => {
    document.documentElement.style.fontSize = font;
    width = column;
    const view = renderTimeline(read);
    try {
      return view.container.querySelectorAll("[data-plan-head] [data-plan-tick]").length;
    } finally {
      view.unmount();
    }
  };
  try {
    expect([
      ["16px at 1800px", ticksAt("16px", 1800)],
      ["16px at 576px", ticksAt("16px", 576)],
      ["20px at 576px", ticksAt("20px", 576)],
      ["32px at 1800px", ticksAt("32px", 1800)],
      ["32px at 576px", ticksAt("32px", 576)],
      ["32px at 300px", ticksAt("32px", 300)],
    ]).toEqual([
      ["16px at 1800px", 12],
      ["16px at 576px", 11],
      ["20px at 576px", 5],
      ["32px at 1800px", 12],
      ["32px at 576px", 5],
      ["32px at 300px", 2],
    ]);
  } finally {
    document.documentElement.style.fontSize = rootFont;
    rects.mockRestore();
    canvas.mockRestore();
  }
});

test("a run with a result and no end draws at its start as a run whose end is not known, gives no time and no quiet time, and the row's hours and the agents strip say at least", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", {
        runs: [
          timelineRun("implement", -60, -50),
          timelineRun("test", -40, null, { result: "passed", session_id: "tester" }),
        ],
      }),
    ])
  );
  try {
    const row = rowOf(view, "a");
    const names = [...row.querySelectorAll("[data-timeline-run]")].map(
      (mark) => mark.getAttribute("aria-label") ?? ""
    );
    expect(names).toHaveLength(2);
    expect(names[1]?.split(", ").slice(2)).toEqual(["end not known", "passed"]);
    expect(names[1]?.startsWith("Test, started ")).toBe(true);
    expect(names.some((name) => name.includes("0m"))).toBe(false);
    expect(row.querySelector("[data-timeline-hours]")?.textContent).toBe(
      `${TIMELINE_WORDS.at_least("10h")}${TIMELINE_WORDS.of_expected("1h")}`
    );
    expect(row.querySelector("[data-timeline-idle]")).toBeNull();
    expect(view.container.querySelector("[data-timeline-agents] span + span")?.textContent).toBe(
      TIMELINE_WORDS.agents_now(0, 1, true)
    );
  } finally {
    view.unmount();
  }
});

test("a child row whose read left out some of its runs says at least before its hours and its agents, and one whose runs all came says them as they are", () => {
  const row = (omitted: number) => {
    const view = renderTimeline(
      timelineRead([], {
        child_issues: [
          childIssue("A-1", "in_progress", {
            omitted_runs: omitted,
            runs: [
              timelineRun("implement", -5, -3, { session_id: "one" }),
              timelineRun("test", -3, -2, { session_id: "two" }),
            ],
            spans: [statusSpan("in_progress", -6, null)],
          }),
        ],
      })
    );
    try {
      const drawn = rowOf(view, "#A-1");
      return {
        agents: [...drawn.querySelectorAll("[data-timeline-detail] span")].map(
          (line) => line.textContent
        ),
        hours: drawn.querySelector("[data-timeline-hours]")?.textContent,
        quiet: drawn.querySelectorAll('[data-timeline-track] [aria-label="No step running"]')
          .length,
      };
    } finally {
      view.unmount();
    }
  };
  expect(row(1)).toMatchObject({ hours: TIMELINE_WORDS.at_least("3h"), quiet: 0 });
  expect(row(1).agents).toContain(TIMELINE_WORDS.agent_count(2, true));
  expect(row(0)).toMatchObject({ hours: "3h" });
  expect(row(0).agents).toContain(TIMELINE_WORDS.agent_count(2));
  expect(TIMELINE_WORDS.agent_count(2, true)).toBe("at least 2 agents");
});

test("a run with a result and no end: the finish says or sooner, with no range, no chain of late tasks and no red finish line, and only an overdue issue's words are red", () => {
  const dueDay = (at: number) => new Date(at).toLocaleDateString("en-CA");
  const seen = (last: TimelineRun, extra: Partial<IssueTimeline>) =>
    withHeadWidth(1000, () => {
      const task = timelineTask("a", {
        estimate_minutes: 40 * 60,
        runs: [timelineRun("implement", -10, -9), last],
      });
      const view = renderTimeline(timelineRead([task], extra));
      try {
        const line = view.container.querySelector("[data-timeline-finish]");
        const lines = [...view.container.querySelectorAll("[data-plan-finish-line]")];
        const detail = view.container.querySelector("[data-timeline-finish-detail]")?.textContent;
        return {
          chain: view.container.querySelector("[data-plan-late]") !== null,
          detail: [TIMELINE_WORDS.finish_at_once(1, true), TIMELINE_WORDS.finish_sooner].map(
            (words) => detail?.includes(words)
          ),
          label: headMark(view, "finish")?.textContent,
          red: [
            line?.querySelector(".text-page-failed")?.textContent ?? null,
            lines.length > 0 && lines.every((one) => one.classList.contains("border-page-failed")),
          ],
          words: line?.textContent,
        };
      } finally {
        view.unmount();
      }
    });
  const unended = timelineRun("test", -8, null, { result: "passed" });
  const finish = TIMELINE_NOW + 39 * HOUR;
  const sooner = `${TIMELINE_WORDS.finish(day(finish), true)}.`;
  const yesterday = TIMELINE_NOW - 24 * HOUR;
  expect(seen(unended, { due_date: dueDay(TIMELINE_NOW) })).toEqual({
    chain: false,
    detail: [true, true],
    label: TIMELINE_WORDS.finish_edge(day(finish), true),
    red: [null, false],
    words: `${sooner} ${TIMELINE_WORDS.finish_may_be_late(day(TIMELINE_NOW))}`,
  });
  expect(seen(unended, { due_date: dueDay(yesterday) })).toMatchObject({
    chain: false,
    red: [TIMELINE_WORDS.finish_late(day(yesterday)), false],
    words: `${sooner} ${TIMELINE_WORDS.finish_late(day(yesterday))}`,
  });
  const ratio = { median: 1, project: "CORE", q25: 0.5, q75: 2, tasks: 18 };
  expect(seen(unended, { estimate_ratio: ratio }).words).toBe(sooner);
  const known = seen(timelineRun("test", -8, -1), { due_date: dueDay(TIMELINE_NOW) });
  expect(known).toMatchObject({
    chain: true,
    detail: [false, false],
    red: [TIMELINE_WORDS.finish_late(day(TIMELINE_NOW)), true],
    words: `${TIMELINE_WORDS.finish(day(TIMELINE_NOW + 32 * HOUR))}. ${TIMELINE_WORDS.finish_late(day(TIMELINE_NOW))}`,
  });
});

test("a row's hours say at least only for a run they count, and hours not known when they count none", () => {
  const unended = (role: TimelineRun["role"], extra: Partial<TimelineRun> = {}) =>
    timelineRun(role, -1, null, { result: "passed", ...extra });
  const view = renderTimeline(
    timelineRead([
      timelineTask("a", { runs: [timelineRun("implement", -3, -2), unended("plan")] }),
      timelineTask("b", {
        runs: [timelineRun("implement", -3, -2), unended("review", { retrospective: true })],
      }),
      timelineTask("c", { runs: [timelineRun("implement", -3, -2), unended("test")] }),
      timelineTask("d", { runs: [unended("test")] }),
    ])
  );
  try {
    expect(
      ["a", "b", "c", "d"].map(
        (key) => rowOf(view, key).querySelector("[data-timeline-hours]")?.textContent
      )
    ).toEqual([
      `1h${TIMELINE_WORDS.of_expected("1h")}`,
      `1h${TIMELINE_WORDS.of_expected("1h")}`,
      `${TIMELINE_WORDS.at_least("1h")}${TIMELINE_WORDS.of_expected("1h")}`,
      `${TIMELINE_WORDS.hours_not_known} · ${TIMELINE_WORDS.expected("1h")}`,
    ]);
  } finally {
    view.unmount();
  }
});

test("an issue under it whose read left some of its tasks out is never red for going over its estimate", () => {
  const hours = (tasks: number) => {
    const view = renderTimeline(
      timelineRead([childTask("A-1", "c1", { estimate_minutes: 60 })], {
        child_issues: [
          childIssue("A-1", "in_progress", {
            runs: [timelineRun("implement", -3, -1)],
            spans: [statusSpan("in_progress", -6, null)],
            tasks,
          }),
        ],
        omitted_tasks: tasks - 1,
      })
    );
    try {
      const shown = rowOf(view, "#A-1").querySelector("[data-timeline-hours]");
      return [shown?.textContent, shown?.querySelector(".text-page-failed") !== null];
    } finally {
      view.unmount();
    }
  };
  expect(hours(1)).toEqual([`2h${TIMELINE_WORDS.of_expected("1h")}`, true]);
  expect(hours(2)).toEqual(["2h", false]);
});

test("while a run the forecast counts has a result and no end, the finish's only verdict comes from the day it shows, and an open issue past its due day is red Late whatever its forecast", () => {
  const dueDay = (at: number) => new Date(at).toLocaleDateString("en-CA");
  const seen = (tasks: readonly TimelineTask[], extra: Partial<IssueTimeline> = {}) => {
    const view = renderTimeline(timelineRead(tasks, { due_date: dueDay(TIMELINE_NOW), ...extra }));
    try {
      const line = view.container.querySelector("[data-timeline-finish]");
      return [line?.textContent ?? null, line?.querySelector(".text-page-failed")?.textContent];
    } finally {
      view.unmount();
    }
  };
  const run = (to: number | null) => timelineRun("test", -3, to, { result: "passed" });
  const beside = (to: number | null, extra: Partial<TimelineTask> = {}) => [
    timelineTask("y", { done_at: hoursFromNow(-2), runs: [timelineRun("implement", -4, -2)] }),
    timelineTask("a", { estimate_minutes: 180 }),
    timelineTask("b", { estimate_minutes: 180 }),
    timelineTask("x", { estimate_minutes: null, runs: [run(to)], ...extra }),
  ];
  const sooner = (hours: number) =>
    `${TIMELINE_WORDS.finish(day(TIMELINE_NOW + hours * HOUR), true)}.`;
  const mayBeLate = ` ${TIMELINE_WORDS.finish_may_be_late(day(TIMELINE_NOW))}`;
  const uncounted = ` ${TIMELINE_WORDS.finish_uncounted(1, 0)}`;
  const yesterday = TIMELINE_NOW - 24 * HOUR;
  const late = TIMELINE_WORDS.finish_late(day(yesterday));
  expect(seen(beside(-2))).toEqual([
    `${TIMELINE_WORDS.finish(day(TIMELINE_NOW + 3 * HOUR))}.${uncounted}`,
    undefined,
  ]);
  expect(seen(beside(null))).toEqual([`${sooner(6)}${mayBeLate}${uncounted}`, undefined]);
  expect(seen(beside(null, { done_at: hoursFromNow(-1) }))).toEqual([
    `${sooner(6)}${mayBeLate}`,
    undefined,
  ]);
  const quartile = timelineTask("q", {
    estimate_minutes: 240,
    runs: [timelineRun("implement", -10, -9), run(null)],
  });
  const ratio = { median: 1, project: "CORE", q25: 0.5, q75: 2, tasks: 18 };
  expect(seen([quartile], { estimate_ratio: ratio })).toEqual([sooner(3), undefined]);
  const alone = [timelineTask("x", { estimate_minutes: null, runs: [run(null)] })];
  expect(seen(alone, { due_date: dueDay(yesterday) })).toEqual([late, late]);
  expect(seen(beside(null), { due_date: dueDay(yesterday) })).toEqual([
    `${sooner(6)} ${late}${uncounted}`,
    late,
  ]);
});

test("the forecast counts the runs of the issues under it as the read sends them: a started child's run list, the folded spans of the others, and the runs the read leaves out", () => {
  const today = new Date(TIMELINE_NOW).toLocaleDateString("en-CA");
  const seen = (extra: Partial<IssueTimeline>) => {
    const tasks = [
      timelineTask("y", { done_at: hoursFromNow(-2), runs: [timelineRun("implement", -4, -2)] }),
      timelineTask("a", { estimate_minutes: 180 }),
      timelineTask("b", { estimate_minutes: 180 }),
    ];
    const view = renderTimeline(timelineRead(tasks, { due_date: today, ...extra }));
    try {
      const line = view.container.querySelector("[data-timeline-finish]");
      return [line?.textContent ?? null, line?.querySelector(".text-page-failed")?.textContent];
    } finally {
      view.unmount();
    }
  };
  const started = (runs: TimelineRun[], extra: Partial<TimelineChildIssue> = {}) => ({
    child_issues: [
      childIssue("A-1", "in_progress", {
        runs,
        spans: [statusSpan("in_progress", -6, null)],
        ...extra,
      }),
    ],
  });
  const done = { closed_at: hoursFromNow(-1), status: "done" as const };
  const finished = (extra: Partial<IssueTimeline>) => ({
    child_issues: [childIssue("A-1", "done", { closed_at: hoursFromNow(-1), omitted_runs: 0 })],
    ...extra,
  });
  const fits = [`${TIMELINE_WORDS.finish(day(TIMELINE_NOW + 3 * HOUR))}.`, undefined];
  const sooner = [
    `${TIMELINE_WORDS.finish(day(TIMELINE_NOW + 6 * HOUR), true)}. ${TIMELINE_WORDS.finish_may_be_late(day(TIMELINE_NOW))}`,
    undefined,
  ];
  expect(seen(started([timelineRun("test", -3, null, { result: "passed" })]))).toEqual(sooner);
  expect(seen(started([timelineRun("test", -3, -2)]))).toEqual(fits);
  expect(seen(started([timelineRun("test", -8, -7)], { omitted_runs: 1 }))).toEqual(sooner);
  expect(
    seen(
      finished({
        folded_agent_spans: [{ from: hoursFromNow(-3), role: "test", to: hoursFromNow(-2) }],
      })
    )
  ).toEqual(fits);
  expect(seen(finished({ omitted_folded_agent_spans: 1 }))).toEqual(sooner);
  expect(seen(finished({ folded_agent_spans: null }))).toEqual(sooner);
  expect(seen({ child_issues: [childIssue("A-1", "done", done)] })).toEqual([
    `${TIMELINE_WORDS.finish(day(TIMELINE_NOW + 6 * HOUR))}. ${TIMELINE_WORDS.finish_late(day(TIMELINE_NOW))}`,
    TIMELINE_WORDS.finish_late(day(TIMELINE_NOW)),
  ]);
});

test("the key names the outputs of the rows it draws: a started child's, not those of a finished child in its shut fold", () => {
  const keyOf = (child: TimelineChildIssue) => {
    const view = renderTimeline(
      timelineRead(
        [
          timelineTask("a", { runs: [timelineRun("implement", -3, -2)] }),
          timelineTask("a1", { issue_key: child.key, outputs: [timelineDocument("a.md", -2)] }),
        ],
        { child_issues: [child] }
      )
    );
    try {
      return [...view.container.querySelectorAll("[data-timeline-key] li")].map(
        (entry) => entry.textContent
      );
    } finally {
      view.unmount();
    }
  };
  expect(
    keyOf(childIssue("A-1", "in_progress", { spans: [statusSpan("in_progress", -6, null)] }))
  ).toContain(TIMELINE_WORDS.document_key);
  expect(
    keyOf(childIssue("A-1", "done", { closed_at: hoursFromNow(-1), omitted_runs: 0 }))
  ).not.toContain(TIMELINE_WORDS.document_key);
});

test("an open issue past its due day with no task, output or issue under it says the red Late and draws no chart", () => {
  const yesterday = TIMELINE_NOW - 24 * HOUR;
  const seen = (tasks: readonly TimelineTask[], extra: Partial<IssueTimeline> = {}) => {
    const view = renderTimeline(
      timelineRead(tasks, { due_date: new Date(yesterday).toLocaleDateString("en-CA"), ...extra })
    );
    try {
      return [
        view.container.textContent,
        view.container.querySelector("[data-timeline-finish] .text-page-failed")?.textContent,
        view.container.querySelector("[data-plan-head], [data-timeline-task]") !== null,
      ];
    } finally {
      view.unmount();
    }
  };
  const late = TIMELINE_WORDS.finish_late(day(yesterday));
  expect(seen([])).toEqual([late, late, false]);
  expect(seen([timelineTask("x", { estimate_minutes: null })]).slice(1)).toEqual([late, true]);
  expect(seen([], { due_date: new Date(TIMELINE_NOW).toLocaleDateString("en-CA") })).toEqual([
    "",
    undefined,
    false,
  ]);
  expect(seen([], { closed_at: hoursFromNow(-1) })).toEqual(["", undefined, false]);
});
