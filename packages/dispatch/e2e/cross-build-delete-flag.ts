import { randomUUID } from "node:crypto";
import { setTimeout as sleep } from "node:timers/promises";
import { baseUrl, createIssue, createProject, getMyState, putIssueState, userHeaders } from "./api";
import { expectPageReconnect } from "./cross-build-delete-rollback";
import {
  answered,
  checkEarlierRefusal,
  checkedStoredText,
  checkNoLifecycleCloses,
  closeDocumentSocketOnOffline,
  editBatch,
  expectEarlierPage,
  expectTypingRefused,
  focusReturnedPage,
  generationControl,
  keptWriteOf,
  loadEarlierPage,
  offlineCountZeroRows,
  onA,
  openCurrentPage,
  openFlagControl,
  requireEarlierBuild,
  seedQueuedWrite,
  setHandshake,
  typedRows,
  waitForReading,
  watchCapability,
} from "./cross-build-document-admission";
import {
  builds,
  checkedStoredDocument,
  failedRegion,
  letBuildAServeAlone,
  note,
  pinContext,
  pollReading,
  predictDocumentScope,
  proxiedRequests,
  savedEditDocuments,
  splitContext,
  unknown,
} from "./cross-build-test-helpers";
import { type DocumentTransport, documentTransport, typeAtEnd } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { pinnedTo } from "./harness-processes";
import { type HeldRequests, holdRequests } from "./held-press";
import { issuePage } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import {
  committedKeptEdits,
  insertedText,
  observeKeptEdits,
  rowsStay,
  type StoredEditRow,
  savedTextClocks,
} from "./kept-edits";
import { type KeyedAnswer, outage, watchAnswers, watchRoutedAnswers } from "./keyed-writes";
import { restoreProcesses, startProcess, stopProcess } from "./process-control";
import { matchProxyResponse, pageSockets, socketStates } from "./proxy-client";
import {
  deleteWrittenDocument,
  documentRemovalRequest,
  newestVersionMarkdown,
  restoreWrittenDocument,
  seedUnknownIssueEvent,
  setDocumentDeleteFlag,
  setSafeDeleteSwitches,
  storedText,
  withStoredDocument,
} from "./safe-delete";
import { requireStageTyping } from "./schema-admission";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import {
  authenticatedWritable,
  installEarlierDocumentSendHold,
  updateText,
  watchDocumentSockets,
} from "./witness/doc-wire";
import { clocksIn, documentText, updateMembership } from "./witness/shadow";

export const EARLIER_LIST_STALE_AGE_MS = 31_000;

export async function ageEarlierPageReads(page: Page): Promise<void> {
  await page.clock.setSystemTime(
    (await page.evaluate(() => Date.now())) + EARLIER_LIST_STALE_AGE_MS
  );
}

