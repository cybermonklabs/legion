/** @stack real a closed issue's document, a native selection folded at its endpoint, and Define. */
import { createIssue, createProject, getArtifactText, patchIssue } from "./api";
import { defineRule } from "./ask-card";
import { documentEditor, openSpec } from "./editor";
import { setModelRules } from "./fake-model-helpers";
import { expect, type Page, test } from "./test";

/** The closed issue's document: a paragraph, then a heading whose fold hides one paragraph and a
 *  list, so the selection's end sits inside the fold. It is written here because the harness's
 *  Bazel data holds no file of pmdoc's corpus, and the harness's default Playwright listing loads
 *  this module. It tests no markdown shape; pmdoc's corpus keeps those
 *  (docs/testing/a-dispatch-browser-row.md). */
const MARKDOWN = [
  "The surfaces that show what a person or an agent wrote all read this document, and none of them may print a markdown character of it.",
  "",
  "## Heading",
  "",
  "**Bold** then `code` and a [link](https://example.com/docs) to dispatch://CORE-1.",
  "",
  "- first",
  "- second",
  "",
].join("\n");

const rangeEnd = (page: Page) =>
  page.evaluate(() => {
    const s = window.getSelection();
    const range = s?.rangeCount ? s.getRangeAt(0) : undefined;
    const n = range?.endContainer;
    const element = n instanceof Element ? n : n?.parentElement;
    return {
      collapsed: s?.isCollapsed,
      paragraph: element?.closest("p")?.textContent,
      hidden: !!element?.closest("[data-outline-hidden]"),
    };
  });

// SLOW(>=2s): Opens a real read-view document and defines the same native selection before and after folding its endpoint.
test("Define anchors a hidden selection endpoint at its fold and reads no hidden text box", async ({
  page,
}) => {
  await setModelRules([defineRule("selected text", "A stand-in definition.", [])]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Read-view definition",
    spec: MARKDOWN,
  });
  await patchIssue(issue.key, { status: "done" });
  await page.setViewportSize({ width: 1440, height: 1000 });
  await openSpec(page, issue.key, "first");
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "false");
  const paragraphs = editor.locator(":scope > p");
  await expect(paragraphs).toHaveCount(2);
  await expect(editor.locator(":scope > h2")).toHaveText("Heading");
  const before = await getArtifactText(issue.primary_artifact_id);
  await paragraphs.nth(0).click({ position: { x: 1, y: 10 } });
  await paragraphs.nth(1).click({ modifiers: ["Shift"], position: { x: 65, y: 10 } });
  const selected = await rangeEnd(page);
  expect(selected.collapsed).toBe(false);
  expect(selected.paragraph).toBe(await paragraphs.nth(1).textContent());
  expect(selected.hidden).toBe(false);

  const define = async () => {
    await page.keyboard.press("d");
    const popover = page.locator("[data-define-popover]");
    await expect(popover).toBeVisible();
    await expect(popover).toContainText("A stand-in definition.");
    // The popover is visible and holds its answer, so a missing box is a failure.
    const rect = await popover.boundingBox();
    if (!rect) throw new Error("Define has no drawn popover");
    return rect;
  };
  // Learn the visible selection's normal gap, rather than fixing the UI's spacing in the test.
  // The bar shows once the editor holds the selection; a press before that defines nothing.
  await expect(
    page.locator(".dispatch-action-bar").getByRole("button", { name: "Define", exact: true })
  ).toBeVisible();
  const visiblePopover = await define();
  const visibleEnd = await page.evaluate(() => {
    const selection = window.getSelection();
    if (selection === null) throw new Error("The page has no selection");
    return selection.getRangeAt(0).getBoundingClientRect().bottom;
  });
  const gap = visiblePopover.y - visibleEnd;
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-define-popover]")).toHaveCount(0);

  await editor.locator("h2", { hasText: "Heading" }).hover();
  await page.getByRole("button", { name: "Fold block", exact: true }).click();
  await expect(editor.locator("[hidden='until-found']")).toHaveCount(2);
  const foldedEnd = await rangeEnd(page);
  expect(foldedEnd.collapsed).toBe(false);
  expect(foldedEnd.hidden, "The native selection did not keep its folded endpoint").toBe(true);
  await page.evaluate(() => {
    const w = window as unknown as { defineHiddenBoxReads: string[] };
    w.defineHiddenBoxReads = [];
    const hidden = (n: Node) => {
      const element = n instanceof Element ? n : n.parentElement;
      return !!element?.closest("[data-outline-hidden]");
    };
    const note = (range: Range, method: string) => {
      if (hidden(range.startContainer) || hidden(range.endContainer)) {
        w.defineHiddenBoxReads.push(
          `${method} ${(new Error().stack ?? "").split("\n").slice(2, 5).join(" | ")}`
        );
      }
    };
    const rect = Range.prototype.getBoundingClientRect;
    Range.prototype.getBoundingClientRect = function () {
      note(this, "getBoundingClientRect");
      return rect.call(this);
    };
    const rects = Range.prototype.getClientRects;
    Range.prototype.getClientRects = function () {
      note(this, "getClientRects");
      return rects.call(this);
    };
  });
  const foldedPopover = await define();
  const reads = await page.evaluate(() =>
    (window as unknown as { defineHiddenBoxReads: string[] }).defineHiddenBoxReads.splice(0)
  );
  // The outer hidden block is the fold's drawn anchor; measuring that element is allowed.
  const anchor = await editor.locator("[data-outline-hidden]").first().boundingBox();
  if (!anchor) throw new Error("The fold has no drawn anchor");
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-define-popover]")).toHaveCount(0);
  const after = await getArtifactText(issue.primary_artifact_id);
  // The recorder must reject a deliberate range read inside the hidden paragraph.
  const calibration = await page.evaluate(() => {
    const w = window as unknown as { defineHiddenBoxReads: string[] };
    w.defineHiddenBoxReads = [];
    const range = document.createRange();
    const hidden = document.querySelector("[data-outline-hidden]");
    if (hidden === null) throw new Error("The fold has no hidden block");
    range.selectNodeContents(hidden);
    range.getBoundingClientRect();
    return w.defineHiddenBoxReads.length;
  });
  console.log(
    `OBS DefineFold.key ${JSON.stringify({ selected, foldedEnd, gap, foldedPopover, anchor, reads, calibration, sameToken: before.token === after.token })}`
  );
  expect(calibration, "The recorder missed a deliberate hidden-range read").toBe(1);
  expect(after.token).toBe(before.token);
  expect(after.markdown).toBe(before.markdown);
  await expect(editor.locator("[hidden='until-found']")).toHaveCount(2);
  expect
    .soft(
      Math.abs(foldedPopover.y - (anchor.y + anchor.height + gap)),
      "Define uses the fold anchor, with the same gap as visible text"
    )
    .toBeLessThanOrEqual(1);
  expect(reads, "Define read a hidden range endpoint instead of the fold anchor").toEqual([]);
});
