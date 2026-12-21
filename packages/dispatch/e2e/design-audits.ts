/**
 * The design language's audits (INFRA-6758 spec R4; the design's Part 3, 15.1, and Part 5,
 * 22.3), as functions a row calls on the parts of a page its pull request changes. Each reads
 * every drawn element under `roots`, a CSS selector of those parts, and answers one line for each
 * element off the rule, naming the element and the value it breaks the rule with:
 *
 * - `controls`: each control is the one control height for the primary pointer, 28 px with a
 *   mouse and 36 px with a finger at every width, and a checkbox or a radio is 16 by 16 px.
 * - `presses`: with a coarse pointer, a press anywhere on the 44 by 44 px square centred on each
 *   control lands on that control, on its label, or on another control; and a press anywhere on
 *   the control's own drawn box lands on it, never on another control's press square that reaches
 *   over it. A control a scroll box cuts off takes no press where it is cut, and is read once it
 *   is scrolled into view.
 * - `spacing`: each padding, margin and gap is a step of the spacing scale.
 * - `type`: each text size is one of the design language's three, and no word is in capitals.
 * - `icons`: each icon is 16 by 16 px.
 * - `overflow`: no box's content runs past its own box, no box scrolls sideways, and nor does
 *   the page.
 * - `glued`: no two words of two elements are drawn with no space between them.
 * - `dots`: no line starts or ends with a middle dot.
 *
 * An audit that finds nothing of its kind under `roots` - no drawn element, no control, no icon,
 * no words - answers that it read nothing, never an empty list: a clean reading of nothing is no
 * pass (`e2e/design-audits-controls.ts` holds each audit to its own seeded fault and to its own
 * empty reading).
 */
import { expect, type Locator, type Page } from "@playwright/test";

/** The spacing scale: every gap, padding and margin is one of these, in px. */
export const SPACING_SCALE: readonly number[] = [0, 4, 8, 12, 16, 24, 32];

/** The design language's three text sizes. */
export const TYPE_SIZES: readonly string[] = ["12px", "14px", "20px"];

/** The one icon size, and the size of a checkbox's or a radio's mark, in px. */
export const ICON_SIZE = 16;

/** The least press square of a design control with a coarse pointer, in px (WCAG 2.2, 2.5.5). */
export const PRESS_SQUARE = 44;

/** The design language's one control height, by the primary pointer, at every width: 28 px with
 *  a mouse and 36 px with a finger (the owner's ruling on the design's Part 3, 15.1). */
export const CONTROL_HEIGHT = { coarse: 36, fine: 28 } as const;

/** How an audit's one line starts where it read nothing under its roots: a reading of nothing,
 *  which `expectDesignAudits` tells from a finding by this prefix alone. */
export const NOTHING_READ = "nothing read:";

/** Holds `row`, a row of the compact popover's field list (`field-control`,
 *  `components/field-list.tsx`), to the one control height with a finger: the rows stand one
 *  under the other with no gap, as a list's rows do, and each takes its 44 px press square apart
 *  (`styles.css`), which its box does not draw. */
