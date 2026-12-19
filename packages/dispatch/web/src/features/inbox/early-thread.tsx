/**
 * A thread drawn alone before its document places it, and a decision's footer drawn so: the turn
 * of it the reading column keeps in place for the reader, and the move of its element, whole, into
 * the block that places it (`DocumentPane`).
 */

import { type ReactNode, type RefObject, useLayoutEffect, useRef } from "react";

import { moveTheBox } from "../doc/readers-place";
import { visibleTop } from "../doc/scroll-block";
import { boxOf, visibleBox } from "./pane-geometry";

/** The turn of an early thread the column holds in place, and where it stands under the column's
 *  visible top (`visibleTop`): the one the early stage opened at, from that scroll, while the
 *  column may be written, and the one the reader left in view once they have taken the column
 *  over. */
export interface TheirTurn {
  readonly element: HTMLElement;
  readonly top: number;
}

/** A thread drawn alone before its document places it (`DocumentPane`). */
export interface EarlyThread {
  /** The thread stands alone above the document with its turns drawn, so the reader reads it
   *  there: no section or mark is placed over it. */
  readonly holds: () => boolean;
  /** The thread stands alone still to open: not under its block, neither opened there nor its
   *  read given up. The placement's clocks wait for it (`holdSection`). Online every attempt of
   *  the read ends within its deadline and retries, so it opens or gives up; while the browser is
   *  offline the read is paused, and the column stays held until the reader acts or selects
   *  another item. */
  readonly opening: () => boolean;
  /** The thread stands under its block, has told where it opens and opens in this layout phase
   *  (`DocumentThreadPlacement.opened`): selected in a document already drawn, its block takes it
   *  before it tells. No section or mark is placed over it first. */
  readonly opensUnderBlock: () => boolean;
  /** The turn the early stage and then the placement hold in place. */
  readonly theirTurn: RefObject<TheirTurn | undefined>;
}

/** `element` as the reader's turn: where it stands under the column's visible top now. */
export function turnAt(element: HTMLElement, column: HTMLElement): TheirTurn {
  return { element, top: element.getBoundingClientRect().top - visibleTop(column) };
}

/** Puts the reader's turn back where it stood under the column's visible top. Given the
 *  comment's mark, the same write also brings the whole mark into view by the least scroll that
 *  keeps the turn's start inside the column, so the reader sees the words the comment is about
 *  beside the turn the early stage showed them. Where no scroll shows the whole mark with the
 *  turn's start inside the column, the turn keeps its place and nothing else moves: a scroll part
 *  of the way would show no more of the mark and hide most of the turn. One write for both, so no
 *  frame shows the turn kept and the mark not yet brought. */
export function keepTheirTurn(
  turn: TheirTurn,
  column: HTMLElement,
  mark?: { readonly content: HTMLElement; readonly selector: string }
): void {
  if (!turn.element.isConnected) return;
  const box = visibleBox(column);
  const kept = turn.element.getBoundingClientRect().top - box.top - turn.top;
  const at = mark === undefined ? undefined : boxOf(mark.content, mark.selector);
  if (at === undefined) {
    moveTheBox(column, kept);
    return;
  }
  // Once kept, a further move of `m` whole pixels leaves the turn's start `turn.top - m` under the
  // column's visible top, and the mark from `at.top - kept - m` to `at.bottom - kept - m` on the
  // screen: the moves from `least` to `most` show the whole mark with the turn's start inside the
  // column.
  const least = Math.max(
    Math.ceil(at.bottom - kept - box.bottom),
    Math.floor(turn.top - box.height) + 1
  );
  const most = Math.min(Math.floor(at.top - kept - box.top), Math.floor(turn.top));
  moveTheBox(column, kept + (least > most ? 0 : Math.min(Math.max(least, 0), most)));
}

/** Where a thread's element is held: an empty element of its own, which takes the thread's
 *  element into it as it mounts. */
export function ThreadHost({
  hold,
}: {
  hold: (target: HTMLElement) => (() => void) | undefined;
}): ReactNode {
  const target = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (target.current !== null) return hold(target.current);
  }, [hold]);
  return <div ref={target} />;
}

/** The release of each decision footer's element, which a holder that takes another element in
 *  its place calls (`moveThreadHost`). */
export const footerReleases = new WeakMap<Element, () => void>();

/** The first turn of the thread in `host` that reaches below the column's visible top, which is
 *  the turn the reader is reading, or the thread itself, or the decision's footer, where none
 *  does. */
