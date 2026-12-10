import { type ElementHandle, expect, type Locator, type Page } from "@playwright/test";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";

import { expectTimeout } from "./expect-timeout";
import { measureLayout, measureWidths, type WidthReading } from "./layout-measure";
import { type LayoutSeed, openCappedGroups, WHOLE_TEXT_LAST_WORD } from "./layout-routes";
import { moveLayoutTime } from "./layout-time";
import { expandedState, settledState, settledValue } from "./settled";

const WAIT = { timeout: expectTimeout };
/** ProseMirror's double-click window, plus one millisecond: `prosemirror-view` reads a press
 *  within 500 ms of the last one, at the same point, as a double click (`input.ts`, `mousedown`). */
const EDITOR_CLICK_WINDOW_MS = 501;

interface ProofWindow extends Window {
  __layoutProofInput?: { generation: number; body?: number };
  __layoutProof?: {
    target: number;
    error?: string;
    /** Boxes read in the first real pre-paint animation-frame callback after the host mounts,
     *  before that frame's ResizeObserver delivery and paint. */
    firstPrePaintFrame?: { body: number; pane: number; column: number };
  };
}

const inputGeneration = new WeakMap<Page, number>();

/** Installs only a browser fixture host; real frame sources and observers remain untouched.
 *  Registered on the context, so it runs in every document the row loads, and it keeps the
 *  browser's own `requestAnimationFrame`, which the first pre-paint frame needs. */
export async function installBodyProof(page: Page): Promise<void> {
  await page.context().addInitScript(() => {
    const win = window as ProofWindow;
    // Keep the browser's own frame callback. Check the unbound function: a bound replacement
    // also prints `[native code]`, but with no name.
    const rawFrame = window.requestAnimationFrame;
    const frameSource =
      typeof rawFrame === "function"
        ? Function.prototype.toString.call(rawFrame)
        : String(rawFrame);
    const nativeFrame = /^function requestAnimationFrame\(\) \{\s*\[native code\]\s*\}$/.test(
      frameSource
    )
      ? rawFrame.bind(window)
      : undefined;
    const frameError =
      nativeFrame === undefined
        ? `the first pre-paint frame needs the browser's native requestAnimationFrame, but the proof captured ${frameSource.slice(0, 80)}: a script that replaces it ran before installBodyProof`
        : undefined;
    const mount = () => {
      const target = win.__layoutProofInput?.body;
      const root = document.documentElement;
      if (root === null) return;
      if (target === undefined) {
        document.getElementById("layout-body-proof-input")?.remove();
        root.style.removeProperty("--layout-proof-b");
        delete win.__layoutProof;
        return;
      }
      win.__layoutProof ??= { target };
      // Reapplied on every controlled mount, so a cleared proof never hides the refusal.
      if (frameError !== undefined) win.__layoutProof.error = frameError;
      if (root.clientWidth !== window.innerWidth) {
        win.__layoutProof.error =
          "controlled B requires clientWidth === innerWidth before measurement";
        return;
      }
      const drawer = document.querySelector(
        '[data-testid="desktop-margin-shell"][data-details]:not([hidden])'
      );
      if (drawer !== null && window.innerWidth > 761 && drawer.getBoundingClientRect().width > 0) {
        win.__layoutProof.error = "controlled B requires zero external comment allocation";
        return;
      }
      // Seed the fixture host's basis before the real component's first layout effect.
      // The complementary real sibling below fills the remainder before the first paint.
      // This changes the allocation host only, never a body-view declaration or observer answer.
      root.style.setProperty("--layout-proof-b", `${target}px`);
      if (document.getElementById("layout-body-proof-input") === null) {
        const style = document.createElement("style");
        style.id = "layout-body-proof-input";
        style.textContent = `
          [data-issue-body-row] { flex-direction: row !important; flex-wrap: wrap !important; align-items: flex-start !important; }
          [data-issue-body-row] > [data-body-frame] { flex: 0 0 var(--layout-proof-b) !important; }
          [data-issue-body-row] > [data-issue-sidebar-slot] { display: none !important; }
          [data-issue-body-row] > :not([data-body-frame]):not([data-layout-proof-allocation]):not([data-issue-sidebar-slot]) { flex-basis: 100% !important; }
        `;
        root.append(style);
      }
      const row = document.querySelector<HTMLElement>("[data-issue-body-row]");
      const body = row?.querySelector<HTMLElement>(":scope > [data-body-frame]");
      if (row === null || row === undefined || body === null || body === undefined) return;
      if (row.querySelector("[data-layout-proof-allocation]") !== null) return;
      const allocation = document.createElement("div");
      allocation.setAttribute("data-layout-proof-allocation", "");
      allocation.setAttribute("aria-hidden", "true");
      allocation.setAttribute("inert", "");
      allocation.style.cssText = `flex:0 0 ${root.clientWidth - target}px;min-width:0;height:1px`;
      row.append(allocation);
      // Never a fake clock's frame: with no native callback the error above fails the input.
      nativeFrame?.(() => {
        const pane = body.querySelector('[data-testid="issue-contents"]');
        const column = body.querySelector("[data-page-column]");
        if (column !== null && win.__layoutProof !== undefined) {
          win.__layoutProof.firstPrePaintFrame = {
            body: body.getBoundingClientRect().width,
            pane: pane?.getBoundingClientRect().width ?? 0,
            column: column.getBoundingClientRect().width,
          };
        }
      });
    };
    const observer = new MutationObserver(mount);
    observer.observe(document, { childList: true, subtree: true });
    window.addEventListener("layout-proof-input", mount);
    mount();
  });
}

