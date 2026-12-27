const INBOX_OPEN_IDENTIFIER = "inbox-open:";

export function inboxOpenPrefix(generation: string, threadId: string): string {
  return `${INBOX_OPEN_IDENTIFIER}${generation}:${threadId}:`;
}

export function inboxOpenIdentifier(prefix: string, partId: string): string {
  return `${prefix}${partId}`;
}

export function isInboxOpenIdentifier(identifier: string): boolean {
  return identifier.startsWith(INBOX_OPEN_IDENTIFIER);
}

export const INBOX_OPEN_TEXT_BOX_ATTRIBUTE = "data-inbox-open-text";

export const INBOX_OPEN_LATER_ATTRIBUTE = "data-inbox-open-later";

export const INBOX_OPEN_PAINTED_HOLDERS =
  "p, li, pre, h1, h2, h3, h4, h5, h6, td, th, [data-snippet-part], img, [data-markdown-source], .dispatch-mermaid summary, .dispatch-mermaid [role=status]";

export interface InboxOpenHolderKind {
  readonly part: string;
  readonly candidate: string;
  readonly base: string;
}

export const INBOX_OPEN_HOLDER_KINDS: readonly InboxOpenHolderKind[] = [
  {
    base: `:is(div.dispatch-markdown, [data-proof-block-content]) :is(${INBOX_OPEN_PAINTED_HOLDERS})`,
    candidate: `.dispatch-markdown[data-inbox-open-body] :is(${INBOX_OPEN_PAINTED_HOLDERS})`,
    part: "markdown",
  },
  {
    base: "label > input + span, li[data-selected] > span + span",
    candidate: "label > [data-inbox-open-text], li[data-selected] > [data-inbox-open-text]",
    part: "option",
  },
  {
    base: "[data-ask-record-row] [data-ask-state-label]",
    candidate: "[data-ask-record-row] [data-ask-state-label][data-inbox-open-text]",
    part: "record",
  },
  {
    base: ":is([data-ask-card-row], header[data-ask-header]) [data-ask-state-label]",
    candidate:
      ":is([data-ask-card-row], header[data-ask-header]) [data-ask-state-label][data-inbox-open-text]",
    part: "label",
  },
  {
    base: "[data-dispatch-ask-header] > p",
    candidate: "[data-ask-malformed-reason][data-inbox-open-text]",
    part: "malformed",
  },
  {
    base: "[data-ask-record-row] > span:has(> .dispatch-markdown)",
    candidate: "[data-ask-resolution-reason][data-inbox-open-text]",
    part: "reason",
  },
  {
    base: ":is(p, li, td, th, h1, h2, h3, h4, h5, h6):has([data-dispatch-picture])",
    candidate: "[data-dispatch-picture] [data-inbox-open-text]",
    part: "picture",
  },
  {
    base:
      "div:has(> [data-post-deleted]), a > span.block.font-medium[data-post-deleted], " +
      'section[aria-label="Referenced by"] li > [data-post-deleted]',
    candidate: "[data-post-deleted][data-inbox-open-text]",
    part: "deletion",
  },
  {
    base: "a > span.block.font-medium:not([data-post-deleted])",
    candidate: "a > [data-inbox-open-text].font-medium",
    part: "card-title",
  },
  {
    base: "[data-markdown-preview]",
    candidate: "[data-markdown-preview][data-inbox-open-text]",
    part: "preview",
  },
  {
    base: 'section[aria-label="Referenced by"] li > p.whitespace-pre-wrap',
    candidate: 'section[aria-label="Referenced by"] li > [data-inbox-open-text]',
    part: "citation-title",
  },
  {
    base:
      ":has(> [data-agent-name]):not(:has([data-inbox-open-text])), " +
      "[data-agent-name]:not(:has([data-inbox-open-text])), " +
      "[data-agent-name] > a:not([aria-label]):not(:has([data-inbox-open-text])), " +
      "[data-agent-name] [data-ask-asker-name]:not(:has([data-inbox-open-text]))",
    candidate: "[data-agent-name] [data-inbox-open-text]",
    part: "byline",
  },
  {
    base: "fieldset > button[type=submit]",
    candidate: "fieldset > button[type=submit] > [data-inbox-open-text]",
    part: "composer",
  },
  {
    base: '[data-testid="agent-session-ended"]',
    candidate: '[data-testid="agent-session-ended"][data-inbox-open-text]',
    part: "ended",
  },
  {
    base: "[data-approval-request-approve]",
    candidate: "[data-approval-request-approve] > [data-inbox-open-text]",
    part: "approval",
  },
  {
    base: "[data-request-document]:has(> span:nth-of-type(3))",
    candidate: "[data-request-document] > [data-inbox-open-text]",
    part: "request",
  },
  {
    base: "[data-request-awaits]",
    candidate: "[data-request-awaits][data-inbox-open-text]",
    part: "awaits",
  },
  {
    base: 'button.rounded-full[aria-haspopup="dialog"]',
    candidate: "[data-approval-chip-label][data-inbox-open-text]",
    part: "chip",
  },
  {
    base: "div:has(> button[aria-expanded]) > p:has(time)",
    candidate: "[data-earlier-approval][data-inbox-open-text]",
    part: "earlier",
  },
];

