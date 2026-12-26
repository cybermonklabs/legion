import { holdOpeningShell, noteOpening, openingIdentity } from "../../lib/opening-diagnostic";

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

let focusingPageMain: HTMLElement | null = null;
let focusingPageArrival: object | undefined;

const pageMainOwners = new WeakMap<
  HTMLElement,
  { readonly arrival: object; readonly take: () => boolean }
>();

export function ownPageMainFocus(
  main: HTMLElement,
  arrival: object,
  take: () => boolean
): () => void {
  const owner = { arrival, take };
  pageMainOwners.set(main, owner);
  return () => {
    if (pageMainOwners.get(main) === owner) pageMainOwners.delete(main);
  };
}

export function focusPageMain(main: HTMLElement | null, arrival?: object): void {
  if (main === null) return;
  const detail = {
    address: `${window.location.pathname}${window.location.search}${window.location.hash}`,
    arrival: openingIdentity(arrival),
    main,
  };
  noteOpening("shell-main-request", detail);
  const handoff = () => {
    noteOpening("shell-main-grant", detail);
    const owner = pageMainOwners.get(main);
    const matching = arrival !== undefined && owner?.arrival === arrival;
    const taken = matching && owner.take();
    noteOpening("shell-main-owner-answer", { ...detail, matching, taken });
    if (taken) return;
    const previous = focusingPageMain;
    const previousArrival = focusingPageArrival;
    focusingPageMain = main;
    focusingPageArrival = arrival;
    try {
      main.focus();
      noteOpening("shell-main-focused", detail);
    } finally {
      focusingPageMain = previous;
      focusingPageArrival = previousArrival;
    }
  };
  if (!holdOpeningShell(handoff, detail)) handoff();
}

export function isPageMainFocus(element: Node, arrival?: object): boolean {
  return element === focusingPageMain && (arrival === undefined || arrival === focusingPageArrival);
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
