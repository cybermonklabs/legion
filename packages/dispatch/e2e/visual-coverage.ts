/** Coverage, independence and granularity checks for the visual review (`e2e/visual.e2e.ts`):
 *
 *  - C1 (`findUncovered`, `uncoveredParts`, `findForbiddenSections`, `forbiddenSections`,
 *    `findPresentUnshotParts`, `outOfOrder`, `sectionOrderOutOfOrder`): checks before each
 *    scheme's shots that no unshot part is rendered, that no listed section resolves to `<body>`,
 *    `<main>`, `[data-testid="app-shell"]` or an ancestor of `<main>`, that every rendered
 *    visible painted part of the page lies inside a covered section, shell element or mask, and
 *    on `settings` that listed sections match the page's top-to-bottom order.
 *  - C2 (`findResizedNeighbours`, `resizedNeighbours`): grows each listed section by 40 px in
 *    height (`margin-bottom`) and width (`margin-right`) and verifies no other section's box
 *    changes size and every section returns to its starting size.
 *  - C3 (`topLevelParts`, `sectionTopLevelParts`, `checkSectionGranularity`): lists top-level
 *    visible parts inside each section (recursively unwrapping a part that wraps two or more
 *    parts) and fails when a section holds two or more without a `whole` reason.
 *
 *  In-page execution pattern (matching `e2e/layout-measure.ts`): `coverageRuntime` is a single
 *  self-contained function that closes over nothing and declares every DOM-walk helper inside
 *  itself. At module load it returns those exact pure functions for `e2e/__tests__/visual-coverage.test.ts`;
 *  at runtime the Playwright wrappers pass `coverageRuntime` directly to `page.evaluate` with
 *  resolved `ElementHandle`s in the argument object, so the browser executes the exact same code
 *  the unit tests exercise, with no duplicate copy, no `eval`, and no DOM attribute written.
 *
 *  Like `e2e/visual.e2e.ts` and `e2e/visual-sections.ts`, this module runs inside the visual
 *  container where no `psql` binary exists, so it imports nothing that reaches `./psql`. */
import type { ElementHandle, Locator, Page } from "@playwright/test";

import { nextFrames } from "./frames";
import type { ShotSection, UnshotPart } from "./visual-sections";

/** Minimal bounding box shape satisfied by both `DOMRect` and plain test fixtures. */
export interface CoverageBox {
  readonly width: number;
  readonly height: number;
  readonly x?: number;
  readonly y?: number;
}

/** Minimal computed style shape satisfied by both `CSSStyleDeclaration` and plain test fixtures. */
export interface CoverageStyle {
  readonly display: string;
  readonly visibility: string;
  readonly opacity: string;
  readonly clip: string;
  readonly clipPath: string;
  readonly backgroundColor: string;
  readonly backgroundImage: string;
  readonly borderTopStyle: string;
  readonly borderRightStyle: string;
  readonly borderBottomStyle: string;
  readonly borderLeftStyle: string;
  readonly borderTopWidth: string;
  readonly borderRightWidth: string;
  readonly borderBottomWidth: string;
  readonly borderLeftWidth: string;
  readonly borderTopColor: string;
  readonly borderRightColor: string;
  readonly borderBottomColor: string;
  readonly borderLeftColor: string;
}

/** Minimal text-node shape satisfied by DOM `Text` nodes and plain test fixtures. */
export interface CoverageTextNode {
  readonly nodeType: 3;
  readonly textContent: string | null;
}

/** Minimal element shape satisfied by DOM `Element` nodes and plain test fixtures. */
export interface CoverageNode {
  readonly nodeType?: 1;
  readonly tagName: string;
  readonly children: ArrayLike<CoverageNode>;
  readonly childNodes: ArrayLike<CoverageNode | CoverageTextNode>;
  readonly textContent: string | null;
  readonly getAttribute: (name: string) => string | null;
}

export interface NamedNode {
  readonly id: string;
  readonly el: CoverageNode;
}

export interface PresentUnshotPart {
  readonly id: string;
  readonly owner: string;
  readonly reason: string;
  readonly count: number;
}

