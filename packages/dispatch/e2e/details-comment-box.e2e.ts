/** @stack real a comment on words of the plan, and its box in the new issue page's Details */
import type { Browser, TestInfo } from "@playwright/test";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createIssue, createIssueArtifact, createProject, listComments } from "./api";
import { barAction, documentEditor, markTexts, selectEditorText } from "./editor";
import { specBlockRef } from "./issue-layout-seed-text";
import { gotoIssue, marginShell } from "./issue-page";
import { focusRow, nodeRow } from "./issue-page-g";
import { caretInNode } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

const WORDS = "Why these bars?";

async function commentOnPlanWords(
  browser: Browser,
  viewport: { readonly height: number; readonly width: number },
  escapeFirst: boolean,
  testInfo: TestInfo
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r-fox}\nThe quick brown fox.\n:::\n",
    title: "A comment on the plan",
  });
  const plan = await createIssueArtifact(issue.key, {
    content: `The plan.\n\n:::plan_task{#t1 serves="${specBlockRef(issue.key, "r-fox")}"}\nDraw the quick bars first.\n:::\n`,
    name: "plan.md",
  });
  const task = blockNodeId(plan.artifact.slug, "t1");
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize(viewport);
    await gotoIssue(page, `${presetPath(issue.key, "conversation")}#b-t1`);
    await expect(nodeRow(page, task).first()).toBeVisible();
    await focusRow(page, task);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInNode(page), { message: "Enter did not put the caret in the plan task" })
      .toBe(true);
    const box = marginShell(page).getByRole("form", { name: "Comment composer" });
    const marks = documentEditor(page).locator("[data-id]");

    if (escapeFirst) {
      await selectEditorText(page, "first");
      await barAction(page, "Comment");
      await expect(box, "Comment on the plan's words opened no box in Details").toBeVisible();
      await expect(box.getByLabel("Comment")).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(box).toBeHidden();
      await expect
        .poll(async () => Object.values(await markTexts(marks)), {
          message: "Escape on the box left its mark in the plan",
        })
        .toEqual([]);
    }

    await selectEditorText(page, "quick bars");
    await barAction(page, "Comment");
    await expect(box, "Comment on the plan's words opened no box in Details").toBeVisible();
    await expect(box.getByLabel("Comment")).toBeFocused();
    await page.keyboard.type(WORDS);
    await marginShell(page).screenshot({
      path: testInfo.outputPath(`comment-box-${viewport.width}.png`),
    });
    await box.getByRole("button", { exact: true, name: "Send" }).click();
    await expect
      .poll(
        async () =>
          (await listComments(issue.key)).find((comment) => comment.body === WORDS)?.anchor
            ?.artifact_id,
        { message: "the comment was not written on the plan" }
      )
      .toBe(plan.artifact.id);
  } finally {
    await alice.close();
  }
}

// SLOW(>=2s): a spec and a plan written, a sign-in, one load of the page and two composes.
test("a comment on words of the plan opens its box in Details, focused, writes there, and Escape leaves no mark, at 1440 px", async ({
  browser,
}, testInfo) => {
  await commentOnPlanWords(browser, { height: 900, width: 1440 }, true, testInfo);
});

// SLOW(>=2s): a spec and a plan written, a sign-in, one load of the page and one compose.
test("a comment on words of the plan opens its box in Details, focused, and writes there, at 390 px @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await commentOnPlanWords(browser, { height: 664, width: 390 }, false, testInfo);
});
