/**
 * The audit of the design's Part 5, section 22.3, over a drawn view of Threads
 * (dispatch://INFRA-6935, plan line 104): the check the layouts were drawn against, ported from
 * the layouts' own scripts (`design-ref/gen/audit-threads.mjs`, and the `audit` of
 * `design-ref/render-mockup.mjs`) to the view the app draws. Where the layouts' page marked a
 * part with a class of its own, this reads the marker the app draws for it
 * (`threads-design.ts`'s head comment names each).
 *
 * It reads every drawn element of the Threads view and of the panels the view opens over the page
 * (a `dialog` or a `listbox` portalled out of it), and finds:
 *
 * - `type`: a text size other than 12, 14 and 20 px;
 * - `gap`: a padding, a margin, a row gap or a column gap off the spacing scale, 4, 8, 12, 16, 24
 *   and 32 px, but 2 px beside a 16 px mark, and `main`'s own spacings in its one control bar,
 *   which the layouts name as exceptions (their section 4.3): 6 px in a bar button, a switch part
 *   and their counts (`bar-look.tsx`, `SegmentedControl.tsx`), and the 10 px the phone bar gives
 *   back to the page's margin (`ControlRow.tsx`);
 * - `control`: a control (a button, a field, an option) not 28 px tall with a fine pointer or 36 px
 *   with a coarse one (content `U8`, `PH-7`; `styles.css` at `2dcdc1fc`);
 * - `target`: with a coarse pointer, a control whose press target is under 44 by 44 px, counting
 *   the target its `::after` draws (`styles.css`'s `.ds-control`);
 * - `icon`: an icon other than 16 by 16 px, but an avatar and the 20 px kind mark (Part 5 rule 1);
 * - `past-box`: words wider than their box where the box does not scroll, a CSS ellipsis among
 *   them: the design cuts words in script (content `U5`, `ROW-6`);
 * - `sideways`: a page that scrolls sideways (`U6`);
 * - and the layouts' checks of a row and of a reference: a first line over its two lines, an
 *   ellipsis after a full stop, a comma, a semicolon or a colon, or alone on a line, a meta line
 *   that clips its parts, two parts of a row drawn over each other, and a reference's key broken
 *   over two lines (`ROW-6` to `ROW-8`, `U9`).
 *
 * Each finding names its rule, the element it was found on, as a reader of a failure finds it, and
 * the value that breaks the rule.
 */

import type { Page } from "@playwright/test";

/** The rules the audit holds a view to. */
export type AuditRule =
  | "control"
  | "ellipsis"
  | "first-line"
  | "gap"
  | "icon"
  | "meta-clipped"
  | "overlap"
  | "past-box"
  | "reference"
  | "sideways"
  | "target"
  | "type";

/** One element off the design's scale. */
export interface AuditFinding {
  readonly rule: AuditRule;
  /** The element, as a reader of a failure finds it: its tag, its first two `data-`, role or label
   *  attributes, else its first classes, and its first words. */
  readonly element: string;
  /** The value that breaks the rule. */
  readonly detail: string;
}

/** The design language's values the audit reads (Part 5, 22.3). */
export const DESIGN_SCALE: {
  /** The type sizes. */
  readonly fontSizes: readonly number[];
  /** The spacing scale; 0 is no gap. */
  readonly gaps: readonly number[];
  /** The gap a 16 px mark may stand at. */
  readonly markGap: number;
  /** A control's height with a fine pointer and with a coarse one. */
  readonly controlHeight: { readonly coarse: number; readonly fine: number };
  /** A press target's least side under a coarse pointer. */
  readonly target: number;
  /** An icon's side, and the kind mark's. */
  readonly icon: number;
  readonly kindMark: number;
  /** `main`'s own spacings in its control bar, named as exceptions by the layouts. */
  readonly barGaps: readonly number[];
} = {
  barGaps: [6, 10],
  controlHeight: { coarse: 36, fine: 28 },
  fontSizes: [12, 14, 20],
  gaps: [0, 4, 8, 12, 16, 24, 32],
  icon: 16,
  kindMark: 20,
  markGap: 2,
  target: 44,
};

/** What the audit counts as a control: each a person presses or types into. */
const CONTROLS =
  'button, [role="button"], select, [role="tab"], [role="option"], [role="combobox"], input:not([type="checkbox"]):not([type="radio"]):not([type="hidden"]):not([type="range"])';

/**
 * Audits the Threads view `page` draws, with the pointer `coarse` says the page has. Answers every
 * finding, each once; the audit does not stop at a number of them.
 */
