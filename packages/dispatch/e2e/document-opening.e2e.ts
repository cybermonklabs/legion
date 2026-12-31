/** @stack real the Go server cuts a document's state into the pieces that an opening page applies,
 * and stores what the page sends back
 */

import { createIssue, createProject, editArtifact, getArtifactText } from "./api";
import {
  AGENTS_LAST_LINE,
  blocksOf,
  bringsMark,
  carries,
  cutsABlockFromWhatItHolds,
  deletedByThePageItself,
  piecesOfMarkAndWord,
} from "./document-pieces";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  openSpec,
  typeAtEnd,
} from "./editor";
import { storedRows } from "./kept-edits";
import { expect, test } from "./test";
import { asUser } from "./users";

const PIECE_BYTES = 64 * 1024;

function lines(name: string): string {
  const line = `${name} ${"lorem ipsum dolor sit amet ".repeat(18)}end.`;
  return Array.from({ length: Math.ceil((1.3 * PIECE_BYTES) / line.length) }, () => line).join(
    "\n\n"
  );
}

const written = (transport: DocumentTransport) =>
  transport.clientFrames().flatMap(({ clocks }) => clocks);

const agentReplaces = (document: string, find: string, words: string) =>
  editArtifact(document, { ops: [{ find, op: "replace", with: words }] }, { as: "agent" });

async function documentInPieces(): Promise<{
  document: string;
  key: string;
  text: string;
  token: string;
}> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Word rest.\n\n${lines("First")}\n`,
    title: "Opened in pieces",
  });
  const document = issue.primary_artifact_id;
  const second = `${lines("Second")}\n\nLast line.\n`;
  await editArtifact(
    document,
    {
      ops: [
        { find: "Word rest.", op: "replace", with: "**Word** rest." },
        { after: "end", markdown: second, op: "insert" },
      ],
    },
    { as: "agent" }
  );
  await agentReplaces(document, "Word", "Term");
  const { markdown, token } = await getArtifactText(document);
  expect(markdown.slice(0, 15)).toBe("**Term** rest.\n");
  return { document, key: issue.key, text: markdown, token };
}

for (const { cut, name } of [
  { cut: false, name: "in pieces" },
  { cut: true, name: "again after its line broke behind the piece with the mark" },
]) {
  // SLOW(>=2s): a document of three pieces is written, loaded and typed into.
  test(`a page that opens a document ${name} sends no edit, and every mark stays`, async ({
    browser,
  }) => {
    const { document, key, text, token } = await documentInPieces();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const transport = await documentTransport(page);
      if (cut) transport.severAfter((piece) => bringsMark(piece, "strong"));
      await openSpec(page, key, "Last line.");
      const closed = new Set(transport.closes().map(({ socket }) => socket));
      expect([...closed]).toEqual(cut ? [0] : []);
      const pieces = piecesOfMarkAndWord(transport, "strong", "Term");
      expect(pieces.mark, "the piece that brings the mark").toBeGreaterThanOrEqual(0);
      expect(pieces.word, "the piece that brings its word").toBeGreaterThan(pieces.mark);
      expect(written(transport)).toEqual([]);
      expect(deletedByThePageItself(transport)).toEqual([]);
      expect(await storedRows(page, document)).toEqual([]);
      expect((await getArtifactText(document)).token).toBe(token);

      await typeAtEnd(page, "Typed.");
      await expect
        .poll(async () => (await getArtifactText(document)).markdown)
        .toBe(`${text}\nTyped.\n`);
      expect(deletedByThePageItself(transport)).toEqual([]);
      await expect(documentEditor(page).locator("strong", { hasText: "Term" })).toHaveCount(1);
    } finally {
      await context.close();
    }
  });
}

const LONG_BLOCKS = blocksOf(
  { items: 30, quotes: 25, rows: 20 },
  ` ${"lorem ipsum dolor sit amet ".repeat(110)}end.`
);

// SLOW(>=2s): a document of several pieces is written, loaded and typed into.
test("a page that opens a document whose pieces cut paragraphs from their words sends no edit, and every block stays", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "First.\n", title: "Opened in pieces" });
  const document = issue.primary_artifact_id;
  await editArtifact(
    document,
    { ops: [{ after: "end", markdown: LONG_BLOCKS, op: "insert" }] },
    { as: "agent" }
  );
  const before = await getArtifactText(document);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, AGENTS_LAST_LINE);
    expect(
      cutsABlockFromWhatItHolds(transport),
      "a piece ends between a paragraph and its words"
    ).toBe(true);
    expect(transport.clientFrames().filter(carries)).toEqual([]);
    expect(await storedRows(page, document)).toEqual([]);
    expect((await getArtifactText(document)).token).toBe(before.token);

    await typeAtEnd(page, "Typed.");
    await expect
      .poll(async () => (await getArtifactText(document)).markdown)
      .toBe(`${before.markdown}\nTyped.\n`);
    expect(deletedByThePageItself(transport)).toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): fifty edits of an agent, one after the other.
test("a page that stays open through an agent's fifty edits of a marked word deletes no mark", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "**Word** rest.\n\nLast line.\n",
    title: "Edited while open",
  });
  const document = issue.primary_artifact_id;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "Last line.");
    let held = "**Word** rest.";
    for (let edit = 0; edit < 50; edit++) {
      const next = edit % 2 === 0 ? `\`word${edit}\` rest.` : `**Word${edit}** rest.`;
      await agentReplaces(document, held, next);
      held = next;
    }
    await expect(documentEditor(page).locator("strong", { hasText: "Word49" })).toHaveCount(1);
    expect(written(transport)).toEqual([]);
    expect(deletedByThePageItself(transport)).toEqual([]);
    expect((await getArtifactText(document)).markdown).toBe("**Word49** rest.\n\nLast line.\n");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the page's connection is cut, and a second page restores what the first one kept.
test("an edit that a closed tab kept arrives alone once the document is opened again", async ({
  browser,
}) => {
  const { document, key, text } = await documentInPieces();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, key, "Last line.");
    transport.hold();
    await transport.sever();
    await typeAtEnd(page, "Kept.");
    await expect.poll(async () => (await storedRows(page, document)).length).toBeGreaterThan(0);
    await page.close({ runBeforeUnload: false });
    await agentReplaces(document, "**Term** rest.", "`Term` rest.");
    await agentReplaces(document, "`Term` rest.", "**Term** rest.");

    const again = await context.newPage();
    const second = await documentTransport(again);
    await openSpec(again, key, "Kept.");
    await expect
      .poll(async () => (await getArtifactText(document)).markdown)
      .toBe(`${text}\nKept.\n`);
    expect(deletedByThePageItself(second)).toEqual([]);
    await expect(documentEditor(again).locator("strong", { hasText: "Term" })).toHaveCount(1);
  } finally {
    await context.close();
  }
});
