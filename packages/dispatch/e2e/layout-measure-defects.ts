/** What the layout instrument's first own row draws and reads (`e2e/layout-measure.stub.e2e.ts`,
 *  "a layout reading reports each breach once and fails where it must"), and the helpers only
 *  that row uses: each defect the layout rule names with the breach it must be reported as
 *  (`defects`), every case the rule allows on one page (`allowed`), the font stacks the pin leaves
 *  open with why (`OVERRIDDEN_STACKS`) and the walk that finds an unpinned one (`unpinnedStacks`),
 *  the drawing and reading of one page (`measure`), the closed groups its `openCappedGroups` step
 *  opens (`closedGroups`), and how long its settle step holds each read and mark (`HOLD_MS`). The
 *  row itself, with every assertion, stays in the spec file. */
import type { Page } from "@playwright/test";

import type { LayoutFailure } from "./layout-judges";
import { type LayoutBreach, type LayoutReading, measureLayout } from "./layout-measure";
import { ONE_PIXEL_PNG } from "./one-pixel-png";

/** Words enough to run past any box below. */
export const LONG =
  "a line of words much wider than the box it is drawn in, with no place to break it";

/** An 80-character path with no space, which no line of a narrow box can hold; the browser may
 *  break it at its hyphens. */
const PATH = "packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh";

/** A 75-character path with no space and no hyphen, which the browser does not break. */
const BARE_PATH = "packages/dispatch/e2e/acceptance/convertedverificationcheckwithalongpath.sh";

/** A one-pixel picture, drawn as wide as an `img` is told to be. */
const PIXEL = `data:image/png;base64,${ONE_PIXEL_PNG}`;

/** `count` spans, each one entry of a group. */
export function entries(count: number): string {
  return Array.from({ length: count }, (_, index) => `<span>entry ${index + 1}</span>`).join(" ");
}

/** What names each failure of `judgeReading`, without its message: its type and its place, and
 *  for a breach its kind, locator and count. */
export function failureIdentities(failures: readonly LayoutFailure[]): unknown[] {
  return failures.map((failure) =>
    failure.type === "breach"
      ? {
          count: failure.count,
          element: failure.element,
          kind: failure.kind,
          place: failure.place,
          type: failure.type,
        }
      : { place: failure.place, type: failure.type }
  );
}

/** Draws `body` as a page's own region at a phone's width, and reads it as a layout row reads a
 *  page. */
export async function measure(page: Page, body: string): Promise<LayoutReading> {
  await page.setViewportSize({ height: 900, width: 360 });
  await page.setContent(
    `<!doctype html><html><body style="margin: 0"><main data-testid="main-content">${body}</main></body></html>`
  );
  return await page.evaluate(measureLayout);
}

/** A row of chips that scrolls sideways: the defect the judgement controls of
 *  `e2e/layout-measure.stub.e2e.ts` list. */
export const chipStrip = {
  body: `<div data-testid="strip" style="overflow-x: auto; white-space: nowrap; width: 200px">${entries(12)}</div>`,
  kind: "box-scroll",
  locator: '[data-testid="strip"]',
  name: "a row of chips that scrolls sideways",
} as const;

