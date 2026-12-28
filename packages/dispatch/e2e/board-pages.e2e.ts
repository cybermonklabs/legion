/** @stack real the server pages and counts each column's issues, stores a dragged card's rank
 *  and searches; the rows read its list requests, the rank after a reload and the search hits */
import { writeFile } from "node:fs/promises";

import { TIMING_MARK } from "../web/src/lib/timing-contract";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { mouseDrag } from "./board-drag";
import { sql } from "./psql";
import { expect, test } from "./test";
import { asUser } from "./users";

test("the Board's first load reads pages and counts, not the entire project @phone", async ({
  browser,
}, info) => {
  await createProject({ key: "BOARD", name: "Board page proof" });
  const first = await createIssue({ project: "BOARD", title: "First visible card" });
  for (let index = 0; index < 52; index += 1) {
    await createIssue({ project: "BOARD", title: `Visible card ${index + 2}` });
  }
  for (let index = 0; index < 12; index += 1) {
    const issue = await createIssue({ project: "BOARD", title: `Historical card ${index + 1}` });
    await patchIssue(issue.key, { status: "done" });
  }

  const context = await asUser(browser, "alice");
  try {
    await context.addInitScript(() => {
      localStorage.setItem("dispatch.project.issue-view:alice", "board");
    });
    const page = await context.newPage();
    const lists: { path: string; bytes: Promise<number> }[] = [];
    page.on("response", (response) => {
      const url = new URL(response.url());
      if (
        url.pathname === "/api/v2/projects/BOARD/issues" ||
        (url.pathname === "/api/v1/issues" && url.searchParams.get("project") === "BOARD")
      ) {
        lists.push({
          path: url.pathname + url.search,
          bytes: response.body().then((body) => body.length),
        });
      }
    });
    await page.goto("/projects/BOARD/issues");
    const board = page.getByRole("region", { exact: true, name: "Project board" });
    const triage = board.getByRole("region", { name: "Triage", exact: true });
    await expect(
      triage.getByRole("article", { name: `${first.key} First visible card` })
    ).toBeVisible();
    await expect(board.getByRole("region", { name: "Done (collapsed)" })).toContainText("12");
    const mark = await page.waitForFunction((name) => {
      const entries = performance.getEntriesByName(name, "mark") as PerformanceMark[];
      return entries.find(({ detail }) => detail?.view === "board")?.detail;
    }, TIMING_MARK.firstLoad);
    const reads = await Promise.all(
      lists.map(async (list) => ({ path: list.path, bytes: await list.bytes }))
    );
    const measured = { firstLoad: await mark.jsonValue(), issueLists: reads };
    const path = info.outputPath("board-first-load.json");
    await writeFile(path, `${JSON.stringify(measured, null, 2)}\n`);
    await info.attach("board-first-load", { path, contentType: "application/json" });
    console.log(`BOARD_FIRST_LOAD ${JSON.stringify(measured)}`);
    const listsRead = reads.map(({ path }) => new URL(path, "https://board.test").searchParams);
    expect(listsRead).toHaveLength(9);
    expect(listsRead.every((params) => params.has("limit"))).toBe(true);
    expect(
      listsRead
        .filter((params) => params.get("status") === "done")
        .map((params) => params.get("limit"))
    ).toEqual(["1"]);
    await expect(triage.getByRole("article")).toHaveCount(50);
    await triage.getByRole("button", { name: "Load more Triage cards" }).scrollIntoViewIfNeeded();
    await expect(triage.getByRole("article")).toHaveCount(53);
    await expect(triage.getByRole("article", { name: "BOARD-53 Visible card 53" })).toBeVisible();

    await page.getByRole("button", { name: "Show Icebox and Done" }).click();
    const done = board.getByRole("region", { name: "Done", exact: true });
    await done.scrollIntoViewIfNeeded();
    await expect(done.getByRole("article")).toHaveCount(12);
  } finally {
    await context.close();
  }
});

test("a drag past the first page keeps its rank on reload, and search narrows both columns", async ({
  page,
}) => {
  await createProject({ key: "RANK", name: "Rank across a page" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'RANK-' || n, 'RANK', n,
           case n when 1 then 'Needle source' when 2 then 'Needle control' else 'Position ' || (n - 2) end,
           case n when 1 then 'todo' when 2 then 'backlog' else 'in_progress' end,
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 55) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto("/projects/RANK/issues");
  const board = page.getByRole("region", { name: "Project board", exact: true });
  const todo = board.getByRole("region", { name: "Todo", exact: true });
  const progress = board.getByRole("region", { name: "In progress", exact: true });
  const source = todo.getByRole("article", { name: "RANK-1 Needle source" });
  const neighbour = progress.getByRole("article", { name: "RANK-53 Position 51" });
  const showNextPage = async () => {
    await progress.scrollIntoViewIfNeeded();
    await expect(progress.getByRole("article")).toHaveCount(50);
    await expect(neighbour).toHaveCount(0);
    await progress
      .getByRole("button", { name: "Load more In progress cards" })
      .scrollIntoViewIfNeeded();
    await expect(neighbour).toBeVisible();
  };
  await expect(source).toBeVisible();
  await showNextPage();
  const patch = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === "/api/v1/issues/RANK-1"
  );
  await mouseDrag(page, source, neighbour, 4);
  expect((await patch).status()).toBe(200);
  expect((await getIssue("RANK-1")).status).toBe("in_progress");

  await page.reload();
  await showNextPage();
  const keys = await progress
    .getByRole("article")
    .evaluateAll((cards) => cards.map((card) => card.getAttribute("data-board-card")));
  expect(keys).toHaveLength(54);
  expect(keys.slice(49, 52)).toEqual(["RANK-52", "RANK-1", "RANK-53"]);

  await page.getByRole("searchbox", { name: "Search issues" }).fill("Needle");
  await expect(progress.getByRole("article")).toHaveText([/Needle source/]);
  const backlog = board.getByRole("region", { name: "Backlog", exact: true });
  await backlog.scrollIntoViewIfNeeded();
  await expect(backlog.getByRole("article")).toHaveText([/Needle control/]);
  await expect(todo.getByRole("article")).toHaveCount(0);
});
