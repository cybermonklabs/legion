import { expect, type Locator, type Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import type { Preset } from "../web/src/features/issue-page/page-words";
import {
  gotoIssue,
  issuePage,
  PRESET_CHOOSER,
  presetChooser,
  presetMenu,
  presetRow,
} from "./issue-page";
import { type DrawnRow, nodeRows, parentOfRow, tree } from "./issue-page-g";

const SELECTORS = {
  branchMore: "[data-branch-more]",
  identityBand: "[data-identity-block]",
  gap: "[data-gap]",
  issuePage: "[data-issue-page]",
  nodeBody: "[data-node-body]",
  nodeBullet: "[data-node-bullet]",
  nodeGlyph: "svg[data-glyph]",
  nodeRow: "[data-node-row]",
  nodeTag: "[data-node-margin] [data-node-tag]",
  outlineRow: "[data-issue-body] [data-node-row][data-row-key]",
  presetChooser: PRESET_CHOOSER,
  presetRow: '[data-testid="issue-presets"]',
  stage: '[data-testid="issue-column"]',
  tree: '[role="tree"]',
} as const;

function cssValue(value: string): string {
  expect(value, `${value} cannot be written into a selector`).not.toContain('"');
  return value;
}

export function treeItems(page: Page): Locator {
  return tree(page).getByRole("treeitem");
}

export function rowsOfType(page: Page, type: string): Locator {
  return nodeRows(page).filter({
    has: page.locator(`:scope[data-node-type="${cssValue(type)}"]`),
  });
}

function branchMoreRows(page: Page): Locator {
  return issuePage(page).locator(SELECTORS.branchMore);
}

export function rowGaps(row: Locator): Locator {
  return row.locator(SELECTORS.gap);
}

export function childrenSection(page: Page): Locator {
  return page.getByTestId("issue-children");
}

export function childRows(page: Page): Locator {
  return tree(page).locator('[data-node-row][data-node-type="child_issue"]');
}

export function childRow(page: Page, key: string): Locator {
  return tree(page).locator(`[data-node-row][data-node-id="${cssValue(key)}"]`);
}

export function idsOf(rows: readonly DrawnRow[]): string[] {
  return rows.map((row) => row.id ?? "<no id>");
}

export function drawnItems(
  page: Page
): Promise<
  { readonly id: string | null; readonly level: string | null; readonly more: string | null }[]
> {
  return page.evaluate(
    (selectors) =>
      [
        ...document.querySelectorAll(
          `${selectors.issuePage} ${selectors.tree} :is(${selectors.nodeRow}, ${selectors.branchMore})`
        ),
      ].map((item) => ({
        id: item.getAttribute("data-node-id"),
        level: item.getAttribute("aria-level"),
        more: item.matches(selectors.branchMore)
          ? (item.textContent ?? "").replace(/\s+/g, " ").trim()
          : null,
      })),
    SELECTORS
  );
}

export function keysListLines(page: Page, chord: string): Promise<(string | null)[]> {
  return page
    .getByRole("dialog", { name: "Keyboard shortcuts" })
    .evaluate(
      (dialog, keys) =>
        [...dialog.querySelectorAll("li[data-enabled]")]
          .filter(
            (line) =>
              [...line.querySelectorAll("kbd")]
                .map((kbd) => (kbd.textContent ?? "").trim())
                .join(" ") === keys
          )
          .map((line) => line.getAttribute("data-enabled")),
      chord
    );
}

export async function ancestorsOfRow(page: Page, id: string): Promise<string[]> {
  const chain: string[] = [];
  for (let at: string | null | undefined = id; at !== null && at !== undefined; ) {
    const parent: string | null | undefined = await parentOfRow(page, at);
    if (parent === null || parent === undefined) break;
    chain.unshift(parent);
    at = parent;
  }
  return chain;
}

export function focusedNodeId(page: Page): Promise<string | null> {
  return page.evaluate((selectors) => {
    const active = document.activeElement;
    const own = active?.closest(selectors.nodeRow) ?? null;
    if (own !== null) return own.getAttribute("data-node-id");
    const named = active?.getAttribute("aria-activedescendant") ?? null;
    if (named === null) return null;
    const row = document.getElementById(named)?.closest(selectors.nodeRow) ?? null;
    return row?.getAttribute("data-node-id") ?? null;
  }, SELECTORS);
}

export async function focusInside(scope: Locator): Promise<boolean> {
  if ((await scope.count()) === 0) return false;
  return await scope
    .first()
    .evaluate(
      (element) => element.contains(document.activeElement) || element === document.activeElement
    );
}

export async function onScreen(scope: Locator): Promise<boolean> {
  if ((await scope.count()) === 0) return false;
  return await scope.first().evaluate((element, selectors) => {
    const rect = element.getBoundingClientRect();
    let sticky = 0;
    if (element.closest('[data-testid="desktop-margin-shell"]') === null) {
      for (const start of [selectors.identityBand, selectors.presetRow]) {
        for (let at = document.querySelector(start); at !== null; at = at.parentElement) {
          if (getComputedStyle(at).position !== "sticky") continue;
          const band = at.getBoundingClientRect();
          if (band.top <= 1) sticky = Math.max(sticky, band.bottom);
          break;
        }
      }
    }
    return (
      rect.height > 0 &&
      rect.top >= sticky - 1 &&
      rect.bottom <= window.innerHeight + 1 &&
      rect.left >= -1 &&
      rect.right <= window.innerWidth + 1
    );
  }, SELECTORS);
}

export interface PaintedShape {
  readonly contrast: number;
  readonly token: string;
}

export function identityBlockBottom(page: Page): Promise<number | null> {
  return page.evaluate((selectors) => {
    const block = document.querySelector(selectors.identityBand);
    if (block === null) return null;
    const rect = block.getBoundingClientRect();
    return getComputedStyle(block).position === "sticky" ? rect.bottom : 0;
  }, SELECTORS);
}

export function gapKinds(page: Page): Promise<string[]> {
  return page.evaluate(
    (selectors) =>
      [...document.querySelectorAll(`${selectors.issuePage} ${selectors.gap}`)].map(
        (gap) => gap.getAttribute("data-gap-kind") ?? ""
      ),
    SELECTORS
  );
}

export function treeText(page: Page): Promise<string> {
  return page.evaluate((selectors) => {
    const drawn = document.querySelector(`${selectors.issuePage} ${selectors.tree}`);
    return (drawn?.textContent ?? "").replace(/\s+/g, " ").trim();
  }, SELECTORS);
}

export function activePreset(page: Page): Promise<string | null> {
  return page.evaluate((selectors) => {
    const row = document.querySelector(selectors.presetRow);
    if (row === null) return null;
    const pressed = row.querySelector('button[aria-pressed="true"] [data-preset-name]');
    if (pressed !== null) return (pressed.textContent ?? "").trim();
    const chooser = row.querySelector(`${selectors.presetChooser} [data-preset-name]`);
    return chooser === null ? null : (chooser.textContent ?? "").trim();
  }, SELECTORS);
}

export async function openPreset(page: Page, key: string, preset: Preset): Promise<void> {
  await gotoIssue(page, presetPath(key, preset));
}

const BRANCHES_OPENED_AT_MOST = 200;

export async function openEveryDeeperBranch(page: Page): Promise<void> {
  const controls = branchMoreRows(page).getByRole("button");
  for (let pressed = 0; pressed < BRANCHES_OPENED_AT_MOST; pressed += 1) {
    const first = controls.first();
    if ((await first.count()) === 0) return;
    await first.click();
  }
  expect(
    await controls.count(),
    `the tree still draws a deeper branch after ${BRANCHES_OPENED_AT_MOST} openings`
  ).toBe(0);
}

export async function pickPreset(page: Page, name: string): Promise<void> {
  const row = presetRow(page);
  await row.waitFor();
  const toggle = row.getByRole("button", { exact: true, name });
  if ((await toggle.count()) > 0) {
    if ((await toggle.getAttribute("aria-pressed")) !== "true") await toggle.click();
    return;
  }
  await presetChooser(page).click();
  await presetMenu(page)
    .getByRole("radio", { name: new RegExp(`^${name}( |$)`) })
    .click();
}

export async function expectActivePreset(page: Page, name: string): Promise<void> {
  const row = presetRow(page);
  await row.waitFor();
  const toggle = row.getByRole("button", { exact: true, name });
  if ((await presetChooser(page).count()) === 0) {
    await expect(toggle).toHaveAttribute("aria-pressed", "true");
    return;
  }
  await expect(presetChooser(page)).toHaveAccessibleName(new RegExp(`^${name}(?: \\d+\\b|$)`));
}

export const GONE_COMMENT = "5f0c2a9e-7d41-4b8a-9c3e-2e6d1b7a4c90";

export const FALLBACK_LINES = {
  block: (key: string) => ({
    heading: "No row for this block",
    line: `That link names no row of ${key}'s outline.`,
  }),
  comment: (key: string) => ({
    heading: "Comment not found",
    line: `That link doesn't name a comment on ${key} — it may have been deleted.`,
  }),
} as const;