async function returningTab(browser: Browser, restored: boolean): Promise<void> {
  requireEarlierBuild();
  const heading = "Returning notes";
  const [document] = await savedEditDocuments(
    restored ? "A tab that returns after a restore" : "A tab that returns to a deleted document",
    [heading]
  );
  if (document === undefined) throw new Error("one document");
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  const textPath = `/api/v1/artifacts/${document.id}/text`;
  const queued = { a: `Queued by A ${randomUUID()}`, b: `Queued by B ${randomUUID()}` };
  const typed = { a: "Typed on A offline.", b: "Typed on B offline." };
  const olderContext = await splitContext(browser, "b", "b");
  let newerContext: BrowserContext | undefined;
  try {
    await stopProcess("a");
    await setHandshake("passthrough");
    const named = watchCapability(olderContext);
    const older = await olderContext.newPage();
    const olderEdits = watchAnswers(older, "POST", editsPath);
    const olderDown = await outage(older, `**${editsPath}`, "POST");
    const keyB = await seedQueuedWrite(older, editsPath, editBatch(queued.b, undefined));
    await closeDocumentSocketOnOffline(older, document.id);
    const olderScope = await loadEarlierPage(older, "b", document, named, {
      phase: "returning tab staging",
      liveBuilds: ["b"],
    });
    requireStageTyping(olderScope, "staging the earlier returning tab while build B serves alone");
    await older.clock.install();
    await olderContext.setOffline(true);
    const olderRows = await typedRows(older, document.id, typed.b);
    await checkedStoredDocument(document, "before the cutover", (baseline, text) => {
      expect(text, "Postgres has not stored B's offline typing").not.toContain(typed.b);
      const inPostgres = updateMembership(baseline);
      expect(
        olderRows.filter((row) => inPostgres(Uint8Array.from(row.update))),
        "B's saved offline rows are absent from Postgres before the cutover"
      ).toEqual([]);
    });
    await stopProcess("b");
    await startProcess("a");
    await pinContext(olderContext, "b", "a");
    await setDocumentDeleteFlag("a", "on");

    let newer:
      | {
          page: Page;
          key: string;
          end: () => void;
          edits: KeyedAnswer[];
          rows: StoredEditRow[];
          transport: DocumentTransport;
        }
      | undefined;
    if (restored) {
      newerContext = await splitContext(browser, "a", "a");
      const page = await newerContext.newPage();
      const edits = watchAnswers(page, "POST", editsPath);
      const { end } = await outage(page, `**${editsPath}`, "POST");
      const key = await seedQueuedWrite(page, editsPath, editBatch(queued.a, 0));
      const transport = await documentTransport(page);
      const { scope } = await openCurrentPage(
        page,
        document,
        ["a"],
        transport,
        "returning tab current staging"
      );
      requireStageTyping(scope, "staging the current returning tab while build A serves alone");
      transport.hold();
      await transport.sever();
      await newerContext.setOffline(true);
      const rows = await typedRows(page, document.id, typed.a);
      newer = { edits, end, key, page, rows, transport };
    }
    if (restored && generationControl) {
      await setSafeDeleteSwitches("a", { generation_check_off: true });
    }
    await deleteWrittenDocument(onA, document.id);
    if (restored) await restoreWrittenDocument(onA, document.id);
    await ageEarlierPageReads(older);
    const markers = restored ? [queued.b, queued.a] : [queued.b];
    const offlineEdits = [
      { marker: typed.b, page: "B", rows: olderRows },
      ...(newer === undefined ? [] : [{ marker: typed.a, page: "A", rows: newer.rows }]),
    ].map((edit) => ({ ...edit, clocks: savedTextClocks(edit.rows, edit.marker) }));
    const missing: string[] = [];
    for (const { clocks, page } of offlineEdits) {
      if (clocks === undefined) missing.push(`build ${page}'s offline text had no item clocks`);
    }
    const checkStorage = async (when: string) => {
      const stored = await checkedStoredDocument(document, when, (doc, text) => ({
        offline: offlineEdits.map(({ clocks }) =>
          clocks === undefined ? [] : clocksIn(doc, clocks)
        ),
        text,
      }));
      const version = await newestVersionMarkdown(document.id);
      for (const marker of markers) {
        expect(stored.text, `the queued write is not stored: ${marker}`).not.toContain(marker);
        expect(version, `the newest version lacks the queued write: ${marker}`).not.toContain(
          marker
        );
      }
      for (const [index, { marker, page }] of offlineEdits.entries()) {
        expect(stored.offline[index], `doc_updates lacks ${page}'s offline typing`).toEqual([]);
        expect(stored.text, `doc_updates lacks ${page}'s offline typing`).not.toContain(marker);
        expect(version, `the newest version lacks ${page}'s offline typing`).not.toContain(marker);
      }
      expect(stored.text, `doc_updates holds only the original document ${when}`).toBe(
        `${heading}\n${document.shows}`
      );
      if (version === "") {
        missing.push(`the newest version returned no document text ${when}`);
      } else {
        expect(version, `the newest version still holds the original document ${when}`).toBe(
          `# ${heading}\n\n${document.shows}`
        );
      }
    };
    const readOnReturn = older
      .waitForResponse(
        (response) =>
          response.request().method() === "GET" && new URL(response.url()).pathname === textPath,
        { timeout: expectTimeout }
      )
      .then(async (response) => ({
        response,
        body: await response.body().catch(() => undefined),
      }))
      .catch(() => undefined);
    const returnPrediction = restored
      ? await predictDocumentScope("b", "a", document, ["a"])
      : undefined;
    const returnedAt = Date.now();
    olderDown.end();
    await olderContext.setOffline(false);
    await focusReturnedPage(older);

    const checkTextOnReturn = async () => {
      const reading = await readOnReturn;
      if (reading === undefined) {
        return "build B's open editor did not read the text from build A after coming online";
      }
      const { response: textAnswer, body } = reading;
      const message = restored
        ? "its open editor reads the restored text"
        : "its open editor's text read gets 410 ARTIFACT_DELETED";
      expect(textAnswer.status(), message).toBe(restored ? 200 : 410);
      if (body === undefined) return "could not read the body of build B's returning text response";
      expect(JSON.parse(body.toString("utf8")), message).toMatchObject(
        restored
          ? { markdown: expect.stringContaining(document.shows) }
          : { code: "ARTIFACT_DELETED" }
      );
      const capture = await proxiedRequests()
        .then((requests) =>
          matchProxyResponse(textAnswer, requests, { method: "GET", process: "a" })
        )
        .catch((error: unknown) => ({ error }));
      if ("error" in capture) return `could not read the returning text capture: ${capture.error}`;
      const { attribution, request: read } = capture;
      if (attribution === null) {
        return "build B's returning text read had no valid proxy attribution";
      }
      if (read === null) return "the proxy did not record build B's returning text read on A";
      note("returning text read", JSON.stringify({ read, status: textAnswer.status() }));
      return undefined;
    };
    const olderAnswer = await pollReading(
      () => olderEdits.find(({ key, status }) => key === keyB && status > 0),
      expectTimeout
    );
    await checkStorage("after build B's queued edit answered");
    let newerAnswer: KeyedAnswer | undefined;
    if (newer !== undefined && newerContext !== undefined) {
      const context = newerContext;
      const { edits, end, key, page, transport } = newer;
      end();
      await expectPageReconnect(
        document,
        transport,
        "a",
        "a",
        async () => {
          await context.setOffline(false);
          await transport.release();
          await focusReturnedPage(page);
        },
        { serving: ["a"], phase: "returning tab current reconnect" }
      );
      newerAnswer = await pollReading(
        () => edits.find((answer) => answer.key === key && answer.status > 0),
        expectTimeout
      );
    }
    note("returning edits", JSON.stringify({ olderAnswer, newerAnswer }));
    await checkStorage("after the tabs returned");
    const editRefusal = restored ? "409 EARLIER_PAGE_REFUSED" : "410 ARTIFACT_DELETED";
    if (olderAnswer === undefined) {
      missing.push("build B's queued edit did not receive an answer after the cutover");
    } else {
      expect(answered([olderAnswer]), `${builds.b}'s queued edit on return`).toEqual([editRefusal]);
    }
    if (newer !== undefined) {
      if (newerAnswer === undefined) {
        missing.push("build A's queued count-0 edit did not receive an answer after the restore");
      } else {
        expect(answered([newerAnswer]), `${builds.a}'s queued count-0 edit`).toEqual([
          "409 DOCUMENT_DELETED_SINCE_READ",
        ]);
        await expect
          .poll(async () => (await keptWriteOf(newer.page, newer.key))?.state, {
            message: `${builds.a}'s write store keeps the refused edit`,
            timeout: 10_000,
          })
          .toMatchObject({
            refusal: { code: "DOCUMENT_DELETED_SINCE_READ", kind: "api", status: 409 },
            status: "refused",
          });
      }
      await rowsStay(newer.page, document.id, newer.rows, "A's saved rows stay");
    }
    await rowsStay(older, document.id, olderRows, "the saved rows stay");
    await checkStorage("after the saved rows were observed");
    const unread = await checkTextOnReturn();
    if (unread !== undefined) missing.push(unread);
    expectEarlierPage(named);
    if (returnPrediction !== undefined) {
      const missingUpgrade = await checkEarlierRefusal(document.id, returnedAt, {
        phase: "returning tab upgrade",
        ...returnPrediction.reading,
      });
      if (missingUpgrade !== undefined) missing.push(missingUpgrade);
    }
    if (missing.length > 0) unknown(missing.join("; "));
  } finally {
    await olderContext.close();
    await newerContext?.close();
    await restoreProcesses();
    if (restored && generationControl) await setSafeDeleteSwitches("a", {});
    await setDocumentDeleteFlag("a", "off");
    await setHandshake("eager");
  }
}

