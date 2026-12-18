/** The nearest element matching `selector` at or above `node`; `null` off any such element. */
export function closestMatching(node: Element | null, selector: string): HTMLElement | null {
  return node?.closest<HTMLElement>(selector) ?? null;
}

/** Whether focus has fallen to the document, where a control that is disabled or leaves the page
 *  drops it. It says only that the control holding the focus went, not who took it: the reader's
 *  own act, or a live update that took away a control the reader had moved to. A hand-on that
 *  answers an act of the reader's tells the two apart with `watchFocusLeaving`. */
export function focusOnDocument(): boolean {
  const focused = document.activeElement;
  return focused === null || focused === document.body;
}

/** Whether nothing holds the focus that `place` is to keep from it: it is on nothing, on the page
 *  itself, or on an element that holds `place`, where no move of the reader's away from `place`
 *  put it. The app focuses its main element at each page change but the first (`app.tsx`), so a
 *  page opened by a link starts with the focus there. And Safari's pointer press of a control
 *  inside `place` can put it on such an element: WebKit's press focuses the first element, from
 *  the pressed one up, that takes a mouse focus. On macOS and iOS a button takes none unless it
 *  has a `tabindex` of its own; an element with a `tabindex` takes one, and so does the root of an
 *  editable area. Where none does, the press takes the focus to the body. `e2e/safari-press.ts`
 *  makes this press for the e2e suite. */
export function focusIsLoose(place: Element | null): boolean {
  return focusOnDocument() || (place !== null && document.activeElement?.contains(place) === true);
}

let focusingPageMain: HTMLElement | null = null;

/** AppShell's page-change hand-off, distinguished from another focus on main;
 * see the module doc of `components/focus-place.ts`. */
export function focusPageMain(main: HTMLElement | null): void {
  if (main === null) return;
  const previous = focusingPageMain;
  focusingPageMain = main;
  try {
    main.focus();
  } finally {
    focusingPageMain = previous;
  }
}

/** Whether AppShell is synchronously placing its page-change focus on this exact element. */
export function isPageMainFocus(element: Node): boolean {
  return element === focusingPageMain;
}

/**
 * Watches whether the reader moves the focus out of a place: from the call on, the first focus
 * that lands on a node `stays` does not accept, or the first pointer press on one, calls `moved`
 * once and ends the watch. `stays` is told which of the two it reads: `"focus"` for a focus that
 * lands (`focusin`), `"press"` for a pointer press (`pointerdown`). A focus that lands on an
 * element holding the node the latest press that `stays` accepted landed on, or on the page
 * itself, is that press's own while the press lasts, from its `pointerdown` to its `mouseup`, its
 * `pointercancel` or the next `pointerdown`, and ends nothing: Safari's pointer press can leave
 * the focus on an element that holds the node pressed, or on the body (`focusIsLoose`). That focus
 * moves at the press's `mousedown`, and on iOS a tap sends its mouse events only after its
 * `pointerup`, so the press lasts to its `mouseup`. A focus that comes to such an element with no
 * such press, as a skip link moves it to the main element, ends the watch. Answers what ends the
 * watch without calling `moved`. A removal or a disable that drops the focus to the body sends
 * neither event, so it ends no watch; `useLeavingWatch` (`hooks/useFocusHandOff.ts`) says why a
 * hand-on that answers an act of the reader's watches the focus from the act on.
 */
export function watchFocusLeaving(
  stays: (into: Node, by: "focus" | "press") => boolean,
  moved: () => void
): () => void {
  const watch = new AbortController();
  // The node the latest press `stays` accepted landed on, while that press lasts.
  let pressed: Node | null = null;
  const leave = () => {
    watch.abort();
    moved();
  };
  const options = { capture: true, signal: watch.signal };
  document.addEventListener(
    "focusin",
    (event) => {
      const into = event.target;
      if (!(into instanceof Node) || stays(into, "focus")) return;
      if (pressed === null || !into.contains(pressed)) leave();
    },
    options
  );
  document.addEventListener(
    "pointerdown",
    (event) => {
      const into = event.target;
      pressed = null;
      if (!(into instanceof Node)) return;
      if (stays(into, "press")) pressed = into;
      else leave();
    },
    options
  );
  const pressEnds = () => {
    pressed = null;
  };
  document.addEventListener("mouseup", pressEnds, options);
  document.addEventListener("pointercancel", pressEnds, options);
  return () => watch.abort();
}

/**
 * The element matching `selector` that holds keyboard focus *itself* - not one merely containing
 * a focused control. Every roving list asks this of its own rows: a key bound to the row acts
 * while the reader is on the row, and stays out of the way while they are in something inside it.
 */
export function focusedMatching(selector: string): HTMLElement | null {
  const active = document.activeElement;
  return active instanceof HTMLElement && active.matches(selector) ? active : null;
}

/**
 * The rows of `nodes` a reader can actually reach, for the keys that step over them and for
 * the `when` that offers those keys - one rule, so the two cannot disagree.
 *
 * A row inside a collapsed `details` is in the DOM, is not rendered, and can take no focus at
 * all, so counting it would dead-end the keys on the row before the band and strand every row
 * past it. None of the lists that rove keeps rows in a closed `details` today - the Inbox
 * renders no row of a folded band and Architecture renders only the current level's rows - and
 * this rule is what lets the next banded list use one safely.
 * `checkVisibility()` would answer this and more, and needs Safari 17.4 / Chrome 105 /
 * Firefox 106; a focus rule is not worth raising the browsers Dispatch runs on.
 */
function reachableRows(nodes: readonly HTMLElement[]): HTMLElement[] {
  return nodes.filter((node) => node.closest("details:not([open])") === null);
}

/** The index one step from `at` through a list of `count` rows: its neighbour, clamped at both
 *  ends; from no row (`at` of -1), the first going down and the last going up. */
export function roveIndex(count: number, at: number, delta: 1 | -1): number {
  if (at === -1) return delta === 1 ? 0 : count - 1;
  return Math.max(0, Math.min(count - 1, at + delta));
}

/**
 * Moves keyboard focus one step through the rows of `nodes` the reader can reach: from
 * `current` to its neighbour, clamped at both ends; when nothing in the list holds focus, to
 * the first node going down and the last going up. Nothing happens when none is reachable.
 */
export function roveFocus(
  nodes: readonly HTMLElement[],
  current: HTMLElement | null,
  delta: 1 | -1
): void {
  const reachable = reachableRows(nodes);
  if (reachable.length === 0) {
    return;
  }
  const at = current === null ? -1 : reachable.indexOf(current);
  reachable[roveIndex(reachable.length, at, delta)]?.focus();
}

/** The controls of an entry a press of Show more can move the focus to, and of the history a
 *  focus can be handed to (`IssueHistory.tsx`). */
export const ENTRY_CONTROLS = "a[href], button:not(:disabled)";

/** Moves the focus to `entry`, the first entry a press of Show more drew: to its first link or
 *  button, and where it holds none, a label or a step's run, to the entry itself, which then
 *  takes a focus moved to it and stays out of the tab order (`tabindex` -1), as a heading of
 *  Details the focus is handed to does. */
export function focusEntry(entry: Element | null | undefined): void {
  if (!(entry instanceof HTMLElement)) return;
  const control = entry.matches(ENTRY_CONTROLS)
    ? entry
    : entry.querySelector<HTMLElement>(ENTRY_CONTROLS);
  if (control !== null) {
    control.focus();
    return;
  }
  if (!entry.hasAttribute("tabindex")) entry.setAttribute("tabindex", "-1");
  entry.focus();
}
