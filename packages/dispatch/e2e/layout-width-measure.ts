/** The width rule's instrument, run in the page: `measureWidths` reads how the page and body
 *  frames share the window (allocation), the column's space, insets and capped blocks, the
 *  intrinsic width of a block that did not grow, read on a hidden copy, and the elements of a part
 *  whose width the reader sets (`ListPart`). `page.evaluate` serializes it into the page, so it
 *  closes over nothing and this module imports nothing. `e2e/layout-measure.ts` keeps the other
 *  instrument, `measureLayout`: sideways scrolling, clipping and counted groups. */

export interface HorizontalBox {
  readonly left: number;
  readonly right: number;
}

export interface FrameReading {
  readonly viewport: number;
  readonly clientWidth: number;
  readonly rem: number;
  readonly page: HorizontalBox;
  readonly body: HorizontalBox;
  readonly rail: number;
  readonly sidebar: number;
  readonly comment: number;
  readonly contents: number;
}

/** One element of a part whose width the reader sets (`data-keeps-width`), read in its place by
 *  the width rule's `c-width` reading (`WidthReadingOptions.parts`): an element inside the part
 *  that is in flow, at least 240 px wide, and generates a box whose display is not `inline`.
 *  The page reads what the rule needs of it, and `judgeListParts`
 *  (`e2e/layout-judges.ts`) judges it: whether its content width (condition 2) holds is judged
 *  there, from `contentWidth`. */
export interface ListPart {
  /** A stable path from the column, as a block's (`blockKeyOf`). */
  readonly key: string;
  /** The name from `selectorOf`. */
  readonly selector: string;
  /** Whether the element is a row of the part: it matches the part's `row`. */
  readonly row: boolean;
  /** The border-box width. */
  readonly width: number;
  /** The content width of the layout parent, the nearest ancestor that generates a box (past any
   *  `display: contents`), read inside any scrollbar. */
  readonly parentWidth: number;
  /** The max-content border-box width, read on a hidden copy (`contentWidthOf`), only for an
   *  element that `fixed` holds or that `passes` neither condition. */
  readonly contentWidth?: number;
  readonly intrinsicError?: string;
  /** The fixed length that holds the element's width: the first of its computed `width`,
   *  `inline-size`, `max-width` and `max-inline-size` that holds one, alone or as a branch of
   *  `min()` or `clamp()`, within 1 px of its sized width, in CSS px. */
  readonly fixed?: { readonly property: string; readonly length: number };
  /** The condition the element holds, if any: `parent`, its border box with each margin that is
   *  not `auto` fills its parent's content box within 1 px (condition 1); `line`, as a flex or
   *  grid item, its own flex line or grid row fills it so (condition 3). */
  readonly passes?: "parent" | "line";
}

export interface WidthReading {
  /** In-flow boxes at least 480 px wide inside the column. The key is a stable path across
   *  loads. The selector is the name from `selectorOf`. Parts marked `data-keeps-width` are excluded. */
  readonly blocks: readonly {
    readonly key: string;
    readonly selector: string;
    readonly width: number;
    /** The max-content border-box width, read only for a block that did not grow. */
    readonly contentWidth?: number;
    readonly intrinsicError?: string;
    /** The parent this block fills, and whether normal block flow gives the block its width. */
    readonly fillingParent?: {
      readonly key: string;
      readonly blockFlow: boolean;
      readonly autoWidth: boolean;
      readonly noMaxWidth: boolean;
    };
  }[];
  readonly column?: {
    readonly space: HorizontalBox;
    readonly content: HorizontalBox;
    readonly inset?: number;
  };
  readonly caps: readonly {
    readonly selector: string;
    readonly width: number;
    readonly parentWidth: number;
  }[];
  readonly overlays: readonly { readonly selector: string; readonly width: number }[];
  readonly frames?: FrameReading;
  readonly insets?: readonly {
    readonly selector: string;
    readonly content: HorizontalBox;
    readonly space: HorizontalBox;
    readonly expected: number;
  }[];
  readonly allocationErrors?: readonly string[];
  readonly panelOverlaps?: readonly {
    readonly selector: string;
    readonly columnRight: number;
    readonly panelLeft: number;
  }[];
  readonly missing: readonly string[];
  /** The elements of the part `WidthReadingOptions.parts` names, read only when it is given. */
  readonly parts?: readonly ListPart[];
}

