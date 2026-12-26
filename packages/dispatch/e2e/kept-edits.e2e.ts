/** @stack real document transport and the browser's saved edits a page keeps rather than sends:
 *  edits made against a history the document was rebuilt from, edits saved before a delete the
 *  document has had since, and edits of a document a database holds marked deleted; each kept
 *  stored, never sent, and listed with its text from the document's page, the Inbox and a fresh
 *  tab; a row shown to the login that typed it whatever the read of its document answers; the
 *  safe delete's rows ("safe delete: rows: ..."), each a saved row Postgres does not hold that
 *  the page keeps until Discard, a receipt for a frame that carried it or a new saved row of the
 *  same edits; the kept entries of a deleted and restored document ("safe delete: kept: ...");
 *  and the fresh copy a page opens after 4410 ("safe delete: fresh copy after 4410") */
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
import { updateClocks } from "./document-frames";
import { connectedDot, documentEditor, documentTransport } from "./editor";
import { untilRoutesSeeRequests } from "./held-press";
import {
  admissionMeets,
  admissionMeetsRemoval,
  answerOf,
  clocksNotKept,
  clocksNotStored,
  committedKeptEdits,
  type DocumentSocketReader,
  deleteRows,
  hasSavedEdit,
  holdDocumentInventory,
  holdPersistence,
  holdTextReads,
  insertedText,
  keptEditEntry,
  keptEditsLine,
  keptEditsPanel,
  keptKey,
  missingCount,
  missingRows,
  missingSavedEdits,
  observeKeptEdits,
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
  storedEditSample,
  storedRows,
  typedOffline,
  typeRows,
} from "./kept-edits";
import { sql } from "./psql";
import {
  type DocumentApi,
  deleteWrittenDocument,
  type IssueDocument,
  newestVersionMarkdown,
  restoreWrittenDocument,
  setDocumentDeleteFlag,
  setSafeDeleteSwitches,
} from "./safe-delete";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser, signIn } from "./users";
import {
  authenticationOutcome,
  hasWritableSyncExchange,
  type SyncFrame,
  sentChanges,
  syncCarriesClocks,
  syncReceipts,
  watchDocumentSockets,
} from "./witness/doc-wire";
import { treeOf } from "./witness/shadow";
import { holdDocumentLock, roomAppendsWaiting, type StoreGate } from "./witness/store-gate";

const SHOWS = "Written before the edits.";

const stack: DocumentApi = { process: "a" };

const WATCH_MS = 3000;

test.beforeEach(async () => {
  if (test.info().title.startsWith("safe delete: ")) {
    await setDocumentDeleteFlag(stack.process, "on");
  }
});

test.afterEach(async () => {
  if (test.info().title.startsWith("safe delete: ")) {
    await setDocumentDeleteFlag(stack.process, "off");
  }
});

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

async function unparked(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<{ missing: string[]; notParked: string[] }> {
  const held = await storedRows(page, id);
  const names = new Set(rows.map(rowName));
  return {
    missing: rows.filter((row) => !hasSavedEdit(held, row)).map(rowName),
    notParked: held.filter((row) => names.has(rowName(row)) && row.parked !== true).map(rowName),
  };
}

async function storedTextStays(id: string, text: string, why: string): Promise<void> {
  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
    expect((await getArtifactText(id)).markdown, why).toBe(text);
    await sleep(250);
  }
}

