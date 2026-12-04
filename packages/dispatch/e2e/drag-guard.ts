/**
 * What a row of `e2e/drag-alternatives.e2e.ts` holds each press to (WCAG 2.2, success criterion
 * 2.5.7, and 2.5.8 for the size of each target): that the row moves its item by presses alone,
 * with no pointer or mouse move while a button is held; that each control it presses, and each
 * control its surface draws in that state, is at least 24 by 24 CSS px; and that the controls
 * stand where the requirement names their place. It registers no rows, and it imports nothing
 * from `web/src`, so it holds a tree of any revision, the base of a change included.
 * `e2e/columns-menu-tables.e2e.ts` presses each table's Columns trigger the same way and reads
 * its menu's entries with `expectInEntry`.
 *
 * The held-move guard keeps what it records in this Node process, through a binding every
 * document of the page reports to, so a move in a document the row leaves later is still
 * recorded. The list is the worker's, and needs no reset between rows: a row passes only with
 * it empty (`expectNoHeldMoves`), and Playwright discards the worker after a row that fails.
 */
import { expect, type Locator, type Page } from "@playwright/test";

import { settledValue } from "./settled";

/** The least width and height of a pointer target, in CSS px. */
export const TARGET_MIN = 24;

/** One pointer or mouse move a page saw with a button held. */
export interface HeldMove {
  /** `pointermove` or `mousemove`. */
  readonly type: string;
  /** The event's `buttons`, never 0. */
  readonly buttons: number;
  /** Where the pointer stood in the document's viewport. */
  readonly x: number;
  readonly y: number;
  /** The URL of the document the move was in. */
  readonly url: string;
}

const moves: HeldMove[] = [];

/** How many pages the guard watches, which names each page's binding apart: a page takes one
 *  binding of a name. */
let watchedPages = 0;

/** Records every `pointermove` and `mousemove` with a button held (`buttons !== 0`) in every
 *  document `page` loads from now on, through capture listeners on `window`, which run before
 *  any listener of the page's own. Called before the page's first navigation: a document already
 *  loaded runs no init script. */
export async function armHeldMoveGuard(page: Page): Promise<void> {
  if (page.url() !== "about:blank") {
    throw new Error(`the held-move guard is armed after the page loaded ${page.url()}`);
  }
  watchedPages += 1;
  const binding = `__dispatchHeldMove${watchedPages}`;
  await page.exposeBinding(binding, (source, move: Omit<HeldMove, "url">) => {
    moves.push({ ...move, url: source.frame.url() });
  });
  await page.addInitScript((name: string) => {
    const report = Reflect.get(window, name) as (move: Omit<HeldMove, "url">) => Promise<void>;
    const listen = (event: MouseEvent) => {
      if (event.buttons === 0) return;
      void report({ buttons: event.buttons, type: event.type, x: event.clientX, y: event.clientY });
    };
    window.addEventListener("pointermove", listen, { capture: true });
    window.addEventListener("mousemove", listen, { capture: true });
  }, binding);
}

/** Every held move the guard has recorded, in the order the pages reported them. */
export function heldMoves(): readonly HeldMove[] {
  return moves;
}

/** Fails naming each held move the guard has recorded. A row calls it in the `finally` of its
 *  body, so a held move fails the row with this message even where an earlier assertion failed
 *  first: the error a `finally` throws replaces the body's. */
export function expectNoHeldMoves(): void {
  const named = moves.map(
    (move) => `${move.type} with buttons ${move.buttons} at ${move.x},${move.y} on ${move.url}`
  );
  expect(
    named,
    `the row moved no pointer with a button held, and it moved: ${named.join("; ")}`
  ).toEqual([]);
}

/** The box of each element, with the name a failure gives it: its `aria-label`, else its text,
 *  and its tag. Run in the page, so it reads nothing outside its argument. */
const boxesOf = (elements: Element[]) =>
  elements.map((element) => {
    const rect = element.getBoundingClientRect();
    const text = (element.textContent ?? "").trim().slice(0, 40);
    const label = element.getAttribute("aria-label") ?? text;
    return {
      bottom: rect.bottom,
      height: rect.height,
      left: rect.left,
      name: `${element.tagName.toLowerCase()} "${label}"`,
      right: rect.right,
      top: rect.top,
      width: rect.width,
    };
  });

/** Measures every visible element each locator matches and fails naming each one whose box is
 *  under `TARGET_MIN` by `TARGET_MIN` px. A locator that matches no visible element fails too,
 *  once the expect timeout has passed: a control the surface should draw and does not. */
