import { expect, type Locator, type Page } from "@playwright/test";

import { FOOT_HEIGHT_PROPERTY } from "../web/src/features/issue-page/identity-block";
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

export function nodeBodies(page: Page): Locator {
  return issuePage(page).locator(SELECTORS.nodeBody);
}

export function pinnedBodies(page: Page): Locator {
  return issuePage(page).locator(`${SELECTORS.nodeBody}[data-pinned]`);
}

export function branchMoreRows(page: Page): Locator {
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

export function pageStatus(page: Page): Locator {
  return tree(page).locator("[data-row-report]");
}

export function outlineRows(page: Page): Locator {
  return issuePage(page).locator(SELECTORS.outlineRow);
}

export function tabStopRow(page: Page): Locator {
  return tree(page).locator(`${SELECTORS.nodeRow}[tabindex="0"]`);
}

export function rowReference(row: Locator, reference: string): Locator {
  return row.locator(`[data-node-words] a[data-row-reference="${cssValue(reference)}"]`);
}

export function idsOf(rows: readonly DrawnRow[]): string[] {
  return rows.map((row) => row.id ?? "<no id>");
}

export async function rowTags(page: Page): Promise<ReadonlyMap<string, string>> {
  const tags = await page.evaluate(
    (selectors) =>
      [...document.querySelectorAll(`${selectors.issuePage} ${selectors.nodeRow}`)].flatMap(
        (row): [string, string][] => {
          const id = row.getAttribute("data-node-id");
          const tag = row.querySelector(selectors.nodeTag);
          return id === null || tag === null ? [] : [[id, (tag.textContent ?? "").trim()]];
        }
      ),
    SELECTORS
  );
  return new Map(tags);
}

export function placeInStage(
  scope: Locator
): Promise<{ readonly left: number; readonly right: number; readonly width: number } | null> {
  return scope.first().evaluate((element, selectors) => {
    const column = element.closest(selectors.stage);
    if (column === null) return null;
    const style = getComputedStyle(column);
    const inner = column.getBoundingClientRect().left + column.clientLeft;
    const start = inner + Number.parseFloat(style.paddingLeft);
    const end = inner + column.clientWidth - Number.parseFloat(style.paddingRight);
    const box = element.getBoundingClientRect();
    return { left: box.left - start, right: end - box.right, width: box.width };
  }, SELECTORS);
}

export function bulletBoxes(
  page: Page
): Promise<{ readonly id: string; readonly left: number; readonly right: number }[]> {
  return page.evaluate(
    (selectors) =>
      [...document.querySelectorAll(`${selectors.issuePage} ${selectors.nodeRow}`)]
        .filter((row) => row.getClientRects().length > 0)
        .map((row) => {
          const box = row.querySelector(selectors.nodeBullet)?.getBoundingClientRect();
          return {
            id: row.getAttribute("data-node-id") ?? "",
            left: box?.left ?? -1,
            right: box?.right ?? -1,
          };
        }),
    SELECTORS
  );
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

export function branchMoreIndents(
  page: Page
): Promise<{ readonly depth: number; readonly padding: number }[]> {
  return page.evaluate(
    (selectors) =>
      [...document.querySelectorAll(`${selectors.issuePage} ${selectors.branchMore}`)].map(
        (line) => {
          const style = getComputedStyle(line);
          return {
            depth: Number.parseFloat(style.getPropertyValue("--row-depth")),
            padding: Number.parseFloat(style.paddingLeft),
          };
        }
      ),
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
  // An answer for this instant, as a predicate is: a caller that means eventually polls it, and
  // a scope not drawn answers false now rather than wait in `evaluate` for it to attach.
  if ((await scope.count()) === 0) return false;
  return await scope
    .first()
    .evaluate(
      (element) => element.contains(document.activeElement) || element === document.activeElement
    );
}

export async function onScreen(scope: Locator): Promise<boolean> {
  // An answer for this instant, as a predicate is: a caller that means eventually polls it, and
  // a scope not drawn answers false now rather than wait in `evaluate` for it to attach.
  if ((await scope.count()) === 0) return false;
  return await scope.first().evaluate(
    (element, { footHeight, selectors }) => {
      const rect = element.getBoundingClientRect();
      let sticky = 0;
      let foot = 0;
      if (element.closest('[data-testid="desktop-margin-shell"]') === null) {
        for (const start of [selectors.identityBand, selectors.presetRow]) {
          for (let at = document.querySelector(start); at !== null; at = at.parentElement) {
            if (getComputedStyle(at).position !== "sticky") continue;
            const band = at.getBoundingClientRect();
            if (band.top <= 1) sticky = Math.max(sticky, band.bottom);
            break;
          }
        }
        foot =
          Number.parseFloat(
            getComputedStyle(document.documentElement).getPropertyValue(footHeight)
          ) || 0;
      }
      return (
        rect.height > 0 &&
        rect.top >= sticky - 1 &&
        rect.bottom <= window.innerHeight - foot + 1 &&
        rect.left >= -1 &&
        rect.right <= window.innerWidth + 1
      );
    },
    { footHeight: FOOT_HEIGHT_PROPERTY, selectors: SELECTORS }
  );
}

export const SHAPE_CONTRAST = 3;

export interface PaintedShape {
  readonly contrast: number;
  readonly token: string;
}

export function shapesPainted(
  page: Page
): Promise<{ readonly id: string | null; readonly shapes: readonly PaintedShape[] }[]> {
  return page.evaluate((selectors) => {
    type Colour = readonly [number, number, number, number];
    const pixel = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
    if (pixel === null) throw new Error("the browser draws no 2D canvas to read a colour with");
    const rgba = (colour: string): Colour => {
      pixel.clearRect(0, 0, 1, 1);
      pixel.fillStyle = "transparent";
      pixel.fillStyle = colour;
      pixel.fillRect(0, 0, 1, 1);
      const [red = 0, green = 0, blue = 0, alpha = 0] = pixel.getImageData(0, 0, 1, 1).data;
      return [red, green, blue, alpha / 255];
    };
    const over = ([red, green, blue, alpha]: Colour, under: Colour): Colour => [
      red * alpha + under[0] * (1 - alpha),
      green * alpha + under[1] * (1 - alpha),
      blue * alpha + under[2] * (1 - alpha),
      1,
    ];
    const probe = document.body.appendChild(document.createElement("div"));
    probe.style.backgroundColor = "Canvas";
    const canvas = rgba(getComputedStyle(probe).backgroundColor);
    probe.remove();
    const behind = (box: Element | null): Colour => {
      const layers: Colour[] = [];
      for (let at = box; at !== null; at = at.parentElement) {
        const layer = rgba(getComputedStyle(at).backgroundColor);
        if (layer[3] === 0) continue;
        layers.push(layer);
        if (layer[3] === 1) break;
      }
      return layers.reduceRight((under, layer) => over(layer, under), canvas);
    };
    const shows = (element: Element): number => {
      let opacity = 1;
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        opacity *= Number.parseFloat(getComputedStyle(at).opacity);
      }
      return opacity;
    };
    const luminance = ([red, green, blue]: Colour): number => {
      const linear = (channel: number) => {
        const value = channel / 255;
        return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
      };
      return 0.2126 * linear(red) + 0.7152 * linear(green) + 0.0722 * linear(blue);
    };
    const contrast = (one: Colour, other: Colour): number => {
      const [a, b] = [luminance(one), luminance(other)];
      return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
    };
    const standsOut = (glyph: Element): number => {
      const box = glyph.getBoundingClientRect();
      if (box.width === 0 || box.height === 0) return 1;
      let best = 1;
      for (const part of [glyph, ...glyph.querySelectorAll("*")]) {
        const look = getComputedStyle(part);
        if (look.display === "none" || look.visibility !== "visible") continue;
        const marks: { alpha: number; colour: string; under: Element | null }[] = [
          { alpha: 1, colour: look.backgroundColor, under: part.parentElement },
        ];
        if (part instanceof SVGGeometryElement) {
          if (look.fill !== "none") {
            marks.push({
              alpha: Number.parseFloat(look.fillOpacity),
              colour: look.fill,
              under: part,
            });
          }
          if (look.stroke !== "none" && Number.parseFloat(look.strokeWidth) > 0) {
            marks.push({
              alpha: Number.parseFloat(look.strokeOpacity),
              colour: look.stroke,
              under: part,
            });
          }
        }
        const seen = shows(part);
        for (const mark of marks) {
          const [red, green, blue, alpha] = rgba(mark.colour);
          const under = behind(mark.under);
          const painted = over([red, green, blue, alpha * mark.alpha * seen], under);
          best = Math.max(best, contrast(painted, under));
        }
      }
      return best;
    };
    return [...document.querySelectorAll(`${selectors.issuePage} ${selectors.nodeRow}`)].map(
      (row) => ({
        id: row.getAttribute("data-node-id"),
        shapes: [...row.querySelectorAll(selectors.nodeGlyph)].map((glyph) => ({
          contrast: standsOut(glyph),
          token: glyph.getAttribute("data-glyph") ?? "",
        })),
      })
    );
  }, SELECTORS);
}

export function caretInNode(page: Page): Promise<boolean> {
  return page.evaluate((selectors) => {
    const editable = document.activeElement?.closest('[contenteditable="true"]') ?? null;
    return editable !== null && editable.closest(selectors.nodeRow) !== null;
  }, SELECTORS);
}

export function caretInRowBlock(page: Page, blockId: string): Promise<boolean> {
  return page.evaluate(
    ({ block, selectors }) => {
      const editable = document.activeElement?.closest('[contenteditable="true"]') ?? null;
      if (editable === null || editable.closest(selectors.nodeRow) === null) return false;
      const anchor = window.getSelection()?.anchorNode ?? null;
      const drawn = editable.querySelector(`[data-block-id="${block}"]`);
      return anchor !== null && drawn?.contains(anchor) === true;
    },
    { block: cssValue(blockId), selectors: SELECTORS }
  );
}

export function treeActiveDescendant(page: Page): Promise<string | null> {
  return page.evaluate((selectors) => {
    const drawn = document.querySelector(`${selectors.issuePage} ${selectors.tree}`);
    const named = drawn?.getAttribute("aria-activedescendant") ?? null;
    if (named === null) return null;
    return (
      document.getElementById(named)?.closest(selectors.nodeRow)?.getAttribute("data-node-id") ??
      null
    );
  }, SELECTORS);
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

export function tooltipTexts(page: Page): Promise<string[]> {
  return page.evaluate(
    (selectors) =>
      [...document.querySelectorAll(`${selectors.issuePage} [title]`)].map(
        (element) => element.getAttribute("title") ?? ""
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

export async function standInFootBox(page: Page, height: number): Promise<() => Promise<void>> {
  const drawn = await page.evaluate(
    ({ footHeight, height, stage }) => {
      const column = document.querySelector(stage);
      if (column === null) return false;
      const box = document.createElement("div");
      box.setAttribute("data-foot-stand-in", "");
      box.style.cssText = `position: sticky; bottom: 0; flex: none; height: ${height}px;`;
      column.append(box);
      document.documentElement.style.setProperty(footHeight, `${height}px`);
      return true;
    },
    { footHeight: FOOT_HEIGHT_PROPERTY, height, stage: SELECTORS.stage }
  );
  expect(drawn, "the page draws no stage column to stand a box at the foot of").toBe(true);
  return async () => {
    await page.evaluate((footHeight) => {
      document.querySelector("[data-foot-stand-in]")?.remove();
      document.documentElement.style.removeProperty(footHeight);
    }, FOOT_HEIGHT_PROPERTY);
  };
}

export async function standInControlBelow(page: Page): Promise<{
  readonly control: Locator;
  readonly presses: () => Promise<number>;
  readonly remove: () => Promise<void>;
}> {
  const drawn = await page.evaluate((stage) => {
    const column = document.querySelector(stage);
    if (column === null) return false;
    const box = document.createElement("div");
    box.setAttribute("data-control-stand-in", "");
    box.style.cssText = "flex: none; padding-bottom: 100vh;";
    const control = document.createElement("button");
    control.type = "button";
    control.textContent = "A control under the outline";
    control.dataset.presses = "0";
    control.addEventListener("click", () => {
      control.dataset.presses = String(Number(control.dataset.presses) + 1);
    });
    box.append(control);
    column.append(box);
    return true;
  }, SELECTORS.stage);
  expect(drawn, "the page draws no stage column to stand a control under the outline in").toBe(
    true
  );
  const control = page.locator("[data-control-stand-in] button");
  return {
    control,
    presses: async () => Number(await control.getAttribute("data-presses")),
    remove: async () => {
      await page.evaluate(() => document.querySelector("[data-control-stand-in]")?.remove());
    },
  };
}

const BRANCHES_OPENED_AT_MOST = 200;

export async function openEveryDeeperBranch(page: Page): Promise<void> {
  const controls = branchMoreRows(page).getByRole("button");
  for (let pressed = 0; pressed < BRANCHES_OPENED_AT_MOST; pressed += 1) {
    const first = controls.first();
    // The first count reads the tree as its caller waited for it, and each press draws the
    // branch it opens before its click resolves, so none left is every deeper branch open.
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
  // The wait above drew the row, which draws one shape or the other with it by one media query
  // and its negation, so one count says which shape this width draws.
  if ((await toggle.count()) > 0) {
    // Its `aria-pressed` is drawn with it, from the address the page is on, so it says whether
    // its view is on now: a press on one already on would turn it off.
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
  // The wait above drew the row, which draws one shape or the other with it by one media query
  // and its negation, so one count says which shape this width draws. The one control is read
  // by its own shape, since a view with no signal names it by the view's name alone, as a
  // toggle is named.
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

export async function expectFallbackLine(
  page: Page,
  words: { readonly heading: string; readonly line: string },
  view: Locator,
  what: string
): Promise<Locator> {
  const named = { exact: true, name: words.heading } as const;
  const heading = issuePage(page).getByRole("heading", named);
  await expect(heading, `${what} draws no "${words.heading}" in the view's place`).toBeVisible();
  await expect(
    issuePage(page)
      .locator("section")
      .filter({ has: page.getByRole("heading", named) })
      .locator("p"),
    `${what} draws another line under "${words.heading}"`
  ).toHaveText(words.line);
  await expect(
    heading,
    `${what} leaves the focus off "${words.heading}", on the page's body or elsewhere`
  ).toBeFocused();
  await expect(view, `${what} draws the view beside the line`).toHaveCount(0);
  return heading;
}
