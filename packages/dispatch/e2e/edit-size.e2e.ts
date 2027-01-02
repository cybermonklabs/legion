/** @stack real a document refuses a browser's edit, for its size or for its content, tells the reader, retains the edit and saves a later one on the Spec and Verification tabs */
import { getArtifactText } from "./api";
import { lastSocket, refusalCloses } from "./document-checks";
import { carriesClocks } from "./document-frames";
import {
  expectKeptPaste,
  expectRefusedOnce,
  LAST_PARAGRAPH,
  openSizeDocument,
  PASTE,
  pasteText,
  SAVED_TEN,
  SIZE_WARNING,
  seedSizeDocument,
  seedTabDocument,
  settledSizeSocket,
  sizeWarning,
} from "./edit-size";
import {
  deleteEditorText,
  documentEditor,
  insertRefusedList,
  installEditorHandles,
  placeCaretAtEnd,
} from "./editor";
import { pendingEditRows } from "./kept-edits";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const tab of ["spec", "verification"] as const) {
  // SLOW(>=2s): the real editor reconnects after a refused paste and reloads its later saved edit.
  test(`edit size: ${tab} keeps the paste and its warning through recovery until a later edit saves`, async ({
    browser,
  }) => {
    const document = await seedSizeDocument(tab);
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const transport = await openSizeDocument(page, document);
      await pasteText(page, PASTE);
      await expectRefusedOnce(transport, "DOC_TOO_LARGE");
      const line = sizeWarning(page);
      await expect(line).toContainText(SIZE_WARNING);
      await expect(line).toBeInViewport({ ratio: 1 });
      await expect(line.getByRole("link", { name: "Kept edits" })).toHaveAttribute(
        "href",
        `/unsent-edits/${document.id}`
      );
      await expect(documentEditor(page)).not.toContainText(PASTE);
      await settledSizeSocket(page, transport, document.id, 0);
      await expect(line).toBeInViewport({ ratio: 1 });
      expect((await getArtifactText(document.id)).markdown).toBe(document.stored);
      transport.holdServerFrames();

      await deleteEditorText(page, LAST_PARAGRAPH);
      await page.keyboard.press("Backspace");
      await placeCaretAtEnd(documentEditor(page));
      await page.keyboard.type(SAVED_TEN);
      await expect
        .poll(async () => (await getArtifactText(document.id)).markdown)
        .toContain(SAVED_TEN);
      await expect(line).toBeInViewport({ ratio: 1 });
      await transport.releaseServerFrames();
      await expect(line).toHaveCount(0);
      const kept = page.getByTestId("kept-edits-link");
      await expect(kept).toHaveAttribute("href", `/unsent-edits/${document.id}`);
      const saved = (await getArtifactText(document.id)).markdown;
      expect(saved).not.toContain(PASTE);
      expect(saved).not.toContain(LAST_PARAGRAPH);
      await page.reload();
      await expect(documentEditor(page)).toContainText(SAVED_TEN);
      await expect(documentEditor(page)).not.toContainText(LAST_PARAGRAPH);
      await expect(documentEditor(page)).not.toContainText(PASTE);
      await expect(kept).toBeVisible();
      expect((await getArtifactText(document.id)).markdown).toBe(saved);
      await expectKeptPaste(page, document.id, PASTE);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): the real editor reconnects after a refused edit and reloads its later saved edit.
test("edit refused for its content: the Verification tab says so until a later edit saves, and links to the kept edit from then on", async ({
  browser,
}) => {
  const document = await seedTabDocument(
    "verification",
    `Before insertion.\n\n${LAST_PARAGRAPH}\n`,
    "An edit refused on the Verification tab"
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await installEditorHandles(page);
    const transport = await openSizeDocument(page, document);
    await insertRefusedList(page, "paragraph", "A listed line.");
    await expectRefusedOnce(transport, "DOC_UPDATE_REFUSED");
    const line = page.getByRole("status").filter({
      hasText: "Your last edit was not saved: it holds content this document does not take.",
    });
    await expect(line).toContainText("kept in this browser.");
    await expect(line).toBeInViewport({ ratio: 1 });
    await expect(line.getByRole("link", { name: "Kept edits" })).toHaveAttribute(
      "href",
      `/unsent-edits/${document.id}`
    );
    await settledSizeSocket(page, transport, document.id, 0);
    await placeCaretAtEnd(documentEditor(page));
    await page.keyboard.type(SAVED_TEN);
    await expect
      .poll(async () => (await getArtifactText(document.id)).markdown)
      .toContain(SAVED_TEN);
    await expect(line).toHaveCount(0);
    const kept = page.getByTestId("kept-edits-link");
    await expect(kept).toHaveAttribute("href", `/unsent-edits/${document.id}`);
    await page.reload();
    await expect(documentEditor(page)).toContainText(SAVED_TEN);
    await expect(kept).toBeVisible();
    await expectKeptPaste(page, document.id, "A listed line.");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three edits are saved offline, then one reconnect frame reaches the real server.
test("edit size: three offline edits combined in one frame are all refused and kept", async ({
  browser,
}) => {
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await openSizeDocument(page, document);
    transport.holdClientFrames((frame) => frame.sync === "update");
    transport.hold();
    await transport.sever();
    const pieces = ["First offline ", "Second offline ", "Third offline "].map(
      (prefix) => `${prefix}${"o".repeat(1100)}`
    );
    for (const piece of pieces) await page.keyboard.insertText(piece);
    await expect
      .poll(
        async () =>
          (await pendingEditRows(page, document.id)).filter((row) => row.kind !== "recovery").length
      )
      .toBeGreaterThanOrEqual(3);
    await transport.release();
    await expect
      .poll(() => refusalCloses(transport).map((close) => close.reason))
      .toEqual(["DOC_TOO_LARGE"]);
    await transport.releaseClientFrames();
    await expect(sizeWarning(page)).toBeVisible();
    await expect(sizeWarning(page)).toContainText(
      "2 later edits that build on it were not saved either. All are kept in this browser."
    );
    const combined = transport
      .clientFrames()
      .find((frame) => frame.socket > 0 && frame.sync === "step2" && frame.clocks.length > 0);
    expect(combined, "the reconnect sends the offline edits in one frame").toBeDefined();
    if (combined === undefined) throw new Error("the reconnect sent no combined frame");
    const closes = transport.closes().filter((close) => close.code === 4413);
    expect(combined.socket).toBe(closes[0]?.socket);
    const refusedRanges = combined.clocks;
    await settledSizeSocket(page, transport, document.id, combined.socket);
    await page.clock.fastForward(30_000);
    const beforeReconnect = lastSocket(transport);
    await transport.sever();
    await settledSizeSocket(page, transport, document.id, beforeReconnect);
    await expect(sizeWarning(page)).toBeVisible();
    expect(transport.closes().filter((close) => close.code === 4413)).toHaveLength(1);
    expect(
      transport
        .clientFrames()
        .filter(
          (frame) =>
            frame.socket > combined.socket &&
            refusedRanges.some((range) => carriesClocks(frame, range))
        ),
      "the recovery connection resends no refused clocks"
    ).toEqual([]);
    expect((await getArtifactText(document.id)).markdown).toBe(document.stored);
    await expectKeptPaste(page, document.id, pieces.join(""));
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the page connects again, and the server answers that connection only after the paste.
test("edit size: a paste sent before the server answers a new connection is refused and kept", async ({
  browser,
}) => {
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await openSizeDocument(page, document);
    transport.hold();
    const before = lastSocket(transport);
    await transport.sever();
    await page.keyboard.type(" X");
    await expect
      .poll(() =>
        transport.clientFrames().some((frame) => frame.socket > before && frame.sync === "step1")
      )
      .toBe(true);
    const typed = transport.clientFrames().length;
    await pasteText(page, PASTE);
    await expect
      .poll(() =>
        transport
          .clientFrames()
          .slice(typed)
          .some((frame) => frame.sync === "update")
      )
      .toBe(true);
    await transport.release();
    await expect
      .poll(() => refusalCloses(transport).map((close) => close.reason))
      .toEqual(["DOC_TOO_LARGE"]);
    await expect(sizeWarning(page)).toBeVisible();
    expect((await getArtifactText(document.id)).markdown).not.toContain(PASTE);
    await expectKeptPaste(page, document.id, PASTE);
  } finally {
    await context.close();
  }
});
