/** @stack real A person moves the caret past a stored formula with the arrow keys and types; only a real
 *  editor's key handling and the server's stored text show whether the formula survives. */
import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

test.skip(process.env.DISPATCH_TEST_CREATE_STAGED !== "1", "requires the staged math server");

// Each row starts with the caret against one edge of the formula, as a click there puts it.
for (const [edge, key, quote] of [
  ["left", "ArrowRight", "Before "],
  ["right", "ArrowLeft", " after."],
] as const) {
  test(`an arrow key from the formula's ${edge} edge and a typed letter keep the formula`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      title: "Keyboard math",
      spec: "Start.\n\nBefore $q_1$ after.\n\nEnd.\n",
    });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await openSpec(page, issue.key, "Start.");
      const editor = documentEditor(page);
      await expect(editor.locator('[data-math-state="ready"]')).toHaveCount(1);
      await expect(editor).toHaveAttribute("contenteditable", "true");
      const paragraph = editor.locator("p").filter({ hasText: "Before" });
      await placeCaret(page, edge === "left" ? "after" : "before", quote, paragraph);
      await page.keyboard.press(key);
      await page.keyboard.type("Z");
      await expect
        .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
        .toContain("Z");
      const stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
      expect(stored).toMatch(/\$[^$\n]*q_1[^$\n]*\$/);
      await expect(paragraph.locator('[data-math="inline"]')).toHaveCount(1);
    } finally {
      await alice.close();
    }
  });
}
