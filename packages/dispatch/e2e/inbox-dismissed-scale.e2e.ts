/** @stack real the real server's first Dismissed page over thousands of stored dismissals:
 *  draws a window of its rows, follows the cursor and restores a row */
import { execFile } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { createReadStream } from "node:fs";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { promisify } from "node:util";
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";

import type { MyRepliesResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import {
  createIssue,
  createProject,
  devSignInPath,
  dismissInbox,
  getInbox,
  listMyReplies,
  sessionCookieName,
} from "./api";
import { keepTodaysConversation } from "./conversation-option";
import {
  countDismissedThreads,
  dismissedPageQuery,
  isDismissedPage,
  seedDismissedThreads,
} from "./dismissed-seed";
import { expectWindowBounds, openDismissed, readWindow, row, WIDE } from "./dismissed-view";
import { insertItemsAt } from "./hand-written-rows";
import { targetedListeners } from "./harness-listeners";
import { harnessVariables, stacksVariable, stackValue } from "./harness-ports";
import { harnessSignIn } from "./harness-signin";
import { startHarness } from "./harness-start";
import { pressDone } from "./inbox-filter";
import { inboxList } from "./inbox-pane";
import { seedBulkReplyThreads, THREAD_SESSION } from "./inbox-threads";
import { splitDatabaseUrl, withDatabase } from "./pg-url";
import { createServerDatabase, dropDatabase, migratedDatabaseName, sqlAt } from "./psql";
import { type Browser, type BrowserContext, expect, type TestInfo, test } from "./test";
import { asUser } from "./users";

const dumpExec = promisify(execFile);
type InboxOptions = NonNullable<Parameters<typeof listMyReplies>[1]>;

async function dumpFixture(
  database: string,
  outputDir: string
): Promise<{
  bytes: number;
  digest: string;
  hasMarks: boolean;
  hasLastRoot: boolean;
}> {
  const bin = process.env.DISPATCH_E2E_PG_BIN;
  const { url, password } = splitDatabaseUrl(database);
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => name !== "PGHOSTADDR")
  );
  if (password !== undefined) env.PGPASSWORD = password;
  const directory = await mkdtemp(join(outputDir, "dismissed-dump-"));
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
      { env }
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

async function fixtureServer(): Promise<string | undefined> {
  const workerDatabase = stackValue(process.env, "DATABASE_URL");
  // A stack can use a database named by its caller.
  if (
    !workerDatabase ||
    !process.env[stacksVariable] ||
    process.env.PLAYWRIGHT_BASE_URL ||
    workerDatabase === process.env.DATABASE_URL?.trim() ||
    harnessSignIn !== "dev"
  ) {
    return undefined;
  }
  const server = withDatabase(workerDatabase, "postgres");
  const template = await sqlAt(server, [
    `select datname from pg_database where datname = '${migratedDatabaseName}'`,
  ]);
  if (template === migratedDatabaseName) return server;
  if (process.env.DISPATCH_E2E_PG_TEMPLATE) {
    throw new Error(`the prebuilt Dismissed fixture is missing ${migratedDatabaseName}`);
  }
  return undefined;
}

async function withFixtureDispatch<T>(
  browser: Browser,
  testInfo: TestInfo,
  database: string,
  logDir: string,
  run: (alice: BrowserContext, options: InboxOptions) => Promise<T>
): Promise<T> {
  const listeners = targetedListeners().filter((listener) => listener.key === "dispatch");
  expect(listeners).toHaveLength(1);
  const workerSettings = JSON.parse(process.env[stacksVariable] ?? "[]") as Record<
    string,
    string
  >[];
  const workerEnv = workerSettings[testInfo.parallelIndex];
  if (workerEnv === undefined) throw new Error("the Dismissed fixture has no worker stack");
  const harness = await startHarness({
    env: {
      ...workerEnv,
      [stacksVariable]: "",
      [harnessVariables.dispatch]: "",
      DATABASE_URL: database,
    },
    listeners,
    logDir,
  });
  try {
    const port = harness.env[harnessVariables.dispatch];
    if (port === undefined) throw new Error("the Dispatch process for the fixture has no port");
    const origin = `http://127.0.0.1:${port}`;
    const alice = await browser.newContext({ baseURL: origin });
    try {
      // Each fixture server signs its own sessions.
      const signin = await alice.request.get(devSignInPath("alice"), { maxRedirects: 0 });
      expect(signin.status()).toBe(302);
      const cookie = (await alice.cookies(origin)).find(({ name }) => name === sessionCookieName);
      if (cookie === undefined) throw new Error("the Dismissed fixture sign-in set no session");
      return await run(alice, {
        login: "alice",
        baseUrl: origin,
        session: {
          Origin: origin,
          Cookie: `${cookie.name}=${cookie.value}`,
        },
      });
    } finally {
      await alice.close();
    }
  } finally {
    await harness.stop();
  }
}

