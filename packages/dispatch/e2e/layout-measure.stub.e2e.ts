/** @stack stub
 *  The layout instrument's own controls: `measureLayout` (`e2e/layout-measure.ts`) and
 *  `judgeReading` (`e2e/layout-judges.ts`) read small pages this file writes into the browser with
 *  `page.setContent`, so the rows need no answer at all - no recording, no server, no seed - and
 *  run on every pull request with the stubbed layer (packages/dispatch/e2e/stub/README.md, "The
 *  stubbed layer"). Each defect the layout rule names is drawn once and must be reported, by kind
 *  and by the locator a failing row prints; each case the rule allows is drawn beside the others
 *  and must report nothing; and the judgement is held to failing every breach, its required groups
 *  and its floor. An instrument whose clean reading has never been seen to fail
 *  proves nothing, and these are the failures it is seen to report: each part below fails one of
 *  these rows when it is broken. */
import { readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { type BrowserContext, expect, type Page, type Route } from "@playwright/test";

import { PINNED_FACE_SHEET, PINNED_FAMILIES, pinFontFaces } from "./layout-check";
import { compareIssueBoxes, measureIssueGeometry } from "./layout-issue-measure";
import { judgeGrowth, judgeReading, judgeWidths, type LayoutFailure } from "./layout-judges";
import { type LayoutBreach, type LayoutReading, measureLayout } from "./layout-measure";
import { installBodyProof, nextBodyInput, readBodyInput } from "./layout-proof";
import { openCappedGroups } from "./layout-routes";
import { measureWidths } from "./layout-width-measure";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { trackDocumentRequests, waitForRouteSettled } from "./review-routes";
import { stubbed } from "./stub/stub-test";

// No row takes a `scene`, so no seed ever runs and no recording is read or written.
const test = stubbed(async () => ({}));

/** Words enough to run past any box below. */
const LONG = "a line of words much wider than the box it is drawn in, with no place to break it";

/** An 80-character path with no space, which no line of a narrow box can hold; the browser may
 *  break it at its hyphens. */
const PATH = "packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh";

/** A 75-character path with no space and no hyphen, which the browser does not break. */
const BARE_PATH = "packages/dispatch/e2e/acceptance/convertedverificationcheckwithalongpath.sh";

/** A one-pixel picture, drawn as wide as an `img` is told to be. */
const PIXEL = `data:image/png;base64,${ONE_PIXEL_PNG}`;

/** `count` spans, each one entry of a group. */
function entries(count: number): string {
  return Array.from({ length: count }, (_, index) => `<span>entry ${index + 1}</span>`).join(" ");
}

/** What names each failure of `judgeReading`, without its message: its type and its place, and
 *  for a breach its kind, locator and count. */
function failureIdentities(failures: readonly LayoutFailure[]): unknown[] {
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
async function measure(page: Page, body: string): Promise<LayoutReading> {
  await page.setViewportSize({ height: 900, width: 360 });
  await page.setContent(
    `<!doctype html><html><body style="margin: 0"><main data-testid="main-content">${body}</main></body></html>`
  );
  return await page.evaluate(measureLayout);
}

/** A row of chips that scrolls sideways: the defect the judgement controls below list. */
const chipStrip = {
  body: `<div data-testid="strip" style="overflow-x: auto; white-space: nowrap; width: 200px">${entries(12)}</div>`,
  kind: "box-scroll",
  locator: '[data-testid="strip"]',
  name: "a row of chips that scrolls sideways",
} as const;

/** Each defect the rule names, the page that draws it, and the breach it must be reported as. */
const defects: readonly {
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
const allowed = [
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
const OVERRIDDEN_STACKS: readonly { selector: string; property: string; why: string }[] = [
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
function unpinnedStacks(pinned: readonly string[]): string[] {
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

/** These controls take no `scene` and need no replay routes. Give each a clean page, and
 *  report its failure without stopping the other controls in the row. */
function layoutStepRunner(context: BrowserContext, failures: string[]) {
  return async (title: string, run: (page: Page) => Promise<void>): Promise<void> => {
    try {
      await test.step(title, async () => {
        const page = await context.newPage();
        try {
          await run(page);
        } finally {
          await page.close();
        }
      });
    } catch (error) {
      failures.push(`${title}: ${error instanceof Error ? error.message : String(error)}`);
    }
  };
}

// SLOW(>=2s): ten self-tests of the layout instrument, one step each, folded into one row so the pull-request lane keeps its 350-row bound (`laneBudget`).
test("a layout reading reports each breach once and fails where it must @pr", async ({
  context,
}) => {
  const failures: string[] = [];
  const step = layoutStepRunner(context, failures);

  // A page that scrolls sideways reads the same scrolled as not: the measure reads the elements
  // the page holds in the document, so a window a state left scrolled to the right reports the one
  // page-scroll breach and the same cut at the page's left edge.
  await step("a window scrolled sideways reads as it does unscrolled", async (page) => {
    const row =
      '<div data-testid="left-cut" style="height: 10px; margin-left: -60px; width: 100px"></div>' +
      '<div data-testid="row" style="display: flex; justify-content: space-between; width: 900px">' +
      `<span>near</span><span data-testid="far">far</span></div>${entries(120)}`;
    const said = (reading: LayoutReading) =>
      reading.breaches.map((breach) => `${breach.kind} ${breach.locator}`);
    const expected = ['page-scroll [data-testid="far"]', 'clipped [data-testid="left-cut"]'];
    const unscrolled = await measure(page, row);
    expect(said(unscrolled)).toEqual(expected);
    await page.evaluate(() => window.scrollTo(540, 0));
    expect(await page.evaluate(() => window.scrollX)).toBe(540);
    expect(said(await page.evaluate(measureLayout))).toEqual(expected);
  });

  await step(
    "a layout reading fails on a blank page, and on any breach of a drawn one",
    async (page) => {
      const place = { route: "control", width: 360 } as const;
      const blank = await measure(page, "<p>Loading…</p>");
      expect(failureIdentities(judgeReading(place, blank))).toEqual([
        { place, type: "too-few-elements" },
      ]);
      expect(judgeReading(place, blank)[0]?.message).toContain("fewer than 100");
      // A route that names a lower floor for itself is still refused below it.
      expect(judgeReading(place, blank, { minElements: 40 })[0]?.message).toContain(
        "fewer than 40"
      );
      // The shell does not count: a blank region inside a shell of 200 elements is still blank.
      await page.evaluate(() => {
        document.body.insertAdjacentHTML(
          "afterbegin",
          // Spaced, so the shell's 200 words wrap and the one failure is the blank region's.
          `<nav>${"<span>shell</span> ".repeat(200)}</nav>`
        );
      });
      expect(failureIdentities(judgeReading(place, await page.evaluate(measureLayout)))).toEqual([
        { place, type: "too-few-elements" },
      ]);

      const drawn = await measure(page, entries(120));
      expect(judgeReading(place, drawn)).toEqual([]);

      // Nothing accepts a breach: a row of chips that scrolls sideways fails the reading.
      const scrolled = await measure(page, `${chipStrip.body}${entries(120)}`);
      expect(failureIdentities(judgeReading(place, scrolled))).toEqual([
        { count: 1, element: chipStrip.locator, kind: "box-scroll", place, type: "breach" },
      ]);
    }
  );

  await step("a layout reading counts the breaches of one element as one failure", async (page) => {
    const place = { route: "counted", width: 360 } as const;
    // Two cut blocks in one named region, whose nearest name is the region's.
    const cut = '<div style="height: 20px; width: 400px">a block wider than its box</div>';
    const two = await measure(
      page,
      `<div data-testid="region" style="overflow: hidden; width: 200px">${cut.repeat(2)}</div>${entries(120)}`
    );
    const failures = judgeReading(place, two);
    expect(failureIdentities(failures)).toEqual([
      { count: 2, element: '[data-testid="region"]', kind: "clipped", place, type: "breach" },
    ]);
    expect(failures[0]?.message).toContain("(2 of them)");
  });

  await step(
    "a layout reading fails on a required group no shown entry marks, and names a page-scroll breach by its own locator",
    async (page) => {
      const place = { route: "grouped", width: 360 } as const;
      const drawn = await measure(page, entries(120));
      expect(failureIdentities(judgeReading(place, drawn, { groups: ["labels"] }))).toEqual([
        { count: 1, element: "labels", kind: "group-missing", place, type: "breach" },
      ]);
      const marked = await measure(
        page,
        `<div data-layout-group="labels">${entries(3)}</div>${entries(120)}`
      );
      expect(judgeReading(place, marked, { groups: ["labels"] })).toEqual([]);
      // A marked copy the page does not show - hidden, or in a closed Details - marks nothing.
      for (const hidden of [
        `<div data-layout-group="labels" style="display: none">${entries(3)}</div>`,
        `<details><summary>Labels</summary><div data-layout-group="labels">${entries(3)}</div></details>`,
      ]) {
        const copy = await measure(page, `${hidden}${entries(120)}`);
        expect(failureIdentities(judgeReading(place, copy, { groups: ["labels"] }))).toEqual([
          { count: 1, element: "labels", kind: "group-missing", place, type: "breach" },
        ]);
      }

      // Two elements past the viewport inside one region: one named for itself, one named for the
      // region. Each is reported by its own locator, so the region's does not swallow the other's.
      const scrolled = await measure(
        page,
        `<div data-testid="region"><div data-testid="deep" style="height: 10px; width: 900px"></div>` +
          `<div style="height: 10px; width: 900px"></div></div>${entries(120)}`
      );
      const pageScrolls = failureIdentities(judgeReading(place, scrolled));
      expect(pageScrolls).toHaveLength(2);
      expect(pageScrolls).toEqual(
        expect.arrayContaining([
          { count: 1, element: '[data-testid="deep"]', kind: "page-scroll", place, type: "breach" },
          {
            count: 1,
            element: '[data-testid="region"]',
            kind: "page-scroll",
            place,
            type: "breach",
          },
        ])
      );
    }
  );

  await step(
    "openCappedGroups opens every closed group, one press each, and stops at its bound",
    async (page) => {
      await measure(page, closedGroups(3));
      expect(await openCappedGroups(page, { atLeast: 3 })).toBe(3);
      expect(await page.locator("[data-layout-group]:not([data-layout-open])").count()).toBe(0);
      expect(await openCappedGroups(page, { atLeast: 0 })).toBe(0);
      // A state that needs a group to open fails where none is closed.
      await expect(openCappedGroups(page, { atLeast: 1 })).rejects.toThrow("fewer than 1");

      // Kept to one group by name, it leaves the others closed.
      await measure(page, closedGroups(3));
      expect(await openCappedGroups(page, { atLeast: 1, group: "g2" })).toBe(1);
      expect(await page.locator("[data-layout-group]:not([data-layout-open])").count()).toBe(2);

      // Past its bound it throws rather than pressing on.
      await measure(page, closedGroups(3));
      await expect(openCappedGroups(page, { atLeast: 0, maxPresses: 2 })).rejects.toThrow(
        "still closed"
      );
    }
  );

  await step(
    "the layout measure reports each defect the rule names, by kind and by locator",
    async (page) => {
      const missed: string[] = [];
      for (const defect of defects) {
        const reading = await measure(page, defect.body);
        const said = reading.breaches.map((breach) => `${breach.kind} ${breach.locator}`);
        if (said.join(" | ") !== `${defect.kind} ${defect.locator}`) {
          missed.push(`${defect.name}: read as [${said.join(" | ")}]`);
        }
      }
      expect(missed, "defects the measure did not report as their one breach").toEqual([]);
    }
  );

  await step("the layout measure reports nothing of what the rule allows", async (page) => {
    const reading = await measure(page, allowed);
    expect(
      reading.breaches.map((breach) => `${breach.kind} ${breach.where}: ${breach.detail}`)
    ).toEqual([]);
    expect([...reading.groups].sort()).toEqual(["components", "labels"]);
  });

  // Every font stack the app's built sheets set opens with a family the layout rows declare a
  // pinned face for, or is one of the overridden rules named above, so no browser - a Mac's
  // included, which resolves a keyword such as `ui-monospace` or `-apple-system` itself - draws a
  // reading's text in a face of its own. The row walks every rule of the sheets the rows load
  // (`web/dist/assets`), reads the computed stack of the root's text, Tailwind's `font-mono` and
  // `font-sans`, the `code` that takes `font-mono`, the editor's code and a document's words, and
  // shows that a sheet that adds an unpinned stack fails it.
  await step("every font stack the app sets opens with a pinned face", async (page) => {
    const assets = fileURLToPath(new URL("../web/dist/assets/", import.meta.url));
    const sheets = readdirSync(assets).filter((name) => name.endsWith(".css"));
    expect(sheets.length, `no built sheet under ${assets}: build the SPA first`).toBeGreaterThan(0);
    await page.setContent(
      '<!doctype html><html><body><p data-font="root">words</p>' +
        '<p class="font-mono" data-font="font-mono">mono</p><code data-font="code">code</code>' +
        '<p class="font-sans" data-font="font-sans">sans</p>' +
        '<div class="milkdown"><code data-font="editor code">code</code></div>' +
        '<div class="dispatch-doc"><div class="proof-editor"><p data-font="document">words</p></div></div>' +
        "</body></html>"
    );
    for (const sheet of sheets) await page.addStyleTag({ path: `${assets}${sheet}` });
    await page.addStyleTag({ content: PINNED_FACE_SHEET });
    const overridden = OVERRIDDEN_STACKS.map(
      ({ selector, property }) => `${selector} { ${property}: `
    );
    const unexplained = (found: readonly string[]) =>
      found.filter((stack) => !overridden.some((rule) => stack.startsWith(rule)));
    const found = await page.evaluate(unpinnedStacks, [...PINNED_FAMILIES]);
    expect(unexplained(found)).toEqual([]);
    // Each overridden rule named above is still in the sheets: one that left them goes from the list.
    expect(overridden.filter((rule) => !found.some((stack) => stack.startsWith(rule)))).toEqual([]);
    const firsts = await page.evaluate(() =>
      [...document.querySelectorAll("[data-font]")].map((element) => [
        element.getAttribute("data-font"),
        getComputedStyle(element).fontFamily.split(",")[0]?.trim().replace(/^"|"$/g, ""),
      ])
    );
    expect(firsts).toHaveLength(6);
    expect(firsts.filter(([, first]) => !PINNED_FAMILIES.includes(first ?? ""))).toEqual([]);
    // A sheet that adds a stack of its own, as a new library's would, is read and refused.
    await page.addStyleTag({
      content: "@layer extra { .new-stack { font-family: Georgia, serif; } }",
    });
    expect(unexplained(await page.evaluate(unpinnedStacks, [...PINNED_FAMILIES]))).toEqual([
      ".new-stack { font-family: Georgia, serif }",
    ]);
  });

  // The rows require each pinned face to load (`pinFontFaces`, which any row that measures text may
  // call): it passes once the faces load, and again after the next load, and a face the route
  // answers with a 404 fails it, as a sheet that never reached the page would. And a page can
  // replace its document after `page.goto` returns: the app reloads when a lazy chunk fails to
  // download, which a loaded box provokes (`net::ERR_NETWORK_CHANGED`, seen in a trace of the
  // agents row). The layout sheet reaches the new document without another call, so the reading
  // taken there is still in the pinned faces and with no transitions.
  await step(
    "a pinned face that does not load fails a reading, and the layout sheet reaches a document the page replaces",
    async (page) => {
      const origin = "http://layout-fonts.test";
      await page.route(`${origin}/`, (route) =>
        route.fulfill({
          body: '<!doctype html><p style="transition: opacity 2s">words</p>',
          contentType: "text/html",
        })
      );
      await page.goto(`${origin}/`);
      await pinFontFaces(page);

      const firstDocument = await page.evaluate(() => performance.timeOrigin);
      await Promise.all([page.waitForEvent("load"), page.evaluate(() => window.location.reload())]);
      expect(await page.evaluate(() => performance.timeOrigin)).not.toBe(firstDocument);
      const sheet = await page.evaluate(() => {
        const style = document.getElementById("layout-pinned-sheet");
        return {
          fontFaces: style?.textContent?.match(/@font-face/g)?.length ?? 0,
          noTransitions: style?.textContent?.includes("transition: none !important") ?? false,
          transition: getComputedStyle(document.querySelector("p") as Element).transitionDuration,
        };
      });
      expect(sheet).toEqual({ fontFaces: 10, noTransitions: true, transition: "0s" });

      await page.goto(`${origin}/`);
      await pinFontFaces(page);
      await page.route("**/__layout-fonts/liberation/LiberationSans-Bold.ttf", (route) =>
        route.fulfill({ body: "gone", status: 404 })
      );
      await page.goto(`${origin}/`);
      await expect(pinFontFaces(page)).rejects.toThrow("Liberation Sans 700");
    }
  );

  // The settle wait of a page answered from routes holds while an element carries the Inbox
  // number's mark (`data-inbox-count-pending`), and while a read of the number that the document the
  // page shows sent is in flight, and never for a read of a document the page replaced: such a read
  // stays in `page.requests()` answered by nothing and failed by nothing, and a wait that counted
  // it would never settle. The replaced document here leaves two such reads: one sent before its
  // successor's navigation request, and one sent after it and before the successor commits. The
  // shown document's own read is held first, with no mark on the page; then, with no read in
  // flight, the page's one element carries the mark; then it carries the mark of the empty column
  // the shell holds in the margin's place while the margin's code is fetched
  // (`data-margin-pending`, `web/src/features/margin/MarginColumn.tsx`), which every page answered
  // from routes or by a server waits on alike. The wait must hold through each.
  //
  // The bound. The wait has no window, so each part's bound is the moment the row lets the read or
  // a mark go: a wait that reads it returns after that moment, and one that ignored it would
  // return at once or in its second poll, about `HOLD_MS` before it.
  //
  // Run on every pull request, as every stubbed row is (`e2e/__tests__/pull-request-lane.test.ts`:
  // a stubbed row the pull-request lane does not schedule is a row whose cost was paid and whose
  // feedback was given away), as a step of this row, which is how the lane keeps its 350-row
  // bound (`laneBudget`). A page held mid-reload, then its read held 1 s, the Inbox mark held 1 s
  // and the margin's mark held 1 s, which is most of this row's time.
  await step(
    "the settle wait of a page answered from routes waits on the Inbox mark, on the margin's pending mark and on the shown document's Inbox reads, and on no replaced one's",
    async (page) => {
      const origin = "http://layout-settle.test";
      const html = (read: string) =>
        `<!doctype html><main>A page</main><script>fetch("/api/v1/inbox?${read}")</script>`;
      // The first load is answered; the reload's document request is held, so the replaced document
      // is still there to send a read after its successor's navigation request.
      const successor = Promise.withResolvers<Route>();
      let documents = 0;
      await page.route(`${origin}/`, async (route) => {
        documents += 1;
        if (documents === 1)
          await route.fulfill({ body: html("before"), contentType: "text/html" });
        else successor.resolve(route);
      });
      const reads: Route[] = [];
      await page.route(`${origin}/api/v1/inbox?*`, (route) => {
        reads.push(route);
      });

      const requests = await trackDocumentRequests(page);
      await page.goto(`${origin}/`);
      await expect.poll(() => reads.length).toBe(1);
      // The replaced document reloads, and sends its second read 50 ms later from a timer of its own,
      // after its successor's navigation request: Playwright evaluates nothing in a page whose
      // navigation is pending.
      await page.evaluate(() => {
        window.location.reload();
        setTimeout(() => void fetch("/api/v1/inbox?after"), 50);
      });
      const held = await successor.promise;
      await expect.poll(() => reads.length).toBe(2);
      await held.fulfill({ body: html("shown"), contentType: "text/html" });
      await expect.poll(() => reads.length).toBe(3);
      const [before, after, shown] = reads;
      if (before === undefined || after === undefined || shown === undefined) {
        throw new Error(`the page sent ${reads.length} Inbox reads, where the row reads three`);
      }
      // The control's premise: both reads of the replaced document are still listed, answered by
      // nothing and failed by nothing, and the second was sent after the successor's own request.
      const listed = await page.requests();
      for (const read of [before, after]) {
        expect(listed.includes(read.request())).toBe(true);
        expect([read.request().existingResponse(), read.request().failure()]).toEqual([null, null]);
      }
      expect(listed.indexOf(held.request())).toBeLessThan(listed.indexOf(after.request()));

      const drawn = { ready: (current: Page) => [current.getByRole("main")] };

      let answeredAt = 0;
      const answer = (async () => {
        // Held long enough that a wait which ignored the read would settle well before it is answered.
        await page.waitForTimeout(HOLD_MS);
        answeredAt = Date.now();
        await shown.fulfill({ json: [] });
      })();
      await waitForRouteSettled(page, drawn, requests);
      const settledOnRead = Date.now();
      await answer;
      expect(settledOnRead).toBeGreaterThanOrEqual(answeredAt);

      // The mark, with nothing in flight: the shown read has had its answer.
      const marked = page.getByRole("main");
      await marked.evaluate((element) => element.setAttribute("data-inbox-count-pending", ""));
      let unmarkedAt = 0;
      const unmark = (async () => {
        // Held as the read was, so a wait which ignored the mark would settle well before it goes.
        await page.waitForTimeout(HOLD_MS);
        unmarkedAt = Date.now();
        await marked.evaluate((element) => element.removeAttribute("data-inbox-count-pending"));
      })();
      await waitForRouteSettled(page, drawn, requests);
      const settledOnMark = Date.now();
      await unmark;
      expect(settledOnMark).toBeGreaterThanOrEqual(unmarkedAt);

      // The margin's held column, with nothing in flight and the Inbox number unmarked.
      await marked.evaluate((element) => element.setAttribute("data-margin-pending", ""));
      let marginDrawnAt = 0;
      const drawMargin = (async () => {
        // Held as the mark was, so a wait which ignored the column would settle well before it goes.
        await page.waitForTimeout(HOLD_MS);
        marginDrawnAt = Date.now();
        await marked.evaluate((element) => element.removeAttribute("data-margin-pending"));
      })();
      await waitForRouteSettled(page, drawn, requests);
      const settledOnMargin = Date.now();
      await drawMargin;
      expect(settledOnMargin).toBeGreaterThanOrEqual(marginDrawnAt);
    }
  );

  expect(failures, "steps that failed").toEqual([]);
});

// SLOW(>=2s): instrument self-tests share one row so the pull-request lane keeps its 350-case bound.
test("the width rule finds what R1 forbids @pr", async ({ context }) => {
  const failures: string[] = [];
  const step = layoutStepRunner(context, failures);

  await step(
    "the width rule reads the column's content edges beside the rails and panels",
    async (page) => {
      await page.setViewportSize({ height: 900, width: 1920 });
      await page.setContent(`
    <style>
      body { margin: 0; display: flex; }
      aside { width: 56px; }
      [data-testid="issue-contents"] { width: 240px; }
      [data-testid="desktop-margin-shell"] { width: 384px; }
      main { box-sizing: border-box; flex: 1; padding: 20px; border: 4px solid; }
    </style>
    <aside data-testid="icon-rail"></aside>
    <aside data-testid="issue-contents"></aside>
    <main data-page-column>Column</main>
    <aside data-testid="desktop-margin-shell"></aside>
  `);
      const place = { route: "width-fixture", width: 1920 };
      const full = await page.evaluate(measureWidths, { expectColumn: true });
      expect(full.column).toEqual({
        content: { left: 320, right: 1512 },
        space: { left: 296, right: 1536 },
        inset: 24,
      });
      expect(judgeWidths(place, full)).toEqual([]);
      await page.addStyleTag({ content: "main { max-width: 900px; }" });
      const capped = await page.evaluate(measureWidths, { expectColumn: true });
      expect(judgeWidths(place, capped).map((failure) => failure.message)).toEqual([
        expect.stringContaining("is 852 px wide where the space less the inset is 1192 px"),
      ]);
    }
  );

  await step(
    "the width rule finds length caps on blocks and table wrappers, not inline text or table parts",
    async (page) => {
      await page.setViewportSize({ height: 900, width: 1920 });
      await page.setContent(`
    <style>body { margin: 0; } main { padding: 24px; }</style>
    <main data-page-column>
      <div style="padding: 0 20px; border: 2px solid">
        <div id="capped" style="max-width: 60rem">Capped block</div>
        <div id="fixed" style="width: 600px">Fixed block</div>
        <span id="inline-prose" style="max-width: 600px; font: 16px monospace">${"words ".repeat(15)}</span>
        <div style="width: 80%; max-width: 95%">Bubble</div>
        <table style="width: 100%; table-layout: fixed">
          <thead><tr><th style="width: 550px">Header</th><th>Second header</th></tr></thead>
          <tbody><tr><td style="width: 550px">Cell</td><td>Second cell</td></tr></tbody>
        </table>
        <table style="width: 900px"><tr><td>A narrower native table</td></tr></table>
        <div role="table" style="width: 900px">
          <div role="rowgroup"><div role="row" style="width: 800px">
            <div role="cell" style="width: 550px">A narrower ARIA table</div>
          </div></div>
        </div>
        <div role="grid" style="width: 900px">
          <div role="row"><div role="gridcell" style="width: 550px">An ARIA grid cell</div></div>
        </div>
        <div data-control="table-shell" style="max-width: 800px; overflow-x: auto">
          <table style="width: 900px"><tr><td>Table in a capped wrapper</td></tr></table>
        </div>
        <div style="display: flex"><div style="width: auto">Intrinsic width ${"word ".repeat(30)}</div></div>
        <span style="display: inline-block; width: 100px">Chip</span>
        <div data-keeps-width style="max-width: 800px"><div style="width: 600px">Kept</div></div>
        <div style="position: absolute; width: 800px"><div style="width: 600px">Floating</div></div>
      </div>
    </main>
  `);
      // The inline text is wider than its declared max-width, but narrower than its parent.
      const prose = await page.locator("#inline-prose").boundingBox();
      expect(prose?.width).toBeGreaterThan(600);
      expect(prose?.width).toBeLessThan(1828);
      expect((await page.evaluate(measureWidths, {})).caps).toEqual([
        { parentWidth: 1828, selector: '[id="capped"]', width: 960 },
        { parentWidth: 1828, selector: '[id="fixed"]', width: 600 },
        { parentWidth: 1828, selector: '[data-control="table-shell"]', width: 800 },
      ]);
    }
  );

  // A cap in any form keeps a block from growing with the window: a length in `min()` or `clamp()`
  // (as `GitHubLink.tsx` caps its link text, `max-w-[min(18ch,100%)]`), a fixed width, or a grid
  // track. A block capped by percentages alone grows with its column, so it is not named.
  await step("the width rule finds blocks that do not grow from 2560 to 3840 px", async (page) => {
    await page.setViewportSize({ height: 900, width: 2560 });
    await page.setContent(`
    <style>body { margin: 0; } main { padding: 24px; }</style>
    <main data-page-column>
      <div id="min-capped" style="max-width: min(1000px, 100%)">Capped by min()</div>
      <div id="clamp-capped" style="max-width: clamp(0px, 100%, 62.5rem)">Capped by clamp()</div>
      <div id="min-sized" style="width: min(1000px, 100%)">Sized by min()</div>
      <div style="display: grid; grid-template-columns: minmax(0, 1000px)">
        <div id="grid-capped">Sized by a grid track</div>
      </div>
      <div id="percent-only" style="max-width: min(90%, 100%)">Percentages alone</div>
      <!-- This control keeps its width to exercise the data-keeps-width exemption. -->
      <div id="kept" data-keeps-width style="width: 600px">Kept at a fixed width</div>
      <div id="content-sized" style="width: max-content; font: 16px monospace">
        This line of text gives its box an intrinsic width of more than 600 pixels.
      </div>
      <div style="display: flex; justify-content: space-between; font: 16px monospace">
        <div id="intrinsic-parent">
          <div>This line of text gives its box an intrinsic width of more than 600 pixels.</div>
          <div id="filling-row" style="display: flex">A short title</div>
        </div>
        <div>Action</div>
      </div>
      <div style="display: flex; font: 16px monospace">
        <div id="nested-max-parent">
          <div id="nested-max-capped" style="max-width: 1000px">
            ${"This line is wider than the nested cap and must wrap. ".repeat(4)}
          </div>
        </div>
      </div>
      <div style="display: flex">
        <div id="nested-width-parent">
          <div id="nested-width-capped" style="width: 1000px">A short label</div>
        </div>
      </div>
    </main>
  `);
    const narrow = await page.evaluate(measureWidths, {});
    await page.setViewportSize({ height: 900, width: 3840 });
    const wide = await page.evaluate(measureWidths, {
      grownFrom: Object.fromEntries(narrow.blocks.map(({ key, width }) => [key, width])),
    });
    expect(wide.blocks).toContainEqual(
      expect.objectContaining({
        contentWidth: expect.any(Number),
        selector: '[id="content-sized"]',
      })
    );
    const fillingRow = wide.blocks.find((block) => block.selector === '[id="filling-row"]');
    expect(fillingRow?.contentWidth).toBeLessThan(480);
    expect(fillingRow?.fillingParent).toEqual({
      autoWidth: true,
      blockFlow: true,
      key: wide.blocks.find((block) => block.selector === '[id="intrinsic-parent"]')?.key,
      noMaxWidth: true,
    });
    for (const [child, parent] of [
      ["nested-max-capped", "nested-max-parent"],
      ["nested-width-capped", "nested-width-parent"],
    ] as const) {
      const parentKey = wide.blocks.find((block) => block.selector === `[id="${parent}"]`)?.key;
      expect(parentKey).toBeDefined();
      expect(
        wide.blocks.find((block) => block.selector === `[id="${child}"]`)?.fillingParent?.key
      ).toBe(parentKey);
    }
    const place = { route: "width-fixture", width: 3840 };
    expect(judgeGrowth(place, narrow, wide).map((failure) => failure.message)).toEqual([
      'width-fixture in plain load at 3840 px: [id="min-capped"] is 1000 px wide at 2560 px and 1000 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="clamp-capped"] is 1000 px wide at 2560 px and 1000 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="min-sized"] is 1000 px wide at 2560 px and 1000 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="grid-capped"] is 1000 px wide at 2560 px and 1000 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="nested-max-capped"] is 1000 px wide at 2560 px and 1000 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="nested-width-capped"] is 1000 px wide at 2560 px and 1000 px wide at 3840 px',
    ]);
  });

  // A growing flex item's width is where it starts, not its cap, once the item has grown past
  // the border box that width gives it: a truncating title with `width: 0` beside a key that does
  // not shrink takes all the room the key and the gap leave, and so does a padded title with a
  // nonzero width in either box model. Each grower stays in the readings and gains what its parent
  // gains, including reverse directions, inline flex and vertical-writing columns. A width still
  // caps a flex item that does not grow, one that grows to its `max-width`, one whose sibling
  // leaves it no room past the border box of its width (with that width smaller than its padding
  // in the border-box case, or the box scaled after layout), one that `min-width` holds wider than
  // its width where it does not grow physically horizontally, and a box outside flex layout.
  await step("the width rule caps no flex item that grows past its width", async (page) => {
    await page.setViewportSize({ height: 900, width: 2560 });
    await page.setContent(`
    <style>
      body { margin: 0; }
      main { padding: 24px; font: 16px monospace; }
      .row { display: flex; gap: 8px; }
      .key { flex-shrink: 0; font-weight: 600; }
      .truncate { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
      .padded { flex-grow: 1; width: 600px; padding: 0 40px; border: 4px solid; }
      .held { display: flex; }
      .held > :last-child { flex: none; width: calc(100% - 600px); }
    </style>
    <main data-page-column>
      <a id="title-row" class="row" href="#">
        <span class="key">ABC-123</span>
        <span id="title" class="truncate" style="width: 0; flex-grow: 1">${LONG.repeat(6)}</span>
      </a>
      <div id="padded-row" class="row">
        <span class="key">ABC-124</span>
        <div id="padded-title" class="padded">A padded title</div>
      </div>
      <div id="border-box-row" class="row">
        <span class="key">ABC-125</span>
        <div id="border-box-title" class="padded" style="box-sizing: border-box">A border-box title</div>
      </div>
      <div id="reverse-row" class="row" style="flex-direction: row-reverse">
        <span class="key">ABC-128</span>
        <div id="reverse-title" class="truncate" style="width: 0; flex-grow: 1">${LONG.repeat(6)}</div>
      </div>
      <div id="inline-row" class="row" style="display: inline-flex; width: 100%">
        <span class="key">ABC-129</span>
        <div id="inline-title" class="truncate" style="width: 0; flex-grow: 1">${LONG.repeat(6)}</div>
      </div>
      <div id="vertical-column" class="row" style="flex-direction: column; writing-mode: vertical-rl; width: 100%; height: 80px">
        <span class="key">ABC-130</span>
        <div id="vertical-column-title" style="width: 0; flex-grow: 1">Vertical</div>
      </div>
      <div id="vertical-reverse-column" class="row" style="flex-direction: column-reverse; writing-mode: vertical-lr; width: 100%; height: 80px">
        <span class="key">ABC-131</span>
        <div id="vertical-reverse-title" style="width: 0; flex-grow: 1">Vertical</div>
      </div>
      <div class="row">
        <span class="key">ABC-126</span>
        <div id="fixed-flex" style="width: 600px">A fixed flex item</div>
      </div>
      <div class="row">
        <span class="key">ABC-127</span>
        <div id="capped-grow" style="width: 0; flex-grow: 1; max-width: 1000px">Grows to its cap</div>
      </div>
      <div class="held">
        <div id="held-content-box" style="flex-grow: 1; width: 500px; padding: 0 50px">Held</div>
        <div>Takes the rest</div>
      </div>
      <div class="held">
        <div id="held-border-box" style="flex-grow: 1; box-sizing: border-box; width: 10px; padding: 0 300px">Held</div>
        <div>Takes the rest</div>
      </div>
      <div class="held">
        <div id="scaled-held" style="flex-grow: 1; width: 600px; transform: scaleX(1.5); transform-origin: left">Held despite scaling</div>
        <div>Takes the rest</div>
      </div>
      <div class="row">
        <div id="min-held-row" style="width: 100px; min-width: 600px">Held by min-width</div>
      </div>
      <div style="display: flex; flex-direction: column">
        <div id="min-held-column" style="flex-grow: 1; width: 100px; min-width: 600px">Grows down</div>
      </div>
      <div style="display: flex; flex-direction: row; writing-mode: vertical-rl; width: 100%; height: 80px">
        <div id="min-held-vertical-row" style="flex-grow: 1; width: 100px; min-width: 600px">Vertical</div>
      </div>
      <div>
        <div id="min-held-non-flex" style="flex-grow: 1; width: 100px; min-width: 600px">Not a flex item</div>
      </div>
    </main>
  `);
    const narrow = await page.evaluate(measureWidths, {});
    await page.setViewportSize({ height: 900, width: 3840 });
    const wide = await page.evaluate(measureWidths, {
      grownFrom: Object.fromEntries(narrow.blocks.map(({ key, width }) => [key, width])),
    });
    for (const [reading, parentWidth] of [
      [narrow, 2512],
      [wide, 3792],
    ] as const) {
      expect(reading.caps, `caps in ${parentWidth} px of content`).toEqual([
        { parentWidth, selector: '[id="fixed-flex"]', width: 600 },
        { parentWidth, selector: '[id="capped-grow"]', width: 1000 },
        { parentWidth, selector: '[id="held-content-box"]', width: 600 },
        { parentWidth, selector: '[id="held-border-box"]', width: 600 },
        { parentWidth, selector: '[id="scaled-held"]', width: 900 },
        { parentWidth, selector: '[id="min-held-row"]', width: 600 },
        { parentWidth, selector: '[id="min-held-column"]', width: 600 },
        { parentWidth, selector: '[id="min-held-vertical-row"]', width: 600 },
        { parentWidth, selector: '[id="min-held-non-flex"]', width: 600 },
      ]);
    }
    expect(
      await page.locator("#scaled-held").evaluate((el) => ({
        layoutWidth: getComputedStyle(el).width,
        renderedWidth: el.getBoundingClientRect().width,
      }))
    ).toEqual({ layoutWidth: "600px", renderedWidth: 900 });
    // A block missing from either reading reads as NaN, which fails both comparisons.
    const widthOf = (reading: typeof narrow, id: string): number =>
      reading.blocks.find((block) => block.selector === `[id="${id}"]`)?.width ?? Number.NaN;
    for (const [item, parent] of [
      ["title", "title-row"],
      ["padded-title", "padded-row"],
      ["border-box-title", "border-box-row"],
      ["reverse-title", "reverse-row"],
      ["inline-title", "inline-row"],
      ["vertical-column-title", "vertical-column"],
      ["vertical-reverse-title", "vertical-reverse-column"],
    ] as const) {
      const parentGain = widthOf(wide, parent) - widthOf(narrow, parent);
      expect(parentGain, `${parent} grows with the column`).toBe(1280);
      expect(
        widthOf(wide, item) - widthOf(narrow, item),
        `${item} takes all the room its parent gains`
      ).toBeCloseTo(parentGain, 0);
    }
    const place = { route: "width-fixture", width: 3840 };
    expect(judgeGrowth(place, narrow, wide).map((failure) => failure.message)).toEqual([
      'width-fixture in plain load at 3840 px: [id="fixed-flex"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="capped-grow"] is 1000 px wide at 2560 px and 1000 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="held-content-box"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="held-border-box"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="scaled-held"] is 900 px wide at 2560 px and 900 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="min-held-row"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="min-held-column"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="min-held-vertical-row"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
      'width-fixture in plain load at 3840 px: [id="min-held-non-flex"] is 600 px wide at 2560 px and 600 px wide at 3840 px',
    ]);
  });

  await step(
    "the width rule compares each open overlay and the sign-in card to its own 1440 px width",
    async (page) => {
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.setContent(`
    <div role="dialog" aria-label="Growing" style="width: 50vw">Growing dialog</div>
    <div role="dialog" aria-label="Fixed" style="width: 500px">Fixed dialog</div>
    <div role="dialog" style="display: none">Hidden dialog</div>
    <aside data-testid="inbox-drawer" style="width: 384px">Drawer</aside>
    <div role="menu" style="width: 240px">Menu</div>
    <div role="tooltip" style="width: 200px">Preview</div>
    <div role="toolbar" data-control="selection-bar" style="width: 300px">Selection</div>
    <div data-testid="connection-pill" style="width: 150px">Toast</div>
    <main><section style="width: 50vw; max-width: 448px"><a href="/auth/start">Sign in</a></section></main>
  `);
      const baseline = await page.evaluate(measureWidths, {});
      expect(baseline.column).toBeUndefined();
      expect(baseline.missing).toEqual([]);
      expect(baseline.overlays.map((box) => box.width)).toEqual([
        720, 500, 384, 240, 200, 300, 150, 448,
      ]);
      await page.setViewportSize({ height: 900, width: 3840 });
      const place = { route: "overlay-fixture", state: "open", width: 3840 };
      const wide = await page.evaluate(measureWidths, {});
      expect(judgeWidths(place, wide, baseline.overlays).map((failure) => failure.message)).toEqual(
        [
          'overlay-fixture in open at 3840 px: [aria-label="Growing"][role="dialog"] is 1920 px wide, more than its 720 px at 1440 px',
        ]
      );
      await page.addStyleTag({ content: "main > section { max-width: none !important; }" });
      const uncapped = await page.evaluate(measureWidths, {});
      expect(
        judgeWidths(place, uncapped, baseline.overlays).map((failure) => failure.message)
      ).toContain(
        "overlay-fixture in open at 3840 px: main > section (sign-in card) is 1920 px wide, more than its 448 px at 1440 px"
      );
    }
  );

  await step("sidebar allocations and header controls use their real boxes", async (page) => {
    await test.step("an internal sidebar is not deducted as an external gutter", () =>
      checkSidebarColumnFixture(page));
    await test.step("header and view controls clear each other and the sidebar", () =>
      checkSidebarControlsFixture(page));
    await test.step("body movement is allowed but a 2 px descendant change fails", () =>
      checkIssueBoxFixture(page));
    await test.step("sticky and Contents anchors retain their own geometry", () =>
      checkIssueAnchorFixture(page));
    await test.step("Referenced by keeps its subtree and proves actual ancestor contribution", () =>
      checkReferencedByFixture(page));
    await test.step("controlled phone footers keep their flex line and shared rail input", () =>
      checkControlledFooterFixture(page));
  });

  await step(
    "intrinsic probes remove logical caps and reject size-contained copies",
    async (page) => {
      await page.setViewportSize({ height: 900, width: 2560 });
      await page.setContent(`
      <style>body { margin: 0 } main { padding: 24px }</style>
      <main data-page-column>
        <button id="focus">Keep focus</button>
        <div style="display:flex"><div><div id="logical" style="max-inline-size:1000px;min-width:600px;flex-shrink:1">
          ${"A long intrinsic line must escape its logical maximum inline size. ".repeat(8)}
        </div></div></div>
        <div id="contained" style="contain:inline-size;width:600px">A size-contained intrinsic copy is invalid.</div>
      </main>`);
      await page.locator("#focus").focus();
      const narrow = await page.evaluate(measureWidths, {});
      await page.setViewportSize({ height: 900, width: 3840 });
      const wide = await page.evaluate(measureWidths, {
        grownFrom: Object.fromEntries(narrow.blocks.map(({ key, width }) => [key, width])),
      });
      const logical = wide.blocks.find(({ selector }) => selector === '[id="logical"]');
      expect(logical?.contentWidth).toBeGreaterThan(1000);
      expect(logical?.intrinsicError).toBeUndefined();
      expect(
        wide.blocks.find(({ selector }) => selector === '[id="contained"]')?.intrinsicError
      ).toContain("invalid intrinsic copy");
      const failures = judgeGrowth({ route: "intrinsic-fixture", width: 3840 }, narrow, wide);
      expect(failures.some(({ message }) => message.includes('[id="logical"]'))).toBe(true);
      expect(failures.some(({ message }) => message.includes("invalid intrinsic copy"))).toBe(true);
      await expect(page.locator("#focus")).toBeFocused();
      expect(await page.locator('[inert][aria-hidden="true"]').count()).toBe(0);
    }
  );

  expect(failures, "steps that failed").toEqual([]);
});

async function checkSidebarColumnFixture(page: Page): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  // The new page's hosts (`data-page-frame`, `data-issue-page`, `data-body-frame`), so the
  // reading takes the new page's path, where a sidebar is held to the column at 1280 px and up:
  // there only the sidebar's place inside the column keeps it out of `panelOverlaps` and out of
  // the room taken off B.
  await page.setContent(`
    <style>
      body { margin:0 }
      [data-testid="icon-rail"] { position:fixed; top:0; width:56px; height:900px }
      [data-page-column], [data-identity-block], [data-issue-view-row] {
        box-sizing:border-box; margin-left:56px; padding:24px
      }
      [data-issue-sidebar-slot] { box-sizing:border-box; width:352px; height:100px; padding:24px }
    </style>
    <aside data-testid="icon-rail"></aside>
    <div data-page-frame><div data-issue-page>
      <div data-identity-block>Identity</div>
      <div data-issue-view-row>View row</div>
      <div data-body-frame><main data-page-column><div>Today's column</div><aside data-issue-sidebar-slot>Internal sidebar</aside></main></div>
    </div></div>
  `);
  const internal = await page.evaluate(measureWidths, { expectColumn: true });
  expect(internal.missing).toEqual([]);
  expect(internal.column).toEqual({
    content: { left: 80, right: 1416 },
    space: { left: 56, right: 1440 },
    inset: 24,
  });
  // The sidebar's box lies inside the column's, so an overlap is read unless its place inside
  // the column exempts it.
  expect(internal.panelOverlaps).toEqual([]);
  // B is the whole of P: a sidebar inside the column takes no room beside it, which the B
  // allocation would refuse as 1440 px measured where 1088 px is expected.
  expect(internal.frames).toEqual({
    viewport: 1440,
    clientWidth: 1440,
    rem: 16,
    rail: 56,
    sidebar: 0,
    comment: 0,
    contents: 0,
    page: { left: 0, right: 1440 },
    body: { left: 0, right: 1440 },
  });
  expect(internal.allocationErrors).toEqual([]);
  // The band rows against P less the rail, and the sidebar's own content against its own box.
  expect(internal.insets).toEqual([
    {
      selector: "[data-identity-block]",
      content: { left: 80, right: 1416 },
      space: { left: 56, right: 1440 },
      expected: 24,
    },
    {
      selector: "[data-issue-view-row]",
      content: { left: 80, right: 1416 },
      space: { left: 56, right: 1440 },
      expected: 24,
    },
    {
      selector: "[data-issue-sidebar-slot]",
      content: { left: 104, right: 408 },
      space: { left: 80, right: 432 },
      expected: 24,
    },
  ]);
  expect(judgeWidths({ route: "internal-sidebar", width: 1440 }, internal)).toEqual([]);
  // An external overlaid sidebar must still be reported, not treated as an internal allocation.
  await page.setContent(`
    <style>
      body { margin:0 }
      [data-testid="icon-rail"] { position:fixed; top:0; width:56px; height:900px }
      main { height:900px }
      [data-page-column], [data-identity-block], [data-issue-view-row] {
        box-sizing:border-box; margin-left:56px; padding:24px
      }
      [data-issue-sidebar-slot] {
        box-sizing:border-box; position:fixed; top:0; right:0; width:352px; height:900px; padding:24px
      }
    </style>
    <aside data-testid="icon-rail"></aside>
    <div data-page-frame><div data-issue-page>
      <div data-identity-block>Identity</div>
      <div data-issue-view-row>View row</div>
      <div data-body-frame><main data-page-column>Body</main></div>
      <aside data-issue-sidebar-slot>Sidebar</aside>
    </div></div>
  `);
  const overlaid = await page.evaluate(measureWidths, { expectColumn: true });
  expect(overlaid.missing).toEqual([]);
  expect(overlaid.allocationErrors).toEqual([]);
  expect(judgeWidths({ route: "overlaid-sidebar", width: 1440 }, overlaid)).toHaveLength(1);
  expect(overlaid.panelOverlaps).toEqual([
    {
      selector: "[data-issue-sidebar-slot]",
      columnRight: 1440,
      panelLeft: 1088,
    },
  ]);
}

async function checkSidebarControlsFixture(page: Page): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.setContent(`
    <style>
      body { margin:0 } button, [role="button"] { box-sizing:border-box; width:100px; height:28px }
      [data-issue-header] { display:contents }
      [data-filter-row] { position:relative; height:32px; top:32px }
      [data-testid="header"] { position:absolute; top:0; left:0 }
      [data-testid="view"] { position:absolute; top:-32px; left:100px }
      [data-testid="icon-rail"] { position:fixed; top:0; left:0; width:56px; height:900px }
      [data-body-frame] { margin-top:32px; width:1088px; height:1000px }
      [data-body-frame] > div { box-sizing:border-box; height:1000px; padding-left:56px }
      [data-page-column] { box-sizing:border-box; height:1000px; padding:0 24px }
      aside { position:sticky; top:64px; margin-left:1088px; margin-top:-1000px;
        width:352px; max-height:836px; height:900px; overflow-y:auto; flex-shrink:0 }
      [data-issue-references] { height:28px; margin-top:12px }
    </style>
    <div data-testid="icon-rail"></div>
    <main data-issue-page data-page-frame>
      <header data-issue-header><button data-testid="header"><span role="button">Nested</span></button></header>
      <div data-filter-row><button data-testid="view">View</button></div>
      <div data-body-frame><div><div data-page-column data-testid="issue-column">Body
        <div data-issue-references><span>Referenced by (0)</span></div>
      </div></div></div>
      <aside data-issue-sidebar-slot>Sidebar</aside>
    </main>
  `);
  const options = { controls: true };
  expect(await page.evaluate(measureIssueGeometry, options)).toMatchObject({
    missing: [],
    overlaps: [],
    problems: [],
  });
  await page.addStyleTag({
    content:
      '[data-testid="view"] { left:98px; top:-6px } aside { position:fixed; left:197px; top:0; margin:0 }',
  });
  // The static fixture and its synchronous style edit are complete before measuring this defect.
  const reading = await page.evaluate(measureIssueGeometry, options);
  expect(reading.overlaps).toHaveLength(3);
  expect(reading.overlaps).toContainEqual(
    expect.objectContaining({
      first: expect.objectContaining({
        selector: expect.stringContaining('[data-testid="issue-column"]'),
      }),
      second: expect.objectContaining({ selector: "[data-issue-sidebar-slot]" }),
      kind: "sidebar",
      width: 352,
      height: 772,
    })
  );
  expect(reading.overlaps).toContainEqual({
    first: {
      box: { height: 28, width: 100, x: 0, y: 0 },
      selector: expect.stringContaining('button[data-testid="header"]'),
    },
    second: {
      box: { height: 28, width: 100, x: 98, y: 26 },
      selector: expect.stringContaining('button[data-testid="view"]'),
    },
    height: 2,
    kind: "controls",
    width: 2,
  });
  expect(reading.overlaps).toContainEqual(
    expect.objectContaining({
      first: expect.objectContaining({
        selector: expect.stringContaining('button[data-testid="view"]'),
      }),
      second: expect.objectContaining({ selector: "[data-issue-sidebar-slot]" }),
      kind: "sidebar",
      width: 1,
    })
  );
  // A boxless scope with no drawn controls, or with its marker removed, still fails.
  const hiddenHeader = await page.addStyleTag({
    content: '[data-testid="header"] { display:none }',
  });
  // The static fixture's completed style edit hides the only header control before this reading.
  expect((await page.evaluate(measureIssueGeometry, options)).missing).toEqual([
    "[data-issue-header]",
  ]);
  await hiddenHeader.evaluate((style) => {
    style.parentNode?.removeChild(style);
  });
  await page.locator("[data-issue-header]").evaluate((header) => {
    header.removeAttribute("data-issue-header");
  });
  // Removing the marker completed synchronously; this reading must report its absence.
  expect((await page.evaluate(measureIssueGeometry, options)).missing).toEqual([
    "[data-issue-header]",
  ]);
}

async function checkIssueBoxFixture(page: Page): Promise<void> {
  const tree = `
    <style>
      body { margin:0 } main { width:300px } article { height:40px }
      [data-page-column] { box-sizing:border-box; padding:0 24px }
      [data-issue-references] { height:28px; margin-top:12px }
    </style>
    <div data-page-frame><main data-issue-page><div data-body-frame>
      <div data-page-column data-testid="issue-column">
        <article><button data-testid="shifted">Go</button></article>
        <p>Another box</p>
        <div data-issue-references><span>Referenced by (0)</span></div>
      </div>
    </div></main></div>
  `;
  const options = { snapshot: true };
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.setContent(tree);
  // The static fixture is ready to measure when `setContent` completes.
  const originalReading = await page.evaluate(measureIssueGeometry, options);
  expect(originalReading.missing).toEqual([]);
  expect(originalReading.problems).toEqual([]);
  const original = originalReading.snapshot;
  await page.setContent(tree);
  await page.addStyleTag({ content: "main { margin: 23px 0 0 56px; }" });
  // The inline style is in place, so this sample includes the fixed margin.
  const shifted = (await page.evaluate(measureIssueGeometry, options)).snapshot;
  if (original === undefined || shifted === undefined)
    throw new Error("issue fixture drew no snapshot");
  expect(compareIssueBoxes(original, shifted)).toBeUndefined();
  const move = await page.addStyleTag({ content: "button { position: relative; left: 1px; }" });
  // The inline style is in place, so this sample includes the one-pixel shift.
  const onePixel = (await page.evaluate(measureIssueGeometry, options)).snapshot;
  if (onePixel === undefined) throw new Error("issue fixture drew no snapshot");
  expect(compareIssueBoxes(original, onePixel)).toBeUndefined();
  await move.evaluate((style) => {
    style.textContent = "button { position: relative; left: 2px; }";
  });
  // The style edit completes before this sample reads the two-pixel shift.
  const twoPixels = (await page.evaluate(measureIssueGeometry, options)).snapshot;
  if (twoPixels === undefined) throw new Error("issue fixture drew no snapshot");
  expect(compareIssueBoxes(original, twoPixels)).toMatchObject({
    kind: "box",
    open: { box: { x: 24 }, selector: 'button[data-testid="shifted"]' },
    reference: { box: { x: 26 }, selector: 'button[data-testid="shifted"]' },
  });
}

async function checkIssueAnchorFixture(page: Page): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  const tree = `
    <style>
      :root { --issue-identity-height:100px } body { margin:0 }
      [data-testid="icon-rail"] { position:fixed; width:56px; height:900px }
      header { height:100px }
      [data-body-frame] { width:1056px; height:1400px }
      [data-body-frame] > div { display:flex; align-items:flex-start; padding-left:56px }
      [data-testid="issue-contents"] {
        position:sticky; top:var(--issue-identity-height);
        height:calc(100vh - var(--issue-identity-height)); width:280px; flex-shrink:0
      }
      [data-page-column] {
        box-sizing:border-box; min-width:0; flex:1; display:flex; flex-direction:column;
        min-height:1400px; padding:0 24px
      }
      [data-issue-references] { height:28px; margin-top:12px }
      [data-testid="sticky-foot"] { position:sticky; bottom:0; height:40px; margin-top:auto }
      [data-testid="sticky-foot"] span { display:block; height:20px }
    </style>
    <aside data-testid="icon-rail"></aside>
    <div data-page-frame><main data-issue-page>
      <header>Identity</header>
      <div data-body-frame><div>
        <aside data-testid="issue-contents"><div data-testid="pane-child">Contents</div></aside>
        <div data-page-column data-testid="issue-column">
          <article>Body</article>
          <div data-issue-references><span>Referenced by (0)</span></div>
          <footer data-testid="sticky-foot"><span>Composer</span></footer>
        </div>
      </div></div>
    </main></div>
  `;
  await page.setContent(tree);
  // The static fixture is complete; this sample includes the original sticky and pane anchors.
  const original = await page.evaluate(measureIssueGeometry, { snapshot: true });
  expect(original.missing).toEqual([]);
  expect(original.problems).toEqual([]);
  await page.evaluate(() => {
    document.documentElement.style.setProperty("--issue-identity-height", "140px");
  });
  // The inherited identity input changed synchronously, without copying a measured pane height.
  const changedIdentity = await page.evaluate(measureIssueGeometry, { snapshot: true });
  expect(changedIdentity.problems).toEqual([]);
  if (original.snapshot === undefined || changedIdentity.snapshot === undefined)
    throw new Error("anchor fixture drew no snapshot");
  expect(compareIssueBoxes(original.snapshot, changedIdentity.snapshot)).toBeUndefined();
  const move = await page.addStyleTag({
    content: '[data-testid="pane-child"] { position:relative; top:2px }',
  });
  // The completed style insertion moves a real pane descendant, not its comparison metadata.
  const movedChild = await page.evaluate(measureIssueGeometry, { snapshot: true });
  if (movedChild.snapshot === undefined) throw new Error("anchor fixture drew no snapshot");
  expect(compareIssueBoxes(original.snapshot, movedChild.snapshot)).toMatchObject({
    kind: "box",
    reference: { selector: 'div[data-testid="pane-child"]' },
  });
  await move.evaluate((el) => {
    el.parentNode?.removeChild(el);
  });
  const wrongHeight = await page.addStyleTag({
    content: '[data-testid="issue-contents"] { height:758px }',
  });
  // The static pane is now two pixels short of its own viewport-minus-identity allocation.
  const short = await page.evaluate(measureIssueGeometry, { snapshot: true });
  expect(short.problems?.some((problem) => problem.startsWith("Contents height"))).toBe(true);
  await wrongHeight.evaluate((el) => {
    el.parentNode?.removeChild(el);
  });
  const rest = await page.addStyleTag({ content: "[data-body-frame] { margin-top:200px }" });
  // Moving the static host down leaves Contents at rest rather than at its sticky edge.
  const atRest = await page.evaluate(measureIssueGeometry, { snapshot: true });
  if (atRest.snapshot === undefined) throw new Error("anchor fixture drew no snapshot");
  expect(compareIssueBoxes(changedIdentity.snapshot, atRest.snapshot)).toMatchObject({
    kind: "invalid",
    reason: expect.stringContaining("at rest vs at edge"),
  });
  await rest.evaluate((el) => {
    el.parentNode?.removeChild(el);
  });
  await page.locator('[data-testid="sticky-foot"]').evaluate((el) => {
    el.replaceChildren();
    el.style.height = "0";
  });
  // The empty wrapper still has a real horizontal box and must retain its sticky anchor.
  const emptyFoot = await page.evaluate(measureIssueGeometry, { snapshot: true });
  expect(emptyFoot.snapshot?.elements).toContainEqual(
    expect.objectContaining({
      selector: 'footer[data-testid="sticky-foot"]',
      box: expect.objectContaining({ height: 0 }),
      anchor: expect.objectContaining({ kind: "sticky", edge: "bottom", atEdge: true }),
    })
  );
}

async function checkReferencedByFixture(page: Page): Promise<void> {
  const tree = (phone: boolean, long: boolean) => `
    <style>
      :root { --issue-rail-width:${phone ? 0 : 56}px; --page-inset:${phone ? 14 : 24}px }
      * { box-sizing:border-box } html { overflow-anchor:none } body { margin:0 }
      [data-testid="icon-rail"] { position:fixed; width:var(--issue-rail-width); height:900px }
      [data-body-frame] { width:640px }
      [data-body-frame] > div { display:flex; padding-left:var(--issue-rail-width) }
      [data-page-column] {
        flex:1; min-width:0; min-height:900px; padding:24px var(--page-inset);
        display:flex; flex-direction:column
      }
      article { height:${long ? 1000 : 80}px; flex-shrink:0 }
      [data-issue-references] { height:36px; margin-top:${phone ? 24 : 12}px; flex-shrink:0 }
      [data-issue-references] button { height:36px; width:100%; display:block }
      footer { position:sticky; bottom:0; height:40px; flex-shrink:0; margin-top:auto }
      [data-issue-sidebar-slot] { height:80px }
      [data-frame-inset] {
        margin-inline-start:var(--issue-rail-width); padding-inline:var(--page-inset)
      }
    </style>
    <aside data-testid="icon-rail"></aside>
    <div data-page-frame><main data-issue-page><div data-issue-body-row>
      <div data-body-frame><div data-testid="inner-row">
        <div data-page-column data-testid="issue-column">
          <article>Body</article>
          ${phone ? "" : "<div data-issue-references><button><span>Referenced by (1)</span></button></div>"}
          <footer><span data-testid="later">Composer</span></footer>
        </div>
      </div></div>
      <aside data-issue-sidebar-slot></aside>
      ${phone ? "<div data-frame-inset><div data-issue-references><button><span>Referenced by (1)</span></button></div></div>" : ""}
    </div></main></div>
  `;
  for (const long of [false, true]) {
    await page.setViewportSize({ height: 900, width: 1024 });
    await page.setContent(tree(false, long));
    await page.locator("[data-issue-references]").evaluate((el) => {
      el.setAttribute("style", "color: rgb(1, 2, 3); --probe-marker: retained");
      const win = window as Window & { probeChildChanges?: number };
      win.probeChildChanges = 0;
      new MutationObserver((records) => {
        win.probeChildChanges = (win.probeChildChanges ?? 0) + records.length;
      }).observe(document, { childList: true, subtree: true });
    });
    // The static source is settled; the synchronous probe must restore its exact inline attribute.
    const candidate = await page.evaluate(measureIssueGeometry, {
      snapshot: true,
      comparisonViewport: 640,
    });
    expect(candidate.missing).toEqual([]);
    expect(candidate.problems).toEqual([]);
    expect(await page.locator("[data-issue-references]").getAttribute("style")).toBe(
      "color: rgb(1, 2, 3); --probe-marker: retained"
    );
    expect(
      await page.evaluate(
        () => (window as Window & { probeChildChanges?: number }).probeChildChanges
      )
    ).toBe(0);
    if (candidate.snapshot === undefined) throw new Error("Referenced by fixture drew no snapshot");
    const ancestors = candidate.snapshot.elements.filter(
      (el) => el.heightWithoutReferences !== undefined
    );
    expect(ancestors.map((el) => el.selector)).toEqual([
      "[data-body-frame]",
      'div[data-testid="inner-row"]',
      'div[data-testid="issue-column"]',
    ]);
    for (const ancestor of ancestors)
      expect(ancestor.box.height - (ancestor.heightWithoutReferences ?? Number.NaN)).toBe(
        long ? 48 : 0
      );

    await page.setViewportSize({ height: 900, width: 640 });
    await page.setContent(tree(true, long));
    // The unmodified phone fixture independently proves placement and both original inset edges.
    const originalPhone = await page.evaluate(measureIssueGeometry, { snapshot: true });
    expect(originalPhone.missing).toEqual([]);
    expect(originalPhone.problems).toEqual([]);
    expect(await page.locator("[data-issue-references]").getAttribute("style")).toBeNull();
    await page.evaluate(() => {
      document.documentElement.style.setProperty("--issue-rail-width", "56px");
      document.documentElement.style.setProperty("--page-inset", "24px");
    });
    // Only shared shell inputs changed; the normalized reference retains its real measured B.
    const reference = await page.evaluate(measureIssueGeometry, {
      snapshot: true,
      originalInsets: false,
    });
    expect(reference.problems).toEqual([]);
    if (reference.snapshot === undefined) throw new Error("Referenced by fixture drew no snapshot");
    expect(compareIssueBoxes(candidate.snapshot, reference.snapshot)).toBeUndefined();
    const moved = await page.addStyleTag({
      content: "[data-issue-references] span { position:relative; left:2px }",
    });
    // The real descendant moved after the fixture's shell inputs settled.
    const movedDescendant = await page.evaluate(measureIssueGeometry, {
      snapshot: true,
      originalInsets: false,
    });
    if (movedDescendant.snapshot === undefined)
      throw new Error("Referenced by fixture drew no snapshot");
    expect(compareIssueBoxes(candidate.snapshot, movedDescendant.snapshot)).toMatchObject({
      kind: "box",
      reference: { selector: "span" },
    });
    await moved.evaluate((el) => {
      el.parentNode?.removeChild(el);
    });
    await page.locator("[data-issue-references] span").evaluate((el) => el.remove());
    // Removing a drawn descendant must not shift the later body elements into its correspondence.
    const absentDescendant = await page.evaluate(measureIssueGeometry, {
      snapshot: true,
      originalInsets: false,
    });
    if (absentDescendant.snapshot === undefined)
      throw new Error("Referenced by fixture drew no snapshot");
    expect(compareIssueBoxes(candidate.snapshot, absentDescendant.snapshot)).toMatchObject({
      kind: "list",
    });
  }
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.setContent(tree(false, true));
  await page.addStyleTag({
    content:
      '[data-testid="issue-column"]:has(> [data-issue-references][style*="display: none"]) { min-height:2400px }',
  });
  // Hiding the real subtree now grows an ancestor, which is an invalid contribution measurement.
  const invalid = await page.evaluate(measureIssueGeometry, {
    snapshot: true,
    comparisonViewport: 640,
  });
  expect(
    invalid.problems?.some((problem) => problem.includes("invalid Referenced by contribution"))
  ).toBe(true);
  expect(await page.locator("[data-issue-references]").getAttribute("style")).toBeNull();
  await page.setContent(tree(false, true));
  await page.locator("[data-issue-references]").evaluate((el) => {
    el.style.height = "1200px";
  });
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  // At the document's end this oversized subtree clamps scroll during hiding; drift must fail.
  const drift = await page.evaluate(measureIssueGeometry, {
    snapshot: true,
    comparisonViewport: 640,
  });
  expect(drift.problems?.some((problem) => /restor|moved scroll/.test(problem))).toBe(true);
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.setContent(tree(false, false));
  await page.locator("[data-issue-references]").evaluate((el) => {
    document.querySelector("[data-issue-body-row]")?.append(el);
  });
  // A wide viewport cannot claim the phone relocation just because the element was moved there.
  const misplaced = await page.evaluate(measureIssueGeometry, { snapshot: true });
  expect(misplaced.problems).toContain(
    "Referenced by must stand inside issue-column above the composer from 761 px"
  );
  await page.setContent(tree(false, false));
  await page.locator("[data-issue-references]").evaluate((el) => {
    el.style.marginLeft = "2px";
  });
  // The original inset check must reject either bad edge even without an equal-B comparison.
  const badInset = await page.evaluate(measureIssueGeometry, { snapshot: true });
  expect(badInset.problems?.some((problem) => problem.includes("Referenced by inset edges"))).toBe(
    true
  );
  await page.setContent(tree(false, false));
  await page.locator("[data-issue-references]").evaluate((el) => {
    el.removeAttribute("data-issue-references");
  });
  // The element still draws, but losing the real product marker cannot exempt it from the proof.
  const absent = await page.evaluate(measureIssueGeometry, { snapshot: true });
  expect(absent.missing).toContain("[data-issue-references] (exactly one drawn Referenced by)");
}

async function checkControlledFooterFixture(page: Page): Promise<void> {
  await installBodyProof(page);
  const origin = "http://layout-body-proof.test";
  await page.route(`${origin}/`, (route) =>
    route.fulfill({
      contentType: "text/html",
      body: `<!doctype html><style>
      :root { font-size:16px; --issue-rail-width:0px; --page-inset:14px }
      @media (min-width:768px) { :root { --issue-rail-width:56px; --page-inset:24px } }
      * { box-sizing:border-box } body { margin:0 }
      [data-testid="icon-rail"] { position:fixed; width:var(--issue-rail-width); height:900px }
      [data-frame-inset] { margin-inline-start:var(--issue-rail-width); padding-inline:var(--page-inset) }
      [data-issue-body-row] { display:flex; flex-direction:column; min-width:0 }
      [data-body-frame] { flex:1; min-width:0 }
      [data-body-frame] > div { padding-left:var(--issue-rail-width) }
      [data-page-column] { min-height:900px; padding-inline:var(--page-inset) }
      [data-issue-sidebar-slot], [data-frame-inset] { order:1 }
      [data-issue-references] { height:28px; margin-top:24px }
    </style>
    <aside data-testid="icon-rail"></aside>
    <div data-page-frame><main data-issue-page>
      <header data-identity-block data-frame-inset>Identity</header>
      <div data-issue-view-row data-frame-inset>View row</div>
      <div data-issue-body-row>
        <div data-body-frame><div><div data-page-column data-testid="issue-column">Body</div></div></div>
        <aside data-issue-sidebar-slot>Sidebar</aside>
        <div data-frame-inset><div data-issue-references><span>Referenced by (0)</span></div></div>
      </div>
    </main></div>`,
    })
  );
  await nextBodyInput(page, 640);
  await page.setViewportSize({ height: 900, width: 640 });
  await page.goto(`${origin}/`);
  await expect(page.locator("[data-layout-proof-allocation]")).toHaveCount(1);
  await readBodyInput(page, 640, 640);
  // The static host is mounted; this proves the footer is on its own line, not beside B.
  const footer = await page.locator("[data-issue-references]").evaluate((el) => {
    const box = el.getBoundingClientRect();
    const body = document.querySelector("[data-body-frame]")?.getBoundingClientRect();
    if (body === undefined) throw new Error("controlled footer fixture has no B");
    return { left: box.left, right: box.right, top: box.top, bodyBottom: body.bottom };
  });
  expect(footer).toMatchObject({ left: 14, right: 626 });
  expect(footer.top).toBeGreaterThanOrEqual(footer.bodyBottom);
  await page.evaluate(() => {
    document.documentElement.style.setProperty("--issue-rail-width", "56px");
    document.documentElement.style.setProperty("--page-inset", "24px");
  });
  // Every P-level inset box receives the same changed inputs; no footer-only rule is installed.
  const normalized = await page.locator("[data-issue-references]").evaluate((el) => {
    const { left, right } = el.getBoundingClientRect();
    return { left, right };
  });
  expect(normalized).toEqual({ left: 80, right: 616 });
  await page.locator("[data-layout-proof-allocation]").evaluate((el) => {
    el.style.order = "2";
  });
  await expect(readBodyInput(page, 640, 640)).rejects.toThrow("flex line");
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto(`${origin}/`);
  await expect(page.locator("[data-layout-proof-allocation]")).toHaveCount(1);
  await readBodyInput(page, 1024, 640);
  await page.locator("[data-layout-proof-allocation]").evaluate((el) => {
    el.style.marginLeft = "1px";
  });
  await expect(readBodyInput(page, 1024, 640)).rejects.toThrow("right edge");
}

/** How long the settle row holds the shown document's own Inbox read, and then the Inbox mark,
 *  before it lets each go. */
const HOLD_MS = 1000;

/** `count` closed groups of eleven, each with a "+1" control as `CappedGroup` draws it: it reads
 *  `aria-expanded="false"`, names its group in `aria-controls`, and opens it when pressed. */
function closedGroups(count: number): string {
  return Array.from(
    { length: count },
    (_, index) =>
      `<div data-layout-group="g${index + 1}" id="group-${index + 1}">${entries(11)}` +
      `<button aria-controls="group-${index + 1}" aria-expanded="false" data-layout-more type="button" ` +
      `onclick="this.parentElement.setAttribute('data-layout-open', ''); this.setAttribute('aria-expanded', 'true')">+1</button></div>`
  ).join("");
}
