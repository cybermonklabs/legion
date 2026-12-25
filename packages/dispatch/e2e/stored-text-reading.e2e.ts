/** @stack real each row reads a body the live server stored and drew as its own tree, and the
 * server's reading is what the row compares against the browser's: a recording would answer a tree
 * recorded elsewhere rather than the one this server sends for those bytes
 */
import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";

import { createComment, createIssue, createProject } from "./api";
import { resetDatabase } from "./reset";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-html-block-agent", kind: "session" as const },
  as: "agent" as const,
};

const body = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus-display/html-block.md",
    import.meta.url
  ),
  "utf8"
);

test.beforeEach(async () => {
  await resetDatabase();
});

test("Conversation draws Go's reading of a comment whose markdown the browser's own parser refuses", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "HTML block" });
  const comment = await createComment(issue.key, { body }, agent);
  expect(comment.body).toBe(body);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    const card = page.locator(`[data-turn="comment:${comment.id}"]`);
    await expect(card).toHaveCount(1);
    await card.getByRole("button", { name: "Expand thread" }).click();

    const drawn = card.locator("div.dispatch-markdown").first();
    const paragraphs = drawn.locator("p");
    await expect(paragraphs).toHaveCount(3);
    await expect(paragraphs.first()).toHaveText("Before the block.");
    await expect(paragraphs.nth(1)).toHaveText(
      /^<div class="note">\s*<p>Markup the Proof schema carries inline only\.<\/p>\s*<\/div>$/
    );
    await expect(paragraphs.nth(1).locator('span[data-type="html"]')).toHaveCount(1);
    await expect(paragraphs.last()).toHaveText("After the block.");
    await expect(card.locator("div.note")).toHaveCount(0);
    await expect(card.locator("[data-markdown-fallback]")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
