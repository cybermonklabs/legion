/**
 * What the two-process specs of a document's delete share
 * (`e2e/document-delete-outlived-room.multiprocess.e2e.ts` and
 * `e2e/document-delete-stale-readers.multiprocess.e2e.ts`): a person's browser context pinned to
 * one process, the pid of Dispatch A, which they stop while the delete and the restore run on B,
 * and the stored text of a document as one process reads it.
 */
import { readdirSync, readFileSync } from "node:fs";

import { baseUrl } from "./api";
import { harnessVariables, stackValue } from "./harness-ports";
import { type DispatchProcess, pinnedTo, processPinCookie } from "./harness-processes";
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
