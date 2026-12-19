/** A block's seeded state, restored in place for each row (`blockStates`, e2e/reset.ts): the
 *  kept tables' classes, the lifecycle, the restore on the migrated schema, the coverage counts,
 *  the server's kept answers, and the restore beside the server's other writers (INFRA-8839 B0).
 *  The rows run in order in one worker, each reading what the row before it did.
 *  @stack real the restore runs on the stack's migrated schema under its server, and the server
 *  keeps answers the restore must make it forget
 */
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
import {
  interleavedWriter,
  type KeptClass,
  keptClasses,
  keptTableClasses,
  snapshotDifference,
  snapshotRowCount,
} from "./harness-postgres";
import { sql } from "./psql";
import { type BlockSeed, blockKey, keptTables, restoreBlock, snapshotSetQuery } from "./reset";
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

/** The block's seed: a seeded issue whose approval request was handed back after a reply, so
 *  `asks.handed_back_reply_id` names a comment of its thread and `comments.ask_id` names the ask;
 *  a thread bob wrote in and alice wrote in after, so his `user_threads` row is unread; one keyed
 *  status change, which records a `request_keys` row and a `request_key_steps` row; and a second
 *  issue, which the same-count replacement does not touch. */
function stateSeed(at: number): BlockSeed<{
  readonly ask: string;
  readonly issue: string;
  readonly other: string;
  readonly status: string;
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
      // The human's comment left the request waiting on its agent, so this call hands it back.
      withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
      const status = await changeIssueStatus(
        other.key,
        { status: "in_progress" },
        { idempotencyKey: STATUS_KEY }
      );
      return {
        ask: asked.ask.id,
        issue: issue.key,
        other: other.key,
        status: JSON.stringify(status),
      };
    },
  };
}

/** The coverage route's `total` and `kinds.issue` (`model.SearchCoverage`), as alice reads them,
 *  as JSON without any `*_seconds` field: those are ages, such as `oldest_lacking_seconds`, which
 *  move with the clock whatever the counts hold. Any answer but 200 fails by name. */
async function coverage(): Promise<string> {
  const response = await fetch(new URL("/api/v1/search/coverage", baseUrl), {
    headers: await userHeaders("alice"),
  });
  const body = await response.text();
  expect(response.status, `GET /api/v1/search/coverage answered ${body}`).toBe(200);
  const { kinds, total } = JSON.parse(body) as { total: unknown; kinds: { issue: unknown } };
  return JSON.stringify({ issue: kinds.issue, total }, (key, value: unknown) =>
    key.endsWith("_seconds") ? undefined : value
  );
}

/** Bob's replies list, without `as_of`, the moment the server read it, which differs on every
 *  read whatever the rows hold. */
async function bobReplies(): Promise<string> {
  const { as_of: _readAt, ...replies } = await listMyReplies({}, { login: "bob" });
  return JSON.stringify(replies);
}

/** What the first row read, which the rows after it compare. */
const first: {
  coverage?: string;
  created?: string;
  eventId?: number;
  replies?: string;
  ask?: string;
} = {};

/** The id of the newest event of `key`'s activity feed, read as a page reads it. */
async function newestEvent(key: string): Promise<{ id: number; feed: string }> {
  const events = await getIssueEvents(key);
  const ids = events.map((event) => Number(event.id));
  return { feed: JSON.stringify(events), id: Math.max(...ids) };
}

