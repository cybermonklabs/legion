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

async function expectNoRows(id: string): Promise<void> {
  expect(
    await sql(
      `select (select count(*) from artifacts where id = '${id}')
            + (select count(*) from doc_updates where artifact_id = '${id}')`
    ),
    "rows of the removed document the database holds"
  ).toBe("0");
}

// SLOW(>=2s): the live editor mounts, Dispatch A is stopped while a removal and keystrokes run
// If this test fails because it is brittle, delete it.
test("keystrokes typed into a room whose process slept through its document's removal are stored nowhere, and the page keeps them", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare notes" });
  const { id, slug } = spare.artifact;
  const alice = await pinnedUser(browser, "alice", "a");
  const page = await alice.newPage();
  const opened = page.waitForEvent("websocket", (socket) =>
    new URL(socket.url()).pathname.startsWith("/ws/doc/")
  );
  await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "true");
  await expect(connectedDot(page)).toBeVisible();
  const socket = await opened;
  const roomClosed = socket.waitForEvent("close");
  void roomClosed.catch(() => undefined);
  const origin = new URL(page.url()).origin;
  const artifactUrl = `${origin}/api/v1/artifacts/${id}`;
  await editor.click();
  await awaitQuiet(page, `${artifactUrl}/text`);

  const frozen = await freezeDispatchAWithoutOwnerLock(issue.key);
  let removed = 0;
  try {
    const answer = await page.request.delete(artifactUrl, {
      headers: { Origin: origin, ...pinnedTo("b") },
    });
    removed = answer.status();
    await page.keyboard.type(TYPED, { delay: 40 });
    await expect(editor).toContainText(TYPED);
    expect(removed).toBe(204);
    await expectNoRows(id);
  } finally {
    await frozen.release();
  }
  await roomClosed;
  await expectNoRows(id);
  await expect(
    removedDocument(page)
      .or(page.getByText(`No artifact ${slug} on ${issue.key}.`))
      .first()
  ).toBeVisible();
  const panel = await openKeptEditsFromInbox(page, id);
  await expect(keptEditEntry(panel, TYPED)).toBeVisible();
  await expectNoRows(id);
  await alice.close();
});
