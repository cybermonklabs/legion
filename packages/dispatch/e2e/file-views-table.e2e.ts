/** @stack real: synthetic delimited and logged tables on file pages. */
import type { ArtifactUploadResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, dashboardOrigin, uploadAgentFile, uploadIssueFile } from "./api";
import { filePage, fixtureText, generatedCsv, uploadFixture } from "./file-kinds";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

async function openFile(page: Page, issue: string, slug: string, name: string) {
  await page.goto(filePage(issue, slug));
  return page.getByRole("region", { name: `${name} version 1` });
}

async function uploadTableText(issue: string, name: string, contentType: string, text: string) {
  const { artifact } = await uploadIssueFile(issue, {
    bytes: new TextEncoder().encode(text),
    contentType,
    name,
  });
  return artifact.slug;
}

// SLOW(>=2s): opens uploaded CSV and TSV files and sorts numeric cells.
test("a delimited table retains quoted cells and sorts numbers", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Delimited tables" });
  const csv = await uploadFixture(issue.key, "metrics.csv");
  const tsv = await uploadFixture(issue.key, "metrics.tsv");
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, csv.slug, "metrics.csv");
    await expect(view.getByRole("columnheader")).toHaveText(["run", "score", "note"]);
    await expect(view.getByRole("row").nth(1).getByRole("cell")).toHaveText([
      "alpha",
      "10",
      "plain, comma",
    ]);
    await expect(view.getByRole("row").nth(2).getByRole("cell")).toHaveText(["beta", "9", "two lines"]);
    await expect(view.getByRole("row").nth(3).getByRole("cell")).toHaveText([
      "gamma",
      "100",
      'say "hello" only-in-v1',
    ]);
    const score = view.getByRole("columnheader", { name: /score/ }).getByRole("button");
    await score.click();
    await expect(view.getByRole("row").nth(1).getByRole("cell").first()).toHaveText("beta");
    await score.click();
    await expect(view.getByRole("row").nth(1).getByRole("cell").first()).toHaveText("gamma");
    const tabbed = await openFile(page, issue.key, tsv.slug, "metrics.tsv");
    await expect(tabbed.getByRole("columnheader")).toHaveText(["run", "score", "note"]);
    await expect(tabbed.getByRole("row").nth(1).getByRole("cell")).toHaveText([
      "alpha",
      "10",
      "first",
    ]);
    await expect(tabbed.getByRole("row").nth(2).getByRole("cell")).toHaveText(["beta", "9", "second"]);
  });
});

// SLOW(>=2s): uploads a multiline cell and measures the rendered text and cell size.
test("a file table cell displays a line break and keeps long text within the cell", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Multiline table cells" });
  const longWord = "w".repeat(600);
  const slug = await uploadTableText(
    issue.key,
    "multiline.csv",
    "text/csv",
    `name,note\nalpha,"two\nlines"\nbeta,${longWord}\n`
  );
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, slug, "multiline.csv");
    const cell = view.getByRole("row").nth(1).getByRole("cell").nth(1);
    await expect(cell).toBeVisible();
    expect(await cell.textContent()).toBe("two\nlines");
    expect(await cell.innerText()).toBe("two\nlines");
    const longCell = view.getByRole("row").nth(2).getByRole("cell").nth(1);
    await expect(longCell).toHaveText(longWord);
    const layout = await longCell.evaluate((element) => {
      const range = document.createRange();
      range.selectNodeContents(element);
      const textLines = new Set(Array.from(range.getClientRects(), (rect) => rect.top));
      return {
        width: range.getBoundingClientRect().width,
        cellWidth: element.clientWidth,
        cellHeight: element.clientHeight,
        lines: textLines.size,
      };
    });
    expect(layout.lines).toBeGreaterThan(1);
    expect(layout.width).toBeLessThanOrEqual(layout.cellWidth);
    expect(layout.cellHeight).toBeLessThan(200);
  });
});

// SLOW(>=2s): loads an uploaded CSV and sorts it in both directions.
test("a CSV table sorts adjacent 64-bit integers exactly", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Exact CSV sorting" });
  const slug = await uploadTableText(
    issue.key,
    "integer-scores.csv",
    "text/csv",
    [
      "name,score",
      "larger,9223372036854775807",
      "smaller,9223372036854775806",
      "ten,10",
      "nine,9",
      "negative-higher,-9.223372036854775807e18",
      "negative-lower,-9223372036854775808",
      "",
    ].join("\n")
  );
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, slug, "integer-scores.csv");
    const score = view.getByRole("columnheader", { name: /score/ }).getByRole("button");
    const names = view.locator("tbody td:first-child");
    await expect(names).toHaveText(["larger", "smaller", "ten", "nine", "negative-higher", "negative-lower"]);
    await score.click();
    await expect(names).toHaveText(["negative-lower", "negative-higher", "nine", "ten", "smaller", "larger"]);
    await score.click();
    await expect(names).toHaveText(["larger", "smaller", "ten", "nine", "negative-higher", "negative-lower"]);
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
    await expect(view.getByRole("columnheader")).toHaveText(["prompt", "score", "details"]);
    await expect(view.getByRole("row").nth(1).getByRole("cell")).toHaveText(["a", "0.5", '{"k":1}']);
    await expect(view.getByRole("row").nth(2).getByRole("cell")).toHaveText(["b", "", "[1,2]"]);
    const plainView = await openFile(page, issue.key, plain.slug, "not-a-table.json");
    await expect(plainView.locator("pre")).toContainText('"values"');
    await expect(plainView.getByRole("table")).toHaveCount(0);
    const objectsView = await openFile(page, issue.key, objects.slug, "rows-are-objects.json");
    await expect(objectsView.locator("pre")).toContainText('"data"');
    await expect(objectsView.getByRole("table")).toHaveCount(0);
  });
});