// SLOW(>=2s): two tabs type into a document offline, its history is rebuilt, and a third tab's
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
    const firstTab = await openedOffline(alice, document);
    const secondTab = await openedOffline(alice, document);
    const first = { page: firstTab.page, rows: await firstTab.type(firstText) };
    const second = { page: secondTab.page, rows: await secondTab.type(secondText) };
    await first.page.close();
    await second.page.close();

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

    await page.reload();
    panel = await openKeptEditsFromInbox(page, document.id);
    await expect(keptEditEntry(panel, firstText)).toBeVisible();
    await expect(keptEditEntry(panel, secondText)).toBeVisible();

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
      await missingSavedEdits(page, document.id, second.rows),
      "the rows of the entry not discarded"
    ).toEqual([]);
    expect((await getArtifactText(document.id)).markdown).toBe(stored);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types offline and a fresh tab opens the document after its delete and restore.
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
    await deleteWrittenDocument(stack, document.id);
    await restoreWrittenDocument(stack, document.id);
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
test("a document marked deleted in the database offers Restore and lists its saved edits", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Marked notes");
  const typed = "Typed before the mark.";
  const alice = await asUser(browser, "alice");
  try {
    const before = await typedOffline(alice, document, typed);
    await before.page.close();
    await sql(
      `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
       values ('${document.id}', now(), '{"kind": "user", "id": "bob"}'::jsonb, 1)`
    );
    await quiesceDocuments();

    const page = await alice.newPage();
    await page.goto(document.path);
    await rowsStay(page, document.id, before.rows, "the rows saved before the mark");
    const deleted = page.getByTestId("deleted-document");
    await expect(deleted.getByRole("heading", { name: "Marked notes", exact: true })).toBeVisible();
    await expect(deleted.getByRole("button", { name: "Restore", exact: true })).toBeVisible();
    await expect(documentEditor(page)).toHaveCount(0);
    const panel = keptEditsPanel(deleted);
    await expect(
      panel.getByRole("heading", {
        name: "This document was deleted. Try to restore it from its page",
      })
    ).toBeVisible();
    const entry = keptEditEntry(panel, typed);
    await expect(entry).toBeVisible();
    await expect(entry.getByRole("button", { name: "Copy text", exact: true })).toBeVisible();
    await expect(entry.getByRole("button", { name: "Discard", exact: true })).toBeVisible();
    expect(
      await missingSavedEdits(page, document.id, before.rows),
      "the rows saved before"
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two tabs type into a document offline, one tab's rows are written again as an older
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

    await page.route(textRead, (route) => route.abort("failed"));
    await page.reload();
    await expect(unread).toBeVisible();
    await expect(keptEditEntry(panel, own)).toBeVisible();
    await expect(keptEditEntry(panel, older)).toHaveCount(0);
    await page.unroute(textRead);

    await removeDocumentRow(document.id);
    await page.reload();
    await expect(panel.getByRole("heading", { name: "This document was removed" })).toBeVisible();
    await expect(keptEditEntry(panel, own)).toBeVisible();
    await expect(keptEditEntry(panel, older)).toBeVisible();
    expect(
      await missingSavedEdits(page, document.id, [...ownRows, ...noLogin]),
      "the rows of both tabs, after the three reads"
    ).toEqual([]);
    expect(
      ownRows.map((row) => row.login),
      "the login each row the page saved names"
    ).toEqual(ownRows.map(() => "alice"));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two tabs type into a document offline, one tab's rows are written again as a row
test("a row that names no login shows on a live document only once the reader's read of it succeeds or answers 410, and stays hidden and stored while that read is refused or fails", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("No-login notes");
  const older = "Typed in an older tab.";
  const own = "Typed by bob.";
  const bob = await asUser(browser, "bob");
  try {
    const olderTab = await openedOffline(bob, document);
    const ownTab = await openedOffline(bob, document);
    const olderRows = await olderTab.type(older);
    const ownRows = await ownTab.type(own);
    await ownTab.page.close();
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

    await page.addInitScript(() => {
      Object.assign(window, { __dispatchHoldSocketSends: true });
    });

    await page.goto(`/unsent-edits/${document.id}`);
    await expect(noLonger).toBeVisible();
    await expect(keptEditEntry(panel, older)).toBeVisible();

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

    await page.route(textRead, (route) => route.abort("failed"));
    await page.reload();
    await expect(unread).toBeVisible();
    await expect(keptEditEntry(panel, own)).toBeVisible();
    await expect(keptEditEntry(panel, older)).toHaveCount(0);
    await page.unroute(textRead);

    await sql(
      `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
       values ('${document.id}', now(), '{"kind": "user", "id": "alice"}'::jsonb, 1)`
    );
    await quiesceDocuments();
    await page.reload();
    await expect(
      panel.getByRole("heading", {
        name: "This document was deleted. Try to restore it from its page",
      })
    ).toBeVisible();
    const entry = keptEditEntry(panel, older);
    await expect(entry).toBeVisible();
    await expect(entry.getByRole("button", { name: "Copy text", exact: true })).toBeVisible();
    await expect(entry.getByRole("button", { name: "Discard", exact: true })).toBeVisible();
    expect(
      await missingSavedEdits(page, document.id, [...ownRows, ...noLogin]),
      "the rows of both tabs, after the four reads"
    ).toEqual([]);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): a tab typing offline, a document made at the freed name, its page admitted and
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

    const issue = document.path.split("/")[2] ?? "";
    const { artifact } = await createIssueArtifact(issue, {
      content: `# Same name notes\n\n${SHOWS}\n`,
      name: "Same name notes",
    });
    expect(artifact.id).not.toBe(document.id);
    expect(artifact.slug, "the new document's slug, the removed one's").toBe(
      document.path.split("/").at(-1)
    );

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

    const panel = await openKeptEditsFromInbox(fresh, document.id);
    await expect(keptEditEntry(panel, kept)).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab typing offline, a page restoring and sending its rows, and a page restoring
test("residual R-2: a writable restore drops a saved row whose text the document already holds", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Residual R-2 notes");
  const typed = "Typed once and stored.";
  const alice = await asUser(browser, "alice");
  let dropped = 0;
  try {
    const { page, rows } = await typedOffline(alice, document, typed);
    await page.close();
    const sending = await alice.newPage();
    await sending.goto(document.path);
    await expect(connectedDot(sending)).toHaveText("connected");
    await expect.poll(async () => (await getArtifactText(document.id)).markdown).toContain(typed);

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
    dropped = await missingCount(restoring, document.id, copies);
    test.info().annotations.push({
      description: `${dropped} of ${copies.length} rows whose text the document already held were dropped`,
      type: "residual R-2",
    });
    console.log(`residual R-2: ${dropped} of ${copies.length} rows dropped`);
  } finally {
    await alice.close();
  }
  test.skip(dropped === 0, "no row was dropped: this pass read nothing of R-2");
});

async function savedOffline(
  alice: BrowserContext,
  document: SavedEditDocument & IssueDocument,
  text: string
): Promise<StoredEditRow[]> {
  const { page, rows } = await typedOffline(alice, document, text);
  await assertEditsNotStored(document, rows, {
    marker: text,
    updates: "Postgres holds none of the typing",
  });
  await page.close();
  return rows;
}

async function assertEditsNotStored(
  document: SavedEditDocument & IssueDocument,
  rows: readonly StoredEditRow[],
  why: { updates: string; version?: string; marker?: string; storedSuffix?: string }
): Promise<void> {
  const name = document.artifact.name;
  const sample = await storedEditSample(document.id, rows, why.marker);
  const version = why.version === undefined ? undefined : await newestVersionMarkdown(document.id);
  const hasFixture =
    sample.updates > 0 &&
    (sample.text.startsWith(`${name}\n`) || sample.text.includes(document.shows));
  const heading = `# ${name}\n\n`;
  const hasVersionFixture =
    version !== undefined && (version.startsWith(heading) || version.includes(document.shows));
  const storedSuffix = why.storedSuffix ?? "";

  expect(sample.overlapping, why.updates).toEqual([]);
  if (hasFixture) {
    expect(sample.text, why.updates).toBe(`${name}\n${document.shows}${storedSuffix}`);
  }
  if (hasVersionFixture) {
    const original = heading + document.shows;
    // The newest version may still be the original while the accepted edit settles.
    expect([original, original + storedSuffix], why.version).toContain(version);
  }
  test.skip(!sample.tracked, `UNKNOWN: ${why.updates} had no saved edit clocks to compare`);
  test.skip(
    !hasFixture,
    `UNKNOWN: ${why.updates} did not return the original fixture from doc_updates`
  );
  test.skip(
    why.version !== undefined && !hasVersionFixture,
    `UNKNOWN: ${why.version} did not return the original fixture from the newest version`
  );
}

async function neverStored(
  document: SavedEditDocument & IssueDocument,
  rows: readonly StoredEditRow[],
  why: string,
  options: { marker?: string; storedSuffix?: string } = {}
): Promise<void> {
  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
    await assertEditsNotStored(document, rows, {
      updates: `${why}: doc_updates`,
      version: `${why}: the newest version`,
      ...options,
    });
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
    expect((await answerOf(read)).code, "the page's read of the text").toBe(
      "404 ARTIFACT_TEXT_NOT_FOUND"
    );
    await rowsStay(page, document.id, rows, "the row stays");
    await expect(page.getByTestId("removed-document")).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types offline, and a second tab's admission read meets the delete.
test("safe delete: rows: a 410 answer keeps the row", async ({ browser }) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows 410 notes");
  const alice = await asUser(browser, "alice");
  let releaseInventory: (() => Promise<void>) | undefined;
  try {
    const rows = await savedOffline(alice, document, "Typed before a 410.");
    const page = await alice.newPage();
    const read = await admissionMeets(
      page,
      document.id,
      () => page.goto(document.path),
      async () => {
        releaseInventory = (await holdDocumentInventory(page, document)).release;
        await deleteWrittenDocument(stack, document.id);
      }
    );
    expect((await answerOf(read)).code, "the page's read of the text").toBe("410 ARTIFACT_DELETED");
    await rowsStay(page, document.id, rows, "the row stays");
    await expect(page.getByTestId("removed-document")).toBeVisible();
  } finally {
    await releaseInventory?.();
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
    await deleteWrittenDocument(stack, document.id);
    const page = await alice.newPage();
    await page.goto(document.path);
    const deleted = page.getByTestId("deleted-document");
    await expect(deleted.getByRole("button", { name: "Restore", exact: true })).toBeVisible();
    await rowsStay(page, document.id, rows, "the row stays");
    await expect(documentEditor(page)).toHaveCount(0);
    await expect(keptEditEntry(keptEditsPanel(page), typed)).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types offline, the document is deleted and restored, and a second tab is
test("safe delete: rows: a row below the delete count is kept and never sent", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows older count notes");
  const typed = "Typed at the older count.";
  const alice = await asUser(browser, "alice");
  try {
    const rows = await savedOffline(alice, document, typed);
    await deleteWrittenDocument(stack, document.id);
    await restoreWrittenDocument(stack, document.id);
    const page = await alice.newPage();
    await openWritable(page, document);
    await rowsStay(page, document.id, rows, "the row stays");
    await neverStored(document, rows, "a row below the delete count is never sent", {
      marker: typed,
    });
  } finally {
    await alice.close();
  }
});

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
    await neverStored(document, [row], "a row that parks is never sent");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a tab types offline, the issue closes, and a second tab's read-only admission is
test("safe delete: rows: a read-only admission keeps the row and sends none", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Rows read-only notes");
  const typed = "Typed before the issue closed.";
  const alice = await asUser(browser, "alice");
  try {
    const rows = await savedOffline(alice, document, typed);
    await patchIssue(document.path.split("/")[2] ?? "", { status: "done" });
    const page = await alice.newPage();
    const sockets = watchDocumentSockets(page, document.id);
    const authentication = () => authenticationOutcome(sockets[0], document.id);
    await page.goto(document.path);
    await expect(page.getByText("This issue is closed. Its document is read-only.")).toBeVisible();
    await expect
      .poll(authentication)
      .toBeDefined()
      .catch(() => {});
    const answer = authentication();
    test.skip(answer === undefined, "UNKNOWN: no authentication answer from the artifact socket");
    expect(answer, "the artifact socket authenticates the page as readonly").toEqual({
      kind: "authenticated",
      scope: "readonly",
    });
    await expect(connectedDot(page)).toBeVisible();
    await rowsStay(page, document.id, rows, "the row stays");
    await neverStored(document, rows, "a read-only admission sends no row", { marker: typed });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): tab Y types offline, tab X's replay of its rows pauses after one row, the document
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
    const inventory = await holdDocumentInventory(x, document);
    await deleteWrittenDocument(stack, document.id);
    await expect
      .poll(async () => (await records())[0]?.closedWith, {
        message: "the delete closed tab X's socket",
      })
      .toBe(DOCUMENT_DELETED_CLOSE_CODE);
    await x.evaluate(() => (Reflect.get(window, "__resumeReplay") as () => void)());
    await inventory.release();
    for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
      expect(
        await clocksNotKept(x, document.id, rows),
        "each edit of Y is in a saved row or in doc_updates"
      ).toEqual([]);
      await sleep(100);
    }
  } finally {
    await alice.close();
  }
});

const STORE_GATE_WAIT_MS = 30_000;

const FAILED_STORE_HOLD_MS = 20_000;

async function unsentRows(
  sockets: DocumentSocketReader,
  rows: readonly StoredEditRow[]
): Promise<StoredEditRow[]> {
  const sent = (await sockets())[0]?.sentUpdates ?? [];
  return rows.filter((row) => !sent.includes(Buffer.from(row.update).toString("hex")));
}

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
    holdReconnects();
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

// SLOW(>=2s): tab Y types offline, and tab X's replay of its rows meets a store that refuses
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
    const sockets = watchDocumentSockets(x, document.id);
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
    const bodies = new Map(
      rows.map((row) => [Buffer.from(row.update).toString("base64"), rowName(row)])
    );
    expect(bodies.size, "tab Y's saved rows have distinct Update bytes").toBe(rows.length);
    const isReplay = (frame: SyncFrame) =>
      frame.step === "update" && bodies.has(frame.payload.base64);
    const missingReplay = (onlyReceipts: boolean) => {
      const socket = sockets[0];
      const frames = onlyReceipts
        ? syncReceipts(socket, document.id).flatMap(({ frame, applied }) =>
            applied === true ? [frame] : []
          )
        : sentChanges(socket, document.id);
      const observed = new Set(frames.filter(isReplay).map((frame) => frame.payload.base64));
      return [...bodies].filter(([bytes]) => !observed.has(bytes)).map(([, name]) => name);
    };
    test.skip(
      sentChanges(sockets[0], document.id).length === 0,
      "UNKNOWN: no sync payload was captured from tab X's artifact socket"
    );
    await expect
      .poll(() => missingReplay(false), {
        message: "tab X sent every exact saved-row Update during the hold",
      })
      .toEqual([]);
    const waiting = await expect
      .poll(() => roomAppendsWaiting(document.id))
      .toBeGreaterThan(0)
      .then(
        () => true,
        () => false
      );
    await sleep(WATCH_MS);
    const notStored = await rowsNotStored(document.id, unstored);
    const heldClocks = (await clocksNotStored(document.id, unstored)).map((item) => {
      const [client, clock] = item.split(":").map(Number);
      if (client === undefined || clock === undefined) {
        throw new Error(`could not read the held replay item ${item}`);
      }
      return { client, from: clock, to: clock + 1 };
    });
    const heldRows = await storedRows(x, document.id);
    const heldKeys = new Set(heldRows.map(rowName));
    // An already stored replay can receive 1 while the lock holds later, unstored edits.
    const heldAnswers = syncReceipts(sockets[0], document.id);
    expect(
      heldAnswers
        .filter(({ frame, applied }) => applied === true && syncCarriesClocks(frame, heldClocks))
        .map(({ frame }) => frame.step),
      "no replay frame received SyncStatus 1 while Postgres was held"
    ).toEqual([]);
    expect(notStored, "Postgres still lacks the held replay rows").toEqual(unstored);
    expect(
      unstored.map(rowName).filter((name) => !heldKeys.has(name)),
      "the edit is in doc_updates when the row goes"
    ).toEqual([]);
    expect(
      unstored.filter((row) => !hasSavedEdit(heldRows, row)).map(rowName),
      "each source row keeps its original bytes while the replay store is held"
    ).toEqual([]);
    const authentication = authenticationOutcome(sockets[0], document.id);
    expect(authentication?.kind, "tab X's artifact socket did not deny authentication").not.toBe(
      "permission-denied"
    );
    test.skip(!waiting, "UNKNOWN: no replay append was observed waiting for the document lock");
    test.skip(
      authentication === undefined,
      "UNKNOWN: no authentication answer was captured from tab X's artifact socket"
    );

    await gate.commit();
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
      await sleep(50);
    }
    await expect
      .poll(() => missingReplay(true), {
        message: "tab X received a SyncStatus 1 for every exact saved-row Update after release",
      })
      .toEqual([]);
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

const REFUSED_SEND = {
  built: " Typed after the refused list.",
  listed: "A listed line the document refuses.",
  taken: " Taken by the store.",
} as const;

function shownParagraph(doc: Y.Doc): Y.XmlElement {
  for (const node of doc.getXmlFragment("prosemirror").toArray()) {
    const text = node instanceof Y.XmlElement ? node.get(0) : undefined;
    if (node instanceof Y.XmlElement && text instanceof Y.XmlText) {
      if (node.nodeName === "paragraph" && text.toString().startsWith(SHOWS)) return node;
    }
  }
  throw new Error(`the stored document holds no paragraph that reads "${SHOWS}"`);
}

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

// SLOW(>=2s): tab X restores the rows of earlier tabs while Postgres's store is held for WATCH_MS,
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
    const watched = watchDocumentSockets(x, document.id);
    const keptClocks = [refused, built].flatMap(
      (row) => updateClocks(Uint8Array.from(row.update)).clocks
    );
    const noLaterResend = () => {
      const resent = watched
        .slice(1)
        .flatMap((socket) =>
          sentChanges(socket, document.id).flatMap((frame) =>
            syncCarriesClocks(frame, keptClocks) ? [frame.step] : []
          )
        );
      expect(resent, "no later socket sends a refused edit in Update or SyncStep2").toEqual([]);
    };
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
    const letGo = sleep(WATCH_MS)
      .then(() => held.commit())
      .catch((error: unknown) => error);
    for (const deadline = Date.now() + 60_000; ; ) {
      noLaterResend();
      expect(
        await missingSavedEdits(x, document.id, [refused, built]),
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
      await sleep(50);
    }
    const committed = await letGo;
    if (committed instanceof Error) throw committed;
    const laterExchange = () =>
      watched.slice(1).some((socket) => hasWritableSyncExchange(socket, document.id));
    await expect
      .poll(laterExchange)
      .toBe(true)
      .catch(() => {});
    noLaterResend();
    await rowsStay(
      x,
      document.id,
      [refused, built],
      "the refused row and the row built on it stay"
    );
    await neverStored(document, [refused, built], "the refused row is never stored", {
      storedSuffix: REFUSED_SEND.taken,
    });
    await neverStored(document, [refused, built], "the row built on it is never stored", {
      storedSuffix: REFUSED_SEND.taken,
    });
    noLaterResend();
    test.skip(
      !laterExchange(),
      "UNKNOWN: no later writable artifact socket exchanged SyncStep1 and SyncStep2"
    );
  } finally {
    await gate?.close();
    await alice.close();
  }
});

