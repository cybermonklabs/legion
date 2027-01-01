import type { Locator, Page } from "@playwright/test";

import { createIssue, createIssueArtifact, createProject } from "./api";
import { specBlockRef } from "./issue-layout-seed-text";
import { issuePage } from "./issue-page";

export interface ChartRow {
  /** What its facts say of its estimate, their first part: its size in words, or "No estimate"
   *  where it holds none; "" for a cycle's line. */
  readonly estimate: string;
  readonly id: string;
  readonly kind: "bar" | "cycle";
  readonly needs: readonly string[];
  /** Its planned bar's start and end (`data-from`, `data-to`), in epoch milliseconds, or null
   *  where it draws none. */
  readonly planned: { readonly from: number; readonly to: number } | null;
  readonly serves: readonly string[];
  /** Where its planned bar starts, in minutes after the now line its track draws (`data-at`), or
   *  null where it draws no planned bar. */
  readonly start: number | null;
}

export function planChartRows(page: Page): Promise<ChartRow[]> {
  return page.evaluate(() => {
    const text = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    const at = (element: Element | null, name: string) => {
      const value = element?.getAttribute(name);
      return value == null ? null : Date.parse(value);
    };
    return [
      ...document.querySelectorAll(
        "[data-plan-chart] :is([data-plan-bar-row], [data-plan-cycle-row])"
      ),
    ].map((row) => {
      const bar = row.querySelector("[data-plan-bar]");
      const from = at(bar, "data-from");
      const to = at(bar, "data-to");
      const now = at(row.querySelector("[data-plan-track] [data-plan-now]"), "data-at");
      return {
        estimate: text(row.querySelector("[data-plan-facts]")?.firstElementChild ?? null),
        id: row.getAttribute("data-node-id") ?? "",
        kind: row.hasAttribute("data-plan-cycle-row") ? ("cycle" as const) : ("bar" as const),
        needs: [...row.querySelectorAll("[data-plan-need]")].map(
          (need) => need.getAttribute("data-plan-need") ?? ""
        ),
        planned: from === null || to === null ? null : { from, to },
        serves: [...row.querySelectorAll("[data-plan-serve]")].map(text),
        start: from === null || now === null ? null : (from - now) / 60_000,
      };
    });
  });
}

export function planView(page: Page, view: "chart" | "steps"): Locator {
  return issuePage(page)
    .locator("[data-plan-switch]")
    .getByRole("button", { exact: true, name: view === "chart" ? "Chart" : "Tasks" });
}

export function planBody(page: Page): Locator {
  return issuePage(page).locator("[data-plan-body]");
}

export function planChart(page: Page): Locator {
  return issuePage(page).locator("[data-plan-chart]");
}

export interface Box {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly width: number;
}

export interface StepLayout {
  readonly id: string;
  readonly bar: Box & {
    readonly backgroundImage: string;
    readonly borderColor: string;
    readonly borderStyle: string;
  };
  readonly chips: readonly Box[];
  readonly row: Box & {
    readonly backgroundColor: string;
    readonly borderLeftColor: string;
    readonly borderLeftWidth: string;
    readonly boxShadow: string;
  };
  readonly columns: { readonly first: number; readonly third: number };
  readonly line: {
    readonly estimate: number | null;
    readonly needs: readonly number[];
    readonly serves: readonly number[];
  };
  readonly track: Box;
}

export function stepLayouts(page: Page): Promise<StepLayout[]> {
  return page.evaluate(() => {
    const box = (element: Element) => {
      const rect = element.getBoundingClientRect();
      return {
        bottom: rect.bottom,
        height: rect.height,
        left: rect.left,
        right: rect.right,
        top: rect.top,
        width: rect.width,
      };
    };
    return [...document.querySelectorAll("[data-plan-chart] [data-plan-bar-row]")].map((row) => {
      const bar = row.querySelector("[data-plan-bar]");
      const barStyle = bar === null ? null : getComputedStyle(bar);
      const rowStyle = getComputedStyle(row);
      const first = row.firstElementChild;
      const third = row.querySelector(":scope > [data-plan-serves]");
      const track = row.querySelector("[data-plan-track]");
      const estimate = row.querySelector("[data-plan-facts]")?.firstElementChild ?? null;
      const nothing = { bottom: 0, height: 0, left: 0, right: 0, top: 0, width: 0 };
      const chips = [...row.querySelectorAll("[data-plan-serve]")].map(box);
      return {
        bar: {
          ...(bar === null ? nothing : box(bar)),
          backgroundImage: barStyle?.backgroundImage ?? "",
          borderColor: barStyle?.borderTopColor ?? "",
          borderStyle: barStyle?.borderTopStyle ?? "",
        },
        chips,
        columns: {
          first: first === null ? 0 : first.getBoundingClientRect().width,
          third: third === null ? 0 : third.getBoundingClientRect().width,
        },
        id: row.getAttribute("data-node-id") ?? "",
        line: {
          estimate: estimate === null ? null : estimate.getBoundingClientRect().top,
          needs: [...row.querySelectorAll("[data-plan-need]")].map(
            (need) => need.getBoundingClientRect().top
          ),
          serves: chips.map((chip) => chip.top),
        },
        row: {
          ...box(row),
          backgroundColor: rowStyle.backgroundColor,
          borderLeftColor: rowStyle.borderLeftColor,
          borderLeftWidth: rowStyle.borderLeftWidth,
          boxShadow: rowStyle.boxShadow,
        },
        track: track === null ? nothing : box(track),
      };
    });
  });
}

export interface HeadLayout {
  readonly axis: readonly Box[];
  readonly middle: Box;
  readonly serves: number;
  readonly servesColumn: number | null;
  readonly ticks: readonly Box[];
}

export function headLayout(page: Page): Promise<HeadLayout | null> {
  return page.evaluate(() => {
    const box = (element: Element) => {
      const rect = element.getBoundingClientRect();
      return {
        bottom: rect.bottom,
        height: rect.height,
        left: rect.left,
        right: rect.right,
        top: rect.top,
        width: rect.width,
      };
    };
    const head = document.querySelector("[data-plan-chart] [data-plan-head]");
    const middle = head?.querySelector(":scope > div") ?? null;
    const serves = head?.lastElementChild ?? null;
    if (head === null || middle === null || serves === null) return null;
    const column = document.querySelector("[data-plan-chart] [data-plan-serves]");
    return {
      axis: [...middle.querySelectorAll("i")].map(box),
      middle: box(middle),
      serves: serves.getBoundingClientRect().left,
      servesColumn: column === null ? null : column.getBoundingClientRect().left,
      ticks: [...middle.querySelectorAll("[data-plan-tick]")].map(box),
    };
  });
}

export function chromeTexts(page: Page): Promise<string[]> {
  return planBody(page).evaluate((body) =>
    [...body.querySelectorAll("[data-page-chrome], [data-plan-switch] button")].map((element) => {
      const own = element.cloneNode(true) as Element;
      for (const authored of own.querySelectorAll("[data-author-text]")) authored.remove();
      return own.textContent ?? "";
    })
  );
}

const MARKS_PROJECT = "MARKS";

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
