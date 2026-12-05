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
  readonly elements: readonly IssueBoxEntry[];
}

export interface IssueControlOverlap {
  readonly kind: "controls" | "details";
  readonly first: LocatedBox;
  readonly second: LocatedBox;
  readonly width: number;
  readonly height: number;
}

export interface IssueGeometry {
  readonly missing: readonly string[];
  readonly overlaps: readonly IssueControlOverlap[];
  readonly snapshot?: IssueSnapshot;
}

/** Runs inside the browser and closes over nothing. Read the visible controls in viewport
 *  coordinates and the whole drawn tree in page coordinates, including boxes below the fold. */
export function measureIssueGeometry({
  controls = false,
  snapshot = false,
  pinnedFoot = false,
}: {
  readonly controls?: boolean;
  readonly snapshot?: boolean;
  readonly pinnedFoot?: boolean;
}): IssueGeometry {
  const rootSelector = "[data-issue-page]";
  const detailsSelector = '[data-testid="desktop-margin-shell"][data-details]';
  const root = document.querySelector(rootSelector);
  const missing: string[] = [];
  const overlaps: IssueControlOverlap[] = [];
  const drawn = (el: Element | null): DOMRect | undefined => {
    if (!el?.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return;
    if (el.getClientRects().length === 0) return;
    const rect = el.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) return;
    // Ignore empty clip boxes such as the visually hidden labels for controls.
    const style = getComputedStyle(el);
    if (style.clip === "rect(0px, 0px, 0px, 0px)" || style.clipPath === "inset(50%)") return;
    return rect;
  };
  // The row lets the layout settle before this measurement reads the root box.
  const rootBox = drawn(root);
  if (root === null || rootBox === undefined) return { missing: [rootSelector], overlaps };

  const boxOf = ({ x, y, width, height }: DOMRect, left = 0, top = 0): IssueBox => ({
    height,
    width,
    x: x - left,
    y: y - top,
  });
  // Use stable markers, not generated IDs, class names, or active/expanded state. Navigation
  // can insert hidden nodes in one tree, so the comparison indexes only the drawn entries.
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
        // This attribute identifies the element in the same settled snapshot as its box.
        const value = el.getAttribute(name);
        return value === null ? [] : [`[${name}=${JSON.stringify(value)}]`];
      })
      .join("");
  const locatorOf = (el: Element): string => {
    const parts: string[] = [];
    for (let at: Element | null = el; at !== null && at !== root; at = at.parentElement) {
      const parent: Element | null = at.parentElement;
      const position = parent === null ? 1 : Array.prototype.indexOf.call(parent.children, at) + 1;
      parts.push(`${selectorOf(at)}:nth-child(${position})`);
    }
    return [rootSelector, ...parts.reverse()].join(" > ");
  };

  if (controls) {
    const controlSelector =
      'button, a[href], input:not([type="hidden"]), select, textarea, summary, ' +
      '[contenteditable]:not([contenteditable="false"]), [aria-haspopup], ' +
      '[role~="button"], [role~="link"], [role~="tab"], [role~="textbox"], [role~="combobox"], ' +
      '[role~="checkbox"], [role~="radio"], [role~="switch"], [role~="menuitem"], ' +
      '[role~="menuitemcheckbox"], [role~="menuitemradio"], [role~="spinbutton"], [role~="slider"]';
    const scopes = ["[data-issue-header]", "[data-filter-row]"];
    const controlBox = (el: Element): DOMRect | undefined => {
      // The row lets the layout settle before sampling the drawn control boxes.
      const rect = drawn(el);
      return rect !== undefined && rect.width > 0 && rect.height > 0 ? rect : undefined;
    };
    for (const scope of scopes) {
      const el = root.querySelector(scope);
      if (el === null) {
        missing.push(scope);
        continue;
      }
      // The issue header is display: contents: its controls draw, but it has no box of its own.
      // The settled layout determines whether the scope itself draws a box.
      const scopeBox = drawn(el);
      if (scopeBox === undefined && ![...el.querySelectorAll(controlSelector)].some(controlBox)) {
        missing.push(scope);
      }
    }
    const placed = new Map<Element, DOMRect>();
    for (const el of root.querySelectorAll(`:is(${scopes.join(", ")}) :is(${controlSelector})`)) {
      const rect = controlBox(el);
      if (rect === undefined) continue;
      // Keep the outer drawn control only. A wrapper with no box cannot stand for its child.
      let nested = false;
      for (let at = el.parentElement; at !== null && at !== root; at = at.parentElement) {
        if (!placed.has(at)) continue;
        nested = true;
        break;
      }
      if (!nested) placed.set(el, rect);
    }
    // Read the settled Details box in the same sample as the control boxes.
    const detailsRect = drawn(document.querySelector(detailsSelector));
    if (detailsRect === undefined) missing.push(detailsSelector);
    const report = (
      kind: IssueControlOverlap["kind"],
      a: Element,
      first: DOMRect,
      other: () => string,
      second: DOMRect,
      slack: number
    ) => {
      const width = Math.min(first.right, second.right) - Math.max(first.left, second.left);
      const height = Math.min(first.bottom, second.bottom) - Math.max(first.top, second.top);
      if (width <= slack || height <= slack) return;
      overlaps.push({
        first: { box: boxOf(first), selector: locatorOf(a) },
        height,
        kind,
        second: { box: boxOf(second), selector: other() },
        width,
      });
    };
    const entries = [...placed];
    for (const [i, [el, rect]] of entries.entries()) {
      if (detailsRect !== undefined)
        report("details", el, rect, () => detailsSelector, detailsRect, 0);
      for (let j = i + 1; j < entries.length; j += 1) {
        const next = entries[j];
        if (next !== undefined) report("controls", el, rect, () => locatorOf(next[0]), next[1], 1);
      }
    }
  }

  if (!snapshot) return { missing, overlaps };
  const footSelector = "[data-foot-box]";
  // FootSlot's wrapper is the sticky box. Its children use the same origin so scroll and the
  // header's height above it cannot change their y values.
  const foot = pinnedFoot ? root.querySelector(footSelector)?.parentElement : undefined;
  // The settled snapshot records whether the sticky foot draws a box.
  if (pinnedFoot && (foot == null || drawn(foot) === undefined)) missing.push(footSelector);
  const elements: IssueBoxEntry[] = [];
  const indices = new Map<Element, number>();
  for (const el of root.querySelectorAll("*")) {
    // Read each descendant in the same settled snapshot as the issue root.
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
  return { missing, overlaps, snapshot: { elements } };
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