/** Generation ordering makes the newest input win regardless of init-script execution order. */
export async function nextBodyInput(page: Page, body?: number): Promise<void> {
  const generation = (inputGeneration.get(page) ?? 0) + 1;
  inputGeneration.set(page, generation);
  await page.addInitScript(
    (input) => {
      const win = window as ProofWindow;
      if ((win.__layoutProofInput?.generation ?? -1) >= input.generation) return;
      win.__layoutProofInput = input;
      window.dispatchEvent(new Event("layout-proof-input"));
    },
    { generation, body }
  );
}

/** Changes a real flex allocation on an already drawn page, without touching a body rule. */
export async function resizeBodyInput(page: Page, target: number): Promise<void> {
  await page.locator("[data-layout-proof-allocation]").evaluate((el, width) => {
    const input = (window as ProofWindow).__layoutProofInput;
    if (input !== undefined) input.body = width;
    document.documentElement.style.setProperty("--layout-proof-b", `${width}px`);
    (el as HTMLElement).style.flexBasis = `${document.documentElement.clientWidth - width}px`;
    const proof = (window as ProofWindow).__layoutProof;
    if (proof !== undefined) proof.target = width;
  }, target);
  await expect
    .poll(
      () => page.locator("[data-body-frame]").evaluate((el) => el.getBoundingClientRect().width),
      WAIT
    )
    .toBe(target);
}

