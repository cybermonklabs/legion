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
  /** Index of the nearest drawn ancestor, or -1 for a child of the page's own box. */
  readonly parent: number;
}

export interface IssueSnapshot {
  readonly viewport: number;
  readonly frameWidth: number;
  readonly elements: readonly IssueBoxEntry[];
}

export interface IssueControlOverlap {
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
  pinnedFoot = false,
}: {
  readonly controls?: boolean;
  readonly snapshot?: boolean;
  readonly pinnedFoot?: boolean;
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
      "aria-label",
      "href",
      "role",
    ]
      .flatMap((name) => {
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
  const report = (
    kind: IssueControlOverlap["kind"],
    a: Element,
    first: DOMRect,
    other: string,
    second: DOMRect,
    slack = 0
  ) => {
    const width = Math.min(first.right, second.right) - Math.max(first.left, second.left);
    const height = Math.min(first.bottom, second.bottom) - Math.max(first.top, second.top);
    if (width <= slack || height <= slack) return;
    overlaps.push({
      first: { box: boxOf(first), selector: locatorOf(a) },
      second: { box: boxOf(second), selector: other },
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
          : [...el.querySelectorAll(controlSelector)].filter(
              (control) => drawn(control) !== undefined
            );
      // Never request the display:contents header's own box.
      if (controlsInScope.length === 0) missing.push(scope);
      for (const control of controlsInScope) {
        const rect = drawn(control);
        if (rect === undefined || rect.width <= 0 || rect.height <= 0) continue;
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
    const sidebarBox = drawn(sidebar);
    const column = page?.querySelector("[data-page-column]") ?? null;
    const columnBox = drawn(column);
    const bodyBox = drawn(root);
    const fold = page?.querySelector("[data-sidebar-fold]") ?? null;
    if (sidebar === null) missing.push(sidebarSelector);
    if (columnBox === undefined) missing.push("[data-page-column]");
    if (bodyBox === undefined) missing.push(rootSelector);
    const commentSelector = '[data-testid="desktop-margin-shell"][data-details]';
    const comment = document.querySelector(commentSelector);
    const commentBox = drawn(comment);
    const entries = [...placed];
    for (const [i, [el, rect]] of entries.entries()) {
      if (sidebarBox !== undefined) report("sidebar", el, rect, sidebarSelector, sidebarBox);
      if (commentBox !== undefined && window.innerWidth > 761)
        report("comment", el, rect, commentSelector, commentBox);
      for (let j = i + 1; j < entries.length; j += 1) {
        const next = entries[j];
        if (next !== undefined) report("controls", el, rect, locatorOf(next[0]), next[1], 1);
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
      const bandBox = drawn(band);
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
    if (page?.querySelector('[data-testid="issue-details-control"]') !== null)
      problems.push("the retired property Details opener is still mounted");
    if (sidebar?.querySelector('[aria-label="Resize margin"], [role="separator"]') != null)
      problems.push("the property sidebar has a resize handle");
  }
  if (!snapshot) return { missing, overlaps, problems };
  const rootBox = drawn(root);
  if (root === null || rootBox === undefined)
    return { missing: [...missing, rootSelector], overlaps, problems };
  const footSelector = "[data-foot-box]";
  const foot = pinnedFoot ? root.querySelector(footSelector)?.parentElement : undefined;
  if (pinnedFoot && (foot == null || drawn(foot) === undefined)) missing.push(footSelector);
  const elements: IssueBoxEntry[] = [];
  const indices = new Map<Element, number>();
  for (const el of root.querySelectorAll("*")) {
    const rect = drawn(el);
    if (rect === undefined) continue;
    let parent = -1;
    for (let at = el.parentElement; at !== null && at !== root; at = at.parentElement) {
      const index = indices.get(at);
      if (index === undefined) continue;
      parent = index;
      break;
    }
    indices.set(el, elements.length);
    elements.push({
      box: boxOf(rect, rootBox.left, foot?.contains(el) ? window.innerHeight : rootBox.top),
      parent,
      selector: selectorOf(el),
    });
  }
  return {
    missing,
    overlaps,
    problems,
    snapshot: { elements, frameWidth: rootBox.width, viewport: window.innerWidth },
  };
}

export type IssueBoxDifference =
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
    };

/** Return the first mismatch in document order. Exactly one CSS pixel of drift is allowed. */
export function compareIssueBoxes(
  open: IssueSnapshot,
  reference: IssueSnapshot
): IssueBoxDifference | undefined {
  for (
    let index = 0;
    index < Math.max(open.elements.length, reference.elements.length);
    index += 1
  ) {
    const a = open.elements[index];
    const b = reference.elements[index];
    if (a === undefined || b === undefined || a.selector !== b.selector || a.parent !== b.parent) {
      return { index, kind: "list", open: a, reference: b };
    }
    if (
      (["x", "y", "width", "height"] as const).some(
        (edge) => Math.abs(a.box[edge] - b.box[edge]) > 1
      )
    ) {
      return { index, kind: "box", open: a, reference: b };
    }
  }
  return undefined;
}
