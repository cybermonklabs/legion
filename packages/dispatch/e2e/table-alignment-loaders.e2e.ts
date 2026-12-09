/** @stack real two authenticated editors, their document sockets and the Markdown and numbered
 *  versions stored by a local Dispatch and PostgreSQL */
import { readFileSync } from "node:fs";
import { Y } from "@legion/proof-editor/sync-wire";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import type {} from "../web/src/features/doc/editor";
import { latestVersion } from "./api";
import { documentViewport, openDocument, savedDocument, spec } from "./document-pages";
import { documentEditor, placeCaret } from "./editor";
import { settledState } from "./settled";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";
import { syncMessage } from "./visual-guard";

// The display-only corpus keeps the short row that Go's Markdown reader would pad on seed.
const SHORT = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus-display/table-short-row-then-full-table.md",
    import.meta.url
  ),
  "utf8"
);
const PARAGRAPHS = fixture("paragraphs").markdown;
const MARKDOWN = [PARAGRAPHS, fixture("table").markdown, SHORT].join("\n\n");
const WORD = "word";
const QUIET_MS = 1_000;
const SYNC_STEP_2 = 1;
const SYNC_UPDATE = 2;
const TABLE_TEXT = [
  [
    ["Left", "Center", "Right"],
    ["a", "b", "c"],
  ],
  [
    ["Plain", "Also plain"],
    ["1", "2"],
  ],
  [["h1", "h2", "h3"], ["a", "b", "c"], ["x"], ["d", "e", "f"]],
  [
    ["p", "q"],
    ["1", "2"],
    ["3", "4"],
    ["5", "6"],
  ],
];

type Person = "alice" | "bob";
type RawAlignment = { present: false } | { present: true; value: unknown };
interface UpdateChange {
  kind: "no change" | "alignment only" | "other change";
  alignmentChanged: boolean;
}
interface Frame {
  person: Person;
  direction: "sent" | "received";
  socket: string;
  at: number;
  base64: string;
  sync?: { document: string; subtype: number };
  change?: UpdateChange;
  error?: string;
}

/** The raw attribute of every cell, preserving the distinction between absent and null. */
function rawAlignments(doc: Y.Doc): RawAlignment[][][] {
  const elements = (parent: Y.XmlFragment) =>
    parent.toArray().filter((child): child is Y.XmlElement => child instanceof Y.XmlElement);
  return elements(doc.getXmlFragment("prosemirror"))
    .filter((block) => block.nodeName === "table")
    .map((table) =>
      elements(table).map((row) =>
        elements(row).map((cell): RawAlignment => {
          if (!cell.hasAttribute("alignment")) return { present: false };
          return { present: true, value: cell.getAttribute("alignment") };
        })
      )
    );
}

/** Judge a sync update or step-2 reply against a copy, never by its byte length. Yjs records an
 *  attribute change by its key, and a text or children change by null; a newly inserted cell
 *  changes its parent's children, so loading a whole table is not an alignment-only write. */
function classifyUpdate(shadow: Y.Doc, update: Uint8Array): UpdateChange {
  const copy = new Y.Doc();
  try {
    Y.applyUpdate(copy, Y.encodeStateAsUpdate(shadow));
    const before = JSON.stringify(rawAlignments(copy));
    let changed = false;
    let onlyAlignment = true;
    let touchedAlignment = false;
    copy.on("afterTransaction", (transaction: Y.Transaction) => {
      for (const [type, keys] of transaction.changed) {
        changed = true;
        const cell =
          type instanceof Y.XmlElement &&
          (type.nodeName === "table_cell" || type.nodeName === "table_header");
        if (cell && keys.has("alignment")) touchedAlignment = true;
        if (!cell || [...keys].some((key) => key !== "alignment")) onlyAlignment = false;
      }
    });
    Y.applyUpdate(copy, update);
    if (copy.store.pendingStructs !== null || copy.store.pendingDs !== null) {
      throw new Error("the sync update has dependencies missing from the observed document");
    }
    return {
      alignmentChanged: touchedAlignment || before !== JSON.stringify(rawAlignments(copy)),
      kind: !changed ? "no change" : onlyAlignment ? "alignment only" : "other change",
    };
  } finally {
    copy.destroy();
  }
}

