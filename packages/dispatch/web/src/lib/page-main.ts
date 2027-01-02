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
  const focused = document.activeElement;
  return focused === null || focused === document.body || focused === pageReading?.main;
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