/** Each defect the rule names, the page that draws it, and the breach it must be reported as. */
export const defects: readonly {
  readonly name: string;
  readonly body: string;
  readonly kind: LayoutBreach["kind"];
  readonly locator: string;
}[] = [
  {
    body: '<div data-testid="wide" style="height: 20px; width: 900px"></div>',
    kind: "page-scroll",
    locator: '[data-testid="wide"]',
    name: "a page wider than the viewport",
  },
  chipStrip,
  {
    body:
      '<div data-testid="mixed" style="overflow-x: auto; width: 200px">' +
      `<table><tr><td style="white-space: nowrap">${LONG}</td></tr></table>` +
      '<div style="width: 400px">a row of chips beside the table</div></div>',
    kind: "box-scroll",
    locator: '[data-testid="mixed"]',
    name: "a box that scrolls for a row beside its data table",
  },
  {
    // The box's own loose text runs past it beside a data table that does too: the table is
    // exempt and the text is not.
    body:
      `<div data-testid="loose" style="overflow-x: auto; white-space: nowrap; width: 200px">${LONG}` +
      `<table><tr><td style="white-space: nowrap">${LONG}</td></tr></table></div>`,
    kind: "box-scroll",
    locator: '[data-testid="loose"]',
    name: "a box that scrolls for its own text beside its data table",
  },
  {
    body:
      '<div data-testid="icons" style="display: flex; overflow-x: auto; width: 100px">' +
      '<svg height="20" style="flex-shrink: 0" width="300"></svg></div>',
    kind: "box-scroll",
    locator: '[data-testid="icons"]',
    name: "a box that scrolls for an inline svg icon",
  },
  {
    // The chip inside the cut block, through a span, is cut because the block is: one breach.
    body:
      '<div style="overflow: hidden; width: 200px">' +
      '<div data-testid="cut" style="height: 20px; width: 400px">a block wider than its box ' +
      '<span><b style="display: inline-block; margin-left: 100px">and a chip</b></span></div></div>',
    kind: "clipped",
    locator: '[data-testid="cut"]',
    name: "a block cut off by the box that clips it, and the chip it holds",
  },
  {
    // A truncating block wider than the box that cuts it: its ellipsis is drawn at its own edge,
    // which the box cuts away with the rest.
    body:
      '<div style="overflow: hidden; width: 100px">' +
      '<div data-testid="own-ellipsis" style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 300px">' +
      `${LONG}</div></div>`,
    kind: "clipped",
    locator: '[data-testid="own-ellipsis"]',
    name: "a truncating block its box cuts, ellipsis and all",
  },
  {
    body: `<div data-testid="cut-text" style="overflow: hidden; white-space: nowrap; width: 100px">${LONG}</div>`,
    kind: "clipped",
    locator: '[data-testid="cut-text"]',
    name: "a line of text its own box cuts with no ellipsis",
  },
  {
    // The Inbox card row's reply chip on production at 400 px: a pill that starts its truncating
    // span's line and is wider than the span, so it is pushed out of its row (point 2 of the
    // rule); the span's ellipsis stands in for text, not for a control.
    body:
      '<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 150px">' +
      '<span data-testid="chip" style="border-radius: 9999px; display: inline-flex">' +
      "Legion architect · INFRA-2969 replied</span></span>",
    kind: "clipped",
    locator: '[data-testid="chip"]',
    name: "a chip wider than the truncating box whose line it starts",
  },
  {
    // A row laid out from its end: the first of two 300 px buttons ends up left of the viewport,
    // where no scroll reaches, and the document is no wider than the viewport.
    body:
      '<div style="display: flex; justify-content: flex-end; width: 340px">' +
      '<button data-testid="first" style="flex-shrink: 0; width: 300px" type="button">first</button>' +
      '<button style="flex-shrink: 0; width: 300px" type="button">second</button></div>',
    kind: "clipped",
    locator: '[data-testid="first"]',
    name: "an element left of the viewport, which no scroll reaches",
  },
  {
    // A fixed box that runs past the viewport's right edge only: it is cut there, and a fixed
    // layer adds nothing to the page's width, so no page scroll reaches it.
    body: '<div data-testid="layer-box" style="height: 20px; left: 100px; position: fixed; top: 0; width: 400px"></div>',
    kind: "clipped",
    locator: '[data-testid="layer-box"]',
    name: "a box on a fixed layer past the viewport's right edge",
  },
  {
    // A two-line clamp whose first line is an 80-character path: the clamp draws its ellipsis
    // on its last line only, so the path is cut bare.
    body:
      '<p data-testid="clamp" style="-webkit-box-orient: vertical; -webkit-line-clamp: 2; display: -webkit-box; overflow: hidden; width: 200px">' +
      `${PATH} and the words of a second line that the clamp ends with its ellipsis</p>`,
    kind: "clipped",
    locator: '[data-testid="clamp"]',
    name: "a line-clamped box that cuts a line above its last",
  },
  {
    // A two-line clamp that holds "The first line, then" and a path with no space and no
    // hyphen: the text needs no more than its two lines, so the clamp hides none, draws no
    // ellipsis, and the path on its last line is cut bare.
    body:
      '<p data-testid="clamp-hides-none" style="-webkit-box-orient: vertical; -webkit-line-clamp: 2; display: -webkit-box; overflow: hidden; width: 200px">' +
      `The first line, then ${BARE_PATH}</p>`,
    kind: "clipped",
    locator: '[data-testid="clamp-hides-none"]',
    name: "a line-clamped box that hides no line and cuts its last",
  },
  {
    // A strip of pictures each narrower than the box: a row, which scrolls as one.
    body:
      '<div data-testid="thumbs" style="display: flex; overflow-x: auto; width: 200px">' +
      `${`<img alt="" height="40" src="${PIXEL}" style="flex-shrink: 0" width="40">`.repeat(12)}</div>`,
    kind: "box-scroll",
    locator: '[data-testid="thumbs"]',
    name: "a strip of pictures each narrower than the box that scrolls for them",
  },
  {
    // Three pictures each wider than the box, side by side: a row, which scrolls as one.
    body:
      '<div data-testid="wide-strip" style="display: flex; overflow-x: auto; width: 200px">' +
      `${`<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0" width="250">`.repeat(3)}</div>`,
    kind: "box-scroll",
    locator: '[data-testid="wide-strip"]',
    name: "a strip of pictures each wider than the box that scrolls for them",
  },
  {
    // One picture narrower than the box, pushed past its edge by the margin before it: the box
    // scrolls for the row, not for a picture too wide for it.
    body:
      '<div data-testid="pushed-picture" style="overflow-x: auto; width: 200px">' +
      `<img alt="" height="10" src="${PIXEL}" style="display: block; margin-left: 100px" width="150"></div>`,
    kind: "box-scroll",
    locator: '[data-testid="pushed-picture"]',
    name: "one picture narrower than the box, pushed past its edge",
  },
  {
    // A chip, then a picture wider than the box: the box scrolls for the row the chip begins.
    body:
      '<div data-testid="chip-then-picture" style="display: flex; overflow-x: auto; width: 200px">' +
      '<span style="flex-shrink: 0; width: 150px">a chip</span>' +
      `<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0" width="250"></div>`,
    kind: "box-scroll",
    locator: '[data-testid="chip-then-picture"]',
    name: "a chip, then a picture wider than the box",
  },
  {
    // A narrow picture, then a wide one: only the wide one runs past, but the box scrolls for both.
    body:
      '<div data-testid="narrow-then-wide" style="display: flex; overflow-x: auto; width: 200px">' +
      `<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0" width="50">` +
      `<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0" width="250"></div>`,
    kind: "box-scroll",
    locator: '[data-testid="narrow-then-wide"]',
    name: "a narrow picture, then a wide one",
  },
  {
    // A wide picture pushed further by a large margin: the box scrolls past what the picture needs.
    body:
      '<div data-testid="wide-pushed" style="display: flex; overflow-x: auto; width: 200px">' +
      `<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0; margin-left: 300px" width="250"></div>`,
    kind: "box-scroll",
    locator: '[data-testid="wide-pushed"]',
    name: "a wide picture pushed further by its margin",
  },
  {
    body: `<div data-layout-group="labels">${entries(11)}<button data-layout-more type="button">+1</button></div>`,
    kind: "group-over-cap",
    locator: '[data-layout-group="labels"]',
    name: "a closed group showing eleven entries",
  },
  {
    body: `<div data-layout-group="links" data-layout-max="3">${entries(4)}</div>`,
    kind: "group-over-cap",
    locator: '[data-layout-group="links"]',
    name: "a closed group past its own cap of three",
  },
  {
    // A group that raises its own cap past the rule's ten, and shows as many as it declares.
    body: `<div data-layout-group="checks" data-layout-max="11">${entries(11)}</div>`,
    kind: "group-over-cap",
    locator: '[data-layout-group="checks"]',
    name: "a group declaring a cap of eleven and showing eleven",
  },
  {
    body: `<div data-layout-group="roles" data-layout-max="abc">${entries(2)}</div>`,
    kind: "group-over-cap",
    locator: '[data-layout-group="roles"]',
    name: "a group declaring a cap that is no number",
  },
  {
    body: `<div data-layout-group="options" data-layout-max="0">${entries(0)}</div>`,
    kind: "group-over-cap",
    locator: '[data-layout-group="options"]',
    name: "a group declaring a cap of nought",
  },
  {
    // Three entries, each marked as a "+N" control as a copied list item would be: none of them
    // is counted, so the group would show any number while closed and pass.
    body:
      '<div data-layout-group="links">' +
      Array.from(
        { length: 3 },
        (_, index) => `<span data-layout-more>link ${index + 1}</span>`
      ).join("") +
      "</div>",
    kind: "group-over-cap",
    locator: '[data-layout-group="links"]',
    name: "a group with more than one child marked data-layout-more",
  },
  {
    // A code block may scroll its lines, not cut them.
    body: `<pre data-testid="cut-pre" style="overflow: hidden; width: 100px">${"x".repeat(100)}</pre>`,
    kind: "clipped",
    locator: '[data-testid="cut-pre"]',
    name: "a code block that cuts its text with no ellipsis",
  },
  {
    // An ellipsis stands in for text: a picture its box cuts loses what it does not stand for.
    body:
      '<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<img alt="" data-testid="cut-picture" height="10" src="${PIXEL}" width="300"></div>`,
    kind: "clipped",
    locator: '[data-testid="cut-picture"]',
    name: "a picture cut by a box whose ellipsis stands in for text",
  },
  {
    // A picture pushed out of its row by the chip before it, in a row with no ellipsis.
    body:
      '<div style="display: flex; overflow: hidden; width: 200px">' +
      '<span style="flex-shrink: 0; width: 150px">a chip</span>' +
      `<img alt="" data-testid="pushed-picture-out" height="10" src="${PIXEL}" style="flex-shrink: 0" width="100"></div>`,
    kind: "clipped",
    locator: '[data-testid="pushed-picture-out"]',
    name: "a picture pushed out of its row",
  },
  {
    // The cross-family review's probe: a fixed 100 px box whose own unspaced text runs past the
    // viewport, while the box itself fits.
    body: `<div data-testid="fixed-text" style="left: 10px; position: fixed; top: 0; white-space: nowrap; width: 100px">${"x".repeat(100)}</div>`,
    kind: "clipped",
    locator: '[data-testid="fixed-text"]',
    name: "a fixed box's own text that runs past the viewport",
  },
  {
    // A strip of chips in a table's cell: the table may scroll in its own box, the strip may not.
    body:
      '<table><tr><td><div data-testid="cell-strip" style="overflow-x: auto; width: 100px">' +
      '<span style="display: inline-block; width: 300px">a strip of chips</span></div></td></tr></table>',
    kind: "box-scroll",
    locator: '[data-testid="cell-strip"]',
    name: "a strip of chips that scrolls in a table's cell",
  },
  {
    // A strip of chips in a card of a board's lanes: the lanes may scroll, the card's strip may not.
    body:
      '<div data-layout-scroll="board" style="overflow-x: auto; width: 300px">' +
      '<div data-testid="card-strip" style="overflow-x: auto; width: 100px">' +
      '<span style="display: inline-block; width: 300px">a strip of chips</span></div></div>',
    kind: "box-scroll",
    locator: '[data-testid="card-strip"]',
    name: "a strip of chips that scrolls in a board's card",
  },
  {
    // An issue map's row of cards in a box that scrolls and is not marked as the map's own box:
    // only the mark lets a map wider than its tab scroll sideways (the same box, marked, is among
    // the allowed cases below).
    body:
      '<div data-testid="unmarked-map" style="overflow-x: auto; width: 200px">' +
      '<div style="display: flex; gap: 48px; width: max-content">' +
      '<a href="#map-1" style="display: block; width: 256px">MAP-1 Pin the toolchain</a>' +
      '<a href="#map-2" style="display: block; width: 256px">MAP-2 Sign the packages</a></div></div>',
    kind: "box-scroll",
    locator: '[data-testid="unmarked-map"]',
    name: "an issue map's row of cards in a box not marked as the map's",
  },
  {
    // An unmarked box that scrolls around a marked map wider than itself: the mark excuses the
    // map's own box alone, never a box around it.
    body:
      '<div data-testid="around-map" style="overflow-x: auto; width: 200px">' +
      '<div data-layout-scroll="map" style="overflow-x: auto; width: 400px">' +
      '<div style="display: flex; gap: 48px; width: max-content">' +
      '<a href="#map-1" style="display: block; width: 256px">MAP-1 Pin the toolchain</a>' +
      '<a href="#map-2" style="display: block; width: 256px">MAP-2 Sign the packages</a></div></div></div>',
    kind: "box-scroll",
    locator: '[data-testid="around-map"]',
    name: "an unmarked box that scrolls around a marked map wider than itself",
  },
  {
    // A strip of chips in a card of a marked map: the map's box may scroll, the card's strip may not.
    body:
      '<div data-layout-scroll="map" style="overflow-x: auto; width: 300px">' +
      '<div data-testid="map-strip" style="overflow-x: auto; width: 100px">' +
      '<span style="display: inline-block; width: 300px">a strip of chips</span></div></div>',
    kind: "box-scroll",
    locator: '[data-testid="map-strip"]',
    name: "a strip of chips that scrolls in a marked map's card",
  },
  {
    // A chip inside an inline span the box's ellipsis excuses: the span's text is the ellipsis's
    // to stand in for, the chip is still pushed out of its row.
    body:
      '<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 150px">' +
      '<span>Reply from a long sender name <span data-testid="chip-in-span" style="display: inline-flex">' +
      "Legion architect · INFRA-2969 replied</span></span></span>",
    kind: "clipped",
    locator: '[data-testid="chip-in-span"]',
    name: "a chip inside an inline span a truncating box excuses",
  },
  {
    // Text in a block child of a truncating box: the box's ellipsis stands in for its own inline
    // text alone, so the block's line is cut bare.
    body:
      '<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<div data-testid="block-text">${"x".repeat(100)}</div></div>`,
    kind: "clipped",
    locator: '[data-testid="block-text"]',
    name: "text in a block child of a truncating box",
  },
  {
    // A span in a block child of a truncating box: it draws in the block's lines, which the box's
    // ellipsis does not reach (`text-overflow` is not inherited), so it is cut bare.
    body:
      '<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<div><span data-testid="span-in-block">${LONG}</span></div></div>`,
    kind: "clipped",
    locator: '[data-testid="span-in-block"]',
    name: "a span in a block child of a truncating box",
  },
  {
    // The same in a flex row: the `min-w-0` item shrinks to the row, and its span draws in the
    // item's lines; a flex container has no lines for its ellipsis.
    body:
      '<div style="display: flex; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<div style="min-width: 0"><span data-testid="span-in-flex-item">${LONG}</span></div></div>`,
    kind: "clipped",
    locator: '[data-testid="span-in-flex-item"]',
    name: "a span in a min-width-0 flex item of a truncating box",
  },
  {
    // A highlighted line of a code block whose overflow is visible: the block cuts nothing, so the
    // box around it cuts the highlight's span, and that box's ellipsis does not reach the block's
    // lines.
    body:
      '<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<pre style="margin: 0"><span data-testid="highlight-in-pre">${LONG}</span></pre></div>`,
    kind: "clipped",
    locator: '[data-testid="highlight-in-pre"]',
    name: "a highlighted span of a code block a truncating box cuts",
  },
];