export function inboxOpenInView(
  element: Element,
  reading: "painted" | "placed" = "painted"
): boolean {
  if (element.closest("[hidden]") !== null) return false;
  if (element.checkVisibility?.({ opacityProperty: true, visibilityProperty: true }) === false) {
    return false;
  }
  const owner = element.ownerDocument;
  const view = owner.defaultView;
  if (view === null) return false;
  const box = element.getBoundingClientRect();
  const bounds =
    reading === "placed"
      ? {
          bottom: Math.max(box.bottom, box.top + 1),
          left: box.left,
          right: Math.max(box.right, box.left + 1),
          top: box.top,
        }
      : box;
  if (
    Math.min(bounds.right, view.innerWidth) <= Math.max(bounds.left, 0) ||
    Math.min(bounds.bottom, view.innerHeight) <= Math.max(bounds.top, 0)
  ) {
    return false;
  }
  const painted: { left: number; top: number; right: number; bottom: number }[] = [];
  const pictures = ["canvas", "embed", "iframe", "img", "object", "svg", "video"];
  const ownWords = (node: Node): void => {
    for (const child of node.childNodes) {
      if (child.nodeType === 3) {
        if ((child.nodeValue ?? "").trim() === "") continue;
        const words = owner.createRange();
        words.selectNodeContents(child);
        for (const rect of words.getClientRects()) painted.push(rect);
        continue;
      }
      if (child.nodeType !== 1) continue;
      const inner = child as Element;
      if (inner.localName === "svg" || inner.hasAttribute("data-inbox-open-text")) continue;
      const { display } = view.getComputedStyle(inner);
      if (display === "" || display === "inline" || display === "contents") ownWords(inner);
    }
  };
  if (!pictures.includes(element.localName)) ownWords(element);
  const firstClip = painted.length > 0 ? element : element.parentElement;
  if (painted.length === 0) painted.push(bounds);
  let left = 0;
  let top = 0;
  let right = view.innerWidth;
  let bottom = view.innerHeight;
  const shows = () =>
    painted.some(
      (rect) =>
        Math.min(rect.right, right) > Math.max(rect.left, left) &&
        Math.min(rect.bottom, bottom) > Math.max(rect.top, top)
    );
  if (!shows()) return false;
  const root = owner.documentElement;
  const body = owner.body;
  for (let box = firstClip; box !== null; box = box.parentElement) {
    if (box === root || box === body) break;
    const style = view.getComputedStyle(box);
    if (style.display === "contents" || style.display === "inline") continue;
    const clipsX = style.overflowX !== "visible" && style.overflowX !== "";
    const clipsY = style.overflowY !== "visible" && style.overflowY !== "";
    if (!clipsX && !clipsY) continue;
    const outer = box.getBoundingClientRect();
    const boxLeft = outer.left + box.clientLeft;
    const boxTop = outer.top + box.clientTop;
    if (clipsX) {
      left = Math.max(left, boxLeft);
      right = Math.min(right, boxLeft + box.clientWidth);
    }
    if (clipsY) {
      top = Math.max(top, boxTop);
      bottom = Math.min(bottom, boxTop + box.clientHeight);
    }
    if (!shows()) return false;
  }
  return true;
}

