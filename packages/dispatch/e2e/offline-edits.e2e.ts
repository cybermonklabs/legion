/** @stack real document transport, IndexedDB recovery and read-only admissions */
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { createIssue, createProject, getArtifactText, patchIssue } from "./api";
import { admittedSocket, lastSocket, socketAnswers } from "./document-checks";
import { connectedDot, documentEditor, documentTransport, typeAtEnd } from "./editor";
import { pendingEditRows } from "./kept-edits";
import { expect, test } from "./test";
import { asUser } from "./users";

const INITIAL = "# Offline edits\n\nOriginal paragraph.\n";
const NOT_CONFIRMED = /edit(?:s)? saved in this browser, not confirmed by Dispatch yet\./u;

/** Every fact this file polls for lands in milliseconds: Playwright's default 100/250/500/1000
 *  ladder would first see it a quarter-second late. */
const PROBE = { intervals: [50, 50, 100, 200, 500] };

/** Spends the document socket's reconnect draw - a uniform [0, RECONNECT_SPREAD_MS) set at the
 *  previous open (`packages/proof-editor/src/transport.ts`, `createDocumentConnection`) - on the
 *  page's own clock. The close that arms the draw may not have reached the page when the first
 *  jump lands, so the jump repeats until the page is connected again. */
async function reconnectNow(page: Parameters<typeof documentTransport>[0]): Promise<void> {
  await expect
    .poll(async () => {
      await page.clock.fastForward(RECONNECT_SPREAD_MS);
      return connectedDot(page).count();
    }, PROBE)
    .toBe(1);
  await expect(connectedDot(page)).toHaveText("connected");
}

/** How many rows of the document `artifactId` the browser's stores hold, in either key form and
 *  either database: a build before the kept rows keys a row by the document's id, and this tree's
 *  pages by `"\u0001"` and the id, in `dispatch-pending-rows`, and read the rows the builds before
 *  them keep in `dispatch-pending-edits` (`packages/proof-editor/src/pending-edits.ts`). A
 *  database the page never opened is not opened here, so the read makes none the page would then
 *  find empty of the store its own open creates. */
async function pendingEditCount(page: Parameters<typeof documentTransport>[0], artifactId: string) {
  return page.evaluate(async (id) => {
    let known: Set<string | undefined>;
    try {
      known = new Set((await indexedDB.databases()).map((database) => database.name));
    } catch {
      return 0;
    }
    let total = 0;
    for (const name of ["dispatch-pending-rows", "dispatch-pending-edits"]) {
      if (!known.has(name)) continue;
      const opened = Promise.withResolvers<IDBDatabase>();
      const request = indexedDB.open(name);
      request.onerror = () => opened.reject(request.error);
      request.onsuccess = () => opened.resolve(request.result);
      const database = await opened.promise;
      try {
        if (!database.objectStoreNames.contains("edits")) continue;
        const store = database.transaction("edits", "readonly").objectStore("edits");
        const counts = [id, `\u0001${id}`].map((storedId) => {
          const counted = Promise.withResolvers<number>();
          const counting = store.count(IDBKeyRange.bound([storedId], [storedId, []]));
          counting.onerror = () => counted.reject(counting.error);
          counting.onsuccess = () => counted.resolve(counting.result);
          return counted.promise;
        });
        total += (await Promise.all(counts)).reduce((sum, count) => sum + count, 0);
      } finally {
        database.close();
      }
    }
    return total;
  }, artifactId);
}

async function makeIssue() {
  await createProject({ key: "OFFLINE", name: "Offline edits" });
  return createIssue({ project: "OFFLINE", spec: INITIAL, title: "Persist local edits" });
}

async function waitForPersistedTyping(
  page: Parameters<typeof documentTransport>[0],
  artifactId: string,
  text: string
): Promise<void> {
  await expect
    .poll(() => pendingEditCount(page, artifactId), PROBE)
    .toBeGreaterThanOrEqual(text.length);
}

