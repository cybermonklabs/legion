/** @stack real document transport, IndexedDB recovery and read-only admissions */
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { createIssue, createProject, getArtifactText, patchIssue } from "./api";
import { admittedSocket, lastSocket, socketAnswers } from "./document-checks";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  documentTransport,
  typeAtEnd,
} from "./editor";
import { pendingEditRows } from "./kept-edits";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const INITIAL = "# Offline edits\n\nOriginal paragraph.\n";
const NOT_CONFIRMED = /edit(?:s)? saved in this browser, not confirmed by Dispatch yet\./u;

const PROBE = { intervals: [50, 50, 100, 200, 500] };

async function reconnectNow(page: Page, transport: DocumentTransport, previousSocket: number) {
  const connected = connectedDot(page);
  await expect
    .poll(async () => lastSocket(transport) > previousSocket || (await connected.count()) === 0, {
      ...PROBE,
      message: "the previous document connection closes",
    })
    .toBe(true);
  await page.clock.fastForward(RECONNECT_SPREAD_MS);
  await expect(connected).toHaveCount(1);
  await expect(connected).toHaveText("connected");
}

async function pendingEditCount(page: Parameters<typeof documentTransport>[0], artifactId: string) {
  return page.evaluate(async (id) => {
    const database = await new Promise<IDBDatabase | undefined>((resolve, reject) => {
      let request: IDBOpenDBRequest;
      try {
        request = indexedDB.open("dispatch-pending-edits");
      } catch {
        resolve(undefined);
        return;
      }
      request.onerror = () => reject(request.error);
      request.onsuccess = () => resolve(request.result);
    });
    if (database === undefined) {
      return 0;
    }
    try {
      if (!database.objectStoreNames.contains("edits")) {
        return 0;
      }
      const store = database.transaction("edits", "readonly").objectStore("edits");
      const counts = [id, `\u0001${id}`].map((storedId) => {
        const counted = Promise.withResolvers<number>();
        const request = store.count(IDBKeyRange.bound([storedId], [storedId, []]));
        request.onerror = () => counted.reject(request.error);
        request.onsuccess = () => counted.resolve(request.result);
        return counted.promise;
      });
      return (await Promise.all(counts)).reduce((sum, count) => sum + count, 0);
    } finally {
      database.close();
    }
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
test("unsent edits are named, then cleared after acknowledgement and a connected reload @webkit @firefox", async ({
  browser,
}) => {
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  const paragraph = "waits for acknowledgement";
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toBeVisible();
    const previousSocket = lastSocket(transport);

    transport.hold();
    await transport.sever();
    await typeAtEnd(page, paragraph);
    await expect(page.getByRole("status", { name: NOT_CONFIRMED })).toBeVisible();
    await expect
      .poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE)
      .toBeGreaterThan(0);

    await transport.release();
    await reconnectNow(page, transport, previousSocket);
    await expect.poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE).toBe(0);
    await page.reload();
    await expect(connectedDot(page)).toHaveText("connected");
    await expect.poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): four document loads across two tabs, each with a Yjs restore of its own.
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
  const issue = await makeIssue();
  await patchIssue(issue.key, { status: "done" });
  const alice = await asUser(browser, "alice");
  const paragraph = "typed after the reopened reconnect";
  const unsentNotice = /saved in this browser/u;
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page, { pageClosesFirst: true });
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    const editor = documentEditor(page);
    await expect(editor).toHaveAttribute("contenteditable", "false");
    await expect(page.getByRole("status", { name: unsentNotice })).toHaveCount(0);
    expect(await pendingEditCount(page, issue.primary_artifact_id)).toBe(0);
    const previousSocket = lastSocket(transport);

    await patchIssue(issue.key, { status: "backlog" });
    await expect(page.getByText("This issue is closed. Its document is read-only.")).toBeHidden();
    await expect
      .poll(() => transport.closes().find(({ socket }) => socket === previousSocket), PROBE)
      .toMatchObject({ by: "page", socket: previousSocket });
    await reconnectNow(page, transport, previousSocket);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    await expect.poll(() => pendingEditCount(page, issue.primary_artifact_id), PROBE).toBe(0);

    transport.hold();
    await transport.sever();
    await expect(connectedDot(page)).toHaveCount(0);
    await expect(page.getByRole("status", { name: unsentNotice })).toHaveCount(0);
    expect(await pendingEditCount(page, issue.primary_artifact_id)).toBe(0);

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