export type MarginAxis = "margin-bottom" | "margin-right";

export interface SectionSize {
  readonly width: number;
  readonly height: number;
}

export interface MarginMeasurement {
  readonly before: Readonly<Record<string, SectionSize>>;
  readonly during: Readonly<Record<string, SectionSize>>;
  readonly after: Readonly<Record<string, SectionSize>>;
}

export interface ResizedNeighbour {
  readonly grown: string;
  readonly axis: MarginAxis;
  readonly neighbour: string;
  readonly phase: "during" | "after";
  readonly before: SectionSize;
  readonly measured: SectionSize;
}

interface CoverageHelpers {
  readonly describeNode: (el: CoverageNode) => string;
  readonly isRenderedVisible: (box: CoverageBox, style: CoverageStyle) => boolean;
  readonly findUncovered: (
    root: CoverageNode,
    covered: ReadonlySet<CoverageNode>,
    boxOf: (node: CoverageNode) => CoverageBox,
    styleOf: (node: CoverageNode) => CoverageStyle
  ) => string[];
  readonly topLevelParts: (
    root: CoverageNode,
    isVisible: (node: CoverageNode) => boolean
  ) => string[];
  readonly findForbiddenSections: (
    body: CoverageNode,
    main: CoverageNode | null,
    sections: readonly NamedNode[]
  ) => string[];
}

type CoverageOp =
  | { readonly kind: "uncovered"; readonly covered: Element[] }
  | { readonly kind: "parts"; readonly section: Element }
  | {
      readonly kind: "forbidden";
      readonly sections: { readonly id: string; readonly el: Element }[];
    };

