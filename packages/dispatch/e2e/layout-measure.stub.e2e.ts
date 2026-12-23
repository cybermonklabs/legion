/** @stack stub
 *  The layout instrument's own controls: `measureLayout` (`e2e/layout-measure.ts`) and
 *  `judgeReading` (`e2e/layout-check.ts`) read small pages this file writes into the browser with
 *  `page.setContent`, so the rows need no answer at all - no recording, no server, no seed - and
 *  run with the stubbed layer (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). Each
 *  defect the layout rule names is drawn once and must be reported, by kind
 *  and by the locator a failing row prints; each case the rule allows is drawn beside the others
 *  and must report nothing; and the judgement is held to failing every breach, its required groups
 *  and its floor. An instrument whose clean reading has never been seen to fail
 *  proves nothing, and these are the failures it is seen to report: each part below fails one of
 *  these rows when it is broken. */
import { readdirSync } from "node:fs";
import { join } from "node:path";

import { expect, type Page, type Route } from "@playwright/test";

import { webDistOf } from "./harness-processes";
import {
  expectPinnedFaces,
  judgeReading,
  PINNED_FAMILIES,
  PINNED_STACK_SHEET,
  pinFontFaces,
} from "./layout-check";
import { type LayoutReading, measureLayout } from "./layout-measure";
import {
  type DrawnBreach,
  entries,
  failureIdentities,
  LONG,
  measure,
  missedBreaches,
} from "./layout-measure-page";
import { openCappedGroups } from "./layout-routes";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import {
  type RouteAnsweredRequests,
  trackDocumentRequests,
  waitForRouteSettled,
} from "./review-routes";
import { stubbed } from "./stub/stub-test";

const test = stubbed(async () => ({}));

const PATH = "packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh";

const BARE_PATH = "packages/dispatch/e2e/acceptance/convertedverificationcheckwithalongpath.sh";

const PIXEL = `data:image/png;base64,${ONE_PIXEL_PNG}`;

const chipStrip = {
  body: `<div data-testid="strip" style="overflow-x: auto; white-space: nowrap; width: 200px">${entries(12)}</div>`,
  kind: "box-scroll",
  locator: '[data-testid="strip"]',
  name: "a row of chips that scrolls sideways",
} as const;

