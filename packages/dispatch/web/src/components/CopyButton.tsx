import { type MouseEvent, type ReactNode, useEffect, useRef, useState } from "react";

import { focusOnDocument, watchFocusLeaving } from "../features/shell/roving";
import { useCopyFeedback } from "../hooks/useCopyFeedback";
import { COPY_FALLBACK_ATTRIBUTE } from "../lib/clipboard";
import {
  dangerText,
  linkHoverText,
  linkText,
  pageFailedText,
  pageMutedText,
  pageRowAct,
  pageStatusDoneText,
  successText,
} from "../theme/classes";
import { useTooltips } from "./tooltips";

/** Copies `value` to the clipboard and confirms inline for 1.5 s ("Copied") or reports the
 *  failure until the next attempt. With `children` the button shows that label before the
 *  icon (e.g. the tmux target itself); without, it is an icon-only button whose 44 px tap
 *  target shrinks to 32 px on desktop like the issue pin. On failure the hint says to select
 *  the text when the button already shows the value, and otherwise prints the value in a
 *  selectable `<code>` so a manual copy is still one step away.
 *
 *  `value` may be a function of the click, for a button whose modifier keys choose what it
 *  copies; such a button names itself through `label`, since the default `Copy <what> <value>`
 *  needs one value to print. */
export function CopyButton({
  children,
  className,
  label,
  value,
  what,
}: {
  children?: ReactNode;
  className?: string;
  label?: string;
  value: string | ((event: MouseEvent<HTMLButtonElement>) => string);
  what: string;
}): ReactNode {
  const tooltips = useTooltips();
  // Inside `NoTooltips` each colour is one of the new issue page's: the control is that page's
  // quiet act, muted words that turn ink and underline under the pointer, and its confirmation
  // is the page's passed green or failed red.
  const look = tooltips ? `${linkText} ${linkHoverText}` : `${pageMutedText} ${pageRowAct}`;
  const { copy, reset, status } = useCopyFeedback();
  // Inside `NoTooltips` the clipboard write is the button's own write. From a press until `status`
  // leaves `idle` the copy is out: the button carries `aria-disabled` (never `disabled`, which
  // would drop the focus to the page's body in a browser) and a press of it does nothing. The
  // press follows the focus meanwhile (`followFocus`). `copyText`'s fallback, which runs where
  // the clipboard is missing or refuses, puts the focus in a temporary text box
  // (`COPY_FALLBACK_ATTRIBUTE`) and removes it, which leaves the focus on the document
  // (`focusOnDocument`). That loss is the copy's own, so the focus goes back where the reader had
  // it: right after `copy` returns, where the fallback ran at once, and once `status` leaves
  // `idle`, where it ran after the clipboard refused. Where the reader has not moved since the
  // press, neither to another element nor by a press elsewhere, that is the button, even where
  // the box took the focus from the body: Safari focuses no button a pointer press lands on, so
  // after such a press the focus is on the body until the box takes it. Where the reader moved
  // the focus to another control while the copy was out, it is that control, where it was on the
  // page as the box took the focus and still is. A box that took the focus from the body once the
  // reader had moved gives none back: a live update that took away the control the reader moved
  // to, or a click on plain text, left it there, and it stays there. A press clears `status`
  // first, so a copy that lands "Copied" while the last one still shows it changes `status` too.
  // The copy is no longer out then and the press is forgotten, so the next press copies again. A
  // focus anywhere else is left where it is.
  const trail = useRef<FocusTrail | null>(null);
  const [copyOut, setCopyOut] = useState(false);
  useEffect(() => {
    if (status === "idle" || trail.current === null) return;
    returnFocus(trail.current);
    trail.current.stop();
    trail.current = null;
    setCopyOut(false);
  }, [status]);
  useEffect(() => () => trail.current?.stop(), []);
  const name = label ?? (typeof value === "string" ? `Copy ${what} ${value}` : `Copy ${what}`);
  const shape =
    children === undefined
      ? "min-w-11 justify-center md:min-w-8"
      : "max-w-full gap-1 px-1 font-mono text-xs font-medium select-text";
  // Inside `NoTooltips` what the button draws can be a value (an ask card's tmux target), and so
  // is what a failed copy prints: each breaks anywhere, and a button that draws one narrows to
  // its line rather than keep its width. A button that draws only its icon holds no value and
  // keeps its size.
  const width = tooltips || children === undefined ? "shrink-0" : "min-w-0";

  return (
    <>
      <button
        aria-disabled={copyOut || undefined}
        aria-label={name}
        className={`inline-flex min-h-11 ${width} items-center rounded-lg md:min-h-8 ${shape} ${look} ${className ?? ""}`}
        onClick={(event) => {
          if (!tooltips && trail.current !== null) return;
          const text = typeof value === "string" ? value : value(event);
          if (tooltips) {
            copy(text);
            return;
          }
          trail.current = followFocus(event.currentTarget);
          setCopyOut(true);
          reset();
          copy(text);
          returnFocus(trail.current);
        }}
        title={tooltips ? name : undefined}
        type="button"
      >
        {children === undefined ? null : (
          <span className={tooltips ? undefined : "min-w-0 max-w-full [overflow-wrap:anywhere]"}>
            {children}
          </span>
        )}
        <svg
          aria-hidden="true"
          className={children === undefined ? "size-4 shrink-0" : "size-3 shrink-0"}
          fill="none"
          viewBox="0 0 20 20"
        >
          <rect height="10" rx="1" stroke="currentColor" strokeWidth="1.5" width="8" x="7" y="7" />
          <path
            d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1"
            stroke="currentColor"
            strokeWidth="1.5"
          />
        </svg>
      </button>
      {status === "idle" ? null : (
        <span
          aria-live="polite"
          className={`ml-1 text-xs font-medium ${
            status === "copied"
              ? tooltips
                ? successText
                : pageStatusDoneText
              : tooltips
                ? dangerText
                : pageFailedText
          }`}
        >
          {status === "copied" ? (
            "Copied"
          ) : children === status.failed ? (
            "Copy failed - select the text"
          ) : (
            <>
              Copy failed -{" "}
              <code
                className={`select-all font-mono${tooltips ? "" : " max-w-full [overflow-wrap:anywhere]"}`}
              >
                {status.failed}
              </code>
            </>
          )}
        </span>
      )}
    </>
  );
}

