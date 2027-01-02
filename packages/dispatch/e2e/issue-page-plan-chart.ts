import { presetPath } from "../web/src/features/issue-page/issue-address";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createIssue, createIssueArtifact, createProject, putStep } from "./api";
import { gotoIssue } from "./issue-page";
import { planChart } from "./issue-page-k";
import { withDetailsShut, withIssuePage } from "./issue-page-option";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * What the rows of `e2e/issue-page-plan-chart.e2e.ts` seed and read of the Plan view's Gantt chart
 * (`web/src/features/issue-page/plan-filter/GanttChart.tsx`) on the real stack. Each row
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
export const DEFAULT_TASK = "default";

/** The due date the rows give an issue, and the instant its mark stands at: the end of 25
 *  November in Los Angeles, which is midnight there, 08:00 in UTC. */
const DUE_DATE = "2026-11-25";
export const DUE_AT = "2026-11-26T08:00:00.000Z";

/** The two steps the rows' records run: a step's place, its role and its type, as the daemon
 *  writes them. */
const IMPLEMENTING = { role: "implementer", step: 1, type: "implementation" } as const;
const REVIEWING = { role: "reviewer", step: 2, type: "review" } as const;

/** The widths the wide chart is read at: the Contents pane's 1440 and 1024 px, the outer columns'
 *  1241 px and the chart's own 761 px, its narrowest with a head row. */
export const WIDE = [1440, 1241, 1024, 761] as const;

/** The widths a screenshot of the wide chart is taken at, for the pull request: the Contents
 *  pane's 1440 and 1024 px and the chart's own 761 px. */
export const SHOT_WIDTHS: readonly number[] = [1440, 1024, 761];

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
export function onPlanDay(time: string): string {
  return `2026-11-24T${time}:00.000Z`;
}

/** v-plan's now, every row's: 11:00 in Los Angeles. */
export const PLAN_NOW = onPlanDay("19:00");

/** The fixed instant the second row's records are placed from, 30 minutes after `PLAN_NOW`: each
 *  of its times is a whole number of minutes from it, as the check names them. It is no event of
 *  the seed. */
const RUNS_AT = onPlanDay("19:30");

/** The instant `minutes` from `RUNS_AT`. */
export function fromRuns(minutes: number): string {
  return new Date(Date.parse(RUNS_AT) + minutes * MINUTE).toISOString();
}

export interface TimedPlanSeed {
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
export async function seedTimedPlan(): Promise<TimedPlanSeed> {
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
export interface Span {
  readonly from: string;
  readonly to: string;
}

/** One row of the chart as its marks give it. */
export interface RowMarks {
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
export function marksByKey(page: Page): Promise<Record<string, RowMarks>> {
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
export interface ArrowMarks {
  readonly from: string;
  readonly link: string;
  readonly to: string;
  readonly warning: boolean;
}

/** Every arrow the chart draws, by the keys it joins. */
export function chartArrows(page: Page): Promise<ArrowMarks[]> {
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
export function warningColours(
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
export function forcedPaint(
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

export function coveredTicks(page: Page): Promise<string[]> {
  return planChart(page)
    .locator("[data-plan-head] [data-plan-tick]")
    .evaluateAll((drawn) => {
      const ticks = drawn
        .map((one) => ({ box: one.getBoundingClientRect(), words: one.textContent }))
        .sort((one, other) => one.box.right - other.box.right);
      if (ticks.length < 2) return [`nothing read: the head row draws ${ticks.length} ticks`];
      return ticks.slice(1).flatMap(({ box, words }, index) => {
        const before = ticks[index];
        const over = before === undefined ? 0 : before.box.right - box.left;
        return over > 0.5 ? [`${words} covers ${over.toFixed(1)} px of ${before?.words}`] : [];
      });
    });
}

export function headAxis(page: Page): Promise<HeadAxis> {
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
export function axisFaults(axis: HeadAxis): string[] {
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
export function ticksAt1440(axis: HeadAxis): { apart: number[]; hold: string[] } {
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
export function shapesOutsideTheirTracks(page: Page): Promise<string[]> {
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
export async function screenshot(page: Page, name: string): Promise<void> {
  const project = test.info().project.name;
  const path = test.info().outputPath(`${name}-${project}.png`);
  await page.screenshot({ path });
  console.log(`PLAN-CHART [${project}] ${name}: ${path}`);
}

/**
 * Alice's page with the new issue page on, in a context that runs in `ZONE` and writes dates in
 * `locale`, at `viewport`, with the page's clock fixed at `now`: `Date` reads that one instant for
 * the whole row while the page's timers run, so the chart's now line and each open row's end stand
 * there.
 */
export async function inTheReadersZone(
  browser: Browser,
  now: number,
  viewport: { readonly height: number; readonly width: number },
  body: (page: Page) => Promise<void>,
  locale = "en-US"
): Promise<void> {
  const context = await asUser(browser, "alice", { locale, timezoneId: ZONE });
  try {
    await withIssuePage(context, "alice");
    await withDetailsShut(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize(viewport);
    await page.clock.setFixedTime(now);
    await body(page);
  } finally {
    await context.close();
  }
}

/** Opens `key`'s Plan view, and reads that the page's clock and zone are the row's. */
export async function openPlan(page: Page, key: string, now: number): Promise<void> {
  await gotoIssue(page, presetPath(key, "plan"));
  expect(
    await page.evaluate(() => [Intl.DateTimeFormat().resolvedOptions().timeZone, Date.now()]),
    "the page does not read its clock in Los Angeles at the row's fixed instant"
  ).toEqual([ZONE, now]);
}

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
export async function seedLegionRuns(): Promise<LegionRunsSeed> {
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