const defects: readonly DrawnBreach[] = [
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
    body:
      '<div style="overflow: hidden; width: 200px">' +
      '<div data-testid="cut" style="height: 20px; width: 400px">a block wider than its box ' +
      '<span><b style="display: inline-block; margin-left: 100px">and a chip</b></span></div></div>',
    kind: "clipped",
    locator: '[data-testid="cut"]',
    name: "a block cut off by the box that clips it, and the chip it holds",
  },
  {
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
    body:
      '<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 150px">' +
      '<span data-testid="chip" style="border-radius: 9999px; display: inline-flex">' +
      "Legion architect · INFRA-2969 replied</span></span>",
    kind: "clipped",
    locator: '[data-testid="chip"]',
    name: "a chip wider than the truncating box whose line it starts",
  },
  {
    body:
      '<div style="display: flex; justify-content: flex-end; width: 340px">' +
      '<button data-testid="first" style="flex-shrink: 0; width: 300px" type="button">first</button>' +
      '<button style="flex-shrink: 0; width: 300px" type="button">second</button></div>',
    kind: "clipped",
    locator: '[data-testid="first"]',
    name: "an element left of the viewport, which no scroll reaches",
  },
  {
    body: '<div data-testid="layer-box" style="height: 20px; left: 100px; position: fixed; top: 0; width: 400px"></div>',
    kind: "clipped",
    locator: '[data-testid="layer-box"]',
    name: "a box on a fixed layer past the viewport's right edge",
  },
  {
    body:
      '<p data-testid="clamp" style="-webkit-box-orient: vertical; -webkit-line-clamp: 2; display: -webkit-box; overflow: hidden; width: 200px">' +
      `${PATH} and the words of a second line that the clamp ends with its ellipsis</p>`,
    kind: "clipped",
    locator: '[data-testid="clamp"]',
    name: "a line-clamped box that cuts a line above its last",
  },
  {
    body:
      '<p data-testid="clamp-hides-none" style="-webkit-box-orient: vertical; -webkit-line-clamp: 2; display: -webkit-box; overflow: hidden; width: 200px">' +
      `The first line, then ${BARE_PATH}</p>`,
    kind: "clipped",
    locator: '[data-testid="clamp-hides-none"]',
    name: "a line-clamped box that hides no line and cuts its last",
  },
  {
    body:
      '<div data-testid="thumbs" style="display: flex; overflow-x: auto; width: 200px">' +
      `${`<img alt="" height="40" src="${PIXEL}" style="flex-shrink: 0" width="40">`.repeat(12)}</div>`,
    kind: "box-scroll",
    locator: '[data-testid="thumbs"]',
    name: "a strip of pictures each narrower than the box that scrolls for them",
  },
  {
    body:
      '<div data-testid="wide-strip" style="display: flex; overflow-x: auto; width: 200px">' +
      `${`<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0" width="250">`.repeat(3)}</div>`,
    kind: "box-scroll",
    locator: '[data-testid="wide-strip"]',
    name: "a strip of pictures each wider than the box that scrolls for them",
  },
  {
    body:
      '<div data-testid="pushed-picture" style="overflow-x: auto; width: 200px">' +
      `<img alt="" height="10" src="${PIXEL}" style="display: block; margin-left: 100px" width="150"></div>`,
    kind: "box-scroll",
    locator: '[data-testid="pushed-picture"]',
    name: "one picture narrower than the box, pushed past its edge",
  },
  {
    body:
      '<div data-testid="chip-then-picture" style="display: flex; overflow-x: auto; width: 200px">' +
      '<span style="flex-shrink: 0; width: 150px">a chip</span>' +
      `<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0" width="250"></div>`,
    kind: "box-scroll",
    locator: '[data-testid="chip-then-picture"]',
    name: "a chip, then a picture wider than the box",
  },
  {
    body:
      '<div data-testid="narrow-then-wide" style="display: flex; overflow-x: auto; width: 200px">' +
      `<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0" width="50">` +
      `<img alt="" height="10" src="${PIXEL}" style="flex-shrink: 0" width="250"></div>`,
    kind: "box-scroll",
    locator: '[data-testid="narrow-then-wide"]',
    name: "a narrow picture, then a wide one",
  },
  {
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
    body: `<pre data-testid="cut-pre" style="overflow: hidden; width: 100px">${"x".repeat(100)}</pre>`,
    kind: "clipped",
    locator: '[data-testid="cut-pre"]',
    name: "a code block that cuts its text with no ellipsis",
  },
  {
    body:
      '<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<img alt="" data-testid="cut-picture" height="10" src="${PIXEL}" width="300"></div>`,
    kind: "clipped",
    locator: '[data-testid="cut-picture"]',
    name: "a picture cut by a box whose ellipsis stands in for text",
  },
  {
    body:
      '<div style="display: flex; overflow: hidden; width: 200px">' +
      '<span style="flex-shrink: 0; width: 150px">a chip</span>' +
      `<img alt="" data-testid="pushed-picture-out" height="10" src="${PIXEL}" style="flex-shrink: 0" width="100"></div>`,
    kind: "clipped",
    locator: '[data-testid="pushed-picture-out"]',
    name: "a picture pushed out of its row",
  },
  {
    body: `<div data-testid="fixed-text" style="left: 10px; position: fixed; top: 0; white-space: nowrap; width: 100px">${"x".repeat(100)}</div>`,
    kind: "clipped",
    locator: '[data-testid="fixed-text"]',
    name: "a fixed box's own text that runs past the viewport",
  },
  {
    body:
      '<table><tr><td><div data-testid="cell-strip" style="overflow-x: auto; width: 100px">' +
      '<span style="display: inline-block; width: 300px">a strip of chips</span></div></td></tr></table>',
    kind: "box-scroll",
    locator: '[data-testid="cell-strip"]',
    name: "a strip of chips that scrolls in a table's cell",
  },
  {
    body:
      '<div data-layout-scroll="board" style="overflow-x: auto; width: 300px">' +
      '<div data-testid="card-strip" style="overflow-x: auto; width: 100px">' +
      '<span style="display: inline-block; width: 300px">a strip of chips</span></div></div>',
    kind: "box-scroll",
    locator: '[data-testid="card-strip"]',
    name: "a strip of chips that scrolls in a board's card",
  },
  {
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
    body:
      '<div data-layout-scroll="map" style="overflow-x: auto; width: 300px">' +
      '<div data-testid="map-strip" style="overflow-x: auto; width: 100px">' +
      '<span style="display: inline-block; width: 300px">a strip of chips</span></div></div>',
    kind: "box-scroll",
    locator: '[data-testid="map-strip"]',
    name: "a strip of chips that scrolls in a marked map's card",
  },
  {
    body:
      '<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 150px">' +
      '<span>Reply from a long sender name <span data-testid="chip-in-span" style="display: inline-flex">' +
      "Legion architect · INFRA-2969 replied</span></span></span>",
    kind: "clipped",
    locator: '[data-testid="chip-in-span"]',
    name: "a chip inside an inline span a truncating box excuses",
  },
  {
    body:
      '<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<div data-testid="block-text">${"x".repeat(100)}</div></div>`,
    kind: "clipped",
    locator: '[data-testid="block-text"]',
    name: "text in a block child of a truncating box",
  },
  {
    body:
      '<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<div><span data-testid="span-in-block">${LONG}</span></div></div>`,
    kind: "clipped",
    locator: '[data-testid="span-in-block"]',
    name: "a span in a block child of a truncating box",
  },
  {
    body:
      '<div style="display: flex; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<div style="min-width: 0"><span data-testid="span-in-flex-item">${LONG}</span></div></div>`,
    kind: "clipped",
    locator: '[data-testid="span-in-flex-item"]',
    name: "a span in a min-width-0 flex item of a truncating box",
  },
  {
    body:
      '<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">' +
      `<pre style="margin: 0"><span data-testid="highlight-in-pre">${LONG}</span></pre></div>`,
    kind: "clipped",
    locator: '[data-testid="highlight-in-pre"]',
    name: "a highlighted span of a code block a truncating box cuts",
  },
];

