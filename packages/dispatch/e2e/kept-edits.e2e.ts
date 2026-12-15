/** @stack real document transport and the browser's saved edits a page keeps rather than sends:
 *  edits made against a history the document was rebuilt from, edits saved before a delete the
 *  document has had since, and edits of a document a database holds marked deleted; each kept
 *  stored, never sent, and listed with its text from the document's page, the Inbox and a fresh
 *  tab */
import { setTimeout as sleep } from "node:timers/promises";

import {
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifactText,
  quiesceDocuments,
} from "./api";
import { connectedDot, documentEditor } from "./editor";
import {
  keptEditEntry,
  keptEditsPanel,
  missingRows,
  openedOffline,
  openKeptEditsFromInbox,
  rowName,
  rowsStay,
  type SavedEditDocument,
  type StoredEditRow,
  storedRows,
  typedOffline,
} from "./kept-edits";
import { sql } from "./psql";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** What each document holds before anything is typed into it. */
const SHOWS = "Written before the edits.";

/** How long the stored text is watched once a page holds kept rows: longer than a settlement's
 *  delay and a room's write, so a row the page sent has landed by its end. */
const WATCH_MS = 3000;

/** An issue's document holding `SHOWS`, made through the API. */
async function savedEditDocument(name: string): Promise<SavedEditDocument> {
  await createProject({ key: "KEPT", name: "Kept edits" });
  const issue = await createIssue({ project: "KEPT", title: "Kept edits" });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: `# ${name}\n\n${SHOWS}\n`,
    name,
  });
  return {
    id: artifact.id,
    path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
    shows: SHOWS,
  };
}

/** Of `rows`, the ones the store no longer holds and the ones it holds not marked parked. */
async function unparked(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<{ missing: string[]; notParked: string[] }> {
  const names = new Set(rows.map(rowName));
  return {
    missing: await missingRows(page, id, rows),
    notParked: (await storedRows(page, id))
      .filter((row) => names.has(rowName(row)) && row.parked !== true)
      .map(rowName),
  };
}

/** Reads the stored text of `id` for WATCH_MS, and fails the moment it is not `text`. */
async function storedTextStays(id: string, text: string, why: string): Promise<void> {
  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
    expect((await getArtifactText(id)).markdown, why).toBe(text);
    // A change of the stored text shows nowhere on the page, so it is read again and again for
    // WATCH_MS; a quarter second between reads keeps the server's load light.
    await sleep(250);
  }
}

