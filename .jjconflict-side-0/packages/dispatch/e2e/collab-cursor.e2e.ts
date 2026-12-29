/** @stack real collaborator cursors over `/ws/doc` */
import { createIssue, createProject, getArtifactText } from "./api";
import { connectedDot, documentEditor, placeCaret } from "./editor";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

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
  test(`typing at a collaborator's cursor keeps what was typed: ${name} @webkit`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec, title: "Shared cursor" });
    const alice = await asUser(browser, "alice");
    const bob = await asUser(browser, "bob");

    try {
      const [alicePage, bobPage] = await Promise.all([alice.newPage(), bob.newPage()]);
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

      await placeCaret(alicePage, "after", "End of spec.");
      await expect(bobsCursorInCode(alicePage)).toBeVisible();
    } finally {
      await bob.close();
      await alice.close();
    }
  });
}

test("a reader outside the editor sees a collaborator's cursor even where their own stale selection sits @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Shared cursor" });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const [alicePage, bobPage] = await Promise.all([alice.newPage(), bob.newPage()]);
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await placeCaret(bobPage, "before", "Database");
    await expect(bobsCursor(alicePage)).toBeVisible();

    await placeCaret(alicePage, "after", "End of spec.");
    await documentEditor(alicePage).evaluate((editor) => (editor as HTMLElement).blur());
    await placeCaret(bobPage, "after", "End of spec.");
    await expect(bobsCursor(alicePage)).toBeVisible();
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("a collaborator's cursor is drawn in the exact presence colour of their login", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Shared cursor" });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const [alicePage, bobPage] = await Promise.all([alice.newPage(), bob.newPage()]);
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await placeCaret(bobPage, "after", "End of spec.");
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
