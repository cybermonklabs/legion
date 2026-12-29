/** @stack real a near-limit document refuses a browser paste, retains it for the reader and saves a later smaller edit on the Spec and Verification tabs */
import { getArtifactText } from "./api";
import { carriesClocks } from "./document-frames";
import {
  documentEditor,
  installEditorHandles,
  mountedEditorHandle,
  placeCaretAtEnd,
} from "./editor";
import {
  expectKeptPaste,
  expectRefusedOnce,
  LAST_PARAGRAPH,
  openSizeDocument,
  PASTE,
  pasteText,
  SAVED_TEN,
  seedSizeDocument,
  SIZE_WARNING,
  sizeWarning,
} from "./edit-size";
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
      await installEditorHandles(page);
      const transport = await openSizeDocument(page, document);
      transport.holdServerFrames();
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
      await expect
        .poll(() => transport.serverFrames().filter((frame) => frame.socket > 0 && frame.status === 1).length)
        .toBeGreaterThan(0);
      await transport.releaseServerFrames();
      await expect(page.getByRole("status", { name: /^connected/u })).toBeVisible();
      await expect(line).toBeInViewport({ ratio: 1 });
      expect((await getArtifactText(document.id)).markdown).toBe(document.stored);

      const handle = await mountedEditorHandle(page);
      await handle.evaluate(({ view }) => {
        const last = view.state.doc.lastChild;
        if (last?.textContent !== "After insertion.") throw new Error("the last paragraph changed");
        const from = view.state.doc.content.size - last.nodeSize;
        view.dispatch(view.state.tr.delete(from, view.state.doc.content.size));
      });
      await placeCaretAtEnd(documentEditor(page));
      await page.keyboard.type(SAVED_TEN);
      await expect
        .poll(async () => (await getArtifactText(document.id)).markdown)
        .toContain(SAVED_TEN);
      await expect(line).toHaveCount(0);
      const saved = (await getArtifactText(document.id)).markdown;
      expect(saved).not.toContain(PASTE);
      expect(saved).not.toContain(LAST_PARAGRAPH);
      await page.reload();
      await expect(documentEditor(page)).toContainText(SAVED_TEN);
      await expect(documentEditor(page)).not.toContainText(LAST_PARAGRAPH);
      await expect(documentEditor(page)).not.toContainText(PASTE);
      expect((await getArtifactText(document.id)).markdown).toBe(saved);
      await expectKeptPaste(page, document.id, PASTE);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): three edits are saved offline, then one reconnect frame reaches the real server.
test("edit size: three offline edits combined in one frame are all refused and kept", async ({ browser }) => {
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await openSizeDocument(page, document);
    transport.hold();
    await transport.sever();
    const pieces = ["First offline ", "Second offline ", "Third offline "].map(
      (prefix) => `${prefix}${"o".repeat(1100)}`
    );
    for (const piece of pieces) await page.keyboard.insertText(piece);
    await expect
      .poll(async () => (await pendingEditRows(page, document.id)).filter((row) => row.kind !== "recovery").length)
      .toBeGreaterThanOrEqual(3);
    await transport.release();
    await expect
      .poll(() => transport.closes().filter((close) => close.code === 4413).map((close) => close.reason))
      .toEqual(["DOC_TOO_LARGE"]);
    await expect(sizeWarning(page)).toBeVisible();
    await expect(sizeWarning(page)).toContainText("later edits that build on it were not saved either");
    const combined = transport.clientFrames().find(
      (frame) => frame.socket > 0 && frame.sync === "step2" && frame.clocks.length > 0
    );
    expect(combined, "the reconnect sends the offline edits in one frame").toBeDefined();
    if (combined === undefined) throw new Error("the reconnect sent no combined frame");
    const closes = transport.closes().filter((close) => close.code === 4413);
    expect(combined.socket).toBe(closes[0]?.socket);
    const refusedRanges = combined.clocks;
    await expect
      .poll(() => transport.serverFrames().some((frame) => frame.socket > combined.socket && frame.auth?.scope === "read-write"))
      .toBe(true);
    expect(
      transport.clientFrames().filter(
        (frame) => frame.socket > combined.socket && refusedRanges.some((range) => carriesClocks(frame, range))
      ),
      "the recovery connection resends no refused clocks"
    ).toEqual([]);
    expect((await getArtifactText(document.id)).markdown).toBe(document.stored);
    for (const piece of pieces) await expectKeptPaste(page, document.id, piece);
  } finally {
    await context.close();
  }
});