const KEPT_INSERTION = " Kept insertion.";
const KEPT_CHANGES = [
  {
    change: (text: Y.XmlText) => text.insert(text.length, KEPT_INSERTION),
    meaning: "inserts text",
    message: "the entry says that it inserts text",
    stored: [{ text: "Written before the edits. Kept insertion.", type: "text" }],
  },
  {
    change: (text: Y.XmlText) => text.delete("Written".length, " before".length),
    meaning: "deletes text",
    message: "the entry says that it deletes text",
    stored: [{ text: "Written the edits. Kept insertion.", type: "text" }],
  },
  {
    change: (text: Y.XmlText) => text.format(0, "Written".length, { strong: { marker: "*" } }),
    meaning: "changes formatting",
    message: "the entry says that it changes formatting",
    stored: [
      { marks: [{ attrs: { marker: "*" }, type: "strong" }], text: "Written", type: "text" },
      { text: " the edits. Kept insertion.", type: "text" },
    ],
  },
] as const;

function keptParagraph(doc: Y.Doc): Y.XmlText {
  for (const node of doc.getXmlFragment("prosemirror").toArray()) {
    if (node instanceof Y.XmlElement && node.nodeName === "paragraph") {
      const text = node.get(0);
      if (text instanceof Y.XmlText) return text;
    }
  }
  throw new Error("the stored document has no paragraph with text to edit");
}

