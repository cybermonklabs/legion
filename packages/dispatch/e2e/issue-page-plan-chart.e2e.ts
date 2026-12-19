/** @stack real the chart is drawn from the plan blocks the real server stores, each task's size
 *  among their attributes, and from the step records Legion's daemon persists through the steps
 *  route, which the server's steps read answers task by task in its own order */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PLAN_WORDS } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createIssue, createIssueArtifact, createProject, putStep } from "./api";
import { gotoIssue } from "./issue-page";
import { DESKTOP, PHONE } from "./issue-page-g";
import { planChart, stepLayouts } from "./issue-page-k";
import { withIssuePage } from "./issue-page-option";
import { type Browser, expect, type Page, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

/**
 * The Plan view's Gantt chart (`web/src/features/issue-page/plan-filter/GanttChart.tsx`), read on
 * the real stack. Each row
 * seeds its issues through `e2e/api.ts` - the issue with its due date, the plan a person uploads,
 * each task's size an attribute of its block, and the step records Legion's daemon writes
 * (`putStep`) - opens a context whose clock reads America/Los_Angeles, fixes the page's clock
 * (`page.clock.setFixedTime`), so the now line and every open row's end stand at one instant,
 * and reads the chart's `data-` marks, never pixels, for its times:
 *
 * - each row `[data-plan-bar-row="<key>"]`, its known end `data-plan-end` and, where it draws no
 *   planned bar, `data-plan-reason`; its label `[data-node-words]`, its facts `[data-plan-facts]`,
 *   whose first part is its estimate in words, and its track `[data-plan-track]`, which draws its
 *   planned bar `[data-plan-bar]`, its actual bar `[data-plan-actual]` and its overrun
 *   `[data-plan-overrun]`, each with `data-from` and `data-to`, and the now line
 *   `[data-plan-now]` and the due mark `[data-plan-due]`, each with `data-at`;
 * - each arrow `svg[data-plan-links] path[data-plan-link="<from> <to>"]`, with `data-from`,
 *   `data-to` and `data-plan-link-warning` where it is in the warning colour;
 * - the head row `[data-plan-head]`, from 761 px up, whose second cell is the axis column the
 *   chart measures, holding each tick's words `[data-plan-tick]`, "Due" and its date
 *   `[data-plan-due]` and "Now" `[data-plan-now]`, each with `data-at`.
 *
 * Each time is an instant as `Date.prototype.toISOString` writes it. A task's size is the `size`
 * attribute of its `plan_task` block, written as a whole number of minutes (`size="60"`), which
 * the chart writes in words (`1h`).
 */

/** The reader's time zone: each row's context runs in it, and the chart names its times in it. */
const ZONE = "America/Los_Angeles";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

/** The project of the issues whose charts the rows read. */
const CHART_PROJECT = "CHART";

/** The Legion task of an issue that runs the default plan, whose row is Legion's run. */
const DEFAULT_TASK = "default";

/** The due date the rows give an issue, and the instant its mark stands at: the end of 25
 *  November in Los Angeles, which is midnight there, 08:00 in UTC. */
const DUE_DATE = "2026-11-25";
const DUE_AT = "2026-11-26T08:00:00.000Z";

/** The two steps the rows' records run: a step's place, its role and its type, as the daemon
 *  writes them. */
const IMPLEMENTING = { role: "implementer", step: 1, type: "implementation" } as const;
const REVIEWING = { role: "reviewer", step: 2, type: "review" } as const;

/** The widths the wide chart is read at: the Contents pane's 1440 and 1024 px, the outer columns'
 *  1241 px and the chart's own 761 px, its narrowest with a head row. */
const WIDE = [1440, 1241, 1024, 761] as const;

/** The widths a screenshot of the wide chart is taken at, for the pull request: the Contents
 *  pane's 1440 and 1024 px and the chart's own 761 px. */
const SHOT_WIDTHS: readonly number[] = [1440, 1024, 761];

/** One plan task block: its id, its attributes and its words. */
function planTask(id: string, attributes: readonly string[], words: string): string {
  return `:::plan_task{#${id}${attributes.map((one) => ` ${one}`).join("")}}\n${words}\n:::\n`;
}

/** The address of the task `id` of `key`'s plan, as a `needs` names it. */
function taskAddress(key: string, id: string): string {
  return `dispatch://${key}/artifact/plan-md#b-${id}`;
}

/** Uploads `key`'s plan of `tasks`, as a person does, and answers the node id of each task by
 *  its block id. */
async function writePlan(
  key: string,
  tasks: readonly {
    readonly attributes: readonly string[];
    readonly id: string;
    readonly words: string;
  }[]
): Promise<Readonly<Record<string, string>>> {
  const plan = await createIssueArtifact(key, {
    content: [
      "How the work is laid out.\n",
      ...tasks.map(({ attributes, id, words }) => planTask(id, attributes, words)),
    ].join("\n"),
    name: "plan.md",
  });
  return Object.fromEntries(tasks.map(({ id }) => [id, blockNodeId(plan.artifact.slug, id)]));
}

/** One run of `step` of the Legion task `task`, from `started`, and ended at `ended` with `result`
 *  where it has ended, as the daemon writes it. */
function stepRun(
  task: string,
  step: typeof IMPLEMENTING | typeof REVIEWING,
  started: string,
  ended?: { readonly at: string; readonly result: "passed" | "stopped" }
) {
  return {
    ...step,
    generation: 1,
    kind: "step" as const,
    started_at: started,
    task,
    ...(ended === undefined ? {} : { ended_at: ended.at, result: ended.result }),
  };
}

/** The merge of the Legion task `task`, from `started` to `ended`, passed. */
function mergeRun(task: string, started: string, ended: string) {
  return {
    ended_at: ended,
    generation: 1,
    kind: "merge" as const,
    result: "passed" as const,
    role: "merger",
    started_at: started,
    step: 0,
    task,
  };
}

/** The day v-plan's records run on, and an instant of it in UTC as the chart's marks write it. */
function onPlanDay(time: string): string {
  return `2026-11-24T${time}:00.000Z`;
}

/** v-plan's now, every row's: 11:00 in Los Angeles. */
const PLAN_NOW = onPlanDay("19:00");

/** The fixed instant the second row's records are placed from, 30 minutes after `PLAN_NOW`: each
 *  of its times is a whole number of minutes from it, as the check names them. It is no event of
 *  the seed. */
const RUNS_AT = onPlanDay("19:30");

/** The instant `minutes` from `RUNS_AT`. */
function fromRuns(minutes: number): string {
  return new Date(Date.parse(RUNS_AT) + minutes * MINUTE).toISOString();
}

interface TimedPlanSeed {
  readonly key: string;
  /** The node id of each of the four tasks. */
  readonly tasks: {
    readonly a: string;
    readonly b: string;
    readonly c: string;
    readonly d: string;
  };
}

/** v-plan's issue, due on `DUE_DATE`: a plan of four tasks, A of an hour, B of two hours needing
 *  A, C with no size and D of 45 minutes needing B; a step record of A from 17:00Z to 18:00Z and
 *  a merge record of it from 18:00Z to 18:10Z, passed; and a step record of B from 18:10Z, still
 *  running. */
async function seedTimedPlan(): Promise<TimedPlanSeed> {
  await createProject({ key: CHART_PROJECT, name: "Plan chart" });
  const issue = await createIssue({
    due_date: DUE_DATE,
    force: true,
    project: CHART_PROJECT,
    title: "A plan drawn on the time it takes",
  });
  const needs = (id: string) => `needs="${taskAddress(issue.key, id)}"`;
  const tasks = await writePlan(issue.key, [
    { attributes: ['size="60"'], id: "a", words: "Lay the track." },
    { attributes: ['size="120"', needs("a")], id: "b", words: "Run the first train." },
    { attributes: [], id: "c", words: "Paint the stations." },
    { attributes: ['size="45"', needs("b")], id: "d", words: "Open the line." },
  ]);
  await putStep(
    issue.key,
    crypto.randomUUID(),
    stepRun("a", IMPLEMENTING, onPlanDay("17:00"), { at: onPlanDay("18:00"), result: "passed" })
  );
  await putStep(
    issue.key,
    crypto.randomUUID(),
    mergeRun("a", onPlanDay("18:00"), onPlanDay("18:10"))
  );
  await putStep(issue.key, crypto.randomUUID(), stepRun("b", IMPLEMENTING, onPlanDay("18:10")));
  return {
    key: issue.key,
    tasks: { a: tasks.a ?? "", b: tasks.b ?? "", c: tasks.c ?? "", d: tasks.d ?? "" },
  };
}

/** One shape on the axis, from one instant to another. */
interface Span {
  readonly from: string;
  readonly to: string;
}

/** One row of the chart as its marks give it. */
interface RowMarks {
  readonly actual: Span | null;
  /** The `data-at` of each due mark its track draws. */
  readonly due: readonly string[];
  readonly end: string | null;
  /** Its estimate in its facts' words: the first part of its facts. */
  readonly estimate: string;
  /** The `data-at` of each now line its track draws. */
  readonly now: readonly string[];
  readonly overrun: Span | null;
  readonly planned: Span | null;
  readonly reason: string | null;
  /** Why its track draws no planned bar. */
  readonly says: string;
  /** Its label's words. */
  readonly words: string;
}

/** Every row the chart draws, by its key (`data-plan-bar-row`). */
function marksByKey(page: Page): Promise<Record<string, RowMarks>> {
  return page.evaluate(() => {
    const text = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    const span = (row: Element, mark: string) => {
      const shape = row.querySelector(`[${mark}]`);
      return shape === null
        ? null
        : { from: shape.getAttribute("data-from") ?? "", to: shape.getAttribute("data-to") ?? "" };
    };
    const instants = (track: Element | null, mark: string) =>
      [...(track?.querySelectorAll(`[${mark}]`) ?? [])].map(
        (line) => line.getAttribute("data-at") ?? ""
      );
    return Object.fromEntries(
      [...document.querySelectorAll("[data-issue-page] [data-plan-chart] [data-plan-bar-row]")].map(
        (row) => {
          const track = row.querySelector("[data-plan-track]");
          return [
            row.getAttribute("data-plan-bar-row") ?? "",
            {
              actual: span(row, "data-plan-actual"),
              due: instants(track, "data-plan-due"),
              end: row.getAttribute("data-plan-end"),
              estimate: text(row.querySelector("[data-plan-facts]")?.firstElementChild ?? null),
              now: instants(track, "data-plan-now"),
              overrun: span(row, "data-plan-overrun"),
              planned: span(row, "data-plan-bar"),
              reason: row.getAttribute("data-plan-reason"),
              says: text(track?.querySelector("[data-plan-track-reason]") ?? null),
              words: text(row.querySelector("[data-node-words]")),
            },
          ];
        }
      )
    );
  });
}

/** One arrow of the chart as its marks give it. */
interface ArrowMarks {
  readonly from: string;
  readonly link: string;
  readonly to: string;
  readonly warning: boolean;
}

/** Every arrow the chart draws, by the keys it joins. */
function chartArrows(page: Page): Promise<ArrowMarks[]> {
  return page.evaluate(() =>
    [
      ...document.querySelectorAll(
        "[data-issue-page] [data-plan-chart] svg[data-plan-links] path[data-plan-link]"
      ),
    ]
      .map((path) => ({
        from: path.getAttribute("data-from") ?? "",
        link: path.getAttribute("data-plan-link") ?? "",
        to: path.getAttribute("data-to") ?? "",
        warning: path.hasAttribute("data-plan-link-warning"),
      }))
      .sort((one, other) => one.link.localeCompare(other.link))
  );
}

/** The computed colour of `key`'s overrun and of the arrow `link`, beside the computed colour of a
 *  probe painted with the page's `--color-page-waiting`, so each reads as the browser resolves it. */
function warningColours(
  page: Page,
  key: string,
  link: string
): Promise<{ arrow: string | null; overrun: string | null; waiting: string }> {
  return page.evaluate(
    ({ key, link }) => {
      const probe = document.createElement("span");
      probe.style.color = "var(--color-page-waiting)";
      document.body.append(probe);
      const waiting = getComputedStyle(probe).color;
      probe.remove();
      const chart = "[data-issue-page] [data-plan-chart]";
      const overrun = document.querySelector(
        `${chart} [data-plan-bar-row="${key}"] [data-plan-overrun]`
      );
      const arrow = document.querySelector(
        `${chart} svg[data-plan-links] path[data-plan-link="${link}"]`
      );
      return {
        arrow: arrow === null ? null : getComputedStyle(arrow).stroke,
        overrun: overrun === null ? null : getComputedStyle(overrun).backgroundColor,
        waiting,
      };
    },
    { key, link }
  );
}

/** What `key`'s actual bar and now line, its overrun and the arrow `link` paint with, beside a
 *  probe painted with each system colour, whether the page reads `forced-colors: active`. */
function forcedPaint(
  page: Page,
  key: string,
  link: string
): Promise<{
  readonly actual: string | null;
  readonly arrow: string | null;
  readonly canvas: string;
  readonly canvasText: string;
  readonly forced: boolean;
  readonly highlight: string;
  readonly now: string | null;
  readonly overrun: string | null;
}> {
  return page.evaluate(
    ({ key, link }) => {
      const system = (colour: string) => {
        const probe = document.createElement("span");
        probe.style.color = colour;
        document.body.append(probe);
        const painted = getComputedStyle(probe).color;
        probe.remove();
        return painted;
      };
      const chart = "[data-issue-page] [data-plan-chart]";
      const row = document.querySelector(`${chart} [data-plan-bar-row="${key}"]`);
      const background = (mark: string) => {
        const shape = row?.querySelector(`[${mark}]`) ?? null;
        return shape === null ? null : getComputedStyle(shape).backgroundColor;
      };
      const arrow = document.querySelector(
        `${chart} svg[data-plan-links] path[data-plan-link="${link}"]`
      );
      return {
        actual: background("data-plan-actual"),
        arrow: arrow === null ? null : getComputedStyle(arrow).stroke,
        canvas: system("Canvas"),
        canvasText: system("CanvasText"),
        forced: matchMedia("(forced-colors: active)").matches,
        highlight: system("Highlight"),
        now: background("data-plan-now"),
        overrun: background("data-plan-overrun"),
      };
    },
    { key, link }
  );
}

/** One of the head row's marks at an instant, "Due" and its date or "Now": its instant and its
 *  words. */
interface HeadMark {
  readonly at: string;
  readonly words: string;
}

/** The head row's axis column (the second cell of `[data-plan-head]`, which the chart measures):
 *  its width, each tick's words with its instant and its box, and "Due" and "Now" with their
 *  instants. */
interface HeadAxis {
  readonly due: HeadMark | null;
  readonly now: HeadMark | null;
  readonly ticks: readonly {
    readonly at: string;
    readonly left: number;
    readonly right: number;
    readonly words: string;
  }[];
  readonly width: number;
}

function headAxis(page: Page): Promise<HeadAxis> {
  return page.evaluate(() => {
    const column = document.querySelector(
      "[data-issue-page] [data-plan-chart] [data-plan-head] > :nth-child(2)"
    );
    const words = (element: Element) => (element.textContent ?? "").replace(/\s+/g, " ").trim();
    const mark = (name: string) => {
      const element = column?.querySelector(`[${name}]`) ?? null;
      return element === null
        ? null
        : { at: element.getAttribute("data-at") ?? "", words: words(element) };
    };
    return {
      due: mark("data-plan-due"),
      now: mark("data-plan-now"),
      ticks: [...(column?.querySelectorAll("[data-plan-tick]") ?? [])].map((tick) => {
        const box = tick.getBoundingClientRect();
        return {
          at: tick.getAttribute("data-at") ?? "",
          left: box.left,
          right: box.right,
          words: words(tick),
        };
      }),
      width: column?.getBoundingClientRect().width ?? 0,
    };
  });
}

/** What breaks R4's rule for `axis`: a column with no tick, more ticks than one for each 48 px of
 *  the column or than 12, and each two ticks whose words overlap. */
function axisFaults(axis: HeadAxis): string[] {
  const allowed = Math.min(12, Math.floor(axis.width / 48));
  const ticks = [...axis.ticks].sort((one, other) => one.left - other.left);
  return [
    ...(ticks.length > 0 ? [] : [`the axis column, ${axis.width} px wide, draws no tick`]),
    ...(ticks.length <= allowed
      ? []
      : [`${ticks.length} ticks on an axis column ${axis.width} px wide, which allows ${allowed}`]),
    ...ticks.flatMap((tick, index) => {
      const next = ticks[index + 1];
      return next === undefined || next.left >= tick.right
        ? []
        : [`the words "${tick.words}" and "${next.words}" overlap`];
    }),
  ];
}

/** What v-plan reads of the ticks at 1440 px: each distinct time between two neighbouring ticks,
 *  in hours, and which of the date "Nov 25" and the hour "12:00" their words hold. */
function ticksAt1440(axis: HeadAxis): { apart: number[]; hold: string[] } {
  const instants = axis.ticks.map((tick) => Date.parse(tick.at)).sort((one, other) => one - other);
  return {
    apart: [
      ...new Set(instants.slice(1).map((at, index) => (at - (instants[index] ?? at)) / HOUR)),
    ],
    hold: ["Nov 25", "12:00"].filter((words) => axis.ticks.some((tick) => tick.words === words)),
  };
}

/** Each shape or phone due label that draws no box or stands outside its track, by its row and
 *  its mark. */
function shapesOutsideTheirTracks(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    [
      ...document.querySelectorAll("[data-issue-page] [data-plan-chart] [data-plan-bar-row]"),
    ].flatMap((row) => {
      const key = row.getAttribute("data-plan-bar-row") ?? "";
      const track = row.querySelector("[data-plan-track]");
      if (track === null) return [`${key} draws no track`];
      const held = track.getBoundingClientRect();
      return [
        ...track.querySelectorAll(
          "[data-plan-bar], [data-plan-actual], [data-plan-now], [data-plan-due], [data-plan-due-label]"
        ),
      ].flatMap((shape) => {
        const box = shape.getBoundingClientRect();
        const mark = shape.getAttributeNames().find((name) => name.startsWith("data-plan-"));
        return box.width > 0 &&
          box.height > 0 &&
          box.left >= held.left - 0.5 &&
          box.right <= held.right + 0.5 &&
          box.top >= held.top - 0.5 &&
          box.bottom <= held.bottom + 0.5
          ? []
          : [
              `${key}'s ${mark} at ${box.left}-${box.right} x ${box.top}-${box.bottom} in a ` +
                `track at ${held.left}-${held.right} x ${held.top}-${held.bottom}`,
            ];
      });
    })
  );
}