/** Every case the rule allows, on one page: none of them may be reported. */
export const allowed = [
  `<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">${LONG}</span>`,
  `<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">Opened by <a href="#x">${LONG}</a></span>`,
  `<pre style="overflow-x: auto; width: 200px">${LONG}</pre>`,
  `<div style="overflow-x: auto; width: 200px"><pre>${LONG}</pre></div>`,
  // A highlighted code block that scrolls its own lines: its spans are its own to scroll.
  `<pre style="overflow-x: auto; width: 200px"><span>${LONG}</span> <span>${LONG}</span></pre>`,
  // A truncating block inside a truncating box, Tailwind's most common nested truncation: the
  // inner block clips its own text and draws its own ellipsis.
  `<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px"><div style="overflow: hidden; text-overflow: ellipsis">${LONG}</div></div>`,
  // A link in a wrapper that draws no box (`display: contents`): it draws in the box's own lines.
  `<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px"><span style="display: contents"><a href="#x">${LONG}</a></span></span>`,
  `<div style="overflow-x: auto; width: 200px"><table><tr><td style="white-space: nowrap">${LONG}</td></tr></table></div>`,
  '<div style="overflow-x: auto; width: 200px"><div role="grid" style="height: 20px; width: 400px"></div></div>',
  `<div style="overflow-x: auto; width: 200px"><img alt="" height="10" src="${PIXEL}" style="display: block" width="400"></div>`,
  // An icon's own drawing past its box: the svg cuts it, as a picture may.
  '<svg height="20" width="20"><rect height="10" width="40" x="-10" y="0"></rect></svg>',
  '<div data-layout-scroll="board" style="overflow-x: auto; width: 200px"><div style="display: flex; height: 20px; width: 800px"></div></div>',
  // An issue map's own box, marked: a map wider than its tab scrolls sideways inside it.
  '<div data-layout-scroll="map" style="overflow-x: auto; width: 200px">' +
    '<div style="display: flex; gap: 48px; width: max-content">' +
    '<a href="#map-1" style="display: block; width: 256px">MAP-1 Pin the toolchain</a>' +
    '<a href="#map-2" style="display: block; width: 256px">MAP-2 Sign the packages</a></div></div>',
  `<div data-layout-group="labels" data-layout-open>${entries(15)}<button data-layout-more type="button">Show fewer</button></div>`,
  `<div data-layout-group="components">${entries(10)}<button data-layout-more type="button">+5</button></div>`,
  `<div style="position: relative">A label<span style="clip: rect(0, 0, 0, 0); height: 1px; overflow: hidden; position: absolute; white-space: nowrap; width: 1px">${LONG}</span></div>`,
  // The shell's skip link: Tailwind's `sr-only`, given a touch target's size by the shell.
  `<a href="#main-content" style="clip-path: inset(50%); height: 44px; overflow: hidden; position: absolute; white-space: nowrap; width: 44px">Skip to content, ${LONG}</a>`,
  `<div style="overflow: hidden; width: 200px"><details><summary>More</summary><div style="width: 400px">${LONG}</div></details></div>`,
  `<p style="-webkit-box-orient: vertical; -webkit-line-clamp: 2; display: -webkit-box; overflow: hidden; width: 200px">${LONG} ${LONG}</p>`,
  // A clamp whose path, broken at its hyphens, runs onto a third line, which the clamp hides: it
  // draws its ellipsis on its last visible line, so the cut there is marked.
  `<p style="-webkit-box-orient: vertical; -webkit-line-clamp: 2; display: -webkit-box; overflow: hidden; width: 200px">The first line, then ${PATH}</p>`,
  // A fixed layer inside the viewport, one wholly left of it as a closed drawer is, a fixed box
  // whose own text wraps inside it, and one that ends its own text with an ellipsis.
  '<div style="left: 20px; position: fixed; top: 20px; width: 300px">A dialog inside the viewport</div>',
  '<div style="left: 0; position: fixed; top: 0; transform: translateX(-100%); width: 300px">A closed drawer</div>',
  `<div style="left: 10px; position: fixed; top: 60px; width: 100px">${LONG}</div>`,
  `<div style="left: 10px; overflow: hidden; position: fixed; text-overflow: ellipsis; top: 160px; white-space: nowrap; width: 100px">${"x".repeat(100)}</div>`,
  `<div style="display: flex; flex-wrap: wrap; gap: 4px; width: 200px">${entries(12)}</div>`,
  entries(120),
].join("");

