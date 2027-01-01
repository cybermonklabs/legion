/** @stack real a comment on the spec, and its folded card in Details beside the statement's editor */
import type { Browser, Locator, TestInfo } from "@playwright/test";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createComment, createIssue, createProject, getIssue } from "./api";
import { detailsControl, gotoIssue, marginShell } from "./issue-page";
import { focusRow, nodeRow } from "./issue-page-g";
import { caretInNode } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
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
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize(viewport);
    const slug = ((await getIssue(issue.key)).artifacts ?? []).find(
      (artifact) => artifact.primary
    )?.slug;
    expect(slug, `${issue.key} carries no spec`).toBeDefined();
    const statement = blockNodeId(slug ?? "", "r-fox");
    await gotoIssue(page, `${presetPath(issue.key, "conversation")}#b-r-fox`);
    await expect(nodeRow(page, statement).first()).toBeVisible();
    await focusRow(page, statement);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the statement" })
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

// SLOW(>=2s): a spec and its comment seeded, a sign-in, one load of the page and a row's editor.
test("a folded comment card in Details says who wrote it and when, once, above its words, at 1440 px", async ({
  browser,
}, testInfo) => {
  await expectFoldedCardSaysWhoAndWhen(browser, { height: 900, width: 1440 }, testInfo);
});

// SLOW(>=2s): a spec and its comment seeded, a sign-in, one load of the page and a row's editor.
test("a folded comment card in Details says who wrote it and when, once, above its words, at 390 px @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await expectFoldedCardSaysWhoAndWhen(browser, { height: 664, width: 390 }, testInfo);
});