export async function deleteFlagModes({ browser }: { browser: Browser }): Promise<void> {
  const projectA = "XB";
  const projectB = "XC";
  const [liveA, markedA] = await savedEditDocuments(
    "First project's written documents",
    ["First live document", "First marked document"],
    projectA
  );
  const [liveB, markedB] = await savedEditDocuments(
    "Second project's written documents",
    ["Second live document", "Second marked document"],
    projectB
  );
  if (!liveA || !markedA || !liveB || !markedB) throw new Error("four written documents");
  const context = await splitContext(browser, "a", "a");
  const readStatus = async (id: string) =>
    (
      await context.request.get(new URL(`/api/v1/artifacts/${id}/text`, baseUrl).href, {
        headers: pinnedTo("a"),
      })
    ).status();
  const refused = async (action: "delete" | "restore", id: string, project: string) => {
    const answer = await documentRemovalRequest(onA, id, action);
    const body = await answer.text();
    expect(answer.status, `${action} refused in ${project}: ${body}`).toBe(409);
    expect(body, `${action} refusal names the gated project`).toContain(project);
    expect(body, `${action} refusal names the flag`).toContain("document_delete");
    expect(await readStatus(id), `refused ${action} did not change ${id}`).toBe(
      action === "delete" ? 200 : 410
    );
  };
  try {
    await setDocumentDeleteFlag("a", "on");
    for (const marked of [markedA, markedB]) await deleteWrittenDocument(onA, marked.id);
    await setDocumentDeleteFlag("a", "off");
    for (const [live, marked, project] of [
      [liveA, markedA, projectA],
      [liveB, markedB, projectB],
    ] as const) {
      await refused("delete", live.id, project);
      await refused("restore", marked.id, project);
    }
    await setDocumentDeleteFlag("a", `project:${projectA}`);
    await deleteWrittenDocument(onA, liveA.id);
    expect(await readStatus(liveA.id), "the selected project's delete marked its document").toBe(
      410
    );
    await restoreWrittenDocument(onA, markedA.id);
    expect(await readStatus(markedA.id), "the selected project's restore cleared the mark").toBe(
      200
    );
    await refused("delete", liveB.id, projectB);
    await refused("restore", markedB.id, projectB);
    await setDocumentDeleteFlag("a", "on");
    for (const document of [markedA, liveB]) {
      await deleteWrittenDocument(onA, document.id);
      expect(await readStatus(document.id), "on marks the written document").toBe(410);
    }
    for (const document of [liveA, markedB]) {
      await restoreWrittenDocument(onA, document.id);
      expect(await readStatus(document.id), "on clears the delete mark").toBe(200);
    }
  } finally {
    await context.close();
    await setDocumentDeleteFlag("a", "off");
  }
}

