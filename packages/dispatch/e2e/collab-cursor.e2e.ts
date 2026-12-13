/** @stack real collaborator cursors over `/ws/doc` */
import { createIssue, createProject, getArtifactText } from "./api";
import { connectedDot, documentEditor, placeCaret } from "./editor";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

// Each row that types or reads where a caret lands carries `@webkit`, the tag the `webkit`
// project selects by (`playwright.config.ts`): a caret drawn beside a collaborator's caret is where
// the two engines, and only they, drop or misplace typing. The row that reads a caret's colour
// carries no tag: its colour is no engine's decision, so `chromium` alone runs it.
const spec = "## Database\n\n```ts\nconst x = 1;\nlet y = 2;\n```\n\nEnd of spec.\n";

function bobsCursorInCode(page: Page) {
  return documentEditor(page).locator("pre .proof-collab-cursor__label", { hasText: "bob" });
}

function bobsCursor(page: Page) {
  return documentEditor(page).locator(".proof-collab-cursor__label", { hasText: "bob" });
}

const cases = [
  {
    name: "a new line at the end of a code block",
    edge: "after" as const,
    type: async (page: Page) => {
      await page.keyboard.press("Enter");
      await page.keyboard.type("hello");
    },
    code: "const x = 1;\nlet y = 2;\nhello",
  },
  {
    name: "the start of a code line",
    edge: "before" as const,
    type: (page: Page) => page.keyboard.type("Z"),
    code: "const x = 1;\nZlet y = 2;",
  },
];

for (const { name, edge, type, code } of cases) {
  // SLOW(>=2s): Two signed-in collaborators are two browser contexts with an editor each, in the
  // engine that misplaces typing beside a caret; the time is two WebKit editor mounts.
  // @webkit: where a caret lands beside a collaborator's own caret.
  test(`typing at a collaborator's cursor keeps what was typed: ${name} @webkit`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec, title: "Shared cursor" });
    const alice = await asUser(browser, "alice");
    const bob = await asUser(browser, "bob");

    try {
      const [alicePage, bobPage] = await Promise.all([alice.newPage(), bob.newPage()]);
      // The two readers' loads overlap: neither waits on the other to mount its editor.
      await Promise.all([
        alicePage.goto(`/issues/${issue.key}/spec`),
        bobPage.goto(`/issues/${issue.key}/spec`),
      ]);
      await expect(connectedDot(alicePage)).toHaveText("connected");
      await expect(connectedDot(bobPage)).toHaveText("connected");

      await placeCaret(bobPage, edge, "let y = 2;");
      await expect(bobsCursorInCode(alicePage)).toBeVisible();

      await placeCaret(alicePage, edge, "let y = 2;");
      await type(alicePage);
      await expect
        .poll(() => getArtifactText(issue.primary_artifact_id).then(({ markdown }) => markdown))
        .toContain(`\`\`\`ts\n${code}\n\`\`\``);

      // Once Alice's caret leaves, Bob's shows again where he left it.
      await placeCaret(alicePage, "after", "End of spec.");
      await expect(bobsCursorInCode(alicePage)).toBeVisible();
    } finally {
      await bob.close();
      await alice.close();
    }
  });
}

// @webkit: where a caret lands beside a collaborator's own caret, here the one a reader outside
// the editor sees over their own stale selection.
// @pr: A two-context race: a collaborator's caret is drawn for a reader whose own selection is stale over the same text.
test("a reader outside the editor sees a collaborator's cursor even where their own stale selection sits @webkit @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Shared cursor" });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const [alicePage, bobPage] = await Promise.all([alice.newPage(), bob.newPage()]);
    // The two readers' loads overlap: neither waits on the other to mount its editor.
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    // Alice never clicked, so her selection is the start of the document.
    await placeCaret(bobPage, "before", "Database");
    await expect(bobsCursor(alicePage)).toBeVisible();

    // Alice clicked at the end, then left the editor; Bob's caret lands where hers was.
    await placeCaret(alicePage, "after", "End of spec.");
    await documentEditor(alicePage).evaluate((editor) => (editor as HTMLElement).blur());
    await placeCaret(bobPage, "after", "End of spec.");
    await expect(bobsCursor(alicePage)).toBeVisible();
  } finally {
    await bob.close();
    await alice.close();
  }
});

// A collaborator's caret is drawn in the presence colour `colorForLogin` gives their login
// (`connection.ts`), which reads it from a `--color-presence-*` token of `styles.css`: bob's
// login hashes to the second slot, `--color-presence-2`, the violet `#7c3aed`. The caret names
// the colour in its class, which a rule of the editor's own style sheet sets its colour by, and
// that colour paints the caret's left border.
test("a collaborator's cursor is drawn in the exact presence colour of their login", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Shared cursor" });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const [alicePage, bobPage] = await Promise.all([alice.newPage(), bob.newPage()]);
    // The two readers' loads overlap: neither waits on the other to mount its editor.
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await placeCaret(bobPage, "after", "End of spec.");
    // Bob's caret itself, the widget that holds his name's label: the element its colour is on.
    const caret = documentEditor(alicePage).locator(".proof-collab-cursor", {
      has: alicePage.locator(".proof-collab-cursor__label", { hasText: "bob" }),
    });
    await expect(caret).toHaveCount(1);
    await expect(caret).toHaveClass(/(?:^|\s)proof-collab-cursor--7c3aed(?:\s|$)/);
    await expect
      .poll(() => caret.evaluate((element) => getComputedStyle(element).borderLeftColor))
      .toBe("rgb(124, 58, 237)");
  } finally {
    await bob.close();
    await alice.close();
  }
});
