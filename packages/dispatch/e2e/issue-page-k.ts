import type { Locator, Page } from "@playwright/test";

import { createIssue, createIssueArtifact, createProject } from "./api";
import { specBlockRef } from "./issue-layout-seed-text";
import { issuePage } from "./issue-page";

/**
 * What the Plan view's rows read of the view, and the one plan they seed themselves: the chart,
 * the one control that switches it to the ordered steps (`web/src/features/issue-page/
 * plan-filter/PlanFilterBody.tsx`, `PlanChart.tsx`), and the box both stand in. The steps are the
 * outline's own rows, which `e2e/issue-page-g.ts` reads.
 *
 * - **The box** `[data-plan-body]`, which holds the header `[data-view-header]` with the count
 *   `[data-plan-count]` and the control, and the chart or the steps.
 * - **The control** `[data-plan-switch]`, a `group` named "Plan": the two buttons
 *   `[data-plan-view="chart"]` and `[data-plan-view="steps"]`, the one that is on carrying
 *   `aria-pressed="true"`.
 * - **The chart** `[data-plan-chart]` (dispatch://INFRA-6968's design part 5.5), at every width
 *   one line a step: a step's row is `[data-plan-bar-row]`, a `treeitem` with `data-node-id`, its
 *   place in the order `data-plan-place`, and `data-plan-chain-start` where a chain of steps that
 *   needs nothing of the rows above begins. Its label `[data-plan-label]` holds the place and the
 *   step's first line `[data-plan-words]`, and the 120 px cell at its right `[data-plan-track]`
 *   says why it draws no bar ("No estimate", "after 12"). A press opens the row in place
 *   (`aria-expanded`), which draws `[data-plan-opened]`: the step's words whole
 *   `[data-plan-text]`, and its facts `[data-plan-facts]` - its size `[data-plan-size]`, each
 *   task it needs `[data-plan-need]` by that task's node id, and each statement it serves
 *   `[data-plan-serve]`, a link to it. A cycle's row is `[data-plan-cycle-row]`, a `treeitem`
 *   whose `data-node-id` is the task it stands for and whose attribute holds every task of it,
 *   around its one line `[data-plan-cycle]`. The lines of what the focused row needs are
 *   `svg[data-plan-links] path[data-plan-link="<needed id> <id>"]`, for that row alone.
 * - **The seed** `seedPlanMarks`: a plan whose first task's words are bold and numbered, as a
 *   written plan's often are, written through `e2e/api.ts` alone.
 */

/** One row of the Plan view's chart, as the page draws it: a step, or a cycle's one line. */
export interface ChartRow {
  /** The row's height, in CSS pixels. */
  readonly height: number;
  /** The step's node id, or for a cycle the task it stands for. */
  readonly id: string;
  readonly kind: "bar" | "cycle";
  /** The tasks it needs, by node id, which the row draws once it is opened. */
  readonly needs: readonly string[];
  /** Whether the row is opened in place. */
  readonly opened: boolean;
  /** Its place in the plan's order. */
  readonly place: number;
  /** The words of each statement it serves, which the row draws once it is opened. */
  readonly serves: readonly string[];
  /** What its cell at the row's right says, and the cell's width and its gap to the row's right
   *  edge. */
  readonly track: { readonly gap: number; readonly width: number; readonly words: string };
}

/** Every row of the Plan view's chart, in the order it is drawn. */
export function planChartRows(page: Page): Promise<ChartRow[]> {
  return page.evaluate(() => {
    const text = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    return [
      ...document.querySelectorAll(
        "[data-plan-chart] :is([data-plan-bar-row], [data-plan-cycle-row])"
      ),
    ].map((row) => {
      const box = row.getBoundingClientRect();
      const track = row.querySelector("[data-plan-track]");
      const cell = track?.getBoundingClientRect();
      return {
        height: box.height,
        id: row.getAttribute("data-node-id") ?? "",
        kind: row.hasAttribute("data-plan-cycle-row") ? ("cycle" as const) : ("bar" as const),
        needs: [...row.querySelectorAll("[data-plan-need]")].map(
          (need) => need.getAttribute("data-plan-need") ?? ""
        ),
        opened: row.getAttribute("aria-expanded") === "true",
        place: Number(row.getAttribute("data-plan-place") ?? "-1"),
        serves: [...row.querySelectorAll("[data-plan-serve]")].map(text),
        track: {
          gap: cell === undefined ? Number.NaN : box.right - cell.right,
          width: cell?.width ?? 0,
          words: text(track),
        },
      };
    });
  });
}

