import { type ReactNode, type RefObject, useLayoutEffect, useRef } from "react";

import { moveTheBox } from "../doc/readers-place";
import { visibleTop } from "../doc/scroll-block";
import { boxOf, visibleBox } from "./pane-geometry";

export interface TheirTurn {
  readonly element: HTMLElement;
  readonly top: number;
}

export interface EarlyThread {
  readonly holds: () => boolean;
  readonly opening: () => boolean;
  readonly theirTurn: RefObject<TheirTurn | undefined>;
}

export function turnAt(element: HTMLElement, column: HTMLElement): TheirTurn {
  return { element, top: element.getBoundingClientRect().top - visibleTop(column) };
}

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
  const least = Math.max(
    Math.ceil(at.bottom - kept - box.bottom),
    Math.floor(turn.top - box.height) + 1
  );
  const most = Math.min(Math.floor(at.top - kept - box.top), Math.floor(turn.top));
  moveTheBox(column, kept + (least > most ? 0 : Math.min(Math.max(least, 0), most)));
}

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

export const footerReleases = new WeakMap<Element, () => void>();

export function turnInView(host: HTMLElement, column: HTMLElement): TheirTurn | undefined {
  const top = visibleTop(column);
  const turns = host.querySelectorAll<HTMLElement>("[data-inbox-thread-turn]");
  const element =
    [...turns].find((turn) => turn.getBoundingClientRect().bottom > top) ??
    host.querySelector<HTMLElement>("[data-inbox-thread], [data-inbox-decision-footer]");
  return element === null ? undefined : turnAt(element, column);
}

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

export function outsideAt(element: Element, column: HTMLElement, top: number): boolean {
  const box = visibleBox(column);
  const rect = element.getBoundingClientRect();
  const start = rect.top - box.top + column.scrollTop;
  return start + rect.height <= top || start >= top + box.height;
}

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