/** Writes a screenshot of the page as the reader sees it into the row's own output directory,
 *  named `name` and the project's name, and prints where. */
async function screenshot(page: Page, name: string): Promise<void> {
  const project = test.info().project.name;
  const path = test.info().outputPath(`${name}-${project}.png`);
  await page.screenshot({ path });
  console.log(`PLAN-CHART [${project}] ${name}: ${path}`);
}

/**
 * Alice's page with the new issue page on, in a context that runs in `ZONE` and writes dates in
 * American English, at `viewport`, with the page's clock fixed at `now`: `Date` reads that one
 * instant for the whole row while the page's timers run, so the chart's now line and each open
 * row's end stand there.
 */
async function inTheReadersZone(
  browser: Browser,
  now: number,
  viewport: { readonly height: number; readonly width: number },
  body: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice", { locale: "en-US", timezoneId: ZONE });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize(viewport);
    await page.clock.setFixedTime(now);
    await body(page);
  } finally {
    await context.close();
  }
}

/** Opens `key`'s Plan view, and reads that the page's clock and zone are the row's. */
async function openPlan(page: Page, key: string, now: number): Promise<void> {
  await gotoIssue(page, presetPath(key, "plan"));
  expect(
    await page.evaluate(() => [Intl.DateTimeFormat().resolvedOptions().timeZone, Date.now()]),
    "the page does not read its clock in Los Angeles at the row's fixed instant"
  ).toEqual([ZONE, now]);
}