/** Asserts the declared viewport and real frame input before any reference normalization. */
export async function readBodyInput(
  page: Page,
  viewport: number,
  body?: number
): Promise<WidthReading> {
  // The caller settled both the real frame and its fixture allocation before this input sample.
  const input = await page.evaluate(() => ({
    clientWidth: document.documentElement.clientWidth,
    viewport: window.innerWidth,
  }));
  expect(input.viewport, "declared pair viewport before geometry measurement").toBe(viewport);
  expect(
    input.clientWidth,
    "equal-B loads require clientWidth === innerWidth before measurement"
  ).toBe(input.viewport);
  // The settled input is sampled once; sideways overflow is a failure, not a reason to retry.
  const scroll = await page.locator("[data-body-frame]").evaluate((el) => ({
    client: el.clientWidth,
    content: el.scrollWidth,
  }));
  expect(
    scroll.content,
    "the allocated body itself must not overflow sideways"
  ).toBeLessThanOrEqual(scroll.client + 1);
  // The caller settled the page; this synchronous reading rejects invalid allocation inputs.
  const layout = await page.evaluate(measureLayout);
  expect(
    layout.breaches.filter(({ kind }) => kind === "box-scroll"),
    "equal-B input has an unapproved internal sideways scroll box"
  ).toEqual([]);
  // The caller settled the page; these original P/B/font/rail/inset inputs precede normalization.
  const reading = await page.evaluate(measureWidths, { expectColumn: true });
  const frames = reading.frames;
  expect(frames, "the real P and B hosts must exist before measuring a baseline").toBeDefined();
  if (frames === undefined) throw new Error("Missing real P/B measurement hosts");
  expect(frames.viewport, "declared pair viewport").toBe(viewport);
  expect(frames.clientWidth, "equal-B loads require the default hidden-scrollbar context").toBe(
    viewport
  );
  expect(frames.comment, "body-only pairs must close the external comment drawer").toBe(0);
  if (body !== undefined) {
    expect(frames.body.right - frames.body.left, `declared B=${body}`).toBe(body);
    // The controlled host is settled; read actual sibling placement, not only its declared basis.
    const host = await page.evaluate(() => {
      const row = document.querySelector("[data-issue-body-row]");
      const proof = (window as ProofWindow).__layoutProof;
      const allocation = document
        .querySelector("[data-layout-proof-allocation]")
        ?.getBoundingClientRect();
      const body = document.querySelector("[data-body-frame]")?.getBoundingClientRect();
      return {
        direction: row === null ? undefined : getComputedStyle(row).flexDirection,
        allocation:
          allocation === undefined
            ? undefined
            : { width: allocation.width, left: allocation.left, top: allocation.top },
        body: body === undefined ? undefined : { right: body.right, top: body.top },
        error: proof?.error,
      };
    });
    expect(host.error, "the tuple host must have no input error").toBeUndefined();
    expect(host.direction, "the tuple row must stay horizontal at both declared viewports").toBe(
      "row"
    );
    expect(host.allocation?.width, "one real in-flow sibling allocates clientWidth - targetB").toBe(
      viewport - body
    );
    // Both placement faults are named together: a sibling pushed off B's right edge can wrap onto
    // another flex line too, and one moved to another line starts at another left edge.
    const placement = [
      host.allocation?.top === host.body?.top
        ? undefined
        : `the allocation stays on B's flex line, even when overfull: its top is ${host.allocation?.top} px, B's is ${host.body?.top} px`,
      host.allocation?.left === host.body?.right
        ? undefined
        : `the allocation starts exactly at B's right edge: its left is ${host.allocation?.left} px, B's right edge ${host.body?.right} px`,
    ].filter((fault) => fault !== undefined);
    expect(placement, "the allocation's place beside B").toEqual([]);
    expect(frames.sidebar, "the controlled host must not deduct another property sidebar").toBe(0);
  }
  return reading;
}

/** Every middle-band toggle preserves width and the one persistent groups portal. */
export async function exerciseSidebar(
  page: Page,
  read?: (state: string) => Promise<void>
): Promise<void> {
  const width = page.viewportSize()?.width ?? 0;
  const middle = width > 760 && width < 1280;
  const groups = page.locator("[data-issue-sidebar]").first();
  const fold = page.locator("[data-sidebar-fold] > button[aria-controls]");
  const column = page.locator("[data-page-column]");
  // The groups are drawn once, into one portal the page moves between its slots: from 761 to
  // 1279 px the fold's shut slot holds them hidden, and every other width draws them.
  if (middle) {
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await expect(groups).toHaveCount(1);
  } else {
    await expect(fold).toHaveCount(0);
    await expect(groups).toBeVisible();
  }
  const before = await column.evaluate((el) => el.getBoundingClientRect().width);
  // Held once the waits above found the groups in place: the one instance each toggle must keep.
  const mounted = await groups.elementHandle();
  expect(mounted, "the sidebar groups stay mounted even while folded").not.toBeNull();
  if (middle) {
    await fold.click(WAIT);
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(groups).toBeVisible();
    await read?.("sidebar-fold-open");
    expect(
      Math.abs((await column.evaluate((el) => el.getBoundingClientRect().width)) - before),
      "opening the fold changes no horizontal body allocation"
    ).toBeLessThanOrEqual(1);
    await fold.focus(WAIT);
    await page.keyboard.press("Shift+M");
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await expect(groups).toHaveCount(1);
    await expect(groups).toBeHidden();
    await read?.("sidebar-fold-keyed-closed");
  } else {
    await page.locator("[data-filter-row] button").first().focus(WAIT);
    await page.keyboard.press("Shift+M");
    await expect(groups).toBeVisible();
    await expect(page.getByRole("dialog", { exact: true, name: "Details" })).toHaveCount(0);
  }
  expect(
    await mounted?.evaluate((el) => el.isConnected),
    "a toggle remounted the sidebar portal"
  ).toBe(true);
  expect(
    Math.abs((await column.evaluate((el) => el.getBoundingClientRect().width)) - before),
    "sidebar disclosure changes no horizontal body allocation"
  ).toBeLessThanOrEqual(1);
}