export function turnInView(host: HTMLElement, column: HTMLElement): TheirTurn | undefined {
  const top = visibleTop(column);
  const turns = host.querySelectorAll<HTMLElement>("[data-inbox-thread-turn]");
  const element =
    [...turns].find((turn) => turn.getBoundingClientRect().bottom > top) ??
    host.querySelector<HTMLElement>("[data-inbox-thread], [data-inbox-decision-footer]");
  return element === null ? undefined : turnAt(element, column);
}

/** A decision's question as the reader's turn once its footer moves into `footerSlot`: the
 *  question the block draws in the live editor, held where the early form's question stands under
 *  the column's visible top now. Undefined where the early question is out of the column's view,
 *  which leaves the reader on what they scrolled to, and where the block shows no question of its
 *  own - a retired document's context hides its block's text and takes the early form's question
 *  itself.
 */
export function questionTurn(
  questionHost: HTMLElement,
  footerSlot: HTMLElement,
  column: HTMLElement
): TheirTurn | undefined {
  const early = questionHost.querySelector<HTMLElement>("[data-ask-question]");
  const content = footerSlot
    .closest("[data-dispatch-ask-block]")
    ?.querySelector<HTMLElement>(":scope > [data-proof-block-content]");
  const question = content?.firstElementChild;
  if (early === null || content == null || content.hidden || !(question instanceof HTMLElement)) {
    return undefined;
  }
  const box = visibleBox(column);
  const { bottom, top } = early.getBoundingClientRect();
  if (bottom <= box.top || top >= box.bottom) return undefined;
  return { element: question, top: top - box.top };
}

/** Whether `element`, drawn in `column`'s content, would stand wholly outside the column's visible
 *  box (`visibleBox`) with the column scrolled to `top`: a card whose foot stands within the band
 *  the column keeps clear for the phone's strip counts as out of view. */
export function outsideAt(element: Element, column: HTMLElement, top: number): boolean {
  const box = visibleBox(column);
  const rect = element.getBoundingClientRect();
  const start = rect.top - box.top + column.scrollTop;
  return start + rect.height <= top || start >= top + box.height;
}

/** Moves the thread's element into `target`, keeping the focus, the caret and the selection in it.
 *  A removal drops all three, and the browser's own move (`moveBefore`) keeps the focus but is not
 *  held to keep a selection, so whatever the move changed is put back. A holder holds one
 *  element: moving one in takes out the one held before, such as the footer of the decision
 *  selected before, and a decision footer taken out so is released (`footerReleases`). */
export function moveThreadHost(host: HTMLElement, target: HTMLElement): void {
  for (const held of [...target.children]) {
    if (held === host) continue;
    held.remove();
    footerReleases.get(held)?.();
  }
  if (host.parentElement === target) return;
  const page = host.ownerDocument;
  const active = page.activeElement;
  const focused = active instanceof HTMLElement && host.contains(active) ? active : undefined;
  const field =
    focused instanceof HTMLTextAreaElement || focused instanceof HTMLInputElement
      ? {
          direction: focused.selectionDirection ?? undefined,
          element: focused,
          end: focused.selectionEnd,
          start: focused.selectionStart,
        }
      : undefined;
  const selection = page.getSelection();
  const range =
    selection?.anchorNode && selection.focusNode && host.contains(selection.anchorNode)
      ? {
          anchor: selection.anchorNode,
          anchorOffset: selection.anchorOffset,
          focus: selection.focusNode,
          focusOffset: selection.focusOffset,
        }
      : undefined;
  const into = target as HTMLElement & { moveBefore?: (node: Node, child: Node | null) => void };
  if (typeof into.moveBefore === "function" && host.isConnected && target.isConnected) {
    into.moveBefore(host, null);
  } else {
    target.append(host);
  }
  if (focused !== undefined && page.activeElement !== focused) {
    focused.focus({ preventScroll: true });
  }
  if (field !== undefined && field.start !== null && field.end !== null) {
    if (
      field.element.selectionStart !== field.start ||
      field.element.selectionEnd !== field.end ||
      (field.element.selectionDirection ?? undefined) !== field.direction
    ) {
      field.element.setSelectionRange(field.start, field.end, field.direction);
    }
  } else if (
    range !== undefined &&
    (selection?.anchorNode !== range.anchor ||
      selection.anchorOffset !== range.anchorOffset ||
      selection.focusNode !== range.focus ||
      selection.focusOffset !== range.focusOffset)
  ) {
    selection?.setBaseAndExtent(range.anchor, range.anchorOffset, range.focus, range.focusOffset);
  }
}
