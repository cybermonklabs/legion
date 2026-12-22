/**
 * What a person types after a document's removal is never stored, also when the process that holds
 * the person's room hears of the removal only after it has committed on another process, and the
 * person's page keeps what they typed for them to copy or discard.
 *
 * Alice's page is pinned to Dispatch A. A is stopped (SIGSTOP), as a process is that has not
 * heard of the removal yet: the removal's announcement is on its way, its listener redials, or the
 * process does not run for a moment. Meanwhile the removal runs on B, and alice types into her
 * editor, which cannot know of the removal, since its own process does not answer. When A runs
 * again, its room holds a document whose row has gone: what she typed has no row to be stored
 * under, and A closes the room. Her browser then meets the removal and keeps what she typed.
 *
 * It runs in two-process mode alone (`bun run e2e:multiprocess`), as every
 * `*.multiprocess.e2e.ts` does (e2e/playwright.config.ts).
 *
 * @stack real two Dispatch processes, one stopped with SIGSTOP while the other removes the
 * document, and the browser's saved edits the page keeps
 */
import { setTimeout as sleep } from "node:timers/promises";

import { createIssue, createIssueArtifact, createProject } from "./api";
import {
  awaitQuiet,
  freezeDispatchAWithoutOwnerLock,
  pinnedUser,
} from "./document-delete-processes";
import { connectedDot, documentEditor } from "./editor";
import { pinnedTo } from "./harness-processes";
import { keptEditEntry, openKeptEditsFromInbox, removedDocument } from "./kept-edits";
import { sql } from "./psql";
import { expect, test } from "./test";

const TYPED = "Typed while A was stopped.";

/** How long the store is watched once A runs again: longer than a room's close, the browser's
 *  reconnect and a room's write, so a keystroke that reaches the store has landed by its end. */
const WATCH_MS = 4000;

// SLOW(>=2s): the live editor mounts, Dispatch A is stopped while a removal and keystrokes run
// through it, and the store is watched for WATCH_MS after A runs again.
test("keystrokes typed into a room whose process slept through its document's removal are stored nowhere, and the page keeps them", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare notes" });
  const { id, slug } = spare.artifact;
  const alice = await pinnedUser(browser, "alice", "a");
  const page = await alice.newPage();
  await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "true");
  await expect(connectedDot(page)).toBeVisible();
  const origin = new URL(page.url()).origin;
  const artifactUrl = `${origin}/api/v1/artifacts/${id}`;
  await editor.click();
  // A stopped inside a settlement holds its issue's owner lock, and the removal on B below would
  // wait on it until A runs again.
  await awaitQuiet(page, `${artifactUrl}/text`);

  const frozen = await freezeDispatchAWithoutOwnerLock(issue.key);
  let removed = 0;
  try {
    const answer = await page.request.delete(artifactUrl, {
      headers: { Origin: origin, ...pinnedTo("b") },
    });
    removed = answer.status();
    // A does not run, so the page has not heard of the removal: its editor takes these, and
    // sends them to A's room.
    await page.keyboard.type(TYPED, { delay: 40 });
    await expect(editor).toContainText(TYPED);
  } finally {
    await frozen.release();
  }
  expect(removed).toBe(204);

  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
    expect(
      await sql(
        `select (select count(*) from artifacts where id = '${id}')
              + (select count(*) from doc_updates where artifact_id = '${id}')`
      ),
      "rows of the removed document the database holds"
    ).toBe("0");
    // Nothing on the page says a held append landed, so the store is read again and again for
    // WATCH_MS; a quarter second between reads keeps the read from flooding the database.
    await sleep(250);
  }
  await expect(
    removedDocument(page)
      .or(page.getByText(`No artifact ${slug} on ${issue.key}.`))
      .first()
  ).toBeVisible();
  const panel = await openKeptEditsFromInbox(page, id);
  await expect(keptEditEntry(panel, TYPED)).toBeVisible();
  await alice.close();
});
