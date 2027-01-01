import { useLayoutEffect, useRef } from "react";

import { PANE_CONTENT_SELECTOR, PANE_SCROLLER_SELECTOR } from "./ReadingView";

const FOCUSABLE = "a[href], button, input, select, textarea, [tabindex]";

const TURN = "[data-inbox-reply]";

interface PaneNote {
  readonly focus: number | undefined;
  readonly scrollerFocused: boolean;
  readonly selection: readonly [number, number] | undefined;
  readonly turn: { readonly id: string; readonly offset: number } | undefined;
  readonly top: number;
}

function noteThePane(box: HTMLElement): PaneNote | undefined {
  const content = box.querySelector<HTMLElement>(PANE_CONTENT_SELECTOR);
  const scroller = box.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
  if (content === null && scroller === null) return undefined;
  const active = document.activeElement;
  const focusables = content === null ? [] : [...content.querySelectorAll(FOCUSABLE)];
  const index = active === null ? -1 : focusables.indexOf(active);
  const top = scroller?.getBoundingClientRect().top ?? 0;
  const turn = [...(content?.querySelectorAll<HTMLElement>(TURN) ?? [])].find(
    (each) => each.getBoundingClientRect().bottom > top
  );
  return {
    focus: index === -1 ? undefined : index,
    scrollerFocused: scroller !== null && active === scroller,
    selection:
      active instanceof HTMLTextAreaElement || active instanceof HTMLInputElement
        ? [active.selectionStart ?? 0, active.selectionEnd ?? 0]
        : undefined,
    top: scroller?.scrollTop ?? 0,
    turn:
      turn?.dataset.inboxReply === undefined
        ? undefined
        : { id: turn.dataset.inboxReply, offset: turn.getBoundingClientRect().top - top },
  };
}

function putThePaneBack(box: HTMLElement, note: PaneNote): void {
  const content = box.querySelector<HTMLElement>(PANE_CONTENT_SELECTOR);
  const scroller = box.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
  if (scroller !== null) {
    const turn =
      note.turn === undefined
        ? null
        : (content?.querySelector<HTMLElement>(
            `${TURN}[data-inbox-reply="${CSS.escape(note.turn.id)}"]`
          ) ?? null);
    if (turn === null || note.turn === undefined) scroller.scrollTop = note.top;
    else {
      const shift =
        turn.getBoundingClientRect().top - scroller.getBoundingClientRect().top - note.turn.offset;
      scroller.scrollTop += shift;
    }
  }
  if (note.scrollerFocused) {
    scroller?.focus({ preventScroll: true });
    return;
  }
  if (note.focus === undefined || content === null) return;
  const target = content.querySelectorAll<HTMLElement>(FOCUSABLE)[note.focus];
  target?.focus({ preventScroll: true });
  if (
    note.selection !== undefined &&
    (target instanceof HTMLTextAreaElement || target instanceof HTMLInputElement)
  ) {
    target.setSelectionRange(note.selection[0], note.selection[1]);
  }
}

export function useKeptAcrossLayouts(box: HTMLElement | null, columns: boolean): void {
  const was = useRef(columns);
  const held = useRef<PaneNote | undefined>(undefined);
  if (was.current !== columns) {
    was.current = columns;
    held.current = box === null ? undefined : noteThePane(box);
  }
  useLayoutEffect(() => {
    const note = held.current;
    if (note === undefined || box === null) return;
    held.current = undefined;
    putThePaneBack(box, note);
  });
}
