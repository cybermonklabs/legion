import { Y } from "@legion/proof-editor/sync-wire";
import { baseUrl } from "./api";
import {
  checkEarlierRefusal,
  checkedStoredText,
  closeDocumentSocketOnOffline,
  expectEarlierPage,
  focusReturnedPage,
  loadEarlierPage,
  onA,
  openParagraphWriter,
  replaySwitches,
  requireEarlierBuild,
  requireV44ReplayControl,
  restoreReplayControl,
  setHandshake,
  typedRows,
  waitForReading,
  watchCapability,
  witnessOldReplay,
} from "./cross-build-document-admission";
import { originalEditor } from "./cross-build-earlier-page";
import {
  capableSocket,
  checkedStoredDocument,
  note,
  pinContext,
  predictDocumentScope,
  savedEditDocuments,
  splitContext,
  syncedProbe,
  unknown,
} from "./cross-build-test-helpers";
import type { ClientClockRange } from "./document-frames";
import { insertedText, rowsStay, type SavedEditDocument, savedTextClocks } from "./kept-edits";
import { restoreProcesses, startProcess, stopProcess } from "./process-control";
import { documentSockets, socketStates } from "./proxy-client";
import {
  deleteWrittenDocument,
  newestVersionMarkdown,
  restoreWrittenDocument,
  setDocumentDeleteFlag,
  setSafeDeleteSwitches,
} from "./safe-delete";
import { requireStageTyping } from "./schema-admission";
import { type Browser, expect, test } from "./test";
import { updateOf, watchDocumentSockets } from "./witness/doc-wire";
import { clocksIn, documentText } from "./witness/shadow";

async function expectNoStoredTextB(
  document: SavedEditDocument,
  expected: string,
  clocks: readonly ClientClockRange[],
  when: string
): Promise<string> {
  return checkedStoredDocument(document, when, (stored, text) => {
    expect(clocksIn(stored, clocks), "text B is not in doc_updates").toEqual([]);
    expect(text, "text B is not in doc_updates").toBe(expected);
    return text;
  });
}