export function auditThreads(
  page: Page,
  options: { readonly coarse: boolean }
): Promise<AuditFinding[]> {
  return page.evaluate(
    ({ coarse, controls, scale }) => {
      const found = new Map<string, AuditFinding>();
      const report = (rule: AuditRule, element: string, detail: string) =>
        found.set(`${rule}\n${element}\n${detail}`, { detail, element, rule });

      // What a screen reader alone reads stands in a 1 px box that clips it (`sr-only`): it is in
      // the page and draws nothing, and nor does anything inside it.
      const hidden = new Map<Element, boolean>();
      const clipped = (element: Element | null): boolean => {
        if (element === null) return false;
        const known = hidden.get(element);
        if (known !== undefined) return known;
        const box = element.getBoundingClientRect();
        const own =
          box.width <= 1 && box.height <= 1 && getComputedStyle(element).overflow !== "visible";
        const answer = own || clipped(element.parentElement);
        hidden.set(element, answer);
        return answer;
      };
      const drawn = (element: Element) => {
        const box = element.getBoundingClientRect();
        const style = getComputedStyle(element);
        return (
          box.width > 0 &&
          box.height > 0 &&
          style.visibility !== "hidden" &&
          style.display !== "none" &&
          !clipped(element)
        );
      };
      const nameOf = (element: Element) => {
        const marks = [...element.attributes]
          .filter(
            ({ name }) => name.startsWith("data-") || name === "role" || name === "aria-label"
          )
          .slice(0, 2)
          .map(({ name, value }) =>
            value === "" ? `[${name}]` : `[${name}="${value.slice(0, 24)}"]`
          )
          .join("");
        const classes =
          marks === ""
            ? [...element.classList]
                .slice(0, 2)
                .map((token) => `.${token}`)
                .join("")
            : "";
        const words = (element.getAttribute("aria-label") ?? element.textContent ?? "")
          .replace(/\s+/g, " ")
          .trim()
          .slice(0, 40);
        return `${element.tagName.toLowerCase()}${marks}${classes}${words === "" ? "" : ` "${words}"`}`;
      };

      const root = document.querySelector('[data-issue-page] section[aria-label="Threads"]');
      const roots: Element[] = root === null ? [] : [root];
      for (const panel of document.querySelectorAll('[role="dialog"], [role="listbox"]')) {
        if (panel.closest("[data-issue-page]") === null && drawn(panel)) roots.push(panel);
      }
      if (root === null) report("sideways", "the page", "draws no Threads view to audit");
      const elements = new Set<Element>();
      for (const top of roots) {
        elements.add(top);
        for (const element of top.querySelectorAll("*")) elements.add(element);
      }
      const ownText = (element: Element) =>
        [...element.childNodes].some(
          (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
        );
      const range = document.createRange();
      const isMark = (node: Element | null) => {
        if (!(node instanceof SVGSVGElement)) return false;
        const box = node.getBoundingClientRect();
        return Math.round(box.width) === scale.icon && Math.round(box.height) === scale.icon;
      };
      const besideMark = (element: Element) =>
        isMark(element) ||
        [...element.children].some(isMark) ||
        isMark(element.previousElementSibling) ||
        isMark(element.nextElementSibling);

      for (const element of elements) {
        if (!drawn(element)) continue;
        const style = getComputedStyle(element);

        // Type sizes.
        if (
          ownText(element) &&
          !scale.fontSizes.includes(Math.round(Number.parseFloat(style.fontSize)))
        ) {
          report("type", nameOf(element), `font-size ${style.fontSize}`);
        }

        // Gaps on the scale.
        for (const property of [
          "paddingTop",
          "paddingRight",
          "paddingBottom",
          "paddingLeft",
          "marginTop",
          "marginBottom",
          "rowGap",
          "columnGap",
        ] as const) {
          const value = Number.parseFloat(style[property]);
          if (Number.isNaN(value) || value <= 0) continue;
          const rounded = Math.round(value);
          if (scale.gaps.includes(rounded)) continue;
          if (rounded === scale.markGap && besideMark(element)) continue;
          if (
            scale.barGaps.includes(rounded) &&
            element.closest('[data-control="control-row"]') !== null
          ) {
            continue;
          }
          report("gap", nameOf(element), `${property} ${style[property]}`);
        }

        // Controls: their height, and under a coarse pointer their press target.
        if (
          element.matches(controls) &&
          element.querySelector("img") === null &&
          element.closest("[data-ask-option]") === null
        ) {
          const box = element.getBoundingClientRect();
          // SearchBox paints its bar-control frame. Its transparent absolute input is the
          // press target, which can be taller without changing the line's visible height.
          const parent = element.parentElement;
          const painted =
            element.matches("input.bar-search-input") && parent?.classList.contains("bar-control")
              ? parent
              : element;
          const height = Math.round(
            painted === element ? box.height : painted.getBoundingClientRect().height
          );
          const wanted = coarse ? scale.controlHeight.coarse : scale.controlHeight.fine;
          if (height !== wanted)
            report("control", nameOf(element), `${height} px tall, not ${wanted} px`);
          if (coarse) {
            const after = getComputedStyle(element, "::after");
            const drawsTarget = after.content !== "none" && after.content !== "normal";
            const side = (own: number, value: string) =>
              Math.max(own, drawsTarget ? Number.parseFloat(value) || 0 : 0);
            const width = side(box.width, after.width);
            const tall = side(box.height, after.height);
            if (width < scale.target - 0.5 || tall < scale.target - 0.5) {
              report(
                "target",
                nameOf(element),
                `a ${Math.round(width)} by ${Math.round(tall)} px target`
              );
            }
          }
        }

        // Icons.
        if (element instanceof SVGSVGElement && element.ownerSVGElement === null) {
          const box = element.getBoundingClientRect();
          const width = Math.round(box.width);
          const height = Math.round(box.height);
          const avatar = element.closest("[data-avatar], [class*='avatar' i]") !== null;
          const kindMark =
            width === scale.kindMark &&
            height === scale.kindMark &&
            element.closest("[data-thread-kind], [data-ask-kind]") !== null;
          if ((width !== scale.icon || height !== scale.icon) && !avatar && !kindMark) {
            report("icon", nameOf(element), `${width} by ${height} px`);
          }
        }

        // Words past their box: strictly, a text wider than its box by any fraction of a pixel,
        // read from the text's own width where the box cuts it with a CSS ellipsis.
        if (ownText(element) && !["auto", "scroll", "visible"].includes(style.overflowX)) {
          range.selectNodeContents(element);
          const textWidth = range.getBoundingClientRect().width;
          const past =
            element.scrollWidth > element.clientWidth ||
            (style.textOverflow === "ellipsis" &&
              textWidth > element.getBoundingClientRect().width + 0.01);
          if (past) {
            report(
              "past-box",
              nameOf(element),
              `${element.scrollWidth} px of words in ${element.clientWidth} px`
            );
          }
        }
      }

      // No sideways scroll.
      if (document.documentElement.scrollWidth > window.innerWidth + 1) {
        report(
          "sideways",
          "the page",
          `${document.documentElement.scrollWidth} px wide in a ${window.innerWidth} px window`
        );
      }

      // A row's lines and parts (the layouts' checks of rounds v6 to v13).
      for (const row of root?.querySelectorAll("[data-thread-row]") ?? []) {
        const words = (row.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
        const first = row.querySelector("[data-thread-first-line]");
        if (first !== null && drawn(first)) {
          const lineHeight = Number.parseFloat(getComputedStyle(first).lineHeight) || 20;
          const lines = Math.round(first.getBoundingClientRect().height / lineHeight);
          const most =
            Number.parseInt(getComputedStyle(first).getPropertyValue("--clamp"), 10) || 2;
          if (lines > most) report("first-line", nameOf(first), `${lines} lines: ${words}`);
          const text = first.textContent ?? "";
          if (/[.,;:]["'”’)\]]*…$/.test(text))
            report("ellipsis", nameOf(first), `a stop before the ellipsis: ${text.slice(-30)}`);
          const walker = document.createTreeWalker(first, NodeFilter.SHOW_TEXT);
          let last: Text | null = null;
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            if (node instanceof Text && node.data.length > 0) last = node;
          }
          if (text.endsWith("…") && last !== null && last.data.length >= 2) {
            const length = last.data.length;
            range.setStart(last, length - 1);
            range.setEnd(last, length);
            const ellipsis = range.getBoundingClientRect();
            range.setStart(last, length - 2);
            range.setEnd(last, length - 1);
            const before = range.getBoundingClientRect();
            if (Math.abs(ellipsis.top - before.top) > 2) {
              report("ellipsis", nameOf(first), `the ellipsis alone on a line: ${text.slice(-30)}`);
            }
          }
        }
        const meta = row.querySelector("[data-thread-meta]");
        if (meta !== null && meta.scrollWidth > meta.clientWidth + 1) {
          report(
            "meta-clipped",
            nameOf(meta),
            `${meta.scrollWidth} px of parts in ${meta.clientWidth} px`
          );
        }
        const parts = [
          ...row.querySelectorAll(
            "[data-thread-kind], [data-thread-state], [data-thread-urgency], [data-thread-activity], [data-thread-mark], [data-thread-first-line], [data-thread-person], [data-thread-avatar], [data-thread-replies], [data-thread-more], [data-thread-where]"
          ),
        ].filter(drawn);
        for (let one = 0; one < parts.length; one += 1) {
          for (let other = one + 1; other < parts.length; other += 1) {
            const a = parts[one];
            const b = parts[other];
            if (a === undefined || b === undefined || a.contains(b) || b.contains(a)) continue;
            const boxA = a.getBoundingClientRect();
            const boxB = b.getBoundingClientRect();
            const wide = Math.min(boxA.right, boxB.right) - Math.max(boxA.left, boxB.left);
            const tall = Math.min(boxA.bottom, boxB.bottom) - Math.max(boxA.top, boxB.top);
            if (wide > 1 && tall > 1)
              report("overlap", nameOf(a), `drawn over ${nameOf(b)}: ${words}`);
          }
        }
        // The meta line's parts by what they draw, not by their boxes: a part's words that spill
        // past its box and over another part count too.
        if (meta !== null) {
          const ink = (element: Element) => {
            range.selectNodeContents(element);
            const box = range.getBoundingClientRect();
            return box.width > 0 ? box : null;
          };
          const boxes: [string, DOMRect][] = [];
          for (const child of meta.children) {
            if (!drawn(child)) continue;
            if (child.matches("[data-thread-person]")) {
              const avatar = child.querySelector("[data-avatar], img, svg");
              if (avatar !== null) boxes.push(["avatar", avatar.getBoundingClientRect()]);
              const name = [...child.children].find(
                (part) => part !== avatar && ink(part) !== null
              );
              const named = name === undefined ? null : ink(name);
              if (named !== null) boxes.push(["name", named]);
            } else {
              const drawnInk = ink(child);
              if (drawnInk === null) continue;
              boxes.push([
                nameOf(child),
                child.matches("[data-thread-avatar], [data-thread-more]")
                  ? child.getBoundingClientRect()
                  : drawnInk,
              ]);
            }
          }
          for (let one = 0; one < boxes.length; one += 1) {
            for (let other = one + 1; other < boxes.length; other += 1) {
              const a = boxes[one];
              const b = boxes[other];
              if (a === undefined || b === undefined) continue;
              const wide = Math.min(a[1].right, b[1].right) - Math.max(a[1].left, b[1].left);
              const tall = Math.min(a[1].bottom, b[1].bottom) - Math.max(a[1].top, b[1].top);
              if (wide > 1 && tall > 1)
                report("overlap", nameOf(meta), `${a[0]} drawn over ${b[0]}: ${words}`);
            }
          }
        }
      }

      // A reference's key (an issue key or owner/repo#N) and the " · " after it never break over
      // lines, in a row's first line, a quote or an entry's text (`U9`).
      for (const element of root?.querySelectorAll(
        "[data-thread-first-line], [data-thread-quote], [data-thread-entry]"
      ) ?? []) {
        if (!drawn(element)) continue;
        const nodes: [Text, number][] = [];
        let text = "";
        const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          if (!(node instanceof Text)) continue;
          nodes.push([node, text.length]);
          text += node.data;
        }
        const at = (index: number): [Text, number] | undefined => {
          for (let place = nodes.length - 1; place >= 0; place -= 1) {
            const entry = nodes[place];
            if (entry !== undefined && entry[1] <= index) return [entry[0], index - entry[1]];
          }
          return undefined;
        };
        for (const match of text.matchAll(
          /(?:[\w.-]+\/[\w.-]+#\d+|\b[A-Z][A-Z0-9]+-\d+)(?:\u00a0·)?/g
        )) {
          const index = match.index ?? 0;
          const start = at(index);
          const end = at(index + match[0].length - 1);
          if (start === undefined || end === undefined) continue;
          range.setStart(start[0], start[1]);
          range.setEnd(end[0], end[1] + 1);
          const tops = new Set(
            [...range.getClientRects()]
              .filter((box) => box.width > 0)
              .map((box) => Math.round(box.top))
          );
          if (tops.size > 1)
            report(
              "reference",
              nameOf(element),
              `broken over lines: ${match[0].replace(/\u00a0/g, " ")}`
            );
        }
      }

      return [...found.values()];
    },
    { coarse: options.coarse, controls: CONTROLS, scale: DESIGN_SCALE }
  );
}

/** The findings as lines a failure prints, one each: `<rule>: <element>: <value>`. */
export function findingLines(findings: readonly AuditFinding[]): string[] {
  return findings.map((finding) => `${finding.rule}: ${finding.element}: ${finding.detail}`);
}
