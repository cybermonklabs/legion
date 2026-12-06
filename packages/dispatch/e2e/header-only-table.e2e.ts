/** @stack real the browser's editor syncs the document the server's live room holds (`/ws/doc`),
 *  and the stored text and versions a write would change are the server's */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  createIssue,
  createProject,
  editArtifact,
  getArtifactText,
  getArtifactVersion,
  latestVersion,
} from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

// A table with a header row alone reads, in Go's parse and in the headless engine, as that row and
// a body row of no cells, which prosemirror-tables' `fixTables` fills with a cell for each column.
// Neither opening a document nor another writer's change is an edit of this reader's: the live
// editor repairs no table on its first sync (`packages/proof-editor/src/progressive-build.ts`) or
// on a change it applies from the Yjs document (`src/table-editing.ts`), so neither writes a
// version from the reader's editor, and the reader's first edit inside the table still repairs
// it. The first describe opens such a document; the second sends such a table, as an agent's
// write through the API, to a document the reader has open. The table is the one fixture table's
// `table-header-only`, which `packages/proof-editor/tests/live-headless-parity.test.ts` loads in
// the real editor without a browser in each of those ways.

const entry = fixture("table-header-only");

/** A document of paragraphs alone, which an open writes nothing to: no heading takes an id. */
const paragraphs = fixture("paragraphs");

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

  // SLOW(>=2s): 1.5 s to 3.7 s over seven Chromium runs in an issue pod: one open of the live
  // document, a keystroke, and the poll of the stored text until the server holds the repaired
  // table.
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

test.describe("another writer's change that brings a table with a header row alone to an open document", () => {
  // SLOW(>=2s): the row holds the open document through a 5 s absence window after the other
  // writer's change, in which the open editor must write nothing, on top of the open itself.
  test("writes no version from the open editor and leaves the stored text as that change made it", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: paragraphs.markdown,
      title: "Paragraphs",
    });
    const id = issue.primary_artifact_id;

    const context = await asUser(browser, "alice");
    let written: { text: string; version: number };
    try {
      const page = await context.newPage();
      await openSpec(page, issue.key, paragraphs.reading.paragraphs[1].text);
      const before = await latestVersion(id);
      // An agent appends the table through the API, a writer with no live editor, which writes
      // its version inside the request.
      await editArtifact(
        id,
        { ops: [{ after: "end", markdown: entry.markdown, op: "insert" }] },
        { as: "agent" }
      );
      const version = await latestVersion(id);
      expect(version, "the other writer's change wrote no version of its own").toBe(before + 1);
      written = { text: (await getArtifactVersion(id, version)).markdown, version };
      expect(written.text, "the other writer's version does not hold the table").toContain(
        entry.markdown
      );
      // The change has reached the open editor once its table is drawn there.
      await expect(documentEditor(page).locator("table")).toHaveCount(1);
      // A reader's caret move, a transaction that is no edit. The binding writes a repair the
      // editor made of a remote change only at the editor's next transaction, so this move is
      // what would carry such a repair to the room.
      await placeCaret(page, "after", paragraphs.reading.paragraphs[1].text);
      // An absence window, in which the open editor must write nothing: a repair the caret move
      // carried reaches the room within a task, and the room settles it 250 ms after its last
      // update, so five seconds hold both with room to spare on a loaded machine.
      await page.waitForTimeout(5_000);
    } finally {
      await context.close();
    }

    expect(
      (await getArtifactText(id)).markdown,
      "the open editor changed the stored text the other writer's change made"
    ).toBe(written.text);
    expect(await latestVersion(id), "the open editor wrote a version").toBe(written.version);
  });
});