/** What v-plan's chart draws of each row of `seedTimedPlan` at `PLAN_NOW`, at every width: A's
 *  actual bar from its first record's start to its merge's end, and its planned bar from that
 *  start, an hour long; B's planned bar from A's actual end, two hours long, and its actual bar
 *  from its record's start to now; D's planned bar from B's planned end, 45 minutes long, and no
 *  actual bar; C, with no estimate, no bar, saying so in its facts and its track. Each track's now
 *  line stands at now and its due mark at the end of the due day, and no row runs past its
 *  planned end. */
function timedPlanRows({ tasks }: TimedPlanSeed): Record<string, RowMarks> {
  const span = (from: string, to: string): Span => ({ from: onPlanDay(from), to: onPlanDay(to) });
  const shapes = { due: [DUE_AT], now: [PLAN_NOW], overrun: null } as const;
  return {
    [tasks.a]: {
      ...shapes,
      actual: span("17:00", "18:10"),
      end: onPlanDay("18:10"),
      estimate: "1h",
      planned: span("17:00", "18:00"),
      reason: null,
      says: "",
      words: "Lay the track.",
    },
    [tasks.b]: {
      ...shapes,
      actual: span("18:10", "19:00"),
      end: onPlanDay("20:10"),
      estimate: "2h",
      planned: span("18:10", "20:10"),
      reason: null,
      says: "",
      words: "Run the first train.",
    },
    [tasks.c]: {
      ...shapes,
      actual: null,
      end: null,
      estimate: PLAN_WORDS.no_estimate,
      planned: null,
      reason: "no-estimate",
      says: PLAN_WORDS.no_estimate,
      words: "Paint the stations.",
    },
    [tasks.d]: {
      ...shapes,
      actual: null,
      end: onPlanDay("20:55"),
      estimate: "45m",
      planned: span("20:10", "20:55"),
      reason: null,
      says: "",
      words: "Open the line.",
    },
  };
}

