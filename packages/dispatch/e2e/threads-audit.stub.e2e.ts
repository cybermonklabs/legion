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
 *  A quotation takes the indent as left padding with no left margin; the others as a left margin.
 *  Each counterexample is drawn and must be reported by its rule, its element, its property and
 *  its value; each allowed case is drawn and must report nothing. So too for each value the
 *  layouts name as drawn as built (their section 4.3, "What stands, and why"), which the audit
 *  takes where its stand names it and nowhere else: inside the ask card (S2), a `MultiSelect`'s
 *  option of two lines (S5), a text field's 16 px words under 1280 px (S9), and `main`'s bar and
 *  the two panels it portals out of itself (S24). */
import { expect, type Page } from "@playwright/test";

import { stubbed } from "./stub/stub-test";
import { type AuditFinding, auditThreads } from "./threads-audit";

// No row takes a `scene`, so no seed ever runs and no recording is read or written.
const test = stubbed(async () => ({}));

/** Draws `body` as the Threads view the audit reads, its words 14 px on 20 px lines as the page
 *  sets them, with `panels` beside the page as the panels a view portals out of it, and audits it
 *  in a window `width` px wide, 1440 unless named, with a fine pointer unless `coarse`. */
async function audit(
  page: Page,
  body: string,
  {
    coarse = false,
    panels = "",
    width = 1440,
  }: { readonly coarse?: boolean; readonly panels?: string; readonly width?: number } = {}
): Promise<AuditFinding[]> {
  await page.setViewportSize({ height: 900, width });
  await page.setContent(
    `<!doctype html><html><body style="margin: 0; font: 14px/20px sans-serif"><div data-issue-page><section aria-label="Threads">${body}</section></div>${panels}</body></html>`
  );
  return await auditThreads(page, { coarse });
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

/** A list of a record's entries as `ThreadRecord` draws it: no list marks, no inset. */
const ENTRIES = '<ol style="list-style: none; margin: 0; padding: 0">';

/** A button in the page's type with none of the browser's own border, padding or margin. */
const BUTTON = "border: 0; font: inherit; margin: 0; padding: 0 8px";

/** Values off Threads' scale, each element marked `<prefix>-…`: 15 px words, a 32 px send, a 6 px
 *  margin and a 20 px icon. */
function offScale(prefix: string): string {
  return [
    `<span data-case="${prefix}-words" style="font-size: 15px">Asked</span>`,
    `<button data-case="${prefix}-send" style="${BUTTON}; height: 32px">Answer</button>`,
    `<div data-case="${prefix}-set-down" style="margin-top: 6px">Set</div>`,
    icon("flex: none; height: 20px; width: 20px", `data-case="${prefix}-mark"`),
  ].join("");
}

/** A row of a `MultiSelect`'s list as it draws one (`MultiSelect.tsx`'s `optionRow`): its words
 *  12 px in from its sides, 72 px of them to a line, so "Builder session" takes two lines. */
const OPTION = `${BUTTON}; align-items: center; box-sizing: border-box; display: flex; min-height: 28px; padding: 0 12px; text-align: left; width: 96px`;

/** A text field and a line of words, each at 16 px, the field's padding on the scale. */
const SIXTEEN = [
  '<textarea data-case="field" style="box-sizing: border-box; display: block; font: 16px/20px sans-serif; height: 40px; margin: 0; padding: 8px; width: 200px">Words</textarea>',
  '<span data-case="words" style="font-size: 16px">Words</span>',
].join("");

/** A control of `main`'s bar at the bar's 28 px. */
const BAR_BUTTON = `${BUTTON}; height: 28px`;

/** A control of a panel the bar portals out of itself, at `comfortable`'s 44 px, its words 6 px
 *  from what follows them, as the bar's buttons draw theirs (`bar-look.tsx`'s `BUTTON`). */
const PANEL_BUTTON = `${BUTTON}; align-items: center; column-gap: 6px; display: inline-flex; height: 44px`;

/** The bar's switch, its parts 2 px apart, and a line of two parts 2 px apart outside the bar. */
const TWO_PX = [
  '<div data-control="control-row">',
  '<fieldset data-control="segmented-control" style="border: 0; column-gap: 2px; display: flex; margin: 0; min-inline-size: 0; padding: 0"><span>All</span><span>Mine</span></fieldset>',
  "</div>",
  '<div data-case="loose" style="column-gap: 2px; display: flex"><span>Two</span><span>Parts</span></div>',
].join("");

test("the Threads audit takes allowed cases and reports counterexamples @pr", async ({ page }) => {
  await test.step("the audit takes rule 2's one 2 px: a 16 px radio, checkbox or icon set 2 px down beside the first 20 px line of its words", async () => {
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

  await test.step("the audit reports a margin off the scale on either side, by its side and its value", async () => {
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

  await test.step("the audit reports a 2 px that sets no 16 px mark on a 20 px line, though a 16 px icon stands beside it", async () => {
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

  await test.step("the audit reports the 2 px that sets a mark of another size beside a 20 px line", async () => {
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

  await test.step("the audit takes a margin whose computed value is `auto`, and reports a fixed margin of the same width", async () => {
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

  await test.step("the audit takes the 28 px named indent at each of its eight places: an entry's words and parent-author line, a reply at its depth, a reply's box one deeper, a row's first line and metadata line, the quotation and its controls", async () => {
    const findings = await audit(
      page,
      `${ENTRIES}
      <li data-depth="0" data-thread-entry="root"><span>Root</span><p data-thread-parent="" style="margin: 0 0 0 28px">In reply to someone</p><div data-thread-words="" style="margin-left: 28px">Root words</div></li>
      <li data-depth="1" data-thread-entry="reply" style="margin-left: 28px"><span>Reply</span><div data-thread-words="" style="margin-left: 28px">Reply words</div></li>
      <li data-depth="2" data-thread-entry="deeper" style="margin-left: 56px"><span>Deeper</span></li>
      <li data-thread-box="reply" style="margin-left: 56px"><span>Box under the reply</span></li>
    </ol>
    <div data-thread-row="row"><span data-thread-first-line="" style="display: block; margin-left: 28px">A row's first line</span><span data-thread-meta="" style="display: flex; margin-left: 28px">Its metadata</span></div>
    <blockquote data-thread-quote="" style="margin: 0; padding-left: 28px; position: relative"><span aria-hidden="true" style="bottom: 0; left: 0; position: absolute; top: 0; width: 2px"></span>The quoted words</blockquote>
    <div data-thread-quote-links="" style="margin-left: 28px">In the document</div>`
    );
    expect(findings).toEqual([]);
  });

  await test.step("the audit reports a 28 px margin the indent does not name, and the indent at a wrong depth", async () => {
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

  await test.step("the audit reports a quote's wrong or doubled indent, and 28 px padding outside a quote", async () => {
    const findings = await audit(
      page,
      [
        '<blockquote data-thread-quote="" style="margin: 0; padding-left: 24px">Wrong column</blockquote>',
        '<blockquote data-thread-quote="" style="margin: 0 0 0 28px; padding-left: 28px">Doubled column</blockquote>',
        '<blockquote data-thread-quote="" style="margin: 0 0 0 4px; padding-left: 24px">Shifted bar</blockquote>',
        '<div data-case="unnamed-padding" style="padding-left: 28px">Outside a quote</div>',
      ].join("")
    );
    expect(findings).toEqual([
      {
        detail: "paddingLeft 24px",
        element: 'blockquote[data-thread-quote] "Wrong column"',
        rule: "gap",
      },
      {
        detail: "marginLeft 28px",
        element: 'blockquote[data-thread-quote] "Doubled column"',
        rule: "gap",
      },
      {
        detail: "paddingLeft 24px",
        element: 'blockquote[data-thread-quote] "Shifted bar"',
        rule: "gap",
      },
      {
        detail: "marginLeft 4px",
        element: 'blockquote[data-thread-quote] "Shifted bar"',
        rule: "gap",
      },
      {
        detail: "paddingLeft 28px",
        element: 'div[data-case="unnamed-padding"] "Outside a quote"',
        rule: "gap",
      },
    ]);
  });

  await test.step("the audit leaves the values inside an ask card's root to the card's own audit (S2), and reports them in Threads' own parts, the frame around the card among them", async () => {
    const findings = await audit(
      page,
      `<div data-case="frame" style="padding-left: 6px"><article data-ask-card="ask-1">${offScale("card")}</article></div>${offScale("own")}`
    );
    expect(findings).toEqual([
      {
        detail: "paddingLeft 6px",
        element: 'div[data-case="frame"] "AskedAnswerSet"',
        rule: "gap",
      },
      { detail: "font-size 15px", element: 'span[data-case="own-words"] "Asked"', rule: "type" },
      {
        detail: "32 px tall, not 28 px",
        element: 'button[data-case="own-send"] "Answer"',
        rule: "control",
      },
      { detail: "marginTop 6px", element: 'div[data-case="own-set-down"] "Set"', rule: "gap" },
      { detail: "20 by 20 px", element: 'svg[data-case="own-mark"]', rule: "icon" },
    ]);
  });

  await test.step("under a coarse pointer the ask card's own audit holds its targets (S2), while Threads' own targets stay at least 44 px square", async () => {
    const button = `${BUTTON}; height: 36px; width: 32px`;
    expect(
      await audit(
        page,
        `<article data-ask-card="ask-1"><button style="${button}">×</button></article><button data-case="own-target" style="${button}">×</button>`,
        { coarse: true }
      )
    ).toEqual([
      {
        detail: "a 32 by 36 px target",
        element: 'button[data-case="own-target"] "×"',
        rule: "target",
      },
    ]);
  });

  await test.step("the audit takes a `MultiSelect` option whose words run to two lines (S5), and reports an option of one line and a button that is no option at the same heights", async () => {
    const findings = await audit(
      page,
      [
        '<div id="chooser-options" role="listbox">',
        `<button data-case="two-lines" role="option" style="${OPTION}"><span class="flex-1">Builder session</span></button>`,
        `<button data-case="one-line" role="option" style="${OPTION}; height: 41px"><span class="flex-1">Quiet</span></button>`,
        "</div>",
        `<button data-case="no-option" style="${OPTION}"><span class="flex-1">Builder session</span></button>`,
      ].join("")
    );
    expect(findings).toEqual([
      {
        detail: "41 px tall, not 28 px",
        element: 'button[data-case="one-line"][role="option"] "Quiet"',
        rule: "control",
      },
      {
        detail: "40 px tall, not 28 px",
        element: 'button[data-case="no-option"] "Builder session"',
        rule: "control",
      },
    ]);
  });

  await test.step("under 1280 px the audit takes a text field's 16 px words (S9), and reports 16 px words that stand in no field", async () => {
    expect(await audit(page, SIXTEEN, { width: 1024 })).toEqual([
      { detail: "font-size 16px", element: 'span[data-case="words"] "Words"', rule: "type" },
    ]);
  });

  await test.step("from 1280 px the audit reports a text field's 16 px words", async () => {
    expect(await audit(page, SIXTEEN)).toEqual([
      { detail: "font-size 16px", element: 'textarea[data-case="field"] "Words"', rule: "type" },
      { detail: "font-size 16px", element: 'span[data-case="words"] "Words"', rule: "type" },
    ]);
  });

  await test.step("the audit takes `main`'s bar's own sizes (S24) in the bar and in the two panels it portals out of itself, and reports them anywhere else", async () => {
    const findings = await audit(
      page,
      [
        '<div data-control="control-row">',
        // The phone bar: its name at 16 px, its 20 px shape, and Thread options with its 10 px badge,
        // which names the panel it opens.
        '<header data-threads-phone-bar="" style="align-items: center; display: flex">',
        '<span data-threads-phone-choice="" style="font-size: 16px">Mine</span>',
        icon("flex: none; height: 20px; width: 20px"),
        `<button aria-controls="options" aria-expanded="true" aria-haspopup="dialog" style="${BAR_BUTTON}">Thread options<span aria-hidden="true" class="absolute" style="font-size: 10px">1</span></button>`,
        '<span aria-hidden="true" style="font-size: 16px">+</span>',
        "</header>",
        // Filter, open, whose panel bears its label; and a 20 px shape outside the phone bar.
        `<button aria-expanded="true" aria-haspopup="dialog" data-control="panel-trigger" style="${BAR_BUTTON}">Filter · 2</button>`,
        icon("flex: none; height: 20px; width: 20px", 'data-case="wide-shape"'),
        '<span data-case="bar-words" style="font-size: 16px">Other words</span>',
        "</div>",
        '<span data-case="badge" style="font-size: 10px">1</span>',
      ].join(""),
      {
        panels: [
          // The phone's options panel: a switch part with its count, and a 6 px that is no
          // button's gap and no count's side.
          '<div aria-label="Thread options" id="options" role="dialog">',
          `<fieldset data-control="segmented-control" style="border: 0; margin: 0; padding: 0"><button style="${PANEL_BUTTON}">Waiting on me<span style="padding: 0 6px">25</span></button></fieldset>`,
          '<div data-case="field" style="padding-left: 6px">Kind</div>',
          "</div>",
          `<div aria-label="Filter" role="dialog"><button data-control="panel-trigger" style="${PANEL_BUTTON}">Kind</button></div>`,
          // A panel the bar did not open.
          `<div aria-label="Agent" role="dialog"><button data-case="loose" style="${PANEL_BUTTON}">Agent</button></div>`,
        ].join(""),
      }
    );
    expect(findings).toEqual([
      { detail: "20 by 20 px", element: 'svg[data-case="wide-shape"]', rule: "icon" },
      {
        detail: "font-size 16px",
        element: 'span[data-case="bar-words"] "Other words"',
        rule: "type",
      },
      { detail: "font-size 10px", element: 'span[data-case="badge"] "1"', rule: "type" },
      { detail: "paddingLeft 6px", element: 'div[data-case="field"] "Kind"', rule: "gap" },
      { detail: "columnGap 6px", element: 'button[data-case="loose"] "Agent"', rule: "gap" },
      {
        detail: "44 px tall, not 28 px",
        element: 'button[data-case="loose"] "Agent"',
        rule: "control",
      },
    ]);
  });

  await test.step("under a coarse pointer the audit takes the 2 px column gap of the bar's switch (S24), and reports it under a fine pointer and outside the bar", async () => {
    const loose = {
      detail: "columnGap 2px",
      element: 'div[data-case="loose"] "TwoParts"',
      rule: "gap",
    };
    expect(await audit(page, TWO_PX, { coarse: true })).toEqual([loose]);
    expect(await audit(page, TWO_PX)).toEqual([
      {
        detail: "columnGap 2px",
        element: 'fieldset[data-control="segmented-control"] "AllMine"',
        rule: "gap",
      },
      loose,
    ]);
  });
});