const allowed = [
  `<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">${LONG}</span>`,
  `<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px">Opened by <a href="#x">${LONG}</a></span>`,
  `<pre style="overflow-x: auto; width: 200px">${LONG}</pre>`,
  `<div style="overflow-x: auto; width: 200px"><pre>${LONG}</pre></div>`,
  `<pre style="overflow-x: auto; width: 200px"><span>${LONG}</span> <span>${LONG}</span></pre>`,
  `<div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px"><div style="overflow: hidden; text-overflow: ellipsis">${LONG}</div></div>`,
  `<span style="display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; width: 100px"><span style="display: contents"><a href="#x">${LONG}</a></span></span>`,
  `<div style="overflow-x: auto; width: 200px"><table><tr><td style="white-space: nowrap">${LONG}</td></tr></table></div>`,
  '<div style="overflow-x: auto; width: 200px"><div role="grid" style="height: 20px; width: 400px"></div></div>',
  `<div style="overflow-x: auto; width: 200px"><img alt="" height="10" src="${PIXEL}" style="display: block" width="400"></div>`,
  '<svg height="20" width="20"><rect height="10" width="40" x="-10" y="0"></rect></svg>',
  '<div data-layout-scroll="board" style="overflow-x: auto; width: 200px"><div style="display: flex; height: 20px; width: 800px"></div></div>',
  '<div data-layout-scroll="map" style="overflow-x: auto; width: 200px">' +
    '<div style="display: flex; gap: 48px; width: max-content">' +
    '<a href="#map-1" style="display: block; width: 256px">MAP-1 Pin the toolchain</a>' +
    '<a href="#map-2" style="display: block; width: 256px">MAP-2 Sign the packages</a></div></div>',
  `<div data-layout-group="labels" data-layout-open>${entries(15)}<button data-layout-more type="button">Show fewer</button></div>`,
  `<div data-layout-group="components">${entries(10)}<button data-layout-more type="button">+5</button></div>`,
  `<div style="position: relative">A label<span style="clip: rect(0, 0, 0, 0); height: 1px; overflow: hidden; position: absolute; white-space: nowrap; width: 1px">${LONG}</span></div>`,
  `<a href="#main-content" style="clip-path: inset(50%); height: 44px; overflow: hidden; position: absolute; white-space: nowrap; width: 44px">Skip to content, ${LONG}</a>`,
  `<div style="overflow: hidden; width: 200px"><details><summary>More</summary><div style="width: 400px">${LONG}</div></details></div>`,
  `<p style="-webkit-box-orient: vertical; -webkit-line-clamp: 2; display: -webkit-box; overflow: hidden; width: 200px">${LONG} ${LONG}</p>`,
  `<p style="-webkit-box-orient: vertical; -webkit-line-clamp: 2; display: -webkit-box; overflow: hidden; width: 200px">The first line, then ${PATH}</p>`,
  '<div style="left: 20px; position: fixed; top: 20px; width: 300px">A dialog inside the viewport</div>',
  '<div style="left: 0; position: fixed; top: 0; transform: translateX(-100%); width: 300px">A closed drawer</div>',
  `<div style="left: 10px; position: fixed; top: 60px; width: 100px">${LONG}</div>`,
  `<div style="left: 10px; overflow: hidden; position: fixed; text-overflow: ellipsis; top: 160px; white-space: nowrap; width: 100px">${"x".repeat(100)}</div>`,
  `<div style="display: flex; flex-wrap: wrap; gap: 4px; width: 200px">${entries(12)}</div>`,
  entries(120),
].join("");

