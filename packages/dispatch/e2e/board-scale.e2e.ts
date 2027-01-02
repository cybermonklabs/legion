/** @stack real an INFRA-sized project seeded in Postgres; the server's list reads and their
 *  bytes are the assertion */
import { TIMING_MARK } from "../web/src/lib/timing-contract";
import { createProject } from "./api";
import { sql } from "./psql";
import { expect, test } from "./test";
import { asUser } from "./users";

const counts = {
  triage: 280,
  backlog: 373,
  todo: 427,
  in_progress: 616,
  needs_review: 75,
  testing: 131,
  retro: 32,
  icebox: 17,
  done: 7657,
} as const;

// The status population matches the production measurement. Titles and handles are synthetic.
test("an INFRA-sized Board first load", async ({ browser }, info) => {
  const mode = process.env.DISPATCH_BOARD_SCALE;
  test.skip(mode !== "before" && mode !== "after", "run with DISPATCH_BOARD_SCALE=before or after");
  await createProject({ key: "LOAD", name: "Board load comparison" });
  const values = Object.entries(counts).map(([status, total]) => `('${status}', ${total})`);
  await sql(`
    begin;
    set local session_replication_role = replica;
    insert into issues (key, project_key, number, title, status, closed_at, created_by, rank)
    select 'LOAD-' || n, 'LOAD', n,
           'Synthetic issue ' || n || ': explain the observed change in the active Dispatch workflow',
           status, case when status = 'done' then current_timestamp end,
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from (
        select status, row_number() over (order by status, entry)::int as n
          from (values ${values.join(",")}) as sizes(status, count)
          cross join lateral generate_series(1, count) as entry
      ) fixture;
    commit;`);
  const context = await asUser(browser, "alice");
  try {
    await context.addInitScript(() => {
      localStorage.setItem("dispatch.project.issue-view:alice", "board");
    });
    const page = await context.newPage();
    const lists: { limit: string | null; status: string | null; bodySize: Promise<number> }[] = [];
    page.on("response", (response) => {
      const url = new URL(response.url());
      if (
        url.pathname === "/api/v2/projects/LOAD/issues" ||
        (url.pathname === "/api/v2/issues" &&
          url.searchParams.get("project") === "LOAD" &&
          url.searchParams.get("limit") !== "1")
      ) {
        lists.push({
          limit: url.searchParams.get("limit"),
          status: url.searchParams.get("status"),
          bodySize: response.body().then((body) => body.length),
        });
      }
    });
    await page.goto("/projects/LOAD/issues");
    const board = page.getByRole("region", { name: "Project board", exact: true });
    const triage = board.getByRole("region", { name: "Triage", exact: true });
    await expect(triage.getByRole("article").first()).toBeVisible({ timeout: 30_000 });
    await expect(board.getByRole("region", { name: "Done (collapsed)" })).toContainText("7657");
    const mark = await page.waitForFunction((name) => {
      const entries = performance.getEntriesByName(name, "mark") as PerformanceMark[];
      return entries.find(({ detail }) => detail?.view === "board")?.detail;
    }, TIMING_MARK.firstLoad);
    const data = await Promise.all(
      lists.map(async ({ limit, status, bodySize }) => ({
        limit,
        status,
        bytes: await bodySize,
      }))
    );
    const receipt = {
      mode,
      counts,
      records: Object.values(counts).reduce((total, count) => total + count, 0),
      firstLoad: await mark.jsonValue(),
      listReads: data.length,
      listBytes: data.reduce((bytes, read) => bytes + read.bytes, 0),
      listResponses: data,
    };
    await info.attach("board-scale", {
      body: JSON.stringify(receipt),
      contentType: "application/json",
    });
    console.log(`BOARD_SCALE ${JSON.stringify(receipt)}`);
    if (mode === "before") {
      expect(data.length).toBe(1);
      expect(data[0]?.limit).toBeNull();
      expect(receipt.listBytes).toBeGreaterThan(5_000_000);
    } else {
      expect(data).toHaveLength(9);
      expect(data.filter((read) => read.status === "done").map((read) => read.limit)).toEqual([
        "1",
      ]);
      expect(data.every((read) => read.limit === "50" || read.limit === "1")).toBe(true);
      expect(receipt.listBytes).toBeLessThan(500_000);
      const mounted = await triage.getByRole("article").count();
      expect(mounted, "Triage mounts no card").toBeGreaterThan(0);
      expect(mounted, "Triage mounts every card of its first page").toBeLessThan(50);
    }
  } finally {
    await context.close();
  }
});
