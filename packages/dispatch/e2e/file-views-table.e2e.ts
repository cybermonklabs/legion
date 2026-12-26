/** @stack real: synthetic delimited and logged tables on file pages. */
import type { ArtifactUploadResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, dashboardOrigin, uploadAgentFile } from "./api";
import { filePage, fixtureText, generatedCsv, uploadFixture } from "./file-kinds";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

async function openFile(page: Page, issue: string, slug: string, name: string) {
  await page.goto(filePage(issue, slug));
  return page.getByRole("region", { name: `${name} version 1` });
}

// SLOW(>=2s): opens uploaded CSV and TSV files and sorts numeric cells.
test("a delimited table retains quoted cells and sorts numbers", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Delimited tables" });
  const csv = await uploadFixture(issue.key, "metrics.csv");
  const tsv = await uploadFixture(issue.key, "metrics.tsv");
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, csv.slug, "metrics.csv");
    await expect(view.getByRole("columnheader", { name: /score/ })).toBeVisible();
    await expect(view.getByRole("cell", { name: "plain, comma" })).toBeVisible();
    await expect(view.getByRole("cell", { name: "two lines" })).toBeVisible();
    await expect(view.getByRole("cell", { name: 'say "hello" only-in-v1' })).toBeVisible();
    const score = view.getByRole("columnheader", { name: /score/ }).getByRole("button");
    await score.click();
    await expect(view.getByRole("row").nth(1)).toContainText("beta");
    await score.click();
    await expect(view.getByRole("row").nth(1)).toContainText("gamma");
    const tabbed = await openFile(page, issue.key, tsv.slug, "metrics.tsv");
    await expect(tabbed.getByRole("cell", { name: "first" })).toBeVisible();
  });
});

// SLOW(>=2s): opens both a logged table and two ordinary JSON controls.
test("only log_table JSON is drawn as a table", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Logged tables" });
  const logged = await uploadFixture(issue.key, "table.json");
  const plain = await uploadFixture(issue.key, "not-a-table.json");
  const objects = await uploadFixture(issue.key, "rows-are-objects.json");
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, logged.slug, "table.json");
    for (const name of ["prompt", "score", "details"])
      await expect(view.getByRole("columnheader", { name: new RegExp(name) })).toBeVisible();
    await expect(view.getByRole("cell", { name: "0.5" })).toBeVisible();
    await expect(view.getByRole("cell", { name: '{"k":1}' })).toBeVisible();
    await expect(view.getByRole("row").nth(2).getByRole("cell").nth(1)).toBeEmpty();
    const plainView = await openFile(page, issue.key, plain.slug, "not-a-table.json");
    await expect(plainView.locator("pre")).toContainText('"values"');
    await expect(plainView.getByRole("table")).toHaveCount(0);
    const objectsView = await openFile(page, issue.key, objects.slug, "rows-are-objects.json");
    await expect(objectsView.locator("pre")).toContainText('"data"');
    await expect(objectsView.getByRole("table")).toHaveCount(0);
  });
});

// SLOW(>=2s): uploads exact boundary files and their over-limit controls.
test("table size and dimensions keep their stated limits", async ({ browser }, testInfo) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Table limits" });
  const atBytes = await generatedCsv(testInfo, issue.key, "at-bytes.csv", {
    rows: 1,
    columns: 2,
    bytes: 5_242_879,
  });
  const overBytes = await generatedCsv(testInfo, issue.key, "over-bytes.csv", {
    rows: 1,
    columns: 2,
    bytes: 5_242_881,
  });
  const atRows = await generatedCsv(testInfo, issue.key, "at-rows.csv", {
    rows: 100_000,
    columns: 1,
  });
  const overRows = await generatedCsv(testInfo, issue.key, "over-rows.csv", {
    rows: 100_001,
    columns: 1,
  });
  const atColumns = await generatedCsv(testInfo, issue.key, "at-columns.csv", {
    rows: 1,
    columns: 1_000,
  });
  const overColumns = await generatedCsv(testInfo, issue.key, "over-columns.csv", {
    rows: 1,
    columns: 1_001,
  });
  await withAlice(browser, async (page) => {
    for (const file of [atBytes, atRows, atColumns]) {
      const view = await openFile(page, issue.key, file.slug, file.name);
      await expect(view.getByRole("table")).toBeVisible();
    }
    const large = await openFile(page, issue.key, overBytes.slug, overBytes.name);
    await expect(
      large.getByText(
        "This file is 5,242,881 bytes. Dispatch draws tables from files up to 5,242,880 bytes.",
        { exact: true }
      )
    ).toBeVisible();
    await expect(large.getByRole("table")).toHaveCount(0);
    const rows = await openFile(page, issue.key, overRows.slug, overRows.name);
    await expect(
      rows.getByText("This table has 100,001 rows. Dispatch draws tables of up to 100,000 rows.", {
        exact: true,
      })
    ).toBeVisible();
    await expect(rows.getByRole("table")).toHaveCount(0);
    const columns = await openFile(page, issue.key, overColumns.slug, overColumns.name);
    await expect(
      columns.getByText(
        "This table has 1,001 columns. Dispatch draws tables of up to 1,000 columns.",
        { exact: true }
      )
    ).toBeVisible();
    await expect(columns.getByRole("table")).toHaveCount(0);
  });
});

