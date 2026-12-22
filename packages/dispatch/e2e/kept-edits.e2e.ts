/** @stack real document transport and the browser's saved edits a page keeps rather than sends:
 *  edits made against a history the document was rebuilt from, edits saved before a delete the
 *  document has had since, and edits of a document a database holds marked deleted; each kept
 *  stored, never sent, and listed with its text from the document's page, the Inbox and a fresh
 *  tab; a row shown to the login that typed it whatever the read of its document answers; and a
 *  row the previous release's page left in its own database, which this page sends */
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
  deleteRows,
  keptEditEntry,
  keptEditsPanel,
  keptKey,
  missingCount,
  missingRows,
  olderBuildCopies,
  openedOffline,
  openKeptEditsFromInbox,
  removeDocumentRow,
  rowName,
  rowsStay,
  type SavedEditDocument,
  type StoredEditRow,
  seedPreviousReleaseRows,
  seedRows,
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

// The previous release's page keeps its unsent edits in `dispatch-pending-edits`, in the form this
// tree's pages write to `dispatch-pending-rows`, and this tree's page reads that database too: a
// row a page of that release left there before the roll forward is restored, sent and stored, and
// leaves the browser once the server has taken it.
// SLOW(>=2s): a tab typing offline, its rows moved to the previous release's database, and a page
// restoring and sending them.
test("a row the previous release's page left in dispatch-pending-edits is sent and stored", async ({
  browser,
}) => {
  const document = await savedEditDocument("Previous release notes");
  const typed = "Typed on the previous release.";
  const alice = await asUser(browser, "alice");
  try {
    const { page, rows } = await typedOffline(alice, document, typed);
    await deleteRows(page, rows);
    await seedPreviousReleaseRows(page, rows);
    await page.close();

    const sending = await alice.newPage();
    await sending.goto(document.path);
    await expect(connectedDot(sending)).toHaveText("connected");
    await expect
      .poll(async () => (await getArtifactText(document.id)).markdown, {
        message: "the page sends the previous release's rows",
      })
      .toContain(typed);
    await expect
      .poll(async () => (await storedRows(sending, document.id)).length, {
        message: "the sent rows leave the browser's stores",
      })
      .toBe(0);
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