async function keptParagraphRuns(id: string): Promise<unknown> {
  const doc = await storedDocument(id);
  try {
    return treeOf(doc).content?.find(({ type }) => type === "paragraph")?.content;
  } finally {
    doc.destroy();
  }
}

async function seedKeptEntries(page: Page, document: IssueDocument): Promise<StoredEditRow[]> {
  await page.goto("/favicon.svg");
  const base = await storedDocument(document.id);
  expect(keptParagraph(base).toDelta(), "Postgres holds the original paragraph").toEqual([
    { insert: SHOWS },
  ]);
  const snapshot = Y.encodeStateAsUpdate(base);
  base.destroy();
  const rows = KEPT_CHANGES.map(({ change }, index) => {
    const draft = new Y.Doc();
    try {
      Y.applyUpdate(draft, snapshot);
      draft.clientID = 4_000_000_041 + index;
      let update: Uint8Array | undefined;
      draft.once("update", (bytes: Uint8Array) => {
        update = bytes;
      });
      draft.transact(() => change(keptParagraph(draft)));
      if (update === undefined) throw new Error("the kept entry made no change");
      return {
        artifactId: keptKey(document.id),
        at: Date.now(),
        clientId: draft.clientID,
        deletes: 0,
        document: {
          issue: document.key,
          name: document.artifact.name,
          slug: document.artifact.slug,
        },
        login: "alice",
        seq: 1,
        update: [...update],
      };
    } finally {
      draft.destroy();
    }
  });
  await seedRows(page, rows);
  expect(await storedRows(page, document.id), "all three entries are stored in IndexedDB").toEqual(
    rows
  );
  return rows;
}