// v-plan, its first row: the chart of a plan whose first task ran and merged and whose second
// runs, at now 2026-11-24T19:00Z, 11:00 in Los Angeles, on an issue due on 25 November. Each task
// draws its estimate as a planned bar and its records as an actual bar at the times
// `timedPlanRows` names, at 1440, 1241, 1024 and 761 px and on the phone, and each track draws
// the now line at now and the due mark at 2026-11-26T08:00Z, the end of 25 November in Los
// Angeles; the arrows run from A to B at 18:10Z and from B to D at 20:10Z, and neither is in the
// warning colour; and the head row names "Now" at now and "Due Nov 25" at
// the due mark. At each width from 761 px the head row's axis column holds no more ticks than one
// for each 48 px of it and than 12, and no two ticks' words overlap (R4); at 1440 px the ticks
// stand 6 hours apart and their words hold "Nov 25" and "12:00"; and the page does not scroll
// sideways (R7). A screenshot is taken at 1440, 1024 and 761 px and on the phone.
// SLOW(>=2s): one seeded plan read at four widths and on the phone, a screenshot at four of them.
test("the Plan view's chart draws each task's estimate as its planned bar and its step records as its actual bar, with the arrows, the now line, the due mark and the axis in the reader's zone @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedTimedPlan();
  const { a, b, d } = seeded.tasks;
  const drawn = timedPlanRows(seeded);
  const arrows: ArrowMarks[] = [
    {
      from: onPlanDay("18:10"),
      link: `${a} ${b}`,
      to: onPlanDay("18:10"),
      warning: false,
    },
    {
      from: onPlanDay("20:10"),
      link: `${b} ${d}`,
      to: onPlanDay("20:10"),
      warning: false,
    },
  ].sort((one, other) => one.link.localeCompare(other.link));
  const project = test.info().project.name;
  await inTheReadersZone(browser, Date.parse(PLAN_NOW), DESKTOP, async (page) => {
    await openPlan(page, seeded.key, Date.parse(PLAN_NOW));
    for (const width of WIDE) {
      const where = `at ${width} px`;
      await page.setViewportSize({ height: DESKTOP.height, width });
      await expect
        .poll(() => marksByKey(page), {
          message: `${where} the chart does not draw each task's bars, end, reason, now line and due mark at v-plan's times`,
        })
        .toEqual(drawn);
      await expect
        .poll(() => chartArrows(page), {
          message: `${where} the chart does not draw one blocked-by arrow from A to B and one from B to D, neither a warning`,
        })
        .toEqual(arrows);
      await expect
        .poll(async () => axisFaults(await headAxis(page)), {
          message: `${where} the axis draws no tick, more ticks than its column allows, or ticks whose words overlap`,
        })
        .toEqual([]);
      if (width === 1440) {
        await expect
          .poll(async () => ticksAt1440(await headAxis(page)), {
            message: `${where} the ticks do not stand 6 hours apart, or their words do not hold the date Nov 25 and the hour 12:00`,
          })
          .toEqual({ apart: [6], hold: ["Nov 25", "12:00"] });
      }
      const axis = await headAxis(page);
      // The axis, printed so what the chart drew is on the record when the row passes too.
      console.log(
        `PLAN-CHART [${project}] ${where} the axis column is ${axis.width.toFixed(1)} px wide and ` +
          `draws ${axis.ticks.length} ticks: ${axis.ticks.map((tick) => `${tick.words} (${tick.at})`).join(", ")}`
      );
      expect(axis.now, `${where} the head row does not name now at 19:00Z`).toEqual({
        at: PLAN_NOW,
        words: PLAN_WORDS.now,
      });
      expect(
        axis.due,
        `${where} the head row does not name the due date Nov 25 at the end of that day in Los Angeles`
      ).toEqual({ at: DUE_AT, words: `${PLAN_WORDS.due} Nov 25` });
      await assertPageFits(page);
      if (SHOT_WIDTHS.includes(width))
        await screenshot(page, `plan-chart-${width}x${DESKTOP.height}`);
    }
    await page.setViewportSize(PHONE);
    await expect(
      planChart(page).locator("[data-plan-head]"),
      "the chart draws its head row on the phone"
    ).toBeHidden();
    await expect
      .poll(() => marksByKey(page), {
        message:
          "on the phone the chart does not draw each task's bars, now line and due mark at the wide chart's times",
      })
      .toEqual(drawn);
    await assertPageFits(page);
    await screenshot(page, "plan-chart-phone");
  });
});

