/**
 * The design language's audits (INFRA-6758 spec R4; the design's Part 3, 15.1, and Part 5,
 * 22.3), as functions a row calls on the parts of a page its pull request changes. Each reads
 * every drawn element under `roots`, a CSS selector of those parts, and answers one line for each
 * element off the rule, naming the element and the value it breaks the rule with:
 *
 * - `controls`: each control is the one control height for the window's width, 28 px from 768 px
 *   up and 36 px below, and a checkbox or a radio is 16 by 16 px.
 * - `presses`: with a coarse pointer, a press anywhere on the 44 by 44 px square centred on a
 *   design control (`ds-control`) lands on that control or on another control.
 * - `spacing`: each padding, margin and gap is a step of the spacing scale.
 * - `type`: each text size is one of the design language's three, and no word is in capitals.
 * - `icons`: each icon is 16 by 16 px.
 * - `overflow`: no box's content runs past its own box.
 * - `glued`: no two words of two elements are drawn with no space between them.
 * - `dots`: no line starts or ends with a middle dot.
 *
 * An audit that finds no drawn element under `roots` answers that it read nothing, never an
 * empty list: a clean reading of nothing is no pass (`e2e/design-audits.stub.e2e.ts` holds each
 * audit to its own seeded fault).
 */
import { expect, type Page } from "@playwright/test";

/** The spacing scale: every gap, padding and margin is one of these, in px. */
export const SPACING_SCALE: readonly number[] = [0, 4, 8, 12, 16, 24, 32];

/** The design language's three text sizes. */
export const TYPE_SIZES: readonly string[] = ["12px", "14px", "20px"];

/** The one icon size, and the size of a checkbox's or a radio's mark, in px. */
export const ICON_SIZE = 16;

/** The least press square of a design control with a coarse pointer, in px (WCAG 2.2, 2.5.5). */
export const PRESS_SQUARE = 44;

/** The design language's control height for a window `width` px wide. */
export function controlHeight(width: number): number {
  return width < 768 ? 36 : 28;
}

export type DesignAudit =
  | "controls"
  | "dots"
  | "glued"
  | "icons"
  | "overflow"
  | "presses"
  | "spacing"
  | "type";

/** Every audit, in the order a row reads them. `presses` reads only with a coarse pointer. */
export const DESIGN_AUDITS: readonly DesignAudit[] = [
  "controls",
  "presses",
  "spacing",
  "type",
  "icons",
  "overflow",
  "glued",
  "dots",
];

/** What a control is, to the `controls` and `presses` audits. A link inside running text is
 *  words, not a control, and stands apart (`inline` below). */
const CONTROLS = [
  "button",
  "a[href]",
  "select",
  "textarea",
  'input:not([type="hidden"])',
  '[role="button"]',
  '[role="checkbox"]',
  '[role="combobox"]',
  '[role="menuitem"]',
  '[role="option"]',
  '[role="switch"]',
  '[role="tab"]',
].join(", ");

/** What `audit` finds off the design language under `roots`: one line for each element, and the
 *  same line found more than once says how many times. */
