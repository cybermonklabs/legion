interface ElementPaint extends PerformanceEntry {
  readonly element: Element | null;
  readonly renderTime: number;
  readonly loadTime: number;
}

interface LayoutShiftEntry extends PerformanceEntry {
  readonly value: number;
  readonly hadRecentInput: boolean;
  readonly sources: readonly {
    readonly node: Node | null;
    readonly previousRect: DOMRectReadOnly;
    readonly currentRect: DOMRectReadOnly;
  }[];
}

export interface Box {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

export interface Shift {
  readonly value: number;
  readonly time: number;
  readonly input: boolean;
  readonly sources: readonly string[];
}

export interface LoadReading {
  readonly firstScreen: number | null;
  readonly lastPainted: string;
  readonly lcp: number | null;
  readonly lcpElement: string;
  readonly cls: number;
  readonly shifts: readonly Shift[];
  readonly moved: readonly string[];
  readonly rowsMoved: readonly string[];
  readonly focusInSight: boolean | null;
  readonly viewRowAt: number | null;
  readonly longAfterViewRow: number;
  readonly longestEvent: number;
  readonly words: readonly string[];
  readonly hiddenWords: readonly string[];
  readonly frames: readonly { readonly at: number; readonly signature: string }[];
  readonly scrolls: readonly string[];
  readonly reads: readonly string[];
  readonly longTasks: readonly string[];
  readonly paints: readonly string[];
}

export type ActCondition =
  | { readonly kind: "view"; readonly tab: string }
  | { readonly kind: "folded" | "unfolded"; readonly rows: readonly string[] }
  | { readonly kind: "selected"; readonly row: string }
  | { readonly kind: "dialog" }
  | { readonly kind: "details" };

export interface ActReading {
  readonly at: number | null;
  readonly shownAt: number | null;
  readonly press: number | null;
  readonly firstRead: number | null;
  readonly lastAnswer: number | null;
}

export interface LoadProbe {
  readonly read: (tab: string, pattern: string) => LoadReading;
  readonly quiet: () => { readonly now: number; readonly quietSince: number };
  readonly watch: (condition: ActCondition) => void;
  readonly act: () => ActReading;
}

declare global {
  interface Window {
    __loadProbe: LoadProbe;
  }
}

export const WORD_PATTERN = "[a-z]+\\d{3}word";

export function installLoadProbe(): void {
  const rowSelector = '[role="treeitem"][data-tree-row]';
  const controlSelector = 'button, a[href], [role="tab"], [role="button"], input, select';
  const paints: { element: Element | null; time: number }[] = [];
  const lcps: { element: string; time: number }[] = [];
  const shifts: Shift[] = [];
  const longTasks: { start: number; duration: number }[] = [];
  const events: { start: number; duration: number }[] = [];
  const presses: number[] = [];
  const firstBoxes = new Map<string, { screen: Box; page: Box }>();
  let firstRows: Map<string, Box> | null = null;
  let focusInSight: boolean | null = null;
  let viewRowAt: number | null = null;
  const FRAMES_MS = 4_000;
  const FRAMED = [
    "issue-loading-head",
    "issue-loading-body",
    "issue-header",
    "issue-tabs",
    "issue-body",
  ];
  const frames: { at: number; signature: string }[] = [];
  const scrolls: string[] = [];
  let lastMove: { at: number; what: string } | null = null;
  let watched: {
    condition: ActCondition;
    since: number;
    at: number | null;
    shownAt: number | null;
  } | null = null;

  const describe = (element: Element | null | undefined): string => {
    if (element === null || element === undefined) return "(gone)";
    const words = (element.textContent ?? "").trim().replace(/\s+/g, " ").slice(0, 60);
    const test = element.getAttribute("data-testid");
    const marked = element.parentElement?.closest("[data-testid]")?.getAttribute("data-testid");
    const classes = (element.getAttribute("class") ?? "").slice(0, 50);
    return `${element.tagName.toLowerCase()}${test === null ? "" : `[${test}]`}${marked === undefined ? "" : ` in [${marked}]`}${classes === "" ? "" : ` .${classes}`} "${words}"`;
  };
  const rectOf = (element: Element): Box => {
    if (getComputedStyle(element).display !== "contents") {
      const rect = element.getBoundingClientRect();
      return { height: rect.height, width: rect.width, x: rect.x, y: rect.y };
    }
    const parts = [...element.children]
      .map(rectOf)
      .filter((box) => box.width > 0 || box.height > 0);
    if (parts.length === 0) return { height: 0, width: 0, x: 0, y: 0 };
    const left = Math.min(...parts.map((box) => box.x));
    const top = Math.min(...parts.map((box) => box.y));
    const right = Math.max(...parts.map((box) => box.x + box.width));
    const bottom = Math.max(...parts.map((box) => box.y + box.height));
    return { height: bottom - top, width: right - left, x: left, y: top };
  };
  const boxOf = (element: Element): Box => rectOf(element);
  const pageBoxOf = (element: Element): Box => {
    const box = rectOf(element);
    return { ...box, x: box.x + scrollX, y: box.y + scrollY };
  };
  const inSight = (element: Element): boolean => {
    const rect = element.getBoundingClientRect();
    return rect.width > 0 && rect.height > 0 && rect.bottom > 0 && rect.top < innerHeight;
  };
  const round = (box: Box): string =>
    `${Math.round(box.x)},${Math.round(box.y)} ${Math.round(box.width)}x${Math.round(box.height)}`;
  const controls = (): [string, Element][] => {
    const found: [string, Element][] = [];
    const band = document.querySelector(
      '[data-testid="issue-header"], [data-testid="issue-loading-head"]'
    );
    if (band !== null) found.push(["band", band]);
    const seen = new Map<string, number>();
    for (const [region, selector] of [
      ["header", '[data-testid="issue-header"]'],
      ["views", '[data-testid="issue-tabs"]'],
    ] as const) {
      for (const control of document.querySelector(selector)?.querySelectorAll(controlSelector) ??
        []) {
        if (!control.checkVisibility()) continue;
        const name =
          control.id ||
          control.getAttribute("data-testid") ||
          control.getAttribute("aria-label") ||
          (control.textContent ?? "").replace(/\d+/g, "").trim().slice(0, 40);
        const base = `${region}:${control.tagName.toLowerCase()}:${name}`;
        const count = (seen.get(base) ?? 0) + 1;
        seen.set(base, count);
        found.push([count === 1 ? base : `${base}#${count}`, control]);
      }
    }
    return found;
  };
  const uncovered = (element: Element): boolean => {
    const rect = element.getBoundingClientRect();
    const x = Math.min(Math.max(rect.left + 24, 0), innerWidth - 1);
    const y = Math.min(Math.max(rect.top + Math.min(rect.height / 2, 10), 0), innerHeight - 1);
    const top = document.elementFromPoint(x, y);
    return top !== null && element.contains(top);
  };
  const met = (condition: ActCondition): { shown: boolean; done: boolean } => {
    switch (condition.kind) {
      case "view": {
        const panel = document.getElementById(`issue-${condition.tab}-panel`);
        if (panel === null || panel.hidden || !panel.checkVisibility()) {
          return { done: false, shown: false };
        }
        const drawn = panel.innerText
          .split("\n")
          .some((line) => line.trim() !== "" && !/^Loading\b/.test(line.trim()));
        return { done: drawn, shown: true };
      }
      case "folded":
      case "unfolded": {
        const visible = condition.rows.map(
          (id) =>
            document.querySelector(`[data-tree-row="${CSS.escape(id)}"]`)?.checkVisibility() ===
            true
        );
        const done =
          condition.kind === "folded" ? visible.every((one) => !one) : visible.every((one) => one);
        return { done, shown: done };
      }
      case "selected": {
        const row = document.querySelector(
          `[data-tree-row="${CSS.escape(condition.row)}"][aria-selected="true"]`
        );
        const done = row !== null && inSight(row) && uncovered(row);
        return { done, shown: done };
      }
      case "dialog": {
        const done = [...document.querySelectorAll('[role="dialog"]')].some((dialog) =>
          dialog.checkVisibility()
        );
        return { done, shown: done };
      }
      case "details": {
        const done = [
          ...document.querySelectorAll('aside[data-details], [data-testid="desktop-margin-shell"]'),
        ].some((details) => details.checkVisibility() && inSight(details));
        return { done, shown: done };
      }
    }
  };

  const read = (tab: string, pattern: string): LoadReading => {
    const panel = document.getElementById(`issue-${tab}-panel`);
    let firstScreen: number | null = null;
    let lastPainted = "";
    for (const paint of paints) {
      const element = paint.element;
      if (element === null || !element.isConnected || panel === null) continue;
      if (!panel.contains(element) || !inSight(element) || !element.checkVisibility()) continue;
      if (firstScreen === null || paint.time > firstScreen) {
        firstScreen = paint.time;
        lastPainted = describe(element);
      }
    }
    let cls = 0;
    let session = { first: 0, last: 0, value: 0 };
    for (const shift of shifts) {
      if (shift.input) continue;
      session =
        session.value > 0 && shift.time - session.last < 1000 && shift.time - session.first < 5000
          ? { first: session.first, last: shift.time, value: session.value + shift.value }
          : { first: shift.time, last: shift.time, value: shift.value };
      cls = Math.max(cls, session.value);
    }
    const moved: string[] = [];
    const same = (one: Box, other: Box) =>
      Math.abs(one.x - other.x) <= 1 &&
      Math.abs(one.y - other.y) <= 1 &&
      Math.abs(one.width - other.width) <= 1 &&
      Math.abs(one.height - other.height) <= 1;
    for (const [key, control] of controls()) {
      const first = firstBoxes.get(key);
      if (first === undefined) continue;
      const now = boxOf(control);
      if (!same(first.screen, now) && !same(first.page, pageBoxOf(control))) {
        moved.push(`${key} ${round(first.screen)} -> ${round(now)}`);
      }
    }
    const rowsMoved: string[] = [];
    for (const [id, first] of firstRows ?? []) {
      const row = document.querySelector(`[data-tree-row="${CSS.escape(id)}"]`);
      const now = row === null ? null : boxOf(row);
      if (now === null) rowsMoved.push(`${id} gone`);
      else if (Math.abs(now.y - first.y) > 1 || Math.abs(now.x - first.x) > 1) {
        rowsMoved.push(`${id} ${round(first)} -> ${round(now)}`);
      }
    }
    const found = new Set<string>();
    const hidden = new Set<string>();
    if (panel !== null) {
      const words = new RegExp(pattern, "g");
      const walker = document.createTreeWalker(panel, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const shown = node.parentElement?.checkVisibility({ visibilityProperty: true }) === true;
        for (const word of node.textContent?.match(words) ?? []) (shown ? found : hidden).add(word);
      }
    }
    const lcp = lcps.at(-1);
    const after = viewRowAt ?? Number.POSITIVE_INFINITY;
    const reads = performance
      .getEntriesByType("resource")
      .filter((entry) => new URL(entry.name).pathname.startsWith("/api/"))
      .filter((entry) => entry instanceof PerformanceResourceTiming)
      .map((entry) => {
        const url = new URL(entry.name);
        return `${url.pathname}${url.search} ${Math.round(entry.startTime)}-${Math.round(entry.responseEnd)}`;
      });
    return {
      cls,
      firstScreen,
      focusInSight,
      frames,
      hiddenWords: [...hidden].filter((word) => !found.has(word)),
      lastPainted,
      lcp: lcp?.time ?? null,
      lcpElement: lcp?.element ?? "",
      longAfterViewRow: Math.max(
        0,
        ...longTasks.filter((task) => task.start >= after).map((task) => task.duration)
      ),
      longestEvent: Math.max(0, ...events.map((event) => event.duration)),
      longTasks: longTasks.map((task) => `${Math.round(task.start)}+${Math.round(task.duration)}`),
      paints: paints
        .filter((paint) => paint.element !== null && inSight(paint.element))
        .sort((one, other) => other.time - one.time)
        .slice(0, 4)
        .map((paint) => `${Math.round(paint.time)} ${describe(paint.element)}`),
      moved,
      reads,
      rowsMoved,
      scrolls,
      shifts: shifts.filter((shift) => !shift.input && shift.value >= 0.001),
      viewRowAt,
      words: [...found],
    };
  };

  const act = (): ActReading => {
    if (watched === null) throw new Error("no act is watched");
    const { at, shownAt, since } = watched;
    const press = presses.filter((time) => time >= since).at(-1) ?? null;
    const reads = performance
      .getEntriesByType("resource")
      .filter(
        (entry) =>
          new URL(entry.name).pathname.startsWith("/api/") &&
          press !== null &&
          entry.startTime >= press &&
          (at === null || entry.startTime <= at)
      );
    const answers = reads
      .filter((entry) => entry instanceof PerformanceResourceTiming)
      .map((entry) => entry.responseEnd)
      .filter((end) => at === null || end <= at);
    return {
      at,
      firstRead: reads.length === 0 ? null : Math.min(...reads.map((entry) => entry.startTime)),
      lastAnswer: answers.length === 0 ? null : Math.max(...answers),
      press,
      shownAt,
    };
  };

  window.__loadProbe = {
    act,
    quiet: () => {
      const last = longTasks.at(-1);
      return {
        now: performance.now(),
        quietSince: last === undefined ? 0 : last.start + last.duration,
      };
    },
    read,
    watch: (condition) => {
      watched = { at: null, condition, shownAt: null, since: performance.now() };
    },
  };

  try {
    performance.setResourceTimingBufferSize(10_000);
  } catch {}
  const mark = (element: Element) => {
    if (!element.hasAttribute("elementtiming")) element.setAttribute("elementtiming", "load-probe");
  };
  new MutationObserver((records) => {
    for (const record of records) {
      for (const node of record.addedNodes) {
        if (!(node instanceof Element)) continue;
        mark(node);
        for (const inner of node.querySelectorAll("*")) mark(inner);
      }
    }
  }).observe(document, { childList: true, subtree: true });
  const observe = <T extends PerformanceEntry>(
    type: string,
    take: (entry: T) => void,
    threshold?: number
  ) => {
    try {
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries() as T[]) take(entry);
      }).observe({
        buffered: true,
        type,
        ...(threshold === undefined ? {} : { durationThreshold: threshold }),
      });
    } catch {}
  };
  observe<ElementPaint>("element", (entry) => {
    paints.push({ element: entry.element, time: entry.renderTime || entry.loadTime });
  });
  observe("largest-contentful-paint", (entry) => {
    if (!(entry instanceof LargestContentfulPaint)) return;
    lcps.push({ element: describe(entry.element), time: entry.startTime });
  });
  observe<LayoutShiftEntry>("layout-shift", (entry) => {
    shifts.push({
      input: entry.hadRecentInput,
      sources: entry.sources.slice(0, 3).map((source) => {
        const node = source.node instanceof Element ? source.node : source.node?.parentElement;
        const before = source.previousRect;
        const after = source.currentRect;
        return `${describe(node)} y ${Math.round(before.y)}->${Math.round(after.y)} h ${Math.round(before.height)}->${Math.round(after.height)}`;
      }),
      time: entry.startTime,
      value: entry.value,
    });
  });
  observe("longtask", (entry) => {
    longTasks.push({ duration: entry.duration, start: entry.startTime });
  });
  observe(
    "event",
    (entry) => {
      events.push({ duration: entry.duration, start: entry.startTime });
    },
    16
  );
  const noteMove = (what: string) => {
    lastMove = { at: performance.now(), what };
  };
  const intoView = Element.prototype.scrollIntoView;
  Element.prototype.scrollIntoView = function (this: Element, ...options) {
    noteMove(`scrollIntoView ${describe(this)}`);
    return intoView.apply(this, options);
  };
  const focus = HTMLElement.prototype.focus;
  HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
    if (options?.preventScroll !== true) noteMove(`focus ${describe(this)}`);
    return focus.call(this, options);
  };
  const scrollTo = window.scrollTo;
  window.scrollTo = function (this: Window, ...options: unknown[]) {
    noteMove("window.scrollTo");
    return Reflect.apply(scrollTo, this, options);
  } as typeof window.scrollTo;
  window.addEventListener(
    "scroll",
    () => {
      if (scrolls.length >= 8) return;
      const now = performance.now();
      const cause =
        lastMove !== null && now - lastMove.at < 250
          ? ` after ${lastMove.what} at ${Math.round(lastMove.at)}`
          : "";
      scrolls.push(`${Math.round(now)} y=${Math.round(scrollY)}${cause}`);
    },
    { capture: true, passive: true }
  );
  for (const type of ["pointerdown", "keydown"]) {
    window.addEventListener(
      type,
      (event) => {
        if (event.isTrusted) presses.push(event.timeStamp);
      },
      true
    );
  }
  const frame = (now: number) => {
    if (now < FRAMES_MS) {
      const signature = FRAMED.map((test) => {
        const element = document.querySelector(`[data-testid="${test}"]`);
        if (element === null) return `${test}:-`;
        const box = rectOf(element);
        if (box.height === 0 || element.closest("[hidden]") !== null) return `${test}:-`;
        return `${test}:${Math.round(box.y)}+${Math.round(box.height)}`;
      }).join(" ");
      if (frames.at(-1)?.signature !== signature) frames.push({ at: Math.round(now), signature });
    }
    const views = document.querySelector('[data-testid="issue-tabs"]');
    if (viewRowAt === null && views?.checkVisibility() === true) viewRowAt = now;
    for (const [key, control] of controls()) {
      if (!firstBoxes.has(key)) {
        firstBoxes.set(key, { page: pageBoxOf(control), screen: boxOf(control) });
      }
    }
    if (firstRows === null) {
      const rows = [...document.querySelectorAll(rowSelector)].filter(inSight);
      if (rows.length > 0) {
        firstRows = new Map(
          rows.map((row) => [row.getAttribute("data-tree-row") ?? "", boxOf(row)])
        );
        const focus = document.querySelector(`${rowSelector}[tabindex="0"]`);
        const box = focus?.getBoundingClientRect();
        focusInSight =
          box === undefined
            ? null
            : box.top >= 0 && box.top < innerHeight && box.bottom <= innerHeight + 1;
      }
    }
    if (watched !== null && watched.at === null) {
      const state = met(watched.condition);
      if (state.shown && watched.shownAt === null) watched.shownAt = now;
      if (state.done) watched.at = now;
    }
    requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);
}
