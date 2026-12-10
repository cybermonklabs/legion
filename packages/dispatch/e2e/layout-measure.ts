/** The layout rule's instrument (`packages/dispatch/web/src/AGENTS.md`, "Layout";
 *  dispatch://INFRA-5200): what a page breaks of the rule, read off the live DOM. `measureLayout`
 *  runs inside the page (`page.evaluate(measureLayout)`), so it is self-contained: it closes over
 *  nothing and imports nothing, and every helper is declared inside it. It reads sideways only: a
 *  box cut at its bottom, or one that scrolls down, is no breach of the rule.
 *
 *  It reports scrolling, clipping and group breaches:
 *  - `page-scroll`: the document is wider than the viewport, so the page scrolls sideways. One
 *    breach for each outermost element that runs past the viewport's right edge with no ancestor
 *    to hold it - an element inside a box that clips or scrolls is that box's, never the page's,
 *    and one on a fixed layer adds nothing to the page's width.
 *  - `box-scroll`: a box whose `overflow-x` is `auto` or `scroll` holds content wider than
 *    itself, so the box scrolls sideways. It is exempt only when everything that runs past its
 *    edges is, or sits in, a code block (`pre`; a `code` in a line of prose is none), a data table
 *    (`table`, `role=table`, `role=grid`), a board's lanes (a box marked
 *    `data-layout-scroll="board"`) or one picture (`img`, `picture`, `video`, `canvas`) the box
 *    scrolls no further than (with its own padding), or when the box is a code block scrolling its
 *    own lines, a data table's own box, the board box or an issue map's own box (a box marked
 *    `data-layout-scroll="map"`). The map's mark excuses that box alone: a box around a map is held
 *    to the rule, as is a box inside one. Anything else that overflows - a row of chips next to a
 *    table, a strip of pictures narrow or wide, a picture pushed past the box by what stands beside
 *    it, an icon's `svg`, the box's own text - makes it a breach.
 *  - `clipped`: something is cut off at a side with no sign of it, in one of four ways.
 *    - An element runs past the left or right edge of the ancestor that clips it (`overflow-x`
 *      `hidden` or `clip`): only the outermost such element is reported, since its children are
 *      cut because it is. That ancestor's ellipsis excuses a plain `inline` element that draws
 *      in the ancestor's own lines - every element between them is `inline` too - whose text it
 *      stands in for, and nothing else: a span in a block or a flex item draws in that box's
 *      lines, which the ellipsis does not reach (`text-overflow` is not inherited), a chip
 *      (`inline-flex`), an `inline-block` or a block that runs past is pushed out of its row
 *      (point 2 of the rule), a picture loses the part the ellipsis does not stand in for, and an
 *      element's own ellipsis is cut away with the rest. A line clamp excuses only its last
 *      visible line, and only when it hides a line below the box: only then does it draw its
 *      ellipsis there.
 *    - A box that clips holds more than its width of its own content (`scrollWidth` past
 *      `clientWidth`), which is how a line of text is cut, with no `text-overflow: ellipsis`; or,
 *      for a line-clamped box, a line runs past its side that the clamp's ellipsis does not mark:
 *      one above its last visible line, or any line when the clamp hides none. A code block is
 *      such a box too: it may scroll its lines, not cut them.
 *    - An element that no ancestor clips, or its own text where it does not clip that text
 *      itself (`overflow-x: visible`), starts left of the viewport, where no scroll reaches.
 *    - An element on a fixed layer, which no ancestor clips, or its own text where it does not
 *      clip that text itself, runs past either side of the viewport: a fixed layer adds nothing
 *      to the page's width, so it is cut, not scrolled.
 *    Only the outermost element cut at the viewport is reported, and only one partly in view:
 *    one wholly outside it is not drawn at all. Skipped: a screen-reader-only element (a box of a
 *    pixel, an empty `clip`, `clip-path: inset(50%)`), what a picture holds and what a code block
 *    that clips or scrolls its own lines holds, which is that block's or that picture's to cut (a
 *    code block whose overflow is visible cuts nothing, so what it holds is read as any element),
 *    a picture's own drawing (an `svg` cuts what it draws past its box), and an element whose
 *    containing block is outside the ancestor, which does not clip it (an absolutely positioned
 *    element above its positioned ancestor, a fixed one).
 *  - `group-over-cap`: a group marked `data-layout-group` shows more entries than its
 *    `data-layout-max` (10 when unset), unless the reader opened it (`data-layout-open`). Each
 *    direct child the group draws is one entry, but for the one control marked
 *    `data-layout-more` that opens the rest. It is a breach too, however many it shows, when it
 *    declares a cap that is not a whole number from 1 to 10, or when more than one of its children
 *    is marked `data-layout-more`.
 *
 *  An element is read only where it draws (`checkVisibility`): the content of a closed
 *  `<details>` keeps a box in Chromium, and is no breach.
 *
 *  Each breach names its element by a `locator`, which a failing row prints: the nearest
 *  `data-testid`, `data-layout-group` or `aria-label` on the element or above it, else the
 *  element's path.
 *
 *  `elements` and `contentElements` count what it read, the page and the page's own region, so a
 *  caller can refuse a blank page: a page that drew nothing breaks nothing, and that is not a
 *  pass. `groups` names every `data-layout-group` on the page that shows one of its entries, so
 *  a caller can require the groups a page must mark: a hidden copy of a list marks nothing. */
