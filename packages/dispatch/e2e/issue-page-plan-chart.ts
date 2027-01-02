import { presetPath } from "../web/src/features/issue-page/issue-address";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createIssue, createIssueArtifact, createProject, putStep } from "./api";
import { gotoIssue } from "./issue-page";
import { planChart } from "./issue-page-k";
import { withIssuePage } from "./issue-page-option";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

const ZONE = "America/Los_Angeles";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

const CHART_PROJECT = "CHART";

export const DEFAULT_TASK = "default";

const DUE_DATE = "2026-11-25";
export const DUE_AT = "2026-11-26T08:00:00.000Z";

const IMPLEMENTING = { role: "implementer", step: 1, type: "implementation" } as const;
const REVIEWING = { role: "reviewer", step: 2, type: "review" } as const;

export const WIDE = [1440, 1241, 1024, 761] as const;

export const SHOT_WIDTHS: readonly number[] = [1440, 1024, 761];

function planTask(id: string, attributes: readonly string[], words: string): string {
  return `:::plan_task{#${id}${attributes.map((one) => ` ${one}`).join("")}}\n${words}\n:::\n`;
}

function taskAddress(key: string, id: string): string {
  return `dispatch://${key}/artifact/plan-md#b-${id}`;
}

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

export function onPlanDay(time: string): string {
  return `2026-11-24T${time}:00.000Z`;
}

export const PLAN_NOW = onPlanDay("19:00");

const RUNS_AT = onPlanDay("19:30");

export function fromRuns(minutes: number): string {
  return new Date(Date.parse(RUNS_AT) + minutes * MINUTE).toISOString();
}

export interface TimedPlanSeed {
  readonly key: string;
  readonly tasks: {
    readonly a: string;
    readonly b: string;
    readonly c: string;
    readonly d: string;
  };
}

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

export interface Span {
  readonly from: string;
  readonly to: string;
}

export interface RowMarks {
  readonly actual: Span | null;
  readonly due: readonly string[];
  readonly end: string | null;
  readonly estimate: string;
  readonly now: readonly string[];
  readonly overrun: Span | null;
  readonly planned: Span | null;
  readonly reason: string | null;
  readonly says: string;
  readonly words: string;
}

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

export interface ArrowMarks {
  readonly from: string;
  readonly link: string;
  readonly to: string;
  readonly warning: boolean;
}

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

interface HeadMark {
  readonly at: string;
  readonly words: string;
}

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

export function ticksAt1440(axis: HeadAxis): { apart: number[]; hold: string[] } {
  const instants = axis.ticks.map((tick) => Date.parse(tick.at)).sort((one, other) => one - other);
  return {
    apart: [
      ...new Set(instants.slice(1).map((at, index) => (at - (instants[index] ?? at)) / HOUR)),
    ],
    hold: ["Nov 25", "12:00"].filter((words) => axis.ticks.some((tick) => tick.words === words)),
  };
}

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

export async function screenshot(page: Page, name: string): Promise<void> {
  const project = test.info().project.name;
  const path = test.info().outputPath(`${name}-${project}.png`);
  await page.screenshot({ path });
  console.log(`PLAN-CHART [${project}] ${name}: ${path}`);
}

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
    const page = await context.newPage();
    await page.setViewportSize(viewport);
    await page.clock.setFixedTime(now);
    await body(page);
  } finally {
    await context.close();
  }
}

export async function openPlan(page: Page, key: string, now: number): Promise<void> {
  await gotoIssue(page, presetPath(key, "plan"));
  expect(
    await page.evaluate(() => [Intl.DateTimeFormat().resolvedOptions().timeZone, Date.now()]),
    "the page does not read its clock in Los Angeles at the row's fixed instant"
  ).toEqual([ZONE, now]);
}

interface LegionRunsSeed {
  readonly defaultPlan: { readonly key: string; readonly tasks: Readonly<Record<string, string>> };
  readonly ownersPlan: { readonly key: string; readonly tasks: Readonly<Record<string, string>> };
  readonly replaced: { readonly key: string; readonly tasks: Readonly<Record<string, string>> };
  readonly warned: { readonly key: string; readonly tasks: Readonly<Record<string, string>> };
}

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
