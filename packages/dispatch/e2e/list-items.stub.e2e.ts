/** `listItems` (`e2e/list-items.ts`) reads a page this file writes into the browser with
 *  `page.setContent`: editor roots drawn as the app draws a document, with lists of the app's own
 *  in the non-editable slots of typed blocks beside the document's lists. The row needs no answer
 *  at all - no server and no seed - so its list is empty (`e2e/stub/answers/rows/list-items.ts`,
 *  packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *  @stack stub the row reads only a page it writes into the browser itself */
import { expect } from "@playwright/test";

import { type Item, listItems } from "./list-items";
import { stubbed } from "./stub/stub-test";

// No row takes a `scene`: the state is nothing seeded, and the row is served no answer.
const test = stubbed();

/**
 * A decision block as `renderAskBlockShell` draws it, with lists of the app's own in its two
 * `contenteditable="false"` slots: in the header, a list standing for any the card may draw there,
 * and in the footer the card's record of the options (`AttributeRecord`), whose rows hold no
 * paragraph, beside a body the footer renders, such as a reply, whose list items open with a
 * paragraph as the document's do. The block's own option list is folded out of sight, as the card
 * folds it while the caret is elsewhere.
 */
function decision(question: string, options: readonly string[]): string {
  const own = options.map((option) => `<li><p>${option}</p></li>`).join("");
  const recorded = options
    .map((option) => `<li data-selected="false"><span aria-hidden="true"></span>${option}</li>`)
    .join("");
  return (
    '<section data-proof-block-type="ask">' +
    '<div contenteditable="false" data-dispatch-ask-header><ul><li>Decision</li></ul></div>' +
    `<div data-proof-block-content><p>${question}</p><ul style="display: none">${own}</ul></div>` +
    '<div contenteditable="false" data-dispatch-ask-footer>' +
    `<div data-dispatch-ask-record><ul aria-label="Options">${recorded}</ul></div>` +
    "<div><ul><li><p>A reply's own item</p></li></ul></div>" +
    "</div></section>"
  );
}

/**
 * A document's editor root as ProseMirror draws it, editable or read-only: an ordered list from 4
 * with an empty item two levels down, a bullet list with an empty item, a callout whose content
 * holds a list and a decision (that decision's slots stand inside the callout's content slot), a
 * non-editable node view whose explicitly editable content holds a list, and a decision.
 */
function editorRoot(testId: string, editable: boolean): string {
  return (
    `<div aria-label="Document editor" contenteditable="${editable}" data-testid="${testId}" role="textbox">` +
    '<ol start="4"><li><p>Ordered first</p></li><li><p>Ordered second</p>' +
    "<ul><li><p>Child</p><ol><li><p>Grandchild</p></li><li><p><br></p></li></ol></li></ul></li>" +
    "<li><p>Ordered third</p></li></ol>" +
    "<ul><li><p>Before empty</p></li><li><p><br></p></li><li><p>After empty</p></li></ul>" +
    '<section data-proof-block-type="callout">' +
    '<header contenteditable="false" data-proof-block-summary><ul><li>callout</li></ul></header>' +
    "<div data-proof-block-content>" +
    "<ul><li><p>Callout item</p><ul><li><p>Callout child</p></li></ul></li></ul>" +
    decision("Inner question?", ["Yes: go on", "No: stop here"]) +
    "</div></section>" +
    '<div contenteditable="false"><div contenteditable="true">' +
    "<ul><li><p>Editable view item</p></li></ul></div></div>" +
    decision("Outer question?", ["First option", "Second option"]) +
    "</div>"
  );
}

// One row, not one per root or scope: each row of this file runs on the pull-request lane, which
// holds a row budget (e2e/__tests__/pull-request-lane.test.ts).
test("listItems reads a document's items and no list of a block's slots, editable or read-only, whole or in a block @pr", async ({
  page,
}) => {
  await page.setContent(
    `<!doctype html><html><body>${editorRoot("editable", true)}${editorRoot("read-only", false)}</body></html>`
  );
  const inCallout: Item[] = [
    ["Callout item", null],
    ["Callout child", "Callout item"],
    ["Yes: go on", null],
    ["No: stop here", null],
  ];
  const options: Item[] = [
    ["First option", null],
    ["Second option", null],
  ];
  const whole: Item[] = [
    ["Ordered first", null, 4],
    ["Ordered second", null, 5],
    ["Child", "Ordered second"],
    ["Grandchild", "Child", 1],
    ["", "Child", 2],
    ["Ordered third", null, 6],
    ["Before empty", null],
    ["", null],
    ["After empty", null],
    ...inCallout,
    ["Editable view item", null],
    ...options,
  ];
  for (const root of [page.getByTestId("editable"), page.getByTestId("read-only")]) {
    // What the page draws, asserted so the reading below has these to leave out and keep: nine
    // list items in the blocks' slots, and the decisions' own options out of sight.
    const slots =
      "[data-proof-block-summary], [data-dispatch-ask-header], [data-dispatch-ask-footer]";
    await expect(root.locator(slots).locator("li")).toHaveCount(9);
    const hiddenOptions = root.locator("[data-proof-block-content] > ul[style] > li");
    await expect(hiddenOptions).toHaveCount(4);
    await expect(hiddenOptions.first()).toBeHidden();
    expect(await listItems(root)).toEqual(whole);
    const outer = root.locator('[data-proof-block-type="ask"]', { hasText: "Outer question?" });
    expect(await listItems(root.locator('[data-proof-block-type="callout"]'))).toEqual(inCallout);
    expect(await listItems(outer)).toEqual(options);
  }
  // A scope that matches nothing reads at once. One that matches both roots, or a block and a
  // block inside it, reads each item once, in document order.
  expect(await listItems(page.locator('[data-proof-block-type="table"]'))).toEqual([]);
  expect(await listItems(page.getByRole("textbox", { name: "Document editor" }))).toEqual([
    ...whole,
    ...whole,
  ]);
  expect(await listItems(page.getByTestId("editable").locator("[data-proof-block-type]"))).toEqual([
    ...inCallout,
    ...options,
  ]);
});