export async function designFindings(
  page: Page,
  roots: string,
  audit: DesignAudit
): Promise<string[]> {
  return page.evaluate(
    ({ audit, controls, iconSize, pressSquare, roots, scale, sizes }) => {
      const counts = new Map<string, number>();
      const report = (line: string) => counts.set(line, (counts.get(line) ?? 0) + 1);

      // What a screen reader alone reads stands in a 1 px box that clips it (`sr-only`): it is in
      // the page but draws nothing, and nor does anything inside it.
      const clipped = (element: Element | null): boolean => {
        for (let at = element; at !== null; at = at.parentElement) {
          const box = at.getBoundingClientRect();
          if (box.width <= 1 && box.height <= 1 && getComputedStyle(at).overflow !== "visible") {
            return true;
          }
        }
        return false;
      };
      const drawn = (element: Element) =>
        element.getClientRects().length > 0 &&
        getComputedStyle(element).visibility === "visible" &&
        !clipped(element);
      // An element as a failure names it: its tag, its first data, role or label attribute, its
      // first words.
      const nameOf = (element: Element) => {
        const mark = [...element.attributes]
          .filter(({ name }) => /^(data-|role$|aria-label$)/u.test(name))
          .slice(0, 1)
          .map(({ name, value }) => `[${name}${value === "" ? "" : `="${value.slice(0, 32)}"`}]`)
          .join("");
        const words = (element.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 32);
        return `<${element.tagName.toLowerCase()}${mark}>${words === "" ? "" : ` "${words}"`}`;
      };

      const tops = [...document.querySelectorAll(roots)].filter(drawn);
      if (tops.length === 0) return [`nothing read: no drawn element matches ${roots}`];
      const elements = new Set<Element>();
      for (const top of tops) {
        elements.add(top);
        for (const inside of top.querySelectorAll("*")) {
          if (inside.closest("svg") === null || inside instanceof SVGSVGElement) {
            elements.add(inside);
          }
        }
      }
      const width = window.innerWidth;
      const height = width < 768 ? 36 : 28;
      // A link inside running text is words, not a control.
      const inline = (element: Element) =>
        element.matches("a") && getComputedStyle(element).display === "inline";
      // A field inside a design control's label: the label is the control, and its height.
      const labelled = (element: Element) =>
        element.matches("input, select, textarea") &&
        element.parentElement?.matches("label.ds-control") === true;
      const markInput = (element: Element) =>
        element instanceof HTMLInputElement && ["checkbox", "radio"].includes(element.type);

      if (audit === "controls") {
        for (const element of elements) {
          if (!element.matches(controls) || !drawn(element)) continue;
          if (inline(element) || labelled(element)) continue;
          const box = element.getBoundingClientRect();
          if (markInput(element)) {
            if (Math.round(box.width) !== iconSize || Math.round(box.height) !== iconSize) {
              report(
                `${nameOf(element)}: ${Math.round(box.width)} by ${Math.round(box.height)} px`
              );
            }
          } else if (Math.round(box.height) !== height) {
            report(`${nameOf(element)}: ${Math.round(box.height)} px, not ${height} px`);
          }
        }
      }

      if (audit === "presses" && !matchMedia("(any-pointer: coarse)").matches) {
        return ["nothing read: the window has no coarse pointer, so no press square stands"];
      }

      if (audit === "presses") {
        const pressed = [...elements].filter(
          (element) => element.matches(".ds-control") && drawn(element)
        );
        if (pressed.length === 0) return [`nothing read: no drawn design control under ${roots}`];
        for (const element of pressed) {
          const box = element.getBoundingClientRect();
          const across = Math.max(box.width, pressSquare);
          const down = Math.max(box.height, pressSquare);
          const left = box.left + box.width / 2 - across / 2;
          const top = box.top + box.height / 2 - down / 2;
          const points = [
            [left + 1, top + 1],
            [left + across / 2, top + 1],
            [left + across - 1, top + 1],
            [left + 1, top + down / 2],
            [left + across - 1, top + down / 2],
            [left + 1, top + down - 1],
            [left + across / 2, top + down - 1],
            [left + across - 1, top + down - 1],
          ];
          // A press on the control, or inside it (its `::after` square is its own), lands on it;
          // one on another control is that control's. Anything else misses.
          const missed = points.filter(([x = 0, y = 0]) => {
            if (x < 0 || y < 0 || x >= window.innerWidth || y >= window.innerHeight) return false;
            const hit = document.elementFromPoint(x, y);
            if (hit === null) return true;
            if (element.contains(hit)) return false;
            return hit.closest(controls) === null;
          });
          if (missed.length > 0) {
            report(
              `${nameOf(element)}: ${missed.length} of 8 presses on its ${pressSquare} px square miss it`
            );
          }
        }
      }

      if (audit === "spacing") {
        const properties = [
          ["paddingTop", ""],
          ["paddingRight", ""],
          ["paddingBottom", ""],
          ["paddingLeft", ""],
          ["marginTop", "t"],
          ["marginRight", "r"],
          ["marginBottom", "b"],
          ["marginLeft", "l"],
          ["columnGap", ""],
          ["rowGap", ""],
        ] as const;
        for (const element of elements) {
          if (!drawn(element) || element instanceof SVGElement) continue;
          const style = getComputedStyle(element);
          for (const [property, side] of properties) {
            // A margin Tailwind sets to `auto` pushes the element to the line's end: its used
            // width is the room left, not a step of the scale.
            const auto =
              side !== "" &&
              (element.classList.contains(`m${side}-auto`) ||
                element.classList.contains(`m${side === "l" || side === "r" ? "x" : "y"}-auto`));
            const value = style[property];
            if (auto || value === "normal" || value === "auto") continue;
            const step = Math.abs(Math.round(Number.parseFloat(value)));
            if (!scale.includes(step)) report(`${nameOf(element)}: ${property} ${value}`);
          }
        }
      }

      if (audit === "type") {
        // Under a finger below 80 rem a field keeps the 16 px floor that keeps a phone's browser
        // from zooming into it as it takes the focus.
        const zoomFloor = matchMedia("(width < 80rem) and (any-pointer: coarse)").matches;
        for (const element of elements) {
          if (!drawn(element)) continue;
          if (element.matches("input, select, textarea")) {
            if (markInput(element)) continue;
            const { fontSize } = getComputedStyle(element);
            if (!sizes.includes(fontSize) && !(zoomFloor && fontSize === "16px")) {
              report(`${nameOf(element)}: font-size ${fontSize}`);
            }
            continue;
          }
          const text = [...element.childNodes].some(
            (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
          );
          if (!text) continue;
          const style = getComputedStyle(element);
          if (!sizes.includes(style.fontSize)) {
            report(`${nameOf(element)}: font-size ${style.fontSize}`);
          }
          if (style.textTransform === "uppercase") report(`${nameOf(element)}: drawn in capitals`);
        }
      }

      if (audit === "icons") {
        for (const element of elements) {
          if (!(element instanceof SVGSVGElement) || element.ownerSVGElement !== null) continue;
          if (!drawn(element)) continue;
          const box = element.getBoundingClientRect();
          const across = Math.round(box.width);
          const down = Math.round(box.height);
          if (across !== iconSize || down !== iconSize) {
            report(`${nameOf(element)}: ${across} by ${down} px`);
          }
        }
      }

      if (audit === "overflow") {
        for (const element of elements) {
          if (!drawn(element) || element instanceof SVGElement) continue;
          const style = getComputedStyle(element);
          // A box that scrolls, or one that cuts its words with an ellipsis, holds its content.
          if (style.overflowX !== "visible") continue;
          const over = element.scrollWidth - element.clientWidth;
          if (element.clientWidth > 0 && over > 2) {
            report(
              `${nameOf(element)}: draws ${over} px past its box ${element.clientWidth} px wide`
            );
          }
        }
      }

      // The words of `root` in reading order, each run with its rects, for the two checks of
      // where words meet.
      const range = document.createRange();
      const runsOf = (root: Element) => {
        const runs: { node: Text; rects: DOMRect[]; text: string }[] = [];
        const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const text = node.textContent ?? "";
          const parent = node.parentElement;
          if (text.trim() === "" || parent === null || !drawn(parent)) continue;
          if (parent.closest("svg, option, script, style, textarea") !== null) continue;
          range.setStart(node, text.length - text.trimStart().length);
          range.setEnd(node, text.trimEnd().length);
          const rects = [...range.getClientRects()].filter(
            (rect) => rect.width > 0 && rect.height > 0
          );
          if (rects.length > 0) runs.push({ node: node as Text, rects, text });
        }
        return runs;
      };
      const oneLine = (a: DOMRect, b: DOMRect) =>
        Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > Math.min(a.height, b.height) / 2;

      if (audit === "glued") {
        // A space, or a punctuation mark: "·", "…", a comma, a bracket, a dash.
        const spaced = /[\s\p{P}]/u;
        for (const top of tops) {
          const runs = runsOf(top);
          for (let at = 1; at < runs.length; at += 1) {
            const before = runs[at - 1];
            const run = runs[at];
            if (before === undefined || run === undefined) continue;
            // Two text nodes side by side in one element draw one run of words (React writes
            // `P{priority}` as "P" and "1"): two runs meet only at an element's edge.
            if (run.node.previousSibling === before.node) continue;
            const last = before.rects.at(-1);
            const first = run.rects[0];
            if (last === undefined || first === undefined || !oneLine(last, first)) continue;
            const gap = first.left - last.right;
            if (
              Math.abs(gap) < 2 &&
              !spaced.test(before.text.slice(-1)) &&
              !spaced.test(run.text.charAt(0))
            ) {
              report(
                `"${before.text.trim().slice(-24)}" and "${run.text.trim().slice(0, 24)}" drawn ${gap.toFixed(1)} px apart: ${nameOf(run.node.parentElement ?? top)}`
              );
            }
          }
        }
      }

      if (audit === "dots") {
        // Each drawn character of the parts, with its box, in reading order: a middle dot with no
        // character before it on its line starts the line, and one with none after it ends it.
        for (const top of tops) {
          const glyphs: { character: string; rect: DOMRect; element: Element }[] = [];
          for (const run of runsOf(top)) {
            const text = run.node.textContent ?? "";
            for (let index = 0; index < text.length; index += 1) {
              const character = text.charAt(index);
              if (/\s/u.test(character)) continue;
              range.setStart(run.node, index);
              range.setEnd(run.node, index + 1);
              const rect = range.getBoundingClientRect();
              if (rect.width === 0 && rect.height === 0) continue;
              glyphs.push({ character, element: run.node.parentElement ?? top, rect });
            }
          }
          glyphs.forEach((glyph, index) => {
            if (glyph.character !== "·") return;
            const before = glyphs[index - 1];
            const after = glyphs[index + 1];
            if (before === undefined || !oneLine(before.rect, glyph.rect)) {
              report(`${nameOf(glyph.element)}: a line starts with "·"`);
            }
            if (after === undefined || !oneLine(after.rect, glyph.rect)) {
              report(`${nameOf(glyph.element)}: a line ends with "·"`);
            }
          });
        }
      }

      const found = [...counts].map(([line, count]) =>
        count === 1 ? line : `${line} (${count} times)`
      );
      return found.length > 40 ? [...found.slice(0, 40), `and ${found.length - 40} more`] : found;
    },
    {
      audit,
      controls: CONTROLS,
      iconSize: ICON_SIZE,
      pressSquare: PRESS_SQUARE,
      roots,
      scale: [...SPACING_SCALE],
      sizes: [...TYPE_SIZES],
    }
  );
}

/** Whether a surface carries no design control (`ds-control`), so it has no press square to read:
 *  a row that audits one says so by name (`{ pressSquares: "none" }`), and the omission shows in
 *  the row rather than in a silent pass. */
export interface AuditOptions {
  readonly pressSquares?: "none";
}

/** Every audit of `DESIGN_AUDITS` on `roots`, each a soft expectation named by `surface` and
 *  the window's width, so one row reports every audit that fails rather than the first. The
 *  `presses` audit reads only in a window with a coarse pointer, where the press square stands,
 *  and fails on a surface that draws no design control unless the row opts out by name. */
export async function expectDesignAudits(
  page: Page,
  roots: string,
  surface: string,
  options: AuditOptions = {}
): Promise<void> {
  const width = page.viewportSize()?.width ?? 0;
  // The pointer is the Playwright project's own and never changes while the page is open.
  const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
  for (const audit of DESIGN_AUDITS) {
    if (audit === "presses" && (!coarse || options.pressSquares === "none")) continue;
    expect
      .soft(
        await designFindings(page, roots, audit),
        `${surface} at ${width} px: the ${audit} audit`
      )
      .toEqual([]);
  }
}
