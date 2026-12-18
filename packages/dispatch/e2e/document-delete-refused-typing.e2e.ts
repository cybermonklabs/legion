/** @stack real the server removes an untouched document while an editor holds it open, and stores
 *  nowhere what that editor sends after the removal: the page keeps it in the browser and lists it
 *  for the person to copy or discard */
import { setTimeout as sleep } from "node:timers/promises";

import { expect, test } from "@playwright/test";

import { createIssue, createIssueArtifact, createProject } from "./api";
import { documentTransport } from "./document-transport";
import { connectedDot, documentEditor } from "./editor";
import {
  keptEditEntry,
  missingRows,
  openKeptEditsFromInbox,
  removedDocument,
  storedRows,
} from "./kept-edits";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

const TYPED = "Typed after the removal.";

/** How long the store is watched once the page has sent what it holds: longer than a reconnect's
 *  first draw, a room's write and a settlement's delay, so a keystroke that reached the store has
 *  landed by its end. */
const WATCH_MS = 3000;

/** How many rows of the document `id` the database holds: its own, its versions and its stored
 *  updates. */
function storedOf(id: string): Promise<string> {
  return sql(
    `select (select count(*) from artifacts where id = '${id}')
          + (select count(*) from artifact_versions where artifact_id = '${id}')
          + (select count(*) from doc_updates where artifact_id = '${id}')`
  );
}

// SLOW(>=2s): the live editor mounts, its socket is cut while keystrokes are typed, the document is
// removed, and the reconnect that sends the keystrokes is watched for WATCH_MS.
test("keystrokes an open editor sends after its document's removal are stored nowhere, and the page keeps and lists them", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare notes" });
  const { id, slug } = spare.artifact;
  const transport = await documentTransport(page);
  await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "true");
  await expect(connectedDot(page)).toBeVisible();

  // The keystrokes wait in the browser while the socket is cut, so the document is untouched when
  // it is removed, and the page sends them only after the removal.
  transport.hold();
  await transport.sever();
  await editor.click();
  await page.keyboard.type(TYPED);
  await expect
    .poll(async () => (await storedRows(page, id)).length, {
      message: "the browser holds a row for each keystroke",
    })
    .toBeGreaterThanOrEqual(TYPED.length);
  const rows = await storedRows(page, id);

  const origin = new URL(page.url()).origin;
  const removed = await page.request.delete(`${origin}/api/v1/artifacts/${id}`, {
    headers: { Origin: origin },
  });
  expect(removed.status(), await removed.text()).toBe(204);
  await transport.release();

  // The page meets the removal, through its own read of the text or through its list's.
  await expect(
    removedDocument(page)
      .or(page.getByText(`No artifact ${slug} on ${issue.key}.`))
      .first()
  ).toBeVisible();
  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
    expect(await storedOf(id), "rows of the removed document the database holds").toBe("0");
    // Nothing on the page says a refused keystroke was stored after all, so the store is read
    // again and again for WATCH_MS; a quarter second between reads keeps the load light.
    await sleep(250);
  }
  expect(await missingRows(page, id, rows), "the keystrokes the page saved").toEqual([]);

  const panel = await openKeptEditsFromInbox(page, id);
  await expect(keptEditEntry(panel, TYPED)).toBeVisible();
});
