import { readdirSync, readFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import { baseUrl, getArtifactText } from "./api";
import { harnessVariables, stackValue } from "./harness-ports";
import { type DispatchProcess, pinnedTo, processPinCookie } from "./harness-processes";
import { sql } from "./psql";
import { type Browser, type BrowserContext, expect, type Page } from "./test";
import { signIn } from "./users";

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

export function pidOfDispatchA(): number {
  const port = stackValue(process.env, harnessVariables.dispatchA);
  expect(port, "this stack's DISPATCH_E2E_PORT_A").toMatch(/^[0-9]+$/);
  const found: number[] = [];
  for (const entry of new Set(readdirSync("/proc"))) {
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

const SETTLEMENT_APPLICATION_NAME = "dispatch-settlement";

const QUIET_MS = 750;

async function settlementsInFlight(): Promise<number> {
  return Number(
    await sql(
      `select count(*) from pg_stat_activity
       where datname = current_database()
         and split_part(application_name, ' ', 1) = '${SETTLEMENT_APPLICATION_NAME}'`
    )
  );
}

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

const OWNER_LOCK_NAMESPACE = 0x4f574e52;

const DUTY_LEASE_NAMESPACE = 0x4c4f4f50;

const OWNER_LOCK_DUTY_LEASES = [
  "block-index",
  "object-nodes",
  "refs-forms-one-source",
  "reference-excerpts",
  "edit-notices",
  "issue-ask-repair",
] as const;

async function issueOwnerLocksHeld(issue: string): Promise<number> {
  return Number(
    await sql(
      `select count(*) from pg_locks
       where locktype = 'advisory' and objsubid = 2 and granted
         and database = (select oid from pg_database where datname = current_database())
         and classid = (${OWNER_LOCK_NAMESPACE}::bigint & 4294967295)::oid
         and objid = (hashtext('issue:${issue}')::bigint & 4294967295)::oid`
    )
  );
}

const OWNER_LOCK_FREE_MS = 5_000;

async function stopWithoutOwnerLock(pid: number, issue: string): Promise<void> {
  const deadline = Date.now() + OWNER_LOCK_FREE_MS;
  while (Date.now() < deadline) {
    if ((await issueOwnerLocksHeld(issue)) === 0) {
      process.kill(pid, "SIGSTOP");
      let held: number;
      try {
        held = await issueOwnerLocksHeld(issue);
      } catch (error) {
        process.kill(pid, "SIGCONT");
        throw error;
      }
      if (held === 0) return;
      process.kill(pid, "SIGCONT");
    }
    await sleep(20);
  }
  throw new Error(
    `the owner lock of ${issue} was not free at a stop of A within ${OWNER_LOCK_FREE_MS} ms, with the owner-lock duty leases held, so a delete on B would wait on it until A runs again`
  );
}

export async function freezeDispatchAWithoutOwnerLock(
  issue: string
): Promise<{ release: () => Promise<void> }> {
  for (const lease of OWNER_LOCK_DUTY_LEASES) {
    await sql(`select pg_advisory_lock(${DUTY_LEASE_NAMESPACE}, hashtext('${lease}'))`);
  }
  const freeLeases = async (): Promise<void> => {
    for (const lease of OWNER_LOCK_DUTY_LEASES) {
      await sql(`select pg_advisory_unlock(${DUTY_LEASE_NAMESPACE}, hashtext('${lease}'))`);
    }
  };
  try {
    expect(await settlementsInFlight(), "a settlement in flight before A is stopped").toBe(0);
    const pid = pidOfDispatchA();
    await stopWithoutOwnerLock(pid, issue);
    return {
      release: async (): Promise<void> => {
        process.kill(pid, "SIGCONT");
        await freeLeases();
      },
    };
  } catch (error) {
    await freeLeases();
    throw error;
  }
}
