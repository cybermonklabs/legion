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
 *
 * @stack real two Dispatch processes, one stopped with SIGSTOP while the other deletes and
 * restores the document, and the append gate that refuses what the stopped one's room was sent
 */
import { setTimeout as sleep } from "node:timers/promises";

import { createIssue, createIssueArtifact, createProject, getArtifactText } from "./api";
import {
  awaitOpeningWriteSettled,
  pidOfDispatchA,
  pinnedUser,
  storedText,
} from "./document-delete-processes";
import { documentEditor } from "./editor";
import { pinnedTo } from "./harness-processes";
import { expect, test } from "./test";

const TEXT = "The launch goes out on Monday.";
const TYPED = " Typed while A was stopped.";

/** How long the stored text is watched once A runs again: longer than a room's close, the
 *  browser's reconnect and a room's write, so a keystroke that reaches the store has landed by
 *  its end. */
const WATCH_MS = 4000;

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
  const created = (await getArtifactText(notes.artifact.id, { process: "b" })).token;
  const alice = await pinnedUser(browser, "alice", "a");
  const page = await alice.newPage();
  await page.goto(`/issues/${issue.key}/artifacts/${notes.artifact.slug}`);
  const editor = documentEditor(page);
  await expect(editor).toContainText(TEXT);
  const origin = new URL(page.url()).origin;
  const artifactUrl = `${origin}/api/v1/artifacts/${notes.artifact.id}`;
  const textUrl = `${artifactUrl}/text`;
  await editor.getByText(TEXT).click();
  await page.keyboard.press("End");
  // A stopped inside its settlement of the editor's own opening write would hold the document's
  // lock, and the delete on B below would wait on it until A runs again.
  await awaitOpeningWriteSettled(page, notes.artifact.id, textUrl, created);
  const atDelete = await storedText(page, textUrl, "b");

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
