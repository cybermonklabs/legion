export interface IssueBox {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

interface LocatedBox {
  readonly selector: string;
  readonly box: IssueBox;
}

export interface IssueBoxEntry extends LocatedBox {
  /** Index of the nearest drawn ancestor, or -1 for B or an external subtree root. */
  readonly parent: number;
  /** Raw B-relative box above is retained for diagnostics; only these bases may differ. */
  readonly anchor?: {
    readonly selector: string;
    readonly kind: "sticky" | "fixed";
    readonly edge: "top" | "bottom";
    readonly atEdge: boolean;
    readonly y: number;
  };
  readonly contentsHeight?: number;
  readonly paneY?: number;
  readonly referencesRoot?: boolean;
  readonly referenceOffset?: { readonly x: number; readonly y: number };
  readonly heightWithoutReferences?: number;
}

export interface IssueSnapshot {
  readonly viewport: number;
  readonly frameWidth: number;
  readonly frame?: IssueBox;
  readonly problems?: readonly string[];
  readonly elements: readonly IssueBoxEntry[];
}

interface IssueControlOverlap {
  readonly kind: "controls" | "sidebar" | "comment";
  readonly first: LocatedBox;
  readonly second: LocatedBox;
  readonly width: number;
  readonly height: number;
}

export interface IssueGeometry {
  readonly missing: readonly string[];
  readonly overlaps: readonly IssueControlOverlap[];
  readonly problems?: readonly string[];
  readonly snapshot?: IssueSnapshot;
}

/** Reads real body descendants relative to B; header and sidebar checks remain outside B. */
export function measureIssueGeometry({
  controls = false,
  snapshot = false,
  originalInsets = true,
  comparisonViewport,
  contentsHeight: normalizedContentsHeight,
}: {
  readonly controls?: boolean;
  readonly snapshot?: boolean;
  readonly originalInsets?: boolean;
  /** The other load's declared viewport; only a crossing pair needs a contribution probe. */
  readonly comparisonViewport?: number;
  /** The Contents pane's height a normalized reference takes from the candidate's checked pane
   *  (`bodyReferenceStyle`): the pane is read against it in place of its own rule. */
  readonly contentsHeight?: number;
}): IssueGeometry {
  const page = document.querySelector("[data-issue-page]");
  const rootSelector = "[data-body-frame]";
  const root = document.querySelector(rootSelector);
  const missing: string[] = [];
  const problems: string[] = [];
  const overlaps: IssueControlOverlap[] = [];
  const drawn = (el: Element | null): DOMRect | undefined => {
    if (!el?.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return;
    if (el.getClientRects().length === 0) return;
    const rect = el.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) return;
    const style = getComputedStyle(el);
    if (style.clip === "rect(0px, 0px, 0px, 0px)" || style.clipPath === "inset(50%)") return;
    return rect;
  };
  const boxOf = ({ x, y, width, height }: DOMRect, left = 0, top = 0): IssueBox => ({
    height,
    width,
    x: x - left,
    y: y - top,
  });
  const selectorOf = (el: Element): string =>
    el.localName +
    [
      "data-testid",
      "data-node-id",
      "data-control",
      "data-issue-action",
      "data-issue-references",
      "aria-label",
      "href",
      "role",
    ]
      .flatMap((name) => {
        // The DOM's own attribute, read in the page in this one synchronous `page.evaluate`.
        const value = el.getAttribute(name);
        return value === null ? [] : [`[${name}=${JSON.stringify(value)}]`];
      })
      .join("");
  const locatorOf = (el: Element): string => {
    const parts: string[] = [];
    for (let at: Element | null = el; at !== null && at !== page; at = at.parentElement) {
      const parent: Element | null = at.parentElement;
      const position = parent === null ? 1 : Array.prototype.indexOf.call(parent.children, at) + 1;
      parts.push(`${selectorOf(at)}:nth-child(${position})`);
    }
    return ["[data-issue-page]", ...parts.reverse()].join(" > ");
  };
  // The second box is named by its element's locator only once the two overlap, since most
  // pairs do not, or by `other` where it is a selector already.
  const report = (
    kind: IssueControlOverlap["kind"],
    a: Element,
    first: DOMRect,
    other: Element | string,
    second: DOMRect,
    slack = 0
  ) => {
    const width = Math.min(first.right, second.right) - Math.max(first.left, second.left);
    const height = Math.min(first.bottom, second.bottom) - Math.max(first.top, second.top);
    if (width <= slack || height <= slack) return;
    overlaps.push({
      first: { box: boxOf(first), selector: locatorOf(a) },
      second: {
        box: boxOf(second),
        selector: typeof other === "string" ? other : locatorOf(other),
      },
      height,
      kind,
      width,
    });
  };
  if (controls) {
    if (page === null) missing.push("[data-issue-page]");
    const controlSelector =
      'button, a[href], input:not([type="hidden"]), select, textarea, summary, ' +
      '[contenteditable]:not([contenteditable="false"]), [aria-haspopup], ' +
      '[role~="button"], [role~="link"], [role~="tab"], [role~="textbox"], [role~="combobox"], ' +
      '[role~="checkbox"], [role~="radio"], [role~="switch"], [role~="menuitem"], ' +
      '[role~="menuitemcheckbox"], [role~="menuitemradio"], [role~="spinbutton"], [role~="slider"]';
    const placed = new Map<Element, DOMRect>();
    for (const scope of ["[data-issue-header]", "[data-filter-row]"]) {
      const el = page?.querySelector(scope);
      const controlsInScope =
        el === undefined || el === null
          ? []
          : [...el.querySelectorAll(controlSelector)].flatMap((control) => {
              // Each control's box, read once in this one synchronous sample of the settled page.
              const rect = drawn(control);
              return rect === undefined ? [] : [[control, rect] as const];
            });
      // Never request the display:contents header's own box.
      if (controlsInScope.length === 0) missing.push(scope);
      for (const [control, rect] of controlsInScope) {
        if (rect.width <= 0 || rect.height <= 0) continue;
        let nested = false;
        for (let at = control.parentElement; at !== null && at !== page; at = at.parentElement) {
          if (placed.has(at)) {
            nested = true;
            break;
          }
        }
        if (!nested) placed.set(control, rect);
      }
    }
    const sidebarSelector = "[data-issue-sidebar-slot]";
    const sidebar = page?.querySelector(sidebarSelector) ?? null;
    // The sidebar slot's box, read in the same synchronous sample as the controls above.
    const sidebarBox = drawn(sidebar);
    const column = page?.querySelector("[data-page-column]") ?? null;
    // The column's box, in the same synchronous sample, which the sidebar beside it must follow.
    const columnBox = drawn(column);
    // B's box, in the same synchronous sample: the phone sidebar stands below it, the fold above.
    const bodyBox = drawn(root);
    const fold = page?.querySelector("[data-sidebar-fold]") ?? null;
    if (sidebar === null) missing.push(sidebarSelector);
    if (columnBox === undefined) missing.push("[data-page-column]");
    if (bodyBox === undefined) missing.push(rootSelector);
    const commentSelector = '[data-testid="desktop-margin-shell"][data-details]';
    const comment = document.querySelector(commentSelector);
    // The comment drawer's box, in the same synchronous sample, for the overlap checks below.
    const commentBox = drawn(comment);
    const entries = [...placed];
    for (const [i, [el, rect]] of entries.entries()) {
      if (sidebarBox !== undefined) report("sidebar", el, rect, sidebarSelector, sidebarBox);
      if (commentBox !== undefined && window.innerWidth > 761)
        report("comment", el, rect, commentSelector, commentBox);
      for (let j = i + 1; j < entries.length; j += 1) {
        const next = entries[j];
        if (next !== undefined) report("controls", el, rect, next[0], next[1], 1);
      }
    }
    if (sidebarBox !== undefined && sidebar !== null) {
      if (column !== null && columnBox !== undefined)
        report("sidebar", column, columnBox, sidebarSelector, sidebarBox);
      if (commentBox !== undefined && window.innerWidth > 761)
        report("comment", sidebar, sidebarBox, commentSelector, commentBox);
      if (window.innerWidth >= 1280) {
        const style = getComputedStyle(sidebar);
        const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
        if (Math.abs(sidebarBox.width - 22 * rem) > 1)
          problems.push(`sidebar width ${sidebarBox.width} px, expected 22rem (${22 * rem} px)`);
        if (
          style.flexShrink !== "0" ||
          style.position !== "sticky" ||
          !["auto", "scroll"].includes(style.overflowY) ||
          style.maxHeight === "none"
        )
          problems.push(
            `sidebar must be nonshrinking, sticky and own a bounded scrollport: shrink=${style.flexShrink}, position=${style.position}, overflow-y=${style.overflowY}, max-height=${style.maxHeight}`
          );
        if (columnBox !== undefined && sidebarBox.left < columnBox.right - 1)
          problems.push(
            `sidebar left ${sidebarBox.left} px precedes column right ${columnBox.right} px`
          );
      } else if (
        window.innerWidth <= 760 &&
        bodyBox !== undefined &&
        sidebarBox.top < bodyBox.bottom - 1
      ) {
        problems.push(
          `phone sidebar top ${sidebarBox.top} px precedes body bottom ${bodyBox.bottom} px`
        );
      }
    }
    if (window.innerWidth > 760 && window.innerWidth < 1280) {
      const band = page?.querySelector("[data-sidebar-fold-band]") ?? null;
      // The fold band's box, in the same synchronous sample, held between the view row and B.
      const bandBox = drawn(band);
      // The view row's box, in the same synchronous sample, which the fold band stands below.
      const viewBox = drawn(page?.querySelector("[data-issue-view-row]") ?? null);
      if (fold === null || bandBox === undefined) missing.push("[data-sidebar-fold-band]");
      if (
        bandBox !== undefined &&
        bodyBox !== undefined &&
        (bandBox.bottom > bodyBox.top + 1 ||
          (viewBox !== undefined && bandBox.top < viewBox.bottom - 1))
      )
        problems.push("the sidebar fold must stand below the view row and above the body");
    } else if (fold !== null) {
      problems.push("a sidebar fold exists outside 761–1279 px");
    }
    if (sidebar?.querySelector('[aria-label="Resize margin"], [role="separator"]') != null)
      problems.push("the property sidebar has a resize handle");
  }
  // B's box, in the same synchronous sample as every body box placed against it below.
  const rootBox = drawn(root);
  const referencesSelector = "[data-issue-references]";
  const referenceBoxes = page?.querySelectorAll<HTMLElement>(referencesSelector);
  const references = referenceBoxes?.[0];
  // The one Referenced by box, in the same synchronous sample as the B it is placed against.
  const referencesBox = drawn(references ?? null);
  if (
    referenceBoxes?.length !== 1 ||
    referencesBox === undefined ||
    referencesBox.width <= 0 ||
    referencesBox.height <= 0
  )
    missing.push(`${referencesSelector} (exactly one drawn Referenced by)`);
  const column = page?.querySelector('[data-testid="issue-column"]') ?? null;
  const pane = root?.querySelector('[data-testid="issue-contents"]') ?? null;
  const paneBox = drawn(pane);
  // P's box, in the same synchronous sample, whose width chooses the inset Referenced by keeps.
  const pageFrame = drawn(document.querySelector("[data-page-frame]"));
  const rail = drawn(document.querySelector('[data-testid="icon-rail"]'))?.width ?? 0;
  if (root === null || rootBox === undefined) {
    if (snapshot || controls) missing.push(rootSelector);
    return { missing, overlaps, problems };
  }
  if (references !== undefined && referencesBox !== undefined) {
    if (window.innerWidth > 760) {
      const foot = [...(column?.children ?? [])].find((el) => {
        const style = getComputedStyle(el);
        return style.position === "sticky" && style.bottom !== "auto";
      });
      if (
        column === null ||
        !root.contains(references) ||
        !column.contains(references) ||
        (foot !== undefined &&
          (!(references.compareDocumentPosition(foot) & Node.DOCUMENT_POSITION_FOLLOWING) ||
            Number(getComputedStyle(references).order) > Number(getComputedStyle(foot).order)))
      )
        problems.push(
          "Referenced by must stand inside issue-column above the composer from 761 px"
        );
    } else {
      const sidebar = page?.querySelector("[data-issue-sidebar-slot]") ?? null;
      // The phone sidebar's box, in the same synchronous sample, which Referenced by must follow.
      const sidebarBox = drawn(sidebar);
      if (
        root.contains(references) ||
        sidebar === null ||
        references.closest("[data-issue-body-row]") === null ||
        referencesBox.top < rootBox.bottom - 1 ||
        !(sidebar.compareDocumentPosition(references) & Node.DOCUMENT_POSITION_FOLLOWING) ||
        (sidebarBox !== undefined && referencesBox.top < sidebarBox.bottom - 1)
      )
        problems.push("Referenced by must stand after the sidebar and outside B through 760 px");
    }
    if (originalInsets) {
      const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
      if (pageFrame === undefined || !Number.isFinite(rem) || rem <= 0) {
        problems.push("Referenced by inset measurement requires valid original P and root font");
      } else {
        const inset = rem * (pageFrame.width >= 48 * rem ? 1.5 : 0.875);
        const left =
          (window.innerWidth <= 760 ? pageFrame.left : rootBox.left) +
          rail +
          (window.innerWidth <= 760 ? 0 : (paneBox?.width ?? 0)) +
          inset;
        const right = (window.innerWidth <= 760 ? pageFrame.right : rootBox.right) - inset;
        if (
          ![left, right, referencesBox.left, referencesBox.right].every(Number.isFinite) ||
          Math.abs(referencesBox.left - left) > 1 ||
          Math.abs(referencesBox.right - right) > 1
        )
          problems.push(
            `Referenced by inset edges ${referencesBox.left}..${referencesBox.right} px, expected ${left}..${right} px from original P/B/rail/Contents`
          );
      }
    }
  }
  if (!snapshot) return { missing, overlaps, problems };
  // One synchronous sample of the caller's settled page, before the reversible contribution probe.
  const rectangles = new Map<Element, DOMRect>([[root, rootBox]]);
  const bodyElements = [...root.querySelectorAll("*")].filter((el) => !references?.contains(el));
  const referenceElements =
    references === undefined ? [] : [references, ...references.querySelectorAll("*")];
  for (const el of [...bodyElements, ...referenceElements]) {
    // Each body and Referenced by box, read in this synchronous sample before anything is hidden.
    const rect = drawn(el);
    if (rect !== undefined) rectangles.set(el, rect);
  }
  const hiddenHeights = new Map<Element, number>();
  // Only declared crossing pairs can use a contribution, and only a subtree inside B has one.
  if (
    comparisonViewport !== undefined &&
    window.innerWidth <= 760 !== comparisonViewport <= 760 &&
    references !== undefined &&
    referencesBox !== undefined &&
    root.contains(references)
  ) {
    const ancestors: Element[] = [];
    for (let at = references.parentElement; at !== null; at = at.parentElement) {
      ancestors.push(at);
      if (at === root) break;
    }
    const style = getComputedStyle(references);
    const marginHeight =
      referencesBox.height +
      Number.parseFloat(style.marginTop) +
      Number.parseFloat(style.marginBottom);
    // The DOM's inline style in this same synchronous task, saved so `finally` restores it.
    const inline = references.getAttribute("style");
    const scrollX = window.scrollX;
    const scrollY = window.scrollY;
    try {
      references.style.setProperty("display", "none", "important");
      for (const ancestor of ancestors) {
        const height = ancestor.getBoundingClientRect().height;
        const raw = rectangles.get(ancestor)?.height;
        const contribution = raw === undefined ? Number.NaN : raw - height;
        if (
          ![height, marginHeight, contribution].every(Number.isFinite) ||
          height < 0 ||
          contribution < 0 ||
          contribution > marginHeight + 1
        )
          problems.push(
            `${locatorOf(ancestor)} has invalid Referenced by contribution: raw=${raw}, hidden=${height}, margin-box=${marginHeight} px`
          );
        hiddenHeights.set(ancestor, height);
      }
    } finally {
      if (inline === null) references.removeAttribute("style");
      else references.setAttribute("style", inline);
    }
    for (const el of [...ancestors, references]) {
      const before = rectangles.get(el);
      const after = el.getBoundingClientRect();
      if (
        before === undefined ||
        (["x", "y", "width", "height"] as const).some(
          (edge) => !Number.isFinite(after[edge]) || after[edge] !== before[edge]
        )
      )
        problems.push(`${locatorOf(el)} drifted while restoring the Referenced by probe`);
    }
    if (window.scrollX !== scrollX || window.scrollY !== scrollY)
      problems.push(
        `Referenced by probe moved scroll from ${scrollX},${scrollY} to ${window.scrollX},${window.scrollY}`
      );
  }
  const elements: IssueBoxEntry[] = [];
  const indices = new Map<Element, number>();
  for (const [el, rect] of rectangles) {
    let parent = -1;
    for (let at = el.parentElement; at !== null && el !== root; at = at.parentElement) {
      const index = indices.get(at);
      if (index === undefined) continue;
      parent = index;
      break;
    }
    let anchor: IssueBoxEntry["anchor"];
    const style = getComputedStyle(el);
    if (el !== root && (style.position === "sticky" || style.position === "fixed")) {
      const top = Number.parseFloat(style.top);
      const bottom = Number.parseFloat(style.bottom);
      const atTop = Number.isFinite(top) && Math.abs(rect.top - top) <= 1;
      const atBottom =
        Number.isFinite(bottom) && Math.abs(rect.bottom - (window.innerHeight - bottom)) <= 1;
      const edge = atBottom || !Number.isFinite(top) ? "bottom" : "top";
      anchor = {
        selector: selectorOf(el),
        kind: style.position,
        edge,
        atEdge: atTop || atBottom,
        y: rect.top - (edge === "bottom" ? window.innerHeight - bottom : top),
      };
    } else {
      const ancestor = elements[parent];
      if (ancestor?.anchor !== undefined)
        anchor = {
          ...ancestor.anchor,
          y: ancestor.anchor.y + rect.top - rootBox.top - ancestor.box.y,
        };
    }
    let contentsHeight: number | undefined;
    if (el === pane) {
      // The identity source publishes pixels; do not infer its value from the pane's own box.
      const px = (value: string) =>
        /^-?(?:\d+(?:\.\d+)?|\.\d+)px$/.test(value) ? Number.parseFloat(value) : Number.NaN;
      const identityHeight = px(style.getPropertyValue("--issue-identity-height").trim());
      // The band between the identity block and the columns' row, where the head publishes one
      // (`identity-block.ts`'s `--issue-columns-drop`): the pane is that much shorter.
      const published = style.getPropertyValue("--issue-columns-drop").trim();
      const drop = published === "" ? 0 : px(published);
      contentsHeight = normalizedContentsHeight ?? window.innerHeight - identityHeight - drop;
      if (
        !Number.isFinite(contentsHeight) ||
        contentsHeight < 0 ||
        identityHeight < 0 ||
        drop < 0 ||
        style.position !== "sticky" ||
        !Number.isFinite(Number.parseFloat(style.top)) ||
        Math.abs(Number.parseFloat(style.top) - identityHeight) > 1 ||
        Math.abs(rect.height - contentsHeight) > 1
      )
        problems.push(
          normalizedContentsHeight === undefined
            ? `Contents height ${rect.height} px, expected viewport ${window.innerHeight} minus resolved --issue-identity-height ${identityHeight} px${published === "" ? "" : ` minus --issue-columns-drop ${drop} px`}`
            : `Contents height ${rect.height} px, expected the candidate's checked ${normalizedContentsHeight} px`
        );
    }
    const inReferences = references?.contains(el) === true;
    indices.set(el, elements.length);
    elements.push({
      box: boxOf(rect, rootBox.left, rootBox.top),
      parent,
      selector: el === root ? rootSelector : selectorOf(el),
      anchor,
      contentsHeight,
      paneY:
        el !== pane && pane?.contains(el) ? rect.top - (paneBox?.top ?? Number.NaN) : undefined,
      referencesRoot: el === references ? true : undefined,
      referenceOffset:
        inReferences && referencesBox !== undefined
          ? { x: rect.left - referencesBox.left, y: rect.top - referencesBox.top }
          : undefined,
      heightWithoutReferences: hiddenHeights.get(el),
    });
  }
  return {
    missing,
    overlaps,
    problems,
    snapshot: {
      elements,
      frame: boxOf(rootBox),
      frameWidth: rootBox.width,
      viewport: window.innerWidth,
      problems: [...missing, ...problems],
    },
  };
}

/** What the new page's header draws where its parts follow the page frame P (`layout-md:`), read
 *  with P in one sample, so the judge (`judgeHeaderFrame`) holds the parts to the P they were
 *  drawn in. A part the page draws no element for is named in `missing`; the waiting count, which
 *  an issue may not show, is read only where it is drawn. */
export interface HeaderFrameReading {
  /** `[data-page-frame]`'s width, the root's client width, and the open comment drawer's width. */
  readonly frame: { readonly page: number; readonly client: number; readonly drawer: number };
  readonly missing: readonly string[];
  /** Pin and Close issue: the box and the clip of each one's words, and whether its mark draws. */
  readonly acts: readonly {
    readonly name: string;
    readonly words: { readonly width: number; readonly height: number; readonly clipPath: string };
    readonly markDrawn: boolean;
  }[];
  /** The identity row's tree's `flex-wrap`. */
  readonly treeWrap?: string;
  readonly editTitleHeight?: number;
  readonly pullPaddingTop?: number;
  readonly stateColumnGap?: number;
  readonly whoseTurnHeight?: number;
}

/** Reads `HeaderFrameReading` in the page. Like `measureIssueGeometry`, it closes over nothing. */
export function measureHeaderFrame(): HeaderFrameReading {
  const missing: string[] = [];
  const find = (selector: string): Element | null => {
    const el = document.querySelector(selector);
    if (el === null) missing.push(selector);
    return el;
  };
  const header = "[data-issue-header]";
  const pageFrame = find("[data-page-frame]");
  const drawer = document.querySelector('[data-testid="desktop-margin-shell"][data-details]');
  const frame = {
    page: pageFrame?.getBoundingClientRect().width ?? 0,
    client: document.documentElement.clientWidth,
    drawer: drawer?.checkVisibility() ? drawer.getBoundingClientRect().width : 0,
  };
  const acts = (
    [
      ["Pin", '[data-issue-action="pin"]'],
      ["Close issue", '[data-issue-action="close"]'],
    ] as const
  ).flatMap(([name, act]) => {
    const words = find(`${header} ${act} > span`);
    const mark = find(`${header} ${act} > svg`);
    if (words === null || mark === null) return [];
    const box = words.getBoundingClientRect();
    const markBox = mark.getBoundingClientRect();
    return [
      {
        name,
        words: { width: box.width, height: box.height, clipPath: getComputedStyle(words).clipPath },
        markDrawn: mark.checkVisibility() && markBox.width > 0 && markBox.height > 0,
      },
    ];
  });
  const tree = find('[data-testid="issue-identity"] > div');
  const editTitle = find(`${header} [data-edit-title]`);
  const pullLine = find(`${header} [data-testid="issue-pull-line"]`);
  const stateLine = find(`${header} [data-testid="issue-state-actions"]`);
  const whoseTurn = document.querySelector(`${header} [data-testid="issue-whose-turn"]`);
  return {
    acts,
    editTitleHeight: editTitle?.getBoundingClientRect().height,
    frame,
    missing,
    pullPaddingTop:
      pullLine === null ? undefined : Number.parseFloat(getComputedStyle(pullLine).paddingTop),
    stateColumnGap:
      stateLine === null ? undefined : Number.parseFloat(getComputedStyle(stateLine).columnGap),
    treeWrap: tree === null ? undefined : getComputedStyle(tree).flexWrap,
    whoseTurnHeight: whoseTurn?.checkVisibility()
      ? whoseTurn.getBoundingClientRect().height
      : undefined,
  };
}

type IssueBoxDifference =
  | {
      readonly kind: "invalid";
      readonly reason: string;
      readonly index: number;
      readonly open?: IssueBoxEntry;
      readonly reference?: IssueBoxEntry;
    }
  | {
      readonly kind: "list";
      readonly index: number;
      readonly open?: IssueBoxEntry;
      readonly reference?: IssueBoxEntry;
    }
  | {
      readonly kind: "box";
      readonly index: number;
      readonly open: IssueBoxEntry;
      readonly reference: IssueBoxEntry;
      /** A measured difference inside height-only ancestors, not a proven cause. */
      readonly descendant?: {
        readonly index: number;
        readonly open: IssueBoxEntry;
        readonly reference: IssueBoxEntry;
      };
    };

/** Return the first mismatch in document order. Exactly one CSS pixel of drift is allowed. */
export function compareIssueBoxes(
  open: IssueSnapshot,
  reference: IssueSnapshot
): IssueBoxDifference | undefined {
  const invalid = [...(open.problems ?? []), ...(reference.problems ?? [])][0];
  if (invalid !== undefined)
    return {
      index: 0,
      kind: "invalid",
      reason: invalid,
      open: open.elements[0],
      reference: reference.elements[0],
    };
  if (
    ![open.viewport, reference.viewport, open.frameWidth, reference.frameWidth].every(
      (value) => Number.isFinite(value) && value > 0
    )
  )
    return {
      index: 0,
      kind: "invalid",
      reason: "invalid viewport or B",
      open: open.elements[0],
      reference: reference.elements[0],
    };
  const crossing = open.viewport <= 760 !== reference.viewport <= 760;
  const compareAt = (
    index: number
  ): { readonly difference: IssueBoxDifference; readonly heightOnly?: boolean } | undefined => {
    const a = open.elements[index];
    const b = reference.elements[index];
    if (
      a === undefined ||
      b === undefined ||
      a.selector !== b.selector ||
      a.referencesRoot !== b.referencesRoot ||
      (a.referenceOffset === undefined) !== (b.referenceOffset === undefined) ||
      (a.contentsHeight === undefined) !== (b.contentsHeight === undefined) ||
      (a.parent !== b.parent && !(crossing && a.referencesRoot))
    )
      return { difference: { index, kind: "list", open: a, reference: b } };
    if (
      [a, b].some(
        (entry) =>
          !Object.values(entry.box).every(Number.isFinite) ||
          entry.box.width < 0 ||
          entry.box.height < 0 ||
          (entry.contentsHeight !== undefined &&
            (!Number.isFinite(entry.contentsHeight) ||
              entry.contentsHeight < 0 ||
              Math.abs(entry.box.height - entry.contentsHeight) > 1)) ||
          (entry.heightWithoutReferences !== undefined &&
            (!Number.isFinite(entry.heightWithoutReferences) ||
              entry.heightWithoutReferences < 0 ||
              entry.heightWithoutReferences > entry.box.height))
      )
    )
      return {
        difference: {
          index,
          kind: "invalid",
          reason: "invalid box or Contents height",
          open: a,
          reference: b,
        },
      };
    if (
      a.anchor?.kind !== b.anchor?.kind ||
      a.anchor?.selector !== b.anchor?.selector ||
      a.anchor?.edge !== b.anchor?.edge ||
      a.anchor?.atEdge !== b.anchor?.atEdge
    )
      return {
        difference: {
          index,
          kind: "invalid",
          reason: "sticky/fixed anchor differs (at rest vs at edge)",
          open: a,
          reference: b,
        },
      };
    const basis = (entry: IssueBoxEntry): IssueBox => {
      const offset = crossing ? entry.referenceOffset : undefined;
      const y =
        offset !== undefined
          ? offset.y
          : (entry.paneY ?? (entry.anchor?.atEdge ? entry.anchor.y : entry.box.y));
      const removeContribution =
        crossing &&
        (a.heightWithoutReferences === undefined) !== (b.heightWithoutReferences === undefined);
      return {
        x: offset !== undefined && !entry.referencesRoot ? offset.x : entry.box.x,
        y: crossing && entry.referencesRoot ? 0 : y,
        width: entry.box.width,
        height:
          entry.contentsHeight !== undefined &&
          a.contentsHeight !== undefined &&
          b.contentsHeight !== undefined
            ? 0
            : removeContribution
              ? (entry.heightWithoutReferences ?? entry.box.height)
              : entry.box.height,
      };
    };
    const first = basis(a);
    const second = basis(b);
    const finite = [...Object.values(first), ...Object.values(second)].every(Number.isFinite);
    if (
      !finite ||
      Math.abs(first.x + first.width - (second.x + second.width)) > 1 ||
      (["x", "y", "width", "height"] as const).some(
        (edge) => Math.abs(first[edge] - second[edge]) > 1
      )
    ) {
      return {
        difference: { index, kind: "box", open: a, reference: b },
        heightOnly:
          finite &&
          Math.abs(first.x + first.width - (second.x + second.width)) <= 1 &&
          (["x", "y", "width"] as const).every((edge) => Math.abs(first[edge] - second[edge]) <= 1),
      };
    }
    return undefined;
  };
  const count = Math.max(open.elements.length, reference.elements.length);
  for (let index = 0; index < count; index += 1) {
    const result = compareAt(index);
    if (result === undefined) continue;
    const { difference } = result;
    if (difference.kind !== "box" || !result.heightOnly) return difference;
    // Keep the first mismatch, but descend through height-only differences to report a more
    // specific measurement without treating later siblings as descendants.
    let descendant = difference;
    for (let nextIndex = index + 1; nextIndex < count; nextIndex += 1) {
      let parent = (open.elements[nextIndex] ?? reference.elements[nextIndex])?.parent ?? -1;
      while (parent > descendant.index) parent = open.elements[parent]?.parent ?? -1;
      if (parent !== descendant.index) continue;
      const next = compareAt(nextIndex);
      if (next === undefined) continue;
      if (next.difference.kind !== "box") return difference;
      descendant = next.difference;
      if (!next.heightOnly) break;
    }
    return descendant === difference ? difference : { ...difference, descendant };
  }
  return undefined;
}
