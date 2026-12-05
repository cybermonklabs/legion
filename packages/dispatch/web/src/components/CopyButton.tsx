import { type MouseEvent, type ReactNode, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { focusOnDocument } from "../features/shell/roving";
import { useCopyFeedback } from "../hooks/useCopyFeedback";
import { pageFailedText, pageRowAct, pageStatusDoneText, successText } from "../theme/classes";
import { dangerText, linkHoverText, linkText, pageMutedText } from "../theme/shell-classes";
import {
  copyBoxClassName,
  copyDesignIconBoxClassName,
  copyIconBoxClassName,
} from "./copy-button-classes";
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
 *  needs one value to print.
 *
 *  `failureIn` is where a host draws the failure's words, which print the whole value: an
 *  element of the host's own, on a line of its own, where its line beside the button has no
 *  room for them (an ask header, `features/ask-body/AskHeader.tsx`). They are drawn there
 *  through a portal, so they stay this button's own status, read by the same live region.
 *  Without it, or before the host's element is on the page, they stand beside the button.
 *
 *  `copiedMark` has the button confirm a copy in its own box, for a host whose line has no room
 *  for the word beside it (an ask header): for the 1.5 s its icon is a check mark, and "Copied"
 *  is the live region's words for a screen reader alone, so the press moves nothing beside the
 *  button. Without it the word stands beside the button.
 *
 *  `statusIn` is where a host draws the copy's status, copied or failed, while the button
 *  itself is out of the reader's sight: an ask card's "⋯" menu is drawn closed as hidden, and
 *  `y` copies through its Copy reference, so the card draws the status beside the menu's
 *  control instead (`AskFrameHead`'s `AskMoreMenu`). It is drawn there through a portal, so it
 *  stays this button's own status. */
export function CopyButton({
  children,
  className,
  copiedMark = false,
  failureIn,
  label,
  look = "value",
  statusIn,
  value,
  what,
}: {
  children?: ReactNode;
  className?: string;
  copiedMark?: boolean;
  failureIn?: Element | null;
  label?: string;
  statusIn?: Element | null;
  /** What the button's own words are. `value` (the default, `main`'s) draws them as the value
   *  they are: a monospace 12 px run in the link's colour, for a button that shows the text it
   *  copies - a session's tmux target. `row` draws them as a row of the menu they stand in:
   *  14 px in that menu's own ink on its own edge, underlined under the pointer, for a button
   *  whose words name the act and not the value ("Copy ID", "Copy title"), which read as 12 px
   *  blue monospace links in the card's menu (the design's Part 5, 21.2 rules 4, 7 and 9; the
   *  triage's item 48). `design` is `value`'s, with an icon-only button drawn in the design
   *  language's control box (`copyDesignIconBoxClassName`), for a host whose other controls
   *  are that language's: `main`'s 44 px and 32 px box stood beside them at neither of its two
   *  heights (an Inbox row's Copy reference; the design's Part 3, 15.1). */
  look?: "design" | "row" | "value";
  value: string | ((event: MouseEvent<HTMLButtonElement>) => string);
  what: string;
}): ReactNode {
  const tooltips = useTooltips();
  // Inside `NoTooltips` each colour is one of the new issue page's: the control is that page's
  // quiet act, muted words that turn ink and underline under the pointer, and its confirmation
  // is the page's passed green or failed red. A row of a menu takes the menu's own ink, as
  // every other row of it does.
  const words =
    look === "row"
      ? "hover:underline"
      : tooltips
        ? `${linkText} ${linkHoverText}`
        : `${pageMutedText} ${pageRowAct}`;
  const { copy, reset, status } = useCopyFeedback();
  // Inside `NoTooltips` the clipboard write is the button's own write. From a press until `status`
  // leaves `idle` the copy is out: the button carries `aria-disabled` (never `disabled`, which
  // would drop the focus to the page's body in a browser) and a press of it does nothing. The
  // press records where the focus is meanwhile: its button, then each element the focus lands on
  // after it. `copyText`'s fallback, which runs where the clipboard is missing or refuses, puts
  // the focus in a temporary text box and gives it back to the element that had it once the box
  // goes. Where that element had left the page before the fallback ran, the focus is left on the
  // document (`focusOnDocument`); it then goes back to the last of those still on the page, the
  // button or wherever the reader moved it while the copy was out: right after `copy` returns,
  // where the fallback ran at once, and once `status` leaves `idle`, where it ran after the
  // clipboard refused. A press clears `status` first, so a copy that lands "Copied" while the
  // last one still shows it changes `status` too. The copy is no longer out then and the press is
  // forgotten, so the next press copies again. A focus anywhere else is left where it is.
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
  // Inside `NoTooltips` what the button draws can be a value (an ask card's tmux target), and so
  // is what a failed copy prints: each breaks anywhere, and a button that draws one narrows to
  // its line rather than keep its width. A button that draws only its icon holds no value and
  // keeps its size (`copyIconBoxClassName`).
  const box =
    children === undefined
      ? look === "design"
        ? copyDesignIconBoxClassName
        : copyIconBoxClassName
      : `${copyBoxClassName} ${tooltips ? "shrink-0" : "min-w-0"} max-w-full gap-1 ${look === "row" ? "text-sm" : "px-1 font-mono text-xs"} font-medium select-text`;
  // `data-copy-status` names the state for the rows that read it (`e2e/ask-header-sweep.e2e.ts`).
  // A failure goes to the host's element where it gives one, on a line of its own, so it keeps no
  // margin from the button. A copy confirmed in the button's own box (`copiedMark`) keeps its word
  // for a screen reader alone (`sr-only`), and the check mark the box draws in place of its icon
  // says it on the screen.
  const failureHost = typeof status === "object" && failureIn ? failureIn : null;
  const statusHost = status !== "idle" && statusIn ? statusIn : failureHost;
  const marked = copiedMark && status === "copied";
  const tone =
    status === "copied"
      ? tooltips
        ? successText
        : pageStatusDoneText
      : tooltips
        ? dangerText
        : pageFailedText;
  const statusNote =
    status === "idle" ? null : (
      <span
        aria-live="polite"
        className={
          marked ? "sr-only" : `${statusHost === null ? "ml-1 " : ""}text-xs font-medium ${tone}`
        }
        data-copy-status={status === "copied" ? "copied" : "failed"}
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
    );

  return (
    <>
      <button
        aria-disabled={copyOut || undefined}
        aria-label={name}
        className={`${box} ${words} ${className ?? ""}`}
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
          className={`${children === undefined ? "size-4" : "size-3"} shrink-0${marked ? ` ${tone}` : ""}`}
          data-copy-mark={marked ? "" : undefined}
          fill="none"
          viewBox="0 0 20 20"
        >
          {marked ? (
            <path
              d="M4 10.5l4 4 8-9"
              stroke="currentColor"
              strokeLinecap="round"
              strokeLinejoin="round"
              strokeWidth="1.75"
            />
          ) : (
            <>
              <rect
                height="10"
                rx="1"
                stroke="currentColor"
                strokeWidth="1.5"
                width="8"
                x="7"
                y="7"
              />
              <path
                d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1"
                stroke="currentColor"
                strokeWidth="1.5"
              />
            </>
          )}
        </svg>
      </button>
      {statusHost === null ? statusNote : createPortal(statusNote, statusHost)}
    </>
  );
}

/** Where the focus has been since a copy was pressed, its button first, and what stops the
 *  record. */
interface FocusTrail {
  readonly focused: HTMLElement[];
  readonly stop: () => void;
}

/** Records, from `button` on, each element the focus lands on, until `stop`. */
function followFocus(button: HTMLElement): FocusTrail {
  const focused = [button];
  const record = (event: FocusEvent) => {
    if (event.target instanceof HTMLElement) focused.push(event.target);
  };
  document.addEventListener("focusin", record);
  return { focused, stop: () => document.removeEventListener("focusin", record) };
}

/** Puts a focus a copy left on the document back on the last element of `trail` still on the
 *  page. A focus anywhere else stays where it is. */
function returnFocus(trail: FocusTrail): void {
  if (!focusOnDocument()) return;
  for (let index = trail.focused.length - 1; index >= 0; index -= 1) {
    const element = trail.focused[index];
    if (element?.isConnected) {
      element.focus();
      return;
    }
  }
}