/** What `seedLegionRuns` wrote: each issue's key and the node ids of its plan's tasks by block
 *  id. */
interface LegionRunsSeed {
  readonly defaultPlan: { readonly key: string; readonly tasks: Readonly<Record<string, string>> };
  readonly ownersPlan: { readonly key: string; readonly tasks: Readonly<Record<string, string>> };
  readonly replaced: { readonly key: string; readonly tasks: Readonly<Record<string, string>> };
  readonly warned: { readonly key: string; readonly tasks: Readonly<Record<string, string>> };
}

/**
 * v-plan's second row, the root's check k6, with each time a whole number of minutes from
 * `RUNS_AT` (`fromRuns`): an issue due on `DUE_DATE` that runs the default plan, whose plan holds
 * A of 30 minutes, B of 15 needing A, C with no size and D of 45 needing B, with two step records
 * of its task `default`, the first from less 3 h to less 2 h, passed, and the second from less
 * 2 h, still running; an issue that runs an owner's plan of one task `t` of an hour, with a step
 * record of `t` from less 4 h to less 3 h and its merge from less 3 h to less 2 h 50 min; and an
 * issue that runs an owner's plan of one task `t2` of an hour, whose `default` ran from less 5 h
 * to less 4 h and stopped, and whose `t2` has run from less 3 h, an hour after that stop; and an
 * issue that runs an owner's plan of P of 30 minutes, running from less 2 h 30 min, two hours
 * before now, and Q with no size, which needs P and has run from less 1 h 30 min.
 */
