export type Lines = readonly (readonly [from: number, least: number, most: number])[];

export interface Drawn {
  readonly alone?: string;
  readonly fields: Readonly<Record<string, string>>;
  readonly kindAboveQuestion?: string;
  readonly lines?: Lines;
  readonly row: string;
  readonly sized?: string;
}

export interface Rect {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

export interface FieldReading {
  readonly drawn: number;
  readonly lines: readonly number[];
  readonly span: Rect | null;
  readonly textLines: number;
  readonly whole: number;
}

export interface Reading {
  readonly failures: readonly string[];
  readonly fields: Readonly<Record<string, FieldReading>>;
  readonly head: Rect;
  readonly lines: number;
  readonly row: Rect | null;
  readonly width: number;
}

interface HeaderRead {
  readonly card: boolean;
  readonly drawn: Drawn;
  readonly header: Element;
  readonly widths: readonly number[] | null;
}

export async function readHeader(reads: readonly HeaderRead[]): Promise<Reading[][]> {
  const SLACK = 1;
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
    readonly placed: boolean;
    readonly rects: readonly Box[];
  }

  const readerOf = (node: Element, drawn: Drawn) => {
    const root = node as HTMLElement;
    const sizedBox =
      (drawn.sized === undefined ? null : root.closest<HTMLElement>(drawn.sized)) ?? root;

    const boxOf = ({ bottom, left, right, top }: Box): Box => ({ bottom, left, right, top });
    const shown = (element: Element): boolean =>
      getComputedStyle(element).display === "contents"
        ? element.parentElement === null || shown(element.parentElement)
        : element.checkVisibility({ opacityProperty: true, visibilityProperty: true });
    const drawnAtAll = (rect: Box) => rect.right - rect.left > 0.5 && rect.bottom - rect.top > 0.5;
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
    const shownTexts = function* (element: Element): Generator<{ parent: Element; text: Text }> {
      const texts = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
        const parent = text.parentElement;
        if (!(text instanceof Text) || text.data.trim() === "" || parent === null) continue;
        if (shown(parent)) yield { parent, text };
      }
    };
    const cut = (words: string) => (words.length > 28 ? `${words.slice(0, 27)}…` : words);
    const quoted = (words: string) => JSON.stringify(cut(words));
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
      const words = (element.getAttribute("aria-label") ?? element.textContent ?? "")
        .trim()
        .replace(/\s+/g, " ");
      return `${element.tagName.toLowerCase()} "${cut(words)}"`;
    };
    const inside = (element: Element, rects: Box[]) => {
      for (const child of element.childNodes) {
        if (child instanceof Text) {
          if (child.data.trim() !== "") rects.push(...textRects(child));
        } else if (child instanceof Element && shown(child)) {
          if (child.matches("svg, [role='img']")) rects.push(...boxRects(child));
          else inside(child, rects);
        }
      }
    };
    const parts = (element: Element, found: Part[] = []): Part[] => {
      for (const child of element.childNodes) {
        if (child instanceof Text) {
          const parent = child.parentElement;
          if (child.data.trim() === "" || parent === null || !shown(parent)) continue;
          found.push({
            element: parent,
            name: quoted(child.data.trim()),
            placed: placed(parent),
            rects: textRects(child),
          });
        } else if (child instanceof Element && shown(child)) {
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
    const sameLine = (a: Box, b: Box) =>
      Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > SLACK;
    const spanOf = (rects: readonly Box[]): Box => ({
      bottom: Math.max(...rects.map((rect) => rect.bottom)),
      left: Math.min(...rects.map((rect) => rect.left)),
      right: Math.max(...rects.map((rect) => rect.right)),
      top: Math.min(...rects.map((rect) => rect.top)),
    });
    const drawnFrames = (part: Element): Element[] =>
      getComputedStyle(part).display === "contents"
        ? [...part.children].flatMap(drawnFrames)
        : [part];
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

    const measure = (width: number | null): Reading => {
      const failures: string[] = [];
      const fail = (message: string) => {
        failures.push(message);
      };
      const frames = drawnFrames(root);
      if (frames.length === 0) throw new Error(`${say(root)} stands around no drawn part`);
      const head = spanOf(frames.map((frame) => boxOf(frame.getBoundingClientRect())));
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
      const lines: Box[] = [];
      if (row === null) {
        fail(`no row matches ${drawn.row}`);
      } else {
        const copy = row.querySelector("[data-copy-ref] button");
        const inRow = all.filter(
          (part) =>
            row.contains(part.element) &&
            part.element.closest("[data-copy-ref]") === null &&
            (drawn.alone === undefined || part.element.closest(drawn.alone) === null) &&
            part.rects.length > 0
        );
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
        if (band?.[2] === 1 && lines.length === 1) {
          const spans = [...inRow, ...(copyPart === undefined ? [] : [copyPart])]
            .filter((part) => part.rects.length > 0)
            .map((part) => spanOf(part.rects));
          const top = Math.max(...spans.map((span) => span.top));
          if (top >= Math.min(...spans.map((span) => span.bottom)) - SLACK) {
            fail("the row's parts stand on more than one line, where its place draws 1");
          }
        }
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

  const sweeps = reads.map(({ card, drawn, header, widths }) => {
    const { measure, sizedBox } = readerOf(header, drawn);
    const readings: Reading[] = [];
    return { card, measure, readings, sizedBox, style: sizedBox.getAttribute("style"), widths };
  });
  const steps = Math.max(1, ...sweeps.map(({ widths }) => widths?.length ?? 1));
  try {
    for (let step = 0; step < steps; step += 1) {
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