async function withPhysicalFixture(
  browser: Browser,
  server: string,
  testInfo: TestInfo,
  run: (
    alice: BrowserContext,
    options: InboxOptions,
    issue: string,
    database: string
  ) => Promise<void>
): Promise<void> {
  const suffix = randomUUID().replaceAll("-", "");
  const sourceName = `dismissed_source_${suffix}`;
  const copyName = `dismissed_copy_${suffix}`;
  const source = withDatabase(server, sourceName);
  const destination = withDatabase(server, copyName);
  const logDir = testInfo.outputPath("physical-dispatch");
  const timings: Record<string, number> = {};
  const started = performance.now();
  try {
    await mkdir(logDir, { recursive: true });
    await createServerDatabase(server, sourceName);
    timings.sourceCreateMs = performance.now() - started;
    const fixtureIssue = await withFixtureDispatch(
      browser,
      testInfo,
      source,
      testInfo.outputPath("physical-source"),
      async (_alice, options) => {
        await createProject({ key: "CORE", name: "Core" }, options);
        const pile = await createIssue({ project: "CORE", title: "Mirror retries" }, options);
        return pile.key;
      }
    );
    timings.sourceSetupMs = performance.now() - started - timings.sourceCreateMs;
    let step = performance.now();
    await seedBulkReplyThreads(
      { count: 5_000, issueKey: fixtureIssue, prefix: "Mirror" },
      (...statements) =>
        insertItemsAt(
          source,
          "begin",
          ...statements,
          // The deferred comment-mark triggers plan their descendant queries at commit.
          "set local plan_cache_mode = force_generic_plan",
          "commit"
        )
    );
    timings.triggerBuildMs = performance.now() - step;
    step = performance.now();
    const expected = await test.step("dump the trigger-built fixture", () =>
      dumpFixture(source, logDir));
    timings.sourceDumpMs = performance.now() - step;
    expect(expected.hasMarks).toBe(true);
    expect(expected.hasLastRoot).toBe(true);

    step = performance.now();
    await sqlAt(server, [
      `create database ${copyName} template ${sourceName}`,
      // PostgreSQL keeps database settings outside the copied database.
      `do $$
        declare statement text;
        begin
          for statement in
            select format('alter %sdatabase %I set %s = %L',
              case when owner.rolname is null then '' else format('role %I in ', owner.rolname) end,
              '${copyName}', split_part(setting, '=', 1), substr(setting, strpos(setting, '=') + 1))
            from pg_db_role_setting
            join pg_database on pg_database.oid = setdatabase
            left join pg_roles owner on owner.oid = setrole,
            unnest(setconfig) setting
            where datname = '${sourceName}'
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
    const actual = await test.step("dump the copied fixture", () =>
      dumpFixture(destination, logDir));
    timings.destinationDumpMs = performance.now() - step;
    expect(actual.digest, "the physical Dismissed copy matches the full trigger-built dump").toBe(
      expected.digest
    );
    timings.fullFixtureMs = performance.now() - started;
    console.log(
      `Dismissed physical phases ${JSON.stringify({ ...timings, dumpBytes: actual.bytes })}`
    );

    step = performance.now();
    await withFixtureDispatch(browser, testInfo, destination, logDir, async (alice, options) => {
      console.log(`Dismissed copy Dispatch startup ${(performance.now() - step).toFixed(0)} ms`);
      await run(alice, options, fixtureIssue, destination);
    });
  } finally {
    try {
      await dropDatabase(server, copyName);
    } finally {
      await dropDatabase(server, sourceName);
    }
  }
}

async function expectDismissedFixture(options: InboxOptions): Promise<void> {
  expect
    .soft(await countDismissedThreads("alice", options), "alice's dismissed threads")
    .toBe(5_000);
  const [{ total }, asks] = await Promise.all([
    listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }, options),
    getInbox(options),
  ]);
  expect(total, "alice's Inbox thread total").toBe(0);
  expect(asks, "alice's Inbox asks").toHaveLength(0);
}

async function checkDismissedWindow(alice: BrowserContext): Promise<void> {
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
}

// SLOW(>=2s): 5,000 threads seeded and dismissed, three more pages and 30 selection steps.
test("the Dismissed view draws a window of its rows over thousands dismissed", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await setLiveSessions([THREAD_SESSION]);
  const server = await fixtureServer();
  if (server === undefined) {
    await createProject({ key: "CORE", name: "Core" });
    const pile = await createIssue({ project: "CORE", title: "Mirror retries" });
    await seedDismissedThreads({ count: 5_000, issueKey: pile.key, prefix: "Mirror" });
    await expectDismissedFixture({ login: "alice" });
    const alice = await asUser(browser, "alice");
    try {
      await checkDismissedWindow(alice);
    } finally {
      await alice.close();
    }
    return;
  }

  await withPhysicalFixture(browser, server, testInfo, async (alice, options, issue, database) => {
    const { dismissed } = await dismissInbox(
      { dismiss_through: new Date().toISOString(), issue },
      options
    );
    expect(dismissed, "the bulk route dismisses all fixture replies").toBe(5_000);
    await sqlAt(database, [
      "vacuum (analyze) public.comments, public.comment_list_marks, public.user_threads",
    ]);
    await expectDismissedFixture(options);
    await keepTodaysConversation(alice, "alice");
    await checkDismissedWindow(alice);
  });
});