export async function expectTargets(...locators: readonly Locator[]): Promise<void> {
  const small: string[] = [];
  for (const locator of locators) {
    const visible = locator.filter({ visible: true });
    await expect(visible.first(), `${locator} matches no visible element`).toBeVisible();
    const boxes = await settledValue(`the boxes of ${locator}`, () => visible.evaluateAll(boxesOf));
    small.push(
      ...boxes
        .filter((box) => box.width < TARGET_MIN || box.height < TARGET_MIN)
        .map((box) => `${box.name} (${locator}) is ${box.width} by ${box.height} px`)
    );
  }
  expect(small, `each target is at least ${TARGET_MIN} by ${TARGET_MIN} px`).toEqual([]);
}

/** Fails naming each element of `controls` whose box stands more than `gap` px from the box of
 *  `reference`, and each of `controls` that matches nothing. The distance between two boxes is
 *  the larger of their horizontal and their vertical gap, each 0 where the boxes overlap on that
 *  axis. */
export async function expectBeside(
  controls: readonly Locator[],
  reference: Locator,
  gap = TARGET_MIN
): Promise<void> {
  await expect(reference, `${reference} matches nothing`).toBeVisible();
  const [anchor] = await settledValue(`the box of ${reference}`, () =>
    reference.evaluateAll(boxesOf)
  );
  if (anchor === undefined) throw new Error(`${reference} has no box`);
  const far: string[] = [];
  for (const control of controls) {
    await expect(control.first(), `${control} matches nothing`).toBeVisible();
    const boxes = await settledValue(`the boxes of ${control}`, () => control.evaluateAll(boxesOf));
    for (const box of boxes) {
      const across = Math.max(0, anchor.left - box.right, box.left - anchor.right);
      const down = Math.max(0, anchor.top - box.bottom, box.top - anchor.bottom);
      const distance = Math.max(across, down);
      if (distance > gap) far.push(`${box.name} (${control}) stands ${distance} px away`);
    }
  }
  expect(far, `each control stands within ${gap} px of ${reference}`).toEqual([]);
}

/** Fails naming each element of `controls` whose box runs past the left or the right edge of the
 *  box of `reference`, and each of `controls` that matches nothing: each control stands within
 *  the reference's horizontal span. */
export async function expectWithinSpan(
  controls: readonly Locator[],
  reference: Locator
): Promise<void> {
  await expect(reference, `${reference} matches nothing`).toBeVisible();
  const [anchor] = await settledValue(`the box of ${reference}`, () =>
    reference.evaluateAll(boxesOf)
  );
  if (anchor === undefined) throw new Error(`${reference} has no box`);
  const outside: string[] = [];
  for (const control of controls) {
    await expect(control.first(), `${control} matches nothing`).toBeVisible();
    const boxes = await settledValue(`the boxes of ${control}`, () => control.evaluateAll(boxesOf));
    outside.push(
      ...boxes
        .filter((box) => box.left < anchor.left || box.right > anchor.right)
        .map((box) => `${box.name} (${control}) spans ${box.left} to ${box.right} px`)
    );
  }
  expect(
    outside,
    `each control stands within ${reference}'s span, ${anchor.left} to ${anchor.right} px`
  ).toEqual([]);
}

/** Fails unless each of `controls` stands in the Columns menu's entry for the column `header`:
 *  the nearest box that holds both the control and that column's show and hide tick box holds no
 *  other tick box. */
export async function expectInEntry(
  panel: Locator,
  header: string,
  controls: readonly Locator[]
): Promise<void> {
  const tick = await panel.getByRole("checkbox", { exact: true, name: header }).elementHandle();
  try {
    for (const one of controls) {
      await expect(one).toBeVisible();
      const ticks = await one.evaluate((element, own) => {
        let entry = element.parentElement;
        while (entry !== null && !entry.contains(own)) entry = entry.parentElement;
        return entry?.querySelectorAll('input[type="checkbox"]').length ?? 0;
      }, tick);
      expect(ticks, `${one} stands in the Columns entry of ${header}, beside its tick box`).toBe(1);
    }
  } finally {
    await tick.dispose();
  }
}

/** Presses `target` the way a row moves its item. First it measures `target` and every element
 *  `controls` matches at that moment (`expectTargets`): the alternative controls the surface
 *  draws in that state, pressed or not, held or live, so a pressed control `controls` leaves out
 *  is measured all the same. Then it clicks `target`.
 *
 *  A press the row expects held (`held`) first asserts that `target` says so
 *  (`aria-disabled="true"`), then clicks with `force`, since Playwright otherwise waits for the
 *  control to be enabled, then asserts that the focus is on that held control and that no held
 *  move is recorded. The row asserts what the press did not write. */
export async function pressTarget(
  target: Locator,
  controls: readonly Locator[],
  { held = false }: { readonly held?: boolean } = {}
): Promise<void> {
  await expectTargets(target, ...controls);
  if (!held) {
    await target.click();
    return;
  }
  await expect(target).toHaveAttribute("aria-disabled", "true");
  await target.click({ force: true });
  await expect(target, `${target} keeps the focus of its held press`).toBeFocused();
  expectNoHeldMoves();
}
