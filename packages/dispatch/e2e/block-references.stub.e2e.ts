/** @stack stub
 *  What the **Referenced by** panel draws over fixed answers: a block of another document
 *  citing a block, two paragraphs of one document citing an issue, and a comment citing two
 *  blocks of the document on screen - each as a row linked to the block it cites.
 *
 *  Every row here reads what the page draws from the reference graph's answers, which a builder
 *  states with each address its texts hold filled from the row's state, so each runs against
 *  typed answers from the builders in `e2e/stub/answers/` rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"); the states are
 *  `states/block-references.ts`. The rows that edit a document or a comment and then read the
 *  link again - the pinned link, the upload, and the three that wait on a live event - stayed in
 *  `block-references.e2e.ts`.
 */
import { expect } from "@playwright/test";

import { openIssueDetails } from "./issue-details";
import type {
  BlockReferencesCommentScene,
  BlockReferencesScene,
  BlockReferencesTwiceScene,
} from "./stub/answers/states/block-references";
import { stubbed } from "./stub/stub-test";

/** One document citing a block of another, both on one issue. */
const test = stubbed<BlockReferencesScene>();

/** Two paragraphs of one document version citing one issue. */
const twiceTest = stubbed<BlockReferencesTwiceScene>();

/** One comment citing two blocks of the document on screen. */
const commentTest = stubbed<BlockReferencesCommentScene>();

/** The words a citing paragraph writes before and after the one address it holds. The panel
 *  draws the paragraph through the renderer, where the address is a reference that reads as its
 *  target's name, so these are the words of it that stay as written. */
function wordsAround(paragraph: string): [string, string] {
  const [before = "", after = ""] = paragraph.split(/dispatch:\/\/\S+/u);
  return [before.trim(), after.trim()];
}

test("a block of another document citing a block shows as that document's row, linked to the citing block @pr", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/artifacts/plan-md`);
  const references = page.getByRole("region", { name: "Referenced by" });
  // One row: the citing paragraph, shown as the document holding it and linked to that block.
  await expect(references.getByRole("link", { name: `Artifact · ${scene.issue}` })).toHaveAttribute(
    "href",
    `/issues/${scene.issue}/artifacts/decisions-md#b-${scene.citing}`
  );
  // The excerpt is the citing paragraph, drawn by the renderer: its own words around the one
  // reference it holds, which is a reference to the cited block rather than its address.
  const [before, after] = wordsAround(scene.paragraph);
  const excerpt = references.locator(".dispatch-markdown");
  await expect(excerpt).toContainText(before);
  await expect(excerpt).toContainText(after);
  await expect(
    excerpt.locator(`[data-dispatch-ref^="dispatch://${scene.issue}/artifact/plan-md#b-"]`)
  ).toHaveCount(1);
  await expect(references.getByRole("heading")).toHaveText("Referenced by (1)");
});

twiceTest(
  "two paragraphs of one document version citing an issue are two rows under that document, each linked to its block @pr",
  async ({ page, scene }) => {
    const { first, firstId, second, secondId, source } = scene;
    await page.goto(`/issues/${scene.target}`);
    // What references the issue is a row of the header's Details, whose control draws the count.
    await openIssueDetails(page);
    // The target's own spec is attached to it, and each citing paragraph counts once.
    const toggle = page.getByRole("button", { name: /^Referenced by \(3\)$/ });
    await expect(toggle).toBeVisible();
    await toggle.click();
    const references = page.getByRole("region", { name: "Referenced by" });
    await expect(references.getByRole("link", { name: `Artifact · ${source}` })).toHaveAttribute(
      "href",
      `/issues/${source}/spec`
    );
    for (const [text, other, id] of [
      [first, second, firstId],
      [second, first, secondId],
    ] as const) {
      // Each row's excerpt is its paragraph drawn by the renderer: the paragraph's own words
      // around a reference to the issue, which tell the two rows apart.
      const [before, after] = wordsAround(text);
      const row = references
        .getByRole("listitem")
        .filter({ hasText: before })
        .filter({ hasNotText: wordsAround(other)[0] });
      await expect(row).toHaveCount(1);
      const excerpt = row.locator(".dispatch-markdown");
      await expect(excerpt).toContainText(after);
      await expect(excerpt.locator(`[data-dispatch-ref="dispatch://${scene.target}"]`)).toHaveCount(
        1
      );
      await expect(row.locator(`a[href="/issues/${source}/spec#b-${id}"]`)).toHaveCount(1);
    }
  }
);

commentTest(
  "a comment citing two blocks of the shown document is two rows, each linked to the block it cites @pr",
  async ({ page, scene }) => {
    await page.goto(`/issues/${scene.issue}/artifacts/plan-md`);
    const references = page.getByRole("region", { name: "Referenced by" });
    await expect(references.getByRole("heading")).toHaveText("Referenced by (2)");
    // One source, the comment, holding one row for each block of this document it cites.
    const sources = references.getByRole("list").first().locator(":scope > li");
    await expect(sources).toHaveCount(1);
    await expect(sources.getByRole("link", { name: `Comment · ${scene.issue}` })).toBeVisible();
    const rows = sources.locator(":scope > ul > li");
    await expect(rows).toHaveCount(2);
    for (const [id, other, fragment] of [
      ["ship_it", "hold_line", scene.ship],
      ["hold_line", "ship_it", scene.hold],
    ] as const) {
      const row = rows
        .filter({ has: page.getByRole("link", { name: `block ${id}`, exact: true }) })
        .filter({ hasNot: page.getByRole("link", { name: `block ${other}`, exact: true }) });
      await expect(row).toHaveCount(1);
      await expect(row.getByRole("link", { name: `block ${id}`, exact: true })).toHaveAttribute(
        "href",
        `/issues/${scene.issue}/artifacts/plan-md${fragment}`
      );
    }
  }
);