/** The rules of the built sheets that set a font stack the pin does not open, each with why the
 *  page never draws in it: the stack is overridden, or it is a face the build ships itself. */
export const OVERRIDDEN_STACKS: readonly { selector: string; property: string; why: string }[] = [
  {
    property: "--font-sans",
    selector: ":root, :host",
    why: "Tailwind's theme; the pin sheet's :root sets it",
  },
  {
    property: "--font-mono",
    selector: ":root, :host",
    why: "Tailwind's theme; the pin sheet's :root sets it",
  },
  {
    property: "--font-family",
    selector: ".proof-editor",
    why: "the editor's own; .dispatch-doc .proof-editor sets it to inherit, and both editor hosts are .dispatch-doc",
  },
  {
    property: "--font-sans",
    selector: "html:has([data-issue-page])",
    why: "the new issue page's, which opens with the Inter the build ships (Dispatch Inter)",
  },
];

/** Every font stack the style rules of the page's sheets set - `font-family`, and the custom
 *  properties that hold a stack (`--font-*`, `--default-*font-family`) - whose first family is
 *  not one of `pinned`, written as `selector { property: value }`. A value that is a keyword
 *  (`inherit`, `revert-layer`, ...) or a `var()` names no family of its own. The walk goes into
 *  `@layer`, `@media`, `@supports` and nested rules. Runs in the page. */