async function seedLegionRuns(): Promise<LegionRunsSeed> {
  await createProject({ key: CHART_PROJECT, name: "Plan chart" });
  const runs = await createIssue({
    due_date: DUE_DATE,
    force: true,
    project: CHART_PROJECT,
    title: "A plan Legion runs as one task",
  });
  const needs = (id: string) => `needs="${taskAddress(runs.key, id)}"`;
  const defaultTasks = await writePlan(runs.key, [
    { attributes: ['size="30"'], id: "ta", words: "Survey the route." },
    { attributes: ['size="15"', needs("ta")], id: "tb", words: "Stake the route out." },
    { attributes: [], id: "tc", words: "Name the stops." },
    { attributes: ['size="45"', needs("tb")], id: "td", words: "Open the route." },
  ]);
  await putStep(
    runs.key,
    crypto.randomUUID(),
    stepRun(DEFAULT_TASK, IMPLEMENTING, fromRuns(-180), { at: fromRuns(-120), result: "passed" })
  );
  await putStep(runs.key, crypto.randomUUID(), stepRun(DEFAULT_TASK, REVIEWING, fromRuns(-120)));

  const owned = await createIssue({
    force: true,
    project: CHART_PROJECT,
    title: "A plan its owner wrote",
  });
  const ownersTasks = await writePlan(owned.key, [
    { attributes: ['size="60"'], id: "t", words: "Lay the siding." },
  ]);
  await putStep(
    owned.key,
    crypto.randomUUID(),
    stepRun("t", IMPLEMENTING, fromRuns(-240), { at: fromRuns(-180), result: "passed" })
  );
  await putStep(owned.key, crypto.randomUUID(), mergeRun("t", fromRuns(-180), fromRuns(-170)));

  const replaced = await createIssue({
    force: true,
    project: CHART_PROJECT,
    title: "A plan written after Legion's run stopped",
  });
  const replacedTasks = await writePlan(replaced.key, [
    { attributes: ['size="60"'], id: "t2", words: "Relay the siding." },
  ]);
  await putStep(
    replaced.key,
    crypto.randomUUID(),
    stepRun(DEFAULT_TASK, IMPLEMENTING, fromRuns(-300), { at: fromRuns(-240), result: "stopped" })
  );
  await putStep(replaced.key, crypto.randomUUID(), stepRun("t2", IMPLEMENTING, fromRuns(-180)));

  const warned = await createIssue({
    force: true,
    project: CHART_PROJECT,
    title: "A plan whose second task started before its first ended",
  });
  const warnedTasks = await writePlan(warned.key, [
    { attributes: ['size="30"'], id: "tp", words: "Pour the platform." },
    {
      attributes: [`needs="${taskAddress(warned.key, "tp")}"`],
      id: "tq",
      words: "Paint the platform.",
    },
  ]);
  await putStep(warned.key, crypto.randomUUID(), stepRun("tp", IMPLEMENTING, fromRuns(-150)));
  await putStep(warned.key, crypto.randomUUID(), stepRun("tq", IMPLEMENTING, fromRuns(-90)));

  return {
    defaultPlan: { key: runs.key, tasks: defaultTasks },
    ownersPlan: { key: owned.key, tasks: ownersTasks },
    replaced: { key: replaced.key, tasks: replacedTasks },
    warned: { key: warned.key, tasks: warnedTasks },
  };
}

