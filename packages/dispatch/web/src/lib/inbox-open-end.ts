/**
 * The Inbox open's end rule and what it reads, shared by the application's watcher, the
 * Markdown painter, the React owners, the lab recorder's probe and the judge. It imports nothing
 * from the app, so the frozen base can take it from the head and a page script can carry it.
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

/** The text holders the Markdown painter builds tagged: the text blocks, a GitHub snippet's
 *  header groups, the images, and the element the plain-text fallback writes into. */
export const INBOX_OPEN_PAINTED_HOLDERS =
  "p, li, pre, h1, h2, h3, h4, h5, h6, td, th, [data-snippet-part], img, [data-markdown-source]";

/** Where one kind of timed element stands, on the candidate (`candidate`, which carries the
 *  application's tag) and at the frozen base (`base`, the nearest block box that holds the same
 *  words there), so the lab's probe tags the same words on either build. */
export interface InboxOpenHolderKind {
  readonly part: string;
  readonly candidate: string;
  readonly base: string;
}

export const INBOX_OPEN_HOLDER_KINDS: readonly InboxOpenHolderKind[] = [
  { base: INBOX_OPEN_PAINTED_HOLDERS, candidate: INBOX_OPEN_PAINTED_HOLDERS, part: "markdown" },
];

/**
 * Whether some area of `element` is shown: its box, cut by every ancestor box that clips it on
 * that axis (a named scroller, a wide table's or a code block's own sideways scroller, an
 * `overflow: hidden` box) and by the window, keeps a non-zero area, and nothing hides it.
 *
 * It refers to nothing outside its own body, so a page script can carry it as source text
 * (`inboxOpenInView.toString()`).
 */
export function inboxOpenInView(element: Element): boolean {
  if (element.closest("[hidden], [aria-hidden=true]") !== null) return false;
  if (element.checkVisibility?.({ opacityProperty: true, visibilityProperty: true }) === false) {
    return false;
  }
  const view = element.ownerDocument.defaultView;
  if (view === null) return false;
  const rect = element.getBoundingClientRect();
  let left = rect.left;
  let top = rect.top;
  let right = rect.right;
  let bottom = rect.bottom;
  if (right <= left || bottom <= top) return false;
  const root = element.ownerDocument.documentElement;
  const body = element.ownerDocument.body;
  for (let box = element.parentElement; box !== null; box = box.parentElement) {
    // The root's and the body's overflow clip the window itself, which the last step reads.
    if (box === root || box === body) break;
    const style = view.getComputedStyle(box);
    // An inline box or a `display: contents` one has no scrollport of its own to clip with.
    if (style.display === "contents" || style.display === "inline") continue;
    const clipsX = style.overflowX !== "visible";
    const clipsY = style.overflowY !== "visible";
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
    if (right <= left || bottom <= top) return false;
  }
  left = Math.max(left, 0);
  top = Math.max(top, 0);
  right = Math.min(right, view.innerWidth);
  bottom = Math.min(bottom, view.innerHeight);
  return right > left && bottom > top;
}
