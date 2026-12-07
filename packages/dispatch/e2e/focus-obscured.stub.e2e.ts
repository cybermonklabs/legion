/** The focus-obscured instrument's own controls: `readFocusCover` and `walkFocus`
 *  (`e2e/focus-obscured.ts`) read small pages this file writes into the browser with
 *  `page.setContent`, and the row runs on every pull request with the stubbed layer
 *  (`e2e/stub/README.md`, "The stubbed layer"). Every case of the instrument is drawn once as a
 *  `test.step` inside one of three group steps (the cover read: what covers and the visible box;
 *  the walk; the timing) of one `@pr` test, and asserted with `expect.soft`, so a failing case
 *  names itself while the remaining cases still run. The instrument is one test and not three
 *  because the pull-request lane holds 350 rows (the lane rule in
 *  `e2e/__tests__/pull-request-lane.test.ts`) and a stubbed row always carries `@pr`, so a row of
 *  this file costs that lane one of its 350; the architect accepted the one test.
 *
 *  @stack stub its rows read only pages the row itself writes with `page.setContent`, so they need
 *  no answer at all: no recording, no server and no seed */
import { expect, type Page } from "@playwright/test";

import { BOX_CLIP_MISSING_MESSAGE, ensureBoxClip } from "./box-clip";
import { ELEMENT_DESCRIBER_MISSING_MESSAGE } from "./element-description";
import {
  FOCUS_BOUND,
  type FocusCoverReading,
  formatFocusElement,
  readFocusCover,
  sampleFocusCover,
  walkFocus,
} from "./focus-obscured";
import { stubbed } from "./stub/stub-test";

// No row takes a `scene`, so no seed ever runs and no recording is read or written.
const test = stubbed(async () => ({}));

const VIEWPORT = { width: 1280, height: 720 } as const;

/** Draws `body` in standards mode at a fixed desktop viewport with no default margins. */
async function drawPage(page: Page, body: string, head = ""): Promise<void> {
  await page.setViewportSize(VIEWPORT);
  await page.setContent(
    `<!doctype html><html><head><style>body { margin: 0; padding: 0; font: 16px/1.2 sans-serif; }${head}</style></head><body>${body}</body></html>`
  );
}

/** Focuses `selector` and takes one `readFocusCover` reading through `sampleFocusCover`. */
async function readFocused(page: Page, selector: string): Promise<FocusCoverReading> {
  await page.locator(selector).focus();
  const sample = await sampleFocusCover(page);
  return sample.reading;
}

