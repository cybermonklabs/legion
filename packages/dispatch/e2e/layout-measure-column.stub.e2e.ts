/** @stack stub
 *  The column rule's own controls: `measureLayout` (`e2e/layout-measure.ts`) with `column` and
 *  `judgeReading` (`e2e/layout-check.ts`) read small pages this file writes into the browser with
 *  `page.setContent` (`e2e/layout-measure-page.ts`), so the rows need no answer at all - no
 *  recording, no server, no seed. Each way a column stops short of the room it is laid out in is
 *  drawn once and must be reported as its one `capped-column` breach; every block the rule leaves
 *  to its own width is drawn on one page and must report nothing; the page's own region is held
 *  to the room beside its siblings; the rule is off where a reading does not ask for it; and a
 *  reading that compared no column fails. */
import { expect } from "@playwright/test";

import { judgeReading } from "./layout-check";
import {
  type DrawnBreach,
  entries,
  failureIdentities,
  LONG,
  measure,
  measureBody,
  missedBreaches,
} from "./layout-measure-page";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { stubbed } from "./stub/stub-test";

// No row takes a `scene`, so no seed ever runs and no recording is read or written.
const test = stubbed(async () => ({}));

const cappedSection = `<section data-testid="capped" style="max-width: 200px">${LONG}</section>`;

/** Each way a column stops short of the room it is laid out in - its page, the test id of the
 *  block that stops short, and its name - and so the one breach it must be reported as: the
 *  outermost block that stops short, never a block it holds. */
const cappedCases: readonly (readonly [body: string, testId: string, name: string])[] = [
  [cappedSection, "capped", "a column held to a maximum width"],
  [
    '<section data-testid="centred" style="margin: 0 auto; max-width: 200px">words</section>',
    "centred",
    "a column centred at a maximum width",
  ],
  [
    '<div data-testid="fixed" style="width: 200px">words</div>',
    "fixed",
    "a column of a fixed width",
  ],
  [
    '<section data-testid="min-capped" style="max-width: min(200px, 100%)">words</section>',
    "min-capped",
    "a column held to the smaller of a length and the room",
  ],
  [
    '<section data-testid="inset" style="margin-left: 32px">words</section>',
    "inset",
    "a column a page's own margin narrows",
  ],
  [
    '<section data-testid="two-short" style="margin-right: 2px">words</section>',
    "two-short",
    "a column two pixels short of the room",
  ],
  [
    '<section><h2>Jobs</h2><div data-testid="capped-table" style="max-width: 200px">' +
      "<table><tr><td>a job</td></tr></table></div></section>",
    "capped-table",
    "a table's box held to a maximum width inside a column that fills",
  ],
  [
    '<section style="display: flex; flex-direction: column">' +
      '<div data-testid="capped-in-flex" style="max-width: 200px">words</div></section>',
    "capped-in-flex",
    "a block held to a maximum width in a column flexbox that stretches it",
  ],
  [
    '<div style="align-items: center; display: flex; flex-direction: column">' +
      '<section data-testid="centred-item" style="max-width: 200px; width: 100%">words</section></div>',
    "centred-item",
    "a block held to a maximum width that a column flexbox centres",
  ],
  [
    '<div style="display: grid"><section data-testid="capped-in-grid" style="max-width: 200px">' +
      "words</section></div>",
    "capped-in-grid",
    "a block held to a maximum width in a grid of one track",
  ],
  [
    '<div style="border: 1px solid; padding: 16px">' +
      '<p data-testid="capped-in-box" style="max-width: 100px">inside a box</p></div>',
    "capped-in-box",
    "a block held to a maximum width inside a box with an inset of its own",
  ],
  [
    '<section data-testid="outer-cap" style="max-width: 200px">' +
      '<div style="max-width: 100px">words</div></section>',
    "outer-cap",
    "a capped column and the capped block it holds",
  ],
  [
    '<div style="display: flex; flex-direction: column">' +
      '<section data-testid="auto-capped" style="margin: 0 auto; max-width: 200px; width: 100%">' +
      "words</section></div>",
    "auto-capped",
    "a block centred by auto margins at a maximum width in a column flexbox",
  ],
  [
    '<div style="display: contents">' +
      '<section data-testid="capped-in-contents" style="max-width: 200px">words</section></div>',
    "capped-in-contents",
    "a capped column inside a wrapper that draws no box",
  ],
];
const cappedColumns: readonly DrawnBreach[] = cappedCases.map(([body, testId, name]) => ({
  body,
  kind: "capped-column" as const,
  locator: `[data-testid="${testId}"]`,
  name,
}));