export function inboxOpenDemanded(element: Element): boolean {
  if (element.localName === "img") {
    const image = element as HTMLImageElement;
    return image.complete && image.naturalWidth > 0;
  }
  const view = element.ownerDocument.defaultView;
  if (view === null) return false;
  const textBox = "data-inbox-open-text";
  const inline = (box: Element): boolean => {
    const { display } = view.getComputedStyle(box);
    return display === "" || display === "inline" || display === "contents";
  };
  if (!element.hasAttribute(textBox) && inline(element)) return false;
  const holdsWords = (node: Node): boolean => {
    for (const child of node.childNodes) {
      if (child.nodeType === 3) {
        if ((child.nodeValue ?? "").trim() !== "") return true;
        continue;
      }
      if (child.nodeType !== 1) continue;
      const inner = child as Element;
      if (inner.localName === "svg" || inner.hasAttribute(textBox)) continue;
      if (inline(inner) && holdsWords(inner)) return true;
    }
    return false;
  };
  return holdsWords(element);
}

export interface InboxOpenEntry<E> {
  readonly identifier: string;
  readonly element: E | null;
  readonly renderTime: number;
  readonly paintTime?: number;
  readonly intersectionRect?: { readonly width: number; readonly height: number };
}

export function inboxOpenPaintedAt(
  entry: Pick<InboxOpenEntry<unknown>, "paintTime" | "renderTime">
): number {
  return entry.paintTime ?? entry.renderTime;
}

export const INBOX_OPEN_MISSING = {
  noEntry: "no_entry",
  paintedOutOfView: "painted_out_of_view",
  movedUnpainted: "moved_unpainted",
  beforeInsertion: "before_insertion",
  otherSelection: "other_selection",
  nothingInView: "nothing_in_view",
} as const;
export type InboxOpenMissing = (typeof INBOX_OPEN_MISSING)[keyof typeof INBOX_OPEN_MISSING];
export type InboxOpenElementMissing = Exclude<
  InboxOpenMissing,
  typeof INBOX_OPEN_MISSING.nothingInView
>;
const MISSING_RANK: Readonly<Record<InboxOpenElementMissing, number>> = {
  [INBOX_OPEN_MISSING.noEntry]: 0,
  [INBOX_OPEN_MISSING.otherSelection]: 1,
  [INBOX_OPEN_MISSING.beforeInsertion]: 2,
  [INBOX_OPEN_MISSING.paintedOutOfView]: 3,
  [INBOX_OPEN_MISSING.movedUnpainted]: 4,
};

export interface InboxOpenCredit<E> {
  readonly element: E;
  readonly enteredAt: number;
  readonly entry: InboxOpenEntry<E>;
}

export type InboxOpenEnd<E> =
  | { readonly end: number; readonly credited: readonly InboxOpenCredit<E>[] }
  | {
      readonly missing: readonly {
        readonly element: E;
        readonly reason: InboxOpenElementMissing;
      }[];
    }
  | { readonly missing: readonly []; readonly reason: typeof INBOX_OPEN_MISSING.nothingInView };

