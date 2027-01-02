/** @stack real a comment on the spec, and its folded card in Details beside the statement's editor */
import type { Browser, Locator, TestInfo } from "@playwright/test";
import { createComment, createIssue, createProject } from "./api";
import { documentEditor } from "./editor";
import { detailsControl, marginShell } from "./issue-page";
import { expect, test } from "./test";
import { asUser } from "./users";

const WORDS = "Why does the fox run first?";

async function bottomOf(what: Locator): Promise<number> {
  const box = await what.boundingBox();
  expect(box, `${what} is not drawn`).not.toBeNull();
  return (box?.y ?? 0) + (box?.height ?? 0);
}

async function topOf(what: Locator): Promise<number> {
  const box = await what.boundingBox();
  expect(box, `${what} is not drawn`).not.toBeNull();
  return box?.y ?? 0;
}

async function pressOnWords(scope: Locator, words: string): Promise<void> {
  const position = await scope.evaluate((element, start) => {
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
      const at = (text.textContent ?? "").indexOf(start);
      if (at < 0) continue;
      const range = document.createRange();
      range.setStart(text, at);
      range.setEnd(text, at + 1);
      const letter = range.getBoundingClientRect();
      if (letter.width === 0 && letter.height === 0) continue;
      const box = element.getBoundingClientRect();
      return {
        x: letter.left - box.left + letter.width / 2,
        y: letter.top - box.top + letter.height / 2,
      };
    }
    throw new Error(`no drawn words start with ${start}`);
  }, words);
  await scope.click({ position });
}

function caretInBlock(editor: Locator, block: string): Promise<boolean> {
  return editor.evaluate((editable, id) => {
    const anchor = window.getSelection()?.anchorNode ?? null;
    const drawn = editable.querySelector(`[data-block-id="${id}"]`);
    return (
      document.activeElement === editable &&
      drawn !== null &&
      anchor !== null &&
      drawn.contains(anchor)
    );
  }, block);
}

async function expectFoldedCardSaysWhoAndWhen(
  browser: Browser,
  viewport: { readonly height: number; readonly width: number },
  testInfo: TestInfo
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r-fox}\nThe quick brown fox.\n:::\n",
    title: "A comment on the spec",
  });
  const seeded = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: WORDS,
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(viewport);
    await page.goto(`/issues/${issue.key}/spec?conversation=tree&issue_page=new`);
    await expect(
      page.locator("[data-identity-block]"),
      "the address did not open the one issue page"
    ).toHaveCount(1);
    const editor = documentEditor(page);
    const statement = editor.locator('[data-block-id="r-fox"]');
    await expect(statement, "the Spec tab draws no written statement").toContainText(
      "The quick brown fox."
    );
    await pressOnWords(statement, "quick");
    await expect
      .poll(() => caretInBlock(editor, "r-fox"), {
        message: "the press did not put the caret in the statement",
      })
      .toBe(true);
    if (!(await marginShell(page).isVisible())) await detailsControl(page).click();
    const card = marginShell(page).getByTestId(`margin-comment-${seeded.id}`);
    const words = card.getByText(WORDS, { exact: true });
    await expect(words).toBeVisible();
    await marginShell(page).screenshot({
      path: testInfo.outputPath(`details-${viewport.width}.png`),
    });
    await card.screenshot({ path: testInfo.outputPath(`folded-card-${viewport.width}.png`) });

    const time = `time[datetime="${seeded.created_at}"]`;
    await expect(
      card.locator(time),
      "the folded card does not say when its comment was written"
    ).toHaveCount(1);
    const byline = card.locator("p").filter({ has: page.locator(time) });
    await expect(byline, "the folded card does not say who wrote its comment").toHaveText(
      /^\S.* · /
    );
    await expect(
      card.getByRole("button", { expanded: false }).filter({ has: page.locator(time) }),
      "who and when are not part of the folded card"
    ).toHaveCount(1);
    const bylineBottom = await bottomOf(byline);
    for (const [what, below] of [
      ["the quote", card.locator("blockquote")],
      ["the words", words],
    ] as const) {
      expect(await topOf(below), `who and when do not stand above ${what}`).toBeGreaterThanOrEqual(
        bylineBottom
      );
    }
  } finally {
    await alice.close();
  }
}

// SLOW(>=2s): a spec and its comment seeded, a sign-in, one load of the page and a press into a statement.
test("a folded comment card in Details says who wrote it and when, once, above its words, at 1440 px", async ({
  browser,
}, testInfo) => {
  await expectFoldedCardSaysWhoAndWhen(browser, { height: 900, width: 1440 }, testInfo);
});

// SLOW(>=2s): a spec and its comment seeded, a sign-in, one load of the page and a press into a statement.
test("a folded comment card in Details says who wrote it and when, once, above its words, at 390 px @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await expectFoldedCardSaysWhoAndWhen(browser, { height: 664, width: 390 }, testInfo);
});