// SLOW(>=2s): draws and reads a page for each cover and visible-box case; walks 401 buttons to
// test FOCUS_BOUND = 400 alongside the witness, sentinel, modal and drop cases; and tests the
// 500 ms per-frame recheck across one persistent cover, several persistent covers in one walk
// and transient cards.
test("focus-obscured instrument: the cover read, the walk and the timing @pr", async ({ page }) => {
  await test.step("the cover read (what covers: paint order, opacity, transparency, pointer-events, top layer, own content; the visible box: viewport, clips, sr-only, clip-path)", async () => {
    await test.step("An opaque fixed bar with pointer-events: none whose box holds the focused button's whole box", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="cover-bar" aria-label="Blocking bar" style="position: fixed; left: 80px; top: 80px; width: 160px; height: 80px; background: rgb(20, 20, 20); pointer-events: none"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered, "button covered despite pointer-events: none").toBe(true);
      expect
        .soft(reading.description ? formatFocusElement(reading.description) : "")
        .toContain("Submit");
      expect
        .soft(reading.parts.map((part) => formatFocusElement(part.description)).join(", "))
        .toContain("Blocking bar");
    });

    await test.step("The same bar over the lower half of the button", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="cover-bar" aria-label="Half bar" style="position: fixed; left: 80px; top: 120px; width: 160px; height: 40px; background: rgb(20, 20, 20); pointer-events: none"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered, "lower-half cover is not whole").toBe(false);
    });

    await test.step("Two opaque fixed bars that together hold the button's whole box, neither alone", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="top-bar" aria-label="Top bar" style="position: fixed; left: 80px; top: 90px; width: 160px; height: 30px; background: white"></div>
       <div id="bottom-bar" aria-label="Bottom bar" style="position: fixed; left: 80px; top: 120px; width: 160px; height: 30px; background: white"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered, "union of two bars covers the whole button").toBe(true);
      const names = reading.parts.map((part) => formatFocusElement(part.description)).join(", ");
      expect.soft(names).toContain("Top bar");
      expect.soft(names).toContain("Bottom bar");
    });

    await test.step("Two bars that leave a 1 px strip of the button uncovered", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="top-bar" style="position: fixed; left: 80px; top: 90px; width: 160px; height: 29px; background: white"></div>
       <div id="bottom-bar" style="position: fixed; left: 80px; top: 120px; width: 160px; height: 30px; background: white"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered, "1 px strip left uncovered").toBe(false);
    });

    await test.step("A sticky header inside a scroll container, over a row the focus reached", async () => {
      await drawPage(
        page,
        `<div id="scroller" style="height: 160px; width: 320px; overflow-y: auto; position: relative">
         <div id="sticky-head" aria-label="Sticky header" style="position: sticky; top: 0; height: 48px; background: white; z-index: 2">Header</div>
         <div style="height: 200px"></div>
         <button id="row-btn" style="display: block; width: 120px; height: 32px">Row action</button>
         <div style="height: 400px"></div>
       </div>`
      );
      // Scroll the row directly under the sticky header while keeping it inside the scroll box so
      // focusing does not scroll it away from the header.
      await page.evaluate(() => {
        const scroller = document.getElementById("scroller");
        const btn = document.getElementById("row-btn");
        if (scroller && btn) {
          scroller.scrollTop = btn.offsetTop;
          btn.focus({ preventScroll: true });
        }
      });
      const sample = await sampleFocusCover(page);
      expect.soft(sample.reading.covered, "sticky header covers focused row").toBe(true);
      expect
        .soft(sample.reading.parts.map((part) => formatFocusElement(part.description)).join(", "))
        .toContain("Sticky header");
    });

    await test.step("The opaque bar with visibility: hidden", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="bar" style="position: fixed; left: 80px; top: 80px; width: 160px; height: 80px; background: white; visibility: hidden"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered).toBe(false);
    });

    await test.step("The opaque bar with opacity: 0, and a bar inside an opacity: 0 ancestor", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="bar-self" style="position: fixed; left: 80px; top: 80px; width: 160px; height: 80px; background: white; opacity: 0"></div>
       <div style="opacity: 0">
         <div id="bar-child" style="position: fixed; left: 80px; top: 80px; width: 160px; height: 80px; background: white"></div>
       </div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered).toBe(false);
    });

    await test.step("A fixed bar with a transparent background and no drawn content over the button", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="bar" style="position: fixed; left: 80px; top: 80px; width: 160px; height: 80px; background: transparent"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered).toBe(false);
    });

    await test.step("A transparent fixed container whose opaque child covers the button's whole box", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="container" aria-label="Overlay container" style="position: fixed; left: 80px; top: 80px; width: 160px; height: 80px; background: transparent">
         <div style="width: 100%; height: 100%; background: rgb(0, 0, 0)"></div>
       </div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered).toBe(true);
      expect
        .soft(reading.parts.map((part) => formatFocusElement(part.description)).join(", "))
        .toContain("Overlay container");
    });

    await test.step("A transparent fixed container whose text covers part of the button", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: relative; margin: 100px 0 0 100px; width: 200px; height: 60px">Submit</button>
       <div id="container" style="position: fixed; left: 100px; top: 100px; width: 200px; height: 60px; background: transparent">hi</div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered).toBe(false);
    });

    await test.step("A fixed bar painted below the button (the button in a z-index: 10 positioned layer, the bar z-index: 1)", async () => {
      await drawPage(
        page,
        `<div style="position: relative; z-index: 10">
         <button id="target" style="margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       </div>
       <div id="bar" style="position: fixed; z-index: 1; left: 80px; top: 80px; width: 160px; height: 80px; background: white"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered).toBe(false);
    });

    await test.step("A focused button inside a modal <dialog> opened with showModal(), and a fixed bar with z-index: 9999 and an opaque background at the same coordinates outside the dialog", async () => {
      await drawPage(
        page,
        `<div id="outside-bar" style="position: fixed; z-index: 9999; inset: 0; background: black"></div>
       <dialog id="modal"><button id="dialog-btn" style="width: 120px; height: 40px">Close</button></dialog>`
      );
      await page.evaluate(() => {
        const dialog = document.getElementById("modal") as HTMLDialogElement | null;
        dialog?.showModal();
      });
      const reading = await readFocused(page, "#dialog-btn");
      expect.soft(reading.covered, "top-layer dialog sits above z-index 9999 bar").toBe(false);
    });

    await test.step("A fixed bar with z-index: 1 over a non-positioned button", async () => {
      await drawPage(
        page,
        `<button id="target" style="margin: 100px 0 0 100px; width: 120px; height: 40px">Submit</button>
       <div id="bar" style="position: fixed; z-index: 1; left: 80px; top: 80px; width: 160px; height: 80px; background: white"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered).toBe(true);
    });

    await test.step("A link inside the fixed bar itself takes the focus", async () => {
      await drawPage(
        page,
        `<nav id="bar" style="position: fixed; left: 0; top: 0; width: 300px; height: 60px; background: white">
         <a id="nav-link" href="#home" style="display: inline-block; width: 100px; height: 40px">Home</a>
       </nav>`
      );
      const reading = await readFocused(page, "#nav-link");
      expect.soft(reading.covered, "a part does not cover what it holds").toBe(false);
    });

    await test.step('A focusable region (tabindex="0") takes the focus, and an opaque fixed notice that is its own child paints over the region\'s whole visible box', async () => {
      await drawPage(
        page,
        `<div id="region" role="region" aria-label="Log region" tabindex="0" style="margin: 80px 0 0 80px; width: 200px; height: 100px">
         Log output
         <div id="notice" role="status" aria-label="Blocking notice" style="position: fixed; left: 60px; top: 60px; width: 240px; height: 140px; background: white">Notice</div>
       </div>`
      );
      const reading = await readFocused(page, "#region");
      expect.soft(reading.covered).toBe(true);
      expect
        .soft(reading.description ? formatFocusElement(reading.description) : "")
        .toContain("Log region");
      expect
        .soft(reading.parts.map((part) => formatFocusElement(part.description)).join(", "))
        .toContain("Blocking notice");
    });

    await test.step("The rail's case: a transparent sticky container over a fixed skip link with z-index: 50", async () => {
      await drawPage(
        page,
        `<a id="skip" href="#main" style="position: fixed; z-index: 50; left: 8px; top: 8px; width: 140px; height: 36px; background: white">Skip to content</a>
       <aside id="rail" style="position: sticky; top: 0; width: 220px; height: 400px; background: transparent">
         <div style="margin-top: 80px; height: 40px; background: white">Nav item</div>
       </aside>`
      );
      const reading = await readFocused(page, "#skip");
      expect.soft(reading.covered).toBe(false);
    });

    await test.step("A button half outside the viewport, its visible half under the bar", async () => {
      await drawPage(
        page,
        `<button id="target" style="position: absolute; left: -60px; top: 100px; width: 120px; height: 40px">Half off</button>
       <div id="bar" style="position: fixed; left: 0; top: 90px; width: 65px; height: 60px; background: white"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.unseen).toBe(false);
      expect.soft(reading.covered).toBe(true);
    });

    await test.step("A button clipped by an overflow: hidden ancestor, its visible part under the bar and its clipped part not", async () => {
      await drawPage(
        page,
        `<div style="position: relative; margin: 100px 0 0 100px; width: 60px; height: 40px; overflow: hidden">
         <button id="target" style="width: 160px; height: 40px">Clipped button</button>
       </div>
       <div id="bar" style="position: fixed; left: 100px; top: 100px; width: 60px; height: 40px; background: white"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.unseen).toBe(false);
      expect.soft(reading.covered, "visible clipped part is wholly covered").toBe(true);
    });

    await test.step('A focusable input with Tailwind\'s sr-only (position: absolute, 1 by 1 px, clip: rect(0, 0, 0, 0)) placed inside the viewport, as the file input "Upload artifact" is', async () => {
      await drawPage(
        page,
        `<input id="upload" type="file" aria-label="Upload artifact" style="position: absolute; left: 40px; top: 40px; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border-width: 0">`
      );
      const result = await walkFocus(page);
      expect.soft(result.unseen.length, "sr-only input is unseen").toBe(1);
      expect
        .soft(result.unseen.map((entry) => formatFocusElement(entry.element)).join(", "))
        .toContain("Upload artifact");
    });

    await test.step("The same 1 by 1 px input inside the viewport with no clip, nothing over it", async () => {
      await drawPage(
        page,
        `<input id="tiny" type="file" aria-label="Upload artifact" style="position: absolute; left: 40px; top: 40px; width: 1px; height: 1px; padding: 0; border-width: 0">`
      );
      const result = await walkFocus(page);
      expect.soft(result.focused).toBe(1);
      expect.soft(result.unseen).toEqual([]);
      expect.soft(result.covered).toEqual([]);
    });

    await test.step("A 44 px button inside a wrapper with overflow: visible and clip-path: inset(50%)", async () => {
      await drawPage(
        page,
        `<div style="overflow: visible; clip-path: inset(50%); width: 80px; height: 80px; margin: 40px">
         <button id="hidden-by-wrapper" style="width: 44px; height: 44px">Clipped action</button>
       </div>`
      );
      const result = await walkFocus(page);
      expect.soft(result.unseen.length).toBe(1);
      expect
        .soft(result.unseen.map((entry) => formatFocusElement(entry.element)).join(", "))
        .toContain("Clipped action");
    });

    await test.step("A button inside a wrapper whose clip-path: inset(0 0 50% 0) cuts its lower half, under an opaque bar over its upper half", async () => {
      await drawPage(
        page,
        `<div style="margin: 100px 0 0 100px; width: 120px; height: 40px; clip-path: inset(0 0 50% 0)">
         <button id="target" style="width: 120px; height: 40px">Upper only</button>
       </div>
       <div id="bar" style="position: fixed; left: 100px; top: 100px; width: 120px; height: 20px; background: white"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.unseen).toBe(false);
      expect.soft(reading.covered, "upper visible half is wholly covered").toBe(true);
    });

    await test.step("An opaque fixed bar with the button's bounds and its own clip-path: inset(0 0 50% 0)", async () => {
      await drawPage(
        page,
        `<button id="target" style="margin: 100px 0 0 100px; width: 120px; height: 40px">Full button</button>
       <div id="bar" style="position: fixed; left: 100px; top: 100px; width: 120px; height: 40px; background: white; clip-path: inset(0 0 50% 0)"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.covered, "clipped bar covers only the upper half").toBe(false);
    });

    await test.step("A focusable absolute button and a focusable fixed button, each inside a box of zero height with overflow: hidden that is not its containing block", async () => {
      await drawPage(
        page,
        `<div style="position: relative; margin: 40px">
         <div style="height: 0; overflow: hidden">
           <button id="abs-btn" style="position: absolute; top: 10px; left: 10px; width: 80px; height: 32px">Close</button>
         </div>
         <div style="height: 0; overflow: hidden">
           <button id="fix-btn" style="position: fixed; top: 80px; left: 40px; width: 80px; height: 32px">Help</button>
         </div>
       </div>`
      );
      const result = await walkFocus(page);
      expect.soft(result.focused).toBe(2);
      expect.soft(result.unseen).toEqual([]);
    });

    await test.step("A focusable fixed button inside a box with a transform and overflow: hidden of zero height, which is its containing block", async () => {
      await drawPage(
        page,
        `<div style="height: 0; overflow: hidden; transform: translateX(0); margin: 40px">
         <button id="clipped-fixed" style="position: fixed; top: 10px; left: 10px; width: 80px; height: 32px">Hidden</button>
       </div>`
      );
      const result = await walkFocus(page);
      expect.soft(result.unseen.length).toBe(1);
      expect
        .soft(result.unseen.map((entry) => formatFocusElement(entry.element)).join(", "))
        .toContain("Hidden");
    });

    await test.step("inline-size does not constrain a viewport-fixed overlay in a narrow scroller", async () => {
      await drawPage(
        page,
        `
        <div style="container-type: inline-size; overflow: auto; width: 100px; height: 80px">
          <div style="position: fixed; left: 200px; top: 100px; width: 240px; height: 100px">
            <button id="target" style="width: 120px; height: 40px">Overlay action</button>
          </div>
        </div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.unseen).toBe(false);
      expect.soft(reading.covered).toBe(false);
      expect.soft(reading.visibleBox).toEqual({ top: 100, bottom: 140, left: 200, right: 320 });
    });

    await test.step("explicit contain:layout does constrain a fixed overlay in a narrow scroller", async () => {
      await drawPage(
        page,
        `
        <div style="container-type: inline-size; contain: layout; overflow: auto; width: 100px; height: 80px">
          <div style="position: fixed; left: 200px; top: 100px; width: 240px; height: 100px">
            <button id="target" style="width: 120px; height: 40px">Contained action</button>
          </div>
        </div>`
      );
      await page
        .locator("#target")
        .evaluate((node) => (node as HTMLElement).focus({ preventScroll: true }));
      const sample = await sampleFocusCover(page);
      expect.soft(sample.reading.unseen).toBe(true);
    });

    await test.step("an internal z40 fixed child under inline-size paints above an external z20 fixed sibling", async () => {
      await drawPage(
        page,
        `
        <div style="container-type: inline-size; width: 100px">
          <button id="target" style="position: fixed; z-index: 40; left: 200px; top: 100px; width: 120px; height: 40px">Front action</button>
        </div>
        <div style="position: fixed; z-index: 20; left: 190px; top: 90px; width: 140px; height: 60px; background: white"></div>`
      );
      const reading = await readFocused(page, "#target");
      expect.soft(reading.unseen).toBe(false);
      expect.soft(reading.covered).toBe(false);
      expect
        .soft(await page.evaluate(() => document.elementFromPoint(250, 120)?.id))
        .toBe("target");
    });

    await test.step("A 44 by 44 px link inside the viewport with clip-path: inset(50%)", async () => {
      await drawPage(
        page,
        `<a id="clipped-link" href="#x" style="display: inline-block; margin: 40px; width: 44px; height: 44px; clip-path: inset(50%)">Clipped link</a>`
      );
      const result = await walkFocus(page);
      expect.soft(result.unseen.length).toBe(1);
      expect
        .soft(result.unseen.map((entry) => formatFocusElement(entry.element)).join(", "))
        .toContain("Clipped link");
    });

    await test.step("The shell's skip link (sr-only focus:not-sr-only) taking the focus", async () => {
      await drawPage(
        page,
        `<a id="skip" class="skip-link" href="#main">Skip to content</a>`,
        `.skip-link {
         position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px;
         overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border-width: 0;
       }
       .skip-link:focus {
         position: fixed; left: 8px; top: 8px; width: auto; height: auto; padding: 8px 12px;
         margin: 0; overflow: visible; clip: auto; white-space: normal; background: white;
       }`
      );
      const result = await walkFocus(page);
      expect.soft(result.focused).toBe(1);
      expect.soft(result.unseen).toEqual([]);
      expect.soft(result.covered).toEqual([]);
    });

    await test.step("A button whose ancestor scroller clips it wholly (scrolled out of the scroller's box)", async () => {
      await drawPage(
        page,
        `<div id="scroller" style="width: 240px; height: 80px; overflow-y: auto; margin: 40px">
         <div style="height: 300px"></div>
         <button id="offscreen-in-scroller" style="width: 120px; height: 32px">Scrolled out</button>
       </div>`
      );
      await page.evaluate(() => {
        const scroller = document.getElementById("scroller");
        const btn = document.getElementById("offscreen-in-scroller");
        if (scroller && btn) {
          scroller.scrollTop = 0;
          btn.focus({ preventScroll: true });
        }
      });
      const sample = await sampleFocusCover(page);
      expect
        .soft(sample.reading.unseen, "button scrolled out of ancestor scroller is unseen")
        .toBe(true);
    });

    await test.step("Unsupported clip-path, a missing clip walk and a missing element describer each fail by name", async () => {
      await drawPage(
        page,
        `<button id="circle-btn" style="margin: 40px; width: 80px; height: 40px; clip-path: circle(50%)">Circle</button>`
      );
      await page.locator("#circle-btn").focus();
      await expect.soft(sampleFocusCover(page)).rejects.toThrow(/circle\(50%\)/);

      await page.goto("about:blank");
      await drawPage(page, `<button id="plain">Plain</button>`);
      await page.locator("#plain").focus();
      await expect
        .soft(page.evaluate(readFocusCover, {}))
        .rejects.toThrow(BOX_CLIP_MISSING_MESSAGE);
      await ensureBoxClip(page);
      await expect
        .soft(page.evaluate(readFocusCover, {}))
        .rejects.toThrow(ELEMENT_DESCRIBER_MISSING_MESSAGE);
    });
  });

  await test.step("the walk (start, stops, drops, return, bound, witness)", async () => {
    await test.step("A state whose witness is a region drawn apart, the focus left on a checkbox outside it, and a fixed bar over a button inside the region", async () => {
      await drawPage(
        page,
        `<label><input id="outside-check" type="checkbox"> Select row</label>
       <section id="region" aria-label="Detail region" style="margin-top: 80px">
         <button id="region-btn" style="margin-left: 40px; width: 120px; height: 40px">Region action</button>
       </section>
       <div id="bar" aria-label="Fixed overlay" style="position: fixed; left: 30px; top: 80px; width: 160px; height: 80px; background: white"></div>`
      );
      await page.locator("#outside-check").focus();
      const result = await walkFocus(page, { witness: page.locator("#region") });
      expect.soft(result.covered.length).toBe(1);
      expect
        .soft(result.covered.map((entry) => formatFocusElement(entry.element)).join(", "))
        .toContain("Region action");
    });

    await test.step("A state that leaves the focus on a checkbox in the middle of the page, with a fixed bar over a button before that checkbox", async () => {
      await drawPage(
        page,
        `<button id="before-btn" style="margin: 20px; width: 120px; height: 40px">Before checkbox</button>
       <div id="bar" aria-label="Early bar" style="position: fixed; left: 10px; top: 10px; width: 160px; height: 60px; background: white"></div>
       <label style="display: block; margin-top: 100px"><input id="mid-check" type="checkbox"> Middle checkbox</label>
       <button id="after-btn" style="margin-top: 20px">After checkbox</button>
       <section id="witness" style="margin-top: 20px">Open state</section>`
      );
      await page.locator("#mid-check").focus();
      const result = await walkFocus(page, { witness: page.locator("#witness") });
      expect.soft(result.covered.length).toBe(1);
      expect
        .soft(result.covered.map((entry) => formatFocusElement(entry.element)).join(", "))
        .toContain("Before checkbox");
    });

    await test.step("The walk over a page of three buttons", async () => {
      await drawPage(page, `<button>One</button><button>Two</button><button>Three</button>`);
      const result = await walkFocus(page);
      expect.soft(result.focused).toBe(3);
      expect.soft(result.stop).toBe("left the page");
      expect.soft(result.dropped).toEqual([]);
      expect.soft(result.covered).toEqual([]);
      expect.soft(result.unseen).toEqual([]);
    });

    await test.step("A walk that starts inside an open state on B of four buttons A, B, C, D reads B, C, D, no element, then A, which comes before D, and stops as left the page with no drop", async () => {
      await drawPage(
        page,
        `<section id="state" aria-label="Open state"><button>A</button><button id="b">B</button><button>C</button><button>D</button></section>`
      );
      await page.locator("#b").focus();
      await expect.soft(page.locator("#b"), "the walk starts with the focus on B").toBeFocused();
      const result = await walkFocus(page, { witness: page.locator("#state") });
      expect.soft(result.elements.map((element) => element.name)).toEqual(["B", "C", "D"]);
      expect.soft(result.presses, "C, D, no element and A each take a press").toBe(4);
      expect.soft(result.stop).toBe("left the page");
      expect.soft(result.dropped).toEqual([]);
    });

    await test.step("A walk from the start of the page over four buttons A, B, C, D, whose C's own Tab press leaves the focus on no element, reads A, B, C, no element, then D, which comes after C, records a drop naming C and reads D", async () => {
      await drawPage(
        page,
        `<button>A</button><button>B</button><button id="c">C</button><button>D</button>`
      );
      await page.locator("#c").evaluate((node) => {
        node.addEventListener("keydown", (event) => {
          if ((event as KeyboardEvent).key !== "Tab") return;
          event.preventDefault();
          node.blur();
        });
      });
      await page.locator("#c").focus();
      await page.keyboard.press("Tab");
      expect
        .soft(
          await page.evaluate(() => document.activeElement?.tagName.toLowerCase()),
          "C's own Tab press leaves the focus on no element"
        )
        .toBe("body");
      const result = await walkFocus(page);
      expect.soft(result.elements.map((element) => element.name)).toEqual(["A", "B", "C", "D"]);
      expect.soft(result.dropped.map((element) => element.name)).toEqual(["C"]);
      expect.soft(result.stop).toBe("left the page");
    });

    await test.step("A walk over three buttons A, B, C, whose B's own Tab press takes B out of the document and leaves the focus on no element, records a drop naming B", async () => {
      const drawSelfRemoving = async () => {
        await drawPage(page, `<button>A</button><button id="b">B</button><button>C</button>`);
        await page.locator("#b").evaluate((node) => {
          node.addEventListener("keydown", (event) => {
            if ((event as KeyboardEvent).key !== "Tab") return;
            event.preventDefault();
            node.remove();
          });
        });
      };
      await drawSelfRemoving();
      await page.locator("#b").focus();
      await page.keyboard.press("Tab");
      expect
        .soft(
          await page.evaluate(() => ({
            inDocument: document.getElementById("b") !== null,
            focus: document.activeElement?.tagName.toLowerCase(),
          })),
          "B's own Tab press takes B out of the document and leaves the focus on no element"
        )
        .toEqual({ inDocument: false, focus: "body" });
      await drawSelfRemoving();
      const result = await walkFocus(page);
      expect
        .soft(
          result.elements.map((element) => element.name).slice(0, 2),
          "the walk reads A, then B before B's own press"
        )
        .toEqual(["A", "B"]);
      expect.soft(result.dropped.map((element) => element.name)).toEqual(["B"]);
      expect.soft(result.stop).toBe("left the page");
    });

    await test.step("The walk over a date input between two buttons", async () => {
      await drawPage(
        page,
        `<button id="b1">First</button>
       <input id="d1" type="date" aria-label="Due date" value="2026-12-04">
       <button id="b2">Last</button>`
      );
      const result = await walkFocus(page);
      expect.soft(result.focused, "date input counts as one element").toBe(3);
      expect.soft(result.elements.map((el) => el.name)).toEqual(["First", "Due date", "Last"]);
      expect.soft(result.stop).toBe("left the page");
    });

    await test.step("The walk inside a modal dialog whose Tab cycles (useDialog-like), starting from the dialog's initial focus", async () => {
      await drawPage(
        page,
        `<button id="outside">Outside</button>
       <dialog id="dlg" aria-label="Cycle dialog">
         <button id="d-first">Dialog first</button>
         <button id="d-second">Dialog second</button>
       </dialog>`
      );
      await page.evaluate(() => {
        const dlg = document.getElementById("dlg") as HTMLDialogElement | null;
        const first = document.getElementById("d-first");
        const second = document.getElementById("d-second");
        if (!dlg || !first || !second) return;
        dlg.showModal();
        dlg.addEventListener("keydown", (event) => {
          if (event.key !== "Tab" || event.shiftKey) return;
          if (document.activeElement === second) {
            event.preventDefault();
            first.focus();
          }
        });
        first.focus();
      });
      const result = await walkFocus(page, { witness: page.locator("#dlg") });
      expect.soft(result.stop).toBe("came back");
      expect.soft(result.elements.map((el) => el.name)).toEqual(["Dialog first", "Dialog second"]);
    });

    await test.step("a single-button modal wraps to Close after one Tab", async () => {
      await drawPage(
        page,
        `<div role="dialog" aria-modal="true" id="single">
        <button id="close">Close</button>
        <button disabled>Unavailable</button><button hidden>Hidden</button>
        <button tabindex="-1">Pointer only</button>
      </div>`
      );
      await page.locator("#single").evaluate((node) => {
        node.addEventListener("keydown", (event) => {
          if ((event as KeyboardEvent).key === "Tab") event.preventDefault();
        });
        node.querySelector<HTMLElement>("#close")?.focus();
      });
      const result = await walkFocus(page);
      expect.soft(result.stop).toBe("came back");
      expect.soft(result.presses).toBe(1);
      expect.soft(result.elements.map((element) => element.name)).toEqual(["Close"]);
      expect.soft(result.covered).toEqual([]);
      expect.soft(result.unseen).toEqual([]);
    });

    await test.step("a single-button modal whose Tab covers Close still reports its cover", async () => {
      await drawPage(
        page,
        `<div role="dialog" aria-modal="true" id="single">
        <button id="close" style="position: fixed; left: 100px; top: 100px; width: 120px; height: 40px">Close</button>
      </div>`
      );
      await page.locator("#single").evaluate((node) => {
        node.addEventListener("keydown", (event) => {
          if ((event as KeyboardEvent).key !== "Tab") return;
          event.preventDefault();
          const cover = document.createElement("div");
          cover.style.cssText = "position: fixed; inset: 0; background: white; z-index: 10";
          node.append(cover);
        });
        node.querySelector<HTMLElement>("#close")?.focus();
      });
      const result = await walkFocus(page);
      expect.soft(result.stop).toBe("came back");
      expect.soft(result.presses).toBe(1);
      expect.soft(result.covered.map((entry) => entry.element.name)).toEqual(["Close"]);
    });

    await test.step("a single-button modal whose Tab clips Close still reports it unseen", async () => {
      await drawPage(
        page,
        `<div role="dialog" aria-modal="true" id="single"><button id="close">Close</button></div>`
      );
      await page.locator("#single").evaluate((node) => {
        node.addEventListener("keydown", (event) => {
          if ((event as KeyboardEvent).key !== "Tab") return;
          event.preventDefault();
          node.querySelector<HTMLElement>("#close")?.style.setProperty("clip-path", "inset(50%)");
        });
        node.querySelector<HTMLElement>("#close")?.focus();
      });
      const result = await walkFocus(page);
      expect.soft(result.stop).toBe("came back");
      expect.soft(result.presses).toBe(1);
      expect.soft(result.unseen.map((entry) => entry.element.name)).toEqual(["Close"]);
    });

    await test.step("same-element Tab outside a modal and in a modal with another control is not a wrap", async () => {
      for (const modal of [false, true]) {
        await drawPage(
          page,
          `<div id="trap" ${modal ? 'role="dialog" aria-modal="true"' : ""}>
          <button id="stuck">Stuck</button><button>Other control</button>
        </div>`
        );
        await page.locator("#trap").evaluate((node) => {
          node.addEventListener("keydown", (event) => {
            if ((event as KeyboardEvent).key === "Tab") event.preventDefault();
          });
          node.querySelector<HTMLElement>("#stuck")?.focus();
        });
        const result = await walkFocus(page, { witness: page.locator("#trap"), bound: 2 });
        expect.soft(result.stop).toBe("bound");
        expect.soft(result.presses).toBe(2);
      }
    });

    await test.step("A modal dialog (role=dialog aria-modal=true, useDialog-like Tab trap) whose focus is on a control outside a sub-element witness, over a page with a button covered by a fixed opaque bar", async () => {
      await drawPage(
        page,
        `<button id="bg-btn" style="margin: 80px 0 0 80px; width: 140px; height: 40px">Behind dialog</button>
       <div id="bg-bar" aria-label="Background bar" style="position: fixed; left: 60px; top: 60px; width: 180px; height: 80px; background: white"></div>
       <aside id="drawer" role="dialog" aria-modal="true" aria-label="Inbox" style="position: fixed; top: 0; right: 0; bottom: 0; width: 320px; background: white; padding: 16px; z-index: 40">
         <button id="drawer-close">Close</button>
         <button id="drawer-toggle" aria-expanded="true">Filter</button>
         <div id="drawer-panel">
           <button id="panel-action">Apply filter</button>
         </div>
       </aside>`
      );
      await page.evaluate(() => {
        const drawer = document.getElementById("drawer");
        const closeBtn = document.getElementById("drawer-close");
        const toggleBtn = document.getElementById("drawer-toggle");
        const panelAction = document.getElementById("panel-action");
        if (!drawer || !closeBtn || !toggleBtn || !panelAction) return;
        drawer.addEventListener("keydown", (event) => {
          if (event.key !== "Tab") return;
          if (event.shiftKey && document.activeElement === closeBtn) {
            event.preventDefault();
            panelAction.focus();
          } else if (!event.shiftKey && document.activeElement === panelAction) {
            event.preventDefault();
            closeBtn.focus();
          }
        });
        toggleBtn.focus();
      });
      const result = await walkFocus(page, { witness: page.locator("#drawer-panel") });
      expect.soft(result.stop).toBe("came back");
      expect
        .soft(result.elements.map((el) => el.name))
        .toEqual(["Filter", "Apply filter", "Close"]);
      expect.soft(result.covered).toEqual([]);
    });

    await test.step("A textarea whose listbox shows under it while it holds the focus, and closes when it loses the focus; the witness is the textarea matched only while the listbox shows", async () => {
      await drawPage(
        page,
        `<div id="combo" data-listbox-open="true">
         <textarea id="ta" aria-label="Mention box">hello @</textarea>
         <ul id="listbox" role="listbox"><li role="option">alice</li></ul>
       </div>
       <button id="after">After</button>`
      );
      await page.evaluate(() => {
        const combo = document.getElementById("combo");
        const ta = document.getElementById("ta");
        const listbox = document.getElementById("listbox");
        if (!combo || !ta || !listbox) return;
        ta.focus();
        ta.addEventListener("blur", () => {
          combo.setAttribute("data-listbox-open", "false");
          listbox.style.display = "none";
        });
      });
      const witness = page.locator('#combo[data-listbox-open="true"] textarea');
      const result = await walkFocus(page, { witness });
      expect.soft(result.stop).toBe("state closed");
      expect.soft(result.focused).toBe(1);
      expect.soft(result.elements.map((el) => el.name)).toEqual(["Mention box"]);
    });

    await test.step("The walk inside a menu that closes when Tab leaves it", async () => {
      await drawPage(
        page,
        `<div id="menu" role="menu">
         <button id="m1" role="menuitem">Copy</button>
       </div>
       <button id="next">Outside button</button>`
      );
      await page.evaluate(() => {
        const menu = document.getElementById("menu");
        const m1 = document.getElementById("m1");
        if (!menu || !m1) return;
        m1.focus();
        m1.addEventListener("blur", () => {
          menu.style.display = "none";
        });
      });
      const result = await walkFocus(page, { witness: page.locator("#menu") });
      expect.soft(result.stop).toBe("state closed");
      expect.soft(result.focused).toBe(1);
      expect.soft(result.elements.map((el) => el.name)).toEqual(["Copy"]);
    });

    await test.step("A picker open that closes when Tab leaves it, followed by a button under an opaque fixed bar", async () => {
      const pickerHtml = `
      <div id="picker" role="listbox" style="margin: 20px">
        <button id="opt1" role="option">Option A</button>
      </div>
      <button id="covered-btn" style="margin: 80px 0 0 80px; width: 140px; height: 40px">Page action</button>
      <div id="bar" aria-label="Footer bar" style="position: fixed; left: 70px; top: 100px; width: 180px; height: 80px; background: white"></div>
    `;
      await drawPage(page, pickerHtml);
      await page.evaluate(() => {
        const picker = document.getElementById("picker");
        const opt1 = document.getElementById("opt1");
        if (!picker || !opt1) return;
        opt1.focus();
        opt1.addEventListener("blur", () => {
          picker.style.display = "none";
        });
      });
      const stateResult = await walkFocus(page, { witness: page.locator("#picker") });
      expect.soft(stateResult.stop).toBe("state closed");
      expect.soft(stateResult.elements.map((el) => el.name)).toEqual(["Option A"]);
      expect.soft(stateResult.covered).toEqual([]);

      // Same page in its settled state (picker closed): the walk reads the button and reports it covered.
      await drawPage(
        page,
        `<button id="covered-btn" style="margin: 80px 0 0 80px; width: 140px; height: 40px">Page action</button>
       <div id="bar" aria-label="Footer bar" style="position: fixed; left: 70px; top: 70px; width: 180px; height: 80px; background: white"></div>`
      );
      const settledResult = await walkFocus(page);
      expect.soft(settledResult.covered.length).toBe(1);
      expect
        .soft(
          settledResult.covered
            .flatMap((entry) => entry.parts.map((part) => formatFocusElement(part.description)))
            .join(", ")
        )
        .toContain("Footer bar");
    });

    await test.step("The walk over 401 buttons with bound: 400", async () => {
      const buttons = Array.from(
        { length: 401 },
        (_, index) => `<button style="display:inline-block">B${index + 1}</button>`
      ).join("");
      await drawPage(page, buttons);
      const result = await walkFocus(page, { bound: FOCUS_BOUND });
      expect.soft(result.presses).toBe(FOCUS_BOUND);
      expect.soft(result.stop).toBe("bound");
    });
  });

  await test.step("the timing (card closing on a timer, recheck, several persistent covers)", async () => {
    await test.step("A press opens a fixed card at once that covers the next element, and it closes 50 ms later", async () => {
      await drawPage(
        page,
        `<button id="trigger" style="margin: 20px; width: 120px; height: 40px">First</button>
       <button id="next" style="display: block; margin: 40px 0 0 100px; width: 120px; height: 40px">Second</button>`
      );
      await page.evaluate(() => {
        const next = document.getElementById("next");
        if (!next) return;
        next.addEventListener("focus", () => {
          const rect = next.getBoundingClientRect();
          const card = document.createElement("div");
          card.id = "transient-card";
          card.setAttribute("aria-label", "Transient card");
          card.style.cssText =
            `position: fixed; z-index: 10; left: ${rect.left - 10}px; top: ${rect.top - 10}px; ` +
            `width: ${rect.width + 20}px; height: ${rect.height + 20}px; background: white`;
          document.body.append(card);
          setTimeout(() => card.remove(), 50);
        });
      });
      const result = await walkFocus(page);
      expect.soft(result.focused).toBe(2);
      expect.soft(result.covered).toEqual([]);
    });

    await test.step("A press opens a fixed card that covers the next element and stays (the same card with no timer)", async () => {
      await drawPage(
        page,
        `<button id="trigger" style="margin: 20px; width: 120px; height: 40px">First</button>
       <button id="next" style="display: block; margin: 40px 0 0 100px; width: 120px; height: 40px">Second</button>`
      );
      await page.evaluate(() => {
        const next = document.getElementById("next");
        if (!next) return;
        next.addEventListener("focus", () => {
          const rect = next.getBoundingClientRect();
          const card = document.createElement("div");
          card.id = "sticky-card";
          card.setAttribute("aria-label", "Persistent card");
          card.style.cssText =
            `position: fixed; z-index: 10; left: ${rect.left - 10}px; top: ${rect.top - 10}px; ` +
            `width: ${rect.width + 20}px; height: ${rect.height + 20}px; background: white`;
          document.body.append(card);
        });
      });
      const result = await walkFocus(page);
      expect.soft(result.covered.length).toBe(1);
      expect
        .soft(result.covered.map((entry) => formatFocusElement(entry.element)).join(", "))
        .toContain("Second");
      expect
        .soft(
          result.covered
            .flatMap((entry) => entry.parts.map((part) => formatFocusElement(part.description)))
            .join(", ")
        )
        .toContain("Persistent card");
    });

    await test.step("Eight buttons, each wholly under its own persistent fixed bar, then a ninth button that a press covers with a fixed card that closes 50 ms later", async () => {
      const rows = Array.from({ length: 8 }, (_, index) => {
        const top = 20 + index * 56;
        return (
          `<button id="b${index + 1}" style="position: absolute; left: 40px; top: ${top}px; width: 120px; height: 36px">Covered ${index + 1}</button>` +
          `<div id="bar${index + 1}" aria-label="Bar ${index + 1}" style="position: fixed; left: 30px; top: ${top - 4}px; width: 140px; height: 44px; background: white"></div>`
        );
      }).join("");
      await drawPage(
        page,
        `${rows}
       <button id="b9" style="position: absolute; left: 300px; top: 40px; width: 120px; height: 36px">Transient 9</button>`
      );
      await page.evaluate(() => {
        const b9 = document.getElementById("b9");
        if (!b9) return;
        b9.addEventListener("focus", () => {
          const rect = b9.getBoundingClientRect();
          const card = document.createElement("div");
          card.setAttribute("aria-label", "Transient card 9");
          card.style.cssText =
            `position: fixed; z-index: 10; left: ${rect.left - 8}px; top: ${rect.top - 8}px; ` +
            `width: ${rect.width + 16}px; height: ${rect.height + 16}px; background: white`;
          document.body.append(card);
          setTimeout(() => card.remove(), 50);
        });
      });

      const coveredLines: string[] = [];
      const originalLog = console.log;
      console.log = (...args: unknown[]) => {
        const line = args.map(String).join(" ");
        if (line.startsWith("FOCUS-COVERED ")) coveredLines.push(line);
        originalLog(...args);
      };
      try {
        const result = await walkFocus(page, { route: "stub-timing", state: "settled" });
        expect.soft(result.focused).toBe(9);
        expect.soft(result.covered.length, "only the eight persistent covers count").toBe(8);
        expect.soft(coveredLines.length, "prints eight FOCUS-COVERED lines").toBe(8);
      } finally {
        console.log = originalLog;
      }
    });
  });
});
