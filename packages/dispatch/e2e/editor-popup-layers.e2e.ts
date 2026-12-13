/** @stack real the server's spec and margin question, with browser paint and hit testing */
// Z-index numbers from different stacking contexts cannot establish pointer ownership.
// Each probe overlaps the real bar and popup, then restores both elements in the same page task.
import { seedProject, seedSurface } from "./ask-card";
import { actionBar, openSpec, openVersions, selectEditorText } from "./editor";
import { expect, type Locator, type Page, test } from "./test";

const QUOTE = "ledger row";

interface Context {
  readonly hosted: boolean;
  readonly token: "--z-popup" | "--z-popup-modal";
  readonly faults: readonly string[];
}

const PAGE: Context = { faults: ["auto"], hosted: false, token: "--z-popup" };

const REVIEW: Context = {
  faults: ["auto", "var(--z-popup)"],
  hosted: true,
  token: "--z-popup-modal",
};

interface Reading {
  readonly x: number;
  readonly y: number;
  readonly popupOnTop: boolean;
  readonly barOnTop: boolean;
  readonly popupAt: number;
  readonly barAt: number;
  readonly stack: string;
  readonly barInDialog: boolean;
  readonly barInHost: boolean;
  readonly barLayer: string;
  readonly contextLayer: string;
  readonly positionerLayer: string;
  readonly restored: boolean;
}

function readOverlap(popup: Locator, token: string, fault?: string): Promise<Reading> {
  return popup.evaluate(
    (element, { fault, token }) => {
      const all = document.querySelectorAll<HTMLElement>(".dispatch-action-bar");
      const bars = [...all].filter((candidate) => getComputedStyle(candidate).display !== "none");
      const bar = bars[0];
      if (bar === undefined || bars.length > 1) {
        throw new Error(`the page shows ${bars.length} selection bars, not one`);
      }
      const positioner = element.parentElement;
      if (positioner === null) throw new Error("the popup stands in no positioner");
      const box = element.getBoundingClientRect();
      const left = Math.max(box.left, 0);
      const right = Math.min(box.right, innerWidth);
      const top = Math.max(box.top, 0);
      const bottom = Math.min(box.bottom, innerHeight);
      if (right - left < 2 || bottom - top < 2) {
        throw new Error("the popup's box is off the screen");
      }
      const x = (left + right) / 2;
      const y = (top + bottom) / 2;
      const held = (target: HTMLElement, property: string) => {
        const value = target.style.getPropertyValue(property);
        const priority = target.style.getPropertyPriority(property);
        return {
          back: () => {
            if (value === "") target.style.removeProperty(property);
            else target.style.setProperty(property, value, priority);
          },
          kept: () => {
            const same = target.style.getPropertyValue(property) === value;
            return same && target.style.getPropertyPriority(property) === priority;
          },
        };
      };
      const translate = held(bar, "translate");
      const layer = held(positioner, "z-index");
      const positionerLayer = getComputedStyle(positioner).zIndex;
      const describe = (node: Element) => {
        const role = node.getAttribute("role");
        const label = node.getAttribute("aria-label");
        const parts = [node.localName];
        if (role !== null) parts.push(`[role=${role}]`);
        if (label !== null) parts.push(`[aria-label="${label}"]`);
        if (bar.contains(node)) parts.push(" of the bar");
        else if (element.contains(node)) parts.push(" of the popup");
        return parts.join("");
      };
      const measure = () => {
        const from = bar.getBoundingClientRect();
        const dx = x - (from.left + from.right) / 2;
        const dy = y - (from.top + from.bottom) / 2;
        bar.style.setProperty("translate", `${dx}px ${dy}px`);
        if (fault !== undefined) positioner.style.setProperty("z-index", fault);
        try {
          const moved = bar.getBoundingClientRect();
          if (x < moved.left || x > moved.right || y < moved.top || y > moved.bottom) {
            throw new Error("the bar did not move over the point");
          }
          const hit = document.elementFromPoint(x, y);
          const stack = document.elementsFromPoint(x, y);
          return {
            barAt: stack.findIndex((node) => bar.contains(node)),
            barOnTop: hit !== null && bar.contains(hit),
            popupAt: stack.findIndex((node) => element.contains(node)),
            popupOnTop: hit !== null && element.contains(hit),
            stack: stack.map(describe).join(" > "),
          };
        } finally {
          translate.back();
          layer.back();
        }
      };
      const reading = measure();
      const drawn = getComputedStyle(bar);
      return {
        ...reading,
        barInDialog: bar.closest('[role="dialog"], [role="alertdialog"]') !== null,
        barInHost: bar.closest("[data-review-action-bar-host]") !== null,
        barLayer: drawn.zIndex,
        contextLayer: drawn.getPropertyValue(token).trim(),
        positionerLayer,
        restored: translate.kept() && layer.kept(),
        x,
        y,
      };
    },
    { fault, token }
  );
}

