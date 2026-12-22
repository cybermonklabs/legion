import { join } from "node:path";
import { type APIRequestContext, chromium, expect, type Page } from "@playwright/test";
import type { IssueCheckResults, IssueSteps } from "../web/src/api/types";

type StepTasks = NonNullable<IssueSteps["tasks"]>;
const assertion = { timeout: 30_000 };

async function readCanonical<T>(
  request: APIRequestContext,
  issue: string,
  resource: "steps" | "results"
): Promise<T> {
  const response = await request.get(`/api/v1/issues/${issue}/${resource}`, assertion);
  await expect(response, `read canonical ${resource} of ${issue}`).toBeOK();
  return response.json();
}

function* tasksWithRuns(tasks: StepTasks): Generator<StepTasks[number]> {
  for (const task of tasks) {
    if (task.steps?.length) yield task;
    yield* tasksWithRuns(task.children ?? []);
  }
}

async function expectPendingSteps(page: Page, canonical: IssueSteps) {
  const panel = page.getByRole("tabpanel", { name: "Steps" });
  const tables = panel.getByRole("table", { name: /^Steps of task / });
  const expected = Array.from(tasksWithRuns(canonical.tasks ?? []), (task) => ({
    name: `Steps of task ${task.task}`,
    rows: (task.steps ?? []).map((run) => [
      run.kind === "step" ? String(run.step) : run.kind === "merge" ? "Merge" : "Retro",
      run.role,
      run.agent || "—",
      String(run.attempt),
      run.returned_to == null
        ? run.result || "running"
        : `${run.result}, returned to ${run.returned_to === 0 ? "the retro" : `step ${run.returned_to}`}`,
    ]),
  }));

  // Compare the full set of displayed runs, including the parent's real acceptance of h.
  // A second execution or an invented acceptance row must not be hidden by a matching retry.
  await expect
    .poll(
      () =>
        tables.evaluateAll((nodes) =>
          nodes.map((table) => ({
            name: table.getAttribute("aria-label"),
            rows: Array.from(table.querySelectorAll("tbody tr"), (row) => {
              const cells = row.querySelectorAll("td");
              return [0, 1, 3, 5, 8].map((index) => cells[index]?.textContent?.trim());
            }),
          }))
        ),
      { ...assertion, message: `pending Steps of ${canonical.issue} match its canonical run records` }
    )
    .toEqual(expected);
  await expect(panel.getByText("A pass stands", { exact: true })).toHaveCount(0, assertion);
}

async function expectPendingChecks(
  mountedSteps: Page,
  issue: string,
  evidence: string,
  where: "parent" | "child"
) {
  const context = mountedSteps.context();
  const canonical = await readCanonical<IssueCheckResults>(context.request, issue, "results");
  expect(canonical.issue).toBe(issue);
  const checks = canonical.checks ?? [];
  if (where === "child") {
    expect(checks.map((check) => [check.block_id, check.when])).toEqual([["c-after-merge", "after_merge"]]);
    expect(checks[0]?.pass_stands.answer).not.toBe("yes");
    expect(checks[0]?.results ?? []).toHaveLength(0);
  }

  // Read the existing Verification tab without navigating either mounted Steps page away.
  const page = await context.newPage();
  try {
    await page.goto(`/issues/${issue}/verification`, { ...assertion, waitUntil: "domcontentloaded" });
    const panel = page.getByRole("tabpanel", { name: "Verification" });
    await expect(panel).toBeVisible(assertion);
    if (checks.length === 0) {
      const empty = canonical.verification_artifact_id ? "verification-no-checks" : "verification-empty";
      await expect(panel.getByTestId(empty)).toBeVisible(assertion);
    }
    const rows = panel.getByTestId("verification-check");
    await expect(rows).toHaveCount(checks.length, assertion);
    for (const [index, check] of checks.entries()) {
      const row = rows.nth(index);
      await expect(row.getByText(check.text, { exact: true })).toBeVisible(assertion);
      await expect(row).toHaveAttribute("data-pass-stands", check.pass_stands.answer, assertion);
      await expect(row.getByTestId("verification-result")).toHaveCount(
        check.results?.length ?? 0,
        assertion
      );
    }
    await expect(
      panel.getByText("A pass stands", { exact: true }),
      `pending Verification of ${issue} shows only canonical passes`
    ).toHaveCount(checks.filter((check) => check.pass_stands.answer === "yes").length, assertion);
    await page.screenshot({ path: join(evidence, `${where}-verification-pending.png`), fullPage: true });
  } finally {
    await page.close();
  }
}

