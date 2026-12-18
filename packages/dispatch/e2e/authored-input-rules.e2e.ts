/** @stack real a block's Markdown marker typed in the live spec editor, the document the server
 *  stores, and the page loaded again from it */
import { createIssue, createProject, getArtifactText } from "./api";
import { connectedDot, documentEditor, openSpec, placeCaret } from "./editor";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

// A person types a block's Markdown marker on an empty line and the editor's input rule takes it:
// the marker goes and the line becomes the block. Then they type into the block. The authorship
// marks of the paragraph after it - none for a paragraph the spec was written with, Bob's for one
// he typed - stay exactly as they were, and the text typed into the block is Alice's. Authorship
// is kept in the document's shared data, never in its canonical Markdown (`renderedMarkTypes`,
// packages/envoy/internal/dispatch/pmdoc/marks.go). So the marks are read from the page loaded
// again, whose editor builds its document from the shared data the server sends and draws each
// authorship mark as `<span data-proof="authored" data-by="…">`; the canonical Markdown the server
// answers gives each block's text and how it is written, the next paragraphs' among them.

const PLAIN_ANCHOR = "Plain anchor.";
const PLAIN_WORDS = "Plain words after.";
const SECOND_ANCHOR = "Second anchor.";
const BOBS_WORDS = "Bob wrote these words.";
const CLOSING = "Closing line.";
const SPEC = `${[PLAIN_ANCHOR, PLAIN_WORDS, SECOND_ANCHOR, CLOSING].join("\n\n")}\n`;
const FIRST_WORDS = "First new block";
const SECOND_WORDS = "Second new block";

/** Each marker, the element the editor draws its block as, and the Markdown the server stores
 *  for that block holding `words`. */
const MARKERS = [
  { name: "a heading's", marker: "## ", tag: "h2", stored: (words: string) => `## ${words}` },
  {
    name: "a code block's",
    marker: "``` ",
    tag: "pre",
    stored: (words: string) => `\`\`\`\n${words}\n\`\`\``,
  },
];

/** The block's text a caret can enter, in runs, each with the person its authorship mark names
 *  (`data-by`), or null where no authorship mark covers it. */
function authorship(block: Locator): Promise<[string, string | null][]> {
  return block.evaluate((root) => {
    const runs: [string, string | null][] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const text = node.textContent ?? "";
      if (node.parentElement?.isContentEditable !== true || text === "") continue;
      const by =
        node.parentElement.closest('[data-proof="authored"]')?.getAttribute("data-by") ?? null;
      const last = runs.at(-1);
      if (last !== undefined && last[1] === by) last[0] += text;
      else runs.push([text, by]);
    }
    return runs;
  });
}

for (const { name, marker, tag, stored } of MARKERS) {
  // SLOW(>=2s): Bob types a paragraph in an editor of his own, Alice types two blocks in hers,
  // each waits for the server to hold what was typed, and Alice's page loads again.
  test(`${name} marker typed on an empty line stores no authorship outside the typed text, and the block's text as the typist's`, async ({
    browser,
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: SPEC, title: "Markers and authors" });
    const markdown = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;

    // Bob writes the paragraph the second marker goes before, so its text holds his authorship.
    const bob = await asUser(browser, "bob");
    try {
      const bobPage = await bob.newPage();
      await openSpec(bobPage, issue.key, SECOND_ANCHOR);
      await placeCaret(bobPage, "after", SECOND_ANCHOR);
      await bobPage.keyboard.press("Enter");
      await bobPage.keyboard.type(BOBS_WORDS);
      await expect
        .poll(markdown, { timeout: 15_000 })
        .toContain(`${SECOND_ANCHOR}\n\n${BOBS_WORDS}\n\n${CLOSING}`);
    } finally {
      await bob.close();
    }

    await openSpec(page, issue.key, BOBS_WORDS);
    const editor = documentEditor(page);
    const plainNext = editor.locator("p", { hasText: PLAIN_WORDS });
    const bobsNext = editor.locator("p", { hasText: BOBS_WORDS });
    const nextParagraphs = async () => ({
      plain: await authorship(plainNext),
      bobs: await authorship(bobsNext),
    });
    // The seed: the spec's paragraph holds no authorship, and the one Bob typed holds his.
    const before = { plain: [[PLAIN_WORDS, null]], bobs: [[BOBS_WORDS, "human:bob"]] };
    expect(await nextParagraphs()).toEqual(before);

    const blocks = editor.locator(tag);
    await expect(blocks).toHaveCount(0);
    for (const [anchor, words, count] of [
      [PLAIN_ANCHOR, FIRST_WORDS, 1],
      [SECOND_ANCHOR, SECOND_WORDS, 2],
    ] as const) {
      await placeCaret(page, "after", anchor);
      await page.keyboard.press("Enter");
      await page.keyboard.type(marker);
      await expect(blocks).toHaveCount(count);
      await page.keyboard.type(words);
      await expect(blocks.nth(count - 1)).toHaveText(words);
    }

    const blocksThen = [
      PLAIN_ANCHOR,
      stored(FIRST_WORDS),
      PLAIN_WORDS,
      SECOND_ANCHOR,
      stored(SECOND_WORDS),
      BOBS_WORDS,
      CLOSING,
    ];
    await expect.poll(markdown, { timeout: 15_000 }).toBe(`${blocksThen.join("\n\n")}\n`);

    await page.reload();
    await expect(editor).toContainText(SECOND_WORDS);
    await expect(connectedDot(page)).toHaveText("connected");
    expect(await nextParagraphs()).toEqual(before);
    expect([
      await authorship(editor.locator(tag, { hasText: FIRST_WORDS })),
      await authorship(editor.locator(tag, { hasText: SECOND_WORDS })),
    ]).toEqual([[[FIRST_WORDS, "human:alice"]], [[SECOND_WORDS, "human:alice"]]]);
  });
}
