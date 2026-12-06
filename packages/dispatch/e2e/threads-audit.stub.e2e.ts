/** @stack stub
 *  The Threads audit's own controls: `auditThreads` (`e2e/threads-audit.ts`) reads small pages
 *  this file writes into the browser with `page.setContent`, so the rows need no answer at all -
 *  no recording, no server, no seed - and run with the stubbed layer
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). They hold its `gap` rule to the
 *  design's Part 5, 21.2 rules 1 and 2 as the audit reads them
 *  (dispatch://INFRA-6935/comment/8fda524a-2003-42a3-931e-7b3c41b8dc2f,
 *  dispatch://INFRA-6935/comment/6727604c-1aa3-48b7-8a0e-678d63a6e8ad,
 *  dispatch://INFRA-6935/comment/a4781102-9861-4f29-ae39-56e40509eafa): the one 2 px it takes is
 *  the top margin that sets an exact 16 px mark, of any kind of element, beside the first 20 px
 *  line of the words next to it; a margin on either side is measured as one on top or under is; a
 *  margin whose computed value is `auto` is free space and not measured, where a fixed one of the
 *  same width is; and the exact 28 px named indent is taken at eight places alone, at their depth:
 *  an entry's words, a reply, a reply's box, a row's first line, a row's metadata line, the
 *  quotation, the quotation's document and expansion controls, and an entry's parent-author line.
 *  Each counterexample is drawn and must be reported by its rule, its element, its property and
 *  its value; each allowed case is drawn and must report nothing. */
import { expect, type Page } from "@playwright/test";

import { stubbed } from "./stub/stub-test";
import { type AuditFinding, auditThreads } from "./threads-audit";

// No row takes a `scene`, so no seed ever runs and no recording is read or written.
const test = stubbed(async () => ({}));

/** Draws `body` as the Threads view the audit reads, its words 14 px on 20 px lines as the page
 *  sets them, and audits it with a fine pointer. */
async function audit(page: Page, body: string): Promise<AuditFinding[]> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.setContent(
    `<!doctype html><html><body style="margin: 0; font: 14px/20px sans-serif"><div data-issue-page><section aria-label="Threads">${body}</section></div></body></html>`
  );
  return await auditThreads(page, { coarse: false });
}

/** A 16 px mark's box, set 2 px down: (20 - 16) / 2 beside a 20 px line. */
const SET_DOWN = "flex: none; height: 16px; margin: 2px 0 0; width: 16px";

/** A 16 px icon, drawn as `style` sets it. */
function icon(style: string, mark = ""): string {
  return `<svg ${mark} style="${style}" viewBox="0 0 16 16"><path d="M2 2h12v12H2z"></path></svg>`;
}

/** `mark` beside `words`, both at the top of one row, 8 px apart: an option's row of the ask
 *  card (`AskOptionRow.tsx`) and an icon's row beside its words. */
function beside(mark: string, words: string): string {
  return `<div style="align-items: flex-start; column-gap: 8px; display: flex">${mark}${words}</div>`;
}

test("the audit takes rule 2's one 2 px: a 16 px radio, checkbox or icon set 2 px down beside the first 20 px line of its words @pr", async ({
  page,
}) => {
  const findings = await audit(
    page,
    [
      beside(
        `<input data-case="radio" name="pick" style="${SET_DOWN}" type="radio">`,
        "<span>One option of a question</span>"
      ),
      beside(
        `<input data-case="checkbox" style="${SET_DOWN}" type="checkbox">`,
        "<span>One option of several</span>"
      ),
      beside(icon(SET_DOWN, 'data-case="icon"'), "<span>Words beside an icon</span>"),
    ].join("")
  );
  expect(findings).toEqual([]);
});

test("the audit reports a margin off the scale on either side, by its side and its value @pr", async ({
  page,
}) => {
  const findings = await audit(
    page,
    `<div style="column-gap: 8px; display: flex">
      <span data-case="left" style="margin-left: 6px">Left</span>
      <span data-case="right" style="margin-right: 10px">Right</span>
      <span data-case="on-scale" style="margin-left: 8px; margin-right: 16px">On the scale</span>
    </div>`
  );
  expect(findings).toEqual([
    { detail: "marginLeft 6px", element: 'span[data-case="left"] "Left"', rule: "gap" },
    { detail: "marginRight 10px", element: 'span[data-case="right"] "Right"', rule: "gap" },
  ]);
});

test("the audit reports a 2 px that sets no 16 px mark on a 20 px line, though a 16 px icon stands beside it @pr", async ({
  page,
}) => {
  const findings = await audit(
    page,
    [
      // The words set 2 px down beside an icon, rather than the icon beside the words.
      beside(
        icon("flex: none; height: 16px; width: 16px"),
        '<span data-case="nudged" style="margin-top: 2px">Words set down by 2 px</span>'
      ),
      // 2 px between an icon and its words.
      `<div data-case="tight" style="column-gap: 2px; display: flex">${icon("flex: none; height: 16px; width: 16px")}<span>Two pixels from an icon</span></div>`,
      // An icon set 2 px down beside words on a 24 px line, whose middle that misses.
      beside(
        icon(SET_DOWN, 'data-case="tall-line"'),
        '<span style="line-height: 24px">Words on a 24 px line</span>'
      ),
    ].join("")
  );
  expect(findings).toEqual([
    {
      detail: "marginTop 2px",
      element: 'span[data-case="nudged"] "Words set down by 2 px"',
      rule: "gap",
    },
    {
      detail: "columnGap 2px",
      element: 'div[data-case="tight"] "Two pixels from an icon"',
      rule: "gap",
    },
    { detail: "marginTop 2px", element: 'svg[data-case="tall-line"]', rule: "gap" },
  ]);
});

