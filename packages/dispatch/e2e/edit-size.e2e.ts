/** @stack real a near-limit document refuses a browser paste, retains it for the reader and saves a later smaller edit on the Spec and Verification tabs */
import { createIssue, createProject, getArtifactText } from "./api";
import { admittedSocket, lastSocket, refusalCloses } from "./document-checks";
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
  settledSizeSocket,
  sizeWarning,
} from "./edit-size";
import { deleteEditorText, documentEditor, documentTransport, paste, placeCaretAtEnd } from "./editor";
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

// SLOW(>=2s): a real editor pastes, deletes, restores and formats 10,000 paragraphs.
test("edit size: in 10,000 paragraphs the undo of deleting everything is saved, and so is bold on everything", async ({
  browser,
}) => {
  test.setTimeout(540_000);
  const count = 10_000;
  const slow = { intervals: [1_000], timeout: 120_000 };
  await createProject({ key: "SIZE", name: "Document sizes" });
  const issue = await createIssue({
    force: true,
    project: "SIZE",
    spec: "The first line.\n",
    title: "A document of 10,000 paragraphs",
  });
  const id = issue.primary_artifact_id;
  const stored = async () => (await getArtifactText(id)).markdown;
  const words = (markdown: string) => (markdown.match(/Paragraph \d+ has words\./g) ?? []).length;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await documentTransport(page);
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("The first line.");
    await admittedSocket(transport);
    await expect(documentEditor(page)).toBeEditable();
    await placeCaretAtEnd(documentEditor(page));
    await page.keyboard.press("Enter");
    const lines = Array.from({ length: count }, (_, index) => `Paragraph ${index} has words.`);
    await paste(page, {
      html: lines.map((line) => `<p>${line}</p>`).join(""),
      text: lines.join("\n\n"),
    });
    await expect.poll(async () => words(await stored()), slow).toBe(count);
    const before = await stored();
    console.log(`PROOF pasted: ${words(before)} paragraphs, ${Buffer.byteLength(before)} bytes stored`);

    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("Delete");
    await expect.poll(async () => words(await stored()), slow).toBe(0);
    console.log(`PROOF deleted: ${Buffer.byteLength(await stored())} bytes stored`);

    await page.keyboard.press("ControlOrMeta+z");
    await expect.poll(async () => words(await stored()), slow).toBe(count);
    expect(await stored()).toBe(before);
    console.log("PROOF undone: the stored text is the text before the deletion");

    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("ControlOrMeta+b");
    const bold = (markdown: string) =>
      (markdown.match(/^\*\*Paragraph \d+ has words\.\*\*$/gm) ?? []).length;
    await expect.poll(async () => bold(await stored()), slow).toBe(count);
    expect((await stored()).replaceAll("**", "")).toBe(before);
    console.log(`PROOF bold: ${bold(await stored())} paragraphs stored bold`);

    expect(transport.closes().filter((close) => close.code === 4413)).toEqual([]);
    await expect(sizeWarning(page)).toHaveCount(0);
    await expect
      .poll(async () => (await pendingEditRows(page, id)).filter((row) => !row.parked).length, slow)
      .toBe(0);
    await page.reload();
    await expect(documentEditor(page)).toContainText(`Paragraph ${count - 1} has words.`, {
      timeout: 120_000,
    });
  } finally {
    await context.close();
  }
});