/** Validates proportional fitting on the real pane, including its first pre-paint frame. */
export async function expectContentsFit(page: Page, firstPrePaintFrame = false): Promise<void> {
  const reading = await page.evaluate(measureWidths, { expectColumn: true });
  const frames = reading.frames;
  if (frames === undefined) throw new Error("Contents proof has no real frame");
  const body = frames.body.right - frames.body.left;
  const pageWidth = frames.page.right - frames.page.left;
  const inset = pageWidth >= 48 * frames.rem ? 24 : 14;
  const expected = Math.min(420, Math.max(280, Math.round(body * 0.25)));
  const stands = body >= 64 * frames.rem && body - frames.rail - 2 * inset - expected >= 600;
  const pane = page.getByTestId("issue-contents");
  const outline = page.getByRole("button", { exact: true, name: "Outline" });
  if (stands) {
    await expect(pane).toHaveCount(1);
    expect(
      Math.abs(frames.contents - expected),
      `Contents at B=${body}: expected ${expected} px`
    ).toBeLessThanOrEqual(1);
    await expect(outline).toHaveCount(0);
    const room = await page.locator('[data-testid="issue-column"]').evaluate((el) => {
      const box = el.getBoundingClientRect();
      const style = getComputedStyle(el);
      return (
        box.width - Number.parseFloat(style.paddingLeft) - Number.parseFloat(style.paddingRight)
      );
    });
    expect(
      Math.abs(room - (body - frames.rail - 2 * inset - expected)),
      "actual remaining body room"
    ).toBeLessThanOrEqual(1);
    expect(room).toBeGreaterThanOrEqual(600);
  } else {
    await expect(pane).toHaveCount(0);
    await expect(outline).toBeVisible();
  }
  if (firstPrePaintFrame) {
    const first = await page.evaluate(
      () => (window as ProofWindow).__layoutProof?.firstPrePaintFrame
    );
    expect(
      first,
      "the controlled real body must have a first pre-paint frame reading"
    ).toBeDefined();
    expect(first?.body).toBe(body);
    expect(
      first?.pane,
      "Contents must fit in the first pre-paint frame, not after a settling correction"
    ).toBe(stands ? expected : 0);
    expect(
      first?.column,
      "the first pre-paint frame's column uses the measured Contents allocation"
    ).toBe(body - frames.rail - (stands ? expected : 0));
  }
}

export async function exerciseContentsSwitch(page: Page): Promise<void> {
  await expectContentsFit(page, true);
  await resizeBodyInput(page, 1023);
  await expectContentsFit(page);
  const outline = page.getByRole("button", { exact: true, name: "Outline" });
  const sheet = page.getByTestId("issue-outline-sheet");
  await outline.click(WAIT);
  await expect(sheet).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await expect(outline).toBeFocused();
  await outline.click(WAIT);
  await sheet.getByRole("button", { exact: true, name: "Close" }).click(WAIT);
  await expect(outline).toBeFocused();
  await resizeBodyInput(page, 1024);
  await expectContentsFit(page);
  await resizeBodyInput(page, 1056);
  await expectContentsFit(page);
}

/** Open reader-controlled branches once; a later B change must not silently fold them again. */
export async function prepareWholeText(
  page: Page,
  seed: LayoutSeed,
  view: string | undefined
): Promise<string> {
  if (view === "conversation") {
    const controls = page
      .locator("[data-body-frame] [data-node-row]")
      .getByRole("button", { exact: true, name: CONTROL_LABELS.unfold })
      .or(page.locator("[data-body-frame] [data-branch-more] button"));
    // The existing outline fixture uses this same 200-press boundary (issue-page-g.ts).
    for (let pressed = 0; pressed < 200; pressed += 1) {
      const left = await settledValue("the outline's folded branches", () => controls.count());
      if (left === 0) break;
      await controls.first().click(WAIT);
    }
    await expect(
      controls,
      "the whole-text fixture must open its real outline branches"
    ).toHaveCount(0);
  }
  // No row holds focus and therefore an automatically opened body during the text reading.
  await page.locator("[data-filter-row] button").first().focus(WAIT);
  return view === "decisions" ? seed.wholeTextDecision : seed.wholeTextStatement;
}