export async function alreadyOpenEditor({ browser }: { browser: Browser }): Promise<void> {
  test.setTimeout(40_000);
  requireEarlierBuild();
  const heading = "Open notes";
  const [document] = await savedEditDocuments("An editor open before the flag changes", [heading]);
  if (document === undefined) throw new Error("one document");
  const context = await splitContext(browser, "b", "a");
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  const typedWhileDeleted = "The old page keeps typing";
  const typed = `Already open ${randomUUID()}`;
  const queued = `Queued by the open page ${randomUUID()}`;
  let refreshes: HeldRequests | undefined;
  try {
    await setDocumentDeleteFlag("a", "off");
    await setHandshake("passthrough");
    if (openFlagControl) await setSafeDeleteSwitches("a", { count_check_open_flag_only: true });
    const named = watchCapability(context);
    const page = await context.newPage();
    const sockets = watchDocumentSockets(page, document.id);
    if (openFlagControl) await installEarlierDocumentSendHold(page, document.id);
    const edits = watchAnswers(page, "POST", editsPath);
    const { end } = await outage(page, `**${editsPath}`, "POST");
    const key = await seedQueuedWrite(page, editsPath, editBatch(queued, undefined));
    await closeDocumentSocketOnOffline(page, document.id);
    await observeKeptEdits(page, document.id);
    const scope = await loadEarlierPage(page, "a", document, named);
    await page.clock.install();
    const initial = await waitForReading(async () => {
      const { doc, live } = await pageSockets(baseUrl, document.id);
      return live.some(({ open }) => open) && doc.some(({ open }) => open)
        ? { doc, live }
        : undefined;
    }, "the page did not start with a live socket and an authenticated document socket");
    await setDocumentDeleteFlag("a", "project:XB");
    await sleep(1_000);
    const afterFlag = await pageSockets(baseUrl, document.id);
    expect(
      socketStates(afterFlag.live),
      "the flag left the same live socket open without reconnecting it"
    ).toEqual(socketStates(initial.live));
    expect(
      socketStates(afterFlag.doc),
      "the flag left the same document socket open without reconnecting it"
    ).toEqual(socketStates(initial.doc));
    if (scope === "readonly" && openFlagControl) {
      const reason =
        "NORESULT: the open-flag control needs a writable original socket to send its edit";
      note("control", reason);
      throw new Error(reason);
    }
    if (openFlagControl) await page.evaluate(() => window.__earlierDocumentSends?.hold());
    const issueKey = document.path.split("/")[2] ?? "";
    const heldWhileDeleted: string[] = [];
    let isDeleted = false;
    refreshes = await holdRequests(
      page,
      "GET",
      new RegExp(
        `^https?://[^/]+/api/v[12]/(?:issues/${issueKey}(?:/artifacts(?:/[^/?]+)?)?|` +
          `artifacts/${document.id}(?:/(?:text|blocks))?)(?:\\?|$)`,
        "u"
      ),
      (request) => {
        const path = new URL(request.url()).pathname;
        if (isDeleted && /^\/api\/v[12]\/artifacts\//u.test(path)) {
          heldWhileDeleted.push(path);
        }
        return true;
      }
    );
    await deleteWrittenDocument(onA, document.id);
    isDeleted = true;
    if (scope === "read-write") await typeAtEnd(page, typedWhileDeleted);
    isDeleted = false;
    await restoreWrittenDocument(onA, document.id);
    note("held document reads while deleted", JSON.stringify(heldWhileDeleted));
    if (openFlagControl) {
      const delivered = await page.evaluate(() => window.__earlierDocumentSends?.release());
      if (delivered === undefined || delivered === 0) {
        const reason =
          "NORESULT: the original socket closed before its held edits could be sent after restore";
        note("control", reason);
        throw new Error(reason);
      }
    }
    const restoredAt = Date.now();
    let rows: StoredEditRow[];
    if (scope === "read-write") {
      await typeAtEnd(page, typed);
      rows = await waitForReading(async () => {
        const saved = (await committedKeptEdits(page)).flatMap((edit) =>
          edit.operation === "add" ? [edit.row] : []
        );
        const text = insertedText(saved);
        return text.includes(typedWhileDeleted) && text.includes(typed) ? saved : undefined;
      }, "the earlier page did not save typing both while deleted and after the restore");
    } else {
      rows = [
        ...(await offlineCountZeroRows(page, document, typedWhileDeleted, scope)),
        ...(await offlineCountZeroRows(page, document, typed, scope)),
      ];
    }
    expectEarlierPage(named);
    if (openFlagControl) {
      const sent = await waitForReading(() => {
        const original = sockets[0];
        if (original === undefined || !authenticatedWritable(original)) return;
        const text = original.sent
          .filter(({ at }) => at >= restoredAt)
          .map(({ frame }) => updateText(frame))
          .join("");
        return text.includes(typed) ? text : undefined;
      }, "the original writable socket sent no decoded update with the text saved after the restore").catch(
        (error: unknown) => {
          const reason = `NORESULT: ${String(error)}`;
          note("control", reason);
          throw new Error(reason, { cause: error });
        }
      );
      note("post-restore send", JSON.stringify({ rows: rows.length, sent }));
    }
    if (openFlagControl) {
      await checkedStoredText(document, "after the restore", (text) => text.includes(typed));
    }
    const missing: string[] = [];
    const clocks = [typedWhileDeleted, typed].flatMap((marker) => {
      const found = savedTextClocks(rows, marker);
      if (found === undefined) {
        missing.push(`the saved rows did not contain item clocks for ${marker}`);
      }
      return found ?? [];
    });
    const checkStorage = async (when: string) => {
      await withStoredDocument(document.id, (doc) => {
        const text = documentText(doc);
        expect(text, "the queued write is not stored").not.toContain(queued);
        expect(text, "no update of the page is stored").not.toContain(typed);
        expect(text, "no update of the page is stored").not.toContain(typedWhileDeleted);
        expect(clocksIn(doc, clocks), "no update of the page is stored").toEqual([]);
        const inPostgres = updateMembership(doc);
        expect(
          rows.filter((row) => inPostgres(Uint8Array.from(row.update))),
          "no update of the page is stored"
        ).toEqual([]);
        if (text === "") {
          missing.push(`doc_updates returned no document text ${when}`);
        } else {
          expect(text, `doc_updates holds only the original document ${when}`).toBe(
            `${heading}\n${document.shows}`
          );
        }
      }).catch((error: unknown) => {
        if (!(error instanceof Error) || !error.message.startsWith("UNKNOWN: ")) throw error;
        missing.push(`${error.message.slice("UNKNOWN: ".length)} ${when}`);
      });
    };
    await checkStorage("after the restore");
    const missingOpenSockets = await checkNoLifecycleCloses(document.id);
    if (missingOpenSockets !== undefined) missing.push(missingOpenSockets);
    await rowsStay(page, document.id, rows, "the saved rows stay while still open");
    if (missing.length > 0) unknown(missing.join("; "));

    await context.setOffline(true);
    note("held editor refreshes", String(refreshes.count()));
    await refreshes.release();
    refreshes = undefined;
    await ageEarlierPageReads(page);
    const returnedAt = Date.now();
    end();
    await context.setOffline(false);
    await focusReturnedPage(page);
    const [answer, missingUpgrade] = await Promise.all([
      pollReading(() => edits.find((entry) => entry.key === key && entry.status > 0), 14_000),
      checkEarlierRefusal(document.id, returnedAt),
    ]);
    if (missingUpgrade !== undefined) missing.push(missingUpgrade);
    if (answer === undefined) {
      missing.push("the already-open page's queued edit did not receive an answer on return");
    } else {
      expect(answered([answer]), "the already-open page's queued edit on return").toEqual([
        "409 EARLIER_PAGE_REFUSED",
      ]);
    }
    const missingReturnedSockets = await checkNoLifecycleCloses(document.id);
    if (missingReturnedSockets !== undefined) missing.push(missingReturnedSockets);
    await rowsStay(page, document.id, rows, "the saved rows stay after the page returns");
    await checkStorage("after the page returned");
    expectEarlierPage(named);
    if (missing.length > 0) unknown(missing.join("; "));
  } finally {
    try {
      await refreshes?.release();
    } finally {
      await context.close();
      if (openFlagControl) await setSafeDeleteSwitches("a", {});
      await setDocumentDeleteFlag("a", "off");
      await setHandshake("eager");
    }
  }
}

