export interface LayoutBreach {
  readonly kind: "page-scroll" | "box-scroll" | "clipped" | "group-over-cap" | "capped-column";
  readonly where: string;
  readonly detail: string;
  readonly text: string;
  readonly locator: string;
}

export type LayoutBreachKind = LayoutBreach["kind"] | "group-missing";

export const LAYOUT_WIDTHS = [360, 900, 1280, 1440, 1920] as const;

export const WIDE_WIDTHS = [2560, 3840] as const;

export interface LayoutReading {
  readonly viewport: number;
  readonly elements: number;
  readonly contentElements: number;
  readonly groups: readonly string[];
  readonly columns?: number;
  readonly pastRoom?: readonly string[];
  readonly breaches: readonly LayoutBreach[];
}

export interface LayoutReadOptions {
  readonly column: boolean;
}

export function measureLayout({ column }: LayoutReadOptions): LayoutReading {
  const root = document.documentElement;
  const viewport = root.clientWidth;
  const PICTURE = "img, picture, video, canvas";
  const PICTURE_OR_ICON = `${PICTURE}, svg`;
  const CODE_OR_PICTURE = `pre, ${PICTURE_OR_ICON}`;
  const SCROLLS_FOR = "pre, table, [role='table'], [role='grid'], [data-layout-scroll='board']";
  const MAP_BOX = "[data-layout-scroll='map']";
  type Span = { readonly left: number; readonly right: number };
  const SLACK = 1;

  const label = (el: Element): string => {
    const id = el.id === "" ? "" : `#${el.id}`;
    // The DOM's own attribute, read in the page by `page.evaluate` after the row settled.
    const testId = el.getAttribute("data-testid");
    // The DOM's own attribute, read in the page by `page.evaluate` after the row settled.
    const name = el.getAttribute("aria-label");
    // The DOM's own attribute, read in the page by `page.evaluate` after the row settled.
    const group = el.getAttribute("data-layout-group");
    return (
      el.tagName.toLowerCase() +
      id +
      (testId === null ? "" : `[data-testid="${testId}"]`) +
      (group === null ? "" : `[data-layout-group="${group}"]`) +
      (name === null ? "" : `[aria-label="${name.slice(0, 40)}"]`)
    );
  };
  const path = (el: Element): string => {
    const parts: string[] = [];
    for (
      let at: Element | null = el;
      at !== null && at !== document.body && parts.length < 4;
      at = at.parentElement
    ) {
      parts.unshift(label(at));
    }
    return parts.join(" > ");
  };
  const textOf = (el: Element): string =>
    ((el as HTMLElement).innerText ?? el.textContent ?? "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 80);
  const REGION = "[data-testid='main-content']";
  const locatorOf = (el: Element): string => {
    const attributes = ["data-testid", "data-layout-group", "aria-label"];
    const named = el.closest(attributes.map((attribute) => `[${attribute}]`).join(", "));
    if (named !== null && named !== el && named.matches(REGION)) return path(el);
    for (const attribute of attributes) {
      // The DOM's own attribute, read in the page by `page.evaluate` after the row settled.
      const value = named?.getAttribute(attribute);
      if (value !== null && value !== undefined) return `[${attribute}=${JSON.stringify(value)}]`;
    }
    return path(el);
  };

  const all = [...document.body.querySelectorAll("*")];
  const styles = new Map<Element, CSSStyleDeclaration>();
  for (const el of all) styles.set(el, getComputedStyle(el));
  const styleOf = (el: Element): CSSStyleDeclaration => styles.get(el) ?? getComputedStyle(el);
  const paddingX = (style: CSSStyleDeclaration): number =>
    Number.parseFloat(style.paddingLeft) + Number.parseFloat(style.paddingRight);
  const shown = (el: Element): boolean =>
    el.getClientRects().length > 0 && el.checkVisibility({ visibilityProperty: true });
  const visuallyHidden = (el: Element): boolean => {
    const box = el.getBoundingClientRect();
    return (
      (box.width <= SLACK && box.height <= SLACK) ||
      styleOf(el).clip === "rect(0px, 0px, 0px, 0px)" ||
      styleOf(el).clipPath === "inset(50%)"
    );
  };
  const clamps = (style: CSSStyleDeclaration): boolean =>
    style.webkitLineClamp !== "none" && style.webkitLineClamp !== "";
  const holderOf = (el: Element): Element | "fixed" | "page" => {
    let style = styleOf(el);
    if (style.position === "fixed") return "fixed";
    let needsContainingBlock = style.position === "absolute";
    for (let at = el.parentElement; at !== null && at !== document.body; at = at.parentElement) {
      style = styleOf(at);
      if (needsContainingBlock) {
        const containing =
          style.position !== "static" ||
          style.transform !== "none" ||
          style.filter !== "none" ||
          style.perspective !== "none" ||
          /paint|layout|strict|content/.test(style.contain);
        if (!containing) continue;
        needsContainingBlock = false;
      }
      if (style.overflowX !== "visible") return at;
      if (style.position === "fixed") return "fixed";
      if (style.position === "absolute") needsContainingBlock = true;
    }
    return "page";
  };
  const clipperOf = (el: Element): Element | null => {
    const holder = holderOf(el);
    return typeof holder === "string" ? null : holder;
  };
  const ownTextSpan = (el: Element): Span | null => {
    let left = Number.POSITIVE_INFINITY;
    let right = Number.NEGATIVE_INFINITY;
    for (const node of el.childNodes) {
      if (node.nodeType !== Node.TEXT_NODE || (node.textContent ?? "").trim() === "") continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const rect of range.getClientRects()) {
        if (rect.width === 0) continue;
        left = Math.min(left, rect.left);
        right = Math.max(right, rect.right);
      }
    }
    return left === Number.POSITIVE_INFINITY ? null : { left, right };
  };
  const ownTextOutside = (el: Element, fits: (span: Span) => boolean): Span | null => {
    if (styleOf(el).overflowX !== "visible") return null;
    const span = ownTextSpan(el);
    return span === null || fits(span) ? null : span;
  };
  const heldByCodeOrPicture = (el: Element): boolean => {
    const holder = el.parentElement?.closest(CODE_OR_PICTURE);
    if (holder === null || holder === undefined) return false;
    return holder.matches(PICTURE_OR_ICON) || styleOf(holder).overflowX !== "visible";
  };
  const inLinesOf = (el: Element, clipper: Element): boolean => {
    for (let at: Element | null = el; at !== null && at !== clipper; at = at.parentElement) {
      const display = styleOf(at).display;
      if (display !== "inline" && display !== "contents") return false;
    }
    return true;
  };
  const clampCutsBare = (box: Element, node: Node): boolean => {
    const edge = box.getBoundingClientRect();
    const hidesALine = box.scrollHeight > box.clientHeight + SLACK;
    const visibleRects = (of: Node): DOMRect[] => {
      const range = document.createRange();
      range.selectNodeContents(of);
      return [...range.getClientRects()].filter(
        (rect) => rect.width > 0 && rect.top < edge.bottom - SLACK && rect.bottom > edge.top + SLACK
      );
    };
    const lines = visibleRects(box);
    if (lines.length === 0) return false;
    const lastTop = Math.max(...lines.map((rect) => rect.top));
    return visibleRects(node).some(
      (rect) =>
        (!hidesALine || rect.bottom <= lastTop + SLACK) &&
        (rect.right > edge.right + SLACK || rect.left < edge.left - SLACK)
    );
  };
  const outermostOf = (elements: readonly Element[]): Element[] => {
    const among = new Set(elements);
    return elements.filter((el) => el.parentElement === null || !among.has(el.parentElement));
  };

  const breaches: LayoutBreach[] = [];
  const report = (
    kind: LayoutBreach["kind"],
    el: Element,
    detail: string,
    locator = locatorOf(el)
  ): void => {
    breaches.push({ detail, kind, locator, text: textOf(el), where: path(el) });
  };

  const pageWidth = Math.max(root.scrollWidth, document.body.scrollWidth);
  if (pageWidth > viewport + SLACK) {
    const past = all.filter(
      (el) =>
        shown(el) &&
        el.getBoundingClientRect().right + window.scrollX > viewport + SLACK &&
        holderOf(el) === "page"
    );
    const outermost = outermostOf(past);
    for (const el of outermost) {
      const inside = past.filter((other) => el.contains(other));
      const deepest = inside.filter(
        (other) => !inside.some((inner) => inner !== other && other.contains(inner))
      );
      report(
        "page-scroll",
        el,
        `page ${pageWidth}px in a ${viewport}px viewport; this element ends at ` +
          `${Math.round(el.getBoundingClientRect().right)}px; deepest: ` +
          deepest
            .slice(0, 3)
            .map((other) => `${label(other)} ${JSON.stringify(textOf(other).slice(0, 40))}`)
            .join(", "),
        locatorOf(deepest[0] ?? el)
      );
    }
    if (outermost.length === 0) {
      report(
        "page-scroll",
        root,
        `page ${pageWidth}px in a ${viewport}px viewport, and no element ends past it`,
        "html"
      );
    }
  }

  const scrollers = new Set<Element>();
  for (const el of all) {
    const style = styleOf(el);
    const scrolls = style.overflowX === "auto" || style.overflowX === "scroll";
    if (!scrolls || !shown(el) || visuallyHidden(el)) continue;
    if (el.scrollWidth <= el.clientWidth + SLACK) continue;
    scrollers.add(el);
    if (el.closest("pre") !== null || el.matches(SCROLLS_FOR)) continue;
    const box = el.getBoundingClientRect();
    const left = box.left + el.clientLeft;
    const right = left + el.clientWidth;
    const runsPast = (edges: Span, contentRight = edges.right): boolean =>
      contentRight > right + SLACK || edges.left < left - SLACK;
    const textRunsPast = (holder: Element): boolean => {
      const text = ownTextSpan(holder);
      return text !== null && runsPast(text);
    };
    const overflowingDescendants = [...el.querySelectorAll("*")].filter((inner) => {
      if (!shown(inner) || clipperOf(inner) !== el) return false;
      const edges = inner.getBoundingClientRect();
      return styleOf(inner).overflowX === "visible"
        ? runsPast(edges, Math.max(edges.right, edges.left + inner.scrollWidth))
        : runsPast(edges);
    });
    const overflowSources = overflowingDescendants.filter(
      (inner) =>
        !overflowingDescendants.some((other) => other !== inner && inner.contains(other)) ||
        textRunsPast(inner)
    );
    const ownText = textRunsPast(el);
    const isExemptOverflowSource = (inner: Element): boolean => {
      if (el.matches(MAP_BOX)) return true;
      const holder = inner.closest(SCROLLS_FOR);
      if (holder !== null && el.contains(holder)) return true;
      const picture = inner.closest(PICTURE);
      if (picture === null) return false;
      return (
        el.scrollWidth <= picture.getBoundingClientRect().width + paddingX(styleOf(el)) + SLACK
      );
    };
    const allOverflowIsExempt =
      !ownText && overflowSources.length > 0 && overflowSources.every(isExemptOverflowSource);
    if (allOverflowIsExempt) continue;
    const causes = overflowSources.filter((inner) => !isExemptOverflowSource(inner));
    report(
      "box-scroll",
      el,
      `holds ${el.scrollWidth}px in a ${el.clientWidth}px box; past its edges: ` +
        [...(ownText || overflowSources.length === 0 ? ["its own text"] : []), ...causes.map(label)]
          .slice(0, 3)
          .join(", ")
    );
  }

  const reportedCut = new Set<Element>();
  const cutInside = new Set<Element>();
  for (const el of all) {
    if (!shown(el) || visuallyHidden(el) || heldByCodeOrPicture(el)) continue;
    const clipper = clipperOf(el);
    if (clipper === null || scrollers.has(clipper) || visuallyHidden(clipper)) continue;
    const box = el.getBoundingClientRect();
    if (box.width === 0) continue;
    const edge = clipper.getBoundingClientRect();
    const clipStyle = styleOf(clipper);
    const inline = styleOf(el).display === "inline";
    const within = (span: Span) =>
      span.right <= edge.right + SLACK && span.left >= edge.left - SLACK;
    if (within(box)) {
      if (clipStyle.textOverflow !== "ellipsis" || clamps(clipStyle) || inline) continue;
      const text = ownTextOutside(el, within);
      if (text === null) continue;
      cutInside.add(clipper);
      reportedCut.add(el);
      report(
        "clipped",
        el,
        `its own text spans ${Math.round(text.left)}-${Math.round(text.right)}px inside ${path(clipper)} at ${Math.round(edge.left)}-${Math.round(edge.right)}px, a box whose ellipsis stands in for its own inline text alone`
      );
      continue;
    }
    const parent = el.parentElement;
    if (parent !== null && parent !== clipper && reportedCut.has(parent)) {
      reportedCut.add(el);
      continue;
    }
    cutInside.add(clipper);
    const picture = el.matches(PICTURE_OR_ICON);
    const markedByClipper =
      clipStyle.textOverflow === "ellipsis" || (clamps(clipStyle) && !clampCutsBare(clipper, el));
    if (inLinesOf(el, clipper) && !picture && markedByClipper) continue;
    reportedCut.add(el);
    report(
      "clipped",
      el,
      `spans ${Math.round(box.left)}-${Math.round(box.right)}px inside ${path(clipper)} at ${Math.round(edge.left)}-${Math.round(edge.right)}px`
    );
  }

  for (const el of all) {
    const style = styleOf(el);
    if (style.overflowX !== "hidden" && style.overflowX !== "clip") continue;
    if (cutInside.has(el) || !shown(el) || visuallyHidden(el)) continue;
    if (style.textOverflow === "ellipsis" || el.closest(PICTURE_OR_ICON) !== null) continue;
    if (el.scrollWidth <= el.clientWidth + SLACK) continue;
    if (clamps(style) && !clampCutsBare(el, el)) continue;
    report("clipped", el, `its content is ${el.scrollWidth}px in a ${el.clientWidth}px box`);
  }

  const cutAtViewport = new Set<Element>();
  for (const el of all) {
    if (!shown(el) || visuallyHidden(el) || heldByCodeOrPicture(el)) continue;
    const holder = holderOf(el);
    if (typeof holder !== "string") continue;
    const box = el.getBoundingClientRect();
    const shift = holder === "page" ? window.scrollX : 0;
    const extent = holder === "page" ? pageWidth : viewport;
    const onPage = (span: Span) => span.right + shift > 0 && span.left + shift < extent;
    if (box.width === 0 || !onPage(box)) continue;
    const pastEdges = (span: Span) => ({
      left: span.left + shift < -SLACK,
      right: holder === "fixed" && span.right > viewport + SLACK,
    });
    const boxPast = pastEdges(box);
    const boxCut = boxPast.left || boxPast.right;
    if (boxCut) cutAtViewport.add(el);
    const parent = el.parentElement;
    if (parent !== null && cutAtViewport.has(parent)) continue;
    const text = boxCut
      ? null
      : ownTextOutside(el, (span) => {
          const past = pastEdges(span);
          return !onPage(span) || (!past.left && !past.right);
        });
    if (!boxCut && text === null) continue;
    const what = text === null ? "it" : "its own text";
    const span = text ?? box;
    const past = pastEdges(span);
    report(
      "clipped",
      el,
      `${what} spans ${Math.round(span.left)}-${Math.round(span.right)}px in a ${viewport}px viewport` +
        (holder === "fixed" ? ", on a fixed layer" : "") +
        (past.left ? `; ${what} starts left of the viewport, where no scroll reaches` : "") +
        (past.right ? `; ${what} runs past the viewport's right edge` : "")
    );
  }

  const groups = new Set<string>();
  for (const group of document.querySelectorAll("[data-layout-group]")) {
    const entries = [...group.children].filter(
      (child) => shown(child) && !child.hasAttribute("data-layout-more")
    ).length;
    if (entries > 0) groups.add(group.getAttribute("data-layout-group") ?? "");
    // The DOM's own attribute, read in the page by `page.evaluate` after the row settled.
    const declared = group.getAttribute("data-layout-max");
    const max = declared === null ? 10 : Number(declared);
    if (declared !== null && !(/^\d+$/.test(declared) && max >= 1 && max <= 10)) {
      report(
        "group-over-cap",
        group,
        `declares the cap ${JSON.stringify(declared)}; a cap is a whole number from 1 to 10`
      );
      continue;
    }
    const marked = [...group.children].filter((child) => child.hasAttribute("data-layout-more"));
    if (marked.length > 1) {
      report(
        "group-over-cap",
        group,
        `marks ${marked.length} children data-layout-more; a group has one "+N" control`
      );
      continue;
    }
    if (group.hasAttribute("data-layout-open")) continue;
    if (entries > max) {
      report("group-over-cap", group, `shows ${entries} entries; the cap is ${max}`);
    }
  }

  const content = document.querySelector(REGION);
  let columns: number | undefined;
  let pastRoom: readonly string[] = [];
  if (column) {
    let compared = 0;
    const past: string[] = [];
    const regionLeft =
      content === null
        ? 0
        : content.getBoundingClientRect().left +
          content.clientLeft +
          Number.parseFloat(styleOf(content).paddingLeft);
    const regionRight =
      content === null ? 0 : regionLeft + content.clientWidth - paddingX(styleOf(content));
    const BLOCK_LEVEL = ["block", "flow-root", "list-item", "flex", "grid", "-webkit-box"];
    const BLOCK_CONTAINER = ["block", "flow-root", "list-item"];
    const STRETCH = ["normal", "stretch", "legacy"];
    const OWN_WIDTH = `${PICTURE_OR_ICON}, audio, embed, object, iframe, input, select, textarea, button, legend`;
    const inFlow = (style: CSSStyleDeclaration): boolean =>
      style.float === "none" && style.position !== "absolute" && style.position !== "fixed";
    const laidOut = (box: Element): Element[] =>
      [...box.children].flatMap((child) =>
        styleOf(child).display === "contents" ? laidOut(child) : [child]
      );
    const placing = (box: Element, child: Element): "across" | "unstretched" | "own" => {
      const outer = styleOf(box);
      if (BLOCK_CONTAINER.includes(outer.display)) return "across";
      const self = styleOf(child);
      const centred =
        Number.parseFloat(self.marginLeft) > 0 && Number.parseFloat(self.marginRight) > 0;
      if (outer.display === "flex" && outer.flexDirection.startsWith("column")) {
        const align = self.alignSelf === "auto" ? outer.alignItems : self.alignSelf;
        return STRETCH.includes(align) && !centred ? "across" : "unstretched";
      }
      const tracks = outer.gridTemplateColumns
        .replace(/\[[^\]]*\]/g, " ")
        .trim()
        .split(/\s+/);
      if (outer.display === "grid" && tracks.length === 1 && outer.gridAutoFlow.startsWith("row")) {
        const justify = self.justifySelf === "auto" ? outer.justifyItems : self.justifySelf;
        return STRETCH.includes(justify) && !centred ? "across" : "unstretched";
      }
      return "own";
    };
    const readColumns = (box: Element): void => {
      const room = box.clientWidth - paddingX(styleOf(box));
      for (const child of laidOut(box)) {
        const style = styleOf(child);
        if (!BLOCK_LEVEL.includes(style.display) || !inFlow(style) || child.matches(OWN_WIDTH)) {
          continue;
        }
        if (!shown(child) || visuallyHidden(child)) continue;
        const edges = child.getBoundingClientRect();
        if (edges.left < regionLeft - SLACK || edges.right > regionRight + SLACK) {
          past.push(
            `${path(child)} spans ${Math.round(edges.left)}-${Math.round(edges.right)}px past ` +
              `the room at ${Math.round(regionLeft)}-${Math.round(regionRight)}px`
          );
          continue;
        }
        const indent = box === content ? 0 : Math.max(0, Number.parseFloat(style.marginLeft) || 0);
        const place = placing(box, child);
        const cap = style.maxWidth.endsWith("px")
          ? Number.parseFloat(style.maxWidth)
          : Number.POSITIVE_INFINITY;
        if (place === "across" || (place === "unstretched" && edges.width >= cap - SLACK)) {
          compared += 1;
          if (edges.width + indent < room - SLACK) {
            report(
              "capped-column",
              child,
              `${Math.round(edges.width)}px wide in ${Math.round(room)}px of room in ${label(box)}: ` +
                "remove the fixed maximum width from this container"
            );
            continue;
          }
        }
        readColumns(child);
      }
    };
    if (content !== null && shown(content)) {
      let parent = content.parentElement;
      while (parent !== null && styleOf(parent).display === "contents") {
        parent = parent.parentElement;
      }
      const own = content.getBoundingClientRect();
      let space = Number.POSITIVE_INFINITY;
      if (parent !== null) {
        const gap = Number.parseFloat(styleOf(parent).columnGap) || 0;
        space = parent.clientWidth - paddingX(styleOf(parent));
        for (const sibling of laidOut(parent)) {
          const style = styleOf(sibling);
          if (sibling === content || !inFlow(style) || !shown(sibling)) continue;
          const box = sibling.getBoundingClientRect();
          if (visuallyHidden(sibling) || box.bottom <= own.top || box.top >= own.bottom) continue;
          space -=
            box.width +
            Number.parseFloat(style.marginLeft) +
            Number.parseFloat(style.marginRight) +
            gap;
        }
      }
      if (own.width < space - SLACK) {
        report(
          "capped-column",
          content,
          `${Math.round(own.width)}px wide in the ${Math.round(space)}px its parent leaves ` +
            "beside navigation and open panels: remove the fixed maximum width from this container"
        );
      } else {
        readColumns(content);
      }
    }
    columns = compared;
    pastRoom = past;
  }
  const contentElements = content === null ? 0 : content.querySelectorAll("*").length;
  return {
    breaches,
    ...(columns === undefined ? {} : { columns, pastRoom }),
    contentElements,
    elements: all.length,
    groups: [...groups],
    viewport,
  };
}
