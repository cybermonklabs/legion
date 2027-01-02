import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { routes } from "./index";
import { queries } from "./source";
import { checkRefresh, checkRoutes, replayPullsSql, runPullsSqlFixture } from "./sql-fixture";
import { at, eightReceiptStep } from "./sql-fixture-scenarios";
import {
  checksDelivery,
  jobRow,
  publishSteps,
  repo,
  runRow,
  storeJobsTable,
  syntheticQuery,
} from "./sql-fixture-store";

test("publishes the Pulls tables from the recorded answers to the exact refresh SQL and serves the review from its store write", async () => {
  const replay = await replayPullsSql();
  await runPullsSqlFixture(
    replay.read,
    async (fixture) => {
      checkRefresh(fixture);
      await checkRoutes(fixture);
    },
    routes
  );
  replay.assertUsed();
});

test("publishes all eight newest receipts, including the two check-linked jobs the old read missed", async () => {
  const replay = await replayPullsSql(eightReceiptStep.state);
  await publishSteps(
    () => replay.read,
    [eightReceiptStep],
    ({ db }) => {
      const rows = db
        .query<{ repo: string; number: number; newest: number }, []>(
          "SELECT repo, number, newest FROM pulls_newest ORDER BY repo, number"
        )
        .all();
      const receiptAt = (minute: number) => at(1350 + minute);
      expect(rows).toEqual([
        { repo, number: 71, newest: receiptAt(30) },
        { repo, number: 72, newest: receiptAt(160) },
        { repo, number: 73, newest: receiptAt(30) },
        { repo, number: 74, newest: receiptAt(161) },
        { repo, number: 75, newest: receiptAt(100) },
        { repo, number: 76, newest: receiptAt(30) },
        { repo, number: 77, newest: receiptAt(105) },
        { repo, number: 78, newest: receiptAt(115) },
      ]);
      const old = new Map([
        [71, receiptAt(30)],
        [72, receiptAt(30)],
        [73, receiptAt(30)],
        [74, receiptAt(100)],
        [75, receiptAt(100)],
        [76, receiptAt(30)],
        [77, receiptAt(105)],
        [78, receiptAt(115)],
      ]);
      expect(
        rows.filter(({ number, newest }) => newest !== old.get(number)).map(({ number }) => number)
      ).toEqual([72, 74]);
    }
  );
  replay.assertUsed();
});

const clickhouse = process.env.ACTIVITY_CLICKHOUSE ?? Bun.which("clickhouse") ?? "";