export async function restoredReturningTab({ browser }: { browser: Browser }): Promise<void> {
  await returningTab(browser, true);
}

export async function deletedReturningTab({ browser }: { browser: Browser }): Promise<void> {
  await returningTab(browser, false);
}

export async function countZeroEditor({ browser }: { browser: Browser }): Promise<void> {
  test.setTimeout(40_000);
  requireEarlierBuild();
  const [document] = await savedEditDocuments("A document never deleted", ["Count zero notes"]);
  if (document === undefined) throw new Error("one document");
  const context = await splitContext(browser, "b", "a");
  const named = watchCapability(context);
  try {
    await setDocumentDeleteFlag("a", "on");
    const page = await context.newPage();
    const expectedScope = await loadEarlierPage(page, "a", document, named, {
      phase: "count-zero page",
      scopeAssertion: "the page gets its expected scope",
    });
    const typed = `Typed at count 0 ${randomUUID().slice(0, 8)}`;
    switch (expectedScope) {
      case "read-write":
        await typeAtEnd(page, typed);
        await expect
          .poll(() => storedText(document.id), {
            message: `doc_updates holds what ${builds.b}'s page typed`,
            timeout: expectTimeout,
          })
          .toContain(typed);
        break;
      case "readonly":
        await expectTypingRefused(page, document, typed);
        break;
    }
    expectEarlierPage(named);
  } finally {
    await context.close();
    await setDocumentDeleteFlag("a", "off");
  }
}