export interface LayoutBreach {
  readonly kind: "page-scroll" | "box-scroll" | "clipped" | "group-over-cap";
  /** A short CSS path to the element, the outermost of its four last parts first. */
  readonly where: string;
  /** The numbers: widths and edges in CSS pixels, or the entry count and the cap. */
  readonly detail: string;
  /** The element's own text, cut to 80 characters, so a reader can find it on the screen. */
  readonly text: string;
  /** A stable locator a failing row names it by: the nearest `data-testid`, `data-layout-group`
   *  or `aria-label` on its element or above it, else the element's path. A page-scroll breach is
   *  named by the deepest element past the viewport, its cause. */
  readonly locator: string;
}

/** What a reading can break: the four kinds the measure reports, and a group the route must mark
 *  and the page does not. */
export type LayoutBreachKind = LayoutBreach["kind"] | "group-missing";

/** 360 and 900 px sample phone and tablet layouts. At 1280, 1440, 1920, 2560 and 3840 px the
 *  check measures space, column insets and capped blocks. It compares exempt boxes at 1440 and
 *  3840 px. See `ISSUE_PAGE_WIDTHS` in `layout-routes.ts` for the new issue page's extra samples. */
export const LAYOUT_WIDTHS = [360, 900, 1280, 1440, 1920, 2560, 3840] as const;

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
 *  Verification v42 of INFRA-6938, `c-width` (`WidthReadingOptions.parts`): an element inside the
 *  part that is in flow, at least 240 px wide, and generates a box whose display is not `inline`.
 *  The page reads what the verification's rule needs of it, and `judgeListParts`
 *  (`e2e/layout-check.ts`) judges it: whether its content width (condition 2) holds is judged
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
   *  place (Verification v42 of INFRA-6938, `c-width`): `within` is that part, `row` a row of it. */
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
  // Verification v42 of INFRA-6938 (`c-width`) reads each element of a part whose width the
  // reader sets in its place. A fixed length is one in a unit that follows neither the window, a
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

export interface LayoutReading {
  /** The width of the window the page was read in, in CSS pixels: `window.innerWidth`, which a
   *  classic scrollbar does not take from, so a row that draws one reads the width it asked for.
   *  The breaches below read the root's client width, the room the page has beside the scrollbar. */
  readonly viewport: number;
  /** How many elements under `body` it read. */
  readonly elements: number;
  /** How many of them are in the page's own region (`[data-testid="main-content"]`), the shell
   *  around it left out: what a route's floor (`minElements`) is read against. */
  readonly contentElements: number;
  /** The name of every `data-layout-group` on the page, once each. */
  readonly groups: readonly string[];
  readonly breaches: readonly LayoutBreach[];
}