export async function expectFieldRow(row: Locator): Promise<void> {
  const box = await row.boundingBox();
  expect(Math.round(box?.height ?? 0)).toBe(CONTROL_HEIGHT.coarse);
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

interface PhoneAgePress {
  readonly row: string;
  readonly x: number;
  readonly y: number;
}

type VerifyPhoneAgePress = (press: PhoneAgePress) => Promise<void>;

/** What `audit` finds off the design language under `roots`: one line for each element, and the
 *  same line found more than once says how many times. */
export async function designFindings(
  page: Page,
  roots: string,
  audit: DesignAudit,
  verifyPhoneAgePress?: VerifyPhoneAgePress
): Promise<string[]> {
  // Measure the boxes and collect their press points from the same rendered state.
  const findings = await page.evaluate(
    ({
      audit,
      controls,
      heights,
      iconSize,
      nothing,
      pressSquare,
      roots,
      scale,
      sizes,
      testPhoneAge,
    }) => {
      const counts = new Map<string, number>();
      const presses: PhoneAgePress[] = [];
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
      if (tops.length === 0) return [`${nothing} no drawn element matches ${roots}`];
      const elements = new Set<Element>();
      for (const top of tops) {
        elements.add(top);
        for (const inside of top.querySelectorAll("*")) {
          if (inside.closest("svg") === null || inside instanceof SVGSVGElement) {
            elements.add(inside);
          }
        }
      }
      // Every drawn box under the roots, an SVG's shapes aside: what `spacing` and `overflow` read.
      const boxes = [...elements].filter(
        (element) => drawn(element) && !(element instanceof SVGElement)
      );
      const height = matchMedia("(pointer: coarse)").matches ? heights.coarse : heights.fine;
      // A link inside running text is words, not a control.
      const inline = (element: Element) =>
        element.matches("a") && getComputedStyle(element).display === "inline";
      // A field inside a design control's label, or inside the bar's search wrapper that paints
      // it (`bar-control`, `components/SearchBox.tsx`), is the wrapper's press target and taller
      // than the box drawn: the label or the wrapper is the control, and its height is read in
      // the field's place, each box once.
      const labelled = (element: Element) =>
        element.matches("input, select, textarea") &&
        element.parentElement?.matches("label.ds-control, .bar-control") === true;
      const markInput = (element: Element) =>
        element instanceof HTMLInputElement && ["checkbox", "radio"].includes(element.type);

      if (audit === "controls") {
        const measured = new Set(
          [...elements]
            .filter((element) => element.matches(controls) && drawn(element) && !inline(element))
            .map((element) => (labelled(element) ? (element.parentElement as Element) : element))
        );
        if (measured.size === 0) return [`${nothing} no drawn control under ${roots}`];
        for (const element of measured) {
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
        return [`${nothing} the window has no coarse pointer, so no press square stands`];
      }

      if (audit === "presses") {
        // A control a scroll box cuts off, whole or in part, takes no press where it is cut: it is
        // read once it is scrolled into view, and a square around it here would read whatever the
        // box hides it over.
        const inView = (element: Element) => {
          const box = element.getBoundingClientRect();
          const within = (clip: { bottom: number; left: number; right: number; top: number }) =>
            box.top >= clip.top - 0.5 &&
            box.left >= clip.left - 0.5 &&
            box.bottom <= clip.bottom + 0.5 &&
            box.right <= clip.right + 0.5;
          for (let at = element.parentElement; at !== null; at = at.parentElement) {
            const style = getComputedStyle(at);
            if (style.overflowX === "visible" && style.overflowY === "visible") continue;
            if (!within(at.getBoundingClientRect())) return false;
          }
          return within({ bottom: innerHeight, left: 0, right: innerWidth, top: 0 });
        };
        const pressed = [...elements].filter(
          (element) =>
            element.matches(controls) && drawn(element) && !inline(element) && inView(element)
        );
        if (pressed.length === 0) return [`${nothing} no drawn control under ${roots}`];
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
          // one on a field's label is the field's, as the browser hands it on; one on another
          // control is that control's. Anything else misses.
          const missed = points.filter(([x = 0, y = 0]) => {
            if (x < 0 || y < 0 || x >= window.innerWidth || y >= window.innerHeight) return false;
            const hit = document.elementFromPoint(x, y);
            if (hit === null) return true;
            if (element.contains(hit)) return false;
            if (testPhoneAge && element.matches("a[data-inbox-key][href]")) {
              const block = element.closest("[data-inbox-phone-row]");
              const age = hit.closest("[data-inbox-row-age]");
              const host = block?.closest("[data-inbox-row]");
              const other = hit.closest("[data-inbox-row]");
              if (host && other && host !== other) return true;
              const row = host?.getAttribute("data-inbox-row");
              if (row && block === age?.closest("[data-inbox-phone-row]")) {
                presses.push({ row, x, y });
                return false;
              }
            }
            const target = hit.closest("label")?.control ?? hit;
            return target !== element && target.closest(controls) === null;
          });
          if (missed.length > 0) {
            report(
              `${nameOf(element)}: ${missed.length} of 8 presses on its ${pressSquare} px square miss it`
            );
          }
          // Its own drawn box, on every whole pixel row - where the browser's hit test lands, so a
          // press half a pixel above the box's foot is never read at the neighbour's edge - and in
          // three columns, each in from its side by its corner radius: a press there lands on the
          // control, unless a box drawn over it holds the point (the sticky foot a list scrolls
          // under), never on another control's press square, its `::after`, which reaches past
          // that control's own box over this one.
          const radius = Number.parseFloat(getComputedStyle(element).borderTopLeftRadius) || 0;
          const inset = Math.min(Math.max(radius, 2), box.width / 2);
          const holds = (at: Element, x: number, y: number) => {
            const held = at.getBoundingClientRect();
            return x >= held.left && x <= held.right && y >= held.top && y <= held.bottom;
          };
          const taken = new Map<Element, number>();
          for (let y = Math.ceil(box.top); y < box.bottom; y += 1) {
            for (const x of [box.left + inset, box.left + box.width / 2, box.right - inset]) {
              const hit = document.elementFromPoint(x, y);
              if (hit === null || element.contains(hit)) continue;
              const target = hit.closest("label")?.control ?? hit;
              if (target === element || element.contains(target)) continue;
              const owner = target.closest(controls);
              if (owner === null) continue;
              let drawnOver = false;
              let at: Element | null = owner;
              while (!drawnOver && at !== null && !at.contains(element)) {
                drawnOver = holds(at, x, y);
                at = at.parentElement;
              }
              if (!drawnOver) taken.set(owner, (taken.get(owner) ?? 0) + 1);
            }
          }
          for (const [owner, count] of taken) {
            report(
              `${nameOf(element)}: ${count} presses on its own box land on ${nameOf(owner)}'s press square`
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
        if (boxes.length === 0) return [`${nothing} no drawn box under ${roots}`];
        for (const element of boxes) {
          const style = getComputedStyle(element);
          for (const [property, side] of properties) {
            // A margin Tailwind sets to `auto` pushes the element to the line's end: its used
            // width is the room left, not a step of the scale.
            const auto =
              side !== "" &&
              (element.classList.contains(`m${side}-auto`) ||
                element.classList.contains(`m${side === "l" || side === "r" ? "x" : "y"}-auto`));
            // An inline box's padding and margin above and below take no room in its line: a
            // link in running text pads itself clear of the line above (`.prose a`, `styles.css`).
            const offLine = style.display === "inline" && /(Top|Bottom)$/u.test(property);
            const value = style[property];
            if (auto || offLine || value === "normal" || value === "auto") continue;
            const step = Math.abs(Math.round(Number.parseFloat(value)));
            if (!scale.includes(step)) report(`${nameOf(element)}: ${property} ${value}`);
          }
        }
      }

      if (audit === "type") {
        // Under a finger below 80 rem a field keeps the 16 px floor that keeps a phone's browser
        // from zooming into it as it takes the focus.
        const zoomFloor = matchMedia("(width < 80rem) and (any-pointer: coarse)").matches;
        let read = 0;
        for (const element of elements) {
          if (!drawn(element)) continue;
          if (element.matches("input, select, textarea")) {
            if (markInput(element)) continue;
            read += 1;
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
          read += 1;
          const style = getComputedStyle(element);
          if (!sizes.includes(style.fontSize)) {
            report(`${nameOf(element)}: font-size ${style.fontSize}`);
          }
          if (style.textTransform === "uppercase") report(`${nameOf(element)}: drawn in capitals`);
        }
        if (read === 0) return [`${nothing} no drawn words or field under ${roots}`];
      }

      if (audit === "icons") {
        const icons = [...elements].filter(
          (element) =>
            element instanceof SVGSVGElement && element.ownerSVGElement === null && drawn(element)
        );
        if (icons.length === 0) return [`${nothing} no drawn icon under ${roots}`];
        for (const element of icons) {
          const box = element.getBoundingClientRect();
          const across = Math.round(box.width);
          const down = Math.round(box.height);
          if (across !== iconSize || down !== iconSize) {
            report(`${nameOf(element)}: ${across} by ${down} px`);
          }
        }
      }

      if (audit === "overflow") {
        if (boxes.length === 0) return [`${nothing} no drawn box under ${roots}`];
        for (const element of boxes) {
          const over = element.scrollWidth - element.clientWidth;
          if (element.clientWidth === 0 || over <= 2) continue;
          const { overflowX } = getComputedStyle(element);
          // A box that cuts its words (an ellipsis, `hidden` or `clip`) holds its content. One
          // that scrolls holds it only by scrolling sideways, which no surface may do.
          if (overflowX === "visible") {
            report(
              `${nameOf(element)}: draws ${over} px past its box ${element.clientWidth} px wide`
            );
          } else if (overflowX === "auto" || overflowX === "scroll") {
            report(
              `${nameOf(element)}: scrolls sideways, ${over} px past its box ${element.clientWidth} px wide`
            );
          }
        }
        const { clientWidth, scrollWidth } = document.documentElement;
        if (scrollWidth - clientWidth > 2) {
          report(
            `the page scrolls sideways: ${scrollWidth - clientWidth} px past the window's ${clientWidth} px`
          );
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
        let read = 0;
        for (const top of tops) {
          const runs = runsOf(top);
          read += runs.length;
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
        if (read === 0) return [`${nothing} no drawn words under ${roots}`];
      }

      if (audit === "dots") {
        // Each drawn character of the parts, with its box, in reading order: a middle dot with no
        // character before it on its line starts the line, and one with none after it ends it.
        let read = 0;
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
          read += glyphs.length;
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
        if (read === 0) return [`${nothing} no drawn words under ${roots}`];
      }

      const found = [...counts].map(([line, count]) =>
        count === 1 ? line : `${line} (${count} times)`
      );
      return [
        ...(found.length > 40 ? [...found.slice(0, 40), `and ${found.length - 40} more`] : found),
        ...presses,
      ];
    },
    {
      audit,
      controls: CONTROLS,
      heights: CONTROL_HEIGHT,
      iconSize: ICON_SIZE,
      nothing: NOTHING_READ,
      pressSquare: PRESS_SQUARE,
      roots,
      scale: [...SPACING_SCALE],
      sizes: [...TYPE_SIZES],
      testPhoneAge: verifyPhoneAgePress !== undefined,
    }
  );
  const found: string[] = [];
  for (const finding of findings) {
    if (typeof finding === "string") {
      found.push(finding);
      continue;
    }
    try {
      if (verifyPhoneAgePress === undefined) throw new Error("no press verifier");
      await verifyPhoneAgePress(finding);
    } catch (error) {
      found.push(`${finding.row}: the phone key's shared age press failed: ${String(error)}`);
    }
  }
  return found;
}

/** The audits a surface has nothing to read for - a part that draws no icon, say. A row names
 *  them (`{ nothingToRead: ["icons"] }`), so the omission shows in the row, and each audit it
 *  names must answer that it read nothing: the name cannot hide a finding. */
export interface AuditOptions {
  readonly nothingToRead?: readonly DesignAudit[];
  /** A phone key's square can reach the same row's age; accept it only after a verified real tap. */
  readonly verifyPhoneAgePress?: VerifyPhoneAgePress;
}

/** Every audit of `DESIGN_AUDITS` on `roots`, each a soft expectation named by `surface` and
 *  the window's width, so one row reports every audit that fails rather than the first. The
 *  `presses` audit reads only in a window with a coarse pointer, where the press square stands.
 *  An audit that reads nothing fails, unless the row names it in `nothingToRead`. */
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
    if (audit === "presses" && !coarse) continue;
    // Each row calls this once its surface has drawn and its own waits have passed, and an audit
    // is a reading of that one drawing, so one read is the answer.
    const found = await designFindings(page, roots, audit, options.verifyPhoneAgePress);
    const named = `${surface} at ${width} px: the ${audit} audit`;
    if (options.nothingToRead?.includes(audit)) {
      expect
        .soft(
          found.length === 1 && found[0]?.startsWith(NOTHING_READ) === true,
          `${named} reads nothing, as the row says: ${JSON.stringify(found)}`
        )
        .toBe(true);
    } else {
      expect.soft(found, named).toEqual([]);
    }
  }
}