/** One of the Plan view's two controls, the chart or the ordered steps. */
export function planView(page: Page, view: "chart" | "steps"): Locator {
  return issuePage(page).locator(`[data-plan-view="${view}"]`);
}

/** The view's box, which holds the control and the chart or the steps. */
export function planBody(page: Page): Locator {
  return issuePage(page).locator("[data-plan-body]");
}

/** The chart, the drawing the view opens on. */
export function planChart(page: Page): Locator {
  return issuePage(page).locator("[data-plan-chart]");
}

/** The text of each element the box marks as the page's own words (`[data-page-chrome]`), less
 *  what an author wrote inside it (`[data-author-text]`), which a reader checks against the
 *  page's one list. */
export function chromeTexts(page: Page): Promise<string[]> {
  return planBody(page).evaluate((body) =>
    [...body.querySelectorAll("[data-page-chrome]")].map((element) => {
      const own = element.cloneNode(true) as Element;
      for (const authored of own.querySelectorAll("[data-author-text]")) authored.remove();
      return own.textContent ?? "";
    })
  );
}

/** The project `seedPlanMarks` makes. */
const MARKS_PROJECT = "MARKS";

/** The words `seedPlanMarks` gives its two tasks and its two statements: each starts bold and
 *  numbered, as a written plan's and spec's often do, the task's number escaped as markdown
 *  writes a number that starts a line (`1\.`). */
const PLAN_MARKS_WORDS = {
  first: "**1\\. Stand the harness up.** The rows run on the real stack.",
  firstStatement: "**R1.** The page draws a need by its words.",
  second: "**2\\. Read the needs back.** Each need is drawn by the words of the task it names.",
  secondStatement: "**R2.** A word of the page shows no mark of its source.",
} as const;

export interface PlanMarksSeed {
  readonly key: string;
  readonly planArtifactId: string;
  readonly specArtifactId: string;
}

/** A plan of two tasks whose words carry bold, numbered labels (`PLAN_MARKS_WORDS`): the second
 *  task needs the first and serves both statements of the spec, whose words start with labels
 *  of their own. Every write goes through `e2e/api.ts`, and the second task names the first in
 *  the same write that makes it, which the server reads from that write's own blocks. */
export async function seedPlanMarks(): Promise<PlanMarksSeed> {
  await createProject({ key: MARKS_PROJECT, name: "Plan marks" });
  const issue = await createIssue({
    force: true,
    project: MARKS_PROJECT,
    spec:
      `:::requirement{#r1}\n${PLAN_MARKS_WORDS.firstStatement}\n:::\n\n` +
      `:::requirement{#r2}\n${PLAN_MARKS_WORDS.secondStatement}\n:::\n`,
    title: "The plan names a need by its words",
  });
  const statement = (id: string) => specBlockRef(issue.key, id);
  const plan = await createIssueArtifact(issue.key, {
    content:
      "How the marks are read.\n\n" +
      `:::plan_task{#t1 serves="${statement("r1")}"}\n${PLAN_MARKS_WORDS.first}\n:::\n\n` +
      `:::plan_task{#t2 serves="${statement("r1")} ${statement("r2")}" ` +
      `needs="dispatch://${issue.key}/artifact/plan-md#b-t1"}\n${PLAN_MARKS_WORDS.second}\n:::\n`,
    name: "plan.md",
  });
  return {
    key: issue.key,
    planArtifactId: plan.artifact.id,
    specArtifactId: issue.primary_artifact_id ?? "",
  };
}