function expectOver(reading: Reading, context: Context, name: string): void {
  const stack = `${name}, at the point: ${reading.stack}`;
  expect(reading.barInDialog, `${name}: whether a dialog holds the bar`).toBe(context.hosted);
  expect(reading.barInHost, `${name}: whether Review's host holds the bar`).toBe(context.hosted);
  expect(reading.barLayer, `${name}: the bar's layer, ${context.token}`).toBe(reading.contextLayer);
  expect(reading.popupOnTop, `the popup on top: ${stack}`).toBe(true);
  expect(reading.barAt, `the bar beneath the popup: ${stack}`).toBeGreaterThan(0);
  expect(reading.restored, `${name}: the page as the reading found it`).toBe(true);
}

async function expectPopupOverBar(popup: Locator, context: Context, name: string): Promise<void> {
  const shown = await readOverlap(popup, context.token);
  expect(shown.positionerLayer, `${name}: the positioner's own layer`).not.toBe("auto");
  expectOver(shown, context, name);
  for (const fault of context.faults) {
    const at = `${name}, its positioner at z-index ${fault}`;
    const lowered = await readOverlap(popup, context.token, fault);
    expect(lowered.x, `${at}: the same point`).toBeCloseTo(shown.x, 0);
    expect(lowered.y, `${at}: the same point`).toBeCloseTo(shown.y, 0);
    expect(lowered.barOnTop, `${at}: the bar on top: ${lowered.stack}`).toBe(true);
    expect(lowered.popupAt, `${at}: the popup beneath: ${lowered.stack}`).toBeGreaterThan(0);
    expect(lowered.restored, `${at}: the page as the reading found it`).toBe(true);
    const back = await readOverlap(popup, context.token);
    const restored = `${name}, its positioner's own layer back after ${fault}`;
    expect(back.positionerLayer, `${restored}: that layer`).toBe(shown.positionerLayer);
    expect(back.x, `${restored}: the same point`).toBeCloseTo(shown.x, 0);
    expect(back.y, `${restored}: the same point`).toBeCloseTo(shown.y, 0);
    expectOver(back, context, restored);
  }
}

function questionCard(scope: Page | Locator, askId: string): Locator {
  return scope.locator(`[data-margin-item="${askId}"] [data-ask-card="${askId}"]`);
}

async function expectQuestionPopupsOverBar(
  page: Page,
  card: Locator,
  context: Context
): Promise<void> {
  await card.locator("[data-ask-menu-button]").click();
  const menu = page.getByRole("menu", { name: "More actions" });
  const handOn = menu.locator('[data-ask-menu-item="hand-on"]');
  await expect(handOn).toBeVisible();
  await expect(actionBar(page)).toBeVisible();
  await expectPopupOverBar(menu, context, "the question's More actions menu");
  await handOn.click();
  await expect(menu).toBeHidden();
  const people = page.getByRole("dialog", { name: "Hand this question to" });
  await expect(people.locator('[data-ask-hand-on-person="alice"]')).toBeVisible();
  await expect(actionBar(page)).toBeVisible();
  await expectPopupOverBar(people, context, "the Hand this question to list");
}

// SLOW(>=2s): a seeded question, the live spec's connect, and three popups, each read at least
// three times.
test("on a document page an open list or menu stands over the editor's selection bar where the two meet", async ({
  page,
}) => {
  await seedProject();
  const seeded = await seedSurface("margin");
  await page.setViewportSize({ height: 900, width: 1440 });
  await openSpec(page, seeded.issueKey, QUOTE);
  const card = questionCard(page, seeded.askId);
  await expect(card).toBeVisible();
  await selectEditorText(page, QUOTE);

  const versions = await openVersions(page);
  await expect(versions.getByRole("option").first()).toBeVisible();
  await expect(actionBar(page)).toBeVisible();
  const versionPopup = versions.locator("xpath=ancestor::*[@data-anchored-panel][1]");
  await expectPopupOverBar(versionPopup, PAGE, "the Version list");
  await page.keyboard.press("Escape");
  await expect(versions).toBeHidden();

  await expectQuestionPopupsOverBar(page, card, PAGE);
});

// SLOW(>=2s): a seeded question, the live spec's connect at 390 px, Review opened over it, and two
// popups, each read at least five times.
test("in Review's dialog an open list or menu stands over the selection bar the dialog hosts, where the two meet", async ({
  page,
}) => {
  await seedProject();
  const seeded = await seedSurface("margin");
  await page.setViewportSize({ height: 844, width: 390 });
  await openSpec(page, seeded.issueKey, QUOTE);
  // Before Review opens: its backdrop then takes every press on the document.
  await selectEditorText(page, QUOTE);
  const sheet = page.getByTestId("margin-sheet");
  await sheet.getByRole("button", { name: /Open review panel/ }).click();
  await expect(sheet).toHaveAttribute("data-expanded", "true");
  const review = page.getByRole("dialog", { name: "Review panel" });
  await expect(review.locator("[data-review-action-bar-host] .dispatch-action-bar")).toBeVisible();
  const card = questionCard(review, seeded.askId);
  await expect(card).toBeVisible();

  await expectQuestionPopupsOverBar(page, card, REVIEW);
});
