/** @stack real project pages, and `sql`-seeded pipeline state the server aggregates */
import { createProject, mintAgentToken } from "./api";
import { PIPELINE_AT, seedPipelineFixture } from "./delivery-seed";
import { expect, test } from "./test";
import { asUser } from "./users";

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

test("a project offers no Pipeline or Delivery tab, and their old addresses open on Issues", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  for (const tab of ["pipeline", "delivery"]) {
    await page.goto(`/projects/CORE/${tab}`);
    await expect(page).toHaveURL(/\/projects\/CORE\/issues$/);
    await expect(page.getByRole("tab", { name: "Issues", selected: true })).toBeVisible();
    await expect(page.getByRole("tab", { name: "Pipeline" })).toHaveCount(0);
    await expect(page.getByRole("tab", { name: "Delivery" })).toHaveCount(0);
  }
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
