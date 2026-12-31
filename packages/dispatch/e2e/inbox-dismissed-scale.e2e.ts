/** @stack real the real server's first Dismissed page over thousands of stored dismissals:
 *  draws a window of its rows, follows the cursor and restores a row */
import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { createReadStream } from "node:fs";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";

import type { MyRepliesResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import { devSignInPath, dismissInbox, getInbox, listMyReplies } from "./api";
import { countDismissedThreads, dismissedPageQuery, isDismissedPage } from "./dismissed-seed";
import { expectWindowBounds, openDismissed, readWindow, row, WIDE } from "./dismissed-view";
import { targetedListeners } from "./harness-listeners";
import { harnessVariables, stacksVariable, stackValue } from "./harness-ports";
import { type Harness, startHarness } from "./harness-start";
import { pressDone } from "./inbox-filter";
import { inboxList } from "./inbox-pane";
import { bulkReplyThreadsInsert, THREAD_SESSION } from "./inbox-threads";
import { splitDatabaseUrl, withDatabase } from "./pg-url";
import { createServerDatabase, dropDatabase, sqlAt } from "./psql";
import { expect, type TestInfo, test } from "./test";

const copySourceName = "dismissed_physical_source";
const copyDestinationName = "dismissed_physical_destination";
const copyIssue = "CORE-1";
const dumpExec = promisify(execFile);

async function dumpFixture(database: string): Promise<{
  bytes: number;
  digest: string;
  hasMarks: boolean;
  hasLastRoot: boolean;
}> {
  const bin = process.env.DISPATCH_E2E_PG_BIN;
  const { url, password } = splitDatabaseUrl(database);
  const directory = await mkdtemp(join(tmpdir(), "dismissed-dump-"));
  const file = join(directory, "fixture.sql");
  try {
    await dumpExec(
      bin === undefined ? "pg_dump" : join(bin, "pg_dump"),
      [
        "--restrict-key=DismissedFixtureComparison",
        "--no-password",
        "--file",
        file,
        "--dbname",
        url,
      ],
      { env: password === undefined ? process.env : { ...process.env, PGPASSWORD: password } }
    );

    const marks = "COPY public.comment_list_marks (";
    const lastRoot = "Mirror root 5000";
    const digest = createHash("sha256");
    let bytes = 0;
    let hasMarks = false;
    let hasLastRoot = false;
    let tail = "";
    for await (const chunk of createReadStream(file)) {
      digest.update(chunk);
      bytes += chunk.length;
      if (!hasMarks || !hasLastRoot) {
        const text = tail + chunk.toString("latin1");
        hasMarks ||= text.includes(marks);
        hasLastRoot ||= text.includes(lastRoot);
        tail = text.slice(1 - Math.max(marks.length, lastRoot.length));
      }
    }
    return { bytes, digest: digest.digest("hex"), hasMarks, hasLastRoot };
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

async function withPhysicalFixture(
  testInfo: TestInfo,
  run: (origin: string, destination: string) => Promise<void>
): Promise<void> {
  const workerUrl = stackValue(process.env, "DATABASE_URL");
  if (workerUrl === undefined) throw new Error("the physical fixture needs its worker Postgres");
  const server = withDatabase(workerUrl, "postgres");
  const source = withDatabase(server, copySourceName);
  const destination = withDatabase(server, copyDestinationName);
  const timings: Record<string, number> = {};
  const started = performance.now();
  let harness: Harness | undefined;
  await createServerDatabase(server, copySourceName);
  timings.sourceCreateMs = performance.now() - started;
  try {
    await sqlAt(source, [
      "insert into projects(key, name, default_assignee) values ('CORE', 'Core', 'alice')",
      `insert into issues(key, project_key, number, title, rank, created_by)
       values ('CORE-1','CORE',1,'Mirror retries','U','{"kind":"user","id":"alice"}')`,
    ]);
    let step = performance.now();
    await sqlAt(source, [
      bulkReplyThreadsInsert({ count: 5_000, issueKey: copyIssue, prefix: "Mirror" }),
    ]);
    timings.triggerBuildMs = performance.now() - step;
    step = performance.now();
    const expected = await test.step("write and read the trigger-built pg_dump", () =>
      dumpFixture(source));
    timings.sourceDumpMs = performance.now() - step;
    expect(expected.hasMarks).toBe(true);
    expect(expected.hasLastRoot).toBe(true);
    step = performance.now();
    await sqlAt(server, [
      `create database ${copyDestinationName} template ${copySourceName}`,
      `do $$
        declare statement text;
        begin
          for statement in
            select format('alter %sdatabase %I set %s = %L',
              case when owner.rolname is null then '' else format('role %I in ', owner.rolname) end,
              '${copyDestinationName}', split_part(setting, '=', 1), substr(setting, strpos(setting, '=') + 1))
            from pg_db_role_setting
            join pg_database on pg_database.oid = setdatabase
            left join pg_roles owner on owner.oid = setrole,
            unnest(setconfig) setting
            where datname = '${copySourceName}'
          loop
            execute statement;
          end loop;
        end $$`,
    ]);
    timings.physicalCopyMs = performance.now() - step;
    await sqlAt(destination, [
      "set session_replication_role = replica",
      `update public.comment_list_marks m set seq = w.seq + 1
       from public.comments c, public.comment_watermarks w
       where (m.comment_id, m.issue_key) = (c.id, c.issue_key) and w.issue_key = c.issue_key
         and c.issue_key = 'CORE-1' and c.body = 'Mirror root 1'`,
    ]);
    step = performance.now();
    const actual = await test.step("write and read the physical copy pg_dump", () =>
      dumpFixture(destination));
    timings.destinationDumpMs = performance.now() - step;
    expect(actual.digest, "the physical Dismissed copy matches the full trigger-built dump").toBe(
      expected.digest
    );
    timings.fullFixtureMs = performance.now() - started;
    console.log(
      `Dismissed physical phases ${JSON.stringify({ ...timings, dumpBytes: actual.bytes })}`
    );

    const listeners = targetedListeners().filter((listener) => listener.key === "dispatch");
    expect(listeners).toHaveLength(1);
    const workerSettings = JSON.parse(process.env[stacksVariable] || "[]") as Record<
      string,
      string
    >[];
    const workerEnv = workerSettings[testInfo.parallelIndex] ?? {};
    const logDir = testInfo.outputPath("physical-dispatch");
    await mkdir(logDir, { recursive: true });
    step = performance.now();
    harness = await startHarness({
      env: {
        ...workerEnv,
        [stacksVariable]: "",
        [harnessVariables.dispatch]: "",
        DATABASE_URL: destination,
      },
      listeners,
      logDir,
    });
    console.log(`Dismissed copy Dispatch startup ${(performance.now() - step).toFixed(0)} ms`);
    const port = harness.env[harnessVariables.dispatch];
    if (port === undefined)
      throw new Error("the Dispatch process for the physical copy has no port");
    await run(`http://127.0.0.1:${port}`, destination);
  } finally {
    try {
      await harness?.stop();
    } finally {
      await dropDatabase(server, copyDestinationName);
      await dropDatabase(server, copySourceName);
    }
  }
}

async function expectEmptyInbox(options: Parameters<typeof listMyReplies>[1]): Promise<void> {
  const [{ total }, asks] = await Promise.all([
    listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }, options),
    getInbox(options),
  ]);
  expect(total, `alice's Inbox thread total`).toBe(0);
  expect(asks, `alice's Inbox asks`).toHaveLength(0);
}

// SLOW(>=2s): 5,000 threads seeded and dismissed, three more pages and 30 selection steps.
test("the Dismissed view draws a window of its rows over thousands dismissed", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await setLiveSessions([THREAD_SESSION]);
  await withPhysicalFixture(testInfo, async (origin, destination) => {
    const alice = await browser.newContext({ baseURL: origin });
    try {
      const signin = await alice.request.get(devSignInPath("alice"), { maxRedirects: 0 });
      expect(signin.status()).toBe(302);
      const cookies = await alice.cookies(origin);
      const options = {
        login: "alice",
        baseUrl: origin,
        headers: {
          Origin: origin,
          Cookie: cookies.map(({ name, value }) => `${name}=${value}`).join("; "),
        },
      };
      const { dismissed } = await dismissInbox(
        { dismiss_through: new Date().toISOString(), issue: copyIssue },
        options
      );
      expect(dismissed, "the bulk route dismisses all fixture replies").toBe(5_000);
      await sqlAt(destination, [
        "vacuum (analyze) public.comments, public.comment_list_marks, public.user_threads",
      ]);
      expect
        .soft(await countDismissedThreads("alice", options), "alice's dismissed threads")
        .toBe(5_000);
      await expectEmptyInbox(options);
      const page = await alice.newPage();
      await page.setViewportSize(WIDE);
      const nextPages: string[] = [];
      page.on("request", (request) => {
        const cursor = dismissedPageQuery(request)?.get("cursor");
        if (cursor != null) nextPages.push(cursor);
      });
      const opened = await openDismissed(page);
      expect(opened.ids.length).toBeGreaterThan(0);
      expect(opened.ids.length).toBeLessThanOrEqual(200);
      expect(opened.cursor).toBeDefined();

      const box = inboxList(page);
      await expectWindowBounds(page, box, opened.ids);

      const second = page.waitForResponse((response) => isDismissedPage(response, opened.cursor));
      await box.evaluate((scroller) => {
        scroller.scrollTop = scroller.scrollHeight;
      });
      const secondAnswer = (await (await second).json()) as MyRepliesResponse;
      await expect.poll(async () => (await readWindow(box)).loaded).toBe(400);
      expect(nextPages).toEqual([opened.cursor]);

      const more = box.locator('[data-inbox-show-more="done"]');
      const third = page.waitForResponse((response) =>
        isDismissedPage(response, secondAnswer.next_cursor ?? undefined)
      );
      await more.focus();
      const thirdAnswer = (await (await third).json()) as MyRepliesResponse;
      await expect.poll(async () => (await readWindow(box)).loaded).toBe(600);
      await expect(more).toHaveText("Show more");
      const fourth = page.waitForResponse((response) =>
        isDismissedPage(response, thirdAnswer.next_cursor ?? undefined)
      );
      await page.keyboard.press("Enter");
      await fourth;
      await expect.poll(async () => (await readWindow(box)).loaded).toBe(800);
      expect(nextPages).toEqual([opened.cursor, secondAnswer.next_cursor, thirdAnswer.next_cursor]);

      await box.evaluate((scroller) => {
        scroller.scrollTop = 0;
      });
      const firstId = opened.ids[0] ?? "";
      await row(page, firstId).locator("time").first().click();
      await page.mouse.move(0, 0);
      await expect(row(page, firstId)).toHaveAttribute("data-inbox-selected", "true");
      for (let at = 1; at < 30; at += 1) {
        await page.keyboard.press("j");
        const id = opened.ids[at] ?? "";
        await expect(row(page, id)).toHaveAttribute("data-inbox-selected", "true");
        await expect
          .poll(
            () =>
              row(page, id).evaluate((node) => {
                const list = node.closest('[data-testid="inbox-list"]');
                if (list === null) return false;
                const sight = list.getBoundingClientRect();
                const drawn = node.getBoundingClientRect();
                return drawn.top >= sight.top && drawn.bottom <= sight.bottom;
              }),
            { message: `row ${at + 1}, the row in hand, is in view` }
          )
          .toBe(true);
      }

      const back = opened.ids[29] ?? "";
      await row(page, back).locator(`[data-inbox-dismiss="${back}"]`).click();
      await page.mouse.move(0, 0);
      await expect(row(page, back)).toHaveCount(0);
      await pressDone(page, "inbox");
      await expect(row(page, back)).toBeVisible();
    } finally {
      await alice.close();
    }
  });
});
