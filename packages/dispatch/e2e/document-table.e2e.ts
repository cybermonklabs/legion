/** @stack real Reads the resolved titles and layout of a stored table in the live document editor. */
import { createIssue, createIssueArtifact, createProject } from "./api";
import { documentEditor } from "./editor";
import { expectPinnedFaces, pinFontFaces } from "./layout-check";
import { expectIssueReference } from "./reference-surfaces";
import { expect, test } from "./test";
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
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "One release check per row.",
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
    const table = documentEditor(page).locator("table");
    const reference = table.locator(`a.dispatch-reference[data-dispatch-href="${notesReference}"]`);
    await expect(table).toHaveCount(1);
    await expect(reference).toContainText(longTitle.slice(0, 40));
    await expectIssueReference(
      table.locator(`a.dispatch-reference[data-dispatch-href="dispatch://${named.key}"]`),
      named
    );
    const measured = await reference.evaluate((link) => {
      const table = link.closest("table");
      const box = table?.closest<HTMLElement>("[data-markdown-table-scroll]");
      if (!table || !box) throw new Error("The reference has no document table scroll box");
      return {
        cap: 24 * Number.parseFloat(getComputedStyle(link).fontSize),
        column: box.clientWidth,
        reference: link.getBoundingClientRect().width,
        scroll: box.scrollWidth,
        width: table.getBoundingClientRect().width,
      };
    });
    await info.attach("table widths", {
      body: JSON.stringify(measured),
      contentType: "application/json",
    });
    expect(measured.column, "the document column's width").toBe(900);
    expect(measured.scroll, "the table's own scroll box fits its column").toBeLessThanOrEqual(
      measured.column + 1
    );
    expect(measured.width).toBeLessThanOrEqual(measured.column + 1);
    expect(measured.reference).toBeLessThanOrEqual(measured.cap + 2);
  });
});