/** A final word must have painted Range rectangles inside every ancestor that can clip it. */
export async function expectWholeRenderedText(page: Page, expectedNode: string): Promise<void> {
  const boxes = page
    .locator("[data-body-frame] [data-node-words]")
    .filter({ hasText: WHOLE_TEXT_LAST_WORD })
    .filter({ visible: true });
  await expect(boxes, "the seed must draw long eligible real nodes").not.toHaveCount(0);
  const count = await settledValue("the long nodes' drawn words", () => boxes.count());
  const owners = await boxes.evaluateAll((elements) =>
    elements.map((el) => el.closest("[data-node-id]")?.getAttribute("data-node-id"))
  );
  expect(owners, "the seeded requirement/decision itself must draw its words").toContain(
    expectedNode
  );
  await expect(
    page.locator("[data-body-frame] [data-node-more]"),
    "whole nodes need no MoreWords action"
  ).toHaveCount(0);
  for (let index = 0; index < count; index += 1) {
    const words = boxes.nth(index);
    const errors = await words.evaluate((el, lastWord) => {
      const failures: string[] = [];
      const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      let last: Text | undefined;
      while (walker.nextNode()) {
        const node = walker.currentNode as Text;
        if (node.data.includes(lastWord)) last = node;
      }
      if (last === undefined) return ["the seeded last word is absent"];
      const range = document.createRange();
      const start = last.data.lastIndexOf(lastWord);
      range.setStart(last, start);
      range.setEnd(last, start + lastWord.length);
      // Scroll the actual final-word Range into reach, not the tall paragraph's centre.
      for (let at = last.parentElement; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (["auto", "scroll"].includes(style.overflowY) && at.scrollHeight > at.clientHeight) {
          const end = range.getBoundingClientRect();
          const box = at.getBoundingClientRect();
          at.scrollTop += end.bottom - box.bottom + 24;
        }
      }
      const end = range.getBoundingClientRect();
      window.scrollBy({ top: end.top - window.innerHeight / 2, behavior: "instant" });
      const rects = [...range.getClientRects()].filter((box) => box.width > 0 && box.height > 0);
      if (rects.length === 0) failures.push("the last word paints no Range rectangle");
      for (const rect of rects) {
        if (
          rect.left < -1 ||
          rect.right > document.documentElement.clientWidth + 1 ||
          rect.top < -1 ||
          rect.bottom > window.innerHeight + 1
        )
          failures.push(
            `last word is unreachable in the viewport: ${JSON.stringify(rect.toJSON())}`
          );
        const hit = document.elementFromPoint(
          rect.left + rect.width / 2,
          rect.top + rect.height / 2
        );
        if (hit === null || !el.contains(hit)) failures.push("another box covers the final word");
        for (let at: Element | null = last.parentElement; at !== null; at = at.parentElement) {
          const style = getComputedStyle(at);
          if (
            style.display === "none" ||
            style.visibility !== "visible" ||
            Number(style.opacity) === 0
          )
            failures.push(`${at.localName} hides the last word`);
          const box = at.getBoundingClientRect();
          const x = style.overflowX !== "visible";
          const y = style.overflowY !== "visible";
          if (
            (x && (rect.left < box.left - 1 || rect.right > box.right + 1)) ||
            (y && (rect.top < box.top - 1 || rect.bottom > box.bottom + 1))
          )
            failures.push(
              `${at.localName}[${at.getAttribute("data-node-id") ?? at.className}] clips the last word: ${JSON.stringify(rect.toJSON())} outside ${JSON.stringify(box.toJSON())}`
            );
        }
      }
      const owner = el.closest("[data-node-id]")?.getAttribute("data-node-id") ?? "node words";
      return failures.map((failure) => `${owner}: ${failure}`);
    }, WHOLE_TEXT_LAST_WORD);
    expect(errors, `rendered final-word reachability for long node ${index + 1}`).toEqual([]);
  }
}

/** Pointer hit testing and an actual forward/backward Tab traversal, not just a DOM text read. */
async function reachableReply(page: Page, field: Locator, draft: string): Promise<void> {
  await expect(field).toBeVisible();
  await expect(field).toBeEnabled();
  await expect(field, "the Reply keeps the exact unsent draft").toHaveValue(draft);
  await field.scrollIntoViewIfNeeded(WAIT);
  const reachable = await field.evaluate((el) => {
    const box = el.getBoundingClientRect();
    const hit = document.elementFromPoint(
      box.left + box.width / 2,
      box.top + Math.min(10, box.height / 2)
    );
    return (
      el.tabIndex >= 0 &&
      el.closest("[inert], [hidden]") === null &&
      (hit === el || el.contains(hit))
    );
  });
  expect(reachable, "the real Reply control is covered or has lost its tab stop").toBe(true);
  await field.click(WAIT);
  await page.keyboard.press("Tab");
  await page.keyboard.press("Shift+Tab");
  await expect(field).toBeFocused();
}

