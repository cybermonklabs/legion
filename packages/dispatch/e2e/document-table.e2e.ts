/** A document table whose cells cite a document with a long name and an issue with a long title,
 *  read for its width. The document is drawn as its whole name, and a table cell sizes its column
 *  to what it holds, so a cap on the reference that the cell cannot resolve would size the column
 *  to the whole name and scroll the table sideways. The issue is drawn as its status mark and its
 *  key, with its title in its accessible name alone, so its cell holds the mark and the key and
 *  no title. The layout rows let a table scroll inside its own frame's box, so this row holds
 *  that box, the one that scrolls, to the table.
 *
 *  @stack real the table is drawn in the live spec editor, and its width is read off the page; a
 *  full-lane row, since the pull-request lane's budget is full */
import { createIssue, createIssueArtifact, createProject } from "./api";
import { pinFontFaces } from "./layout-check";
import { expectIssueReference } from "./reference-surfaces";
import { expect, test } from "./test";
import { withAlice } from "./users";

const LONG_TITLE =
  "Local testing workflow for Dispatch, with every header property production holds, measured on production at every width from 360 to 1920 pixels";

test.use({ locale: "en-US", timezoneId: "UTC" });

test("a document table whose cell names an issue with a long title is no wider than its column", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const named = await createIssue({ project: "CORE", title: LONG_TITLE });
  const { artifact: notes } = await createIssueArtifact(named.key, {
    content: "# Notes\n\nThe workflow, measured at every width.\n",
    name: LONG_TITLE,
  });
  const notesReference = `dispatch://${named.key}/artifact/${notes.slug}`;
  const document = await createIssue({
    project: "CORE",
    spec: [
      "The steps of the plan, one per row.",
      "",
      "| Step | Cites | Note |",
      "| --- | --- | --- |",
      `| one | ${notesReference} | short |`,
      `| two | ${named.key} | short |`,
    ].join("\n"),
    title: "A plan whose table names an issue and its document",
  });

  await withAlice(browser, async (page) => {
    // A 900 px document column, beside the sidebar and the comment margin.
    await page.setViewportSize({ height: 900, width: 1652 });
    await page.goto(`/issues/${document.key}/spec`);
    await pinFontFaces(page);
    const table = page.locator(".dispatch-doc .milkdown table").first();
    await expect(table).toBeVisible();
    await expect(
      table.locator(`a.dispatch-reference[data-dispatch-href="${notesReference}"]`)
    ).toContainText(LONG_TITLE.slice(0, 40));
    await expectIssueReference(
      table.locator(`a.dispatch-reference[data-dispatch-href="dispatch://${named.key}"]`),
      named
    );
    // The frame's box is the one that scrolls a table sideways, and it stands in the document
    // column, as wide as it.
    const scrollBox = table.locator("xpath=ancestor::*[@data-markdown-table-scroll][1]");
    await expect(scrollBox).toHaveCount(1);
    const measured = await scrollBox.evaluate((element) => ({
      clientWidth: element.clientWidth,
      column: Math.round(
        element.closest("[data-markdown-table-frame]")?.parentElement?.getBoundingClientRect()
          .width ?? 0
      ),
      scrollWidth: element.scrollWidth,
    }));
    console.log(`TABLE ${JSON.stringify(measured)}`);
    expect(measured.column, "the document column's width").toBe(900);
    expect(measured.scrollWidth, "the table's width against its column").toBeLessThanOrEqual(
      measured.clientWidth + 1
    );
  });
});
