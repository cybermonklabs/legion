// What an ask header draws at a width, and the one function that reads it in the page
// (`readHeader`). Playwright sends `readHeader` to the page as its source, so it reads nothing of
// this module or any other but its argument; `ask-header-reader.ts` chooses the headers and the
// widths it reads, and holds the readings to the rows' checks.

/** How many lines a row draws, by the header's width: each band is `[from, least, most]`, read
 *  from the widest down, and the first whose `from` the width reaches decides. */
export type Lines = readonly (readonly [from: number, least: number, most: number])[];

/** What one header draws in its place, for the reader to hold at every width. */
export interface Drawn {
  /** A part the header draws on a line of its own, under the copy control's line, as a selector
   *  inside the header: a failed copy's words (`useCopyControl` in `AskHeader.tsx`). A reading
   *  fails where no such part is drawn, where it starts above the copy control's foot, and where
   *  any other part stands beside it. */
  readonly alone?: string;
  /** Each field the header draws there, by name, as a selector inside the header. */
  readonly fields: Readonly<Record<string, string>>;
  /** A card's kind text where the question must fill the row below the header and the bullet
   *  must stay centred on the kind. Read at the same settled widths as the other guards. */
  readonly kindAboveQuestion?: string;
  /** The lines the row draws, where the place's layout decides them; a record's sentence wraps
   *  as text does, so it gives none. */
  readonly lines?: Lines;
  /** The row the copy control and the lines are read in, as a selector inside the header, or
   *  matching the header itself where the header is its own row (a decision block's). */
  readonly row: string;
  /** Where the place's layout reads another box's width than the header's own - the ask body's
   *  first line reads the ask body's (`@container/ask-body`, `AskHeader.tsx`) - that box, as a
   *  selector of the header's nearest ancestor matching it: a sweep sizes it in place of the
   *  header, and `lines` is read by its width. */
  readonly sized?: string;
}