/** A retained card is drawn, uncovered, and its own existing control keeps pointer and tab reach. */
async function reachableCard(card: Locator, control: Locator, what: string): Promise<void> {
  await expect(card, `${what} is not drawn`).toBeVisible();
  await expect(control, `${what}'s control is not drawn`).toBeVisible();
  await expect(control).toBeEnabled();
  await control.scrollIntoViewIfNeeded(WAIT);
  const reach = await control.evaluate((el) => {
    const box = el.getBoundingClientRect();
    const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
    const slot = document.querySelector("[data-issue-sidebar-slot]");
    const sidebar = slot?.checkVisibility() ? slot.getBoundingClientRect() : undefined;
    const card = el.closest("[data-margin-item]")?.getBoundingClientRect();
    const covered =
      sidebar !== undefined &&
      card !== undefined &&
      Math.min(card.right, sidebar.right) - Math.max(card.left, sidebar.left) > 1 &&
      Math.min(card.bottom, sidebar.bottom) - Math.max(card.top, sidebar.top) > 1;
    return {
      covered,
      hit: hit === el || el.contains(hit),
      tabStop: (el as HTMLElement).tabIndex >= 0 && el.closest("[inert], [hidden]") === null,
    };
  });
  expect(reach, `${what} is covered, unreachable by pointer, or out of the tab order`).toEqual({
    covered: false,
    hit: true,
    tabStop: true,
  });
}

/** The events of one pointer press, in the order the browser sends them. */
const PRESS_EVENTS = ["pointerdown", "mousedown", "pointerup", "mouseup", "click"];

/** CSS selectors of what `expectSheetInert` presses and reads. */
interface SheetSelectors {
  /** A control on the page under the sheet. */
  readonly control: string;
  readonly shade: string;
  readonly sheet: string;
}

/** The page under an open modal sheet takes no native input, which `aria-modal` alone does not
 *  prove. A real pointer press at the center of the page's `control` must be hit-tested into the
 *  `sheet` or its `shade` and never onto the control, and Tab from the sheet's last tab stop and
 *  Shift+Tab from its first must keep the focus inside the sheet. Each event of the press is read
 *  and stopped at the window, ahead of every handler added after it, so the press acts on nothing
 *  it lands on, and no key types into a field. */