export async function threeTexts({ browser }: { browser: Browser }): Promise<void> {
  test.setTimeout(40_000);
  requireEarlierBuild();
  if (restoreReplayControl) requireV44ReplayControl();
  const heading = "Three texts";
  const [document] = await savedEditDocuments("Three texts across a restore", [heading]);
  if (document === undefined) throw new Error("one document");
  const versionedA = document.shows;
  const unsettledA = "Alpha stored before the delete";
  const versionedMarkdown = `# ${heading}\n\n${versionedA}`;
  const settledMarkdown = `${versionedMarkdown}\n\n${unsettledA}`;
  const textB = "Bravo typed only offline";
  const textC = "Charlie typed after the restore";
  const storedA = `${heading}\n${versionedA}\n${unsettledA}`;
  const storedAC = `${storedA}\n${textC}`;
  const newer = await splitContext(browser, "a", "a");
  const earlier = await splitContext(browser, "b", "b");
  let closeWriter: (() => Promise<void>) | undefined;
  try {
    await stopProcess("a");
    await setHandshake("passthrough");
    const named = watchCapability(earlier);
    const offline = await earlier.newPage();
    const sockets = watchDocumentSockets(offline, document.id);
    await closeDocumentSocketOnOffline(offline, document.id);
    const earlierScope = await loadEarlierPage(offline, "b", document, named, {
      phase: "three texts offline page",
      liveBuilds: ["b"],
    });
    requireStageTyping(earlierScope, "staging text B while build B serves alone");
    const sameEditor = await originalEditor(offline);
    await earlier.setOffline(true);
    const rows = await typedRows(offline, document.id, textB);
    const counts = rows.map((row) => ("deletes" in row ? (row.deletes ?? 0) : 0));
    if (counts.some((count) => count !== 0)) unknown(`text B was not saved at count 0: ${counts}`);
    const textBClocks = savedTextClocks(rows, textB);
    if (textBClocks === undefined) {
      unknown("the saved rows did not contain the offline text's item clocks");
    }
    note("text B saved offline", JSON.stringify({ counts, text: insertedText(rows) }));

    await stopProcess("b");
    await startProcess("a", { settleDelayMs: 8_000 });
    await setDocumentDeleteFlag("a", "on");
    await pinContext(earlier, "b", "a");
    if (restoreReplayControl) await setSafeDeleteSwitches("a", replaySwitches);
    closeWriter = await openParagraphWriter(newer, document, unsettledA, "first");
    await expect
      .poll(() => checkedStoredText(document, "before the delete"), {
        message: "the unsettled part of text A is in doc_updates before the delete",
      })
      .toContain(unsettledA);
    const before = await newestVersionMarkdown(document.id);
    if (!before.includes(versionedA) || before.includes(unsettledA)) {
      unknown("before delete, the newest version did not hold just the versioned part of text A");
    }
    expect(before, "before the delete, the version contains only text A as written").toBe(
      versionedMarkdown
    );
    await expectNoStoredTextB(document, storedA, textBClocks, "while B was offline");
    const openBeforeDelete = await waitForReading(async () => {
      const open = (await documentSockets(baseUrl, document.id)).filter((socket) => socket.open);
      return open.length > 0 ? open : undefined;
    }, "the proxy recorded no open document socket before the delete");
    const openIds = openBeforeDelete.map(({ id }) => id);
    note("open document sockets before delete", JSON.stringify(openIds));
    await deleteWrittenDocument(onA, document.id);
    await closeWriter();
    closeWriter = undefined;
    const beforeRestore = await waitForReading(async () => {
      const sockets = await documentSockets(baseUrl, document.id);
      const lost = openIds.filter((id) => !sockets.some((socket) => socket.id === id));
      return lost.length > 0 || sockets.every((socket) => !socket.open)
        ? { lost, sockets }
        : undefined;
    }, "a document socket was still open before the restore");
    if (beforeRestore.lost.length > 0) {
      unknown("the proxy lost its pre-delete document socket records before the restore");
    }
    note(
      "closed document sockets before restore",
      JSON.stringify(socketStates(beforeRestore.sockets))
    );
    const unsettled = await newestVersionMarkdown(document.id);
    if (unsettled.includes(unsettledA)) {
      unknown("text A was already settled before the restore");
    }
    if (unsettled === "")
      unknown("the newest version returned no document text before the restore");
    expect(unsettled, "before the restore, the version contains only text A as written").toBe(
      versionedMarkdown
    );
    await restoreWrittenDocument(onA, document.id);
    await expect
      .poll(() => newestVersionMarkdown(document.id), {
        message: "text A is in the newest version",
        timeout: 14_000,
      })
      .toContain(unsettledA);
    const settled = await newestVersionMarkdown(document.id);
    expect(settled, "the versioned part of text A still holds").toContain(versionedA);
    expect(settled, "the version settled by the restore contains only text A").toBe(
      settledMarkdown
    );

    await sameEditor();
    const returnPrediction = await predictDocumentScope("b", "a", document, ["a"]);
    if (restoreReplayControl && returnPrediction.scope === "readonly") {
      const reason = `NORESULT: text B cannot replay on a read-only socket for ${returnPrediction.inputs}`;
      note("control", reason);
      throw new Error(reason);
    }
    const returnedAt = Date.now();
    await earlier.setOffline(false);
    await focusReturnedPage(offline);
    if (restoreReplayControl) {
      await witnessOldReplay(sockets, returnedAt, ({ sent }) => {
        const updates = sent.flatMap(({ frame }) => {
          const update = updateOf(frame);
          return update === undefined ? [] : [update];
        });
        if (updates.length === 0) return;
        const replayed = insertedText([{ update: [...Y.mergeUpdates(updates)] }]);
        return replayed.includes(textB) ? replayed : undefined;
      }).catch((error: unknown) => {
        throw new Error(`NORESULT: ${String(error)}`, { cause: error });
      });
      await sameEditor();
      expectEarlierPage(named);
      await checkedStoredText(document, "after the replay", (text) => text.includes(textB));
      await expectNoStoredTextB(document, storedA, textBClocks, "after the replay");
    } else {
      const missing = await checkEarlierRefusal(document.id, returnedAt, {
        phase: "three texts earlier return",
        ...returnPrediction.reading,
      });
      if (missing !== undefined) unknown(missing);
    }
    expectEarlierPage(named);
    await rowsStay(offline, document.id, rows, "text B stays in the earlier page's saved rows");

    closeWriter = await openParagraphWriter(newer, document, textC, "restored");
    await expect
      .poll(() => checkedStoredText(document, "after the restore"), {
        message: "text C is in doc_updates",
      })
      .toContain(textC);
    await closeWriter();
    closeWriter = undefined;
    const stored = await expectNoStoredTextB(
      document,
      storedAC,
      textBClocks,
      "after text C was stored"
    );
    for (const text of [versionedA, unsettledA, textC]) {
      expect(stored, "A and C are in doc_updates").toContain(text);
    }
    await expect
      .poll(() => newestVersionMarkdown(document.id), {
        message: "text C is in the newest version after its tab closes",
        timeout: 14_000,
      })
      .toContain(textC);
    const version = await newestVersionMarkdown(document.id);
    expect(version, "text B is not in the newest version").not.toContain(textB);
    expect(version, "text B is not in the newest version").toBe(`${settledMarkdown}\n\n${textC}`);
    for (const text of [versionedA, unsettledA, textC]) {
      expect(version, "A and C are in the newest version").toContain(text);
    }
    await rowsStay(offline, document.id, rows, "text B stays in IndexedDB after C is stored");
    await offline.close();
    await stopProcess("a");
    await startProcess("a");
    const roomPrediction = await predictDocumentScope("a", "a", document, ["a"]);
    const room = await syncedProbe(browser, "a", document.id, {
      ...capableSocket,
      delete_count: "1",
      schema_version: String(roomPrediction.reading.page.version),
      schema_creatable: String(roomPrediction.reading.page.creatable),
    });
    const loaded = new Y.Doc();
    try {
      const observed = { kind: "authenticated", scope: room.scope() };
      note(
        "socket-schema",
        JSON.stringify({
          phase: "three texts reloaded room",
          document: document.id,
          ...roomPrediction.reading,
          expected: roomPrediction.scope,
          observed,
        })
      );
      expect(
        observed.scope,
        `the reloaded room socket gets its expected scope for ${roomPrediction.inputs}`
      ).toBe(roomPrediction.scope);
      Y.applyUpdate(loaded, room.state());
      const text = documentText(loaded);
      for (const marker of [versionedA, unsettledA, textC]) {
        expect(text, "A and C are in the room loaded from Postgres").toContain(marker);
      }
      expect(
        clocksIn(loaded, textBClocks),
        "text B is not in the room loaded from Postgres"
      ).toEqual([]);
      expect(text, "text B is not in the room loaded from Postgres").toBe(storedAC);
    } finally {
      loaded.destroy();
      await room.close();
    }
  } finally {
    await closeWriter?.();
    await earlier.close();
    await newer.close();
    await restoreProcesses();
    if (restoreReplayControl) await setSafeDeleteSwitches("a", {});
    await setDocumentDeleteFlag("a", "off");
    await setHandshake("eager");
  }
}
