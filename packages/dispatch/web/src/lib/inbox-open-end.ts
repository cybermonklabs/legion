/**
 * The Inbox open's end rule and what it reads, shared by the application's watcher, the
 * Markdown painter, the React owners, the lab recorder's probe and the judge. It imports nothing
 * from the app, so the frozen base can take it from the head and a page script can carry it.
 *
 * The end rule credits an element moved into view (`inboxOpenEnd`) from records the application's
 * watcher keeps (`inbox-open-watch.ts`), which takes an animation frame callback in every frame
 * while it observes such an element. The intersection observer reads the element's box, which
 * can reach into the view while its words lie outside it, so the watcher counts a record as
 * entering only where, as the record arrives, the element's words read in view, its box stands
 * where the record found it, and no mutation, scroll or resize came since the record; else the
 * element gets no credit and stays missing.
 */

const INBOX_OPEN_IDENTIFIER = "inbox-open:";

/** The part every `elementtiming` value of one Inbox result shares in one selection generation:
 *  `inbox-open:<generation>:<thread or ask>:`. A change of selection mints a new generation, so
 *  an element built for an earlier selection never carries the current open's prefix. */
export function inboxOpenPrefix(generation: string, threadId: string): string {
  return `${INBOX_OPEN_IDENTIFIER}${generation}:${threadId}:`;
}

/** One body's or one timed part's `elementtiming` value under `prefix`. */
export function inboxOpenIdentifier(prefix: string, partId: string): string {
  return `${prefix}${partId}`;
}

/** Whether `identifier` is an Inbox open's at all, whatever its generation or thread. */
export function isInboxOpenIdentifier(identifier: string): boolean {
  return identifier.startsWith(INBOX_OPEN_IDENTIFIER);
}

/** The attribute an owner's inner text box carries: the box that holds a React part's words
 *  inside its link or control, which the owner builds again, tagged, for a new generation. */
export const INBOX_OPEN_TEXT_BOX_ATTRIBUTE = "data-inbox-open-text";

/** Stands in the result for the part of it the page draws after its first frames, so an open is
 *  not complete while it is in view. */
export const INBOX_OPEN_LATER_ATTRIBUTE = "data-inbox-open-later";

/** The text holders the Markdown painter builds tagged: the text blocks, a GitHub snippet's
 *  header groups, the images, the element the plain-text fallback writes into, and a Mermaid
 *  block's disclosure summary and refusal status, which take the tag of the source they replace. */
export const INBOX_OPEN_PAINTED_HOLDERS =
  "p, li, pre, h1, h2, h3, h4, h5, h6, td, th, [data-snippet-part], img, [data-markdown-source], .dispatch-mermaid summary, .dispatch-mermaid [role=status]";

/** Where one kind of timed element stands, on the candidate (`candidate`, which carries the
 *  application's tag) and at the frozen base (`base`, the nearest block box that holds the same
 *  words there), so the lab's probe tags the same words on either build. */
export interface InboxOpenHolderKind {
  readonly part: string;
  readonly candidate: string;
  readonly base: string;
}