export async function otherCallers({ browser }: { browser: Browser }): Promise<void> {
  test.setTimeout(40_000);
  const heading = "Restored notes";
  const [document] = await savedEditDocuments("A restored document", [heading]);
  if (document === undefined) throw new Error("one document");
  const editsPath = `/api/v1/artifacts/${document.id}/edits`;
  const written = {
    pageAt0: `Page at count 0 ${randomUUID()}`,
    pageAt1: `Page at count 1 ${randomUUID().slice(0, 8)}`,
    requestAt0: `Request at count 0 ${randomUUID()}`,
    requestAt1: `Request at count 1 ${randomUUID()}`,
  };
  const context = await splitContext(browser, "a", "a");
  try {
    await letBuildAServeAlone();
    await setDocumentDeleteFlag("a", "on");
    await deleteWrittenDocument(onA, document.id);
    await restoreWrittenDocument(onA, document.id);
    const page = await context.newPage();
    const pageEdits = await watchRoutedAnswers(page, "POST", editsPath);
    const held = await outage(page, `**${editsPath}`, "POST");
    const key = await seedQueuedWrite(page, editsPath, editBatch(written.pageAt0, 0));
    const { scope, inputs } = await openCurrentPage(
      page,
      document,
      ["a"],
      undefined,
      "other callers count 1",
      "the Other callers socket gets its expected scope"
    );
    expect(
      scope,
      `build A's page must write while A serves alone (computed ${scope} from ${inputs})`
    ).toBe("read-write");
    await typeAtEnd(page, written.pageAt1);
    await expect
      .poll(() => storedText(document.id), {
        message: `doc_updates holds what ${builds.a}'s page typed at count 1`,
        timeout: 14_000,
      })
      .toContain(written.pageAt1);
    held.end();
    const pageAnswer = pollReading(
      () => pageEdits.find((answer) => answer.key === key && answer.status > 0),
      14_000
    );

    const asAlice = {
      ...(await userHeaders("alice", "a")),
      ...pinnedTo("a"),
      "Content-Type": "application/json",
    };
    const requested: string[] = [];
    for (const [text, count] of [
      [written.requestAt1, 1],
      [written.requestAt0, 0],
    ] as const) {
      const answer = await fetch(new URL(editsPath, baseUrl), {
        body: JSON.stringify(editBatch(text, count)),
        headers: asAlice,
        method: "POST",
      });
      const body = (await answer.json().catch(() => ({}))) as { readonly code?: string };
      requested.push(answered([{ code: body.code, status: answer.status }])[0] ?? "");
    }
    const answer = await pageAnswer;
    if (answer === undefined)
      throw new Error("build A's queued count-0 edit did not receive an answer");
    expect(answered([answer]), `${builds.a}'s queued edit made at count 0`).toEqual([
      "409 DOCUMENT_DELETED_SINCE_READ",
    ]);
    await expect
      .poll(async () => (await keptWriteOf(page, key))?.state.status, {
        message: "the page keeps its refused edit",
        timeout: 10_000,
      })
      .toBe("refused");
    expect(requested, "the request with no page build at count 1, then at count 0").toEqual([
      "200 (no code)",
      "409 DOCUMENT_DELETED_SINCE_READ",
    ]);
    const stored = await checkedStoredText(document, "after both HTTP paths answered");
    expect(stored, "doc_updates holds the request's edit at count 1").toContain(written.requestAt1);
    expect(stored, "doc_updates holds the page's edit at count 0").not.toContain(written.pageAt0);
    expect(stored, "doc_updates holds the request's edit at count 0").not.toContain(
      written.requestAt0
    );
    const expected = `${heading}\n${document.shows} ${written.requestAt1}`;
    expect(stored, "doc_updates holds only the original text and the admitted count-1 edits").toBe(
      `${expected}\n${written.pageAt1}`
    );
  } finally {
    await context.close();
    await restoreProcesses();
    await setDocumentDeleteFlag("a", "off");
  }
}

