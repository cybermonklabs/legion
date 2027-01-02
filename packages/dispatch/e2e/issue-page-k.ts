import type { Locator, Page } from "@playwright/test";

import { PLAN_WORDS } from "../web/src/features/issue-page/page-words";
import { createIssue, createIssueArtifact, createProject } from "./api";
import { specBlockRef } from "./issue-layout-seed-text";
import { issuePage } from "./issue-page";

export function planView(page: Page, view: "chart" | "steps"): Locator {
  return issuePage(page)
    .locator("[data-plan-switch]")
    .getByRole("button", {
      exact: true,
      name: view === "chart" ? PLAN_WORDS.chart : PLAN_WORDS.tasks,
    });
}

export function planBody(page: Page): Locator {
  return issuePage(page).locator("[data-plan-body]");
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
