/** What the recorder keeps of one marked element. */
interface Shown {
  /** The recorder's own number for the element, one per DOM node. */
  readonly n: number;
  readonly tag: string;
  readonly ptag: string | null;
  /** The Inbox row the element is drawn in (`data-inbox-row`), and that row's type. */
  readonly row: string | null;
  readonly type: string | null;
  /** Whether the element is in the Inbox's empty state (`data-inbox-empty`). */
  readonly empty: boolean;
  readonly len: number;
  /** FNV-1a of the element's text. */
  readonly hash: number;
}

/** What the recorder keeps of one read the page sent under `/api/` or `/auth/`: its path and
 *  query, when it was sent, and when it was answered with the answer's status. A read that ends
 *  with no answer, such as one the page aborts, has no `answered` record. */
type Read = { readonly kind: "read"; readonly at: number; readonly path: string } & (
  | { readonly phase: "sent" }
  | { readonly phase: "answered"; readonly status: number }
);

export type ColdLoadRecord =
  | (Shown & { readonly kind: "add" | "remove"; readonly at: number })
  | (Shown & { readonly kind: "paint"; readonly at: number; readonly rt: number })
  | Read;

export type Paint = Extract<ColdLoadRecord, { kind: "paint" }>;

declare global {
  interface Window {
    /** What the recorder below kept of this load, in the order it saw it. */
    __inboxColdLoad?: ColdLoadRecord[];
  }
}

/** The fields of a `PerformanceElementTiming` entry the recorder reads, which TypeScript's DOM
 *  library does not declare. */
interface ElementTimingEntry {
  readonly element: Element | null;
  readonly id: string;
  readonly identifier: string;
  readonly renderTime: number;
}

/**
 * Runs in the page before any of its own scripts. It is serialised into the page, so it reads
 * nothing from this module.
 */
export function recordColdLoad({ clone }: { clone: boolean }): void {
  const mark = "inbox-cold-load";
  const log: ColdLoadRecord[] = [];
  window.__inboxColdLoad = log;
  const numbers = new WeakMap<Element, number>();
  const last = new WeakMap<Element, Shown>();
  const byProbeId = new Map<string, Shown>();
  let next = 0;
  const holdsText = (element: Element): boolean => {
    for (let child = element.firstChild; child !== null; child = child.nextSibling) {
      if (child.nodeType === Node.TEXT_NODE && (child.nodeValue ?? "").trim() !== "") return true;
    }
    return false;
  };
  const describe = (element: Element): Shown => {
    const n = numbers.get(element) ?? ++next;
    numbers.set(element, n);
    const text = element.textContent ?? "";
    let hash = 2166136261;
    for (let i = 0; i < text.length; i++) hash = Math.imul(hash ^ text.charCodeAt(i), 16777619);
    const row = element.closest("[data-inbox-row]");
    // A removed element is no longer under its row or the empty state, so it is described as it
    // was last seen.
    const seen = last.get(element);
    return {
      empty: element.closest("[data-inbox-empty]") !== null || (seen?.empty ?? false),
      hash: hash >>> 0,
      len: text.length,
      n,
      ptag: element.parentElement?.tagName ?? seen?.ptag ?? null,
      row: row?.getAttribute("data-inbox-row") ?? seen?.row ?? null,
      tag: element.tagName,
      type:
        row?.querySelector("[data-inbox-kind]")?.getAttribute("data-inbox-kind") ??
        seen?.type ??
        null,
    };
  };
  const scan = (node: Node, kind: "add" | "remove"): void => {
    if (!(node instanceof Element)) return;
    for (const element of [node, ...node.querySelectorAll(`[elementtiming="${mark}"]`)]) {
      if (!element.matches(`[elementtiming="${mark}"]`)) continue;
      const shown =
        kind === "remove" ? (last.get(element) ?? describe(element)) : describe(element);
      last.set(element, shown);
      if (!element.id) element.id = `${mark}-${shown.n}`;
      byProbeId.set(element.id, shown);
      log.push({ at: Math.round(performance.now()), kind, ...shown });
    }
  };
  const markOne = (element: Element): void => {
    if (!element.hasAttribute("elementtiming") && holdsText(element)) {
      element.setAttribute("elementtiming", mark);
    }
  };
  const markIn = (node: Node): void => {
    if (!(node instanceof Element)) return;
    for (const element of [node, ...node.querySelectorAll("*")]) markOne(element);
  };
  let cloned = false;
  /** The recorder's negative control: the first row that paints is taken out and a copy of it,
   *  which no data put there, drawn in its place. */
  const cloneRow = (painted: Element): void => {
    const row = painted.closest("[data-inbox-row]");
    if (cloned || row === null) return;
    cloned = true;
    setTimeout(() => {
      // `cloneNode` is typed as a `Node`; a clone of an element is an element.
      const copy = row.cloneNode(true) as Element;
      for (const element of [copy, ...copy.querySelectorAll(`[id^="${mark}-"]`)]) {
        if (element.id.startsWith(`${mark}-`)) element.removeAttribute("id");
      }
      row.replaceWith(copy);
    }, 50);
  };
  new MutationObserver((mutations) => {
    for (const mutation of mutations) {
      for (const node of mutation.removedNodes) scan(node, "remove");
      if (mutation.target instanceof Element) markOne(mutation.target);
      for (const node of mutation.addedNodes) markIn(node);
      for (const node of mutation.addedNodes) scan(node, "add");
    }
  }).observe(document, { childList: true, subtree: true });
  new PerformanceObserver((list) => {
    // Element Timing's entries, which the DOM library types as plain `PerformanceEntry`.
    const entries = list.getEntries() as unknown as readonly ElementTimingEntry[];
    for (const entry of entries) {
      if (entry.identifier !== mark) continue;
      const shown = entry.element === null ? byProbeId.get(entry.id) : describe(entry.element);
      if (shown === undefined) continue;
      if (entry.element !== null) {
        last.set(entry.element, shown);
        if (clone) cloneRow(entry.element);
      }
      log.push({
        at: Math.round(performance.now()),
        kind: "paint",
        rt: Math.round(entry.renderTime),
        ...shown,
      });
    }
  }).observe({ buffered: true, type: "element" });
  // Each read under `/api/` or `/auth/`, as it is sent and as it is answered. The page's own
  // `Request` is read off `window`, as the page's own `fetch` is.
  const send = window.fetch;
  const reading = async (
    input: Parameters<typeof window.fetch>[0],
    init?: Parameters<typeof window.fetch>[1]
  ): Promise<Response> => {
    const url = new URL(
      input instanceof window.Request ? input.url : String(input),
      window.location.href
    );
    if (!url.pathname.startsWith("/api/") && !url.pathname.startsWith("/auth/")) {
      return send(input, init);
    }
    const path = `${url.pathname}${url.search}`;
    log.push({ at: Math.round(performance.now()), kind: "read", path, phase: "sent" });
    const answer = await send(input, init);
    log.push({
      at: Math.round(performance.now()),
      kind: "read",
      path,
      phase: "answered",
      status: answer.status,
    });
    return answer;
  };
  window.fetch = reading as typeof window.fetch;
}

