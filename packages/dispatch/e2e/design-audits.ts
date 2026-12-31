import { expect, type Locator, type Page } from "@playwright/test";

export const SPACING_SCALE: readonly number[] = [0, 4, 8, 12, 16, 24, 32];

export const TYPE_SIZES: readonly string[] = ["12px", "14px", "20px"];

export const ICON_SIZE = 16;

export const PRESS_SQUARE = 44;

export const CONTROL_HEIGHT = { coarse: 36, fine: 28 } as const;

export const NOTHING_READ = "nothing read:";

const COVERED = /'s press square(?: \(\d+ times\))?$/u;

export async function coveredPresses(page: Page, roots: string): Promise<string[]> {
  return (await designFindings(page, roots, "presses")).filter(
    (finding) => finding.startsWith(NOTHING_READ) || COVERED.test(finding)
  );
}

export const wordsUnder = (note: Locator): Promise<string[]> =>
  note.evaluate((element, nothingRead) => {
    const box = element.getBoundingClientRect();
    if (box.width === 0 || box.height === 0) return [`${nothingRead} the note draws no box`];
    const found: string[] = [];
    let read = 0;
    const range = document.createRange();
    const texts = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
      const words = (text.textContent ?? "").trim();
      const parent = text.parentElement;
      if (words === "" || parent === null || element.contains(text)) continue;
      if (parent.closest(".sr-only") !== null) continue;
      if (!parent.checkVisibility({ visibilityProperty: true })) continue;
      read += 1;
      range.selectNodeContents(text);
      const crosses = [...range.getClientRects()].some((line) => {
        const [left, right] = [Math.max(line.left, box.left), Math.min(line.right, box.right)];
        const [top, bottom] = [Math.max(line.top, box.top), Math.min(line.bottom, box.bottom)];
        if (right - left <= 0.5 || bottom - top <= 0.5) return false;
        const under = document
          .elementsFromPoint((left + right) / 2, (top + bottom) / 2)
          .find((at) => !element.contains(at));
        return under === undefined || under.contains(parent) || parent.contains(under);
      });
      if (crosses) found.push(words);
    }
    return read === 0 ? [`${nothingRead} the page draws no other words`] : found;
  }, NOTHING_READ);

export async function expectFieldRow(row: Locator): Promise<void> {
  const box = await row.boundingBox();
  expect(Math.round(box?.height ?? 0)).toBe(CONTROL_HEIGHT.coarse);
  await row.scrollIntoViewIfNeeded();
  const misses = await row.evaluate((control, side) => {
    const rect = control.getBoundingClientRect();
    const x = rect.left + rect.width / 2;
    const y = rect.top + rect.height / 2;
    const radius = side / 2 - 1;
    const misses: string[] = [];
    for (const dx of [-radius, 0, radius]) {
      for (const dy of [-radius, 0, radius]) {
        const hit = document.elementFromPoint(x + dx, y + dy);
        if (control.contains(hit)) continue;
        if (control instanceof HTMLInputElement && Math.abs(dy) < rect.height / 2) {
          misses.push(`native input at ${dx},${dy}`);
        } else if (hit?.closest("label")?.control !== control) {
          misses.push(`${dx},${dy}`);
        }
      }
    }
    return misses;
  }, PRESS_SQUARE);
  expect(misses).toEqual([]);
}

