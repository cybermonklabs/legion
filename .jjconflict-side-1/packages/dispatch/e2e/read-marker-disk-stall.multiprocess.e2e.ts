/** @stack real it stalls the disk of the harness's Postgres while a read-mark write commits, and
 *  the next row's reset must empty the table while the disk stays silent */
import { existsSync } from "node:fs";

import { createIssue, createProject } from "./api";
import {
  diskStallDir,
  diskStallVariable,
  endStall,
  stallEnvironment,
  stallServer,
} from "./disk-stall";
import { connectedDot, documentEditor, holdFirstRequest } from "./editor";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { expect, test } from "./test";
import { asUser } from "./users";

const stallDir = diskStallDir();

const readMarkPath = /\/api\/v1\/me\/documents\/[^/]+\/read$/u;

async function statementsInFlight(): Promise<number> {
  return Number(
    await sql(
      `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()
         AND backend_type = 'client backend' AND state <> 'idle' AND pid <> pg_backend_pid()`
    )
  );
}

async function readMarksWaitingOnTheDisk(): Promise<number> {
  return Number(
    await sql(
      `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()
         AND state = 'active'
         AND ((wait_event_type = 'IO' AND wait_event = 'WalSync')
           OR (wait_event_type = 'LWLock' AND wait_event = 'WALWrite'))
         AND position('insert into user_document_reads' in query) > 0`
    )
  );
}

test.afterEach(() => {
  if (stallDir !== undefined) endStall(stallDir);
});

test("a read marker whose page closed while the database's disk did not answer holds nothing the next reset empties", async ({
  browser,
}) => {
  if (stallDir === undefined && process.env.GITHUB_ACTIONS === "true") {
    throw new Error(
      `${diskStallVariable} is unset on GitHub Actions: CI runs this row against a Postgres it ` +
        "can stall (e2e/disk-stall.ts), so a CI run without one fails rather than skips it"
    );
  }
  test.skip(
    stallDir === undefined,
    `${diskStallVariable} is unset, so this run's Postgres cannot be made to stop answering (e2e/disk-stall.ts)`
  );
  if (stallDir === undefined) return;
  test.setTimeout(120_000);

  await createProject({ key: "STALL", name: "Disk stall" });
  const issue = await createIssue({
    project: "STALL",
    spec: "# Disk stall\n\nRead while the disk is silent.\n",
    title: "A document read as the disk stops answering",
  });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const isReadMark = (method: string, url: string): boolean =>
      method === "PUT" && readMarkPath.test(new URL(url).pathname);
    const firstMark = page.waitForResponse((response) =>
      isReadMark(response.request().method(), response.url())
    );
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Read while the disk is silent.");
    expect((await firstMark).status()).toBe(200);

    const mark = await holdFirstRequest(page, readMarkPath, { method: "PUT" });
    let arrived = false;
    void mark.held.then(() => {
      arrived = true;
    });
    let answer: number | undefined;
    void page
      .waitForResponse((response) => isReadMark(response.request().method(), response.url()))
      .then((response) => {
        answer = response.status();
      })
      .catch(() => undefined);
    await page.reload();
    await expect(documentEditor(page)).toContainText("Read while the disk is silent.");
    await expect(connectedDot(page)).toHaveText("connected");
    await expect.poll(() => arrived, { message: "the page sent its second read mark" }).toBe(true);
    const held = await mark.held;
    expect(held.request().method(), "the request held is the read mark").toBe("PUT");
    let quiet = 0;
    await expect
      .poll(
        async () => {
          quiet = (await statementsInFlight()) === 0 ? quiet + 1 : 0;
          return quiet;
        },
        { intervals: [100], message: "the stack's statements in flight all finished" }
      )
      .toBeGreaterThanOrEqual(3);
    expect(
      await stallServer(stallDir),
      `${diskStallVariable}=${stallDir} is set, and the stall it names does not hold this run's Postgres`
    ).toEqual([]);
    await held.continue();

    await expect
      .poll(
        async () => {
          if (answer !== undefined) return `answered ${answer}`;
          return (await readMarksWaitingOnTheDisk()) > 0 ? "committing on the silent disk" : "";
        },
        {
          intervals: [100],
          message:
            "the read mark reached the database: answered 200, or its commit waits on the disk",
        }
      )
      .toMatch(/^(answered 200|committing on the silent disk)$/);
    await context.close();

    await resetDatabase();
    expect(
      existsSync(stallEnvironment(stallDir).PG_STALL_FILE),
      "the disk was still stalled when the reset returned"
    ).toBe(true);
  } finally {
    endStall(stallDir);
    await context.close();
  }
});