export interface WidthReadingOptions {
  readonly expectColumn?: boolean;
  /** The 2560 px block widths by key, supplied only for the 3840 px comparison. */
  readonly grownFrom?: Readonly<Record<string, number>>;
  /** The parts of a column part whose width the reader sets (`data-keeps-width`), read in its
   *  place (the width rule's `c-width` reading): `within` is that part, `row` a row of it. */
  readonly parts?: { readonly within: string; readonly row: string };
}

/** Reads the width rule inside the page. Like `measureLayout`, this closes over nothing. */
export function measureWidths({
  expectColumn = false,
  grownFrom,
  parts,
}: WidthReadingOptions = {}): WidthReading {
  const viewport = window.innerWidth;
  const columnMarker = "[data-page-column]";
  const detailsMarker = '[data-testid="desktop-margin-shell"][data-details]';
  const column = document.querySelector(columnMarker);
  const missing: string[] = [];
  const blocks: WidthReading["blocks"][number][] = [];
  const caps: WidthReading["caps"][number][] = [];
  const overlays: WidthReading["overlays"][number][] = [];
  const listParts: ListPart[] = [];
  const reading: WidthReading = { blocks, caps, missing, overlays };
  const wide = viewport >= 1280;
  const newPage = document.querySelector("[data-issue-page]") !== null;
  if (!wide && !newPage) return reading;
  const boxOf = (el: Element | null): DOMRect | undefined => {
    if (!el?.checkVisibility({ visibilityProperty: true })) return undefined;
    const box = el.getBoundingClientRect();
    return box.width > 0 && box.height > 0 ? box : undefined;
  };
  const pixels = (value: string): number => Number.parseFloat(value) || 0;
  const contentBox = (box: DOMRect, style: CSSStyleDeclaration): HorizontalBox => {
    return {
      left: box.left + window.scrollX + pixels(style.borderLeftWidth) + pixels(style.paddingLeft),
      right:
        box.right + window.scrollX - pixels(style.borderRightWidth) - pixels(style.paddingRight),
    };
  };
  // getComputedStyle().width returns used pixels even for auto and percentages. Typed OM
  // preserves the computed value, and conversion accepts only a pure length, not a percentage.
  const pureLength = (el: Element, property: "width" | "max-width"): number | undefined => {
    const value = el.computedStyleMap?.().get(property);
    if (value === undefined || !(value instanceof CSSNumericValue)) return undefined;
    try {
      const length = value.to("px");
      return length.unit === "px" ? length.value : undefined;
    } catch {
      return undefined;
    }
  };
  // A pure-length width holds a box at that width, except as the starting size of an item that
  // grows along a physically horizontal flex main axis: `width: 0; flex-grow: 1` beside a key
  // takes all the room the key leaves. Such an item's layout width can exceed the border box
  // its width gives it, so the width is not its upper bound. Its max-width is read on its own.
  const widthCaps = (
    el: Element,
    style: CSSStyleDeclaration,
    holderStyle: CSSStyleDeclaration
  ): boolean => {
    const width = pureLength(el, "width");
    if (width === undefined) return false;
    // Rows follow the writing mode's inline axis; columns follow its block axis.
    const horizontalMainAxis =
      holderStyle.writingMode === "horizontal-tb"
        ? holderStyle.flexDirection === "row" || holderStyle.flexDirection === "row-reverse"
        : holderStyle.flexDirection === "column" || holderStyle.flexDirection === "column-reverse";
    const growsHorizontally =
      (holderStyle.display === "flex" || holderStyle.display === "inline-flex") &&
      horizontalMainAxis &&
      Number.parseFloat(style.flexGrow) > 0;
    if (!growsHorizontally) return true;
    const edges =
      pixels(style.paddingLeft) +
      pixels(style.paddingRight) +
      pixels(style.borderLeftWidth) +
      pixels(style.borderRightWidth);
    // A border-box width smaller than the padding and borders still draws them whole.
    const borderBox = style.boxSizing === "border-box";
    const declared = borderBox ? Math.max(width, edges) : width + edges;
    // Resolved width excludes transforms: scaling a fixed box is not flex growth.
    const used = pixels(style.width);
    const laidOut = borderBox ? Math.max(used, edges) : used + edges;
    return laidOut - declared <= 1;
  };
  const selectorOf = (el: Element): string => {
    for (const name of ["data-testid", "id", "aria-label", "data-control", "role"]) {
      // The DOM's own attribute, read in the page by `page.evaluate` after the row settled.
      const value = el.getAttribute(name);
      if (value) return `[${name}=${JSON.stringify(value)}]`;
    }
    const tag = el.tagName.toLowerCase();
    const classes = [...el.classList].slice(0, 3).map((name) => `.${CSS.escape(name)}`);
    return `${tag}${classes.join("")}`;
  };

  const columnBox = boxOf(column);
  const details = viewport > 761 ? boxOf(document.querySelector(detailsMarker)) : undefined;
  if (expectColumn && columnBox === undefined) missing.push(columnMarker);
  const panelOverlaps: NonNullable<WidthReading["panelOverlaps"]>[number][] = [];
  for (const selector of [detailsMarker, "[data-issue-sidebar-slot]"]) {
    const panel = document.querySelector(selector);
    const box = boxOf(panel);
    // Internal sidebars are part of the measured column, not another external gutter.
    if (panel === null || column?.contains(panel) || box === undefined || columnBox === undefined)
      continue;
    if (selector === detailsMarker && viewport <= 761) continue;
    if (selector !== detailsMarker && (!newPage || viewport < 1280)) continue;
    if (
      box.left < columnBox.right &&
      columnBox.left < box.right &&
      box.top < columnBox.bottom &&
      columnBox.top < box.bottom
    ) {
      panelOverlaps.push({
        selector,
        columnRight: columnBox.right + window.scrollX,
        panelLeft: box.left + window.scrollX,
      });
    }
  }
  const signInCardSelector = 'main > section:has(a[href="/auth/start"])';
  const overlaySelector = [
    '[role="dialog"]',
    '[data-testid="inbox-drawer"]',
    detailsMarker,
    '[role="menu"]',
    '[role="tooltip"]',
    '[data-control="selection-bar"]',
    '[data-testid="connection-pill"]',
    signInCardSelector,
  ].join(", ");
  const occurrences = new Map<string, number>();
  for (const el of document.querySelectorAll(overlaySelector)) {
    const box = boxOf(el);
    if (box === undefined) continue;
    // The overlay's own role attribute, read in the page by `page.evaluate` after the row settled.
    const role = el.getAttribute("role");
    // Keep repeated, unnamed boxes separate. Labelled instances match even if the order changes.
    const selector = el.matches(signInCardSelector)
      ? "main > section (sign-in card)"
      : selectorOf(el) +
        (el.hasAttribute("role") && el.hasAttribute("aria-label")
          ? `[role=${JSON.stringify(role)}]`
          : "");
    const count = (occurrences.get(selector) ?? 0) + 1;
    occurrences.set(selector, count);
    overlays.push({
      selector: count === 1 ? selector : `${selector} (${count})`,
      width: box.width,
    });
  }
  if (column === null || columnBox === undefined) return { ...reading, panelOverlaps };

  // A rail or pane takes its width from the page whatever its height: the sticky Contents pane is
  // as tall as the window less the band and the columns' drop (`--issue-columns-drop`), which is
  // 0 px while a sidebar fold taller than the window stands above the columns, and it still holds
  // its width beside the column then.
  const roomOf = (el: Element): number =>
    el.checkVisibility({ visibilityProperty: true }) ? el.getBoundingClientRect().width : 0;
  const totalWidth = (selectors: string): number =>
    [...document.querySelectorAll(selectors)].reduce((sum, el) => sum + roomOf(el), 0);
  let space = {
    left: totalWidth(
      '[data-testid="app-shell"] > aside[aria-label="Navigation"]:not([role="dialog"]), ' +
        '[data-testid="sidebar-rail"], [data-testid="icon-rail"], [data-testid="issue-contents"]:not([role="dialog"])'
    ),
    right:
      document.documentElement.clientWidth -
      totalWidth(
        '[data-testid="margin-rail"], [data-testid="desktop-margin-shell"]:not([data-details])'
      ) -
      (details?.width ?? 0),
  };
  let frames: FrameReading | undefined;
  const allocationErrors: string[] = [];
  const insets: NonNullable<WidthReading["insets"]>[number][] = [];
  let inset = 24;
  if (newPage) {
    const pageFrame = boxOf(document.querySelector("[data-page-frame]"));
    const bodyFrame = boxOf(document.querySelector("[data-body-frame]"));
    const sidebarElement = document.querySelector("[data-issue-sidebar-slot]");
    const sidebarBox = boxOf(sidebarElement);
    const rem = pixels(getComputedStyle(document.documentElement).fontSize);
    const rail = totalWidth('[data-testid="icon-rail"]');
    const contents = totalWidth('[data-testid="issue-contents"]:not([role="dialog"])');
    // A sidebar above the body, inside this column, or out of flow reserves no horizontal room.
    const sidebarStyle = sidebarElement === null ? undefined : getComputedStyle(sidebarElement);
    const beside =
      viewport >= 1280 &&
      sidebarElement !== null &&
      sidebarBox !== undefined &&
      !column.contains(sidebarElement) &&
      !sidebarElement.contains(column) &&
      sidebarStyle?.position !== "fixed" &&
      sidebarStyle?.position !== "absolute" &&
      sidebarBox.top < columnBox.bottom &&
      columnBox.top < sidebarBox.bottom;
    const sidebar = beside ? sidebarBox.width : 0;
    const comment = details?.width ?? 0;
    if (pageFrame === undefined) missing.push("[data-page-frame]");
    if (bodyFrame === undefined) missing.push("[data-body-frame]");
    if (pageFrame !== undefined && bodyFrame !== undefined) {
      const horizontal = (box: DOMRect): HorizontalBox => ({
        left: box.left + window.scrollX,
        right: box.right + window.scrollX,
      });
      frames = {
        viewport,
        clientWidth: document.documentElement.clientWidth,
        rem,
        rail,
        sidebar,
        comment,
        contents,
        page: horizontal(pageFrame),
        body: horizontal(bodyFrame),
      };
      inset = pageFrame.width >= 48 * rem ? 24 : 14;
      space = {
        left: bodyFrame.left + window.scrollX + rail + contents,
        right: bodyFrame.right + window.scrollX,
      };
      const near = (actual: number, expected: number, what: string) => {
        if (Math.abs(actual - expected) > 1)
          allocationErrors.push(`${what}: measured ${actual} px, expected ${expected} px`);
      };
      if (rem !== 16) allocationErrors.push(`root font: measured ${rem} px, expected 16 px`);
      near(pageFrame.left, 0, "P left edge (rail-inclusive)");
      // An open modal sheet locks the page's scroll (`useDialog`'s `scrollLock`): the body's
      // `overflow: hidden` takes the classic scrollbar away, so `clientWidth` grows by its width,
      // and the lock pads the body's right by that same width so the page under the sheet stays
      // where it was. P is read against the page's room before the lock.
      const lockGutter =
        document.body.style.overflow === "hidden"
          ? Number.parseFloat(document.body.style.paddingRight || "0")
          : 0;
      near(
        pageFrame.width,
        document.documentElement.clientWidth - lockGutter - comment,
        "P allocation"
      );
      near(bodyFrame.left, pageFrame.left, "B left edge (rail-inclusive)");
      const fixture = document.querySelector("[data-layout-proof-allocation]");
      const fixtureWidth = boxOf(fixture)?.width ?? 0;
      near(bodyFrame.width, pageFrame.width - sidebar - fixtureWidth, "B allocation");
      const expectedRail = viewport >= 768 ? 56 : 0;
      near(rail, expectedRail, "navigation rail");
      const addInset = (el: Element, selector: string, room: HorizontalBox) => {
        const box = boxOf(el);
        if (box !== undefined)
          insets.push({
            selector,
            content: contentBox(box, getComputedStyle(el)),
            space: room,
            expected: inset,
          });
      };
      const outerRoom = {
        left: pageFrame.left + window.scrollX + rail,
        right: pageFrame.right + window.scrollX,
      };
      for (const selector of [
        "[data-identity-block]",
        "[data-issue-header-inset]",
        "[data-issue-view-row]",
        "[data-sidebar-fold-band]",
      ]) {
        const boxes = [...document.querySelectorAll(selector)];
        if (
          boxes.length === 0 &&
          selector !== "[data-sidebar-fold-band]" &&
          selector !== "[data-issue-header-inset]"
        )
          missing.push(selector);
        for (const el of boxes) addInset(el, selector, outerRoom);
      }
      if (
        sidebarElement !== null &&
        sidebarBox !== undefined &&
        !sidebarElement.hasAttribute("data-sidebar-fold")
      ) {
        const style = getComputedStyle(sidebarElement);
        addInset(sidebarElement, "[data-issue-sidebar-slot]", {
          left: sidebarBox.left + window.scrollX + pixels(style.borderLeftWidth),
          right: sidebarBox.right + window.scrollX - pixels(style.borderRightWidth),
        });
      }
    }
  }
  // Both widths load the same route, data and state. CSS reflow changes the boxes, not their
  // DOM order, so the child indices from the column identify the element across fresh loads.
  const blockKeyOf = (el: Element): string => {
    let key = "";
    for (
      let node: Element | null = el;
      node !== null && node !== column;
      node = node.parentElement
    ) {
      let index = 0;
      for (
        let sibling = node.previousElementSibling;
        sibling !== null;
        sibling = sibling.previousElementSibling
      ) {
        index += 1;
      }
      key = `/${node.localName}:${index}${key}`;
    }
    return key;
  };
  const contentWidthOf = (
    el: Element,
    parent: Element
  ): {
    contentWidth?: number;
    intrinsicError?: string;
  } => {
    const copy = el.cloneNode(true) as HTMLElement;
    copy.removeAttribute("id");
    for (const child of copy.querySelectorAll("[id]")) child.removeAttribute("id");
    copy.setAttribute("inert", "");
    copy.setAttribute("aria-hidden", "true");
    copy.style.cssText +=
      ";position:absolute!important;visibility:hidden!important;pointer-events:none!important;" +
      "width:max-content!important;inline-size:max-content!important;" +
      "max-width:none!important;max-inline-size:none!important;" +
      "min-width:0!important;min-inline-size:0!important;flex:none!important;" +
      "left:0!important;right:auto!important;top:0!important;bottom:auto!important";
    // Same inherited and container-query context; read and remove before the next frame.
    parent.append(copy);
    try {
      const style = getComputedStyle(copy);
      const invalid =
        style.maxWidth !== "none" ||
        style.maxInlineSize !== "none" ||
        pixels(style.minWidth) !== 0 ||
        pixels(style.minInlineSize) !== 0 ||
        style.flexShrink !== "0" ||
        /(^|\s)(size|inline-size|strict)(\s|$)/.test(style.contain) ||
        copy.scrollWidth > copy.clientWidth + 1;
      const width = copy.getBoundingClientRect().width;
      if (invalid || !Number.isFinite(width) || width <= 0)
        return {
          intrinsicError: `invalid intrinsic copy: width ${width}, max-width ${style.maxWidth}, max-inline-size ${style.maxInlineSize}, contain ${style.contain}, scroll ${copy.scrollWidth}/${copy.clientWidth}`,
        };
      return { contentWidth: width };
    } finally {
      copy.remove();
    }
  };
  // The width rule's `c-width` reading takes each element of a part whose width the reader sets
  // in its place. A fixed length is one in a unit that follows neither the window, a
  // container nor the parent: a percentage, a viewport or container unit, a `calc()` sum and a
  // keyword are proportional bounds or no length, which the rule does not name.
  const fixedLength =
    /^-?(\d+\.?\d*|\.\d+)(e[+-]?\d+)?(px|cm|mm|q|in|pt|pc|em|rem|ex|rex|ch|rch|cap|rcap|ic|ric|lh|rlh)$/i;
  // A fixed length in CSS px: `em` by the element's own font size, `rem` by the root's, any other
  // unit as Typed OM converts it. A computed value holds its lengths in px already, so a unit
  // Typed OM cannot convert alone (`ch` and the other font units) is skipped, not guessed.
  const fixedPixels = (text: string, style: CSSStyleDeclaration): number | undefined => {
    const unit = fixedLength.exec(text)?.[3]?.toLowerCase();
    if (unit === undefined) return undefined;
    const value = Number.parseFloat(text);
    if (unit === "px") return value;
    if (unit === "em") return value * pixels(style.fontSize);
    if (unit === "rem") return value * pixels(getComputedStyle(document.documentElement).fontSize);
    try {
      return new CSSUnitValue(value, unit).to("px").value;
    } catch {
      return undefined;
    }
  };
  // The fixed lengths a computed value holds: the value itself when it is one, else each argument
  // of a top-level `min()` or `clamp()` that is one, split at the commas outside any parenthesis.
  const fixedLengthsOf = (value: string, style: CSSStyleDeclaration): number[] => {
    const single = fixedPixels(value, style);
    if (single !== undefined) return [single];
    const inner = /^(?:min|clamp)\((.*)\)$/i.exec(value)?.[1];
    if (inner === undefined) return [];
    const branches: string[] = [];
    let depth = 0;
    let start = 0;
    for (let index = 0; index < inner.length; index += 1) {
      const char = inner[index];
      if (char === "(") depth += 1;
      else if (char === ")") depth -= 1;
      else if (char === "," && depth === 0) {
        branches.push(inner.slice(start, index));
        start = index + 1;
      }
      // The call closed before the value's end, so the value is no top-level call.
      if (depth < 0) return [];
    }
    branches.push(inner.slice(start));
    return branches.flatMap((branch) => {
      const length = fixedPixels(branch.trim(), style);
      return length === undefined ? [] : [length];
    });
  };
  // The first fixed length that holds the element's width: one its sized width (the border box
  // under `box-sizing: border-box`, else the content box) stands within 1 px of. Typed OM keeps
  // the computed value; `getComputedStyle().width` is the used width in px, a length for any box.
  const bindingLengthOf = (
    el: Element,
    style: CSSStyleDeclaration,
    width: number
  ): ListPart["fixed"] => {
    const computed = el.computedStyleMap?.();
    const sized =
      style.boxSizing === "border-box"
        ? width
        : width -
          pixels(style.paddingLeft) -
          pixels(style.paddingRight) -
          pixels(style.borderLeftWidth) -
          pixels(style.borderRightWidth);
    for (const property of ["width", "inline-size", "max-width", "max-inline-size"]) {
      const value = computed?.get(property)?.toString().trim() ?? "";
      for (const length of fixedLengthsOf(value, style))
        if (Math.abs(sized - length) <= 1) return { length, property };
    }
    return undefined;
  };
  // An element's border box with each horizontal margin that is not `auto`: an auto margin takes
  // what the line leaves, so it fills nothing of its own.
  const marginBoxOf = (el: Element, width: number): number => {
    const style = getComputedStyle(el);
    const computed = el.computedStyleMap?.();
    let margins = 0;
    for (const [property, used] of [
      ["margin-left", style.marginLeft],
      ["margin-right", style.marginRight],
    ] as const)
      if (computed?.get(property)?.toString() !== "auto") margins += pixels(used);
    return width + margins;
  };
  // The boxes a flex or grid container lays out: its in-flow children that generate a box, with
  // the children of a `display: contents` child in its place.
  const itemsOf = (holder: Element): Element[] =>
    [...holder.children].flatMap((child) => {
      const style = getComputedStyle(child);
      if (style.display === "contents") return itemsOf(child);
      if (style.display === "none" || style.position === "absolute" || style.position === "fixed")
        return [];
      return [child];
    });
  // Whether the element's own flex line or grid row fills its container's content box within
  // 1 px: the items whose vertical extent meets the element's, with their margins that are not
  // `auto` and the gaps between them. A column flex stacks its items, so there the line is the
  // element alone.
  const fillsLine = (
    el: Element,
    box: DOMRect,
    holderStyle: CSSStyleDeclaration,
    holder: Element,
    parentWidth: number
  ): boolean => {
    if (!["flex", "inline-flex", "grid", "inline-grid"].includes(holderStyle.display)) return false;
    const line = itemsOf(holder).flatMap((item) => {
      const itemBox = item.getBoundingClientRect();
      const onLine =
        item === el ||
        (itemBox.height > 0
          ? Math.min(itemBox.bottom, box.bottom) - Math.max(itemBox.top, box.top) > 0.5
          : itemBox.top >= box.top - 0.5 && itemBox.top <= box.bottom + 0.5);
      return onLine ? [marginBoxOf(item, itemBox.width)] : [];
    });
    const gap = holderStyle.columnGap === "normal" ? 0 : pixels(holderStyle.columnGap);
    const filled = line.reduce((sum, width) => sum + width, 0) + gap * (line.length - 1);
    return Math.abs(filled - parentWidth) <= 1;
  };
  // What the rule reads of one element of the part. Only an element a fixed length holds, or one
  // that holds neither condition 1 nor 3, is read against its own words, so most clone nothing.
  const listPartOf = (
    el: Element,
    parent: Element,
    style: CSSStyleDeclaration,
    box: DOMRect,
    holder: Element,
    holderStyle: CSSStyleDeclaration
  ): Omit<ListPart, "key" | "row" | "selector"> => {
    const borderLeft = pixels(holderStyle.borderLeftWidth);
    const borderRight = pixels(holderStyle.borderRightWidth);
    // A classic scrollbar stands between the border and the padding, and takes its width from
    // the content box.
    const scrollbar =
      holder instanceof HTMLElement
        ? Math.max(
            0,
            holder.offsetWidth -
              holder.clientWidth -
              Math.round(borderLeft) -
              Math.round(borderRight)
          )
        : 0;
    const parentWidth =
      holder.getBoundingClientRect().width -
      borderLeft -
      borderRight -
      scrollbar -
      pixels(holderStyle.paddingLeft) -
      pixels(holderStyle.paddingRight);
    const width = box.width;
    const fixed = bindingLengthOf(el, style, width);
    const passes =
      Math.abs(marginBoxOf(el, width) - parentWidth) <= 1
        ? "parent"
        : fillsLine(el, box, holderStyle, holder, parentWidth)
          ? "line"
          : undefined;
    const intrinsic = fixed !== undefined || passes === undefined ? contentWidthOf(el, parent) : {};
    return { ...intrinsic, fixed, parentWidth, passes, width };
  };

  // A data table sizes its own columns and cells. Exclude its subtree, not the page block
  // that wraps it, which can still cap the column's content (as on Pipeline).
  const tableSelector = "table, [role~='table'], [role~='grid']";
  const excluded = new Set<Element>();
  // A part whose width the reader sets is read in its place: its own elements, from 240 px.
  const walked = parts === undefined ? column : column.querySelector(parts.within);
  if (parts !== undefined && walked === null) missing.push(parts.within);
  const floor = parts === undefined ? 480 : 240;
  for (const el of walked?.querySelectorAll("*") ?? []) {
    const parent = el.parentElement;
    if (parent === null) continue;
    const style = getComputedStyle(el);
    if (
      excluded.has(parent) ||
      el.matches(tableSelector) ||
      el.hasAttribute("data-keeps-width") ||
      style.position === "absolute" ||
      style.position === "fixed" ||
      style.cssFloat !== "none"
    ) {
      excluded.add(el);
      continue;
    }
    // Length caps do not set a non-replaced inline box's width (e.g. an Answers option's
    // prose span). A display: contents element has no box, but its children still count.
    if (style.display === "inline" || style.display === "contents") continue;
    const box = boxOf(el);
    if (box === undefined || box.width < floor) continue;
    const selector = selectorOf(el);
    const key = blockKeyOf(el);
    // A display:contents wrapper has no parent content box of its own.
    let holder = parent;
    let holderStyle = getComputedStyle(holder);
    while (holderStyle.display === "contents" && holder.parentElement !== null) {
      holder = holder.parentElement;
      holderStyle = getComputedStyle(holder);
    }
    if (parts !== undefined) {
      listParts.push({
        ...listPartOf(el, parent, style, box, holder, holderStyle),
        key,
        row: el.matches(parts.row),
        selector,
      });
      continue;
    }
    const content = contentBox(holder.getBoundingClientRect(), holderStyle);
    const parentWidth = content.right - content.left;
    const baseline = grownFrom?.[key];
    let intrinsic: { contentWidth?: number; intrinsicError?: string } = {};
    let fillingParent: WidthReading["blocks"][number]["fillingParent"];
    if (baseline !== undefined && box.width - baseline < 1) {
      intrinsic = contentWidthOf(el, parent);
      const scrollX = window.scrollX;
      if (
        Math.abs(box.left + scrollX - content.left) <= 1 &&
        Math.abs(box.right + scrollX - content.right) <= 1
      ) {
        const blockFlow =
          (holderStyle.display === "block" || holderStyle.display === "flow-root") &&
          /^(block|flow-root|flex|grid|table|list-item|-webkit-box)( |$)/.test(style.display);
        const computed = blockFlow ? el.computedStyleMap?.() : undefined;
        const width = computed?.get("width");
        const maxWidth = computed?.get("max-width");
        const maxInlineSize = computed?.get("max-inline-size");
        fillingParent = {
          autoWidth: width instanceof CSSKeywordValue && width.value === "auto",
          blockFlow,
          key: blockKeyOf(holder),
          noMaxWidth:
            maxWidth instanceof CSSKeywordValue &&
            maxWidth.value === "none" &&
            maxInlineSize instanceof CSSKeywordValue &&
            maxInlineSize.value === "none",
        };
      }
    }
    blocks.push({ ...intrinsic, fillingParent, key, selector, width: box.width });
    if (
      parentWidth - box.width > 1 &&
      (pureLength(el, "max-width") !== undefined || widthCaps(el, style, holderStyle))
    ) {
      caps.push({ parentWidth, selector, width: box.width });
    }
  }
  return {
    ...reading,
    column: { content: contentBox(columnBox, getComputedStyle(column)), space, inset },
    frames,
    insets,
    allocationErrors,
    panelOverlaps,
    parts: parts === undefined ? undefined : listParts,
  };
}