// SLOW(>=2s): opens malformed input and checks the original text fallback.
test("an unclosed CSV quote gives its row and then the text", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Broken CSV" });
  const file = await uploadFixture(issue.key, "broken.csv");
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, file.slug, file.name);
    await expect(
      view.getByText(
        "Dispatch cannot read this file as CSV: row 3 has a quote that does not close.",
        { exact: true }
      )
    ).toBeVisible();
    await expect(view.locator("pre")).toContainText('beta,"unclosed');
  });
});

// SLOW(>=2s): checks issue versions and project and conversation uploads.
test("table views follow each surface and selected version", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Table surfaces" });
  const first = await uploadFixture(issue.key, "metrics.csv");
  await uploadFixture(issue.key, "metrics-v2.csv", {}, "metrics.csv");
  const session = sessionIds.planner;
  await setLiveSessions([{ session_id: session, title: "Planner" }]);
  const agent = await uploadAgentFile(session, {
    name: "metrics.csv",
    contentType: "text/csv",
    bytes: new TextEncoder().encode(fixtureText("metrics.csv")),
  });
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, first.slug));
    const selected = page.getByRole("region", { name: /metrics\.csv version/ });
    await expect(selected.getByRole("cell", { name: "second version" })).toBeVisible();
    await expect(selected.getByText("only-in-v1")).toHaveCount(0);
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
    await expect(selected.getByRole("cell", { name: 'say "hello" only-in-v1' })).toBeVisible();
    const project = await page.request.post("/api/v1/projects/CORE/artifacts", {
      headers: { Origin: dashboardOrigin },
      multipart: {
        name: "metrics.csv",
        file: {
          name: "metrics.csv",
          mimeType: "text/csv",
          buffer: Buffer.from(fixtureText("metrics.csv")),
        },
      },
    });
    expect(project.status()).toBe(201);
    const projectFile = ((await project.json()) as ArtifactUploadResponse).artifact;
    await page.goto(`/projects/CORE/documents/${projectFile.slug}`);
    await expect(
      page
        .getByRole("region", { name: "metrics.csv version 1" })
        .getByRole("columnheader", { name: /score/ })
    ).toBeVisible();
    await page.goto(`/agents/${session}/artifacts/${agent.artifact.slug}`);
    await expect(
      page
        .getByRole("region", { name: "metrics.csv version 1" })
        .getByRole("columnheader", { name: /score/ })
    ).toBeVisible();
  });
});

function watchTableDraw(): void {
  const observer = new MutationObserver(() => {
    if (document.querySelector("[data-file-view-drawn]") === null) return;
    Reflect.set(window, "tableMarkerHadRow", document.querySelector("[data-file-table-row]") !== null);
    observer.disconnect();
  });
  observer.observe(document, { attributes: true, childList: true, subtree: true });
}

// SLOW(>=2s): observes the first rendered row as the table's draw marker appears.
test("the table draw marker appears only after a row is mounted", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Table draw marker" });
  const file = await uploadFixture(issue.key, "metrics.csv");
  await withAlice(browser, async (page) => {
    const control = await page.context().newPage();
    await control.evaluate(watchTableDraw);
    await control.evaluate(() => {
      const marker = document.createElement("div");
      marker.setAttribute("data-file-view-drawn", "");
      document.body.append(marker);
    });
    await expect.poll(() => control.evaluate(() => Reflect.get(window, "tableMarkerHadRow"))).toBe(false);
    await control.close();
    await page.addInitScript(watchTableDraw);
    await page.goto(filePage(issue.key, file.slug));
    await expect.poll(() => page.evaluate(() => Reflect.get(window, "tableMarkerHadRow"))).toBe(true);
  });
});