export function pressFaults(control: Locator, neighbours: string): Promise<string[]> {
  return control.evaluate(
    (element, { neighbours, nothing, side }) => {
      element.scrollIntoView({ block: "center" });
      const words = (one: Element) => (one.textContent ?? "").trim().slice(0, 30) || one.tagName;
      const pressed = (one: Element): DOMRect => {
        const box = one.getBoundingClientRect();
        let { height, width } = box;
        for (const part of ["::before", "::after"]) {
          const style = getComputedStyle(one, part);
          if (style.content === "none" || style.position !== "absolute") continue;
          height = Math.max(height, Number.parseFloat(style.height) || 0);
          width = Math.max(width, Number.parseFloat(style.width) || 0);
        }
        return new DOMRect(
          box.x + box.width / 2 - width / 2,
          box.y + box.height / 2 - height / 2,
          width,
          height
        );
      };
      const faults: string[] = [];
      const face = element.getBoundingClientRect();
      const own = pressed(element);
      const size = `${Math.round(own.width)} by ${Math.round(own.height)} px`;
      if (
        Math.abs(own.width - Math.max(face.width, side)) > 0.5 ||
        Math.abs(own.height - Math.max(face.height, side)) > 0.5
      ) {
        faults.push(
          `its press area is ${size} round a face of ${Math.round(face.width)} by ${Math.round(face.height)} px`
        );
      }
      for (const x of [own.left + 1, own.left + own.width / 2, own.right - 1]) {
        for (const y of [own.top + 1, own.top + own.height / 2, own.bottom - 1]) {
          const hit = document.elementFromPoint(x, y);
          if (hit === null || !element.contains(hit)) {
            faults.push(
              `a press at ${Math.round(x - own.left)}, ${Math.round(y - own.top)} of ${size} lands on ${hit === null ? "nothing" : words(hit)}`
            );
          }
        }
      }
      let read = 0;
      for (const near of document.querySelectorAll(neighbours)) {
        if (near.contains(element) || element.contains(near) || !near.checkVisibility()) continue;
        const box = near.getBoundingClientRect();
        if (box.width === 0 || box.height === 0) continue;
        read += 1;
        const other = pressed(near);
        const across = Math.min(own.right, other.right) - Math.max(own.left, other.left);
        const down = Math.min(own.bottom, other.bottom) - Math.max(own.top, other.top);
        if (across > 0.5 && down > 0.5) {
          faults.push(`its press area covers ${words(near)} by ${down.toFixed(1)} px`);
        }
      }
      if (read === 0) faults.push(`${nothing} no neighbour matches ${neighbours}`);
      return faults;
    },
    { neighbours, nothing: NOTHING_READ, side: PRESS_SQUARE }
  );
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

export const PRESS_AREAS: readonly string[] = [
  ".ds-control:is(a, button, label, [role])::before",
  ".ds-press::before",
  '[class~="any-pointer-coarse:before:min-w-[min(44px,2.75rem)]"]::before',
  ':is([data-control="control-row"] :is(button, a[href]), [data-list-group-toggle])::after',
  '[class~="max-md:after:w-11"]::after',
];

export async function designFindings(
  page: Page,
  roots: string,
  audit: DesignAudit,
  { scrollPressControls = false, textSurfaces = "" }: AuditOptions = {}
): Promise<string[]> {
  return page.evaluate(
    ({
      audit,
      controls,
      heights,
      iconSize,
      nothing,
      pressAreas,
      pressSquare,
      roots,
      scrollPressControls,
      scale,
      sizes,
      textSurfaces,
    }) => {
      const counts = new Map<string, number>();
      const report = (line: string) => counts.set(line, (counts.get(line) ?? 0) + 1);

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
      const nameOf = (element: Element) => {
        const mark = [...element.attributes]
          .filter(({ name }) => /^(data-|role$|aria-label$)/u.test(name))
          .slice(0, 1)
          .map(({ name, value }) => `[${name}${value === "" ? "" : `="${value.slice(0, 32)}"`}]`)
          .join("");
        const words = (element.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 32);
        return `<${element.tagName.toLowerCase()}${mark}>${words === "" ? "" : ` "${words}"`}`;
      };

      const tops = [...document.querySelectorAll(roots)].filter(
        (element) => drawn(element) || getComputedStyle(element).display === "contents"
      );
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
      const boxes = [...elements].filter(
        (element) => drawn(element) && !(element instanceof SVGElement)
      );
      const height = matchMedia("(pointer: coarse)").matches ? heights.coarse : heights.fine;
      const inline = (element: Element) =>
        element.matches("a") && getComputedStyle(element).display === "inline";
      const labelled = (element: Element) =>
        element.matches("input, select, textarea") &&
        element.parentElement?.matches("label.ds-control, .bar-control") === true;
      const markInput = (element: Element) =>
        element.matches('input[type="checkbox"], input[type="radio"], [role="checkbox"]');
      const measuredControl = (element: Element) =>
        element.matches(controls) &&
        drawn(element) &&
        !inline(element) &&
        (textSurfaces === "" || !element.matches(textSurfaces));

      if (audit === "controls") {
        const measured = new Set(
          [...elements]
            .filter(measuredControl)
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
            measuredControl(element) &&
            (scrollPressControls || element.matches('[role="option"]') || inView(element))
        );
        if (pressed.length === 0) return [`${nothing} no drawn control under ${roots}`];
        const start = { top: window.scrollY, left: window.scrollX };
        for (const element of pressed) {
          const scroller = element.closest('[role="listbox"]')?.parentElement;
          const savedTop = scroller?.scrollTop ?? 0;
          if (scrollPressControls && !scroller) {
            element.scrollIntoView({ block: "center", inline: "nearest" });
          }
          if (scroller && inView(element)) {
            const face = element.getBoundingClientRect();
            const x = face.left + face.width / 2;
            const y = face.top + face.height / 2;
            const footer = scroller.querySelector(":scope > :last-child:not([role=listbox])");
            const floor =
              footer?.getBoundingClientRect().top ?? scroller.getBoundingClientRect().bottom;
            const ceiling =
              scroller.querySelector(":scope > label")?.getBoundingClientRect().bottom ??
              scroller.getBoundingClientRect().top;
            for (const dy of [1 - pressSquare / 2, 0, pressSquare / 2 - 1]) {
              if (y + dy < ceiling || y + dy >= floor) continue;
              if (!element.contains(document.elementFromPoint(x, y + dy))) {
                report(`${nameOf(element)} misses a press before the list is scrolled`);
              }
            }
          }
          if (scroller && scroller.scrollHeight > scroller.clientHeight) {
            const row = element.getBoundingClientRect();
            const panel = scroller.getBoundingClientRect();
            scroller.scrollTop += row.top + row.height / 2 - (panel.top + panel.height / 2);
          }
          if (!inView(element)) {
            report(`${nameOf(element)} cannot be brought into view for a press`);
            if (scroller) scroller.scrollTop = savedTop;
            continue;
          }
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
          const missed = points.filter(([x = 0, y = 0]) => {
            if (x < 0 || y < 0 || x >= window.innerWidth || y >= window.innerHeight) return false;
            const hit = document.elementFromPoint(x, y);
            if (hit === null) return true;
            if (element.contains(hit)) return false;
            const target = hit.closest("label")?.control ?? hit;
            return target !== element && !element.contains(target);
          });
          if (missed.length > 0) {
            report(
              `${nameOf(element)}: ${missed.length} of 8 presses on its ${pressSquare} px square miss it`
            );
          }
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
          if (scroller) scroller.scrollTop = savedTop;
        }
        if (scrollPressControls) window.scrollTo(start);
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
            const auto =
              side !== "" &&
              (element.classList.contains(`m${side}-auto`) ||
                element.classList.contains(`m${side === "l" || side === "r" ? "x" : "y"}-auto`));
            const offLine = style.display === "inline" && /(Top|Bottom)$/u.test(property);
            const value = style[property];
            if (auto || offLine || value === "normal" || value === "auto") continue;
            const step = Math.abs(Math.round(Number.parseFloat(value)));
            if (!scale.includes(step)) report(`${nameOf(element)}: ${property} ${value}`);
          }
        }
      }

      if (audit === "type") {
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
        const noPressAreas = document.createElement("style");
        noPressAreas.textContent = `${pressAreas} { display: none; }`;
        document.head.append(noPressAreas);
        let past: Map<Element, number>;
        try {
          past = new Map(
            boxes.map((element) => [element, element.scrollWidth - element.clientWidth])
          );
        } finally {
          noPressAreas.remove();
        }
        for (const element of boxes) {
          const { overflowX } = getComputedStyle(element);
          const over = past.get(element) ?? 0;
          if (element.clientWidth === 0 || over <= 2) continue;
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
        const spaced = /[\s\p{P}]/u;
        let read = 0;
        for (const top of tops) {
          const runs = runsOf(top);
          read += runs.length;
          for (let at = 1; at < runs.length; at += 1) {
            const before = runs[at - 1];
            const run = runs[at];
            if (before === undefined || run === undefined) continue;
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
      return found.length > 40 ? [...found.slice(0, 40), `and ${found.length - 40} more`] : found;
    },
    {
      audit,
      controls: CONTROLS,
      heights: CONTROL_HEIGHT,
      iconSize: ICON_SIZE,
      nothing: NOTHING_READ,
      pressAreas: PRESS_AREAS.join(", "),
      scrollPressControls,
      pressSquare: PRESS_SQUARE,
      roots,
      scale: [...SPACING_SCALE],
      sizes: [...TYPE_SIZES],
      textSurfaces,
    }
  );
}

export interface AuditOptions {
  readonly nothingToRead?: readonly DesignAudit[];
  readonly scrollPressControls?: boolean;
  readonly textSurfaces?: string;
}

export async function expectDesignAudits(
  page: Page,
  roots: string,
  surface: string,
  options: AuditOptions = {}
): Promise<void> {
  const width = page.viewportSize()?.width ?? 0;
  const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
  for (const audit of DESIGN_AUDITS) {
    if (audit === "presses" && !coarse) continue;
    const found = await designFindings(page, roots, audit, options);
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