test.skipIf(clickhouse === "")(
  "listed newest receipts restrict jobs to selected attempts and exact checks at the source",
  () => {
    const other = "example/gadgets";
    const wrongRevision = checksDelivery(41, at(11), [["32", "Wrong revision", "failure"]]);
    const attempt = { rank: 3, status: "completed", pulls: [49] };
    const sql = syntheticQuery(
      queries.newestListed,
      [
        ["repos", `['${repo}','${other}']`],
        ["numbers", "[41,42]"],
        ["from", String(at(0))],
        ["observedAt", String(at(60))],
      ],
      {
        credits: [],
        deliveries: [
          checksDelivery(41, at(10), [
            ["31", "Matching check", "failure"],
            ["34", "Late job", "failure"],
          ]),
          {
            ...wrongRevision,
            payload: wrongRevision.payload.replace('"sha":"a1b2c3"', '"sha":"d4e5f6"'),
          },
          checksDelivery(49, at(12), [["33", "Unlisted pull", "failure"]]),
        ],
        runs: [
          runRow("700", at(5), { ...attempt, attempt: 2, pulls: [41] }),
          runRow("700", at(6), attempt),
          runRow("701", at(7), { ...attempt, attempt: 2 }),
          runRow("700", at(8), { ...attempt, repo: other, attempt: 2, pulls: [41] }),
          runRow("701", at(9), { ...attempt, repo: other, pulls: [42] }),
        ],
        jobs: [
          jobRow("11", "700", at(-2), { attempt: 2 }),
          jobRow("12", "700", at(60), { attempt: 2, written: at(60) }),
          jobRow("13", "700", at(59), { attempt: 2, written: at(61) }),
          jobRow("21", "700", at(20)),
          jobRow("22", "701", at(20), { attempt: 2 }),
          jobRow("23", "700", at(20), { repo: other, attempt: 2 }),
          jobRow("31", "800", at(60), { written: at(60) }),
          jobRow("31", "800", at(50), { repo: other }),
          jobRow("32", "800", at(50)),
          jobRow("33", "800", at(50)),
          jobRow("34", "800", at(58), { written: at(61) }),
        ],
      }
    );
    expect(sql).not.toMatch(/\bjobs AS \([\s\S]+?GROUP BY repository, run_id, run_attempt/);
    const attemptInput = sql.match(
      /\n\s*(FROM \(\s*SELECT repository, run_id, run_attempt,[\s\S]+?ARRAY JOIN a\.pull_requests AS number)\b/
    )?.[1];
    const checkInput = sql.match(
      /\bUNION ALL\s+SELECT[^\n]+\n\s*(FROM \(\s*SELECT[\s\S]+?ON j\.repository = c\.repo AND j\.job_id = c\.check_id AND j\.head_sha = c\.revision)\b/
    )?.[1];
    const result = sql.lastIndexOf("\n    SELECT p.repo AS repo, p.number AS number,");
    if (!attemptInput || !checkInput || result < 0)
      throw new Error("Could not locate jobs after both joins in the listed newest-receipt query.");

    const probe = `${sql.slice(0, result)}
      SELECT job FROM (
        SELECT concat('attempt ', j.repository, '#', toString(j.job_id)) AS job
        ${attemptInput.replace("run_attempt, received_at", "run_attempt, job_id, received_at")}
        WHERE j.job_id IS NOT NULL
        UNION ALL
        SELECT concat('check ', j.repository, '#', toString(j.job_id)) AS job
        ${checkInput}
      ) SETTINGS join_use_nulls = 1`;
    const scratch = mkdtempSync(join(tmpdir(), "activity-pulls-scope-"));
    try {
      const read = (query: string) => {
        const run = Bun.spawnSync(
          [
            clickhouse,
            "local",
            "--path",
            scratch,
            "--max_threads",
            "2",
            "--output-format",
            "TabSeparatedRaw",
            "--query",
            query,
          ],
          { cwd: scratch, stdout: "pipe", stderr: "pipe", timeout: 20_000 }
        );
        if (!run.success) throw new Error(`ClickHouse local failed: ${run.stderr.toString()}`);
        return run.stdout.toString().trim().split("\n").sort();
      };
      expect(read(probe)).toEqual([
        "attempt example/widgets#11",
        "attempt example/widgets#12",
        "check example/widgets#31",
      ]);
      expect(read(sql)).toEqual([`${other}\t42\t${at(9)}`, `${repo}\t41\t${at(60)}`]);
    } finally {
      rmSync(scratch, { recursive: true, force: true });
    }
  },
  30_000
);

/** The output of `statements`, run in order by ClickHouse local in a new data directory. */
function runLocal(statements: string) {
  const scratch = mkdtempSync(join(tmpdir(), "activity-pulls-local-"));
  try {
    const file = join(scratch, "statements.sql");
    writeFileSync(file, statements);
    const run = Bun.spawnSync(
      [
        clickhouse,
        "local",
        "--path",
        scratch,
        "--max_threads",
        "2",
        "--output-format",
        "TabSeparatedRaw",
        "--queries-file",
        file,
      ],
      { cwd: scratch, stdout: "pipe", stderr: "pipe", timeout: 20_000 }
    );
    if (!run.success) throw new Error(`ClickHouse local failed: ${run.stderr.toString()}`);
    return run.stdout.toString();
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

test.skipIf(clickhouse === "")(
  "jobs of other attempts in the repository add no granules to the newest-receipt job reads",
  () => {
    const rows = {
      credits: [],
      deliveries: [checksDelivery(41, at(10), [["31", "Linked check", "failure"]])],
      runs: [runRow("700", at(5), { rank: 3, status: "completed", pulls: [41] })],
      jobs: [],
    };
    const selected = [
      jobRow("11", "700", at(20)),
      jobRow("12", "700", at(21)),
      jobRow("31", "750", at(22)),
    ];
    // Jobs of 40 attempts that no selected pull request links, in their own part and window.
    const others = Array.from({ length: 40 }, (_, index) =>
      jobRow(String(8_000 + index), String(800 + index), at(30))
    );
    const sql = syntheticQuery(
      queries.newestListed,
      [
        ["repos", `['${repo}']`],
        ["numbers", "[41]"],
        ["from", String(at(0))],
        ["observedAt", String(at(60))],
      ],
      rows,
      { "events.ci_jobs_public": "store_jobs" }
    );
    const jobReads = (parts: (typeof selected)[]) => {
      const plan = runLocal(`${storeJobsTable("store_jobs", parts)};\nEXPLAIN indexes = 1 ${sql};`);
      return [
        ...plan.matchAll(
          /ReadFromMergeTree \((?:\w+\.)?store_jobs\)\n(?:.*\n)*?.*Parts: \d+ \| Granules: (\d+)/g
        ),
      ].map((read) => Number(read[1]));
    };

    const alone = jobReads([selected]);
    expect(alone).toHaveLength(2);
    expect(jobReads([selected, others])).toEqual(alone);
    expect(runLocal(`${storeJobsTable("store_jobs", [selected, others])};\n${sql};`).trim()).toBe(
      `${repo}\t41\t${at(22)}`
    );
  },
  30_000
);