/** A box the page draws, or the span of what a part draws, in the page's px. */
export interface Rect {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** What one field of a header draws at one width. */
export interface FieldReading {
  /** How much of the field's text is drawn, cut where a box clips it; a field that holds no
   *  text is its box, and `whole` is then infinite. */
  readonly drawn: number;
  /** The lines of the row the field stands on, counted from 0, the row's first. */
  readonly lines: readonly number[];
  /** The span of everything the field draws, or null where it draws nothing. */
  readonly span: Rect | null;
  /** The field's visible text lines, excluding the portions a clamp clips away. */
  readonly textLines: number;
  /** How wide the field's text is, whole. */
  readonly whole: number;
}

/** What a header draws at one width: the reading every assertion of `ask-header-sweep.e2e.ts`
 *  and `ask-header-at-width.e2e.ts` is made on. */
export interface Reading {
  /** Each failure of the checks `ask-header-sweep.e2e.ts`'s head names, and of `Drawn.alone`. */
  readonly failures: readonly string[];
  /** Each field of `Drawn.fields` the header draws, by name. */
  readonly fields: Readonly<Record<string, FieldReading>>;
  /** The header's own box. */
  readonly head: Rect;
  /** How many lines the row draws. */
  readonly lines: number;
  /** The row's own box, which is the `@container` a card's layout reads, or null where no row
   *  matches `Drawn.row`. */
  readonly row: Rect | null;
  /** The header's width the reading was taken at, in whole px. */
  readonly width: number;
}

/** One header a page call reads (`readHeader`), as the page receives it: the header, what it
 *  draws there, whether it is a card's, and the widths it is read at, or null where it is read
 *  once, at the width its host draws it. */
interface HeaderRead {
  readonly card: boolean;
  readonly drawn: Drawn;
  readonly header: Element;
  readonly widths: readonly number[] | null;
}

/**
 * The one reader of headers' geometry, run in the page, in one call for all of a row's widths and
 * for every header the row reads at once (`reads`): at each step it sizes the box each sweep sizes
 * to that sweep's next width, and `measure` reads what each header draws there; a header with no
 * widths is read once, at the width its host draws it, and its style is left alone. A header's
 * layout reads its own box's width (`@container`) and nothing else, so headers sized together are
 * each read as a host of that width would draw it alone. A card (`card`), whose lines its
 * `ResizeObserver` chooses (`useCardLineFit`), is read once the first rendering step after it is
 * sized has ended (`drawnFrame`), and the page is given one such step more once the styles are
 * back, so its layout follows before the row goes on. Every other place is laid out by CSS alone,
 * which the reading's first layout read brings up to date, so a step that sizes no card waits for
 * no frame.
 */
export async function readHeader(reads: readonly HeaderRead[]): Promise<Reading[][]> {
  /** The sub-pixel slack two boxes laid side by side meet within. */
  const SLACK = 1;
  /** How much of a truncated name keeps it visible: a letter or two and the ellipsis. */
  const LEAST_TEXT = 12;
  interface Box {
    bottom: number;
    left: number;
    right: number;
    top: number;
  }
  interface Part {
    readonly element: Element;
    readonly name: string;
    /** Placed against a frame outside the header (the urgency notch over the card's top
     *  edge), so the header's edge is not its edge. */
    readonly placed: boolean;
    readonly rects: readonly Box[];
  }

  /** The reader of one header, `node`, which draws `drawn`: `measure` reads it at a width, and
   *  `sizedBox` is the box a sweep sizes for it. */
  const readerOf = (node: Element, drawn: Drawn) => {
    const root = node as HTMLElement;
    /** The box a sweep sizes: the header, or the ancestor whose width its layout reads
     *  (`Drawn.sized`). */
    const sizedBox =
      (drawn.sized === undefined ? null : root.closest<HTMLElement>(drawn.sized)) ?? root;

    const boxOf = ({ bottom, left, right, top }: Box): Box => ({ bottom, left, right, top });
    // A `contents` box draws nothing of its own, so whether it is shown is whether its parent
    // is: `checkVisibility` answers false for any element with no box.
    const shown = (element: Element): boolean =>
      getComputedStyle(element).display === "contents"
        ? element.parentElement === null || shown(element.parentElement)
        : element.checkVisibility({ opacityProperty: true, visibilityProperty: true });
    const drawnAtAll = (rect: Box) => rect.right - rect.left > 0.5 && rect.bottom - rect.top > 0.5;
    // The inset a `clip-path` cuts what a box draws to, as `[top, right, bottom, left]` in px of
    // its border box (`box`), or null where it has none. The header's clips are written as
    // `inset()` in px (`CLIPPED_START` in `AskHeader.tsx`) or in percent of the box (the
    // `sr-only` of a status only a screen reader reads, `inset(50%)`, which draws nothing); any
    // other clip is refused, so a clip the reader cannot read fails the row rather than passing
    // for no clip.
    const insetOf = (clip: string, box: Box): readonly [number, number, number, number] | null => {
      if (clip === "none") return null;
      const lengths = /^inset\(([^)]*)\)(?: border-box)?$/.exec(clip)?.[1]?.trim().split(/\s+/);
      if (lengths === undefined || !lengths.every((length) => /^-?[\d.]+(px|%)?$/.test(length))) {
        throw new Error(`the reader reads a clip-path of inset() in px or % alone, not ${clip}`);
      }
      const along = (length: string, size: number) =>
        length.endsWith("%") ? (Number.parseFloat(length) / 100) * size : Number.parseFloat(length);
      const [top = "0", right = top, bottom = top, left = right] = lengths;
      const height = box.bottom - box.top;
      const width = box.right - box.left;
      return [along(top, height), along(right, width), along(bottom, height), along(left, width)];
    };
    // What of `rect` is drawn: every box between it and the header that clips its overflow cuts
    // it to its own edges, as `truncate` does a name, and every box that clips what it draws to
    // an inset cuts it to that inset: a separator pulled out of the start of its line.
    const clippedBox = (rect: Box, from: Element | null): Box => {
      const kept = boxOf(rect);
      for (let at = from; at !== null && at !== root; at = at.parentElement) {
        const style = getComputedStyle(at);
        const box = at.getBoundingClientRect();
        if (style.overflowX !== "visible") {
          kept.left = Math.max(kept.left, box.left);
          kept.right = Math.min(kept.right, box.right);
        }
        if (style.overflowY !== "visible") {
          kept.top = Math.max(kept.top, box.top);
          kept.bottom = Math.min(kept.bottom, box.bottom);
        }
        const inset = insetOf(style.clipPath, box);
        if (inset !== null) {
          kept.top = Math.max(kept.top, box.top + inset[0]);
          kept.right = Math.min(kept.right, box.right - inset[1]);
          kept.bottom = Math.min(kept.bottom, box.bottom - inset[2]);
          kept.left = Math.max(kept.left, box.left + inset[3]);
        }
      }
      return kept;
    };
    const textRects = (text: Text): Box[] => {
      const range = document.createRange();
      range.selectNodeContents(text);
      return [...range.getClientRects()]
        .map((rect) => clippedBox(rect, text.parentElement))
        .filter(drawnAtAll);
    };
    // Each shown text under `element` that draws words, with the element that draws it.
    const shownTexts = function* (element: Element): Generator<{ parent: Element; text: Text }> {
      const texts = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
        const parent = text.parentElement;
        if (!(text instanceof Text) || text.data.trim() === "" || parent === null) continue;
        // Take visibility and the text's bounds from the same sized header layout.
        if (shown(parent)) yield { parent, text };
      }
    };
    // A part's words in a failure: longer than 28 characters, the first 27 and an ellipsis.
    const cut = (words: string) => (words.length > 28 ? `${words.slice(0, 27)}…` : words);
    // A text run's name in a failure: its words, cut, in quotes.
    const quoted = (words: string) => JSON.stringify(cut(words));
    // The descent of the font `element` draws its words in, read once for every run of one text:
    // a run's baseline is the foot of its text's box less that descent. One canvas measures every
    // width, its font set before each reading.
    const metrics = document.createElement("canvas").getContext("2d");
    const descentOf = (element: Element): number => {
      if (metrics === null) return 0;
      const style = getComputedStyle(element);
      metrics.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      return metrics.measureText("x").fontBoundingBoxDescent;
    };
    const boxRects = (element: Element): Box[] =>
      [...element.getClientRects()]
        .map((rect) => clippedBox(rect, element.parentElement))
        .filter(drawnAtAll);
    // Placed against a frame outside the header - positioned fixed, or absolutely against a box
    // the header does not hold - as the urgency notch is over its card's top edge. A part
    // positioned against a box inside the header is laid out in it, and is held to its edges and
    // its first line's baseline as every other part is.
    const placed = (element: Element) => {
      for (let at: Element | null = element; at !== null && at !== root; at = at.parentElement) {
        const { position } = getComputedStyle(at);
        if (position === "fixed") return true;
        if (position === "absolute") {
          const frame = at instanceof HTMLElement ? at.offsetParent : null;
          if (frame === null || !root.contains(frame)) return true;
        }
      }
      return false;
    };
    // A part drawn as a box rather than as text: a control (whose whole box is where a tap
    // lands), a mark, a pill, and any box that paints a background or a border. A link inside
    // a sentence is text: its box is padded for a tap without moving the line.
    const boxed = (element: Element) => {
      if (element.matches("button, svg, [role='img'], [data-ask-state-label]")) return true;
      const style = getComputedStyle(element);
      if (element.matches("a") && style.display !== "inline") return true;
      const painted = !/^(transparent|rgba\(.*,\s*0\))$/.test(style.backgroundColor);
      const bordered = ["top", "right", "bottom", "left"].some(
        (side) =>
          Number.parseFloat(style.getPropertyValue(`border-${side}-width`)) > 0 &&
          style.getPropertyValue(`border-${side}-style`) !== "none"
      );
      return painted || bordered;
    };
    const say = (element: Element) => {
      // Run in the page by `evaluate`, this is the DOM's own read of the label it names.
      const words = (element.getAttribute("aria-label") ?? element.textContent ?? "")
        .trim()
        .replace(/\s+/g, " ");
      return `${element.tagName.toLowerCase()} "${cut(words)}"`;
    };
    // What a boxed part draws inside its box: its text and its marks.
    const inside = (element: Element, rects: Box[]) => {
      for (const child of element.childNodes) {
        if (child instanceof Text) {
          if (child.data.trim() !== "") rects.push(...textRects(child));
        } else if (child instanceof Element) {
          // Only children drawn at this width contribute to the part's measured bounds.
          if (!shown(child)) continue;
          if (child.matches("svg, [role='img']")) rects.push(...boxRects(child));
          else inside(child, rects);
        }
      }
    };
    // Every drawn part under `element`, in the order the page draws them: each text run, and
    // each boxed part with whatever it draws inside it.
    const parts = (element: Element, found: Part[] = []): Part[] => {
      for (const child of element.childNodes) {
        if (child instanceof Text) {
          const parent = child.parentElement;
          // Read the text's visibility at the same width as its line rectangles.
          if (child.data.trim() === "" || parent === null || !shown(parent)) continue;
          found.push({
            element: parent,
            name: quoted(child.data.trim()),
            placed: placed(parent),
            rects: textRects(child),
          });
        } else if (child instanceof Element) {
          // Only elements drawn in this rendering step contribute to its header parts.
          if (!shown(child)) continue;
          if (boxed(child)) {
            const rects = boxRects(child);
            inside(child, rects);
            found.push({ element: child, name: say(child), placed: placed(child), rects });
          } else {
            parts(child, found);
          }
        }
      }
      return found;
    };
    // Everything `field` draws: its box where it is a boxed part, and every part inside it.
    const drawnIn = (field: Element): Box[] => {
      if (boxed(field)) {
        const rects = boxRects(field);
        inside(field, rects);
        return rects;
      }
      return parts(field).flatMap((part) => part.rects);
    };
    const overlap = (a: Box, b: Box) =>
      Math.min(a.right, b.right) - Math.max(a.left, b.left) > SLACK &&
      Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > SLACK;
    // Whether two spans stand on one line: each starts above where the other ends, by more than
    // the slack two lines meet within.
    const sameLine = (a: Box, b: Box) =>
      Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > SLACK;
    const spanOf = (rects: readonly Box[]): Box => ({
      bottom: Math.max(...rects.map((rect) => rect.bottom)),
      left: Math.min(...rects.map((rect) => rect.left)),
      right: Math.max(...rects.map((rect) => rect.right)),
      top: Math.min(...rects.map((rect) => rect.top)),
    });
    // How much of a field is drawn, against how much of it there is: its text, clipped where
    // it is clipped, or its box where it holds no text.
    const extent = (field: Element) => {
      let drawnWidth = 0;
      let whole = 0;
      const textLines: Box[] = [];
      for (const { parent, text } of shownTexts(field)) {
        const range = document.createRange();
        range.selectNodeContents(text);
        for (const rect of range.getClientRects()) {
          whole += rect.width;
          const kept = clippedBox(rect, parent);
          if (drawnAtAll(kept)) {
            drawnWidth += kept.right - kept.left;
            if (!textLines.some((line) => sameLine(line, kept))) textLines.push(kept);
          }
        }
      }
      if (whole > 0) return { drawn: drawnWidth, textLines: textLines.length, whole };
      const box = clippedBox(field.getBoundingClientRect(), field.parentElement);
      return {
        drawn: drawnAtAll(box) ? box.right - box.left : 0,
        textLines: 0,
        whole: Number.POSITIVE_INFINITY,
      };
    };