// SLOW(>=2s): it makes two document loads with a Yjs sync each: it severs the socket, types and
// polls IndexedDB until it holds the typing, reloads, then polls the server's text until the edit
// lands.
// @webkit @firefox: IndexedDB-backed recovery, here an edit the store holds across a reload.
test("an edit typed while the document transport is down survives a reload @webkit @firefox", async ({
  browser,
}) => {
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  const paragraph = "kept-through-reload";
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    // The editor is drawn only once the socket has synced: severed before that, it never is.
    await expect(documentEditor(page)).toBeVisible();

    transport.hold();
    await transport.sever();
    await typeAtEnd(page, paragraph);
    await waitForPersistedTyping(page, issue.primary_artifact_id, paragraph);
    await page.reload();
    await transport.release();

    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown, PROBE)
      .toContain(paragraph);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two document loads with a Yjs sync each, the severed socket's reconnect, and the
// IndexedDB store read on both sides of the reload - the clearing is what the row proves.
// @webkit @firefox: IndexedDB-backed recovery, here the store's deletion of an acknowledged edit.
test("unsent edits are named, then cleared after acknowledgement and a connected reload @webkit @firefox", async ({
  browser,
}) => {
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  const paragraph = "waits for acknowledgement";
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    // The reconnect draw below is spent on the page's clock, not in real time.
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    // The editor is drawn only once the socket has synced: severed before that, it never is.
    await expect(documentEditor(page)).toBeVisible();

    transport.hold();
    await transport.sever();
    await typeAtEnd(page, paragraph);
    await expect(page.getByRole("status", { name: NOT_CONFIRMED })).toBeVisible();
    await expect
      .poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE)
      .toBeGreaterThan(0);

    await transport.release();
    await reconnectNow(page);
    await expect.poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE).toBe(0);
    await page.reload();
    await expect(connectedDot(page)).toHaveText("connected");
    await expect.poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): four document loads across two tabs, each with a Yjs restore of its own.
