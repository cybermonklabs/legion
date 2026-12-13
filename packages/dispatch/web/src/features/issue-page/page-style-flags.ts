import { type RefObject, useInsertionEffect } from "react";

const ISSUE_PAGE_ACTIVE_ATTRIBUTE = "data-issue-page-active";
const ROW_PAINTING_ATTRIBUTE = "data-row-painting";

const pageOwners = new WeakMap<Element, number>();
const drawingOwners = new WeakMap<Element, number>();

/** The outer page owns the document's stack and scroll padding, including loading and refused
 *  addresses. Insertion runs before child layout measurements and needs no newly attached ref. */
export function useIssuePageStyles(): void {
  useInsertionEffect(
    () => acquire(document.documentElement, ISSUE_PAGE_ACTIVE_ATTRIBUTE, pageOwners),
    []
  );
}

/** Project the queue's existing pending state before landing or dwell layout work. RowPaint
 *  starts false; QueuedNodeRow first queues work in layout, after the stable tree ref is attached.
 *  Cleanup releases its own hold even when RowPaint.stop does not notify on unmount. */
export function useRowPainting(tree: RefObject<HTMLElement | null>, pending: boolean): void {
  useInsertionEffect(() => {
    if (!pending) return;
    const page = tree.current?.closest("[data-issue-page]") ?? null;
    if (page === null) return;
    return acquire(page, ROW_PAINTING_ATTRIBUTE, drawingOwners);
  }, [pending, tree]);
}

/** Count committed owners, not progress: one page or tree leaving must not clear another's flag.
 *  Only the first acquire and last release change the attribute. */
function acquire(
  element: Element,
  attribute: string,
  owners: WeakMap<Element, number>
): () => void {
  const count = owners.get(element) ?? 0;
  owners.set(element, count + 1);
  if (count === 0) element.setAttribute(attribute, "");
  return () => {
    const remaining = (owners.get(element) ?? 0) - 1;
    if (remaining > 0) {
      owners.set(element, remaining);
    } else {
      owners.delete(element);
      element.removeAttribute(attribute);
    }
  };
}