// The daemon advances only after both mounted pages have observed each stage. Refetching by
// navigation would let this check pass even if a run notice reached only one issue.
async function observeComposition() {
  const [baseURL, parent, child, evidence, executablePath] = Bun.argv.slice(2);
  if (!baseURL || !parent || !child || !evidence || !executablePath) {
    throw new Error("expected Dispatch URL, parent, child, evidence directory and Chromium");
  }
  const browser = await chromium.launch({ executablePath, headless: true });
  try {
    const context = await browser.newContext({
      baseURL,
      extraHTTPHeaders: { "X-Dispatch-User": "step-records" },
      viewport: { width: 1500, height: 1000 },
    });
    const parentPage = await context.newPage();
    await parentPage.goto(`/issues/${parent}/steps`);
    const childLink = parentPage.getByRole("link", { exact: true, name: child });
    await expect(childLink).toHaveAttribute("href", `/issues/${child}/steps`, { timeout: 30_000 });
    const childPage = await context.newPage();
    await childPage.goto(parentPage.url());
    await childPage.getByRole("link", { exact: true, name: child }).click();
    await expect(childPage).toHaveURL(new RegExp(`/issues/${child}/steps$`));
    const pages = [
      ["parent", parentPage, parent],
      ["child", childPage, child],
    ] as const;
    for (const [, page] of pages) {
      await expect(page.getByRole("tab", { name: "Steps" })).toHaveAttribute("aria-selected", "true");
    }
    await Bun.write(join(evidence, "browser-mounted"), "mounted\n");
    for (const stage of ["running", "failed", "retry", "pending", "verified"] as const) {
      const signal = Bun.file(join(evidence, `daemon-${stage}`));
      await expect.poll(() => signal.exists(), { timeout: 90_000 }).toBe(true);
      for (const [where, page, issue] of pages) {
        await page.bringToFront();
        const table = page.getByRole("table", { name: "Steps of task work" });
        const rows = table.locator("tbody tr");
        await expect(table, `${where} page disagrees with canonical workflow at ${stage}`).toBeVisible(assertion);
        if (stage === "running") {
          await expect(rows.filter({ hasText: "implementer" }).first()).toContainText("running", assertion);
        } else {
          const tester = rows.filter({ has: page.getByRole("cell", { exact: true, name: "tester" }) });
          await expect(tester.first().getByRole("cell").nth(5)).toHaveText("1", assertion);
          await expect(tester.first().getByRole("cell").nth(8)).toHaveText("failed, returned to step 1", assertion);
          if (stage === "retry") {
            const implementer = rows.filter({ has: page.getByRole("cell", { exact: true, name: "implementer" }) });
            const replacement = implementer.nth(1);
            await expect(
              replacement.getByRole("cell").nth(5),
              `${where} page disagrees with canonical workflow at ${stage}`
            ).toHaveText("2", assertion);
            await expect(replacement.getByRole("cell").nth(8)).toHaveText("running", assertion);
          } else if (stage === "pending" || stage === "verified") {
            await expect(tester.nth(1).getByRole("cell").nth(5)).toHaveText("2", assertion);
            await expect(tester.nth(1).getByRole("cell").nth(8)).toHaveText("passed", assertion);
            if (stage === "pending") {
              const canonical = await readCanonical<IssueSteps>(context.request, issue, "steps");
              expect(canonical.issue).toBe(issue);
              const work =
                where === "child" ? canonical : canonical.tasks?.find((task) => task.issue === child);
              expect(work).toMatchObject({ work_ready: true, verification_pending: true });
              await expect(
                page.getByText("Work ready · Verification pending", { exact: true }),
                `${where} page disagrees with canonical workflow at ${stage}`
              ).toBeVisible(assertion);
              await expectPendingSteps(page, canonical);
            } else {
              await expect(page.getByText(/Verification pending/)).toHaveCount(0, assertion);
            }
          }
        }
        await page.screenshot({ path: join(evidence, `${where}-${stage}.png`), fullPage: true });
      }
      if (stage === "pending") {
        for (const [where, page, issue] of pages) {
          await expectPendingChecks(page, issue, evidence, where);
        }
      }
      await Bun.write(join(evidence, `browser-${stage}`), `${stage}\n`);
    }
  } finally {
    await browser.close();
  }
}

if (import.meta.main) await observeComposition();
