/** @stack real Reads the resolved titles and layout of a stored table in the live document editor. */
import { createIssue, createIssueArtifact, createProject } from "./api";
import { documentEditor } from "./editor";
import { expectPinnedFaces, pinFontFaces } from "./layout-check";
import { readTable, WIDTH_TOLERANCE } from "./markdown-table-layout";
import { expectIssueReference } from "./reference-surfaces";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";
import { withAlice } from "./users";

const longTitle =
  "Release verification worksheet for the warehouse team with separate instructions for receiving parcels, checking storage capacity and confirming each afternoon shipment";

test.use({ locale: "en-US", timezoneId: "UTC" });

// SLOW(>=2s): opens a live document and waits for the real reference titles and font measurements.
test("a document table with long references fits its document column @phone", async ({
  browser,
}, info) => {
  await createProject({ key: "CORE", name: "Core" });
  const named = await createIssue({ project: "CORE", title: longTitle });
  const { artifact: notes } = await createIssueArtifact(named.key, {
    content: "# Worksheet\n\nCheck the parcels before loading.\n",
    name: longTitle,
  });
  const notesReference = `dispatch://${named.key}/artifact/${notes.slug}`;
  const introduction = "One release check per row.";
  const issue = await createIssue({
    project: "CORE",
    spec: [
      introduction,
      "",
      "| Step | Cites | Note |",
      "| --- | --- | --- |",
      `| one | ${notesReference} | short |`,
      `| two | ${named.key} | short |`,
    ].join("\n"),
    title: "A document that cites a release worksheet",
  });

  await withAlice(browser, async (page) => {
    await page.setViewportSize({ height: 900, width: 1652 });
    await pinFontFaces(page);
    await page.goto(`/issues/${issue.key}/spec`);
    await expectPinnedFaces(page);
    const editor = documentEditor(page);
    const table = editor.locator("table");
    const reference = table.locator(`a.dispatch-reference[data-dispatch-href="${notesReference}"]`);
    await expect(table).toHaveCount(1);
    await expect(reference).toContainText(longTitle.slice(0, 40));
    await expectIssueReference(
      table.locator(`a.dispatch-reference[data-dispatch-href="dispatch://${named.key}"]`),
      named
    );
    const prose = editor.locator("p").filter({ hasText: introduction });
    await expect(prose).toBeVisible();
    const measured = await readTable("document table with long references", table);
    const column = await prose.evaluate((paragraph) => paragraph.getBoundingClientRect().width);
    await info.attach("table widths", {
      body: JSON.stringify({ column, ...measured }),
      contentType: "application/json",
    });
    expect(measured.width, "the scroll box fits the document column").toBeLessThanOrEqual(
      column + WIDTH_TOLERANCE
    );
    expect(measured.scroll, "the scroll box has no horizontal overflow").toBeLessThanOrEqual(
      measured.client + 1
    );
    expect(measured.tableWidth, "the native table fits the scroll box").toBeLessThanOrEqual(
      measured.client + WIDTH_TOLERANCE
    );
    const title = measured.reference;
    if (title === undefined) throw new Error("The document table has no measured reference");
    expect(title.whole, "the full reference title exceeds the cap").toBeGreaterThan(
      title.em24 + WIDTH_TOLERANCE
    );
    expect(title.width, "the displayed reference fits the cap").toBeLessThanOrEqual(
      title.em24 + WIDTH_TOLERANCE
    );
    await assertPageFits(page);
  });
});
