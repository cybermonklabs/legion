import {
  type FocusEvent,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

import { focusLost } from "../../components/focus-place";
import { WAITING_ITEM } from "../issue-page/waiting";

/**
 * Where the focus goes when the item of Dashboard's list of what waits that holds it leaves the
 * list: the reader's Answer, Decline or Hand on succeeded, the ask is read again
 * (`invalidateOwnerReads`), and its item is no longer drawn. The focus goes to the item that now
 * stands at its place, the item itself and no control inside it: a question's first control is its
 * Hand to select, which a letter or an arrow key on it, closed, changes, and so hands the question
 * on. The place is read from the items that stood beside the one that left and are drawn still:
 * it is after the last of them that stood before it, else at the first of them that stood after
 * it, and at the first item where none of them is drawn still, so an item that arrives above in
 * the same read takes no place of it. Where no item stands at the place, the focus goes to the
 * item before it, and to the list's heading, which takes the focus and is no Tab stop, where the
 * list draws no item. The item past the fifth that the list then draws in the fifth's place is
 * the item at the place, so it takes the focus.
 *
 * Each item is no Tab stop and takes the focus (`tabIndex={-1}`), so a form that leaves the item
 * with the focus in it, the ask body's as its answer lands (`useAnswerFormFocus`'s
 * `handOffFocus`), hands it to the item, and the focus is still in the item when the item leaves.
 * The hand-on moves the focus only where the item that held it has left and the focus went with
 * it, to the page's body: a refused or cancelled write leaves the item, and the focus, where they
 * were, and an item that leaves while the focus is outside it, on a control outside the list or in
 * another item, moves nothing. It works the same on today's page and on the new page, which both
 * draw the list (`WaitingList.tsx`).
 */

/** The item that holds the focus, as it took it. */
interface Held {
  /** The element the list's handlers are on, which draws the items. */
  readonly list: HTMLElement;
  /** The item, by its test id. */
  readonly item: string;
  /** The element that holds the focus. */
  readonly element: Element;
  /** The test ids of the items drawn as it took the focus, in their order. */
  readonly order: readonly string[];
}

/** The items `list` draws, in their order. */
function itemsOf(list: HTMLElement): HTMLElement[] {
  return [...list.querySelectorAll<HTMLElement>(WAITING_ITEM)];
}

/**
 * Whether a focus that left `element` for nothing is the reader's move, which forgets the item it
 * held, and not one the page or the browser made, which keeps it: `element` left the page in a
 * commit, as an item does that its write took out, which is read once that commit is done; it
 * turned disabled, as the Decline dialog's Decline to answer does while its decline is out, which
 * Chromium answers by putting the focus on the body; or the window lost the focus, to another
 * window or tab (`document.hasFocus()`), and `element` still holds the page's focus for when the
 * reader comes back.
 */
function movedOffByReader(element: Element): boolean {
  return element.isConnected && !element.matches(":disabled") && document.hasFocus();
}

/** Hands the focus `held` noted on, and answers the element it focused: the item after the last
 *  item that stood before the one that left and is drawn still, else the first item that stood
 *  after it and is drawn still, else the first item; else the item before that place, else
 *  `heading`. An item drawn since, above or below, takes no place of the one that left. */
function handOn(held: Held, heading: HTMLElement | null): HTMLElement | null {
  const items = itemsOf(held.list);
  const at = new Map(items.map((item, index) => [item.dataset.testid, index]));
  const left = held.order.indexOf(held.item);
  const before = held.order
    .slice(0, left)
    .reverse()
    .find((id) => at.has(id));
  const after = held.order.slice(left + 1).find((id) => at.has(id));
  const place =
    before !== undefined
      ? (at.get(before) ?? 0) + 1
      : after !== undefined
        ? (at.get(after) ?? 0)
        : 0;
  const target = items[place] ?? items[place - 1] ?? heading;
  target?.focus();
  return target;
}

/** The handlers the list puts on its root, which every focus inside it bubbles to, and the
 *  check after each commit of the list that hands on a focus its item took with it. `heading` is
 *  the list's heading, which takes the focus where the list draws no item. */
export function useWaitingFocus(heading: RefObject<HTMLElement | null>): {
  readonly onBlur: (event: FocusEvent<HTMLElement>) => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
} {
  const held = useRef<Held | undefined>(undefined);
  // The element the last hand-on focused, until the same commit's passive effects have run.
  const handed = useRef<HTMLElement | undefined>(undefined);
  const onFocus = useCallback((event: FocusEvent<HTMLElement>) => {
    const list = event.currentTarget;
    const element = event.target;
    const item = element instanceof Element ? element.closest<HTMLElement>(WAITING_ITEM) : null;
    const id = item !== null && list.contains(item) ? item.dataset.testid : undefined;
    held.current =
      id === undefined
        ? undefined
        : {
            element,
            item: id,
            list,
            order: itemsOf(list).map((one) => one.dataset.testid ?? ""),
          };
  }, []);
  // A focus that leaves the list for a control outside it is the reader moving it off, so what
  // it held is forgotten: an item that leaves after that moves no focus, wherever the focus goes
  // next. A move inside the list is noted by `onFocus`. A focus that leaves for nothing is read
  // once the commit it may come from is done (`movedOffByReader`).
  const onBlur = useCallback((event: FocusEvent<HTMLElement>) => {
    const to = event.relatedTarget;
    if (to !== null) {
      if (!(to instanceof Node) || !event.currentTarget.contains(to)) held.current = undefined;
      return;
    }
    const lost = event.target;
    queueMicrotask(() => {
      if (held.current?.element === lost && movedOffByReader(lost)) held.current = undefined;
    });
  }, []);
  // Every commit of the list: the commit that takes an item out, the reads that make it, and the
  // number of items it draws. React hands no handler the focus events fired while it writes a
  // commit's changes to the page, as when the ask body's form hands the focus to the item as it
  // leaves (`handOffFocus`, in a ref's cleanup), so the focus is read here as well.
  useLayoutEffect(() => {
    const now = held.current;
    if (now === undefined) return;
    const items = itemsOf(now.list);
    const item = items.find((drawn) => drawn.dataset.testid === now.item);
    const active = document.activeElement;
    // The focus went to nothing: the browser puts it on the body when the element that held it
    // leaves the page.
    const lost = focusLost();
    if (item !== undefined) {
      if (active !== null && item.contains(active)) {
        // The focus is in the item still, on what holds it now, at the item's place now.
        held.current = {
          ...now,
          element: active,
          order: items.map((drawn) => drawn.dataset.testid ?? ""),
        };
      } else if (!lost || movedOffByReader(now.element)) {
        // The reader moved the focus out of the item (`movedOffByReader`); a focus the page or
        // the browser took is kept, so the item's going still hands it on.
        held.current = undefined;
      }
      return;
    }
    held.current = undefined;
    // A focus made here, after React has written the commit's changes, reaches `onFocus`, which
    // notes the item the hand-on focused before this effect returns: that item's own leaving, with
    // no focus between, hands the focus on again.
    if (lost) handed.current = handOn(now, heading.current) ?? undefined;
  });
  // A part that leaves with the item can give the focus away again in its own passive cleanup,
  // which React runs after this commit's layout effects and before its passive ones: the ask's
  // Decline dialog, closed in the same commit, gives the focus back to its trigger, which has
  // gone, and so to the page's body (`useDialog`). Nothing orders the commit that closes the
  // dialog before the one the asks read again lands in, so the two can be one commit whatever
  // Dashboard renders for. A focus the hand-on made and lost so is made again; a focus on any
  // element stays where it is.
  useEffect(() => {
    const target = handed.current;
    handed.current = undefined;
    if (target?.isConnected === true && focusLost()) target.focus();
  });
  return { onBlur, onFocus };
}