export const INBOX_OPEN_HOLDER_KINDS: readonly InboxOpenHolderKind[] = [
  {
    // Inside an Inbox scope the painter tags the holders of every block body it paints, whose root
    // carries `data-inbox-open-body` (an inline body's words are timed by the text box its part
    // builds); the frozen base draws the same words in its body's block root, and a decision's
    // question in the decision block's own content.
    base: `:is(div.dispatch-markdown, [data-proof-block-content]) :is(${INBOX_OPEN_PAINTED_HOLDERS})`,
    candidate: `.dispatch-markdown[data-inbox-open-body] :is(${INBOX_OPEN_PAINTED_HOLDERS})`,
    part: "markdown",
  },
  {
    // The base draws an option's words in its row's flex item, which the candidate makes its box.
    base: "label > input + span, li[data-selected] > span + span",
    candidate: "label > [data-inbox-open-text], li[data-selected] > [data-inbox-open-text]",
    part: "option",
  },
  {
    // A record's state label is an inline-block box of its own on both builds, which the
    // candidate tags.
    base: "[data-ask-record-row] [data-ask-state-label]",
    candidate: "[data-ask-record-row] [data-ask-state-label][data-inbox-open-text]",
    part: "record",
  },
  {
    // A card's and a decision block's state label is an inline-block box of its own on both
    // builds, which the candidate tags.
    base: ":is([data-ask-card-row], header[data-ask-header]) [data-ask-state-label]",
    candidate:
      ":is([data-ask-card-row], header[data-ask-header]) [data-ask-state-label][data-inbox-open-text]",
    part: "label",
  },
  {
    // A malformed decision block's reason is a block of its own in the block's header slot on
    // both builds, which the candidate tags.
    base: "[data-dispatch-ask-header] > p",
    candidate: "[data-ask-malformed-reason][data-inbox-open-text]",
    part: "malformed",
  },
  {
    // The base draws a resolved ask's reason inline in its record line's flex item, beside the
    // line's other words, where the candidate draws it in a box of its own.
    base: "[data-ask-record-row] > span:has(> .dispatch-markdown)",
    candidate: "[data-ask-resolution-reason][data-inbox-open-text]",
    part: "reason",
  },
  {
    // The base draws a failed picture's words inline in the Markdown block that holds its link.
    base: ":is(p, li, td, th, h1, h2, h3, h4, h5, h6):has([data-dispatch-picture])",
    candidate: "[data-dispatch-picture] [data-inbox-open-text]",
    part: "picture",
  },
  {
    // The base draws a post's deleted line inline in its body's box, a reference card's as a block
    // of its own in the card's link, where its title stands, and a citing post's as a block of its
    // own in its row of Referenced by; the candidate draws each in a box of its own.
    base:
      "div:has(> [data-post-deleted]), a > span.block.font-medium[data-post-deleted], " +
      'section[aria-label="Referenced by"] li > [data-post-deleted]',
    candidate: "[data-post-deleted][data-inbox-open-text]",
    part: "deletion",
  },
  {
    // A reference card's title is a block of its own in the card's link on both builds, which
    // the candidate tags; a deleted post's card draws its deleted line there instead, a deletion.
    base: "a > span.block.font-medium:not([data-post-deleted])",
    candidate: "a > [data-inbox-open-text].font-medium",
    part: "card-title",
  },
  {
    // A preview is a block box of its own on both builds, its clamp's, which the candidate tags
    // wherever it is drawn in an Inbox scope: a reference card's under its title, a reply quote's.
    base: "[data-markdown-preview]",
    candidate: "[data-markdown-preview][data-inbox-open-text]",
    part: "preview",
  },
  {
    // A citing issue's, document's, component's or session's title or name in its row of
    // Referenced by is a block of its own on both builds, a paragraph on the base, which the
    // candidate draws as its box. The base names that paragraph by its own class, since a loose
    // list's paragraph in a citing body's excerpt stands in a row's `li` too.
    base: 'section[aria-label="Referenced by"] li > p.whitespace-pre-wrap',
    candidate: 'section[aria-label="Referenced by"] li > [data-inbox-open-text]',
    part: "citation-title",
  },
  {
    // At the frozen base a byline's name is inline words in its link, so the box that times them
    // is the nearest block box around them: its host (a turn head's flex item, the clamp of
    // AskHeader's "Asked by" or of a reply quote), the byline itself where a flex row lays it out,
    // or its link or the asker's clamp where the byline is a flex row. The session's live link
    // beside the name (`↗`, the one link there with a label of its own) holds none of its words. A
    // build that draws the owner's name box times that box instead, so none of these is named where
    // it holds one, and a probe on the candidate covers exactly what the application times.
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
    // An Agent thread's line saying its session is not in the live list is a block of its own
    // after the thread on both builds, which the candidate tags.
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
    // The base draws a requested document's state, once read, in the document's line, a flex
    // item of the request's list, after its name and version; the candidate draws it in a box of
    // its own there.
    base: "[data-request-document]:has(> span:nth-of-type(3))",
    candidate: "[data-request-document] > [data-inbox-open-text]",
    part: "request",
  },
  {
    // A phone's pill naming what the request waits on is a flex item of its line on both
    // builds, which the candidate tags.
    base: "[data-request-awaits]",
    candidate: "[data-request-awaits][data-inbox-open-text]",
    part: "awaits",
  },
  {
    // The base draws an approval chip's label in its button; the candidate draws it in a box
    // inside the button.
    base: 'button.rounded-full[aria-haspopup="dialog"]',
    candidate: "[data-approval-chip-label][data-inbox-open-text]",
    part: "chip",
  },
  {
    // The base draws an earlier approval's line in a paragraph of its own above its Show diff;
    // the candidate draws the line's words up to the approver in a box inside it.
    base: "div:has(> button[aria-expanded]) > p:has(time)",
    candidate: "[data-earlier-approval][data-inbox-open-text]",
    part: "earlier",
  },
];

