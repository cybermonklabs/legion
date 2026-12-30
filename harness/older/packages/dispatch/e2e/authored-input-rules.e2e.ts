/** @stack real a block's Markdown marker typed in the live spec editor, the document the server
 *  stores, and the page loaded again from it */
import { createIssue, createProject, getArtifactText } from "./api";
import { authorship, connectedDot, documentEditor, openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const PLAIN_ANCHOR = "Plain anchor.";
const PLAIN_WORDS = "Plain words after.";
const SECOND_ANCHOR = "Second anchor.";
const BOBS_WORDS = "Bob wrote these words.";
const CLOSING = "Closing line.";
const SPEC = `${[PLAIN_ANCHOR, PLAIN_WORDS, SECOND_ANCHOR, CLOSING].join("\n\n")}\n`;
const FIRST_WORDS = "First new block";
const SECOND_WORDS = "Second new block";

const MARKERS = [
  { name: "a heading's", marker: "## ", tag: "h2", stored: (words: string) => `## ${words}` },
  {
    name: "a code block's",
    marker: "``` ",
    tag: "pre",
    stored: (words: string) => `\`\`\`\n${words}\n\`\`\``,
  },
];

for (const { name, marker, tag, stored } of MARKERS) {
  // SLOW(>=2s): Bob types a paragraph in an editor of his own, Alice types two blocks in hers,
  test(`${name} marker typed on an empty line stores no authorship outside the typed text, and the block's text as the typist's`, async ({
    browser,
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: SPEC, title: "Markers and authors" });
    const markdown = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;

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