test("the layout measure reports each defect the rule names, by kind and by locator", async ({
  page,
}) => {
  expect(
    await missedBreaches(page, defects),
    "defects the measure did not report as their one breach"
  ).toEqual([]);
});

test("the layout measure reports nothing of what the rule allows", async ({ page }) => {
  const reading = await measure(page, allowed);
  expect(
    reading.breaches.map((breach) => `${breach.kind} ${breach.where}: ${breach.detail}`)
  ).toEqual([]);
  expect([...reading.groups].sort()).toEqual(["components", "labels"]);
});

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
    selector: "html[data-issue-page-drawn]",
    why: "the new issue page's, which opens with the Inter the build ships (Dispatch Inter)",
  },
];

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

test("every font stack the app sets opens with a pinned face", async ({ page }) => {
  const assets = join(webDistOf("a"), "assets");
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
  for (const sheet of sheets) await page.addStyleTag({ path: join(assets, sheet) });
  await page.addStyleTag({ content: PINNED_STACK_SHEET });
  const overridden = OVERRIDDEN_STACKS.map(
    ({ selector, property }) => `${selector} { ${property}: `
  );
  const unexplained = (found: readonly string[]) =>
    found.filter((stack) => !overridden.some((rule) => stack.startsWith(rule)));
  const found = await page.evaluate(unpinnedStacks, [...PINNED_FAMILIES]);
  expect(unexplained(found)).toEqual([]);
  expect(overridden.filter((rule) => !found.some((stack) => stack.startsWith(rule)))).toEqual([]);
  const firsts = await page.evaluate(() =>
    [...document.querySelectorAll("[data-font]")].map((element) => [
      element.getAttribute("data-font"),
      getComputedStyle(element).fontFamily.split(",")[0]?.trim().replace(/^"|"$/g, ""),
    ])
  );
  expect(firsts).toHaveLength(6);
  expect(firsts.filter(([, first]) => !PINNED_FAMILIES.includes(first ?? ""))).toEqual([]);
  await page.addStyleTag({
    content: "@layer extra { .new-stack { font-family: Georgia, serif; } }",
  });
  expect(unexplained(await page.evaluate(unpinnedStacks, [...PINNED_FAMILIES]))).toEqual([
    ".new-stack { font-family: Georgia, serif }",
  ]);
});

test("a window scrolled sideways reads as it does unscrolled", async ({ page }) => {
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
  expect(said(await page.evaluate(measureLayout, { column: false }))).toEqual(expected);
});