export function inboxOpenEnd<E>({
  entries,
  inView,
  latestInsertion,
  moment,
  prefix,
  enteredView,
  frameSampledAt,
  readerActed,
}: {
  readonly entries: readonly InboxOpenEntry<E>[];
  readonly inView: readonly E[];
  readonly latestInsertion: (element: E, moment: number) => number | undefined;
  readonly moment: number;
  readonly prefix: string;
  readonly enteredView?: (element: E, after: number, moment: number) => number | undefined;
  readonly frameSampledAt?: (time: number) => number | undefined;
  readonly readerActed?: (element: E, from: number, to: number) => boolean;
}): InboxOpenEnd<E> {
  if (inView.length === 0) return { missing: [], reason: INBOX_OPEN_MISSING.nothingInView };
  const own = (identifier: string) =>
    identifier.startsWith(prefix) && identifier.length > prefix.length;
  const judged = new Map<
    E,
    {
      readonly inserted: number | undefined;
      end?: number;
      reason: InboxOpenElementMissing;
      paintedOut?: number;
    }
  >();
  for (const element of inView) {
    judged.set(element, {
      inserted: latestInsertion(element, moment),
      reason: INBOX_OPEN_MISSING.noEntry,
    });
  }
  for (const entry of entries) {
    const verdict = entry.element === null ? undefined : judged.get(entry.element);
    if (verdict === undefined) continue;
    let reason: InboxOpenElementMissing | undefined;
    const rect = entry.intersectionRect;
    const paintedAt = inboxOpenPaintedAt(entry);
    if (!own(entry.identifier)) {
      reason = INBOX_OPEN_MISSING.otherSelection;
    } else if (verdict.inserted !== undefined && paintedAt <= verdict.inserted) {
      reason = INBOX_OPEN_MISSING.beforeInsertion;
    } else if (rect !== undefined && (rect.width <= 0 || rect.height <= 0)) {
      reason = INBOX_OPEN_MISSING.paintedOutOfView;
      verdict.paintedOut = Math.max(verdict.paintedOut ?? Number.NEGATIVE_INFINITY, paintedAt);
    }
    if (reason === undefined) {
      verdict.end = Math.max(verdict.end ?? Number.NEGATIVE_INFINITY, entry.renderTime);
    } else if (MISSING_RANK[reason] > MISSING_RANK[verdict.reason]) {
      verdict.reason = reason;
    }
  }
  const moved = (element: E, paintedOut: number): InboxOpenCredit<E> | InboxOpenElementMissing => {
    const enteredAt = enteredView?.(element, paintedOut, moment);
    if (enteredAt === undefined || readerActed?.(element, paintedOut, enteredAt) === true) {
      return INBOX_OPEN_MISSING.paintedOutOfView;
    }
    const sampledAt = frameSampledAt?.(enteredAt);
    if (sampledAt === undefined) return INBOX_OPEN_MISSING.paintedOutOfView;
    let entry: InboxOpenEntry<E> | undefined;
    for (const candidate of entries) {
      const { paintTime } = candidate;
      if (
        paintTime === undefined ||
        paintTime < sampledAt ||
        paintTime > enteredAt ||
        !own(candidate.identifier)
      ) {
        continue;
      }
      if (entry === undefined || candidate.renderTime > entry.renderTime) entry = candidate;
    }
    return entry === undefined ? INBOX_OPEN_MISSING.movedUnpainted : { element, enteredAt, entry };
  };
  let end = Number.NEGATIVE_INFINITY;
  const missing: { element: E; reason: InboxOpenElementMissing }[] = [];
  const credited: InboxOpenCredit<E>[] = [];
  for (const [element, verdict] of judged) {
    if (verdict.end !== undefined) {
      end = Math.max(end, verdict.end);
      continue;
    }
    const credit =
      verdict.reason === INBOX_OPEN_MISSING.paintedOutOfView && verdict.paintedOut !== undefined
        ? moved(element, verdict.paintedOut)
        : verdict.reason;
    if (typeof credit === "object") {
      credited.push(credit);
      end = Math.max(end, credit.entry.renderTime);
    } else {
      missing.push({ element, reason: credit });
    }
  }
  return missing.length > 0 ? { missing } : { credited, end };
}

export function inboxOpenLatestInsertion(
  element: Node,
  insertedAt: (node: Node) => number | undefined,
  moment: number
): number | undefined {
  let latest: number | undefined;
  for (let node: Node | null = element; node !== null; node = node.parentNode) {
    const at = insertedAt(node);
    if (at !== undefined && at <= moment && (latest === undefined || at > latest)) latest = at;
  }
  return latest;
}
