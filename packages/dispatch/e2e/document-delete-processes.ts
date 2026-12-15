/**
 * What the two-process specs of a document's removal share
 * (`e2e/document-delete-outlived-room.multiprocess.e2e.ts` and
 * `e2e/document-delete-stale-readers.multiprocess.e2e.ts`): a person's browser context pinned to
 * one process, the pid of Dispatch A, which they stop while the removal runs on B, and the wait
 * that each spec takes before it stops A, until A is quiet.
 */
import { readdirSync, readFileSync } from "node:fs";

import { baseUrl, getArtifactText } from "./api";
import { harnessVariables, stackValue } from "./harness-ports";
import { type DispatchProcess, pinnedTo, processPinCookie } from "./harness-processes";
import { sql } from "./psql";
import { type Browser, type BrowserContext, expect, type Page } from "./test";
import { signIn } from "./users";

/** A browser context of `login`, every request of which - websocket upgrades included - reaches
 *  `target`. */
export async function pinnedUser(
  browser: Browser,
  login: string,
  target: DispatchProcess
): Promise<BrowserContext> {
  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: target }]);
  await signIn(context, login);
  return context;
}

/** The pid of Dispatch A of this worker's stack: the one server process whose own port
 *  (`DISPATCH_PORT`, which run-server.sh hands it) is the stack's `DISPATCH_E2E_PORT_A`. */
export function pidOfDispatchA(): number {
  const port = stackValue(process.env, harnessVariables.dispatchA);
  expect(port, "this stack's DISPATCH_E2E_PORT_A").toMatch(/^[0-9]+$/);
  const found: number[] = [];
  for (const entry of readdirSync("/proc")) {
    if (!/^[0-9]+$/.test(entry)) continue;
    let environ: string[];
    try {
      environ = readFileSync(`/proc/${entry}/environ`, "utf8").split("\0");
    } catch {
      continue;
    }
    if (
      environ.includes(`DISPATCH_PORT=${port}`) &&
      environ.some((v) => v.startsWith("DISPATCH_WEB_DIST="))
    ) {
      found.push(Number(entry));
    }
  }
  expect(found, `the one Dispatch server process on port ${port}`).toHaveLength(1);
  return found[0] as number;
}

/** The stored markdown of the document at `textUrl`, read on `target`, once it owes no
 *  settlement, or null while it does. */
export async function storedText(
  page: Page,
  textUrl: string,
  target: DispatchProcess
): Promise<string | null> {
  const answer = await page.request.get(textUrl, { headers: pinnedTo(target) });
  expect(answer.status(), await answer.text()).toBe(200);
  const body = (await answer.json()) as { markdown: string; unsettled: boolean };
  return body.unsettled ? null : body.markdown;
}

/** The application_name a settlement's transaction shows in pg_stat_activity while it runs, on a
 *  server with the test hooks on, as every harness process is (`docs.SettlementApplicationName`). */
const SETTLEMENT_APPLICATION_NAME = "dispatch-settlement";

/** How long the database must show no settlement in flight, with the stored text settled, before A
 *  counts as quiet: longer than the harness's settle delay (250 ms, `e2e/run-server.sh`), so a
 *  change made before the window began has started its settlement inside it. */
const QUIET_MS = 750;

/** How many settlements run on this run's database now, on any process and of any document.
 *
 *  The quiet wait reads this, and not only the document's text, because the text read settled
 *  does not show that A is quiet. A settlement of any document of the issue holds the issue's
 *  owner lock (`lockArtifactOwner`), the lock the removal on B waits on, while this document's
 *  text can read settled. A wait on the settled text alone let the outlived-room row time out at
 *  its delete in 2 of 28 runs and 1 of 9 runs; with this read, none of 20 runs of that row and
 *  none of 40 of the stale-readers file did. */
async function settlementsInFlight(): Promise<number> {
  return Number(
    await sql(
      `select count(*) from pg_stat_activity
       where datname = current_database() and application_name = '${SETTLEMENT_APPLICATION_NAME}'`
    )
  );
}

/** Waits until A is quiet on the document `id`: the update an editor makes on its own as it first
 *  opens the document - an id for each heading, which changes the document's token and none of its
 *  text - is stored, and then, for QUIET_MS in a row, the stored text at `textUrl` owes no
 *  settlement as B reads it and no settlement runs on the database. `created` is the token B
 *  answered before the editor opened the document. A spec takes this wait right before each stop
 *  of A: a settlement holds its issue's owner lock in its transaction, whichever of the issue's
 *  documents it settles (`lockArtifactOwner`, internal/dispatch/docs/service.go), and a stop inside
 *  that transaction makes each write of the issue on B, the removal among them, wait on the lock
 *  until A runs again. */
export async function awaitOpeningWriteSettled(
  page: Page,
  id: string,
  textUrl: string,
  created: string | undefined
): Promise<void> {
  await expect
    .poll(
      async () => (await getArtifactText(id, { process: "b" })).token,
      "the heading ids the editor gave"
    )
    .not.toBe(created);
  await awaitQuiet(page, textUrl);
}

/** Waits until, for QUIET_MS in a row, the stored text at `textUrl` owes no settlement as B reads
 *  it and no settlement runs on the database: the wait `awaitOpeningWriteSettled` takes after the
 *  editor's opening write, and the whole wait for a document whose editor writes nothing as it
 *  opens, such as one that holds no heading. */
export async function awaitQuiet(page: Page, textUrl: string): Promise<void> {
  let quietSince: number | undefined;
  await expect
    .poll(
      async () => {
        const quiet =
          (await storedText(page, textUrl, "b")) !== null && (await settlementsInFlight()) === 0;
        if (!quiet) {
          quietSince = undefined;
          return false;
        }
        quietSince ??= Date.now();
        return Date.now() - quietSince >= QUIET_MS;
      },
      { intervals: [100], message: "no settlement in flight and the stored text settled" }
    )
    .toBe(true);
}