function watchFrames(documentId: string) {
  const frames: Frame[] = [];
  // One observation copy per page: what that page's editor has been sent and has sent. A page's
  // frame is judged against its own copy, since Playwright reports the two pages' frames in the
  // order their events reach this process, so a page's own send can arrive after the other page
  // received it. bobServer follows only what the server sent bob, for the raw attributes and the
  // state vector. No copy writes to a page or to the server.
  const bobServer = new Y.Doc();
  const shadows: Record<Person, Y.Doc> = { alice: new Y.Doc(), bob: new Y.Doc() };
  let lastSyncAt = 0;
  const watch = (page: Page, person: Person) => {
    page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      const record = (direction: Frame["direction"], payload: string | Buffer) => {
        const bytes = typeof payload === "string" ? Buffer.from(payload) : payload;
        const frame: Frame = {
          at: Date.now(),
          base64: bytes.toString("base64"),
          direction,
          person,
          socket: socket.url(),
        };
        frames.push(frame);
        try {
          const message = syncMessage(bytes);
          // Awareness, authentication and acknowledgements are not Yjs sync messages.
          if (message === undefined) return;
          lastSyncAt = frame.at;
          frame.sync = { document: message.document, subtype: message.subtype };
          if (message.document !== documentId) {
            throw new Error(`a sync frame names another document: ${message.document}`);
          }
          if (message.subtype !== SYNC_STEP_2 && message.subtype !== SYNC_UPDATE) return;
          const shadow = shadows[person];
          if (direction === "sent") {
            frame.change = classifyUpdate(shadow, message.payload);
          } else if (person === "bob") {
            Y.applyUpdate(bobServer, message.payload);
          }
          Y.applyUpdate(shadow, message.payload);
        } catch (error) {
          frame.error = String(error);
        }
      };
      socket.on("framesent", ({ payload }) => record("sent", payload));
      socket.on("framereceived", ({ payload }) => record("received", payload));
    });
  };
  return {
    bobServer,
    frames,
    watch,
    async quiet(): Promise<number> {
      let version = -1;
      let stableSince = Date.now();
      await expect
        .poll(
          async () => {
            const now = await latestVersion(documentId);
            if (now !== version) {
              version = now;
              stableSince = Date.now();
            }
            return Date.now() - Math.max(stableSince, lastSyncAt) >= QUIET_MS;
          },
          {
            intervals: [100],
            message: "document sync frames and the stored version never settled",
            timeout: 15_000,
          }
        )
        .toBe(true);
      expect(
        frames.filter((frame) => frame.error !== undefined),
        "unreadable frames"
      ).toEqual([]);
      return version;
    },
    destroy() {
      for (const doc of [bobServer, shadows.alice, shadows.bob]) doc.destroy();
    },
  };
}

/** Read the editor's decoded attributes, not CSS's visual fallback for an unset alignment. */
function decodedTables(page: Page) {
  return documentEditor(page).evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined)
      throw new Error("the browser check has no handle for the live editor");
    const tables: { alignment: unknown; text: string }[][][] = [];
    handle.view.state.doc.descendants((node) => {
      if (node.type.spec.tableRole !== "table") return;
      const rows: { alignment: unknown; text: string }[][] = [];
      node.forEach((row) => {
        const cells: { alignment: unknown; text: string }[] = [];
        row.forEach((cell) => {
          cells.push({ alignment: cell.attrs.alignment, text: cell.textContent });
        });
        rows.push(cells);
      });
      tables.push(rows);
      return false;
    });
    return tables;
  });
}

function changingFrames(frames: readonly Frame[]) {
  return frames.filter((frame) => frame.change !== undefined && frame.change.kind !== "no change");
}