function coverageRuntime(): CoverageHelpers;
function coverageRuntime(op: CoverageOp): string[];
function coverageRuntime(op?: CoverageOp): CoverageHelpers | string[] {
  const REPLACED_OR_CONTROL_TAGS: Record<string, true> = {
    BUTTON: true,
    CANVAS: true,
    IFRAME: true,
    IMG: true,
    INPUT: true,
    METER: true,
    PICTURE: true,
    PROGRESS: true,
    SELECT: true,
    SVG: true,
    TEXTAREA: true,
    VIDEO: true,
  };

  const PART_TAGS: Record<string, true> = {
    ARTICLE: true,
    ASIDE: true,
    FIELDSET: true,
    FORM: true,
    NAV: true,
    OL: true,
    SECTION: true,
    TABLE: true,
    UL: true,
  };

  const PART_ROLES: Record<string, true> = {
    article: true,
    form: true,
    grid: true,
    group: true,
    list: true,
    navigation: true,
    region: true,
    table: true,
  };

  const isClippedEmpty = (clip: string, clipPath: string): boolean => {
    const trimmedClip = clip.trim();
    if (
      /^rect\(\s*0(?:px)?\s*,?\s*0(?:px)?\s*,?\s*0(?:px)?\s*,?\s*0(?:px)?\s*\)$/i.test(trimmedClip)
    ) {
      return true;
    }
    const trimmedPath = clipPath.trim();
    if (/^inset\(\s*(?:50|100)%/i.test(trimmedPath)) {
      return true;
    }
    return false;
  };

  /** Rendered visibility only: box > 1 px each way, not `display: none`, not `visibility: hidden`,
   *  `opacity > 0`, and not clipped to an empty box. `aria-hidden` is never treated as hidden. */
  const isRenderedVisible = (box: CoverageBox, style: CoverageStyle): boolean => {
    if (box.width <= 1 || box.height <= 1) return false;
    if (style.display === "none") return false;
    if (style.visibility === "hidden" || style.visibility === "collapse") return false;
    const opacity = Number.parseFloat(style.opacity);
    if (!Number.isNaN(opacity) && opacity <= 0) return false;
    if (isClippedEmpty(style.clip, style.clipPath)) return false;
    return true;
  };

  const isTransparentColor = (value: string): boolean => {
    const normalized = value.trim().toLowerCase();
    if (normalized === "" || normalized === "transparent") return true;
    const rgba = /^rgba\(\s*[\d.]+\s*,\s*[\d.]+\s*,\s*[\d.]+\s*,\s*([\d.]+)\s*\)$/.exec(normalized);
    if (rgba !== null && Number.parseFloat(rgba[1] ?? "1") === 0) return true;
    const modern = /^rgba?\([^/]+\/\s*([\d.]+)(%?)\s*\)$/.exec(normalized);
    if (modern !== null && Number.parseFloat(modern[1] ?? "1") === 0) return true;
    return false;
  };

  const hasVisibleBackground = (style: CoverageStyle): boolean => {
    const image = style.backgroundImage.trim().toLowerCase();
    if (image !== "" && image !== "none") return true;
    return !isTransparentColor(style.backgroundColor);
  };

  const hasVisibleBorderSide = (
    sideStyle: string,
    sideWidth: string,
    sideColor: string
  ): boolean => {
    const s = sideStyle.trim().toLowerCase();
    if (s === "" || s === "none" || s === "hidden") return false;
    const w = Number.parseFloat(sideWidth);
    if (Number.isNaN(w) || w <= 0) return false;
    return !isTransparentColor(sideColor);
  };

  const hasVisibleBorder = (style: CoverageStyle): boolean =>
    hasVisibleBorderSide(style.borderTopStyle, style.borderTopWidth, style.borderTopColor) ||
    hasVisibleBorderSide(style.borderRightStyle, style.borderRightWidth, style.borderRightColor) ||
    hasVisibleBorderSide(
      style.borderBottomStyle,
      style.borderBottomWidth,
      style.borderBottomColor
    ) ||
    hasVisibleBorderSide(style.borderLeftStyle, style.borderLeftWidth, style.borderLeftColor);

  const nonBlankDirectTexts = (el: CoverageNode): string[] => {
    const texts: string[] = [];
    for (let i = 0; i < el.childNodes.length; i++) {
      const child = el.childNodes[i];
      if (child === undefined || child.nodeType !== 3) continue;
      const trimmed = (child.textContent ?? "").replace(/\s+/g, " ").trim();
      if (trimmed !== "") texts.push(trimmed);
    }
    return texts;
  };

  const collapsedText = (el: CoverageNode): string =>
    (el.textContent ?? "").replace(/\s+/g, " ").trim();

  const resolveLabelledBy = (ids: string): string => {
    if (typeof document === "undefined") return "";
    const parts: string[] = [];
    for (const id of ids.trim().split(/\s+/)) {
      if (id === "") continue;
      const target = document.getElementById(id);
      const text = (target?.textContent ?? "").replace(/\s+/g, " ").trim();
      if (text !== "") parts.push(text);
    }
    return parts.join(" ");
  };

  const accessibleNameOf = (el: CoverageNode): string => {
    // Synchronous DOM attribute read inside coverageRuntime over a settled page or plain test fixture.
    const ariaLabel = (el.getAttribute("aria-label") ?? "").replace(/\s+/g, " ").trim();
    if (ariaLabel !== "") return ariaLabel;
    // Synchronous DOM attribute read inside coverageRuntime over a settled page or plain test fixture.
    const labelledBy = (el.getAttribute("aria-labelledby") ?? "").trim();
    if (labelledBy !== "") {
      const resolved = resolveLabelledBy(labelledBy);
      if (resolved !== "") return resolved;
    }
    const tag = el.tagName.toUpperCase();
    if (tag === "IMG") {
      // Synchronous DOM attribute read inside coverageRuntime over a settled page or plain test fixture.
      const alt = (el.getAttribute("alt") ?? "").replace(/\s+/g, " ").trim();
      if (alt !== "") return alt;
    }
    if (tag === "FIELDSET") {
      for (let i = 0; i < el.children.length; i++) {
        const child = el.children[i];
        if (child !== undefined && child.tagName.toUpperCase() === "LEGEND") {
          const legend = collapsedText(child);
          if (legend !== "") return legend;
        }
      }
    }
    if (
      tag === "BUTTON" ||
      tag === "A" ||
      tag === "H1" ||
      tag === "H2" ||
      tag === "H3" ||
      tag === "H4" ||
      tag === "H5" ||
      tag === "H6"
    ) {
      return collapsedText(el).slice(0, 60);
    }
    return "";
  };

  const roleOf = (el: CoverageNode, hasName: boolean): string => {
    // Synchronous DOM attribute read inside coverageRuntime over a settled page or plain test fixture.
    const explicit = (el.getAttribute("role") ?? "").trim().toLowerCase();
    if (explicit !== "") return explicit;
    const tag = el.tagName.toUpperCase();
    switch (tag) {
      case "NAV":
        return "navigation";
      case "ASIDE":
        return "complementary";
      case "ARTICLE":
        return "article";
      case "MAIN":
        return "main";
      case "TABLE":
        return "table";
      case "UL":
      case "OL":
        return "list";
      case "BUTTON":
        return "button";
      case "HEADER":
        return "banner";
      case "FOOTER":
        return "contentinfo";
      case "IMG":
        return "img";
      case "H1":
      case "H2":
      case "H3":
      case "H4":
      case "H5":
      case "H6":
        return "heading";
      case "A":
        // Synchronous DOM attribute read inside coverageRuntime over a settled page or plain test fixture.
        return el.getAttribute("href") !== null ? "link" : "";
      case "SECTION":
        return hasName ? "region" : "";
      case "FORM":
        return hasName ? "form" : "";
      case "FIELDSET":
        return "group";
      default:
        return "";
    }
  };

  /** Names an element by its role and accessible name, else its `data-testid`, else its tag and
   *  first words (rule (c)). */
  const describeNode = (el: CoverageNode): string => {
    const name = accessibleNameOf(el);
    const role = roleOf(el, name !== "");
    if (role !== "" && name !== "") return `${role} "${name}"`;
    // Synchronous DOM attribute read inside coverageRuntime over a settled page or plain test fixture.
    const testId = (el.getAttribute("data-testid") ?? "").trim();
    if (testId !== "") return `[data-testid="${testId}"]`;
    const tag = el.tagName.toLowerCase();
    const words = collapsedText(el).slice(0, 60);
    return words === "" ? tag : `${tag} "${words}"`;
  };

  const findUncovered = (
    root: CoverageNode,
    covered: ReadonlySet<CoverageNode>,
    boxOf: (node: CoverageNode) => CoverageBox,
    styleOf: (node: CoverageNode) => CoverageStyle
  ): string[] => {
    if (covered.has(root)) return [];

    // Precompute which nodes hold at least one covered descendant so frame detection is O(n).
    const holdsCovered = new Set<CoverageNode>();
    const markCoveredSubtrees = (node: CoverageNode): boolean => {
      if (covered.has(node)) return true;
      let any = false;
      for (let i = 0; i < node.children.length; i++) {
        const child = node.children[i];
        if (child !== undefined && markCoveredSubtrees(child)) any = true;
      }
      if (any) holdsCovered.add(node);
      return any;
    };
    markCoveredSubtrees(root);

    const paintsItself = (node: CoverageNode, style: CoverageStyle): boolean => {
      if (nonBlankDirectTexts(node).length > 0) return true;
      if (Object.hasOwn(REPLACED_OR_CONTROL_TAGS, node.tagName.toUpperCase())) return true;
      if (hasVisibleBackground(style) || hasVisibleBorder(style)) return true;
      return false;
    };

    const subtreePaints = (node: CoverageNode): boolean => {
      const style = styleOf(node);
      if (style.display === "none") return false;
      const opacity = Number.parseFloat(style.opacity);
      if (!Number.isNaN(opacity) && opacity <= 0) return false;
      if (isClippedEmpty(style.clip, style.clipPath)) return false;
      if (isRenderedVisible(boxOf(node), style) && paintsItself(node, style)) return true;
      for (let i = 0; i < node.children.length; i++) {
        const child = node.children[i];
        if (child !== undefined && subtreePaints(child)) return true;
      }
      return false;
    };

    const reportDirectFrameTexts = (
      node: CoverageNode,
      style: CoverageStyle,
      out: string[]
    ): void => {
      if (style.display === "none") return;
      if (style.visibility === "hidden" || style.visibility === "collapse") return;
      const opacity = Number.parseFloat(style.opacity);
      if (!Number.isNaN(opacity) && opacity <= 0) return;
      if (isClippedEmpty(style.clip, style.clipPath)) return;
      for (const text of nonBlankDirectTexts(node)) {
        out.push(`${describeNode(node)} text "${text.slice(0, 60)}"`);
      }
    };

    const uncovered: string[] = [];

    const walk = (node: CoverageNode, isRoot: boolean): void => {
      if (covered.has(node)) return;
      const style = styleOf(node);
      if (style.display === "none") return;
      const opacity = Number.parseFloat(style.opacity);
      if (!Number.isNaN(opacity) && opacity <= 0) return;
      if (isClippedEmpty(style.clip, style.clipPath)) return;

      if (isRoot || holdsCovered.has(node)) {
        // Frame: its own background and border are not reported, but non-blank direct text is,
        // and the walk descends into each child element.
        reportDirectFrameTexts(node, style, uncovered);
        for (let i = 0; i < node.children.length; i++) {
          const child = node.children[i];
          if (child !== undefined) walk(child, false);
        }
        return;
      }

      // Holds no covered element.
      if (isRenderedVisible(boxOf(node), style)) {
        if (subtreePaints(node)) {
          uncovered.push(describeNode(node));
        }
        // Reported once and without going into it (or nothing visible in it paints).
        return;
      }

      // Not itself visible (for example `display: contents` or <= 1 px box): neither reported nor
      // skipped; descend so a painted child of a boxless wrapper is reported.
      for (let i = 0; i < node.children.length; i++) {
        const child = node.children[i];
        if (child !== undefined) walk(child, false);
      }
    };

    walk(root, true);
    return uncovered;
  };

  const isPartElement = (el: CoverageNode): boolean => {
    if (Object.hasOwn(PART_TAGS, el.tagName.toUpperCase())) return true;
    const role = (el.getAttribute("role") ?? "").trim().toLowerCase();
    return Object.hasOwn(PART_ROLES, role);
  };

  const LIST_OR_TABLE_TAGS: Record<string, true> = {
    OL: true,
    TABLE: true,
    UL: true,
  };

  const LIST_OR_TABLE_ROLES: Record<string, true> = {
    grid: true,
    list: true,
    table: true,
  };

  const isListOrTableElement = (el: CoverageNode): boolean => {
    if (Object.hasOwn(LIST_OR_TABLE_TAGS, el.tagName.toUpperCase())) return true;
    const role = (el.getAttribute("role") ?? "").trim().toLowerCase();
    return Object.hasOwn(LIST_OR_TABLE_ROLES, role);
  };
  const topLevelParts = (
    root: CoverageNode,
    isVisible: (node: CoverageNode) => boolean
  ): string[] => {
    const collect = (container: CoverageNode): CoverageNode[] => {
      const direct: CoverageNode[] = [];
      const visit = (node: CoverageNode): void => {
        for (let i = 0; i < node.children.length; i++) {
          const child = node.children[i];
          if (child === undefined) continue;
          if (isPartElement(child)) {
            if (isVisible(child)) {
              direct.push(child);
            }
          } else {
            visit(child);
          }
        }
      };
      visit(container);

      const unwrapped: CoverageNode[] = [];
      for (const part of direct) {
        if (isListOrTableElement(part)) {
          unwrapped.push(part);
          continue;
        }
        const inner = collect(part);
        if (inner.length >= 2) {
          unwrapped.push(...inner);
        } else {
          unwrapped.push(part);
        }
      }
      return unwrapped;
    };

    return collect(root).map((part) => describeNode(part));
  };

  const containsNode = (ancestor: CoverageNode, target: CoverageNode): boolean => {
    for (let i = 0; i < ancestor.children.length; i++) {
      const child = ancestor.children[i];
      if (child === undefined) continue;
      if (child === target || containsNode(child, target)) return true;
    }
    return false;
  };

  const findForbiddenSections = (
    body: CoverageNode,
    main: CoverageNode | null,
    sections: readonly NamedNode[]
  ): string[] => {
    const violations: string[] = [];
    for (const { id, el } of sections) {
      // Synchronous DOM attribute read inside coverageRuntime over a settled page or plain test fixture.
      const testId = el.getAttribute("data-testid");
      if (el === body) {
        violations.push(`${id}: resolves to <body>`);
      } else if (el.tagName.toUpperCase() === "MAIN" || (main !== null && el === main)) {
        violations.push(`${id}: resolves to <main>`);
      } else if (testId === "app-shell") {
        violations.push(`${id}: resolves to [data-testid="app-shell"]`);
      } else if (main !== null && containsNode(el, main)) {
        violations.push(`${id}: resolves to an ancestor of <main>`);
      }
    }
    return violations;
  };

  if (op === undefined) {
    return {
      describeNode,
      findForbiddenSections,
      findUncovered,
      isRenderedVisible,
      topLevelParts,
    };
  }

  const boxOf = (node: CoverageNode): CoverageBox =>
    (node as unknown as Element).getBoundingClientRect();
  const styleOf = (node: CoverageNode): CoverageStyle =>
    getComputedStyle(node as unknown as Element);

  if (op.kind === "uncovered") {
    return findUncovered(
      document.body as unknown as CoverageNode,
      new Set(op.covered as unknown as readonly CoverageNode[]),
      boxOf,
      styleOf
    );
  }
  if (op.kind === "parts") {
    return topLevelParts(op.section as unknown as CoverageNode, (node) =>
      isRenderedVisible(boxOf(node), styleOf(node))
    );
  }
  return findForbiddenSections(
    document.body as unknown as CoverageNode,
    document.querySelector("main") as unknown as CoverageNode | null,
    op.sections as unknown as readonly NamedNode[]
  );
}

const helpers = coverageRuntime();
// Non-overloaded reference to the exact same `coverageRuntime` function so Playwright's
// `page.evaluate` resolves its `PageFunction<Arg, string[]>` overload without wrapping or copying.
const runCoverageInPage: (op: CoverageOp) => string[] = coverageRuntime;

export const describeNode = helpers.describeNode;
export const isRenderedVisible = helpers.isRenderedVisible;
export const findUncovered = helpers.findUncovered;
export const topLevelParts = helpers.topLevelParts;
export const findForbiddenSections = helpers.findForbiddenSections;

/** Pure C1 order check: returns each id whose `y` sits above an earlier section's `y`. */
export function outOfOrder(ids: readonly string[], ys: readonly number[]): string[] {
  if (ids.length !== ys.length) {
    throw new Error(`outOfOrder: ids (${ids.length}) and ys (${ys.length}) differ in length`);
  }
  const wrong: string[] = [];
  let maxY = Number.NEGATIVE_INFINITY;
  for (let i = 0; i < ids.length; i++) {
    const id = ids[i];
    const y = ys[i];
    if (id === undefined || y === undefined) continue;
    if (y < maxY - 0.5) {
      wrong.push(id);
    } else if (y > maxY) {
      maxY = y;
    }
  }
  return wrong;
}

/** Pure C3 granularity check for one section: returns a failure message naming the section and
 *  every part when two or more top-level parts are found and the section carries no `whole`
 *  reason, else `null`. */
export function checkSectionGranularity(
  section: Pick<ShotSection, "id" | "whole">,
  parts: readonly string[]
): string | null {
  if (parts.length < 2) return null;
  if (section.whole !== undefined && section.whole.trim() !== "") return null;
  return `${section.id} holds ${parts.length} parts without a \`whole\` reason: ${parts.join(", ")}`;
}

/** Pure C2 independence check: probes each section with `margin-bottom` and `margin-right` via
 *  `measureAfterMargin` and returns every neighbour whose box size changed during the probe or
 *  failed to return to its original size afterward. */
export async function findResizedNeighbours(
  sections: readonly Pick<ShotSection, "id">[],
  measureAfterMargin: (
    sectionId: string,
    axis: MarginAxis
  ) => Promise<MarginMeasurement> | MarginMeasurement,
  tolerancePx = 0.5
): Promise<ResizedNeighbour[]> {
  if (sections.length <= 1) return [];
  const axes: readonly MarginAxis[] = ["margin-bottom", "margin-right"];
  const resized: ResizedNeighbour[] = [];
  for (const section of sections) {
    for (const axis of axes) {
      const { before, during, after } = await measureAfterMargin(section.id, axis);
      for (const other of sections) {
        if (other.id === section.id) continue;
        const start = before[other.id];
        const mid = during[other.id];
        const end = after[other.id];
        if (start === undefined || mid === undefined || end === undefined) {
          resized.push({
            axis,
            before: start ?? { height: Number.NaN, width: Number.NaN },
            grown: section.id,
            measured: mid ?? end ?? { height: Number.NaN, width: Number.NaN },
            neighbour: other.id,
            phase: mid === undefined ? "during" : "after",
          });
          continue;
        }
        if (
          Math.abs(mid.width - start.width) > tolerancePx ||
          Math.abs(mid.height - start.height) > tolerancePx
        ) {
          resized.push({
            axis,
            before: start,
            grown: section.id,
            measured: mid,
            neighbour: other.id,
            phase: "during",
          });
        }
        if (
          Math.abs(end.width - start.width) > tolerancePx ||
          Math.abs(end.height - start.height) > tolerancePx
        ) {
          resized.push({
            axis,
            before: start,
            grown: section.id,
            measured: end,
            neighbour: other.id,
            phase: "after",
          });
        }
      }
    }
  }
  return resized;
}

/** Pure C1 unshot-part absence check: counts matches for each unshot part's locator and returns
 *  every part that rendered one or more elements. Works against Playwright `Page` and plain-node
 *  adapters alike. */
export async function findPresentUnshotParts(
  page: Page,
  parts: readonly UnshotPart[]
): Promise<PresentUnshotPart[]> {
  const present: PresentUnshotPart[] = [];
  for (const part of parts) {
    // Called after waitForRouteSettled (and settledPageHeight on touch rows) to record any drawn unshot part.
    const count = await part.locate(page).count();
    if (count > 0) {
      present.push({
        count,
        id: part.id,
        owner: part.owner,
        reason: part.reason,
      });
    }
  }
  return present;
}

async function disposeHandles(handles: readonly ElementHandle[]): Promise<void> {
  await Promise.all(handles.map((handle) => handle.dispose().catch(() => undefined)));
}

/** Runs `findUncovered` inside `page`, passing every matched element of `covered` as an
 *  `ElementHandle` argument so no DOM attribute is written. */
export async function uncoveredParts(page: Page, covered: readonly Locator[]): Promise<string[]> {
  const nested = await Promise.all(covered.map((locator) => locator.elementHandles()));
  const handles = nested.flat() as ElementHandle<Element>[];
  try {
    return await page.evaluate(runCoverageInPage, { covered: handles, kind: "uncovered" as const });
  } finally {
    await disposeHandles(handles);
  }
}

/** Runs `findForbiddenSections` inside `page`, refusing any listed section that resolves to
 *  `<body>`, `<main>`, `[data-testid="app-shell"]` or an ancestor of `<main>`. */
export async function forbiddenSections(
  page: Page,
  sections: readonly ShotSection[]
): Promise<string[]> {
  const entries: { readonly id: string; readonly el: ElementHandle<Element> }[] = [];
  try {
    for (const section of sections) {
      // Called after waitForRouteSettled (and settledPageHeight on touch rows) to resolve each listed section handle once.
      const handles = (await section.locate(page).elementHandles()) as ElementHandle<Element>[];
      for (const handle of handles) {
        entries.push({ el: handle, id: section.id });
      }
    }
    return await page.evaluate(runCoverageInPage, {
      kind: "forbidden" as const,
      sections: entries,
    });
  } finally {
    await disposeHandles(entries.map((entry) => entry.el));
  }
}

/** Runs `topLevelParts` inside `page` for each listed section and returns each section that holds
 *  two or more top-level parts without a `whole` reason. */
export async function multiPartSections(
  page: Page,
  sections: readonly ShotSection[]
): Promise<string[]> {
  const violations: string[] = [];
  for (const section of sections) {
    const handles = (await section.locate(page).elementHandles()) as ElementHandle<Element>[];
    try {
      const handle = handles[0];
      if (handle === undefined) continue;
      const parts = await page.evaluate(runCoverageInPage, {
        kind: "parts" as const,
        section: handle,
      });
      const problem = checkSectionGranularity(section, parts);
      if (problem !== null) violations.push(problem);
    } finally {
      await disposeHandles(handles);
    }
  }
  return violations;
}

/** Reads each section's top `y` coordinate in `page` and returns every id that `sections` lists
 *  out of top-to-bottom order. */
export async function sectionOrderOutOfOrder(
  page: Page,
  sections: readonly ShotSection[]
): Promise<string[]> {
  const ids: string[] = [];
  const ys: number[] = [];
  for (const section of sections) {
    // Called after waitForRouteSettled on Settings to read each listed section box in its settled layout.
    const box = await section.locate(page).boundingBox();
    if (box === null) continue;
    ids.push(section.id);
    ys.push(box.y);
  }
  return outOfOrder(ids, ys);
}

/** Runs C2 (`findResizedNeighbours`) inside `page`, growing each listed section by 40 px along
 *  `margin-bottom` and `margin-right` via inline style and waiting `nextFrames` after each
 *  mutation and restore. */
export async function resizedNeighbours(
  page: Page,
  sections: readonly ShotSection[]
): Promise<ResizedNeighbour[]> {
  if (sections.length <= 1) return [];
  const resolved: { readonly id: string; readonly handle: ElementHandle<HTMLElement> }[] = [];
  try {
    for (const section of sections) {
      const handles = (await section.locate(page).elementHandles()) as ElementHandle<HTMLElement>[];
      const handle = handles[0];
      await disposeHandles(handles.slice(1));
      if (handle !== undefined) {
        resolved.push({ handle, id: section.id });
      }
    }
    const handleById = new Map(resolved.map((entry) => [entry.id, entry.handle]));
    const readSizes = async (): Promise<Record<string, SectionSize>> =>
      page.evaluate(
        (entries) => {
          const sizes: Record<string, { width: number; height: number }> = {};
          for (const entry of entries) {
            const rect = entry.el.getBoundingClientRect();
            sizes[entry.id] = { height: rect.height, width: rect.width };
          }
          return sizes;
        },
        resolved.map((entry) => ({ el: entry.handle, id: entry.id }))
      );

    return await findResizedNeighbours(
      resolved.map((entry) => ({ id: entry.id })),
      async (sectionId, axis) => {
        const target = handleById.get(sectionId);
        if (target === undefined) {
          const sizes = await readSizes();
          return { after: sizes, before: sizes, during: sizes };
        }
        const before = await readSizes();
        const saved = await target.evaluate((el, prop) => {
          const value = el.style.getPropertyValue(prop);
          const priority = el.style.getPropertyPriority(prop);
          el.style.setProperty(prop, "40px");
          return { priority, value };
        }, axis);
        let during: Record<string, SectionSize>;
        try {
          await nextFrames(page);
          during = await readSizes();
        } finally {
          await target.evaluate(
            (el, restore) => {
              if (restore.value === "") {
                el.style.removeProperty(restore.prop);
              } else {
                el.style.setProperty(restore.prop, restore.value, restore.priority);
              }
            },
            { priority: saved.priority, prop: axis, value: saved.value }
          );
        }
        await nextFrames(page);
        const after = await readSizes();
        return { after, before, during };
      }
    );
  } finally {
    await disposeHandles(resolved.map((entry) => entry.handle));
  }
}