test("the first row seeds the block, and the kept tables' classes are the catalog's", async ({
  blockState,
}) => {
  const { ask, issue, other } = await blockState(stateSeed(1));
  const { schema } = blockKey(stateSeed(1));

  // The kept tables' classes, read from the catalog, against those harness-postgres.ts declares.
  const reading = await keptTableClasses(snapshotSetQuery());
  const faults: string[] = [];
  for (const table of keptTables) {
    const declared = keptClasses[table];
    const writers = reading.written.get(table);
    const ordinary = writers?.enabled.includes("O") ?? false;
    const firing = /[AR]/u.test(writers?.enabled ?? "");
    const read: KeptClass = ordinary ? "restored" : firing ? "fires" : "server";
    if (declared === undefined) faults.push(`${table} has no class (catalog: ${read})`);
    else if (declared !== read) {
      faults.push(`${table} is declared ${declared}, the catalog's is ${read} (${writers?.by})`);
    }
    if (ordinary && firing) {
      faults.push(`${table} is written by ordinary and by always triggers (${writers?.by})`);
    }
  }
  for (const [table, writers] of reading.written) {
    if (reading.members.has(table) && /[AR]/u.test(writers.enabled)) {
      faults.push(`${table}, a table of the snapshot set, is written by ${writers.by}`);
    }
  }
  expect(faults, "the kept tables' classes differ from the catalog's").toEqual([]);

  // A control whose step acts on no row cannot fail, so the snapshot must hold the rows each acts on.
  const thin: string[] = [];
  for (const [table, least] of [
    ["asks", 1],
    ["comments", 2],
    ["user_threads", 1],
    ["request_key_steps", 1],
    ["issues", 2],
  ] as const) {
    const rows = await snapshotRowCount(schema, table);
    if (rows < least) thin.push(`${table} holds ${rows} rows, fewer than ${least}`);
  }
  expect(thin, "the snapshot holds too few rows for the restore's cases").toEqual([]);

  // What the snapshot holds, read through the product API before this row writes.
  first.ask = JSON.stringify(await getAsk(ask));
  first.replies = await bobReplies();
  first.coverage = await coverage();

  // The server's kept answer, and the sequence the next row's first event takes: the title change
  // is each row's first write, so its event is the first the row appends.
  await patchIssue(issue, { title: "Title of the first row" });
  const read = await newestEvent(issue);
  expect(read.feed).toContain("Title of the first row");
  first.eventId = read.id;

  // The coverage counts: a write that moves no count shows nothing.
  const created = await createIssue({ project: PROJECT, title: "Counted by the first row" });
  first.created = created.key;
  const after = await coverage();
  expect(after, "an issue created moved no coverage count").not.toEqual(first.coverage);

  // Bob reads his thread, which changes his user_threads row.
  await markThreadRead(ask, new Date().toISOString(), { login: "bob" });
  expect(await bobReplies(), "bob's read changed nothing his replies show").not.toBe(first.replies);

  // A keyed status change of the row's own records one more step.
  await changeIssueStatus(
    other,
    { status: "backlog" },
    { idempotencyKey: "block-state-first-row" }
  );

  // The seed's own step goes, as no product route removes one, so the next restore must insert
  // the snapshot's row under its identity id: its repeat in the next row answers from that row.
  expect(
    await sql(
      `WITH gone AS (DELETE FROM request_key_steps WHERE idempotency_key = '${STATUS_KEY}' RETURNING 1)
       SELECT count(*) FROM gone`
    ),
    "the seed's keyed status change left no request_key_steps row to delete"
  ).not.toBe("0");
});

test("the next row reads the seed as the snapshot holds it, with the server's kept answers forgotten", async ({
  blockState,
}) => {
  const { ask, issue, other, status } = await blockState(stateSeed(1));

  // The lifecycle: the same seeded issue by the returned id, and the first row's writes gone.
  expect((await getIssue(issue)).title).toBe(SEEDED_TITLE);
  await expect(getIssue(first.created ?? "")).rejects.toThrow(/404|not found/iu);

  // The coverage counts are the first row's first answer again.
  expect(await coverage(), "the coverage counts still hold the first row's issue").toEqual(
    first.coverage
  );

  // The handed-back ask and its reply, and bob's unread thread, as the snapshot holds them.
  expect(JSON.stringify(await getAsk(ask))).toBe(first.ask);
  expect(await bobReplies(), "bob's replies are not the snapshot's").toBe(first.replies);

  // The same write as the first row's: the same last_seq and, with the snapshot's created_at, the
  // same feed key. The feed shows this row's change, and its first event takes the first row's id.
  await patchIssue(issue, { title: "Title of the second row" });
  const read = await newestEvent(issue);
  expect(read.feed, "the feed is the bytes the server kept for the row before").toContain(
    "Title of the second row"
  );
  expect(read.feed).not.toContain("Title of the first row");
  expect(read.id, "the event id sequence was not set back").toBe(first.eventId);

  // The next issue takes the first row's key, from the restored projects.next_number.
  expect((await createIssue({ project: PROJECT, title: "Counted again" })).key).toBe(first.created);

  // A repeat of the seed's keyed call answers the seed's entry, read back from request_key_steps.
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
  // Both issues change, so the restore below writes two rows of `issues` under its own id, and one
  // of them still holds the table's newest xmin after the older transaction replaces the other.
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