async function expectSheetInert(page: Page, selectors: SheetSelectors): Promise<void> {
  const pressed = page.locator(selectors.control).first();
  // Where the press aims, read once the control has come to rest under the open sheet.
  const center = await settledValue("the page control's center under the sheet", () =>
    pressed.evaluate((el, sheetSelector) => {
      const box = el.getClientRects()[0] ?? el.getBoundingClientRect();
      const x = box.left + box.width / 2;
      const y = box.top + box.height / 2;
      return {
        x,
        y,
        placed: {
          inView: x >= 0 && y >= 0 && x < window.innerWidth && y < window.innerHeight,
          onPage: el.closest(sheetSelector) === null,
        },
      };
    }, selectors.sheet)
  );
  expect(
    center.placed,
    "the pressed control stands on the page, in the view the sheet covers"
  ).toEqual({ inView: true, onPage: true });
  const recording = await page.evaluateHandle(
    ({ control, shade, sheet, types }) => {
      const landed: string[] = [];
      const placeOf = (target: EventTarget | null): string => {
        if (!(target instanceof Element)) return "no element";
        const element = target;
        const within = (selector: string) => element.closest(selector) !== null;
        if (within(control)) return "the page control";
        if (within(sheet) || within(shade)) return "the sheet or its shade";
        return `the page's ${element.tagName.toLowerCase()}`;
      };
      const read = (event: Event) => {
        landed.push(
          `${event.type}${event.isTrusted ? "" : " (synthetic)"} on ${placeOf(event.target)}`
        );
        event.stopImmediatePropagation();
        // A cancelled pointerdown would hold back the mousedown this reads next.
        if (event.type !== "pointerdown") event.preventDefault();
      };
      for (const type of types) {
        window.addEventListener(type, read, { capture: true });
      }
      return {
        end: () => {
          for (const type of types) {
            window.removeEventListener(type, read, { capture: true });
          }
          return landed;
        },
      };
    },
    { ...selectors, types: PRESS_EVENTS }
  );
  await page.mouse.click(center.x, center.y);
  expect(
    await recording.evaluate((reading) => reading.end()),
    "a native press at the page control's center reached the page under the open sheet"
  ).toEqual(PRESS_EVENTS.map((type) => `${type} on the sheet or its shade`));
  await recording.dispose();
  const sheetBox = page.locator(selectors.sheet);
  for (const [end, key] of [
    ["last", "Tab"],
    ["first", "Shift+Tab"],
  ] as const) {
    const from = await sheetBox.evaluate((el, which) => {
      // The sheet's tab stops as the browser's own Tab order takes them: each element in that
      // order that is enabled, drawn and not inert.
      const stops = [
        ...el.querySelectorAll<HTMLElement>(
          "a[href], button, input, select, summary, textarea, [contenteditable], [tabindex]"
        ),
      ].filter(
        (stop) =>
          stop.tabIndex >= 0 &&
          !stop.matches(":disabled") &&
          stop.closest("[inert]") === null &&
          stop.checkVisibility() &&
          getComputedStyle(stop).visibility === "visible"
      );
      const stop = which === "last" ? stops[stops.length - 1] : stops[0];
      stop?.focus();
      if (stop === undefined || document.activeElement !== stop) return null;
      const name = stop.getAttribute("aria-label") ?? stop.textContent?.trim().slice(0, 40) ?? "";
      return `${stop.tagName.toLowerCase()} "${name}"`;
    }, end);
    expect(from, `the open sheet has a ${end} tab stop that takes the focus`).not.toBeNull();
    await page.keyboard.press(key);
    await expect
      .poll(() => sheetBox.evaluate((el) => el.contains(document.activeElement)), {
        message: `${key} from the sheet's ${end} tab stop (${from}) left the sheet`,
      })
      .toBe(true);
  }
}

/** At desktop and middle widths each disclosure keeps the same thread, card and Reply elements
 *  mounted and reachable. The phone's comment sheet is modal, so there the page under the open
 *  Thread dialog must first take no native input (`expectSheetInert`). Then each disclosure runs
 *  with the sheet closed: the draft is typed into the open thread's Reply before the sheet's own
 *  Back and Close, and after the disclosure a press on the same mark must show the same thread,
 *  its reachable Reply and the exact draft. */