/**
 * Whether some of what Chromium paints for `element` is shown: that area, cut by every ancestor
 * box that clips it on that axis (a named scroller, a wide table's or a code block's own sideways
 * scroller, an `overflow: hidden` box) and by the window, keeps a non-zero area, and nothing hides
 * it. Chromium credits a text holder with its painted words, which stand inside its box by the
 * line's leading, so where `element` holds words of its own (its text and its inline elements'),
 * the area is their rectangles, cut by its own box too where it clips its overflow; a picture, a
 * drawing, and a box whose words all sit in boxes inside it count by their box, as does an element
 * whose words the browser lays out in no rectangle.
 * `aria-hidden` hides nothing from paint, only from assistive technology, so it does not count.
 * `reading` says what counts. `painted` is what Chromium paints, as above. `placed` counts a box
 * of no size as the pixel at its top-left corner: where it lies rather than what it paints, for a
 * picture that lays out 0 × 0 until its load gives it a size.
 *
 * It refers to nothing outside its own body, so a page script can carry it as source text
 * (`inboxOpenInView.toString()`).
 */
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
  // The window's cut of the box comes first: it costs no style read, and most of a long thread's
  // boxes lie outside it. Words that overflow a box lying wholly outside the window go uncounted.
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
  // A holder that clips its own overflow (a code block scrolled sideways, a name cut with an
  // ellipsis) paints none of its words outside its own box, so its own clip cuts them as an
  // ancestor's does; a box that counts by itself is that box.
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
    // The root's and the body's overflow clip the window itself, which the cut above read.
    if (box === root || box === body) break;
    const style = view.getComputedStyle(box);
    // An inline box or a `display: contents` one has no scrollport of its own to clip with, and
    // an overflow no style sheet gives reads as empty and clips nothing.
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

/**
 * Whether the open demands an Element Timing entry of `element`: a loaded image, or a box of its
 * own (a block, a flex item, an owner's inner text box) whose own inline content holds words.
 * Chromium credits words to the box that paints them, so words inside a block within `element`,
 * inside a drawing, or inside an owner's inner text box are that box's, not `element`'s: a loose
 * list item whose words sit in its paragraph, an empty cell, or a task item holding only its
 * checkbox and a snippet's figure is not demanded.
 *
 * It refers to nothing outside its own body, so a page script can carry it as source text
 * (`inboxOpenDemanded.toString()`).
 */
