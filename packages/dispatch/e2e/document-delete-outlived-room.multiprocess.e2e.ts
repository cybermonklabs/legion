/** @stack real two Dispatch processes, one stopped with SIGSTOP while the other removes the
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

const WATCH_MS = 4000;

// SLOW(>=2s): the live editor mounts, Dispatch A is stopped while a removal and keystrokes run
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
  const artifactUrl = `${origin}/api/v2/artifacts/${id}`;
  await editor.click();
  await awaitQuiet(page, `${artifactUrl}?include=text`);

  const frozen = await freezeDispatchAWithoutOwnerLock(issue.key);
  let removed = 0;
  try {
    const answer = await page.request.delete(artifactUrl, {
      headers: { Origin: origin, ...pinnedTo("b") },
    });
    removed = answer.status();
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
