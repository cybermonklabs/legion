import { useLayoutEffect, useRef } from "react";

import { PANE_CONTENT_SELECTOR, PANE_SCROLLER_SELECTOR } from "./ReadingView";

const PANE = '[data-testid="inbox-pane"]';

const TURN = "[data-inbox-reply]";

const FRAMES_TO_WAIT = 10;

interface FocusNote {
  readonly index: number;
  readonly label: string | null;
  readonly tag: string;
}

interface PaneNote {
  readonly focus: FocusNote | undefined;
  readonly scrollerFocused: boolean;
  readonly selection: readonly [number, number] | undefined;
  readonly turn: { readonly id: string; readonly offset: number } | undefined;
  readonly top: number;
}

function alike(scope: Element, tag: string, label: string | null): HTMLElement[] {
  return [...scope.querySelectorAll<HTMLElement>(tag)].filter(
    (each) => each.getAttribute("aria-label") === label
  );
}

function noteThePane(box: HTMLElement): PaneNote | undefined {
  const pane = box.querySelector<HTMLElement>(PANE) ?? box;
  const content = box.querySelector<HTMLElement>(PANE_CONTENT_SELECTOR);
  const scroller = box.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
  if (content === null && scroller === null) return undefined;
  const active = document.activeElement;
  let focus: FocusNote | undefined;
  if (active instanceof HTMLElement && active !== scroller && pane.contains(active)) {
    const tag = active.tagName.toLowerCase();
    const label = active.getAttribute("aria-label");
    focus = { index: alike(pane, tag, label).indexOf(active), label, tag };
  }
  const top = scroller?.getBoundingClientRect().top ?? 0;
  const turn = [...(content?.querySelectorAll<HTMLElement>(TURN) ?? [])].find(
    (each) => each.getBoundingClientRect().bottom > top
  );
  return {
    focus: focus === undefined || focus.index === -1 ? undefined : focus,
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

function putThePaneBack(box: HTMLElement, note: PaneNote): boolean {
  const pane = box.querySelector<HTMLElement>(PANE) ?? box;
  const content = box.querySelector<HTMLElement>(PANE_CONTENT_SELECTOR);
  const scroller = box.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
  const turn =
    note.turn === undefined
      ? null
      : (content?.querySelector<HTMLElement>(
          `${TURN}[data-inbox-reply="${CSS.escape(note.turn.id)}"]`
        ) ?? null);
  const target =
    note.focus === undefined
      ? undefined
      : alike(pane, note.focus.tag, note.focus.label)[note.focus.index];
  if (scroller === null || (note.turn !== undefined && turn === null)) return false;
  if (note.focus !== undefined && target === undefined) return false;
  if (turn === null || note.turn === undefined) scroller.scrollTop = note.top;
  else {
    scroller.scrollTop +=
      turn.getBoundingClientRect().top - scroller.getBoundingClientRect().top - note.turn.offset;
  }
  if (note.scrollerFocused) {
    scroller.focus({ preventScroll: true });
    return true;
  }
  target?.focus({ preventScroll: true });
  if (
    note.selection !== undefined &&
    (target instanceof HTMLTextAreaElement || target instanceof HTMLInputElement)
  ) {
    target.setSelectionRange(note.selection[0], note.selection[1]);
  }
  return true;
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
    let frames = 0;
    let frame = 0;
    const attempt = () => {
      if (held.current !== note) return;
      if (putThePaneBack(box, note) || frames >= FRAMES_TO_WAIT) {
        held.current = undefined;
        return;
      }
      frames += 1;
      frame = requestAnimationFrame(attempt);
    };
    attempt();
    return () => cancelAnimationFrame(frame);
  });
}
