/** @stack real a document room that fails and recovers */

import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  getArtifactText,
  userHeaders,
} from "./api";
import { connectedDot, documentEditor } from "./editor";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

const APPEND_ENTRY_TIMEOUT_MS = 25_000;
const COMMENT_TIMEOUT_MS = 30_000;
const OWNER_LOCK_NAMESPACE = 0x4f574e52;

async function holdNextAppend(artifactId: string, gate: string): Promise<void> {
  await sql(`
    create sequence failed_room_append_once;
    create or replace function failed_room_hold() returns trigger language plpgsql as $$
    begin
      if nextval('failed_room_append_once') = 1 then
        perform pg_advisory_xact_lock(${gate});
      end if;
      return new;
    end $$;
    create trigger failed_room_hold before insert on doc_updates
      for each row when (new.artifact_id = ${sqlLiteral(artifactId)}::uuid)
      execute function failed_room_hold();
  `);
}

async function releaseTheRoom(): Promise<void> {
  await sql("drop trigger if exists failed_room_hold on doc_updates");
  await sql("drop function if exists failed_room_hold()");
  await sql("drop sequence if exists failed_room_append_once");
}

test.afterEach(async () => {
  if (process.env.DISPATCH_FAILED_ROOM_PROBE === "1") {
    await releaseTheRoom();
  }
});

async function blockedBackend(
  blocker: string,
  statement: string,
  message: string,
  timeout: number,
  issueOwner?: string
): Promise<string> {
  // The first comment holds the issue owner and is blocked on the room; the second waits on
  // that same owner lock. A settlement waiting on the room alone is not the first comment.
  const heldOwner =
    issueOwner === undefined
      ? ""
      : `and exists (
          select 1 from pg_locks owner
          where owner.pid = activity.pid and owner.locktype = 'advisory' and owner.granted
            and owner.objsubid = 2 and owner.classid::bigint = ${OWNER_LOCK_NAMESPACE}
            and owner.objid::bigint = hashtext(${sqlLiteral(`issue:${issueOwner}`)})::bit(32)::bigint
        )`;
  let pid = "";
  await expect
    .poll(
      async () => {
        pid = await sql(`
          select activity.pid from pg_stat_activity activity
          where activity.datname = current_database()
            and activity.wait_event_type = 'Lock' and activity.wait_event = 'advisory'
            and ${blocker} = any(pg_blocking_pids(activity.pid))
            and activity.query ilike ${sqlLiteral(statement)}
            ${heldOwner}
          order by activity.query_start limit 1
        `);
        return pid;
      },
      { message, timeout }
    )
    .toMatch(/^[0-9]+$/);
  return pid;
}

interface Attempt {
  readonly status: number;
  readonly code: string;
  readonly seconds: number;
}

async function anchoredComment(issueKey: string, body: string, quote: string): Promise<Attempt> {
  const started = Date.now();
  const response = await fetch(`${baseUrl}/api/v1/issues/${issueKey}/comments`, {
    body: JSON.stringify({ anchor: { artifact: "spec", quote }, body }),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method: "POST",
    signal: AbortSignal.timeout(COMMENT_TIMEOUT_MS),
  });
  const text = await response.text();
  let code = "";
  try {
    code = (JSON.parse(text) as { code?: string }).code ?? "";
  } catch {
    code = text.slice(0, 40);
  }
  return { code, seconds: (Date.now() - started) / 1000, status: response.status };
}

test("a writer inside the docs layer when its room fails is told, and the room recovers", async ({
  browser,
}) => {
  test.skip(
    process.env.DISPATCH_FAILED_ROOM_PROBE !== "1",
    "the failed-room probe is opt-in: it parks a durable append and cancels its database backend"
  );
  test.setTimeout(240_000);
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Plan\n\nShip the migration.",
    title: "Failed room probe",
  });
  await createComment(issue.key, { body: "seed" });

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  await expect(editor).toBeVisible();
  await expect(editor).toContainText("Ship the migration.");

  const gate = `hashtextextended(${sqlLiteral(`failed-room probe:${issue.primary_artifact_id}`)}, 0)`;
  const gateOwner = await sql(`
    with fixture_lock as materialized (select pg_advisory_lock(${gate}))
    select pg_backend_pid() from fixture_lock
  `);
  let holding: Promise<Attempt> | undefined;
  let queued: Promise<Attempt> | undefined;
  let holder: Attempt;
  let behind: Attempt;
  try {
    expect(gateOwner, "the fixture's lock holder is a database backend").toMatch(/^[0-9]+$/);
    await holdNextAppend(issue.primary_artifact_id, gate);
    await editor.click();
    await page.keyboard.press("End");
    await page.keyboard.type(" The browser typed this.");
    await expect(editor).toContainText("The browser typed this.");
    const pid = await blockedBackend(
      gateOwner,
      "%insert into doc_updates%",
      "the room's durable insert did not reach the fixture lock",
      APPEND_ENTRY_TIMEOUT_MS
    );
    holding = anchoredComment(issue.key, "the writer that arrives after the failure", "migration");
    void holding.catch(() => undefined);
    const first = await blockedBackend(
      pid,
      "select pg_advisory_xact_lock(hashtext($1))",
      "the first comment did not reach the document lock behind the append",
      COMMENT_TIMEOUT_MS,
      issue.key
    );
    queued = anchoredComment(issue.key, "the writer behind it", "migration");
    void queued.catch(() => undefined);
    await blockedBackend(
      first,
      "select locked_key from public.owner_lock('exclusive',% as owner_lock",
      "the second comment did not reach the issue owner lock behind the first",
      COMMENT_TIMEOUT_MS
    );
    const cancelled = await sql(`select pg_cancel_backend(${pid})`);
    console.log(`FAILED-ROOM cancelled the room's durable append pid=${pid} result=${cancelled}`);
    expect(cancelled).toBe("t");
    [holder, behind] = await Promise.all([holding, queued]);
  } finally {
    await sql(`select pg_advisory_unlock(${gate})`);
    await Promise.allSettled([holding, queued]);
    await releaseTheRoom();
  }
  console.log(
    `FAILED-ROOM first status=${holder.status} code=${holder.code} in ${holder.seconds}s`
  );
  console.log(
    `FAILED-ROOM queued status=${behind.status} code=${behind.code} in ${behind.seconds}s`
  );
  expect(holder.status).toBe(503);
  expect(holder.code).toBe("DOC_SERVICE_UNAVAILABLE");
  expect([201, 503]).toContain(behind.status);
  if (behind.status === 503) {
    expect(behind.code).toBe("DOC_SERVICE_UNAVAILABLE");
  }

  // A fresh socket cannot authenticate against the failed room before its eviction completes.
  const fresh = await alice.newPage();
  await fresh.goto(`/issues/${issue.key}/spec`);
  await expect(connectedDot(fresh)).toHaveText("connected");
  const recovered = await anchoredComment(issue.key, "after the recovery", "migration");
  console.log(
    `FAILED-ROOM recovered status=${recovered.status} code=${recovered.code} in ${recovered.seconds}s`
  );
  expect(recovered.status).toBe(201);

  const text = await getArtifactText(issue.primary_artifact_id);
  console.log(`FAILED-ROOM document text=${JSON.stringify(text.markdown)}`);
  expect(text.markdown).toContain("The browser typed this.");
  await alice.close();
});