// v-plan's second row, the root's check k6, at now `PLAN_NOW`, `RUNS_AT` less 30 minutes. On the
// issue that runs the default plan, which draws its four tasks and the row "Legion's run" and no
// other row, "Legion's run" runs from its first record's start to now; A, which Legion runs as
// part of that run, plans from its start, and its known end is now, since it is open and past its
// planned end; B plans from A's end, which is now, and D from B's planned end; C says "No
// estimate"; and each track draws the due mark at the end of the due day. On the issue that runs
// an owner's plan, T's actual bar runs from its step record's start to its merge record's end,
// beside its planned bar, and no other row stands for its Legion task. On the third issue, whose
// `default` stopped and whose owner's task started an hour later, "Legion's run" ends at the end
// of its stopped record, and T2's actual bar runs from its record's start to now; it draws those
// two rows alone. Each of these three issues is read at 1440x900 and then on the phone, which
// draws the same rows in the same order with the same marks, and a screenshot is taken of each at
// both sizes. On the fourth issue, at 1440x900, P runs past its planned end, so it draws an
// overrun to now, and Q started while P was open, so the arrow from P to Q warns; both are drawn
// in the page's waiting colour, as the browser computes it, and the arrow is dashed. Under forced
// colours, P's actual bar and the now line take the system's text colour, and P's overrun and the
// arrow its highlight, so none paints like the page under it.
// SLOW(>=2s): four issues seeded with their plans and records, and four Plan views read, three of
// them at two sizes with a screenshot at each.
test("the Plan view's chart plans the default plan's tasks from Legion's run, draws an owner's task from its records, ends a stopped run a later task replaced, and draws an overrun and a warning arrow in the page's waiting colour @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedLegionRuns();
  const now = Date.parse(PLAN_NOW);
  const span = (from: number, to: number): Span => ({ from: fromRuns(from), to: fromRuns(to) });
  const keysOf = async (page: Page) => Object.keys(await marksByKey(page)).sort();
  await inTheReadersZone(browser, now, DESKTOP, async (page) => {
    // Opens `key`'s Plan view at 1440x900, where `wide` reads what k6 names of it, and takes a
    // screenshot; then reads that the phone draws the same rows in the same order with the same
    // marks, and takes a screenshot there.
    const atBothSizes = async (key: string, name: string, wide: () => Promise<void>) => {
      await page.setViewportSize(DESKTOP);
      await openPlan(page, key, now);
      await wide();
      const drawn = Object.entries(await marksByKey(page));
      await assertPageFits(page);
      await screenshot(page, `plan-chart-k6-${name}-${DESKTOP.width}x${DESKTOP.height}`);
      await page.setViewportSize(PHONE);
      await expect(
        planChart(page).locator("[data-plan-head]"),
        `on the phone the ${name} issue's chart draws its head row`
      ).toBeHidden();
      await expect
        .poll(async () => Object.entries(await marksByKey(page)), {
          message: `on the phone the ${name} issue's chart does not draw the rows it draws at 1440 px, in the same order, with the same marks`,
        })
        .toEqual(drawn);
      await assertPageFits(page);
      await screenshot(page, `plan-chart-k6-${name}-phone`);
    };

    const { ta, tb, tc, td } = seeded.defaultPlan.tasks;
    const due = [DUE_AT];
    await atBothSizes(seeded.defaultPlan.key, "default-plan", async () => {
      await expect
        .poll(() => keysOf(page), {
          message:
            "the issue that runs the default plan does not draw its four tasks and Legion's run, and no other row",
        })
        .toEqual([DEFAULT_TASK, ta ?? "", tb ?? "", tc ?? "", td ?? ""].sort());
      await expect
        .poll(() => marksByKey(page), {
          message:
            "Legion's run does not run from its first record to now, A does not plan from its start " +
            "and end now, B does not plan from A's end, D from B's end, C does not say no estimate, " +
            "or a track draws no due mark at the end of the due day",
        })
        .toMatchObject({
          [DEFAULT_TASK]: { actual: span(-180, -30), due, words: PLAN_WORDS.legion_run },
          [ta ?? ""]: {
            due,
            end: fromRuns(-30),
            planned: span(-180, -150),
            words: "Survey the route.",
          },
          [tb ?? ""]: {
            due,
            end: fromRuns(-15),
            planned: span(-30, -15),
            words: "Stake the route out.",
          },
          [tc ?? ""]: {
            due,
            estimate: PLAN_WORDS.no_estimate,
            planned: null,
            reason: "no-estimate",
            says: PLAN_WORDS.no_estimate,
            words: "Name the stops.",
          },
          [td ?? ""]: { due, end: fromRuns(30), planned: span(-15, 30), words: "Open the route." },
        });
    });

    const { t } = seeded.ownersPlan.tasks;
    await atBothSizes(seeded.ownersPlan.key, "owners-plan", async () => {
      await expect
        .poll(() => marksByKey(page), {
          message:
            "T's actual bar does not run from its step record's start to its merge's end, beside its planned bar",
        })
        .toMatchObject({
          [t ?? ""]: {
            actual: span(-240, -170),
            planned: span(-240, -180),
            words: "Lay the siding.",
          },
        });
      expect(await keysOf(page), "a row other than T's stands for T's Legion task").toEqual([t]);
    });

    const { t2 } = seeded.replaced.tasks;
    await atBothSizes(seeded.replaced.key, "replaced-run", async () => {
      await expect
        .poll(() => marksByKey(page), {
          message:
            "Legion's run, which stopped before T2 started, does not end at its stopped record's end, " +
            "or T2's actual bar does not run from its record's start to now",
        })
        .toMatchObject({
          [DEFAULT_TASK]: {
            actual: span(-300, -240),
            end: fromRuns(-240),
            words: PLAN_WORDS.legion_run,
          },
          [t2 ?? ""]: { actual: span(-180, -30), words: "Relay the siding." },
        });
      expect(
        await keysOf(page),
        "the third issue draws a row other than T2's and Legion's run"
      ).toEqual([DEFAULT_TASK, t2 ?? ""].sort());
    });

    const { tp, tq } = seeded.warned.tasks;
    const link = `${tp ?? ""} ${tq ?? ""}`;
    await page.setViewportSize(DESKTOP);
    await openPlan(page, seeded.warned.key, now);
    await expect
      .poll(() => marksByKey(page), {
        message:
          "P does not draw its overrun from its planned end to now, or Q does not draw its actual bar from its start to now",
      })
      .toMatchObject({
        [tp ?? ""]: {
          actual: span(-150, -30),
          overrun: span(-120, -30),
          planned: span(-150, -120),
        },
        [tq ?? ""]: { actual: span(-90, -30), reason: "no-estimate" },
      });
    expect(
      (await chartArrows(page)).map((arrow) => [arrow.link, arrow.warning]),
      "the arrow from P to Q, which started while P was open, does not warn"
    ).toEqual([[link, true]]);
    const colours = await warningColours(page, tp ?? "", link);
    expect(
      { arrow: colours.arrow, overrun: colours.overrun },
      "P's overrun or the arrow from P to Q is not in the page's waiting colour"
    ).toEqual({ arrow: colours.waiting, overrun: colours.waiting });
    await expect(
      planChart(page).locator(`svg[data-plan-links] path[data-plan-link="${link}"]`),
      "the arrow from P to Q, which warns, is not dashed"
    ).not.toHaveCSS("stroke-dasharray", "none");

    await page.emulateMedia({ forcedColors: "active" });
    const forced = await forcedPaint(page, tp ?? "", link);
    expect(forced.forced, "the page does not read forced colours").toBe(true);
    expect(
      [forced.canvasText, forced.highlight],
      "the system's text colour or its highlight is the colour of the page under the chart"
    ).not.toContain(forced.canvas);
    expect(
      { actual: forced.actual, arrow: forced.arrow, now: forced.now, overrun: forced.overrun },
      "under forced colours P's actual bar or the now line is not in the system's text colour, or P's overrun or the arrow from P to Q is not in its highlight"
    ).toEqual({
      actual: forced.canvasText,
      arrow: forced.highlight,
      now: forced.canvasText,
      overrun: forced.highlight,
    });
    await page.emulateMedia({ forcedColors: "none" });
  });
});

