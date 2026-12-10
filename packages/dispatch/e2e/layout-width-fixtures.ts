/** The fixtures the width rule's own row runs (`e2e/layout-measure.stub.e2e.ts`, "the width rule
 *  finds what R1 forbids", in its step "sidebar allocations and header controls use their real
 *  boxes"): each draws a page of the issue page's hosts, from `page.setContent` or a route, and
 *  holds what the instrument reads of it (`measureWidths`, `measureIssueGeometry`,
 *  `readBodyInput`) to what the page draws, failing on each defect it plants. Each takes the
 *  row's page rather than the stubbed layer's `test`, so the row and its steps stay in the spec
 *  file. */
import { expect, type Page } from "@playwright/test";

import { compareIssueBoxes, measureIssueGeometry } from "./layout-issue-measure";
import { judgeWidths } from "./layout-judges";
import { installBodyProof, nextBodyInput, readBodyInput } from "./layout-proof";
import { measureWidths } from "./layout-width-measure";

export async function checkSidebarColumnFixture(page: Page): Promise<void> {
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

export async function checkSidebarControlsFixture(page: Page): Promise<void> {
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

export async function checkIssueBoxFixture(page: Page): Promise<void> {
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

export async function checkIssueAnchorFixture(page: Page): Promise<void> {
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

export async function checkReferencedByFixture(page: Page): Promise<void> {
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

export async function checkControlledFooterFixture(page: Page): Promise<void> {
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
