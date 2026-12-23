/** @stack real project pages over a deployment with no telemetry store, and `sql`-seeded pipeline
 *  state the server aggregates */
import { createProject, mintAgentToken } from "./api";
import { PIPELINE_AT, seedPipelineFixture } from "./delivery-seed";
import { expect, test } from "./test";
import { asUser } from "./users";

// The Pipeline and Delivery numbers live under each project's page now, read from Dispatch's
// telemetry views. The e2e stack runs with no telemetry store, so each tab says so where its
// numbers would be; the tabs' unit tests draw the numbers.

test("the rail offers no Pipeline page, and /pipeline is not found", async ({ browser }) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.goto("/");
  await expect(page.getByRole("link", { name: /^Delivery/ })).toBeVisible();
  await expect(page.getByRole("link", { name: /^Pipeline/ })).toHaveCount(0);

  await page.goto("/pipeline");
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
  await context.close();
});

test("a project's Pipeline and Delivery tabs say telemetry is not configured", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  await page.goto("/projects/CORE/issues");
  await page.getByRole("tab", { name: "Pipeline" }).click();
  await expect(page).toHaveURL(/\/projects\/CORE\/pipeline$/);
  await expect(page.getByRole("tab", { name: "Pipeline", selected: true })).toBeVisible();
  const pipeline = page.getByRole("tabpanel", { name: "Pipeline" });
  await expect(pipeline.getByText("telemetry not configured", { exact: true })).toBeVisible();
  await expect(pipeline.getByRole("table")).toHaveCount(0);

  await page.getByRole("tab", { name: "Delivery" }).click();
  await expect(page).toHaveURL(/\/projects\/CORE\/delivery$/);
  const delivery = page.getByRole("tabpanel", { name: "Delivery" });
  await expect(delivery.getByText("telemetry not configured", { exact: true })).toBeVisible();
  await expect(delivery.getByRole("table")).toHaveCount(0);
  await context.close();
});

test("the pipeline API gives an agent the same numbers", async ({ browser }) => {
  await seedPipelineFixture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const token = await mintAgentToken("pipeline-e2e", "alice");
  const response = await page.request.get(`/api/v1/delivery/pipeline?at=${PIPELINE_AT}`, {
    headers: { Authorization: `Bearer ${token}` },
  });
  expect(response.status()).toBe(200);
  const body = (await response.json()) as {
    days: string[];
    staging_e2e: { days: { n: number; median_minutes: number | null }[] } | null;
    pr_checks: { failing_jobs: { name: string; failures: number; results: number }[] };
    production_apply: { total: { n: number } };
  };
  expect(body.days.at(-1)).toBe("2026-10-02");
  expect(body.staging_e2e?.days[6]?.n).toBe(2);
  expect(body.staging_e2e?.days[6]?.median_minutes).toBe(55);
  expect(body.pr_checks.failing_jobs[0]).toEqual(
    expect.objectContaining({ name: "build / unit", failures: 2, results: 3 })
  );
  expect(body.production_apply.total.n).toBe(1);
  await context.close();
});
