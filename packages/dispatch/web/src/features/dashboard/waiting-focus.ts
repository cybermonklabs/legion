import { type FocusEvent, type RefObject, useCallback, useLayoutEffect, useRef } from "react";

import { firstFocusableIn } from "../../components/focus-place";

/**
 * Where the focus goes when the item of Dashboard's list of what waits that holds it leaves the
 * list (dispatch://INFRA-6626/spec#b-r-focus-stays, R1): the reader's Answer, Decline or Hand on
 * succeeded, the ask is read again (`invalidateOwnerReads`), and its item is no longer drawn. The
 * focus goes to the first control of the item that now stands at its place; where no item stands
 * there, to the first control of the item before it; to that item itself where it has no control;
 * and to the list's heading, which takes the focus and is no Tab stop, where the list draws no
 * item. The item past the fifth that the list then draws in the fifth's place is the item at the
 * place, so it takes the focus.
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

/** The mark every item of the list carries (`WaitingList.tsx`, `dashboard-item-<kind>-<id>`),
 *  by which the new page's walk finds items too (`issue-page/waiting.ts`). */
const ITEM = '[data-testid^="dashboard-item-"]';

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
  return [...list.querySelectorAll<HTMLElement>(ITEM)];
}

/** Hands the focus `held` noted on: its item's place is how many of the items drawn before it
 *  are drawn still. */
function handOn(held: Held, heading: HTMLElement | null): void {
  const items = itemsOf(held.list);
  const drawn = new Set(items.map((item) => item.dataset.testid));
  const place = held.order
    .slice(0, held.order.indexOf(held.item))
    .filter((item) => drawn.has(item)).length;
  const target = items[place] ?? items[place - 1];
  if (target === undefined) {
    heading?.focus();
    return;
  }
  (firstFocusableIn(target, () => true) ?? target).focus();
}

/** The handlers the list puts on its root, which every focus inside it bubbles to, and the
 *  check after each commit of the list that hands on a focus its item took with it. `heading` is
 *  the list's heading, which takes the focus where the list draws no item. */
export function useWaitingFocus(heading: RefObject<HTMLElement | null>): {
  readonly onBlur: (event: FocusEvent<HTMLElement>) => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
} {
  const held = useRef<Held | undefined>(undefined);
  const onFocus = useCallback((event: FocusEvent<HTMLElement>) => {
    const list = event.currentTarget;
    const element = event.target;
    const item = element instanceof Element ? element.closest<HTMLElement>(ITEM) : null;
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
  // A focus that goes to nothing while the element that held it stays in the page is the reader
  // moving it off, so what it held is forgotten. An element that a commit takes out of the page
  // loses the focus the same way, and is read once the commit is done: it keeps what it held.
  const onBlur = useCallback((event: FocusEvent<HTMLElement>) => {
    if (event.relatedTarget !== null) return;
    const lost = event.target;
    queueMicrotask(() => {
      if (lost.isConnected && held.current?.element === lost) held.current = undefined;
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
    const lost = active === null || active === document.body || !active.isConnected;
    if (item !== undefined) {
      if (active !== null && item.contains(active)) {
        // The focus is in the item still, on what holds it now, at the item's place now.
        held.current = {
          ...now,
          element: active,
          order: items.map((drawn) => drawn.dataset.testid ?? ""),
        };
      } else if (!lost || now.element.isConnected) {
        // The reader moved the focus out of the item. A focus that went to nothing as the
        // element holding it left the page is kept, so the item's going still hands it on.
        held.current = undefined;
      }
      return;
    }
    held.current = undefined;
    // A focus made here, after React has written the commit's changes, reaches `onFocus`, which
    // notes the control the hand-on focused and its item before this effect returns: a second act
    // on that control, with no focus between, hands the focus on again.
    if (lost) handOn(now, heading.current);
  });
  return { onBlur, onFocus };
}