export function unpinnedStacks(pinned: readonly string[]): string[] {
  const found: string[] = [];
  const keyword = /^(inherit|initial|unset|revert|revert-layer)$/;
  const read = (rule: CSSStyleRule, property: string): void => {
    const value = rule.style.getPropertyValue(property).trim();
    if (value === "" || keyword.test(value) || value.startsWith("var(")) return;
    const first =
      value
        .split(",")[0]
        ?.trim()
        .replace(/^["']|["']$/g, "") ?? "";
    if (!pinned.includes(first)) found.push(`${rule.selectorText} { ${property}: ${value} }`);
  };
  const walk = (rules: CSSRuleList): void => {
    for (const rule of rules) {
      if (rule instanceof CSSStyleRule) {
        read(rule, "font-family");
        for (const property of rule.style) {
          // A family variable (`--font-sans`, `--font-family`, `--default-mono-font-family`), not
          // a size, a weight (`--font-weight-bold`) or a style.
          if (
            /^--(font-(?!size$|weight$|style$|stretch$)[a-z]+|default-(mono-)?font-family)$/.test(
              property
            )
          ) {
            read(rule, property);
          }
        }
      }
      if ("cssRules" in rule && rule.cssRules instanceof CSSRuleList) walk(rule.cssRules);
    }
  };
  for (const sheet of document.styleSheets) walk(sheet.cssRules);
  return found;
}

/** How long the settle row holds the shown document's own Inbox read, and then the Inbox mark,
 *  before it lets each go. */
export const HOLD_MS = 1000;

/** `count` closed groups of eleven, each with a "+1" control as `CappedGroup` draws it: it reads
 *  `aria-expanded="false"`, names its group in `aria-controls`, and opens it when pressed. */
export function closedGroups(count: number): string {
  return Array.from(
    { length: count },
    (_, index) =>
      `<div data-layout-group="g${index + 1}" id="group-${index + 1}">${entries(11)}` +
      `<button aria-controls="group-${index + 1}" aria-expanded="false" data-layout-more type="button" ` +
      `onclick="this.parentElement.setAttribute('data-layout-open', ''); this.setAttribute('aria-expanded', 'true')">+1</button></div>`
  ).join("");
}