/** Every block the column rule leaves to its own width, on one page: none may be reported. */
const fullColumns = [
  `<section><h1>Settings</h1><p>${LONG}</p><div><p>a block in a block</p></div></section>`,
  '<div style="border: 1px solid; padding: 16px"><p>a block that fills a box</p></div>',
  '<section style="margin-right: 1px">one pixel short of the room</section>',
  '<div style="display: flex; gap: 8px"><div style="width: 100px">a</div><div style="max-width: 120px">b</div></div>',
  '<div style="display: flex; flex-direction: column; align-items: flex-start"><div>short</div></div>',
  '<div style="display: grid; justify-items: start"><div>short in a grid</div></div>',
  // A block a column flexbox centres by its auto margins, at its own width and under no cap.
  '<div style="display: flex; flex-direction: column"><div style="margin: 0 auto">centred</div></div>',
  // An indent a column gives a block below the region's own columns.
  '<section><p style="margin-left: 24px">an indented line under a checkbox</p></section>',
  // A fieldset's legend keeps its own width.
  '<fieldset style="border: 0; display: grid; margin: 0; min-width: 0; padding: 0"><legend>Fields</legend><div>a field</div></fieldset>',
  '<div style="display: grid; grid-template-columns: 1fr 1fr"><div>a</div><div>b</div></div>',
  '<span style="display: inline-block; width: 100px">a chip</span>',
  "<table><tr><td>a table as wide as what it holds</td></tr></table>",
  '<div style="float: left; width: 100px">a float</div><div style="clear: both"></div>',
  '<div style="left: 0; position: absolute; top: 0; width: 100px">a layer</div>',
  '<div style="left: 0; position: fixed; top: 0; width: 100px">a panel</div>',
  '<section style="display: none; max-width: 100px">not drawn</section>',
  '<details><summary>More</summary><section style="max-width: 100px">folded</section></details>',
  `<a href="#main-content" style="clip-path: inset(50%); height: 44px; overflow: hidden; position: absolute; white-space: nowrap; width: 44px">Skip to content</a>`,
  // Screen-reader-only words in the flow, clipped to a pixel.
  '<p style="clip-path: inset(50%); height: 1px; overflow: hidden; white-space: nowrap; width: 1px">for a screen reader</p>',
  // A picture, an icon and a form control drawn as blocks keep their own widths.
  '<svg height="20" style="display: block" width="100"></svg>',
  `<img alt="" height="10" src="data:image/png;base64,${ONE_PIXEL_PNG}" style="display: block" width="100">`,
  '<input aria-label="A code" style="display: block; width: 100px">',
  // Audio, an embed and an object, which Tailwind's preflight draws as blocks, keep theirs too.
  '<audio controls style="display: block; width: 100px"></audio>',
  '<embed style="display: block; height: 10px; width: 100px" type="text/plain">',
  '<object aria-label="An object" style="display: block; height: 10px; width: 100px"></object>',
].join("");

test("the layout measure holds each column to the room it is laid out in, the page's own region to the room beside navigation, and fails a reading that compared no column @pr", async ({
  page,
}) => {
  expect(
    await missedBreaches(page, cappedColumns, true),
    "capped columns the measure did not report as their one breach"
  ).toEqual([]);

  const full = await measure(page, fullColumns, true);
  expect(full.breaches.map((breach) => `${breach.kind} ${breach.where}: ${breach.detail}`)).toEqual(
    []
  );
  expect(full.columns).toBeGreaterThan(0);

  // A block the region holds and no label names is named by its path, so two of them are two.
  const unnamed = await measure(
    page,
    '<section style="max-width: 200px">words</section><div style="max-width: 100px">words</div>',
    true
  );
  expect(unnamed.breaches.map((breach) => `${breach.kind} ${breach.locator}`)).toEqual([
    'capped-column main[data-testid="main-content"] > section',
    'capped-column main[data-testid="main-content"] > div',
  ]);
  // Each breach tells the person who trips it the one fix.
  for (const breach of unnamed.breaches) {
    expect(breach.detail).toMatch(/: remove the fixed maximum width from this container$/);
  }

  // The rule is read only where a row asks for it.
  const unasked = await measure(page, cappedSection);
  expect(unasked.breaches).toEqual([]);
  expect(unasked.columns).toBeUndefined();

  // The page's own region is held to the room its parent leaves beside navigation.
  const capped = await measure(
    page,
    `<section>words</section>${entries(120)}`,
    true,
    "max-width: 200px"
  );
  expect(capped.breaches.map((breach) => `${breach.kind} ${breach.locator}`)).toEqual([
    'capped-column [data-testid="main-content"]',
  ]);
  // A capped region leaves the walk below it unread, and is still no reading that compared none.
  expect(
    judgeReading({ route: "settings", width: 360 }, capped).map((failure) => failure.type)
  ).toEqual(["breach"]);
  expect(judgeReading({ route: "settings", width: 360 }, capped)[0]?.message).toContain(
    "beside navigation and open panels: remove the fixed maximum width from this container"
  );

  // A column a negative margin pulls past the region's room fails the reading, though the cap it
  // holds is left unread.
  const pulled = await measure(
    page,
    '<section style="margin-right: -16px"><div style="max-width: 100px">words</div></section>' +
      entries(120),
    true
  );
  expect(pulled.pastRoom).toHaveLength(1);
  expect(
    judgeReading({ route: "settings", width: 360 }, pulled).map((failure) => failure.type)
  ).toEqual(["past-room"]);

  // Navigation beside the region takes its room; navigation above it takes none.
  const beside = await measureBody(
    page,
    '<div style="display: flex"><nav style="width: 100px">Navigation</nav>' +
      '<main data-testid="main-content" style="flex: 1; min-width: 0"><section>words</section></main></div>',
    true
  );
  expect(beside.breaches).toEqual([]);
  expect(beside.columns).toBe(1);
  const above = await measureBody(
    page,
    "<div><nav>Navigation</nav>" +
      '<main data-testid="main-content" style="max-width: 200px"><section>words</section></main></div>',
    true
  );
  expect(above.breaches.map((breach) => `${breach.kind} ${breach.locator}`)).toEqual([
    'capped-column [data-testid="main-content"]',
  ]);

  // A reading held to the column rule that compared no column fails.
  const place = { route: "settings", width: 360 } as const;
  // A page whose region holds only a table and inline words: no column for the rule to compare.
  const none = await measure(
    page,
    `<table><tr><td>only a table</td></tr></table>${entries(120)}`,
    true
  );
  expect(none.columns).toBe(0);
  expect(failureIdentities(judgeReading(place, none))).toEqual([{ place, type: "no-column" }]);
  // No region at all reads no column either.
  expect((await measureBody(page, `<div>${entries(120)}</div>`, true)).columns).toBe(0);
});