// SLOW(>=2s): two authenticated pages load different ways, wait for socket and stored-version
// quiet intervals, click without editing, then type, save, Undo and Redo across both pages.
test("Markdown and Yjs table loaders agree; clicks write nothing and typing preserves alignment", async ({
  browser,
}, testInfo) => {
  const document = await spec.seed(PARAGRAPHS);
  const aliceContext = await asUser(browser, "alice", { viewport: documentViewport });
  const wire = watchFrames(document.id);
  try {
    const bobContext = await asUser(browser, "bob", { viewport: documentViewport });
    try {
      const alice = await aliceContext.newPage();
      const bob = await bobContext.newPage();
      for (const [person, page] of [
        ["alice", alice],
        ["bob", bob],
      ] as const) {
        await page.addInitScript(() => {
          window.__dispatchEditorHandles = new WeakMap();
        });
        wire.watch(page, person);
      }
      // No supported shared-document page loads through setMarkdown. The init-script map reaches
      // that real loader on alice's live handle; bob's page stays on its normal Yjs loader.
      await openDocument(bob, document, "Second paragraph.");
      await expect(documentEditor(bob).locator("table"), "bob's seed has tables").toHaveCount(0);
      await openDocument(alice, document, "Second paragraph.");
      for (const page of [alice, bob]) {
        await settledState("the live document editor", [["drawn", documentEditor(page)]]);
        await expect
          .poll(() =>
            documentEditor(page).evaluate(
              (dom) => window.__dispatchEditorHandles?.has(dom) === true
            )
          )
          .toBe(true);
      }
      const loadStart = wire.frames.length;
      await documentEditor(alice).evaluate((dom, markdown) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        if (handle === undefined) throw new Error("alice's live editor has no test handle");
        handle.setMarkdown(markdown);
      }, MARKDOWN);
      for (const page of [alice, bob]) {
        await expect(documentEditor(page).locator("table")).toHaveCount(TABLE_TEXT.length);
        await expect
          .poll(async () =>
            (await decodedTables(page)).map((rows) =>
              rows.map((cells) => cells.map((cell) => cell.text))
            )
          )
          .toEqual(TABLE_TEXT);
      }
      const version = await wire.quiet();
      const decoded = { alice: await decodedTables(alice), bob: await decodedTables(bob) };
      const raw = rawAlignments(wire.bobServer);
      await testInfo.attach("table-loader-state", {
        body: JSON.stringify(
          {
            loaders: { alice: "setMarkdown on the live editor handle", bob: "Yjs" },
            decoded,
            rawUnsetCellAlignments: raw.slice(1),
            stateVector: Buffer.from(Y.encodeStateVector(wire.bobServer)).toString("base64"),
            version,
          },
          null,
          2
        ),
        contentType: "application/json",
      });
      // Evidence for a reader of the report, compared with nothing.
      await testInfo.attach("alice-unaligned-table", {
        body: await documentEditor(alice).locator("table").nth(1).screenshot(),
        contentType: "image/png",
      });
      // Soft, so a build whose readers disagree still fails here but goes on through the clicks
      // and the typing, and its frame log shows the alignment write the disagreement causes.
      expect
        .soft(decoded.bob, "the loaders decode different cells or alignments")
        .toEqual(decoded.alice);
      expect(raw.map((rows) => rows.map((cells) => cells.length))).toEqual(
        TABLE_TEXT.map((rows) => rows.map((cells) => cells.length))
      );
      for (const tables of Object.values(decoded)) {
        expect(tables[0].map((row) => row.map((cell) => cell.alignment))).toEqual([
          ["left", "center", "right"],
          ["left", "center", "right"],
        ]);
        for (const cell of tables.slice(1).flat(2)) {
          expect
            .soft([null, "none"], "an unset column acquired an alignment")
            .toContain(cell.alignment);
        }
      }
      for (const alignment of raw.slice(1).flat(2)) {
        if (alignment.present) expect([null, "none"]).toContain(alignment.value);
      }
      expect(
        changingFrames(wire.frames.slice(loadStart)).some((frame) => frame.person === "alice"),
        "the setMarkdown load sent no document change"
      ).toBe(true);

      const header = (page: Page) =>
        documentEditor(page).locator("table").nth(1).locator("th").first();
      for (const page of [alice, bob]) {
        const clickStart = wire.frames.length;
        await header(page).click();
        expect(await wire.quiet(), "a click advanced the stored version").toBe(version);
        expect(changingFrames(wire.frames.slice(clickStart)), "a click wrote the document").toEqual(
          []
        );
      }
      // A peer's cursor label is an awareness decoration drawn inside the cell; the editor's own
      // node holds only the document text.
      const headerText = async (page: Page) => (await decodedTables(page))[1]?.[0]?.[0]?.text;
      await expect.poll(() => headerText(bob)).toBe("Plain");
      await placeCaret(bob, "after", "Plain", header(bob));
      const typingStart = wire.frames.length;
      await bob.keyboard.type(WORD);
      for (const page of [alice, bob]) {
        await expect.poll(() => headerText(page)).toBe(`Plain${WORD}`);
      }
      await expect
        .poll(() => savedDocument(bob, document), { timeout: 10_000 })
        .toContain(`| Plain${WORD} | Also plain |\n| --- | --- |`);
      await wire.quiet();
      const typingFrames = wire.frames.slice(typingStart);
      expect(
        changingFrames(typingFrames).filter((frame) => frame.person === "bob"),
        "bob's typing sent no document change"
      ).not.toEqual([]);
      expect(
        typingFrames.filter((frame) => frame.change?.alignmentChanged),
        "typing changed a cell alignment"
      ).toEqual([]);
      expect(
        await savedDocument(bob, document),
        "the explicit columns lost their alignments"
      ).toContain("| Left | Center | Right |\n| :--- | :---: | ---: |");

      // This spec's history is shared Undo, independent of the alignment and click assertions.
      await bob.keyboard.press("ControlOrMeta+z");
      for (const page of [alice, bob]) {
        await expect.poll(() => headerText(page)).toBe("Plain");
      }
      await bob.keyboard.press("ControlOrMeta+Shift+z");
      for (const page of [alice, bob]) {
        await expect.poll(() => headerText(page)).toBe(`Plain${WORD}`);
      }
      await wire.quiet();
      expect(
        wire.frames.slice(loadStart).filter((frame) => frame.change?.kind === "alignment only"),
        "a page sent an alignment-only correction after the Markdown load"
      ).toEqual([]);
    } finally {
      await bobContext.close();
    }
  } finally {
    await aliceContext.close();
    const sentChanges: Record<
      string,
      Record<string, { alignmentChanged: number; count: number }>
    > = {};
    for (const { change, person } of wire.frames) {
      if (change === undefined) continue;
      const byPerson = sentChanges[change.kind] ?? {};
      const counts = byPerson[person] ?? { alignmentChanged: 0, count: 0 };
      counts.count += 1;
      if (change.alignmentChanged) counts.alignmentChanged += 1;
      byPerson[person] = counts;
      sentChanges[change.kind] = byPerson;
    }
    await testInfo.attach("sent-document-changes", {
      body: JSON.stringify(sentChanges),
      contentType: "application/json",
    });
    await testInfo.attach("document-socket-frames", {
      body: JSON.stringify(wire.frames, null, 2),
      contentType: "application/json",
    });
    wire.destroy();
  }
});