    // One reading of the header: at `width` where one is given, else at the width its host
    // draws it.
    const measure = (width: number | null): Reading => {
      const failures: string[] = [];
      const fail = (message: string) => {
        failures.push(message);
      };
      const head = boxOf(root.getBoundingClientRect());
      const all = parts(root);

      for (const [index, a] of all.entries()) {
        for (const b of all.slice(index + 1)) {
          if (a.element.contains(b.element) || b.element.contains(a.element)) continue;
          if (a.rects.some((x) => b.rects.some((y) => overlap(x, y)))) {
            fail(`${a.name} overlaps ${b.name}`);
          }
        }
        if (a.placed) continue;
        for (const rect of a.rects) {
          if (rect.left < head.left - SLACK) fail(`${a.name} crosses the header's left edge`);
          if (rect.right > head.right + SLACK) fail(`${a.name} crosses the header's right edge`);
          if (rect.bottom > head.bottom + SLACK) fail(`${a.name} crosses the header's foot`);
          if (rect.top < head.top - SLACK) fail(`${a.name} crosses the header's top`);
        }
      }

      const row = root.matches(drawn.row) ? root : root.querySelector(drawn.row);
      // The row's lines, each the span of the parts on it: a part opens a line when it starts
      // below the foot of every part on the line above it.
      const lines: Box[] = [];
      if (row === null) {
        fail(`no row matches ${drawn.row}`);
      } else {
        const copy = row.querySelector("[data-copy-ref] button");
        // A part on a line of its own (`Drawn.alone`) is none of the row's: its own check below
        // holds it, and the row's lines are the ones the place draws without it.
        const inRow = all.filter(
          (part) =>
            row.contains(part.element) &&
            part.element.closest("[data-copy-ref]") === null &&
            (drawn.alone === undefined || part.element.closest(drawn.alone) === null) &&
            part.rects.length > 0
        );
        // The copy control holds the row's geometric first line. Grid placement can put the
        // label above provenance even though provenance comes first in DOM order.
        let first: Part | undefined;
        let firstTop = Number.POSITIVE_INFINITY;
        for (const part of inRow) {
          const top = spanOf(part.rects).top;
          if (top < firstTop) {
            first = part;
            firstTop = top;
          }
        }
        const copyPart = all.find((part) => part.element === copy);
        if (copy !== null && first !== undefined && copyPart !== undefined) {
          if (!sameLine(spanOf(copyPart.rects), spanOf(first.rects))) {
            fail(`the copy control is not on the line of ${first.name}`);
          }
        }
        if (row.matches("[data-ask-card-end]")) {
          const kind = row.querySelector(
            ":scope > span:first-child > span:not([aria-hidden]):not([data-ask-card-asked])"
          );
          const kindRects = kind === null ? [] : drawnIn(kind);
          if (kindRects.length > 0 && copyPart !== undefined) {
            const kindSpan = spanOf(kindRects);
            const copySpan = spanOf(copyPart.rects);
            const label = row.querySelector("[data-ask-state-label]");
            if (
              !sameLine(kindSpan, copySpan) ||
              kindSpan.top < copySpan.top - SLACK ||
              kindSpan.bottom > copySpan.bottom + SLACK ||
              kindSpan.right > (label?.getBoundingClientRect().left ?? copySpan.left) + SLACK
            ) {
              fail("the kind is not before state/copy on the first line");
            }
            const selector = drawn.fields.asker;
            const asker = selector === undefined ? null : root.querySelector(selector);
            const nameRects = asker === null ? [] : drawnIn(asker);
            if (nameRects.length > 0) {
              const nameSpan = spanOf(nameRects);
              if (sameLine(kindSpan, nameSpan) && kindSpan.right > nameSpan.left + SLACK) {
                fail("the wide provenance does not follow the kind");
              }
            }
          }
        }
        for (const span of inRow.map((part) => spanOf(part.rects)).sort((a, b) => a.top - b.top)) {
          const line = lines.at(-1);
          if (line === undefined || span.top >= line.bottom - SLACK) {
            lines.push(span);
          } else {
            line.bottom = Math.max(line.bottom, span.bottom);
            line.left = Math.min(line.left, span.left);
            line.right = Math.max(line.right, span.right);
          }
        }
        const at = width ?? sizedBox.getBoundingClientRect().width;
        const band = drawn.lines?.find(([from]) => at >= from);
        if (band !== undefined && (lines.length < band[1] || lines.length > band[2])) {
          fail(
            `the row draws ${lines.length} line${lines.length === 1 ? "" : "s"}, where its place draws ${band[1] === band[2] ? band[1] : `${band[1]} to ${band[2]}`}`
          );
        }
        // A place that draws one line holds every part of the row to it, the copy control's
        // included: each part starts above the foot of every other. The lines counted above take
        // a part centred beside two lines into both - the kind beside an asker's name whose time
        // moved under it - and count them as one.
        if (band?.[2] === 1 && lines.length === 1) {
          const spans = [...inRow, ...(copyPart === undefined ? [] : [copyPart])]
            .filter((part) => part.rects.length > 0)
            .map((part) => spanOf(part.rects));
          const top = Math.max(...spans.map((span) => span.top));
          if (top >= Math.min(...spans.map((span) => span.bottom)) - SLACK) {
            fail("the row's parts stand on more than one line, where its place draws 1");
          }
        }
        // The row's text runs sharing a line with its first measured run stand on that run's
        // baseline, within the slack, whatever the height of the boxes beside them. A run's
        // baseline is the foot of its text's box less its font's descent (`descentOf`), read from
        // the font the page draws it in, so runs of two sizes are read on one measure.
        const runs: { name: string; rect: Box; baseline: number }[] = [];
        for (const { parent, text } of shownTexts(row)) {
          if (parent.closest("[data-copy-ref]") !== null || placed(parent)) continue;
          const descent = descentOf(parent);
          const name = quoted(text.data.trim());
          for (const rect of textRects(text)) {
            runs.push({ baseline: rect.bottom - descent, name, rect });
          }
        }
        const anchor = runs[0];
        if (anchor !== undefined) {
          for (const run of runs.slice(1)) {
            if (!sameLine(run.rect, anchor.rect)) continue;
            const off = run.baseline - anchor.baseline;
            if (Math.abs(off) > SLACK) {
              fail(
                `${run.name} stands ${Math.round(Math.abs(off))} px ${off > 0 ? "below" : "above"} the baseline of ${anchor.name}`
              );
            }
          }
        }
        // No line of the row starts or ends on a dot, and no two dots stand side by side with
        // nothing drawn between them: where a part moves to a line of its own, the dot before it
        // goes with it or out of sight, and no line keeps a dot that separates nothing. The lines
        // are read from what is drawn - each text run and each boxed part, its rects clipped where
        // a box clips them, the copy control's included - and two rects stand on one line where
        // the middle of each is within the other's height: a box taller than the words beside it
        // stands on their line, and words a line apart do not. Each line's parts are read in the
        // order they stand from the left.
        const DOT = quoted("·");
        const middle = (rect: Box) => (rect.top + rect.bottom) / 2;
        const within = (y: number, rect: Box) => y > rect.top - SLACK && y < rect.bottom + SLACK;
        const drawnLines: { anchor: Box; parts: Map<Part, Box> }[] = [];
        const rowRects = all
          .filter((part) => row.contains(part.element))
          .flatMap((part) => part.rects.map((rect) => ({ part, rect })))
          .sort((a, b) => middle(a.rect) - middle(b.rect));
        for (const { part, rect } of rowRects) {
          let line = drawnLines.find(
            ({ anchor }) => within(middle(rect), anchor) && within(middle(anchor), rect)
          );
          if (line === undefined) {
            line = { anchor: rect, parts: new Map() };
            drawnLines.push(line);
          }
          const span = line.parts.get(part);
          line.parts.set(part, span === undefined ? boxOf(rect) : spanOf([span, rect]));
        }
        for (const [index, line] of drawnLines.entries()) {
          const order = [...line.parts]
            .sort(([, a], [, b]) => a.left - b.left)
            .map(([part]) => part.name);
          const which = `line ${index + 1} of the row`;
          if (order[0] === DOT) fail(`${which} starts on "·", before ${order[1] ?? "nothing"}`);
          if (order.length > 1 && order.at(-1) === DOT) {
            fail(`${which} ends on "·", after ${order.at(-2)}`);
          }
          for (const [at, name] of order.entries()) {
            if (at > 0 && name === DOT && order[at - 1] === DOT) {
              fail(`${which} draws "·" beside "·", after ${order[at - 2] ?? "nothing"}`);
            }
          }
        }
      }

      const fields: Record<string, FieldReading> = {};
      for (const [name, selector] of Object.entries(drawn.fields)) {
        const field = root.querySelector(selector);
        if (field === null) {
          fail(`no ${name} is drawn`);
          continue;
        }
        // A required field hidden at this measured width is itself a failure.
        if (!shown(field)) {
          fail(`the ${name} is hidden`);
          continue;
        }
        const { drawn: kept, textLines, whole } = extent(field);
        if (kept <= 0 || kept < Math.min(whole, LEAST_TEXT)) {
          fail(`the ${name} is cut to ${Math.round(kept)} px`);
        }
        const rects = drawnIn(field);
        const span = rects.length === 0 ? null : spanOf(rects);
        fields[name] = {
          drawn: kept,
          lines:
            span === null
              ? []
              : lines.flatMap((line, index) => (sameLine(span, line) ? [index] : [])),
          span,
          textLines,
          whole,
        };
      }

      // A part that stands on a line of its own (`Drawn.alone`): it starts under the foot of the
      // copy control, and nothing else the header draws stands beside it.
      if (drawn.alone !== undefined) {
        const alone = root.querySelector(drawn.alone);
        const own = alone === null ? [] : drawnIn(alone);
        if (alone === null || own.length === 0) {
          fail(`no ${drawn.alone} is drawn`);
        } else {
          const span = spanOf(own);
          for (const part of all) {
            if (alone.contains(part.element) || part.element.contains(alone)) continue;
            if (part.rects.some((rect) => sameLine(rect, span))) {
              fail(`${part.name} stands beside ${drawn.alone}`);
            }
          }
          const copy = root.querySelector("[data-copy-ref] button");
          if (copy !== null && span.top < copy.getBoundingClientRect().bottom - SLACK) {
            fail(`${drawn.alone} starts above the copy control's foot`);
          }
        }
      }

      if (drawn.kindAboveQuestion !== undefined) {
        const body = root.closest("[data-ask-body]");
        const words = root.querySelector(":scope > [data-ask-card-words]");
        const end = root.querySelector(":scope > [data-ask-card-end]");
        const dot = body?.querySelector("[data-ask-bullet] > i");
        const kind = [...(end?.querySelectorAll("span") ?? [])].find(
          (span) => span.childElementCount === 0 && span.textContent === drawn.kindAboveQuestion
        );
        if (
          !root.matches("[data-ask-card-row]") ||
          body === null ||
          words === null ||
          end === null ||
          dot == null ||
          kind === undefined
        ) {
          fail("the card's first line draws no row, body, words, end, bullet or kind");
        } else {
          const line = root.getBoundingClientRect().width;
          const taken = words.getBoundingClientRect();
          const over = end.getBoundingClientRect().bottom - taken.top;
          if (Math.abs(taken.width - line) > 1) {
            fail(`the words take ${Math.round(taken.width)} px of the ${Math.round(line)} px row`);
          }
          if (over > 0.5) {
            fail(`the end's foot stands ${over.toFixed(1)} px under the words' top`);
          }
          const bullet = dot.getBoundingClientRect();
          const named = kind.getBoundingClientRect();
          const off = (bullet.top + bullet.bottom - named.top - named.bottom) / 2;
          if (Math.abs(off) > 1) {
            fail(`the dot's centre stands ${off.toFixed(1)} px from the kind's`);
          }
        }
      }

      return {
        failures,
        fields,
        head,
        lines: lines.length,
        row: row === null ? null : boxOf(row.getBoundingClientRect()),
        width: width ?? Math.round(sizedBox.getBoundingClientRect().width),
      };
    };

