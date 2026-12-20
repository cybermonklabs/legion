/** @stack real document transport and the browser's saved edits a page keeps rather than sends:
 *  edits made against a history the document was rebuilt from, edits saved before a delete the
 *  document has had since, and edits of a document a database holds marked deleted; each kept
 *  stored, never sent, and listed with its text from the document's page, the Inbox and a fresh
 *  tab; a row shown to the login that typed it whatever the read of its document answers; the
 *  safe delete's rows ("safe delete: rows: ..."), each a saved row Postgres does not hold that
 *  the page keeps until Discard, a receipt for a frame that carried it or a new saved row of the
 *  same edits, with this build's delete as its test hook's mark; and the fresh copy a page opens
 *  after 4410 ("safe delete: fresh copy after 4410") */
import { setTimeout as sleep } from "node:timers/promises";

import { DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import {
  DOCUMENT_DELETED_CLOSE_CODE,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
} from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";

import {
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifactText,
  patchIssue,
  quiesceDocuments,
} from "./api";
import { connectedDot, documentEditor, documentTransport } from "./editor";
import {
  admissionMeets,
  admissionMeetsRemoval,
  answerOf,
  clocksNotKept,
  clocksNotStored,
  type DocumentSocketReader,
  deleteRows,
  holdPersistence,
  holdTextReads,
  insertedText,
  keptEditEntry,
  keptEditsPanel,
  keptKey,
  missingCount,
  missingRows,
  olderBuildCopies,
  openedOffline,
  openKeptEditsFromInbox,
  openWritable,
  recordDocumentSockets,
  removeDocumentRow,
  rowName,
  rowsNotStored,
  rowsStay,
  type SavedEditDocument,
  type StoredEditRow,
  seedRows,
  storedDocument,
  storedRows,
  storedTree,
  typedOffline,
  typeRows,
} from "./kept-edits";
import { sql } from "./psql";
import {
  type DocumentApi,
  deleteDocument,
  type IssueDocument,
  newestVersionMarkdown,
  restoreAnnounced,
  restoreDocument,
  setSafeDeleteSwitches,
} from "./safe-delete";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";
import { holdDocumentLock, type StoreGate } from "./witness/store-gate";

/** What each document holds before anything is typed into it. */
const SHOWS = "Written before the edits.";

/** The one Dispatch process of this one-stack run, which every safe-delete hook goes to. */
const stack: DocumentApi = { process: "a" };

/** How long the stored text is watched once a page holds kept rows: longer than a settlement's
 *  delay and a room's write, so a row the page sent has landed by its end. */
const WATCH_MS = 3000;

/** An issue's document holding `SHOWS`, made through the API, with its issue's key and the
 *  document as its upload answered it: what a restore's event carries (`restoreAnnounced`). */
async function savedEditDocument(name: string): Promise<SavedEditDocument & IssueDocument> {
  await createProject({ key: "KEPT", name: "Kept edits" });
  const issue = await createIssue({ project: "KEPT", title: "Kept edits" });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: `# ${name}\n\n${SHOWS}\n`,
    name,
  });
  return {
    artifact,
    id: artifact.id,
    key: issue.key,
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
test("safe delete: rows: edits saved against a history the document was rebuilt from are kept unsent and listed, Copy text copies one, and its Discard removes only its own", async ({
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
test("safe delete: rows: edits saved before a delete the document has had since are kept unsent and listed", async ({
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

// SLOW(>=2s): two tabs type into a document offline, one tab's rows are written again as an older
// build writes them, and the document's panel is read with its read refused, failed and removed.
test("a row that names the signed-in login shows to that login when the read of its document is refused, fails or answers 404, where a row that names no login waits for a read that succeeds", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Login notes");
  const own = "Typed by alice.";
  const older = "Typed in an older tab.";
  const alice = await asUser(browser, "alice");
  try {
    const ownTab = await openedOffline(alice, document);
    const olderTab = await openedOffline(alice, document);
    const ownRows = await ownTab.type(own);
    const olderRows = await olderTab.type(older);
    await ownTab.page.close();
    // The older tab's rows as a build before the kept rows writes them: under the document's id,
    // with no login.
    const noLogin = olderBuildCopies(document.id, olderRows, 4_000_000_003);
    await seedRows(olderTab.page, noLogin);
    await deleteRows(olderTab.page, olderRows);
    await olderTab.page.close();

    const page = await alice.newPage();
    const textRead = new RegExp(`/api/v1/artifacts/${document.id}/text(\\?|$)`, "u");
    const panel = keptEditsPanel(page);
    const unread = panel.getByRole("heading", {
      name: "Saved edits of a document this page could not read",
    });

    // The read refused: Dispatch scopes no person's read today, so the refusal is answered here.
    await page.route(textRead, (route) =>
      route.fulfill({
        body: JSON.stringify({
          code: "PROJECT_SCOPE",
          error: "this token does not cover project KEPT",
        }),
        contentType: "application/json",
        status: 403,
      })
    );
    await page.goto(`/unsent-edits/${document.id}`);
    await expect(unread).toBeVisible();
    await expect(keptEditEntry(panel, own)).toBeVisible();
    await expect(keptEditEntry(panel, older)).toHaveCount(0);
    await page.unroute(textRead);

    // The read failed: it never answers.
    await page.route(textRead, (route) => route.abort("failed"));
    await page.reload();
    await expect(unread).toBeVisible();
    await expect(keptEditEntry(panel, own)).toBeVisible();
    await expect(keptEditEntry(panel, older)).toHaveCount(0);
    await page.unroute(textRead);

    // The read answers 404: the document is gone, and its rows show as they are, the one that
    // names no login among them, since no access can be checked for a document that is gone.
    await removeDocumentRow(document.id);
    await page.reload();
    await expect(panel.getByRole("heading", { name: "This document was removed" })).toBeVisible();
    await expect(keptEditEntry(panel, own)).toBeVisible();
    await expect(keptEditEntry(panel, older)).toBeVisible();
    expect(
      await missingRows(page, document.id, [...ownRows, ...noLogin]),
      "the rows of both tabs, after the three reads"
    ).toEqual([]);
    // The page recorded the signed-in login on each row it saved: what the first two reads
    // showed the row by.
    expect(
      ownRows.map((row) => row.login),
      "the login each row the page saved names"
    ).toEqual(ownRows.map(() => "alice"));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two tabs type into a document offline, one tab's rows are written again as a row
// that parked and names no login, and the document's panel is read with its read answered,
// refused, failed and marked deleted.
test("a row that names no login shows on a live document only once the reader's read of it succeeds or answers 410, and stays hidden and stored while that read is refused or fails", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("No-login notes");
  const older = "Typed in an older tab.";
  const own = "Typed by bob.";
  const bob = await asUser(browser, "bob");
  try {
    // Both tabs open before either types, so neither restores the other's rows.
    const olderTab = await openedOffline(bob, document);
    const ownTab = await openedOffline(bob, document);
    const olderRows = await olderTab.type(older);
    const ownRows = await ownTab.type(own);
    await ownTab.page.close();
    // The older tab's rows as a row of a build before the kept rows becomes once a page of this
    // tree parks it: moved to this tree's key, marked parked, and naming no login.
    const noLogin = olderRows.map(({ at, seq, update }) => ({
      artifactId: keptKey(document.id),
      at,
      clientId: 4_000_000_005,
      parked: true,
      seq,
      update,
    }));
    await seedRows(olderTab.page, noLogin);
    await deleteRows(olderTab.page, olderRows);
    await olderTab.page.close();

    const page = await bob.newPage();
    const textRead = new RegExp(`/api/v1/artifacts/${document.id}/text(\\?|$)`, "u");
    const panel = keptEditsPanel(page);
    const noLonger = panel.getByRole("heading", {
      name: "Saved edits that no longer fit this document",
    });
    const unread = panel.getByRole("heading", {
      name: "Saved edits of a document this page could not read",
    });

    // The read succeeds and the parked row applies to the live document, so the panel opens that
    // document to apply it (`KeptEdits.tsx`'s `useCurrentDocument`). Its admission restores and
    // sends bob's own rows, as every page of the document does, and once Dispatch stores them they
    // are saved and the panel rightly shows them no more. This row reads the same rows across four
    // reads, so its page sends nothing and every row stays stored to be read.
    await page.addInitScript(() => {
      Object.assign(window, { __dispatchHoldSocketSends: true });
    });

    // The read succeeds: the document exists and bob may read it, so the row shows.
    await page.goto(`/unsent-edits/${document.id}`);
    await expect(noLonger).toBeVisible();
    await expect(keptEditEntry(panel, older)).toBeVisible();

    // The read refused: Dispatch scopes no person's read today, so the refusal is answered here.
    // Bob's own row shows, which is how the panel is known to have read the rows; the row that
    // names no login does not.
    await page.route(textRead, (route) =>
      route.fulfill({
        body: JSON.stringify({
          code: "PROJECT_SCOPE",
          error: "this token does not cover project KEPT",
        }),
        contentType: "application/json",
        status: 403,
      })
    );
    await page.reload();
    await expect(unread).toBeVisible();
    await expect(keptEditEntry(panel, own)).toBeVisible();
    await expect(keptEditEntry(panel, older)).toHaveCount(0);
    await page.unroute(textRead);

    // The read failed: it never answers.
    await page.route(textRead, (route) => route.abort("failed"));
    await page.reload();
    await expect(unread).toBeVisible();
    await expect(keptEditEntry(panel, own)).toBeVisible();
    await expect(keptEditEntry(panel, older)).toHaveCount(0);
    await page.unroute(textRead);

    // The read answers 410: a mark a build that marked deletes wrote, which no route of this
    // Dispatch writes. Every room closes, so the next read meets it.
    await sql(
      `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
       values ('${document.id}', now(), '{"kind": "user", "id": "alice"}'::jsonb, 1)`
    );
    await quiesceDocuments();
    await page.reload();
    await expect(
      panel.getByRole("heading", {
        name: "This document was deleted, and this Dispatch does not restore documents yet",
      })
    ).toBeVisible();
    await expect(keptEditEntry(panel, older)).toBeVisible();
    expect(
      await missingRows(page, document.id, [...ownRows, ...noLogin]),
      "the rows of both tabs, after the four reads"
    ).toEqual([]);
  } finally {
    await bob.close();
  }
});

// A removal frees the document's name, and a new document of that name is a document of its own:
// the rows the browser kept of the one that is gone belong to it, by its artifact id, and the new
// document shows none of them. The new document's page types nothing: it keeps no row of its own,
// offers no line to kept edits, and leaves the removed document's rows stored and in its panel.
// SLOW(>=2s): a tab typing offline, a document made at the freed name, its page admitted and
// watched for the store's window, and the Inbox's list read.
test("the edits kept of a removed document show on it alone, and not on a new document of the same name", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Same name notes");
  const kept = "Typed before the removal.";
  const alice = await asUser(browser, "alice");
  try {
    const { page, rows } = await typedOffline(alice, document, kept);
    await page.close();
    await removeDocumentRow(document.id);

    // A document of the freed name, made as the first was: its own id, at the same address, and
    // no row of its own.
    const issue = document.path.split("/")[2] ?? "";
    const { artifact } = await createIssueArtifact(issue, {
      content: `# Same name notes\n\n${SHOWS}\n`,
      name: "Same name notes",
    });
    expect(artifact.id).not.toBe(document.id);
    expect(artifact.slug, "the new document's slug, the removed one's").toBe(
      document.path.split("/").at(-1)
    );

    // The new document's page is admitted and restores what it holds for that document, and the
    // store is watched through it: the removed document's rows stay, and none of them reaches this
    // page. The line to kept edits shows only where the page keeps rows of its own document.
    const fresh = await alice.newPage();
    await fresh.goto(`/issues/${issue}/artifacts/${artifact.slug}`);
    await expect(documentEditor(fresh)).toContainText(SHOWS);
    await expect(connectedDot(fresh)).toHaveText("connected");
    await rowsStay(
      fresh,
      document.id,
      rows,
      "the removed document's rows, while a page of the new document of its name was admitted"
    );
    await expect(documentEditor(fresh)).not.toContainText(kept);
    await expect(fresh.getByTestId("kept-edits-link")).toHaveCount(0);
    expect(await storedRows(fresh, artifact.id), "the new document's own rows").toEqual([]);

    // The removed document's own panel shows them.
    const panel = await openKeptEditsFromInbox(fresh, document.id);
    await expect(keptEditEntry(panel, kept)).toBeVisible();
  } finally {
    await alice.close();
  }
});

// R-2 of the spec's residuals, counted rather than asserted: a writable restore drops a saved row
// whose text the document already holds, as every build has since the saved edits were added. The
// pass reports how many such rows this tree's page dropped and fails on none of it; a count of 0
// is no reading at all, and the pass says so rather than passing.
// SLOW(>=2s): a tab typing offline, a page restoring and sending its rows, and a page restoring
// copies of them under another client, counted once all have gone or the count's wait has run.
test("residual R-2: a writable restore drops a saved row whose text the document already holds", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Residual R-2 notes");
  const typed = "Typed once and stored.";
  const alice = await asUser(browser, "alice");
  let dropped = 0;
  try {
    // The text reaches the document: a tab types it offline, and a page restores and sends it.
    const { page, rows } = await typedOffline(alice, document, typed);
    await page.close();
    const sending = await alice.newPage();
    await sending.goto(document.path);
    await expect(connectedDot(sending)).toHaveText("connected");
    await expect.poll(async () => (await getArtifactText(document.id)).markdown).toContain(typed);

    // Copies of those rows under another client, in this tree's key: the document holds their
    // text already, so a writable restore applies them, they change nothing, and they are
    // dropped (`pending-sync.ts`).
    const copies = rows.map(({ at, seq, update }) => ({
      artifactId: keptKey(document.id),
      at,
      clientId: 4_000_000_009,
      seq,
      update,
    }));
    await seedRows(sending, copies);
    await sending.close();

    const restoring = await alice.newPage();
    await restoring.goto(document.path);
    await expect(connectedDot(restoring)).toHaveText("connected");
    // A dropped row has nothing on the page to say it has gone: the count waits, bounded, for all
    // of them, and reports how many went (`missingCount`).
    dropped = await missingCount(restoring, document.id, copies);
    test.info().annotations.push({
      description: `${dropped} of ${copies.length} rows whose text the document already held were dropped`,
      type: "residual R-2",
    });
    console.log(`residual R-2: ${dropped} of ${copies.length} rows dropped`);
  } finally {
    await alice.close();
  }
  // Counted, never failed on: the pass reports what this build does. A count of 0 means the
  // pass read nothing - the restore never ran - so it is no result rather than a pass.
  test.skip(dropped === 0, "no row was dropped: this pass read nothing of R-2");
});

// The safe delete's rows: a page holds a saved row whose edit Postgres does not hold, and keeps it
// through each case. This build serves no delete of a written document, so each row deletes with
// the test hook (`deleteDocument`, `restoreDocument` of e2e/safe-delete.ts), which writes the mark
// and closes the room as a delete does.

/** A tab of `alice` types `text` into `document` offline and closes: the rows it saved, whose edit
 *  Postgres does not hold. */
async function savedOffline(
  alice: BrowserContext,
  document: SavedEditDocument,
  text: string
): Promise<StoredEditRow[]> {
  const { page, rows } = await typedOffline(alice, document, text);
  expect(await storedTree(document.id), "Postgres holds none of the typing").not.toContain(text);
  await page.close();
  return rows;
}

/** Reads what Postgres holds of document `id` for WATCH_MS - its stored updates and its newest
 *  version - and fails the moment either holds `text`. */
async function neverStored(id: string, text: string, why: string): Promise<void> {
  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
    expect(await storedTree(id), `${why}: doc_updates`).not.toContain(text);
    expect(await newestVersionMarkdown(id), `${why}: the newest version`).not.toContain(text);
    // Nothing on the page says a row reached the store, so it is read again and again for
    // WATCH_MS; a quarter second between reads keeps the server's load light.
    await sleep(250);
  }
}

// SLOW(>=2s): a tab types offline, and a second tab's admission read meets the document's removal.
test("safe delete: rows: a 404 answer keeps the row", async ({ browser }) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows 404 notes");
  const alice = await asUser(browser, "alice");
  try {
    const rows = await savedOffline(alice, document, "Typed before a 404.");
    const page = await alice.newPage();
    const read = await admissionMeetsRemoval(page, document.id, () => page.goto(document.path));
    await rowsStay(page, document.id, rows, "the row stays");
    expect((await answerOf(read)).code, "the page's read of the text").toBe(
      "404 ARTIFACT_TEXT_NOT_FOUND"
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types offline, and a second tab's admission read meets the delete.
test("safe delete: rows: a 410 answer keeps the row", async ({ browser }) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows 410 notes");
  const alice = await asUser(browser, "alice");
  try {
    const rows = await savedOffline(alice, document, "Typed before a 410.");
    const page = await alice.newPage();
    const read = await admissionMeets(
      page,
      document.id,
      () => page.goto(document.path),
      () => deleteDocument(stack, document.id)
    );
    await rowsStay(page, document.id, rows, "the row stays");
    expect((await answerOf(read)).code, "the page's read of the text").toBe("410 ARTIFACT_DELETED");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types offline, the document is deleted, and a second tab opens its address.
test("safe delete: rows: the deleted-document page keeps the row", async ({ browser }) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows deleted page notes");
  const typed = "Typed before the delete.";
  const alice = await asUser(browser, "alice");
  try {
    const rows = await savedOffline(alice, document, typed);
    await deleteDocument(stack, document.id);
    const page = await alice.newPage();
    await page.goto(document.path);
    await rowsStay(page, document.id, rows, "the row stays");
    await expect(page.getByText("This Dispatch does not restore documents yet.")).toBeVisible();
    await expect(documentEditor(page)).toHaveCount(0);
    await expect(keptEditEntry(keptEditsPanel(page), typed)).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types offline, the document is deleted and restored, and a second tab is
// admitted writable at the new count and watched for the store's window.
test("safe delete: rows: a row below the delete count is kept and never sent", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows older count notes");
  const typed = "Typed at the older count.";
  const alice = await asUser(browser, "alice");
  try {
    const rows = await savedOffline(alice, document, typed);
    await deleteDocument(stack, document.id);
    await restoreDocument(stack, document.id);
    const page = await alice.newPage();
    await openWritable(page, document);
    await rowsStay(page, document.id, rows, "the row stays");
    await neverStored(document.id, typed, "a row below the delete count is never sent");
  } finally {
    await alice.close();
  }
});

/** A row another tab saved for alice in this build's form, whose one update types `text` into a
 *  paragraph an earlier update of its own client made, which no store holds: a page that applies
 *  it parks it, as a row typed against a history the document no longer holds parks. */
function rowOnALostHistory(id: string, text: string): StoredEditRow {
  const doc = new Y.Doc();
  doc.clientID = 4_000_000_011;
  const paragraph = new Y.XmlElement("paragraph");
  doc.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const line = new Y.XmlText();
  paragraph.insert(0, [line]);
  line.insert(0, "A history no store holds. ");
  const lost = Y.encodeStateVector(doc);
  line.insert(line.length, text);
  return {
    artifactId: keptKey(id),
    at: Date.now(),
    clientId: doc.clientID,
    login: "alice",
    seq: 1,
    update: [...Y.encodeStateAsUpdate(doc, lost)],
  };
}

// SLOW(>=2s): a tab's writable admission restores a row that parks, and the store is watched.
test("safe delete: rows: a row that parks is kept and never sent", async ({ browser }) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows parked notes");
  const typed = "Typed on a lost history.";
  const row = rowOnALostHistory(document.id, typed);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/favicon.svg");
    await seedRows(page, [row]);
    await openWritable(page, document);
    await expect
      .poll(() => unparked(page, document.id, [row]), {
        message: "the admission parked the row, and it is still stored",
      })
      .toEqual({ missing: [], notParked: [] });
    await rowsStay(page, document.id, [row], "the row stays");
    await neverStored(document.id, typed, "a row that parks is never sent");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types offline, the issue closes, and a second tab's read-only admission is
// watched for the store's window.
test("safe delete: rows: a read-only admission keeps the row and sends none", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows read-only notes");
  const typed = "Typed before the issue closed.";
  const alice = await asUser(browser, "alice");
  try {
    const rows = await savedOffline(alice, document, typed);
    // A closed issue's document admits its socket read-only.
    await patchIssue(document.path.split("/")[2] ?? "", { status: "done" });
    const page = await alice.newPage();
    await page.goto(document.path);
    await expect(page.getByText("This issue is closed. Its document is read-only.")).toBeVisible();
    await expect(connectedDot(page)).toBeVisible();
    await rowsStay(page, document.id, rows, "the row stays");
    await neverStored(document.id, typed, "a read-only admission sends no row");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): tab Y types offline, tab X's replay of its rows pauses after one row, the document
// is deleted, and the replay resumes on a page whose connection the delete closed.
test("safe delete: rows: an interrupted replay leaves each edit in a saved row or in doc_updates", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows interrupted replay notes");
  const alice = await asUser(browser, "alice");
  try {
    const rows = await savedOffline(alice, document, "Typed in tab Y.");
    const x = await alice.newPage();
    const records = await recordDocumentSockets(x);
    await x.addInitScript(() => {
      window.__dispatchReplayPause = (applied) => {
        if (applied !== 1) return Promise.resolve();
        const { promise, resolve } = Promise.withResolvers<void>();
        Object.assign(window, { __resumeReplay: resolve });
        return promise;
      };
    });
    await x.goto(document.path);
    await expect
      .poll(() => x.evaluate(() => "__resumeReplay" in window), {
        message: "tab X's replay paused after its first row",
      })
      .toBe(true);
    await deleteDocument(stack, document.id);
    await expect
      .poll(async () => (await records())[0]?.closedWith, {
        message: "the delete closed tab X's socket",
      })
      .toBe(DOCUMENT_DELETED_CLOSE_CODE);
    await x.evaluate(() => (Reflect.get(window, "__resumeReplay") as () => void)());
    for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
      expect(
        await clocksNotKept(x, document.id, rows),
        "each edit of Y is in a saved row or in doc_updates"
      ).toEqual([]);
      // The rows and the store change with nothing on the page to say so, so both are read again
      // and again for WATCH_MS; a tenth of a second between reads catches a loss early.
      await sleep(100);
    }
  } finally {
    await alice.close();
  }
});

/** How long a row of "Adds nothing" may take to hold the store: the store gate's wait for the
 *  document's lock. */
const STORE_GATE_WAIT_MS = 30_000;

/** How long the failed-store row holds the room's own appends (`holdPersistence`), from before
 *  tab Y opens: longer than two tabs take to open and type under load, so the room's first append
 *  asks whether to fail only after tab X has resent Y's rows and the row has armed the failure. */
const FAILED_STORE_HOLD_MS = 20_000;

/** Of `rows`, the ones whose bytes tab X's first document socket has not sent. */
async function unsentRows(
  sockets: DocumentSocketReader,
  rows: readonly StoredEditRow[]
): Promise<StoredEditRow[]> {
  const sent = (await sockets())[0]?.sentUpdates ?? [];
  return rows.filter((row) => !sent.includes(Buffer.from(row.update).toString("hex")));
}

/**
 * The start both rows of "Adds nothing" share: the hold of
 * the document's messages is off while each SyncStatus still waits for the store
 * (`hold_off_artifact`), and the store is held: the document's lock, which every append of its
 * history takes, a settlement's included, is held on a session of the row's own
 * (`holdDocumentLock`). `hold-persistence` alone cannot hold the store here: it holds only the
 * room's own append (`StoreUpdateStored`), and a settlement, 250 ms after the edit in this harness
 * (`run-server.sh`'s settle delay), flushes the room's queue to `doc_updates` past it.
 * `appendHoldMs`, where given, also holds the room's own appends that long (`holdPersistence`),
 * armed before tab Y opens: a page's admission can send an update of its own, and the room's
 * appends run one at a time, so an append that asked before the failure was armed and then waited
 * for the lock the gate holds would keep every later append of the room, the held one included,
 * from asking until the gate goes. Tab Y types `text` online, tab X opens and
 * receives Y's edit from the room before Postgres holds it, and Y's socket is cut so that no
 * receipt reaches Y. X's admission then replays Y's rows, which add nothing to X's copy, and
 * resends their bytes. Answers the gate, which the caller commits or closes, X, a hold of X's
 * next document sockets, Y's rows, and the reader of X's document sockets.
 */
async function addsNothing(
  alice: BrowserContext,
  document: SavedEditDocument,
  text: string,
  appendHoldMs?: number
): Promise<{
  gate: StoreGate;
  holdReconnects: () => void;
  rows: StoredEditRow[];
  sockets: DocumentSocketReader;
  x: Page;
}> {
  await setSafeDeleteSwitches(stack.process, { hold_off_artifact: document.id });
  if (appendHoldMs !== undefined) await holdPersistence(document.id, appendHoldMs);
  const y = await alice.newPage();
  const yTransport = await documentTransport(y);
  await openWritable(y, document);
  const gate = await holdDocumentLock(document.id, Date.now() + STORE_GATE_WAIT_MS);
  try {
    const rows = await typeRows(y, document.id, text);
    const x = await alice.newPage();
    const xTransport = await documentTransport(x);
    const sockets = await recordDocumentSockets(x);
    await openWritable(x, document);
    await expect(documentEditor(x), "tab X received Y's edit").toContainText(text);
    expect(
      await clocksNotStored(document.id, rows),
      "tab X received Y's edit before Postgres holds it"
    ).not.toEqual([]);
    yTransport.hold();
    await yTransport.sever();
    // X's admission has resent each of Y's rows, or let it go unsent: each row then asserts the
    // resend itself, after what it reads of a row that went.
    await expect
      .poll(
        async () => {
          const gone = new Set(await missingRows(x, document.id, rows));
          return (await unsentRows(sockets, rows)).filter((row) => !gone.has(rowName(row)));
        },
        { message: "tab X resent or let go each of Y's rows" }
      )
      .toEqual([]);
    return { gate, holdReconnects: () => xTransport.hold(), rows, sockets, x };
  } catch (error) {
    await gate.close();
    throw error;
  }
}

// SLOW(>=2s): the store is held until tab X has resent Y's rows, and the rows are read until each
// has gone.
test("safe delete: rows: adds nothing: a replayed row goes only on its frame's receipt, once doc_updates holds its edit", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const document = await savedEditDocument("Rows adds nothing notes");
  const alice = await asUser(browser, "alice");
  let gate: StoreGate | undefined;
  try {
    const started = await addsNothing(alice, document, "Typed in tab Y.");
    gate = started.gate;
    const { rows, sockets, x } = started;
    const unstored = await rowsNotStored(document.id, rows);
    expect(unstored.length, "rows of Y whose edit Postgres does not hold").toBeGreaterThan(0);
    const held = gate;
    // The store stays held for WATCH_MS while the rows are watched, then is let go: a row that goes
    // while it is held goes with its edit outside doc_updates, which the watch below refuses.
    const letGo = sleep(WATCH_MS)
      .then(() => held.commit())
      .catch((error: unknown) => error);
    const gone = new Set<string>();
    for (const deadline = Date.now() + 60_000; gone.size < rows.length; ) {
      expect(Date.now(), "every row of Y went once the store held its edit").toBeLessThan(deadline);
      for (const name of await missingRows(x, document.id, rows)) {
        if (gone.has(name)) continue;
        gone.add(name);
        const row = rows.filter((candidate) => rowName(candidate) === name);
        expect(
          await clocksNotStored(document.id, row),
          "the edit is in doc_updates when the row goes"
        ).toEqual([]);
      }
      // A row goes with nothing on the page to say so, so the store is read again and again; a
      // twentieth of a second between reads finds a row soon after it went.
      await sleep(50);
    }
    expect(await unsentRows(sockets, rows), "tab X sent the bytes of each of Y's rows").toEqual([]);
    const committed = await letGo;
    if (committed instanceof Error) throw committed;
    const answers = (await sockets())[0]?.statuses ?? [];
    expect(
      answers.filter((answer) => answer === 1).length,
      "tab X's socket received a receipt for each frame it resent"
    ).toBeGreaterThanOrEqual(rows.length);
  } finally {
    await gate?.close();
    await setSafeDeleteSwitches(stack.process, {});
    await alice.close();
  }
});

// SLOW(>=2s): the room's own append is held for FAILED_STORE_HOLD_MS by design, and its failure is
// waited for.
test("safe delete: rows: adds nothing: a failed store closes the socket with 4412 before any receipt, and the row stays", async ({
  browser,
}) => {
  test.setTimeout(FAILED_STORE_HOLD_MS + 180_000);
  const document = await savedEditDocument("Rows adds nothing failed notes");
  const alice = await asUser(browser, "alice");
  let gate: StoreGate | undefined;
  try {
    const started = await addsNothing(alice, document, "Typed in tab Y.", FAILED_STORE_HOLD_MS);
    gate = started.gate;
    const { holdReconnects, rows, sockets, x } = started;
    expect(await unsentRows(sockets, rows), "tab X sent the bytes of each of Y's rows").toEqual([]);
    const unstored = await rowsNotStored(document.id, rows);
    expect(unstored.length, "rows of Y whose edit Postgres does not hold").toBeGreaterThan(0);
    // X's provider reconnects after a 4412, and its next admission records Y's rows again as its
    // own once a room loaded from Postgres lacks them: held here, so the rows are read as the
    // failure left them.
    holdReconnects();
    // The room's held append asks once its hold ends, and fails; the room closes its sockets. The
    // document's lock stays held, so no settlement stores the edit meanwhile.
    await setSafeDeleteSwitches(stack.process, {
      fail_next_append: document.id,
      hold_off_artifact: document.id,
    });
    await expect
      .poll(async () => (await sockets())[0]?.closedWith, {
        message: "the failed store closed tab X's socket",
        timeout: FAILED_STORE_HOLD_MS + 60_000,
      })
      .toBe(DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE);
    expect(
      (await sockets())[0]?.statuses,
      "tab X's socket received no SyncStatus 1 before its 4412"
    ).not.toContain(1);
    await rowsStay(x, document.id, unstored, "the row stays");
  } finally {
    await gate?.close();
    await setSafeDeleteSwitches(stack.process, {});
    await alice.close();
  }
});

// The replay writes no copy of another tab's rows: each row is
// applied as the server's, sent as the bytes it was stored as, and goes only on the server's
// receipt for a frame that carried it (`pending-sync.ts`, `restoredRows`). So IndexedDB refusing
// every new row this tab writes loses nothing: no row of Y goes before doc_updates holds its edit,
// and no copy of them is stored.
// SLOW(>=2s): tab Y types offline, and tab X's replay of its rows meets a store that refuses
// every new row while Postgres's store is held for WATCH_MS, and the rows are read until each has
// gone.
test("safe delete: rows: a replay that IndexedDB refuses new rows to keeps each source row until doc_updates holds its edit", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const document = await savedEditDocument("Rows refused copy notes");
  const typed = "Typed in tab Y.";
  const alice = await asUser(browser, "alice");
  let gate: StoreGate | undefined;
  try {
    const rows = await savedOffline(alice, document, typed);
    const unstored = await rowsNotStored(document.id, rows);
    expect(unstored.length, "rows of Y whose edit Postgres does not hold").toBeGreaterThan(0);
    gate = await holdDocumentLock(document.id, Date.now() + STORE_GATE_WAIT_MS);
    const x = await alice.newPage();
    // IndexedDB refuses each new row this tab writes: the transaction that adds it aborts.
    await x.addInitScript(() => {
      const add = IDBObjectStore.prototype.add;
      IDBObjectStore.prototype.add = function (this: IDBObjectStore, value, key) {
        const request = add.call(this, value, key);
        if (this.name === "edits") this.transaction.abort();
        return request;
      };
    });
    await openWritable(x, document);
    await expect(documentEditor(x), "tab X's replay applied Y's rows").toContainText(typed);
    const held = gate;
    // The store stays held for WATCH_MS while the rows are watched, then is let go: a row that goes
    // while it is held goes with its edit outside doc_updates, which the watch below refuses.
    const letGo = sleep(WATCH_MS)
      .then(() => held.commit())
      .catch((error: unknown) => error);
    const gone = new Set<string>();
    for (const deadline = Date.now() + 60_000; gone.size < unstored.length; ) {
      expect(Date.now(), "every unstored row of Y went once the store held its edit").toBeLessThan(
        deadline
      );
      for (const name of await missingRows(x, document.id, unstored)) {
        if (gone.has(name)) continue;
        gone.add(name);
        const row = unstored.filter((candidate) => rowName(candidate) === name);
        expect(
          await clocksNotStored(document.id, row),
          "the edit is in doc_updates when the row goes"
        ).toEqual([]);
      }
      // A row goes with nothing on the page to say so, so the store is read again and again; a
      // twentieth of a second between reads finds a row soon after it went.
      await sleep(50);
    }
    const committed = await letGo;
    if (committed instanceof Error) throw committed;
    const clients = new Set(rows.map((row) => row.clientId));
    expect(
      (await storedRows(x, document.id)).filter((row) => !clients.has(row.clientId)),
      "no copy of the rows is stored"
    ).toEqual([]);
  } finally {
    await gate?.close();
    await alice.close();
  }
});

/** What the rows of "a replay whose send the server refuses" insert. */
const REFUSED_SEND = {
  built: " Typed after the refused list.",
  listed: "A listed line the document refuses.",
  taken: " Taken by the store.",
} as const;

/** The paragraph of `doc` whose text starts with `SHOWS`. */
function shownParagraph(doc: Y.Doc): Y.XmlElement {
  for (const node of doc.getXmlFragment("prosemirror").toArray()) {
    const text = node instanceof Y.XmlElement ? node.get(0) : undefined;
    if (node instanceof Y.XmlElement && text instanceof Y.XmlText) {
      if (node.nodeName === "paragraph" && text.toString().startsWith(SHOWS)) return node;
    }
  }
  throw new Error(`the stored document holds no paragraph that reads "${SHOWS}"`);
}

/**
 * Three rows earlier tabs saved for alice in this build's form, over `base`, the document `id`
 * as Postgres holds it. `taken`, one tab's, types into the document's paragraph. `refused`,
 * another tab's, puts a bullet list in that paragraph, which the Proof schema never admits, so
 * the server refuses its frame at once with the refused-update close. `built`, that tab's next
 * row, types into the paragraph after it, so it is of the suffix the refusal names. The clients
 * put `refused` and `built` before `taken` in the store's key order, the order the restore sends
 * rows in: the server writes a refusal's close after the SyncStatus it holds for an earlier frame
 * of the socket, which waits for the store, so a refused frame behind `taken` would be closed
 * only once the held store is let go.
 */
function refusedSendRows(
  id: string,
  base: Y.Doc
): { built: StoredEditRow; refused: StoredEditRow; taken: StoredEditRow } {
  const state = Y.encodeStateAsUpdate(base);
  const tab = (clientId: number) => {
    const doc = new Y.Doc();
    doc.clientID = clientId;
    Y.applyUpdate(doc, state);
    return doc;
  };
  const row = (doc: Y.Doc, seq: number, change: (paragraph: Y.XmlElement) => void) => {
    const before = Y.encodeStateVector(doc);
    doc.transact(() => change(shownParagraph(doc)));
    return {
      artifactId: keptKey(id),
      at: Date.now(),
      clientId: doc.clientID,
      login: "alice",
      seq,
      update: [...Y.encodeStateAsUpdate(doc, before)],
    };
  };
  const typeAtEnd = (words: string) => (paragraph: Y.XmlElement) => {
    const text = paragraph.get(0) as Y.XmlText;
    text.insert(text.length, words);
  };
  const refusing = tab(4_000_000_021);
  return {
    taken: row(tab(4_000_000_031), 1, typeAtEnd(REFUSED_SEND.taken)),
    refused: row(refusing, 1, (paragraph) => {
      const list = new Y.XmlElement("bullet_list");
      const item = new Y.XmlElement("list_item");
      const listed = new Y.XmlElement("paragraph");
      listed.insert(0, [new Y.XmlText(REFUSED_SEND.listed)]);
      item.insert(0, [listed]);
      list.insert(0, [item]);
      paragraph.insert(paragraph.length, [list]);
    }),
    built: row(refusing, 2, typeAtEnd(REFUSED_SEND.built)),
  };
}

// A replay sends each row it restores as the bytes it was stored as. The server refuses a row's
// frame with its refusal message, SyncStatus 0 and the refused-update close: the page then keeps
// the refused row and the rows built on it as work it cannot send, and every other row still goes
// only on a receipt for a frame that carried it.
// SLOW(>=2s): tab X restores the rows of earlier tabs while Postgres's store is held for WATCH_MS,
// the server refuses one row's frame, and the rows are read until the row it takes has gone.
test("safe delete: rows: a replay whose send the server refuses keeps the refused row and the row built on it, kept and never sent, and drops the other row only once doc_updates holds its edit", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const document = await savedEditDocument("Rows refused send notes");
  const alice = await asUser(browser, "alice");
  let gate: StoreGate | undefined;
  try {
    const { built, refused, taken } = refusedSendRows(
      document.id,
      await storedDocument(document.id)
    );
    const x = await alice.newPage();
    const sockets = await recordDocumentSockets(x);
    await x.goto("/favicon.svg");
    await seedRows(x, [refused, built, taken]);
    gate = await holdDocumentLock(document.id, Date.now() + STORE_GATE_WAIT_MS);
    await x.goto(document.path);
    await expect
      .poll(async () => (await sockets())[0]?.closedWith, {
        message: "the server refused a frame of tab X's replay with the refused-update close",
      })
      .toBe(DOCUMENT_TOO_LARGE_CLOSE_CODE);
    const hex = (row: StoredEditRow) => Buffer.from(row.update).toString("hex");
    expect(
      (await sockets())[0]?.sentUpdates,
      "tab X sent the refused row as the bytes it was stored as"
    ).toContain(hex(refused));
    await expect
      .poll(() => unparked(x, document.id, [refused, built]), {
        message: "the refusal kept the refused row and the row built on it, marked parked",
      })
      .toEqual({ missing: [], notParked: [] });
    expect(
      await clocksNotStored(document.id, [taken]),
      "Postgres does not hold the other row's edit while the store is held"
    ).not.toEqual([]);
    const held = gate;
    // The store stays held for WATCH_MS while the rows are watched, then is let go: the row the
    // server takes may go only once doc_updates holds its edit, which the watch below checks.
    const letGo = sleep(WATCH_MS)
      .then(() => held.commit())
      .catch((error: unknown) => error);
    for (const deadline = Date.now() + 60_000; ; ) {
      expect(
        await missingRows(x, document.id, [refused, built]),
        "the refused row and the row built on it stay"
      ).toEqual([]);
      if ((await missingRows(x, document.id, [taken])).length > 0) {
        expect(
          await clocksNotStored(document.id, [taken]),
          "the edit is in doc_updates when the row goes"
        ).toEqual([]);
        break;
      }
      expect(Date.now(), "the other row went once the store held its edit").toBeLessThan(deadline);
      // A row goes with nothing on the page to say so, so the store is read again and again; a
      // twentieth of a second between reads finds the row soon after it went.
      await sleep(50);
    }
    const committed = await letGo;
    if (committed instanceof Error) throw committed;
    await rowsStay(
      x,
      document.id,
      [refused, built],
      "the refused row and the row built on it stay"
    );
    await neverStored(document.id, REFUSED_SEND.listed, "the refused row is never stored");
    await neverStored(
      document.id,
      REFUSED_SEND.built.trim(),
      "the row built on it is never stored"
    );
    const kept = new Set([hex(refused), hex(built)]);
    expect(
      (await sockets())
        .slice(1)
        .flatMap((socket) => socket.sentUpdates)
        .filter((sent) => kept.has(sent)),
      "no later socket of tab X sends the refused row or the row built on it"
    ).toEqual([]);
  } finally {
    await gate?.close();
    await alice.close();
  }
});

// The fresh copy a page of this build opens after 4410. The test hook's mark and clear stand in for
// a delete and a restore, since this build serves no delete that marks, and the restore appends its
// artifact.restored, as a real one does (`restoreAnnounced`). The page's own socket sends nothing
// while `window.__dispatchHoldSocketSends` holds it, so text F is a saved row and not stored.
// SLOW(>=2s): the page types F, the document is deleted and restored while the page's read of the
// text is held, and what Postgres holds is watched, then read again from a room it loads.
test("safe delete: fresh copy after 4410: the page opens a fresh copy at the new count, keeps F as kept work, and Postgres never holds F", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  const document = await savedEditDocument("Fresh copy notes");
  const typed = "Text F, held from the socket.";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sockets = await recordDocumentSockets(page);
    await openWritable(page, document);
    await page.evaluate(() => {
      Object.assign(window, { __dispatchHoldSocketSends: true });
    });
    const rows = await typeRows(page, document.id, typed);
    expect(insertedText(rows), "F is a saved row").toBe(typed);
    expect(await storedTree(document.id), "F is not stored").not.toContain(typed);

    const reads = await holdTextReads(page, document.id);
    await deleteDocument(stack, document.id);
    await expect
      .poll(async () => (await sockets())[0]?.closedWith, { message: "the page gets 4410" })
      .toBe(DOCUMENT_DELETED_CLOSE_CODE);
    await expect.poll(reads.held, { message: "the page reads the text again" }).toBeGreaterThan(0);
    await restoreAnnounced(stack, document);
    await page.evaluate(() => {
      Object.assign(window, { __dispatchHoldSocketSends: undefined });
    });
    await reads.release();

    await expect
      .poll(
        async () =>
          (await sockets())
            .slice(1)
            .map((socket) => new URL(socket.url).searchParams.get("delete_count")),
        { message: "the page opens a fresh copy at the new count" }
      )
      .toContain("1");
    await neverStored(document.id, typed, "doc_updates never holds text F");
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).not.toContainText(typed);
    await page.getByTestId("kept-edits-link").click();
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved before this document's last delete" })
    ).toBeVisible();
    await expect(keptEditEntry(panel, typed), "the page shows F as kept work").toBeVisible();
    await quiesceDocuments();
    const fresh = await alice.newPage();
    await openWritable(fresh, document);
    await expect(documentEditor(fresh), "a room loaded from Postgres").not.toContainText(typed);
    expect(await storedTree(document.id), "doc_updates never holds text F").not.toContain(typed);
    expect(await newestVersionMarkdown(document.id), "the newest version").not.toContain(typed);
  } finally {
    await alice.close();
  }
});
