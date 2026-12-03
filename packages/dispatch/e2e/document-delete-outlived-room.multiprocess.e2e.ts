/**
 * What a person types after a document's delete is never stored, also when the process that holds
 * the person's room hears of the delete only after the restore has committed on another process.
 *
 * Alice's page is pinned to Dispatch A. A is stopped (SIGSTOP), as a process is that has not
 * heard of the delete yet: the delete's announcement is on its way, its listener redials, or the
 * process does not run for a moment. Meanwhile the delete and the restore run on B, and alice
 * types into her editor, which cannot know of the delete, since its own process does not answer.
 * When A runs again, its room is behind the document's count of deletes, and the append gate
 * refuses what she typed and closes the room. Her browser then reconnects to a room that loads
 * after the restore. Nothing she typed after the delete may reach the store on that way either.
 *
 * It runs in two-process mode alone (`bun run e2e:multiprocess`), as every
 * `*.multiprocess.e2e.ts` does (e2e/playwright.config.ts).
 */
import { readdirSync, readFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import { baseUrl, createIssue, createIssueArtifact, createProject } from "./api";
import { documentEditor } from "./editor";
import { harnessVariables, stackValue } from "./harness-ports";
import { type DispatchProcess, pinnedTo, processPinCookie } from "./harness-processes";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
import { signIn } from "./users";

const TEXT = "The launch goes out on Monday.";
const TYPED = " Typed while A was stopped.";

/** How long the stored text is watched once A runs again: longer than a room's close, the
 *  browser's reconnect and a room's write, so a keystroke that reaches the store has landed by
 *  its end. */
const WATCH_MS = 4000;

async function pinnedUser(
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
function pidOfDispatchA(): number {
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
async function storedText(
  page: Page,
  textUrl: string,
  target: DispatchProcess
): Promise<string | null> {
  const answer = await page.request.get(textUrl, { headers: pinnedTo(target) });
  expect(answer.status(), await answer.text()).toBe(200);
  const body = (await answer.json()) as { markdown: string; unsettled: boolean };
  return body.unsettled ? null : body.markdown;
}

// SLOW(>=2s): the live editor mounts twice, around a stop of Dispatch A that a delete, keystrokes
// and a restore run through, and the stored text is watched for WATCH_MS after A runs again.
test("keystrokes typed into a room whose process slept through its delete and restore are not stored", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const notes = await createIssueArtifact(issue.key, {
    content: `# Launch notes\n\n${TEXT}\n`,
    name: "Launch notes",
  });
  const alice = await pinnedUser(browser, "alice", "a");
  const page = await alice.newPage();
  await page.goto(`/issues/${issue.key}/artifacts/${notes.artifact.slug}`);
  const editor = documentEditor(page);
  await expect(editor).toContainText(TEXT);
  const origin = new URL(page.url()).origin;
  const artifactUrl = `${origin}/api/v1/artifacts/${notes.artifact.id}`;
  const textUrl = `${artifactUrl}/text`;
  await expect.poll(() => storedText(page, textUrl, "b")).not.toBeNull();
  const atDelete = await storedText(page, textUrl, "b");
  await editor.getByText(TEXT).click();
  await page.keyboard.press("End");

  const dispatchA = pidOfDispatchA();
  process.kill(dispatchA, "SIGSTOP");
  let restored = 0;
  try {
    const removed = await page.request.delete(artifactUrl, {
      headers: { Origin: origin, ...pinnedTo("b") },
    });
    expect(removed.status()).toBe(204);
    // A does not run, so the page has not heard of the delete: its editor takes these, and sends
    // them to A's room.
    await page.keyboard.type(TYPED, { delay: 40 });
    await expect(editor).toContainText(TYPED.trim());
    const answer = await page.request.post(`${artifactUrl}/restores`, {
      data: {},
      headers: { "Content-Type": "application/json", Origin: origin, ...pinnedTo("b") },
    });
    restored = answer.status();
  } finally {
    process.kill(dispatchA, "SIGCONT");
  }
  expect(restored).toBe(200);

  // B holds no room of the document, so what it reads is what the store holds.
  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; await sleep(250)) {
    const stored = await storedText(page, textUrl, "b");
    if (stored !== null) {
      expect(stored, "a keystroke typed after the delete reached the store").toBe(atDelete);
    }
  }
  expect(await storedText(page, textUrl, "b")).toBe(atDelete);

  await page.reload();
  await expect(documentEditor(page)).toContainText(TEXT);
  await expect(documentEditor(page)).not.toContainText("Typed");
  await alice.close();
});