// SLOW(>=2s): opens logged JSON with adjacent integers and nested numeric cells.
test("a logged table displays exact JSON number tokens", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Exact logged table numbers" });
  const slug = await uploadTableText(
    issue.key,
    "integer-scores.json",
    "application/json",
    '{"columns":["score",9007199254740993],"data":[[9007199254740993,{"values":[-0,1.20e+30,9007199254740992]}],[9007199254740992,"9007199254740993"]]}'
  );
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, slug, "integer-scores.json");
    await expect(view.getByRole("columnheader")).toHaveText(["score", "9007199254740993"]);
    await expect(view.getByRole("row").nth(1).getByRole("cell")).toHaveText([
      "9007199254740993",
      '{"values":[-0,1.20e+30,9007199254740992]}',
    ]);
    await expect(view.getByRole("row").nth(2).getByRole("cell")).toHaveText([
      "9007199254740992",
      "9007199254740993",
    ]);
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
  const exactBytes = await generatedCsv(testInfo, issue.key, "exact-bytes.csv", {
    rows: 1,
    columns: 2,
    bytes: 5_242_880,
  });
  const overBytes = await generatedCsv(testInfo, issue.key, "over-bytes.csv", {
    rows: 1,
    columns: 2,
    bytes: 5_242_881,
  });
  const rowsWithFinalBlank = [
    "row",
    ...Array.from({ length: 100_000 }, (_, index) => String(index + 1)),
    "",
    "",
  ].join("\r\n");
  const atRows = await uploadTableText(issue.key, "at-rows.csv", "text/csv", rowsWithFinalBlank);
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
    for (const file of [atBytes, exactBytes]) {
      const view = await openFile(page, issue.key, file.slug, file.name);
      await expect(view.getByRole("cell", { name: "1", exact: true })).toBeVisible();
    }
    const acceptedRows = await openFile(page, issue.key, atRows, "at-rows.csv");
    await expect(acceptedRows.getByRole("cell", { name: "1", exact: true })).toBeVisible();
    await acceptedRows.getByTestId("file-table").evaluate((box) => {
      box.scrollTop = box.scrollHeight;
    });
    const lastRow = acceptedRows.getByRole("cell", { name: "100000", exact: true });
    await lastRow.scrollIntoViewIfNeeded();
    await expect(lastRow).toBeInViewport();
    const acceptedColumns = await openFile(page, issue.key, atColumns.slug, atColumns.name);
    const lastCell = acceptedColumns.getByRole("cell", { name: "1000", exact: true });
    await lastCell.scrollIntoViewIfNeeded();
    await expect(acceptedColumns.getByRole("columnheader", { name: "c1000", exact: true })).toBeInViewport();
    await expect(lastCell).toBeInViewport();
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
    expect(await view.locator("pre").textContent()).toBe(fixtureText("broken.csv"));
    await expect(view.getByRole("table")).toHaveCount(0);
  });
});

// SLOW(>=2s): opens malformed CSV and checks that its original contents are shown.
test("invalid CSV quoting gives the offending row and preserves the raw file", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Invalid CSV quoting" });
  const text = 'name,note\r\nalpha,"x"y\r\n';
  const slug = await uploadTableText(issue.key, "invalid.csv", "text/csv", text);
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, slug, "invalid.csv");
    await expect(
      view.getByText("Dispatch cannot read this file as CSV: row 2 has invalid quoting.", { exact: true })
    ).toBeVisible();
    expect(await view.locator("pre").textContent()).toBe(text);
    await expect(view.getByRole("table")).toHaveCount(0);
  });
});

// SLOW(>=2s): opens malformed TSV and checks the original text fallback.
test("a bare carriage return in TSV gives the offending row and preserves the raw file", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Invalid TSV line ending" });
  const text = "name\tnote\r\nalpha\tx\ry\r\n";
  const slug = await uploadTableText(issue.key, "invalid.tsv", "text/tab-separated-values", text);
  await withAlice(browser, async (page) => {
    const view = await openFile(page, issue.key, slug, "invalid.tsv");
    await expect(
      view.getByText("Dispatch cannot read this file as TSV: row 2 has an invalid line ending.", {
        exact: true,
      })
    ).toBeVisible();
    expect(await view.locator("pre").textContent()).toBe(text);
    await expect(view.getByRole("table")).toHaveCount(0);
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
    const versionTwo = page.getByRole("region", { name: "metrics.csv version 2" });
    await expect(versionTwo.getByRole("row").nth(1).getByRole("cell")).toHaveText([
      "delta",
      "5",
      "second version",
    ]);
    await expect(versionTwo.getByText("only-in-v1")).toHaveCount(0);
    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 1(?: — |$)/ }).click();
    const versionOne = page.getByRole("region", { name: "metrics.csv version 1" });
    await expect(versionOne.getByRole("cell", { name: 'say "hello" only-in-v1', exact: true })).toBeVisible();
    await expect(versionOne.getByText("second version", { exact: true })).toHaveCount(0);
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
        .getByRole("cell", { name: 'say "hello" only-in-v1', exact: true })
    ).toBeVisible();
    await page.goto(`/agents/${session}/artifacts/${agent.artifact.slug}`);
    await expect(
      page
        .getByRole("region", { name: "metrics.csv version 1" })
        .getByRole("cell", { name: 'say "hello" only-in-v1', exact: true })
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