// v7: the chart of v-plan's first row, its seed and its clock, on the phone and at 320 px. Each
// row is a card with its 4 px left edge, and the chart draws no head row and no arrow; each card's
// track draws its row's bars, the now line and the due mark at the wide chart's times
// (`timedPlanRows`), each inside the track, with visible Due and date words beside the due mark;
// C's card says "No estimate" and each other card names its estimate; and the page does not
// scroll sideways at either width (R7).
// SLOW(>=2s): one seeded plan read as cards at two phone widths.
test("on a phone the Plan view's chart draws each task as a card whose track holds its bars, the now line and the due mark at the wide chart's times @phone @phone-only", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedTimedPlan();
  const drawn = timedPlanRows(seeded);
  await inTheReadersZone(browser, Date.parse(PLAN_NOW), PHONE, async (page) => {
    await openPlan(page, seeded.key, Date.parse(PLAN_NOW));
    for (const width of [PHONE.width, 320]) {
      const where = `at ${width} px`;
      await page.setViewportSize({ height: PHONE.height, width });
      await expect
        .poll(() => marksByKey(page), {
          message: `${where} a card's track does not draw its row's bars, the now line and the due mark at the wide chart's times`,
        })
        .toEqual(drawn);
      await expect(
        planChart(page).locator("[data-plan-head]"),
        `${where} the chart draws its head row`
      ).toBeHidden();
      await expect(
        planChart(page).locator("svg[data-plan-links] path:visible"),
        `${where} the chart draws an arrow`
      ).toHaveCount(0);
      for (const key of Object.keys(drawn)) {
        const label = planChart(page).locator(`[data-plan-bar-row="${key}"] [data-plan-due-label]`);
        await expect(label, `${where} ${key}'s due label is not visible`).toBeVisible();
        await expect(label).toHaveText(`${PLAN_WORDS.due} Nov 25`);
        await expect(label).toHaveAttribute("data-at", DUE_AT);
        await assertWhole(label);
        expect(
          await label.evaluate((element) => {
            const mark = element.closest("[data-plan-track]")?.querySelector("[data-plan-due]");
            if (mark === null || mark === undefined) return null;
            const line = mark.getBoundingClientRect();
            const words = element.getBoundingClientRect();
            return Math.min(Math.abs(words.left - line.left), Math.abs(words.right - line.left));
          }),
          `${where} ${key}'s due words do not meet their mark`
        ).toBeLessThanOrEqual(1.5);
      }
      expect(
        (await stepLayouts(page)).map((card) => [card.id, card.row.borderLeftWidth]).sort(),
        `${where} a row is no card with its 4 px left edge`
      ).toEqual(
        Object.keys(drawn)
          .map((id) => [id, "4px"])
          .sort()
      );
      expect(
        await shapesOutsideTheirTracks(page),
        `${where} a card's track does not hold its bars, its now line, its due mark and its due label`
      ).toEqual([]);
      await assertPageFits(page);
    }
  });
});