/** Where the focus has gone since a copy was pressed, and what stops the record. */
interface FocusTrail {
  /** Where the focus goes back to from `copyText`'s fallback box: the element the box took it
   *  from, where that was on the page as the box took it; the button, where the box took it from
   *  the body and the reader had not moved since the press; null where the box took it from the
   *  body once the reader had moved, or has taken none. */
  readonly from: HTMLElement | null;
  /** The element the focus last landed on, or null where it has landed on none since the press. */
  readonly last: HTMLElement | null;
  readonly stop: () => void;
}

/** Records, from a press of `button` on, the element the focus last lands on and, each time
 *  `copyText`'s fallback box takes the focus, where it goes back to (`from`), until `stop`. The
 *  box's `focusin` names the element it took the focus from (`relatedTarget`), and names none
 *  where the focus was on the body; a named element that has left the page, which a live update
 *  can take away with no event, counts as the body too. A body says only that no control held the
 *  focus, not why, so the press watches the reader from here on (`watchFocusLeaving`): a focus
 *  that lands outside the button and the box, or a pointer press there, is the reader moving on.
 *  Before that, the body is the press's own, as after a pointer press in Safari, which focuses no
 *  button it presses, and the focus goes back to the button. After it, a live update or a click
 *  on plain text left the focus on the body, and it stays there. */
function followFocus(button: HTMLElement): FocusTrail {
  let from: HTMLElement | null = null;
  let last: HTMLElement | null = null;
  let moved = false;
  const record = (event: FocusEvent) => {
    const target = event.target;
    if (!(target instanceof HTMLElement)) return;
    last = target;
    if (!target.hasAttribute(COPY_FALLBACK_ATTRIBUTE)) return;
    const taken = event.relatedTarget;
    if (taken instanceof HTMLElement && taken.isConnected) from = taken;
    else from = moved ? null : button;
  };
  document.addEventListener("focusin", record);
  const endWatch = watchFocusLeaving(
    (into) =>
      button.contains(into) ||
      (into instanceof Element && into.hasAttribute(COPY_FALLBACK_ATTRIBUTE)),
    () => {
      moved = true;
    }
  );
  return {
    get from() {
      return from;
    },
    get last() {
      return last;
    },
    stop: () => {
      document.removeEventListener("focusin", record);
      endWatch();
    },
  };
}

/** Gives a focus on the document back to `from` (`FocusTrail`) once `copyText`'s fallback box has
 *  taken it and left the page: the last element the focus landed on is that box, it is off the
 *  page, and `from` is still on it, so the loss is the copy's own. A box that took the focus from
 *  the body once the reader had moved has no `from` and gives none back. A focus on the document
 *  after any other element, which no act of the copy's put there, and a focus anywhere else stay
 *  where they are. */
function returnFocus(trail: FocusTrail): void {
  const { from, last } = trail;
  if (last === null || last.isConnected || !last.hasAttribute(COPY_FALLBACK_ATTRIBUTE)) return;
  if (from?.isConnected && focusOnDocument()) from.focus();
}
