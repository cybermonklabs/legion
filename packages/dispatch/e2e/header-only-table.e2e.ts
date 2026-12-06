/** @stack real the browser's editor syncs the document the server's live room holds (`/ws/doc`),
 *  and the stored text and versions a write would change are the server's */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createProject, getArtifactText, latestVersion } from "./api";
import { openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

// A table with a header row alone reads, in Go's parse and in the headless engine, as that row and
// a body row of no cells, which prosemirror-tables' `fixTables` fills with a cell for each column.
// Opening a document is no edit of it: the live editor's first sync repairs no table
// (`packages/proof-editor/src/progressive-build.ts`, `src/table-editing.ts`), so the open writes
// no version, and the reader's first edit inside the table still repairs it. The document is the
// one fixture table's `table-header-only`, whose Yjs update
// `packages/proof-editor/tests/live-headless-parity.test.ts` builds in the real editor without a
// browser.

const entry = fixture("table-header-only");

/** Seeds an issue whose spec is the header-only table, and answers it. */
async function seedHeaderOnlyTable() {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", spec: entry.markdown, title: "Header-only table" });
}

test.describe("opening a document whose table has a header row alone", () => {
  // SLOW(>=2s): the row holds the open document through a 5 s absence window, in which the open
  // must write nothing, on top of the open itself.
  test("writes no version and leaves its stored text as it was", async ({ browser }) => {
    const issue = await seedHeaderOnlyTable();
    const id = issue.primary_artifact_id;
    const text = (await getArtifactText(id)).markdown;
    const version = await latestVersion(id);
    expect(text, "the server stored the corpus document otherwise than its bytes").toBe(
      entry.markdown
    );

    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openSpec(page, issue.key, "h1");
      // An absence window, in which the open must write nothing: a repair the open made is written
      // within a task of the open, and the room settles it 250 ms after its last update, so five
      // seconds hold both with room to spare on a loaded machine.
      await page.waitForTimeout(5_000);
    } finally {
      await context.close();
    }

    expect(
      (await getArtifactText(id)).markdown,
      "opening the document changed its stored text"
    ).toBe(text);
    expect(await latestVersion(id), "opening the document wrote a version").toBe(version);
  });

  test("still repairs the table at the reader's first edit inside it", async ({ browser }) => {
    const issue = await seedHeaderOnlyTable();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openSpec(page, issue.key, "h1");
      await placeCaret(page, "after", "h1");
      await page.keyboard.type("x");
      // The edit gives the empty body row a cell for each column, which the server writes as a
      // row of empty cells under the header the reader typed in.
      await expect
        .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
        .toBe("| h1x | h2 |\n| --- | --- |\n|  |  |\n");
    } finally {
      await context.close();
    }
  });
});