export function measureLayout(): LayoutReading {
  const root = document.documentElement;
  // The room the page draws in: the window less a classic scrollbar, where one is drawn.
  const viewport = root.clientWidth;
  const PICTURE = "img, picture, video, canvas";
  const PICTURE_OR_ICON = `${PICTURE}, svg`;
  const CODE_OR_PICTURE = `pre, ${PICTURE_OR_ICON}`;
  const SCROLLS_FOR = "pre, table, [role='table'], [role='grid'], [data-layout-scroll='board']";
  const MAP_BOX = "[data-layout-scroll='map']";
  /** A line's or a box's horizontal extent. */
  type Span = { readonly left: number; readonly right: number };
  /** One pixel of slack on every edge: a box's edges are fractional, its scroll sizes whole. */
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
  const locatorOf = (el: Element): string => {
    const attributes = ["data-testid", "data-layout-group", "aria-label"];
    const named = el.closest(attributes.map((attribute) => `[${attribute}]`).join(", "));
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
  /** Whether `el` draws: not `display: none` and not hidden, by `visibility` or by a closed
   *  `<details>` (whose content keeps a box in Chromium, so a box alone does not say it shows). */
  const shown = (el: Element): boolean =>
    el.getClientRects().length > 0 && el.checkVisibility({ visibilityProperty: true });
  /** A screen-reader-only element is clipped to a pixel on purpose. */
  const visuallyHidden = (el: Element): boolean => {
    const box = el.getBoundingClientRect();
    return (
      (box.width <= SLACK && box.height <= SLACK) ||
      // Cut to an empty `clip`: Tailwind's `sr-only` on a link that also takes a touch target's
      // size, such as the shell's "Skip to content" until it is focused.
      styleOf(el).clip === "rect(0px, 0px, 0px, 0px)" ||
      styleOf(el).clipPath === "inset(50%)"
    );
  };
  /** Whether `style` clamps its box's lines (`-webkit-line-clamp`), which draws its ellipsis on
   *  the last visible line only. */
  const clamps = (style: CSSStyleDeclaration): boolean =>
    style.webkitLineClamp !== "none" && style.webkitLineClamp !== "";
  /** What holds `el` sideways, read along its containing blocks: the nearest ancestor that clips
   *  it (`overflow-x` other than `visible`), else `"fixed"` when it is, or sits on, a fixed layer,
   *  else `"page"`. An ancestor between an absolutely positioned element and its containing block
   *  - the nearest positioned, transformed, filtered or contained one - does not clip it, and
   *  nothing above a fixed one does. */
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
  /** Where the text directly inside `el` (not its children's) draws, from its leftmost to its
   *  rightmost line, or `null` when `el` holds none. */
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
  /** Where `el`'s own text draws when `el` does not clip that text itself (`overflow-x:
   *  visible`) and the text does not `fit`; else `null`. Text an element clips is that element's
   *  own content, which the own-content pass reads. */
  const ownTextOutside = (el: Element, fits: (span: Span) => boolean): Span | null => {
    if (styleOf(el).overflowX !== "visible") return null;
    const span = ownTextSpan(el);
    return span === null || fits(span) ? null : span;
  };
  /** Whether `el` is what a picture holds, or what a code block that clips or scrolls its own
   *  lines holds: that picture's or that block's to cut. A code block whose overflow is visible
   *  cuts nothing, so what it holds is cut, if at all, by the box that clips it. */
  const heldByCodeOrPicture = (el: Element): boolean => {
    const holder = el.parentElement?.closest(CODE_OR_PICTURE);
    if (holder === null || holder === undefined) return false;
    return holder.matches(PICTURE_OR_ICON) || styleOf(holder).overflowX !== "visible";
  };
  /** Whether `el` and every element between it and `clipper` is `display: inline` (or draws no
   *  box of its own, `display: contents`): only then does `el` draw in `clipper`'s own lines,
   *  where `clipper`'s ellipsis stands. A span in a block, or in a flex item, draws in that box's
   *  lines, and `text-overflow` is not inherited. */
  const inLinesOf = (el: Element, clipper: Element): boolean => {
    for (let at: Element | null = el; at !== null && at !== clipper; at = at.parentElement) {
      const display = styleOf(at).display;
      if (display !== "inline" && display !== "contents") return false;
    }
    return true;
  };
  /** Whether line-clamped `box` cuts `node`'s text at its side with no sign. The clamp draws its
   *  ellipsis on its last visible line, and only when it hides a line below the box
   *  (`scrollHeight` past `clientHeight`): so a line above the last that runs past the box's side
   *  is cut bare, and so is the last line when the clamp hides nothing. A line is read off the
   *  text's own rects (a `Range`), and one below the box's bottom edge is the clamp's to hide,
   *  not a sideways cut. */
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

  // A page that scrolls sideways: the outermost elements past the viewport that no box holds. An
  // element on a fixed layer adds nothing to the page's width; the viewport pass below reads it.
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
    // An element runs past the box when its own box does, or when its content does: a block
    // that does not clip holds text wider than itself, which is how a `pre` overflows.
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
    // Exempt only what a code block, a data table or a board's lanes inside this box hold: a strip
    // in a table's cell or a board's card is no table and no board scrolling in its own box. An
    // issue map's mark excuses the box that carries it and no box around it or inside it.
    const isExemptOverflowSource = (inner: Element): boolean => {
      if (el.matches(MAP_BOX)) return true;
      const holder = inner.closest(SCROLLS_FOR);
      if (holder !== null && el.contains(holder)) return true;
      const picture = inner.closest(PICTURE);
      if (picture === null) return false;
      const style = styleOf(el);
      const padding = Number.parseFloat(style.paddingLeft) + Number.parseFloat(style.paddingRight);
      return el.scrollWidth <= picture.getBoundingClientRect().width + padding + SLACK;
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
      // A box's ellipsis stands in for its own inline text, not for a line of a block (or an
      // `inline-block`) inside it: that line is cut bare, though the box's own-content pass below
      // reads the box's ellipsis as the sign of a cut.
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
    // Inside a reported element, every descendant is cut because it is: not reported again. An
    // element its clipper's ellipsis excuses is not reported, so what it holds is judged below.
    const parent = el.parentElement;
    if (parent !== null && parent !== clipper && reportedCut.has(parent)) {
      reportedCut.add(el);
      continue;
    }
    cutInside.add(clipper);
    // An ellipsis stands in for inline text its box cuts, so only a plain `inline` element that
    // draws in the box's own lines (`inLinesOf`) is excused by one. A span in a block or a flex
    // item draws in that box's lines, which the ellipsis does not reach. A chip (`inline-flex`),
    // an `inline-block` or a block that runs past the box is an element pushed out of its row
    // (point 2 of the rule), whether the browser cuts it or hides it behind the box's ellipsis, a
    // picture (`inline` too) loses what the ellipsis does not stand in for, and an element's own
    // ellipsis is cut away with the rest. A line clamp excuses an inline element only where
    // `clampCutsBare` finds no line of it cut bare. What an excused element holds is judged in its
    // own right: a chip inside it is still pushed out.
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

  // A box that clips its own text, with no ellipsis to say so. A box whose cut elements were
  // judged above is not read again: the cut is theirs. A line-clamped box is cut bare only where
  // `clampCutsBare` says so. A code block is read as any box; a picture's own drawing is its own.
  for (const el of all) {
    const style = styleOf(el);
    if (style.overflowX !== "hidden" && style.overflowX !== "clip") continue;
    if (cutInside.has(el) || !shown(el) || visuallyHidden(el)) continue;
    if (style.textOverflow === "ellipsis" || el.closest(PICTURE_OR_ICON) !== null) continue;
    if (el.scrollWidth <= el.clientWidth + SLACK) continue;
    if (clamps(style) && !clampCutsBare(el, el)) continue;
    report("clipped", el, `its content is ${el.scrollWidth}px in a ${el.clientWidth}px box`);
  }

  // An element cut at the viewport, which no ancestor clips: one that starts left of it, where no
  // scroll reaches, and one on a fixed layer that runs past either side, since a fixed layer adds
  // nothing to the page's width. Only the outermost such element, and only one partly in view:
  // one wholly outside the viewport is not drawn at all. Where the element fits, its own text is
  // read the same way, unless the element clips that text itself: then it is the element's own
  // content, which the pass above reads.
  const cutAtViewport = new Set<Element>();
  for (const el of all) {
    if (!shown(el) || visuallyHidden(el) || heldByCodeOrPicture(el)) continue;
    const holder = holderOf(el);
    if (typeof holder !== "string") continue;
    const box = el.getBoundingClientRect();
    // The page scrolls sideways under an element it holds, so its edges are read in the document,
    // and it is partly on the page if any of it lies between the page's two edges; a fixed layer
    // does not scroll, so its edges are read in the viewport.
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
    // Text wholly off the page is not drawn, so it fits as much as text inside the viewport does.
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

  // A group that shows more entries than its cap, unless the reader opened it with its "+N"
  // control (`data-layout-open`): then it shows every entry by the reader's own choice. The
  // group itself may draw no box (`display: contents`), so only its entries are asked whether
  // they are shown, and a group that shows none of them marks nothing. A cap is a whole number
  // from 1 to 10: a group that declares any other (`data-layout-max="11"`, "0", "abc") has raised
  // or dropped the rule's cap, and is a breach however many entries it shows, opened or not. A
  // group has one "+N" control: more children marked `data-layout-more` would each go
  // uncounted, so the group is a breach for them too.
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

  const content = document.querySelector("[data-testid='main-content']");
  const contentElements = content === null ? 0 : content.querySelectorAll("*").length;
  return {
    breaches,
    contentElements,
    elements: all.length,
    groups: [...groups],
    viewport: window.innerWidth,
  };
}
