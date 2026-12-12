/** @stack real A person selects from a formula's edge with the keyboard and makes the selection bold; only a
 *  real editor's selection handling and the server's stored text show what the mark covers. */
import { createIssue, createProject, getArtifactText } from "./api";
import { actionBar, documentEditor, openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

test.skip(process.env.DISPATCH_TEST_CREATE_STAGED !== "1", "requires the staged math server");

// The first row starts one letter before the formula, the second at the formula's left edge, as a
// click there or an arrow key out of its source puts the caret. Both selections hold the formula.
for (const [where, quote, bolded] of [
  ["one letter before the formula", "Bold m", "Bold m**e $y_2$ here.**"],
  ["the formula's left edge", "Bold me ", "Bold me **$y_2$ here.**"],
] as const) {
  test(`Shift+End from ${where} and bold cover the formula with one mark`, async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      title: "Keyboard selection",
      spec: "Start.\n\nBold me $y_2$ here.\n\nEnd.\n",
    });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await openSpec(page, issue.key, "Start.");
      const editor = documentEditor(page);
      await expect(editor.locator('[data-math-state="ready"]')).toHaveCount(1);
      await expect(editor).toHaveAttribute("contenteditable", "true");
      const paragraph = editor.locator("p").filter({ hasText: "Bold me" });
      await placeCaret(page, "after", quote, paragraph);
      await page.keyboard.press("Shift+End");
      // A person presses the bold key once the editor shows the range it took, as its selection
      // bar does; a key sent in the same instant as Shift+End can reach the editor before it.
      await actionBar(page).waitFor({ state: "visible" });
      await page.keyboard.press("Control+b");
      await expect
        .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
        .toContain("**");
      const stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
      expect(stored).toContain(bolded);
      expect(stored).not.toContain("&#");
    } finally {
      await alice.close();
    }
  });
}