// SLOW(>=2s): two tabs type into a document offline, its history is rebuilt, and a third tab's
// restore parks their rows, which the panel then lists from the page, the Inbox and a fresh tab.
test("edits saved against a history the document was rebuilt from are kept unsent and listed, Copy text copies one, and its Discard removes only its own", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rebuilt notes");
  const firstText = "Typed in the first tab.";
  const secondText = "Typed in the second tab.";
  const alice = await asUser(browser, "alice", {
    permissions: ["clipboard-read", "clipboard-write"],
  });
  try {
    // Both tabs open, and go offline, before either types: a tab's writable admission restores
    // and sends the rows of every tab before it, which would store the first tab's typing.
    const firstTab = await openedOffline(alice, document);
    const secondTab = await openedOffline(alice, document);
    const first = { page: firstTab.page, rows: await firstTab.type(firstText) };
    const second = { page: secondTab.page, rows: await secondTab.type(secondText) };
    await first.page.close();
    await second.page.close();

    // The history the rows were typed against is replaced, as the rebuild of a history that cannot
    // load replaces it: the room is closed, its stored updates are made unreadable, and the
    // person's rebuild writes one seed update of the latest version under a new client.
    await quiesceDocuments();
    await sql(
      `delete from doc_settlements_pending where artifact_id = '${document.id}'`,
      `update doc_updates set update = '\\xff'::bytea where artifact_id = '${document.id}'`
    );
    const page = await alice.newPage();
    await page.goto("/favicon.svg");
    const origin = new URL(page.url()).origin;
    const rebuilt = await page.request.post(`${origin}/api/v1/artifacts/${document.id}/rebuild`, {
      data: {},
      headers: { "Content-Type": "application/json", Origin: origin },
    });
    expect(rebuilt.status(), await rebuilt.text()).toBe(200);
    const stored = (await getArtifactText(document.id)).markdown;
    expect(stored).toContain(SHOWS);

    await page.goto(document.path);
    await expect(documentEditor(page)).toContainText(SHOWS);
    await expect(connectedDot(page)).toBeVisible();
    const rows = [...first.rows, ...second.rows];
    await expect
      .poll(() => unparked(page, document.id, rows), {
        message: "every row the two tabs saved is stored and marked parked",
      })
      .toEqual({ missing: [], notParked: [] });
    const line = page.getByRole("link", { name: "Unsent edits that could not be sent" });
    await expect(line).toBeVisible();
    await storedTextStays(document.id, stored, "the stored text, while the page holds parked rows");

    await line.click();
    let panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved edits that no longer fit this document" })
    ).toBeVisible();
    await expect(keptEditEntry(panel, firstText)).toBeVisible();
    await expect(keptEditEntry(panel, secondText)).toBeVisible();

    await keptEditEntry(panel, firstText).getByRole("button", { name: "Copy text" }).click();
    await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(firstText);

    // After a reload, through the Inbox.
    await page.reload();
    panel = await openKeptEditsFromInbox(page, document.id);
    await expect(keptEditEntry(panel, firstText)).toBeVisible();
    await expect(keptEditEntry(panel, secondText)).toBeVisible();

    // In a fresh tab.
    const fresh = await alice.newPage();
    const freshPanel = await openKeptEditsFromInbox(fresh, document.id);
    await expect(keptEditEntry(freshPanel, firstText)).toBeVisible();
    await expect(keptEditEntry(freshPanel, secondText)).toBeVisible();
    await fresh.close();

    await keptEditEntry(panel, firstText).getByRole("button", { name: "Discard" }).click();
    await expect(keptEditEntry(panel, firstText)).toHaveCount(0);
    await expect(keptEditEntry(panel, secondText)).toBeVisible();
    await expect
      .poll(() => missingRows(page, document.id, first.rows), {
        message: "Discard removed the rows of its entry",
      })
      .toHaveLength(first.rows.length);
    expect(
      await missingRows(page, document.id, second.rows),
      "the rows of the entry not discarded"
    ).toEqual([]);
    expect((await getArtifactText(document.id)).markdown).toBe(stored);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types into a document offline, the database records a delete and a restore of
// it since, and a second tab, admitted writable, keeps the rows and lists them.
test("edits saved before a delete the document has had since are kept unsent and listed", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Restored notes");
  const typed = "Typed before the delete.";
  const alice = await asUser(browser, "alice");
  try {
    const before = await typedOffline(alice, document, typed);
    await before.page.close();
    // The document's row of deletes as a delete and a restore leave it, which no route of a
    // Dispatch that removes documents whole writes, and a database a build that marked deletes
    // served can hold.
    await sql(
      `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
       values ('${document.id}', null, null, 1)`
    );
    // Every room closes, so the next socket of the document loads it afresh, at the count above.
    await quiesceDocuments();
    const stored = (await getArtifactText(document.id)).markdown;

    const page = await alice.newPage();
    await page.goto(document.path);
    await expect(documentEditor(page)).toContainText(SHOWS);
    await expect(connectedDot(page)).toBeVisible();
    await rowsStay(page, document.id, before.rows, "the rows saved before the delete");
    await storedTextStays(document.id, stored, "the stored text, while the page holds the rows");
    const line = page.getByRole("link", { name: "Unsent edits that could not be sent" });
    await expect(line).toBeVisible();

    await line.click();
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved before this document's last delete" })
    ).toBeVisible();
    await expect(keptEditEntry(panel, typed)).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types into a document offline, the database marks it deleted, and the
// document's address shows the deleted page with the rows.
test("a document a database holds marked deleted shows no Restore, says this Dispatch does not restore documents, and lists the edits saved for it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Marked notes");
  const typed = "Typed before the mark.";
  const alice = await asUser(browser, "alice");
  try {
    const before = await typedOffline(alice, document, typed);
    await before.page.close();
    // The mark a build that marked deletes wrote, which no route of this Dispatch writes.
    await sql(
      `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
       values ('${document.id}', now(), '{"kind": "user", "id": "bob"}'::jsonb, 1)`
    );
    // Every room closes, so the next read of the document meets the mark above.
    await quiesceDocuments();

    const page = await alice.newPage();
    await page.goto(document.path);
    await rowsStay(page, document.id, before.rows, "the rows saved before the mark");
    await expect(page.getByText("This Dispatch does not restore documents yet.")).toBeVisible();
    await expect(page.getByRole("button", { name: "Restore" })).toHaveCount(0);
    await expect(documentEditor(page)).toHaveCount(0);
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", {
        name: "This document was deleted, and this Dispatch does not restore documents yet",
      })
    ).toBeVisible();
    await expect(keptEditEntry(panel, typed)).toBeVisible();
    expect(await missingRows(page, document.id, before.rows), "the rows saved before").toEqual([]);
  } finally {
    await alice.close();
  }
});
