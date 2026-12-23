import { writeFile } from "node:fs/promises";

import { TIMING_MARK } from "../web/src/lib/timing-contract";
import { createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("the Board's first load reads pages and counts, not the entire project", async ({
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
        (url.pathname === "/api/v1/issues" || url.pathname === "/api/v2/issues") &&
        url.searchParams.getAll("project").includes("BOARD")
      ) {
        lists.push({
          path: url.pathname + url.search,
          bytes: response.body().then((body) => body.length),
        });
      }
    });
    await page.goto("/projects/BOARD/issues");
    const board = page.getByRole("region", { name: "Project board" });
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