test("a pinned face that does not load fails a reading, and the layout sheet reaches a document the page replaces", async ({
  page,
}) => {
  const origin = "http://layout-fonts.test";
  await page.route(`${origin}/`, (route) =>
    route.fulfill({
      body: '<!doctype html><p style="transition: opacity 2s">words</p>',
      contentType: "text/html",
    })
  );
  const fontRequests: string[] = [];
  page.on("request", (request) => {
    if (request.resourceType() === "font") fontRequests.push(request.url());
  });
  await pinFontFaces(page);
  await page.goto(`${origin}/`);
  await expectPinnedFaces(page);

  const firstDocument = await page.evaluate(() => performance.timeOrigin);
  await page.reload();
  expect(await page.evaluate(() => performance.timeOrigin)).not.toBe(firstDocument);
  const pinned = await page.evaluate(() => ({
    loadedFaces: [...document.fonts].filter((face) => face.status === "loaded").length,
    noTransitions:
      document
        .getElementById("layout-pinned-sheet")
        ?.textContent?.includes("transition: none !important") ?? false,
    transition: getComputedStyle(document.querySelector("p") as Element).transitionDuration,
  }));
  expect(pinned).toEqual({ loadedFaces: 10, noTransitions: true, transition: "0s" });
  await expectPinnedFaces(page);
  expect(fontRequests).toEqual([]);

  await page.evaluate(() => {
    for (const face of [...document.fonts]) {
      if (face.family.replace(/"/g, "") === "Liberation Sans" && face.weight === "700") {
        document.fonts.delete(face);
      }
    }
  });
  await expect(expectPinnedFaces(page)).rejects.toThrow("Liberation Sans 700 (no FontFace)");

  await page.goto(`${origin}/`);
  await page.evaluate(() => {
    const unreadable = new FontFace("Inter", new Uint8Array([0, 1, 2, 3]), { weight: "400" });
    unreadable.loaded.catch(() => undefined);
    document.fonts.add(unreadable);
  });
  await expect(expectPinnedFaces(page)).rejects.toThrow("Inter 400 (error)");
});

test("pinFontFaces refuses a page that loaded a document before its first pin", async ({
  page,
}) => {
  const origin = "http://layout-fonts.test";
  await page.route(`${origin}/`, (route) =>
    route.fulfill({ body: "<!doctype html><p>words</p>", contentType: "text/html" })
  );
  await page.goto(`${origin}/`);
  await expect(pinFontFaces(page)).rejects.toThrow(
    "pinFontFaces comes before the page's first goto"
  );
});

const LET_GO_AT_POLL = 3;

test("the settle wait of a page answered from routes waits on the Inbox mark and on the shown document's Inbox count reads, and on no replaced one's", async ({
  page,
}) => {
  const origin = "http://layout-settle.test";
  const html = (read: string) =>
    `<!doctype html><main>A page</main><script>fetch("/api/v1/me/asks/waiting-count?${read}")</script>`;
  const successor = Promise.withResolvers<Route>();
  let documents = 0;
  await page.route(`${origin}/`, async (route) => {
    documents += 1;
    if (documents === 1) await route.fulfill({ body: html("before"), contentType: "text/html" });
    else successor.resolve(route);
  });
  const reads: Route[] = [];
  await page.route(`${origin}/api/v1/me/asks/waiting-count?*`, (route) => {
    reads.push(route);
  });

  const requests = await trackDocumentRequests(page);
  await page.goto(`${origin}/`);
  await expect.poll(() => reads.length).toBe(1);
  await page.evaluate(() => {
    window.location.reload();
    setTimeout(() => void fetch("/api/v1/me/asks/waiting-count?after"), 50);
  });
  const held = await successor.promise;
  await expect.poll(() => reads.length).toBe(2);
  await held.fulfill({ body: html("shown"), contentType: "text/html" });
  await expect.poll(() => reads.length).toBe(3);
  const [before, after, shown] = reads;
  if (before === undefined || after === undefined || shown === undefined) {
    throw new Error(`the page sent ${reads.length} count reads, where the row reads three`);
  }
  const listed = await page.requests();
  for (const read of [before, after]) {
    expect(listed.includes(read.request())).toBe(true);
    expect([read.request().existingResponse(), read.request().failure()]).toEqual([null, null]);
  }
  expect(listed.indexOf(held.request())).toBeLessThan(listed.indexOf(after.request()));

  const drawn = { ready: (current: Page) => [current.getByRole("main")] };
  let polls = 0;
  let letGo: { readonly at: number; readonly reached: () => void } | undefined;
  const counted: RouteAnsweredRequests = {
    answers: "routes",
    inFlight: () => {
      polls += 1;
      if (letGo !== undefined && polls >= letGo.at) letGo.reached();
      return requests.inFlight();
    },
  };
  const heldUntil = (settled: Promise<unknown>): Promise<unknown> => {
    const reached = Promise.withResolvers<void>();
    letGo = { at: polls + LET_GO_AT_POLL, reached: reached.resolve };
    return Promise.race([reached.promise, settled]);
  };
  const order: string[] = [];

  const settledOnRead = waitForRouteSettled(page, drawn, counted).then(() =>
    order.push("settled on the read")
  );
  await heldUntil(settledOnRead);
  order.push("read answered");
  await shown.fulfill({ json: { count: 0 } });
  await settledOnRead;
  expect(order).toEqual(["read answered", "settled on the read"]);

  const marked = page.getByRole("main");
  await marked.evaluate((element) => element.setAttribute("data-inbox-count-pending", ""));
  const settledOnMark = waitForRouteSettled(page, drawn, counted).then(() =>
    order.push("settled on the mark")
  );
  await heldUntil(settledOnMark);
  order.push("mark gone");
  await marked.evaluate((element) => element.removeAttribute("data-inbox-count-pending"));
  await settledOnMark;
  expect(order).toEqual([
    "read answered",
    "settled on the read",
    "mark gone",
    "settled on the mark",
  ]);
});

test("a layout reading fails on a blank page, and on any breach of a drawn one", async ({
  page,
}) => {
  const place = { route: "control", width: 360 } as const;
  const blank = await measure(page, "<p>Loading…</p>");
  expect(failureIdentities(judgeReading(place, blank))).toEqual([
    { place, type: "too-few-elements" },
  ]);
  expect(judgeReading(place, blank)[0]?.message).toContain("fewer than 100");
  expect(judgeReading(place, blank, { minElements: 40 })[0]?.message).toContain("fewer than 40");
  await page.evaluate(() => {
    document.body.insertAdjacentHTML(
      "afterbegin",
      `<nav>${"<span>shell</span> ".repeat(200)}</nav>`
    );
  });
  expect(
    failureIdentities(judgeReading(place, await page.evaluate(measureLayout, { column: false })))
  ).toEqual([{ place, type: "too-few-elements" }]);

  const drawn = await measure(page, entries(120));
  expect(judgeReading(place, drawn)).toEqual([]);

  const scrolled = await measure(page, `${chipStrip.body}${entries(120)}`);
  expect(failureIdentities(judgeReading(place, scrolled))).toEqual([
    { count: 1, element: chipStrip.locator, kind: "box-scroll", place, type: "breach" },
  ]);
});

test("a layout reading counts the breaches of one element as one failure", async ({ page }) => {
  const place = { route: "counted", width: 360 } as const;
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

test("a layout reading fails on a required group no shown entry marks, and names a page-scroll breach by its own locator", async ({
  page,
}) => {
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
  for (const hidden of [
    `<div data-layout-group="labels" style="display: none">${entries(3)}</div>`,
    `<details><summary>Labels</summary><div data-layout-group="labels">${entries(3)}</div></details>`,
  ]) {
    const copy = await measure(page, `${hidden}${entries(120)}`);
    expect(failureIdentities(judgeReading(place, copy, { groups: ["labels"] }))).toEqual([
      { count: 1, element: "labels", kind: "group-missing", place, type: "breach" },
    ]);
  }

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
      { count: 1, element: '[data-testid="region"]', kind: "page-scroll", place, type: "breach" },
    ])
  );
});