// @webkit @firefox: IndexedDB-backed recovery, here two tabs' two connections to one store.
test("two disconnected tabs restore each browser-held edit once @webkit @firefox", async ({
  browser,
}) => {
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  const first = "first-offline-tab";
  const second = "second-offline-tab";
  try {
    const firstPage = await alice.newPage();
    const secondPage = await alice.newPage();
    const firstTransport = await documentTransport(firstPage);
    const secondTransport = await documentTransport(secondPage);
    await Promise.all([
      firstPage.goto(`/issues/${issue.key}/spec`),
      secondPage.goto(`/issues/${issue.key}/spec`),
    ]);
    // The dot reads connected once a socket opens, and each editor is drawn only once its socket
    // has synced and been admitted: a tab severed before that never draws one to type in.
    await Promise.all([
      expect(connectedDot(firstPage)).toHaveText("connected"),
      expect(connectedDot(secondPage)).toHaveText("connected"),
      expect(documentEditor(firstPage)).toBeVisible(),
      expect(documentEditor(secondPage)).toBeVisible(),
    ]);

    firstTransport.hold();
    secondTransport.hold();
    await Promise.all([firstTransport.sever(), secondTransport.sever()]);
    await typeAtEnd(firstPage, first);
    await typeAtEnd(secondPage, second);
    await Promise.all([
      waitForPersistedTyping(firstPage, issue.primary_artifact_id, first),
      waitForPersistedTyping(secondPage, issue.primary_artifact_id, second),
    ]);
    await Promise.all([firstPage.reload(), secondPage.reload()]);
    await Promise.all([firstTransport.release(), secondTransport.release()]);

    // One read of the markdown for both tabs, which the count below reads once more.
    await expect
      .poll(async () => {
        const { markdown } = await getArtifactText(issue.primary_artifact_id);
        return markdown.includes(first) && markdown.includes(second);
      }, PROBE)
      .toBe(true);
    const stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
    expect(stored.match(new RegExp(first, "gu"))?.length).toBe(1);
    expect(stored.match(new RegExp(second, "gu"))?.length).toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three document loads, two status writes and two admissions decided at socket open.
test("read-only admission preserves edits until a later read-write reload", async ({ browser }) => {
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  const paragraph = "survives a read-only admission";
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    // The editor is drawn only once the socket has synced: severed before that, it never is.
    await expect(documentEditor(page)).toBeVisible();

    transport.hold();
    await transport.sever();
    await typeAtEnd(page, paragraph);
    await waitForPersistedTyping(page, issue.primary_artifact_id, paragraph);
    await patchIssue(issue.key, { status: "done" });
    await page.reload();
    await transport.release();
    await expect(
      page.getByRole("status", { name: /can't be sent: this document is read-only/u })
    ).toBeVisible();
    expect((await getArtifactText(issue.primary_artifact_id)).markdown).not.toContain(paragraph);

    await patchIssue(issue.key, { status: "backlog" });
    await page.reload();
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown, PROBE)
      .toContain(paragraph);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two document loads, a reopen, the reconnect's SyncStep2 and a restore.
test("a reopened issue's page names no unsent edit before typing, and an edit typed after its reconnect survives a reload", async ({
  browser,
}) => {
  // The spec opens with a heading: the read-only page's editor stamps the heading's id as it loads,
  // an update of this page's own client that the read-only server refuses. The reconnect after the
  // reopen sends it in its SyncStep2, and what the person types later continues that client's
  // clock, so its rows apply on a reload only because the server holds the stamp.
  const issue = await makeIssue();
  await patchIssue(issue.key, { status: "done" });
  const alice = await asUser(browser, "alice");
  const paragraph = "typed after the reopened reconnect";
  const unsentNotice = /saved in this browser/u;
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    // The reconnect draw the reopen below arms is spent on the page's clock, not in real time.
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    const editor = documentEditor(page);
    await expect(editor).toHaveAttribute("contenteditable", "false");
    await expect(page.getByRole("status", { name: unsentNotice })).toHaveCount(0);
    expect(await pendingEditCount(page, issue.primary_artifact_id)).toBe(0);

    // The issue reopens while the page is open. The reopen drops the document's socket; the
    // reconnect syncs and is then admitted writable, as the server orders it. The document
    // socket's first reconnect is a uniform draw from [0, 2 s) (#2323), which `reconnectNow`
    // spends on the page's clock: the row waits for the state the page settles in either way and
    // never depends on which side of the draw a run lands.
    await patchIssue(issue.key, { status: "backlog" });
    await expect(page.getByText("This issue is closed. Its document is read-only.")).toBeHidden();
    await reconnectNow(page);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    await expect.poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE).toBe(0);

    // The connection is severed and its reconnect held. A page that is not connected names every
    // row this browser holds, so a row the reconnect left would show here.
    transport.hold();
    await transport.sever();
    await expect(connectedDot(page)).toHaveCount(0);
    await expect(page.getByRole("status", { name: unsentNotice })).toHaveCount(0);
    expect(await pendingEditCount(page, issue.primary_artifact_id)).toBe(0);

    // The typing waits in this browser while the reconnect is held.
    await typeAtEnd(page, paragraph);
    await waitForPersistedTyping(page, issue.primary_artifact_id, paragraph);
    await page.reload();
    await expect(page.getByRole("status", { name: NOT_CONFIRMED })).toBeVisible();
    await transport.release();
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown, PROBE)
      .toContain(paragraph);
    await expect.poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two document loads with a Yjs sync each; the row's claim is about what the second
// one does with the rows the first left in the tab's store, so neither load can go.
// The server applies the typed paragraph while the hold keeps every acknowledgement from the
// page, the reloaded page's included. The reloaded page loads a document that already holds the
// paragraph, but it cannot tell the server's copy from an edit of its own that a refusal may still
// undo, so it sends each row's own bytes again and keeps the row until the server's answer to
// those bytes reaches it.
test("an edit applied before its acknowledgement keeps its row across a reload until the server answers the row's bytes", async ({
  browser,
}) => {
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  const paragraph = "applied before acknowledgement";
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");

    transport.holdServerFrames();
    await typeAtEnd(page, paragraph);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown, PROBE)
      .toContain(paragraph);
    await expect
      .poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE)
      .toBeGreaterThan(0);
    const rows = await pendingEditRows(page, issue.primary_artifact_id);

    const socketBeforeReload = lastSocket(transport);
    await page.reload();
    const reloaded = await admittedSocket(transport, socketBeforeReload);
    // The server has answered each row's bytes the reloaded page sent, and the hold keeps every
    // answer from the page.
    await expect
      .poll(
        () => {
          const answered = new Set(
            socketAnswers(transport, reloaded).flatMap(({ frame, status }) =>
              status === undefined || frame.update === undefined
                ? []
                : [Buffer.from(frame.update).toString("hex")]
            )
          );
          return rows.filter((row) => answered.has(Buffer.from(row.update).toString("hex"))).length;
        },
        { ...PROBE, message: "the server answered each row's bytes on the reloaded page's socket" }
      )
      .toBe(rows.length);
    expect(await pendingEditCount(page, issue.primary_artifact_id)).toBeGreaterThan(0);

    await transport.releaseServerFrames();
    await expect.poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE).toBe(0);
    expect((await getArtifactText(issue.primary_artifact_id)).markdown).toContain(paragraph);
  } finally {
    await alice.close();
  }
});