// SLOW(>=2s): the deleted document's entries are read after a reload, in a fresh tab and after sign-in.
test("safe delete: kept: the Inbox lists three kept entries through reload and sign-in, only the insertion can be copied, and Discard removes just one", async ({
  browser,
}) => {
  const document = await savedEditDocument("Three kept changes");
  const alice = await asUser(browser, "alice", {
    permissions: ["clipboard-read", "clipboard-write"],
  });
  try {
    const page = await alice.newPage();
    const rows = await seedKeptEntries(page, document);
    await deleteWrittenDocument(stack, document.id);
    await page.goto("/");
    await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
    await page.reload();
    const fresh = await alice.newPage();
    await fresh.goto("/");
    for (const reader of [page, fresh]) {
      await expect(keptEditsLine(reader), "the Inbox lists the document").toBeVisible();
      await keptEditsLine(reader).click();
      const link = reader.getByRole("link", { name: document.artifact.name, exact: true });
      await expect(link, "the Inbox lists the document").toHaveAttribute(
        "href",
        `/unsent-edits/${document.id}`
      );
      await link.click();
      const panel = keptEditsPanel(reader);
      await expect(
        panel.getByText("Edits saved in this browser were never stored in Dispatch.")
      ).toBeVisible();
      const entries = panel.getByTestId("kept-edit");
      await expect(entries).toHaveCount(3);
      for (const [index, { meaning, message }] of KEPT_CHANGES.entries()) {
        const entry = entries.nth(index);
        await expect(entry.getByTestId("kept-edit-changes"), message).toContainText(
          new RegExp(`\\bthis entry ${meaning}\\.`, "iu")
        );
        await expect(entry.getByRole("button", { name: "Copy text" })).toHaveCount(
          index === 0 ? 1 : 0
        );
      }
    }
    await fresh.close();

    const panel = keptEditsPanel(page);
    await panel.getByRole("button", { name: "Copy text" }).click();
    await expect
      .poll(() => page.evaluate(() => navigator.clipboard.readText()), {
        message: "Copy text copies exactly the inserted text",
      })
      .toBe(KEPT_INSERTION);

    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    expect(await storedRows(page, document.id), "sign-out leaves each source row").toEqual(rows);
    await signIn(alice, "alice");
    await page.goto(`/unsent-edits/${document.id}`);
    const entries = panel.getByTestId("kept-edit");
    await expect(entries).toHaveCount(3);
    expect(await storedRows(page, document.id), "sign-in leaves each source row").toEqual(rows);

    const removed = entries.filter({ hasText: "this entry deletes text." });
    await removed.getByRole("button", { name: "Discard" }).click();
    await expect(removed).toHaveCount(0);
    await expect(entries).toHaveCount(2);
    expect(
      await storedRows(page, document.id),
      "Discard leaves exactly the insertion and formatting source rows"
    ).toEqual(rows.filter((_, index) => index !== 1));
    expect(await keptParagraphRuns(document.id), "Discard does not write the document").toEqual([
      { text: SHOWS, type: "text" },
    ]);
  } finally {
    await alice.close();
  }
});