    return { measure, sizedBox };
  };

  // A card's `ResizeObserver` runs in the first rendering step after its box changes size, and
  // the card draws the lines it chose in that same step (`flushSync` in `useCardLineFit`). A task
  // queued from that step's animation frame callback runs once the step has ended, so a reading
  // made then reads what the step drew. With `page.clock` installed, the page's
  // `requestAnimationFrame` and `setTimeout` follow the clock's callbacks, which need not span
  // browser rendering (`nextFrames` in `frames.ts`); Playwright 1.64.1 keeps the native ones bound
  // in `__pwClock.builtins`. `evaluate` sends this function alone, so the wait stays inside it.
  const clock = Reflect.get(window, "__pwClock") as
    | {
        builtins?: {
          requestAnimationFrame?: typeof requestAnimationFrame;
          setTimeout?: typeof setTimeout;
        };
      }
    | undefined;
  const nativeFrame = clock?.builtins?.requestAnimationFrame;
  const nativeTimeout = clock?.builtins?.setTimeout;
  if (
    reads.some(({ card }) => card) &&
    (clock !== undefined || Reflect.get(Date, "isFake") === true) &&
    (typeof nativeFrame !== "function" || typeof nativeTimeout !== "function")
  ) {
    throw new Error(
      "readHeader: installed page clock lacks a bound native requestAnimationFrame or setTimeout"
    );
  }
  const frame = nativeFrame ?? requestAnimationFrame.bind(window);
  const later = nativeTimeout ?? setTimeout.bind(window);
  const drawnFrame = (): Promise<void> => {
    const drawn = Promise.withResolvers<void>();
    frame(() => later(drawn.resolve, 0));
    return drawn.promise;
  };

  // Each header with its reader, its readings, and its sized box's own inline style, which the
  // reading puts back however it ends.
  const sweeps = reads.map(({ card, drawn, header, widths }) => {
    const { measure, sizedBox } = readerOf(header, drawn);
    const readings: Reading[] = [];
    return { card, measure, readings, sizedBox, style: sizedBox.getAttribute("style"), widths };
  });
  const steps = Math.max(1, ...sweeps.map(({ widths }) => widths?.length ?? 1));
  try {
    for (let step = 0; step < steps; step += 1) {
      // The headers this step reads: each sweep at its next width while it has one, and a header
      // with no widths at its host's, at the first step alone.
      const due = sweeps.flatMap((sweep) => {
        const width = sweep.widths === null ? (step === 0 ? null : undefined) : sweep.widths[step];
        return width === undefined ? [] : [{ sweep, width }];
      });
      for (const { sweep, width } of due) {
        if (width === null) continue;
        sweep.sizedBox.style.width = `${width}px`;
        sweep.sizedBox.style.maxWidth = "none";
        sweep.sizedBox.style.minWidth = "0px";
        sweep.sizedBox.style.flex = "none";
      }
      if (due.some(({ sweep }) => sweep.card)) await drawnFrame();
      for (const { sweep, width } of due) sweep.readings.push(sweep.measure(width));
    }
    return sweeps.map(({ readings }) => readings);
  } finally {
    const sized = sweeps.filter(({ widths }) => widths !== null);
    for (const { sizedBox, style } of sized) {
      if (style === null) sizedBox.removeAttribute("style");
      else sizedBox.setAttribute("style", style);
    }
    if (sized.some(({ card }) => card)) await drawnFrame();
  }
}