export async function preserveDocumentComments(page: Page, seed: LayoutSeed): Promise<void> {
  const phone = (page.viewportSize()?.width ?? 0) <= 761;
  const middle = !phone && (page.viewportSize()?.width ?? 0) < 1280;
  const sheetSelector = '[data-testid="desktop-margin-shell"][data-details]';
  const markSelector = `[data-document-drawn] [data-id=${JSON.stringify(seed.documentMark)}]`;
  const cardSelector = `[data-margin-item=${JSON.stringify(seed.documentComment)}]`;
  const drawer = page.locator(sheetSelector);
  const card = drawer.locator(cardSelector);
  const other = drawer.locator(`[data-margin-item=${JSON.stringify(seed.documentCommentOther)}]`);
  const thread = drawer.getByRole("dialog", { exact: true, name: "Thread" });
  // A phone opens the mark's thread in its own Thread dialog, so the Reply is read there: a
  // Thread dialog that shows another thread holds no such Reply.
  const field = (phone ? thread : drawer)
    .locator(cardSelector)
    .getByRole("textbox", { exact: true, name: "Reply" });
  // A collapsed card's own existing control: the one that opens that thread.
  const otherControl = other.getByRole("button", { expanded: false }).first();
  const draft = "An unsent layout preservation reply";
  const closePhone = async () => {
    await expect(thread).toBeVisible();
    await thread.getByRole("button", { exact: true, name: "Back" }).click(WAIT);
    await expect(thread).toHaveCount(0);
    await drawer.getByTestId("details-close").click(WAIT);
    await expect(drawer).toBeHidden();
  };
  const reopenPhone = async () => {
    // The row fixes the page's date (`checkLayout`, `fixLayoutTime`), and the editor reads a second
    // press within 500 ms of `Date.now()` at the same point as a double click, which opens no
    // thread. A reader's next press on the same mark comes later than that, so the fixed time
    // moves past it first.
    const now = await page.evaluate(() => Date.now());
    await moveLayoutTime(page, now + EDITOR_CLICK_WINDOW_MS);
    await page.locator(markSelector).first().click(WAIT);
    await expect(drawer).toHaveAttribute("role", "dialog");
    await expect(drawer).toHaveAttribute("aria-modal", "true");
    await expect(thread).toBeVisible();
    await expect(field, "the mark's press shows its own thread's Reply").toBeVisible();
  };
  let held: ElementHandle | null = null;
  let heldCard: ElementHandle | null = null;
  let heldOther: ElementHandle | null = null;
  if (phone) {
    // The route's press on the mark opened the sheet. The sidebar's own readings run with every
    // modal closed, and a new press on the same mark opens the Thread dialog held below.
    const shown = await settledState("the marked phone comment sheet", [
      ["thread dialog", thread],
      ["review sheet", drawer],
    ]);
    if (shown === "thread dialog") {
      await thread.getByRole("button", { exact: true, name: "Back" }).click(WAIT);
      await expect(thread).toHaveCount(0);
    }
    await drawer.getByTestId("details-close").click(WAIT);
    await expect(drawer).toBeHidden();
    await exerciseSidebar(page);
    await reopenPhone();
    await expectSheetInert(page, {
      control: markSelector,
      shade: '[data-testid="details-shade"]',
      sheet: sheetSelector,
    });
  } else {
    await expect(card).toHaveCount(1);
    await expect(other).toHaveCount(1);
    if ((await expandedState("the marked anchored thread", card)) === "shut") {
      await card.getByRole("button", { expanded: false }).first().click(WAIT);
    }
    await expect(card).toHaveAttribute("aria-expanded", "true");
    await field.fill(draft, WAIT);
    held = await field.elementHandle();
    heldCard = await card.elementHandle();
    heldOther = await other.elementHandle();
  }
  const assertPreserved = async () => {
    if (!phone) {
      for (const handle of [held, heldCard, heldOther]) {
        expect(
          await handle?.evaluate((el) => el.isConnected),
          "a disclosure remounted an anchored thread or Reply control"
        ).toBe(true);
      }
      await reachableCard(other, otherControl, "the second anchored thread");
      await reachableCard(card, field, "the active anchored thread");
    }
    await reachableReply(page, field, draft);
  };
  const fold = page.locator("[data-sidebar-fold] > button[aria-controls]");
  if (middle) {
    for (const byKey of [false, true]) {
      if (byKey) {
        await fold.focus(WAIT);
        await page.keyboard.press("Shift+M");
      } else {
        await fold.click(WAIT);
      }
      await assertPreserved();
    }
    if ((await expandedState("the sidebar fold", fold)) === "shut") {
      await fold.click(WAIT);
      await assertPreserved();
    }
  }
  const sidebar = page.locator("[data-issue-sidebar]").first();
  const revealHistory = async () => {
    await sidebar.getByRole("button", { exact: true, name: "Show the history" }).click(WAIT);
    await expect(page.getByTestId("issue-history")).toBeVisible();
  };
  const openCollaborators = async () => {
    const collaborators = sidebar.locator("[data-sidebar-collaborators]");
    await collaborators.click(WAIT);
    await expect(collaborators).toHaveAttribute("aria-expanded", "true");
  };
  if (phone) {
    // One disclosure with the modal sheet closed. The draft is typed before the sheet closes,
    // never after the disclosure, so only a kept draft can pass. Each press of a counted list
    // is a disclosure of its own, so a draft its first press loses fails there.
    const disclose = async (use: () => Promise<void>) => {
      await field.fill(draft, WAIT);
      await closePhone();
      await use();
      await reopenPhone();
      await assertPreserved();
    };
    await openCappedGroups(sidebar, { atLeast: 1, eachPress: disclose });
    await disclose(revealHistory);
    await disclose(openCollaborators);
  } else {
    for (const act of [
      async () => {
        await openCappedGroups(sidebar, { atLeast: 1 });
      },
      revealHistory,
      openCollaborators,
    ]) {
      await act();
      await assertPreserved();
    }
  }
  await assertPreserved();
}
