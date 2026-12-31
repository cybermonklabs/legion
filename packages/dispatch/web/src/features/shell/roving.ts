export function closestMatching(node: Element | null, selector: string): HTMLElement | null {
  return node?.closest<HTMLElement>(selector) ?? null;
}

export function focusOnDocument(): boolean {
  const focused = document.activeElement;
  return focused === null || focused === document.body;
}

export function focusIsLoose(place: Element | null): boolean {
  return focusOnDocument() || (place !== null && document.activeElement?.contains(place) === true);
}

let pageReading: { readonly ends: AbortController; readonly main: HTMLElement } | null = null;

export function takesFocus(element: Element): boolean {
  return (
    element.hasAttribute("tabindex") ||
    (element instanceof HTMLElement && (element.tabIndex >= 0 || element.isContentEditable))
  );
}

function endPageReading(): void {
  pageReading?.ends.abort();
  pageReading = null;
}

export function readPageFrom(main: HTMLElement | null): void {
  if (main === null || document.activeElement !== main) return;
  endPageReading();
  const ends = new AbortController();
  pageReading = { ends, main };
  document.addEventListener(
    "mousedown",
    (event) => {
      if (event.defaultPrevented) return;
      let at = event.target instanceof Element ? event.target : null;
      while (at !== null && !takesFocus(at)) at = at.parentElement;
      if (at === main) endPageReading();
    },
    { signal: ends.signal }
  );
  document.addEventListener(
    "click",
    ({ target }) => {
      const skips = `a[href="#${CSS.escape(main.id)}"]`;
      if (target instanceof Element && target.closest(skips) !== null) endPageReading();
    },
    { signal: ends.signal }
  );
}

export function readsThePage(): boolean {
  return focusOnDocument() || document.activeElement === pageReading?.main;
}

let focusingPageMain: HTMLElement | null = null;
const pageMainLandings = new Set<(main: HTMLElement) => void>();

export function focusPageMain(main: HTMLElement | null, options?: FocusOptions): void {
  if (main === null) return;
  endPageReading();
  const previous = focusingPageMain;
  focusingPageMain = main;
  try {
    main.focus(options);
  } finally {
    focusingPageMain = previous;
  }
  for (const landed of [...pageMainLandings]) landed(main);
}

export function landOnPageMain(main: HTMLElement | null): void {
  focusPageMain(main, { preventScroll: true });
  readPageFrom(main);
}

export function watchPageMainLandings(
  landed: (main: HTMLElement) => void,
  signal: AbortSignal
): void {
  if (signal.aborted) return;
  pageMainLandings.add(landed);
  signal.addEventListener("abort", () => pageMainLandings.delete(landed), { once: true });
}

export function isPageMainFocus(element: Node): boolean {
  return element === focusingPageMain;
}

export function watchFocusLeaving(
  stays: (into: Node, by: "focus" | "press") => boolean,
  moved: () => void
): () => void {
  const watch = new AbortController();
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

export function staysOnControl(origin: Element | null, into: Node): boolean {
  if (origin === null || origin === document.body) return false;
  return origin.matches(ENTRY_CONTROLS) ? origin.contains(into) : origin === into;
}

export function focusedMatching(selector: string): HTMLElement | null {
  const active = document.activeElement;
  return active instanceof HTMLElement && active.matches(selector) ? active : null;
}

function reachableRows(nodes: readonly HTMLElement[]): HTMLElement[] {
  return nodes.filter((node) => node.closest("details:not([open])") === null);
}

export function roveIndex(count: number, at: number, delta: 1 | -1): number {
  if (at === -1) return delta === 1 ? 0 : count - 1;
  return Math.max(0, Math.min(count - 1, at + delta));
}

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

export const ENTRY_CONTROLS = "a[href], button:not(:disabled)";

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