function closedGroups(count: number): string {
  return Array.from(
    { length: count },
    (_, index) =>
      `<div data-layout-group="g${index + 1}" id="group-${index + 1}">${entries(11)}` +
      `<button aria-controls="group-${index + 1}" aria-expanded="false" data-layout-more type="button" ` +
      `onclick="this.parentElement.setAttribute('data-layout-open', ''); this.setAttribute('aria-expanded', 'true')">+1</button></div>`
  ).join("");
}

test("openCappedGroups opens every closed group, one press each, and stops at its bound", async ({
  page,
}) => {
  await measure(page, closedGroups(3));
  expect(await openCappedGroups(page, { atLeast: 3 })).toBe(3);
  expect(await page.locator("[data-layout-group]:not([data-layout-open])").count()).toBe(0);
  expect(await openCappedGroups(page, { atLeast: 0 })).toBe(0);
  await expect(openCappedGroups(page, { atLeast: 1 })).rejects.toThrow("fewer than 1");

  await measure(page, closedGroups(3));
  expect(await openCappedGroups(page, { atLeast: 1, group: "g2" })).toBe(1);
  expect(await page.locator("[data-layout-group]:not([data-layout-open])").count()).toBe(2);

  await measure(page, closedGroups(3));
  await expect(openCappedGroups(page, { atLeast: 0, maxPresses: 2 })).rejects.toThrow(
    "still closed"
  );
});