export async function unknownEventType({ browser }: { browser: Browser }): Promise<void> {
  const onA = { process: "a" } as const;
  await createProject({ key: "XU", name: "Cross build events" }, onA);
  const issue = await createIssue(
    { project: "XU", spec: "# Events\n\nThe spec.\n", title: "An event of a type no build knows" },
    onA
  );
  const type = "safe_delete.unknown_type_probe";
  const eventId = await seedUnknownIssueEvent(issue.key, type, {
    note: "Seeded as a later build's row.",
  });
  const state = (await getMyState("alice"))[issue.key];
  await putIssueState(
    issue.key,
    { dismissed: [`pinned_items:event:${eventId}`], seq: (state?.seq ?? 0) + 1 },
    { login: "alice", process: "a" }
  );
  const typeErrors: string[] = [];
  const watchErrors = (page: Page) => {
    page.on("pageerror", (error) => {
      if (/TypeError/u.test(`${error.name} ${error.message}`)) typeErrors.push(error.message);
    });
    page.on("console", (message) => {
      if (message.type() === "error" && /TypeError/u.test(message.text())) {
        typeErrors.push(message.text());
      }
    });
  };
  const named = (region: Locator) => region.getByText(type, { exact: false });

  const today = await splitContext(browser, "a", "a");
  try {
    const page = await today.newPage();
    watchErrors(page);
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(
      page.getByRole("tab", { exact: true, name: "Activity", selected: true })
    ).toBeVisible();
    const activity = page.getByRole("list", { name: "Issue activity" });
    await expect(activity.or(failedRegion(page)).first()).toBeVisible();
    await expect(named(activity), "a readable line that names the type, in Activity").toBeVisible();
    await page.getByRole("tab", { exact: true, name: "Pinned" }).click();
    const pin = page
      .locator("article")
      .filter({ has: page.getByRole("button", { name: "Unpin" }) })
      .filter({ hasText: type });
    await expect(pin, "a readable line that names the type, in the margin's Pinned").toBeVisible();
    await expect(failedRegion(page), "today's issue page").toHaveCount(0);
  } finally {
    await today.close();
  }

  const outline = await splitContext(browser, "a", "a");
  try {
    await withIssuePage(outline, "alice");
    const page = await outline.newPage();
    watchErrors(page);
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(issuePage(page), "History is in the issue outline").toBeVisible();
    const history = page.getByRole("list", { name: "Issue activity" });
    await expect(history.or(failedRegion(page)).first()).toBeVisible();
    await expect(named(history), "a readable line that names the type, in History").toBeVisible();
    await expect(
      named(page.locator(`[data-pin="event:${eventId}"]`)),
      "a readable line that names the type, in the Pinned panel"
    ).toBeVisible();
    await expect(failedRegion(page), "the new issue page").toHaveCount(0);
  } finally {
    await outline.close();
  }
  expect(typeErrors, "TypeErrors the pages raised").toEqual([]);
}
