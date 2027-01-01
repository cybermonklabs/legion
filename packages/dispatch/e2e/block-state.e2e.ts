/** @stack real restores the migrated PostgreSQL schema and checks the server's answers. */
import { readFileSync } from "node:fs";
import {
  baseUrl,
  changeIssueStatus,
  createComment,
  createIssue,
  createProject,
  getAsk,
  getIssue,
  getIssueEvents,
  listMyReplies,
  markThreadRead,
  patchIssue,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { interleavedWriter, snapshotDifference, snapshotRowCount } from "./harness-postgres";
import { sql } from "./psql";
import {
  type BlockSeed,
  blockKey,
  readSnapshotClasses,
  rebuiltTables,
  restoreBlock,
} from "./reset";
import { expect, test } from "./test";

test.describe.configure({ mode: "serial" });
test.use({ seededByBlock: true });

const PROJECT = "BLKS";
const SEEDED_TITLE = "Seeded title";
const session = {
  actor: {
    kind: "session" as const,
    id: "e2e-block-session",
    origin: { session_title: "architect" },
  },
  as: "agent" as const,
};
const STATUS_KEY = "block-state-seed-status";

function stateSeed(at: number): BlockSeed<{
  readonly ask: string;
  readonly issue: string;
  readonly other: string;
  readonly status: string;
  readonly unappended: string;
}> {
  return {
    name: "block-state spec",
    params: { at },
    run: async () => {
      await createProject({ key: PROJECT, name: "Block state" });
      const issue = await createIssue({ project: PROJECT, spec: "The plan.", title: SEEDED_TITLE });
      const other = await createIssue({ project: PROJECT, title: "Second issue" });
      const asked = withOpenedAsk(
        await requestApproval(
          issue.primary_artifact_id,
          { summary: "The seeded request." },
          session
        )
      );
      await createComment(
        issue.key,
        { ask_id: asked.ask.id, body: "Bob writes in the thread." },
        { login: "bob" }
      );
      await createComment(
        issue.key,
        { ask_id: asked.ask.id, body: "Please clarify the rollout." },
        { login: "alice" }
      );
      withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
      const status = await changeIssueStatus(
        other.key,
        { status: "in_progress" },
        { idempotencyKey: STATUS_KEY }
      );
      // An issue with no event, as a seed that writes issues by SQL leaves one: the restore puts it
      // back with its row of issues_never_appended, which the triggers on issues write.
      const unappended = await createIssue({ project: PROJECT, title: "Never appended" });
      await sql(`UPDATE issues SET last_seq = 0 WHERE key = '${unappended.key}'`);
      return {
        ask: asked.ask.id,
        issue: issue.key,
        other: other.key,
        status: JSON.stringify(status),
        unappended: unappended.key,
      };
    },
  };
}

async function coverage(): Promise<string> {
  let status = 0;
  let body = "";
  await expect
    .poll(
      async () => {
        const response = await fetch(new URL("/api/v1/search/coverage", baseUrl), {
          headers: await userHeaders("alice"),
        });
        status = response.status;
        body = await response.text();
        return (
          status === 503 &&
          (JSON.parse(body) as { code?: string }).code === "SEARCH_COVERAGE_NOT_FILLED"
        );
      },
      { message: "the server did not activate search upkeep again after the reset or the restore" }
    )
    .toBe(false);
  expect(status, `GET /api/v1/search/coverage answered ${body}`).toBe(200);
  const { kinds, total } = JSON.parse(body) as { total: unknown; kinds: { issue: unknown } };
  return JSON.stringify({ issue: kinds.issue, total }, (key, value: unknown) =>
    key.endsWith("_seconds") ? undefined : value
  );
}

async function bobReplies(): Promise<string> {
  const { as_of: _readAt, ...replies } = await listMyReplies({}, { login: "bob" });
  return JSON.stringify(replies);
}

const first: {
  coverage?: string;
  created?: string;
  eventId?: number;
  replies?: string;
  ask?: string;
} = {};

async function newestEvent(key: string): Promise<{ id: number; feed: string }> {
  const events = await getIssueEvents(key);
  const ids = events.map((event) => Number(event.id));
  return { feed: JSON.stringify(events), id: Math.max(...ids) };
}

async function rebuiltRows(): Promise<{ folds: string; neverAppended: string }> {
  return {
    folds: await sql(
      `SELECT count(*) FROM issues i FULL JOIN issue_folds f USING (key)
         WHERE i.key IS NULL OR f.key IS NULL OR f.project_key <> i.project_key
           OR f.key_folded <> issue_fold(i.key) OR f.title_folded <> issue_fold(i.title)`
    ),
    neverAppended: await sql(
      `SELECT coalesce(string_agg(coalesce(i.key, '-') || '/' || coalesce(n.key, '-'), ' '), '')
         FROM (SELECT key FROM issues WHERE last_seq = 0) i FULL JOIN issues_never_appended n USING (key)`
    ),
  };
}

test("a snapshot taken before the older search upkeep went is restored after it", async ({
  blockState,
}) => {
  const { issue } = await blockState(stateSeed(1));
  const { schema } = blockKey(stateSeed(1));
  const standing = `select count(*) from pg_class where relname in ('search_coverage_issues', 'embedding_issue_sources')`;
  console.error(`PROBE older tables before the drop: ${await sql(standing)}`);
  await sql(
    readFileSync(
      new URL("../../envoy/internal/dispatch/store/kepttriggers/drop.sql", import.meta.url),
      "utf8"
    )
  );
  console.error(`PROBE older tables after the drop: ${await sql(standing)}`);
  await restoreBlock(schema);
  expect((await getIssue(issue)).title).toBe(SEEDED_TITLE);
});

// SLOW(>=2s): the block is seeded, the catalog's classes are read, and the coverage waits until the
// server activates search upkeep again after the reset.
test("the first row seeds the block, and the kept tables' classes are the catalog's", async ({
  blockState,
}) => {
  const { ask, issue, other, unappended } = await blockState(stateSeed(1));
  const { schema } = blockKey(stateSeed(1));

  const classes = await readSnapshotClasses();
  expect(
    classes.faults,
    `the catalog's reading of the snapshot set:\n${classes.lines.join("\n")}`
  ).toEqual([]);
  for (const table of rebuiltTables) {
    await expect(snapshotRowCount(schema, table), `the snapshot holds ${table}`).rejects.toThrow(
      "holds no table"
    );
  }

  const thin: string[] = [];
  for (const [table, least] of [
    ["asks", 1],
    ["comments", 2],
    ["user_threads", 1],
    ["request_key_steps", 1],
    ["issues", 3],
  ] as const) {
    const rows = await snapshotRowCount(schema, table);
    if (rows < least) thin.push(`${table} holds ${rows} rows, fewer than ${least}`);
  }
  expect(thin, "the snapshot holds too few rows for the restore's cases").toEqual([]);
  expect(await rebuiltRows(), "issue_folds or issues_never_appended differ from issues").toEqual({
    folds: "0",
    neverAppended: `${unappended}/${unappended}`,
  });

  first.ask = JSON.stringify(await getAsk(ask));
  first.replies = await bobReplies();
  first.coverage = await coverage();

  await patchIssue(issue, { title: "Title of the first row" });
  const read = await newestEvent(issue);
  expect(read.feed).toContain("Title of the first row");
  first.eventId = read.id;

  const created = await createIssue({ project: PROJECT, title: "Counted by the first row" });
  first.created = created.key;
  const after = await coverage();
  expect(after, "an issue created moved no coverage count").not.toEqual(first.coverage);

  await markThreadRead(ask, new Date().toISOString(), { login: "bob" });
  expect(await bobReplies(), "bob's read changed nothing his replies show").not.toBe(first.replies);

  await changeIssueStatus(
    other,
    { status: "backlog" },
    { idempotencyKey: "block-state-first-row" }
  );

  expect(
    await sql(
      `WITH gone AS (DELETE FROM request_key_steps WHERE idempotency_key = '${STATUS_KEY}' RETURNING 1)
       SELECT count(*) FROM gone`
    ),
    "the seed's keyed status change left no request_key_steps row to delete"
  ).not.toBe("0");
});

// SLOW(>=2s): the coverage waits until the server activates search upkeep again after the restore.
test("the next row reads the seed as the snapshot holds it, with the server's kept answers forgotten", async ({
  blockState,
}) => {
  const { ask, issue, other, status, unappended } = await blockState(stateSeed(1));

  expect((await getIssue(issue)).title).toBe(SEEDED_TITLE);
  expect(
    await rebuiltRows(),
    "the restore left issue_folds or issues_never_appended other than its issues"
  ).toEqual({ folds: "0", neverAppended: `${unappended}/${unappended}` });
  await expect(getIssue(first.created ?? "")).rejects.toThrow(/404|not found/iu);

  expect(await coverage(), "the coverage counts still hold the first row's issue").toEqual(
    first.coverage
  );

  expect(JSON.stringify(await getAsk(ask))).toBe(first.ask);
  expect(await bobReplies(), "bob's replies are not the snapshot's").toBe(first.replies);

  await patchIssue(issue, { title: "Title of the second row" });
  const read = await newestEvent(issue);
  expect(read.feed, "the feed is the bytes the server kept for the row before").toContain(
    "Title of the second row"
  );
  expect(read.feed).not.toContain("Title of the first row");
  expect(read.id, "the event id sequence was not set back").toBe(first.eventId);

  expect((await createIssue({ project: PROJECT, title: "Counted again" })).key).toBe(first.created);

  expect(
    JSON.stringify(
      await changeIssueStatus(other, { status: "in_progress" }, { idempotencyKey: STATUS_KEY })
    )
  ).toBe(status);
});

test("a restore waits for a writer that holds a table of the set, and takes its row", async ({
  blockState,
}) => {
  await blockState(stateSeed(1));
  const { schema } = blockKey(stateSeed(1));
  const writer = await interleavedWriter("dispatch-e2e-block-writer");
  try {
    await writer.run(
      "BEGIN",
      "SET LOCAL session_replication_role = replica",
      `INSERT INTO request_key_steps (login, idempotency_key, entry, moved)
         SELECT login, idempotency_key, entry, moved FROM request_key_steps LIMIT 1`
    );
    const warnings: string[] = [];
    let ended = false;
    const restoring = restoreBlock(schema, (line) => warnings.push(line)).finally(() => {
      ended = true;
    });
    restoring.catch(() => undefined);
    await expect
      .poll(
        () =>
          ended ||
          warnings.some(
            (line) =>
              line.includes("restore: waiting for request_key_steps") &&
              line.includes(`pid ${writer.pid}`)
          ),
        { message: "the restore neither ended nor waited for the writer's request_key_steps" }
      )
      .toBe(true);
    await writer.run("COMMIT");
    await restoring;
    expect(
      await snapshotDifference(schema, "request_key_steps"),
      "the writer's row outlived the restore"
    ).toEqual([]);
  } finally {
    writer.close();
  }
});

test("a restore puts back a row an older transaction replaced in place", async ({ blockState }) => {
  const { issue, other } = await blockState(stateSeed(1));
  const { schema } = blockKey(stateSeed(1));
  await patchIssue(issue, { title: "Changed by the row" });
  await patchIssue(other, { title: "Other changed by the row" });
  const writer = await interleavedWriter("dispatch-e2e-block-writer");
  try {
    await writer.run("BEGIN", "SELECT pg_current_xact_id()");
    await restoreBlock(schema);
    await writer.run(
      `UPDATE issues SET title = 'Replaced by an older transaction' WHERE key = '${issue}'`,
      "COMMIT"
    );
    expect(await sql(`SELECT count(*) FROM issues`)).toBe(
      String(await snapshotRowCount(schema, "issues"))
    );
    await restoreBlock(schema);
    expect((await getIssue(issue)).title).toBe(SEEDED_TITLE);
  } finally {
    writer.close();
  }
});

test("a block of the same name with other parameters gets a snapshot of its own", async ({
  blockState,
}) => {
  await blockState(stateSeed(2));
  const one = blockKey(stateSeed(1)).schema;
  const two = blockKey(stateSeed(2)).schema;
  expect(two).not.toBe(one);
  expect(await snapshotRowCount(two, "issues")).toBeGreaterThanOrEqual(2);
  expect(await snapshotRowCount(one, "issues")).toBeGreaterThanOrEqual(2);
});