test("the audit reports the 2 px that sets a mark of another size beside a 20 px line @pr", async ({
  page,
}) => {
  const findings = await audit(
    page,
    [
      beside(
        `<svg data-case="twenty" style="flex: none; height: 20px; margin: 2px 0 0; width: 20px" viewBox="0 0 20 20"><path d="M2 2h16v16H2z"></path></svg>`,
        "<span>Words beside a 20 px mark</span>"
      ),
      beside(
        `<input data-case="fourteen" style="flex: none; height: 14px; margin: 2px 0 0; width: 14px" type="checkbox">`,
        "<span>Words beside a 14 px box</span>"
      ),
      // A mark the scale's rounding would read as 16 px, which no exact 16 px mark is.
      beside(
        `<input data-case="near-sixteen" style="flex: none; height: 15.6px; margin: 2px 0 0; width: 15.6px" type="checkbox">`,
        "<span>Words beside a 15.6 px box</span>"
      ),
    ].join("")
  );
  // The 20 px icon is also off the icon rule's 16 px. The gap rule's findings are read apart from
  // every other rule's, so a finding of another rule can neither stand in for them nor hide them.
  expect(findings.filter((finding) => finding.rule === "gap")).toEqual([
    { detail: "marginTop 2px", element: 'svg[data-case="twenty"]', rule: "gap" },
    { detail: "marginTop 2px", element: 'input[data-case="fourteen"]', rule: "gap" },
    { detail: "marginTop 2px", element: 'input[data-case="near-sixteen"]', rule: "gap" },
  ]);
});

test("the audit takes a margin whose computed value is `auto`, and reports a fixed margin of the same width @pr", async ({
  page,
}) => {
  const findings = await audit(
    page,
    `<div style="display: flex; width: 400px"><span data-case="auto" style="margin-left: auto; width: 100px">Pushed</span></div>
    <div style="display: flex; width: 400px"><span data-case="fixed" style="margin-left: 300px; width: 100px">Set</span></div>`
  );
  // The free space the auto margin takes is the fixed margin's own width.
  await expect(page.locator('[data-case="auto"]')).toHaveCSS("margin-left", "300px");
  expect(findings).toEqual([
    { detail: "marginLeft 300px", element: 'span[data-case="fixed"] "Set"', rule: "gap" },
  ]);
});

/** A list of a record's entries as `ThreadRecord` draws it: no list marks, no inset. */
const ENTRIES = '<ol style="list-style: none; margin: 0; padding: 0">';

test("the audit takes the 28 px named indent at each of its eight places: an entry's words and parent-author line, a reply at its depth, a reply's box one deeper, a row's first line and metadata line, the quotation and its controls @pr", async ({
  page,
}) => {
  const findings = await audit(
    page,
    `${ENTRIES}
      <li data-depth="0" data-thread-entry="root"><span>Root</span><p data-thread-parent="" style="margin: 0 0 0 28px">In reply to someone</p><div data-thread-words="" style="margin-left: 28px">Root words</div></li>
      <li data-depth="1" data-thread-entry="reply" style="margin-left: 28px"><span>Reply</span><div data-thread-words="" style="margin-left: 28px">Reply words</div></li>
      <li data-depth="2" data-thread-entry="deeper" style="margin-left: 56px"><span>Deeper</span></li>
      <li data-thread-box="reply" style="margin-left: 56px"><span>Box under the reply</span></li>
    </ol>
    <div data-thread-row="row"><span data-thread-first-line="" style="display: block; margin-left: 28px">A row's first line</span><span data-thread-meta="" style="display: flex; margin-left: 28px">Its metadata</span></div>
    <blockquote data-thread-quote="" style="margin: 0 0 0 28px">The quoted words</blockquote>
    <div data-thread-quote-links="" style="margin-left: 28px">In the document</div>`
  );
  expect(findings).toEqual([]);
});

test("the audit reports a 28 px margin the indent does not name, and the indent at a wrong depth @pr", async ({
  page,
}) => {
  const findings = await audit(
    page,
    `${ENTRIES}
      <li data-depth="0" data-thread-entry="root"><p data-case="unnamed" style="margin: 0 0 0 28px">Named above the words</p><div data-thread-words="" style="margin-left: 28px">Root words</div></li>
      <li data-depth="1" data-thread-entry="deep" style="margin-left: 56px"><div data-thread-words="" style="margin-left: 56px">Deep words</div></li>
      <li data-thread-box="deep" style="margin-left: 28px"><span>Box</span></li>
      <li data-depth="0" data-thread-entry="near"><div data-thread-words="" style="margin-left: 28.4px">Near words</div></li>
    </ol>`
  );
  expect(findings).toEqual([
    {
      detail: "marginLeft 28px",
      element: 'p[data-case="unnamed"] "Named above the words"',
      rule: "gap",
    },
    {
      detail: "marginLeft 56px",
      element: 'li[data-depth="1"][data-thread-entry="deep"] "Deep words"',
      rule: "gap",
    },
    {
      detail: "marginLeft 56px",
      element: 'div[data-thread-words] "Deep words"',
      rule: "gap",
    },
    { detail: "marginLeft 28px", element: 'li[data-thread-box="deep"] "Box"', rule: "gap" },
    // A margin the scale's rounding would read as the indent, which no exact 28 px indent is.
    { detail: "marginLeft 28.4px", element: 'div[data-thread-words] "Near words"', rule: "gap" },
  ]);
});
