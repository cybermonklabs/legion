/** @stack real a document room that fails and recovers */

import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  getArtifactText,
  userHeaders,
} from "./api";
import { documentEditor } from "./editor";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { expect, test } from "./test";
import { asUser } from "./users";

async function holdTheRoomFor(seconds: number): Promise<void> {
  await sql(`
    create or replace function failed_room_hold() returns trigger language plpgsql as $$
    begin
      perform pg_sleep(${seconds});
      return new;
    end $$;
  `);
  await sql(`
    drop trigger if exists failed_room_hold on doc_updates;
    create trigger failed_room_hold before insert on doc_updates
      for each row execute function failed_room_hold();
  `);
}

async function releaseTheRoom(): Promise<void> {
  await sql("drop trigger if exists failed_room_hold on doc_updates");
  await sql("drop function if exists failed_room_hold()");
}

test.afterEach(async () => {
  if (process.env.DISPATCH_FAILED_ROOM_PROBE === "1") {
    await releaseTheRoom();
  }
});

async function heldAppendPid(): Promise<string> {
  for (let attempt = 0; attempt < 250; attempt += 1) {
    const pid = await sql(`
      select pid from pg_stat_activity
      where datname = current_database()
        and wait_event = 'PgSleep'
        and query ilike '%doc_updates%'
      order by query_start limit 1
    `);
    if (pid !== "") {
      return pid;
    }
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error("no append was held in its insert");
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
    signal: AbortSignal.timeout(30_000),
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
    "the failed-room probe is opt-in: it holds a durable append for 20 s and cancels a backend"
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

  await editor.click();
  await page.keyboard.press("End");
  await page.keyboard.type(" The browser typed this.");
  await expect(editor).toContainText("The browser typed this.");

  let holding: Promise<Attempt>;
  let queued: Promise<Attempt>;
  await holdTheRoomFor(20);
  try {
    const pid = await heldAppendPid();
    holding = anchoredComment(issue.key, "the writer that arrives after the failure", "migration");
    await new Promise((resolve) => setTimeout(resolve, 1000));
    queued = anchoredComment(issue.key, "the writer behind it", "migration");
    await new Promise((resolve) => setTimeout(resolve, 1000));
    const cancelled = await sql(`select pg_cancel_backend(${pid})`);
    console.log(`FAILED-ROOM cancelled the room's durable append pid=${pid} result=${cancelled}`);
  } finally {
    await releaseTheRoom();
  }

  const holder = await holding;
  console.log(
    `FAILED-ROOM first status=${holder.status} code=${holder.code} in ${holder.seconds}s`
  );
  const behind = await queued;
  console.log(
    `FAILED-ROOM queued status=${behind.status} code=${behind.code} in ${behind.seconds}s`
  );
  expect(holder.status).toBe(503);
  expect(holder.code).toBe("DOC_SERVICE_UNAVAILABLE");
  expect([201, 503]).toContain(behind.status);
  if (behind.status === 503) {
    expect(behind.code).toBe("DOC_SERVICE_UNAVAILABLE");
  }

  let recovered = await anchoredComment(issue.key, "after the recovery", "migration");
  for (let attempt = 0; attempt < 20 && recovered.status !== 201; attempt += 1) {
    await new Promise((resolve) => setTimeout(resolve, 1000));
    recovered = await anchoredComment(issue.key, `after the recovery ${attempt}`, "migration");
  }
  console.log(
    `FAILED-ROOM recovered status=${recovered.status} code=${recovered.code} in ${recovered.seconds}s`
  );
  expect(recovered.status).toBe(201);

  const text = await getArtifactText(issue.primary_artifact_id);
  console.log(`FAILED-ROOM document text=${JSON.stringify(text.markdown)}`);
  expect(text.markdown).toContain("The browser typed this.");
  await alice.close();
});
