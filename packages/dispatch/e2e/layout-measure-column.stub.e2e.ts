/** @stack stub
 *  The column rule's own controls: `measureLayout` (`e2e/layout-measure.ts`) with `column` and
 *  `judgeReading` (`e2e/layout-check.ts`) read small pages this file writes into the browser with
 *  `page.setContent` (`e2e/layout-measure-page.ts`), so the rows need no answer at all - no
 *  recording, no server, no seed. Each way a page's column stops short of the room beside
 *  navigation is drawn once and must be reported as its one `capped-column` breach; every block
 *  the rule leaves to its own width is drawn on one page and must report nothing; the rule is off
 *  where a reading does not ask for it; and a reading of a capped column fails, naming the breach
 *  and the route. */
import { expect } from "@playwright/test";

import { judgeReading } from "./layout-check";
import { entries, failureIdentities, LONG, measure } from "./layout-measure-page";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { stubbed } from "./stub/stub-test";

// No row takes a `scene`, so no seed ever runs and no recording is read or written.
const test = stubbed(async () => ({}));

/** A section held to a maximum width: the cap a page's column carried. */
const cappedSection = {
  body: `<section data-testid="capped" style="max-width: 200px">${LONG}</section>`,
  locator: '[data-testid="capped"]',
  name: "a column held to a maximum width",
} as const;

/** Each way a page's column stops short of the room beside navigation, and the one breach it must
 *  be reported as: the outermost block that stops short, never a block it holds. */
const cappedColumns: readonly {
  readonly name: string;
  readonly body: string;
  readonly locator: string;
}[] = [
  cappedSection,
  {
    body: '<section data-testid="centred" style="margin: 0 auto; max-width: 200px">words</section>',
    locator: '[data-testid="centred"]',
    name: "a column centred at a maximum width",
  },
  {
    body: '<div data-testid="fixed" style="width: 200px">words</div>',
    locator: '[data-testid="fixed"]',
    name: "a column of a fixed width",
  },
  {
    body: '<section data-testid="min-capped" style="max-width: min(200px, 100%)">words</section>',
    locator: '[data-testid="min-capped"]',
    name: "a column held to the smaller of a length and the room",
  },
  {
    body: '<section data-testid="inset" style="margin-left: 32px">words</section>',
    locator: '[data-testid="inset"]',
    name: "a column a page's own margin narrows",
  },
  {
    body:
      '<section><h2>Jobs</h2><div data-testid="capped-table" style="max-width: 200px">' +
      "<table><tr><td>a job</td></tr></table></div></section>",
    locator: '[data-testid="capped-table"]',
    name: "a table's box held to a maximum width inside a column that fills",
  },
  {
    body:
      '<section style="display: flex; flex-direction: column">' +
      '<div data-testid="capped-in-flex" style="max-width: 200px">words</div></section>',
    locator: '[data-testid="capped-in-flex"]',
    name: "a block held to a maximum width in a column flexbox that stretches it",
  },
  {
    body:
      '<section data-testid="outer-cap" style="max-width: 200px">' +
      '<div style="max-width: 100px">words</div></section>',
    locator: '[data-testid="outer-cap"]',
    name: "a capped column and the capped block it holds",
  },
  {
    body:
      '<div style="display: contents">' +
      '<section data-testid="capped-in-contents" style="max-width: 200px">words</section></div>',
    locator: '[data-testid="capped-in-contents"]',
    name: "a capped column inside a wrapper that draws no box",
  },
];

/** Every block the column rule leaves to its own width, on one page: none may be reported. */
const fullColumns = [
  `<section><h1>Settings</h1><p>${LONG}</p><div><p>a block in a block</p></div></section>`,
  // A box with an inset of its own holds its content, not the page's column.
  '<div style="border: 1px solid; padding: 16px"><p style="max-width: 100px">inside a box</p></div>',
  '<div style="display: flex; gap: 8px"><div style="width: 100px">a</div><div style="max-width: 120px">b</div></div>',
  '<div style="display: flex; flex-direction: column; align-items: flex-start"><div>short</div></div>',
  '<div style="display: grid; grid-template-columns: 1fr 1fr"><div>a</div><div>b</div></div>',
  '<span style="display: inline-block; width: 100px">a chip</span>',
  "<table><tr><td>a table as wide as what it holds</td></tr></table>",
  '<div style="float: left; width: 100px">a float</div><div style="clear: both"></div>',
  '<div style="left: 0; position: absolute; top: 0; width: 100px">a layer</div>',
  '<div style="left: 0; position: fixed; top: 0; width: 100px">a panel</div>',
  '<section style="display: none; max-width: 100px">not drawn</section>',
  '<details><summary>More</summary><section style="max-width: 100px">folded</section></details>',
  `<a href="#main-content" style="clip-path: inset(50%); height: 44px; overflow: hidden; position: absolute; white-space: nowrap; width: 44px">Skip to content</a>`,
  // A picture, an icon and a form control drawn as blocks keep their own widths.
  '<svg height="20" style="display: block" width="100"></svg>',
  `<img alt="" height="10" src="data:image/png;base64,${ONE_PIXEL_PNG}" style="display: block" width="100">`,
  '<input aria-label="A code" style="display: block; width: 100px">',
].join("");

test("the layout measure holds a page's column to the room beside navigation, and leaves every other block to its own width @pr", async ({
  page,
}) => {
  const missed: string[] = [];
  for (const capped of cappedColumns) {
    const reading = await measure(page, capped.body, true);
    const said = reading.breaches.map((breach) => `${breach.kind} ${breach.locator}`);
    if (said.join(" | ") !== `capped-column ${capped.locator}`) {
      missed.push(`${capped.name}: read as [${said.join(" | ")}]`);
    }
  }
  expect(missed, "capped columns the measure did not report as their one breach").toEqual([]);

  const full = await measure(page, fullColumns, true);
  expect(full.breaches.map((breach) => `${breach.kind} ${breach.where}: ${breach.detail}`)).toEqual(
    []
  );

  // The rule is read only where a row asks for it.
  expect((await measure(page, cappedSection.body)).breaches).toEqual([]);

  // A reading of a capped column fails, naming the breach and the route.
  const place = { route: "settings", width: 360 } as const;
  const failures = judgeReading(
    place,
    await measure(page, `${cappedSection.body}${entries(120)}`, true)
  );
  expect(failureIdentities(failures)).toEqual([
    { count: 1, element: cappedSection.locator, kind: "capped-column", place, type: "breach" },
  ]);
  expect(failures[0]?.message).toMatch(/^settings at 360: capped-column /);
});
