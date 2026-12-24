import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { chromium, expect, type Locator, type Page } from "@playwright/test";

const timeout = 60_000;

function argumentsOf(args: string[]) {
  const [url, parent, child, task, firstAttempt, checkId, checkText, standing, chromiumPath, out] =
    args;
  if (
    args.length !== 10 ||
    !url ||
    !parent ||
    !child ||
    parent === child ||
    !task ||
    !firstAttempt ||
    !checkId ||
    !checkText ||
    !standing ||
    !chromiumPath ||
    !out
  ) {
    throw new Error(
      "Usage: composed-work-views.ts URL PARENT CHILD TASK FIRST_ATTEMPT CHECK_ID CHECK_TEXT STANDING CHROMIUM OUTPUT"
    );
  }
  const dispatch = new URL(url);
  if (
    dispatch.protocol !== "http:" ||
    !["127.0.0.1", "localhost", "[::1]"].includes(dispatch.hostname)
  ) {
    throw new Error("URL must point to a loopback Dispatch fixture over HTTP");
  }
  return {
    dispatch,
    parent,
    child,
    task,
    firstAttempt,
    checkId,
    checkText,
    standing,
    chromiumPath,
    out,
  };
}

type Phase = "retry" | "complete";

function readPhase(line: string): { phase: Phase; replacement: string } {
  const value: unknown = JSON.parse(line);
  if (
    value === null ||
    typeof value !== "object" ||
    !("phase" in value) ||
    !("replacement" in value)
  ) {
    throw new Error("Expected an object with phase and replacement");
  }
  const { phase, replacement } = value;
  if (
    (phase !== "retry" && phase !== "complete") ||
    typeof replacement !== "string" ||
    !replacement
  ) {
    throw new Error("Expected retry or complete with a replacement attempt ID");
  }
  return { phase, replacement };
}

function workRecord(page: Page, issue: string): Locator {
  return page.getByRole("region", { name: `${issue} work record`, exact: true });
}

function taskRow(page: Page, view: Locator, task: string): Locator {
  return view
    .getByRole("list", { name: "Work tasks", exact: true })
    .getByRole("listitem")
    .filter({
      has: page.getByText(task, { exact: true }),
    });
}

async function assertion(name: string, run: () => Promise<void>) {
  try {
    await run();
  } catch (cause) {
    throw new Error(`ASSERT ${name} FAIL`, { cause });
  }
}

async function expectAttempt(row: Locator, id: string, state: string) {
  const attempt = row.locator("code").and(row.getByText(id, { exact: true }));
  await expect(attempt).toHaveCount(1, { timeout });
  await expect(attempt.locator("xpath=..").getByText(state, { exact: true })).toBeVisible({
    timeout,
  });
}

function escapeRegex(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

async function expectPending(view: Locator, id: string, text: string, standing: string) {
  const pending = view.getByRole("list", { name: "Verification not passed", exact: true });
  const check = pending
    .getByRole("listitem")
    .filter({ hasText: new RegExp(`^${escapeRegex(text)}:`) });
  await expect(check).toHaveCount(1, { timeout });
  await expect(check).toHaveText(`${text}: ${standing}`, { timeout });
  const recorded = view.getByRole("list", { name: "Recorded checks", exact: true });
  await expect(
    recorded.getByRole("listitem").filter({ hasText: new RegExp(`^${escapeRegex(id)}:`) })
  ).toHaveCount(0);
}

async function main() {
  const rig = argumentsOf(process.argv.slice(2));
  await mkdir(rig.out, { recursive: true });
  const browser = await chromium.launch({ executablePath: rig.chromiumPath });
  const input = createInterface({ input: process.stdin, crlfDelay: Infinity });
  try {
    const context = await browser.newContext({
      extraHTTPHeaders: { "X-Dispatch-User": "smoke" },
      viewport: { width: 1280, height: 1000 },
    });
    const parentPage = await context.newPage();
    const childPage = await context.newPage();
    const plan = new URL(`/issues/${encodeURIComponent(rig.parent)}/plan`, rig.dispatch);
    const steps = new URL(`/issues/${encodeURIComponent(rig.child)}/steps`, rig.dispatch);
    await parentPage.goto(plan.toString());
    const parentView = workRecord(parentPage, rig.parent).getByRole("region", {
      name: `${rig.child} work record`,
      exact: true,
    });
    const parentTask = taskRow(parentPage, parentView, rig.task);
    await assertion("parent-plan-first-attempt", () =>
      expectAttempt(parentTask, rig.firstAttempt, "running")
    );
    await childPage.goto(plan.toString());
    await workRecord(childPage, rig.parent)
      .getByRole("link", { name: rig.child, exact: true })
      .click();
    await expect(childPage).toHaveURL(steps.toString(), { timeout });
    const childView = workRecord(childPage, rig.child);
    const childTask = taskRow(childPage, childView, rig.task);
    const pageStarts = await Promise.all(
      [parentPage, childPage].map((page) => page.evaluate(() => performance.timeOrigin))
    );
    const views = [
      { page: parentPage, view: parentView, task: parentTask, name: "parent-plan" },
      { page: childPage, view: childView, task: childTask, name: "child-steps" },
    ];
    const snapshot = async (phase: string) => {
      await Promise.all(
        views.map(({ page, name }) =>
          page.screenshot({ path: join(rig.out, `${name}-${phase}.png`), fullPage: true })
        )
      );
      console.log(JSON.stringify({ phase, observed: true }));
    };
    await snapshot("open");
    let retryId: string | undefined;
    for await (const line of input) {
      const { phase, replacement } = readPhase(line);
      if (
        replacement === rig.firstAttempt ||
        (phase === "retry" ? retryId !== undefined : retryId !== replacement)
      ) {
        throw new Error(
          "Expected one retry with a distinct replacement, followed by its completion"
        );
      }
      for (const [index, { page, view, task, name }] of views.entries()) {
        await assertion(`${name}-${phase}-agrees`, async () => {
          if ((await page.evaluate(() => performance.timeOrigin)) !== pageStarts[index]) {
            throw new Error("The browser reloaded the page instead of receiving the change live");
          }
          await expect(task).toHaveCount(1, { timeout });
          await expectAttempt(task, rig.firstAttempt, "failed");
          await expectAttempt(task, replacement, phase === "retry" ? "running" : "pass");
          await expect(task.locator("code")).toHaveCount(2, { timeout });
          if (phase === "complete") {
            await expect(task.getByText("done", { exact: true })).toBeVisible({ timeout });
            await expectPending(view, rig.checkId, rig.checkText, rig.standing);
          }
        });
      }
      await snapshot(phase);
      if (phase === "complete") return;
      retryId = replacement;
    }
    throw new Error("The input ended before the browser saw the completed task");
  } finally {
    input.close();
    await browser.close();
  }
}

await main();