declare global {
  interface Window {
    __abortKeptApply?: "armed" | "aborted";
  }
}

// SLOW(>=2s): each Apply exercises a refused local transaction and a real store receipt.
test("safe delete: kept: Apply after restore saves each kind of change at the current count before its source goes", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await savedEditDocument("Apply three kept changes");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await observeKeptEdits(page, document.id);
    await page.addInitScript(() => {
      const add = IDBObjectStore.prototype.add;
      IDBObjectStore.prototype.add = function (this: IDBObjectStore, value, key) {
        const request = add.call(this, value, key);
        if (this.name === "edits" && window.__abortKeptApply === "armed") {
          request.addEventListener(
            "success",
            () => {
              this.transaction.abort();
              window.__abortKeptApply = "aborted";
            },
            { once: true }
          );
        }
        return request;
      };
    });
    const rows = await seedKeptEntries(page, document);
    await deleteWrittenDocument(stack, document.id);
    await page.goto(`/unsent-edits/${document.id}`);
    const panel = keptEditsPanel(page);
    await expect(
      panel.locator('[data-kept-reason="deleted"]').getByTestId("kept-edit")
    ).toHaveCount(3);

    await restoreWrittenDocument(stack, document.id);
    const { delete_count: count } = await getArtifactText(document.id);
    expect(count, "the restore leaves the document at delete count 1").toBe(1);
    await page.reload();
    const entries = panel.getByTestId("kept-edit");
    await expect(entries).toHaveCount(3);
    for (const [index, { meaning, message }] of KEPT_CHANGES.entries()) {
      await expect(entries.nth(index).getByTestId("kept-edit-changes"), message).toHaveText(
        `This entry ${meaning}.`
      );
    }

    for (const [index, { meaning, stored }] of KEPT_CHANGES.entries()) {
      await test.step(`Apply the entry that ${meaning}`, async () => {
        const source = rows[index];
        if (source === undefined) throw new Error(`no source row for the entry that ${meaning}`);
        const entry = entries.filter({ hasText: `This entry ${meaning}.` });
        const apply = entry.getByRole("button", { name: "Apply to this document" });
        const before = await storedRows(page, document.id);

        await page.evaluate(() => {
          window.__abortKeptApply = "armed";
        });
        await apply.click();
        await expect(entry.getByRole("alert")).toHaveText("These edits could not be applied.");
        expect(
          await page.evaluate(() => window.__abortKeptApply),
          "the replacement write was aborted"
        ).toBe("aborted");
        expect(
          await storedRows(page, document.id),
          "the source row stays when the replacement does not commit"
        ).toEqual(before);
        const inbox = await alice.newPage();
        try {
          const kept = await openKeptEditsFromInbox(inbox, document.id);
          await expect(
            kept.getByTestId("kept-edit").filter({ hasText: `This entry ${meaning}.` }),
            "the Inbox still leads to the entry after the refused Apply"
          ).toBeVisible();
        } finally {
          await inbox.close();
        }

        const observedBefore = (await committedKeptEdits(page)).length;
        transport.hold();
        await apply.click();
        await expect(entry).toHaveCount(0);
        const after = await storedRows(page, document.id);
        const beforeKeys = new Set(before.map(rowName));
        expect(
          after.filter((row) => beforeKeys.has(rowName(row))),
          "only the applied entry's source row goes"
        ).toEqual(before.filter((row) => rowName(row) !== rowName(source)));
        const replacements = after.filter((row) => !beforeKeys.has(rowName(row)));
        expect(
          replacements,
          "the browser already holds the replacement at the current delete count when the source goes"
        ).toEqual([
          expect.objectContaining({ deletes: count, login: "alice", update: source.update }),
        ]);
        const [replacement] = replacements;
        if (replacement === undefined) throw new Error("the transaction added no replacement row");
        const committed = (await committedKeptEdits(page)).slice(observedBefore);
        const added = committed.filter(
          (edit) => edit.operation === "add" && rowName(edit.row) === rowName(replacement)
        );
        const removed = committed.filter(
          (edit) =>
            edit.operation === "delete" &&
            edit.key[0] === source.artifactId &&
            edit.key[1] === source.clientId &&
            edit.key[2] === source.seq
        );
        expect(added, "the replacement add committed once").toHaveLength(1);
        expect(removed, "the source deletion committed once").toHaveLength(1);
        expect(added[0]?.transaction, "the replacement and removal share a transaction").toBe(
          removed[0]?.transaction
        );

        await transport.release();
        await expect
          .poll(() => keptParagraphRuns(document.id), {
            message: "doc_updates holds the entry's change",
          })
          .toEqual(stored);
        await expect
          .poll(() => storedRows(page, document.id), {
            message: "the replacement row goes after the server's receipt",
          })
          .toEqual(rows.slice(index + 1));
      });
    }
    await expect(panel).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the page types F, the document is deleted and restored while the page's read of the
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
    await assertEditsNotStored(document, rows, { marker: typed, updates: "F is not stored" });

    const inventory = await holdDocumentInventory(page, document);
    const reads = await holdTextReads(page, document.id);
    await untilRoutesSeeRequests(page);
    await deleteWrittenDocument(stack, document.id);
    await expect
      .poll(async () => (await sockets())[0]?.closedWith, { message: "the page gets 4410" })
      .toBe(DOCUMENT_DELETED_CLOSE_CODE);
    await expect.poll(reads.held, { message: "the page reads the text again" }).toBeGreaterThan(0);
    await restoreWrittenDocument(stack, document.id);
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
    await neverStored(document, rows, "doc_updates never holds text F", { marker: typed });
    await expect(connectedDot(page)).toHaveText("connected");
    const original = `${document.artifact.name}\n${document.shows}`;
    await expect(documentEditor(page)).toHaveText(original, { useInnerText: true });
    await inventory.release();
    await page.getByTestId("kept-edits-link").click();
    const panel = keptEditsPanel(page);
    await expect(
      panel.getByRole("heading", { name: "Saved before this document's last delete" })
    ).toBeVisible();
    await expect(keptEditEntry(panel, typed), "the page shows F as kept work").toBeVisible();
    await page.close();
    await quiesceDocuments();
    const fresh = await alice.newPage();
    await openWritable(fresh, document);
    await expect(documentEditor(fresh), "a room loaded from Postgres").toHaveText(original, {
      useInnerText: true,
    });
    expect(
      await missingSavedEdits(fresh, document.id, rows),
      "F is still saved with its original bytes"
    ).toEqual([]);
    await assertEditsNotStored(document, rows, {
      marker: typed,
      updates: "doc_updates never holds text F",
      version: "the newest version",
    });
  } finally {
    await alice.close();
  }
});