export function inboxOpenDemanded(element: Element): boolean {
  if (element.localName === "img") {
    const image = element as HTMLImageElement;
    return image.complete && image.naturalWidth > 0;
  }
  const view = element.ownerDocument.defaultView;
  if (view === null) return false;
  const textBox = "data-inbox-open-text";
  // A display the page never set reads as empty where no style sheet gives one: it lays out inline.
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

/** An Element Timing entry as the end rule reads it. `element` is whatever names the element: the
 *  element itself in the page, or a recorded name where the judge reads a record. */
export interface InboxOpenEntry<E> {
  readonly identifier: string;
  readonly element: E | null;
  readonly renderTime: number;
  /** When the paint phase of the entry's frame began, where the browser says: a frame is
   *  presented after its paint phase, so a frame painted before an insertion can be presented
   *  after it. */
  readonly paintTime?: number;
  /** The element's painted area in the viewport, as Chromium took it at the paint. */
  readonly intersectionRect?: { readonly width: number; readonly height: number };
}

/** When `entry`'s element was painted: its frame's paint phase where the browser says, else that
 *  frame's presentation. The end rule dates a paint against an insertion and against a later act
 *  by it, so whatever explains or refuses a paint reads the same time. */
export function inboxOpenPaintedAt(
  entry: Pick<InboxOpenEntry<unknown>, "paintTime" | "renderTime">
): number {
  return entry.paintTime ?? entry.renderTime;
}

/** Why the end rule has no end: why an element in view at the decision has no valid entry, or
 *  that no demanded element was in view at all. `moved_unpainted` names an element Chromium painted
 *  out of view whose move into view, by the page's own layout, came in a frame that painted no
 *  entry of the open. */
export const INBOX_OPEN_MISSING = {
  noEntry: "no_entry",
  paintedOutOfView: "painted_out_of_view",
  movedUnpainted: "moved_unpainted",
  beforeInsertion: "before_insertion",
  otherSelection: "other_selection",
  nothingInView: "nothing_in_view",
} as const;
export type InboxOpenMissing = (typeof INBOX_OPEN_MISSING)[keyof typeof INBOX_OPEN_MISSING];
/** Why one element in view at the decision has no valid entry. */
export type InboxOpenElementMissing = Exclude<
  InboxOpenMissing,
  typeof INBOX_OPEN_MISSING.nothingInView
>;
/** Which reason names an element whose entries fail in different ways: a paint of it as it stands
 *  says more than a stale paint, and a stale paint more than another selection's. */
const MISSING_RANK: Readonly<Record<InboxOpenElementMissing, number>> = {
  [INBOX_OPEN_MISSING.noEntry]: 0,
  [INBOX_OPEN_MISSING.otherSelection]: 1,
  [INBOX_OPEN_MISSING.beforeInsertion]: 2,
  [INBOX_OPEN_MISSING.paintedOutOfView]: 3,
  [INBOX_OPEN_MISSING.movedUnpainted]: 4,
};

/** An element in view whose end the rule took from the frame that moved it into view: when it
 *  entered the view, and the entry painted in that frame whose `renderTime` is that frame's
 *  presentation. */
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

/**
 * The Inbox open's end rule. The open ends at the latest `renderTime` among the valid entries of
 * the demanded elements in view at the decision moment (`inView`), where a valid entry carries
 * `prefix` and more, was painted in view (a non-empty `intersectionRect`) and was painted after
 * the element's latest insertion at that moment (`latestInsertion`). Chromium makes no later entry
 * for an element it painted out of view, and an element put into the page again gets a new entry
 * after it. Where an element in view has no valid entry, the answer names each such element and
 * why instead, and where no demanded element is in view, it says that.
 *
 * One element with no valid entry is credited instead: one whose latest entry since its latest
 * insertion was painted out of view (`p`), and that the page's own layout then moved into view.
 * Its first entering-view record after `p` (`enteredView`, at `t`) places the move in the frame
 * sampled at `frameSampledAt(t)` (`s`). Chromium paints a frame after its animation-frame
 * callbacks and before its intersection records, and presents every entry painted in it at one
 * `renderTime`, so an entry of the open, of any element, painted in `[s, t]` gives the
 * presentation of the frame that moved the element. An element a reader's scroll or resize may
 * have moved in `(p, t]` (`readerActed`) gets no credit; one whose frame painted no such entry is
 * missing as `moved_unpainted`. Without those records an element painted out of view stays
 * missing.
 *
 * So an extra tagged element in view can only make the end later, a missing entry never makes it
 * earlier, and a credit only puts the end at a frame in which the credited element was shown: it
 * never brings the end before a valid entry.
 */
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
  /** The latest time the element, or an element around it, was put into the page at or before
   *  `moment`; undefined where none was recorded. */
  readonly latestInsertion: (element: E, moment: number) => number | undefined;
  readonly moment: number;
  readonly prefix: string;
  /** The time of `element`'s first entering-view record (an intersection record that says it
   *  intersects, after one that said it did not) later than `after` and at or before `moment`. */
  readonly enteredView?: (element: E, after: number, moment: number) => number | undefined;
  /** When the frame holding `time` was sampled: the latest time at or before `time` at which the
   *  watcher's animation frame callback ran. */
  readonly frameSampledAt?: (time: number) => number | undefined;
  /** Whether a reader's scroll of a scroller around `element`, or a reader's resize of the window,
   *  came in `(from, to]`. */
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
  /** The credit of `element`, painted out of view at `paintedOut`, or why it has none. */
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

/** The latest time `element`, or an element around it, was put into the page at or before
 *  `moment`, by `insertedAt`'s record of the latest time each node was put in. Moving an element
 *  puts everything inside it into the page again. */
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
