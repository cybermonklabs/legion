import { type ReactNode, useEffect, useRef, useState } from "react";

import { QueryError } from "../../components/QueryError";
import { type PageWords, usePageWords } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  focusBorder,
  pageHairBorder,
  pagePaperBg,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import {
  focusVisibleRing,
  inputClasses,
  pageInkText,
  pageMutedText,
  pageQuietText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { focusOnDocument } from "../shell/roving";
import { DUE_DATE_REFUSAL_WORDS, type DueDateRefusalWords } from "./due-date-words";
import { useSidebarRefusal } from "./IssueSidebar";
import { useIssueDueDate } from "./useIssueDueDate";

/** Where the control is drawn, which decides how its parts lay out. */
type DueDateLayoutMode = "page-details" | "today";

/** The classes of the control's parts in one mode. */
interface DueDateLayout {
  /** The box's width. */
  readonly box: string;
  /** Where the clear control sits. */
  readonly clear: string;
  /** The line that holds the box and a refusal. */
  readonly line: string;
  /** The box's own wrapper while it is a box. */
  readonly place: string;
}

/**
 * The control's layout in each place it is drawn, as `RepoControl`'s same two modes lay out the
 * repository's box.
 *
 * - `today`: the value of the Due date row of the sidebar as today's issue page draws it, outside
 *   `NoTooltips` (the design's 11.2; the panel of properties it stands in place of is gone). The
 *   line is as wide as its row and wraps, so a refusal moves whole onto the next line under the
 *   box rather than squeezing it. The place takes the row's width up to 28 rem and the box fills
 *   it, keeping `pr-8` beside the clear control laid over its right end.
 * - `page-details`: inside `NoTooltips`, the value of a row of the new issue page's sidebar. The
 *   line and the box fill the row's value, and the clear control is on the line under the box, at
 *   the line's start: below 1280 px `styles.css` sets every input in 16 px, which leaves a narrow
 *   row's box no room beside a control laid over it. The box keeps its calendar button.
 *
 * Each part of the control is one of the design language's controls (`ds-control`, the design's
 * Part 3, 15): 28 px tall on a desktop and 36 px below 768 px, with a 44 px touch target its
 * `::after` draws, as the repository's box beside it is (`RepoControl`). The 44 px floor
 * `styles.css` holds every other control to below 1280 px, where a pointer of the device is
 * coarse, gives way to it.
 */
const DUE_DATE_LAYOUTS: Readonly<Record<DueDateLayoutMode, DueDateLayout>> = {
  today: {
    box: "w-full min-w-0",
    clear: "ds-control absolute inset-y-0 right-0 inline-flex w-8",
    line: "w-full min-w-0 flex-wrap",
    place: "inline-flex w-full min-w-0 max-w-md",
  },
  "page-details": {
    box: "w-full min-w-0",
    clear: "ds-control inline-flex h-7 w-7 max-md:h-9 max-md:w-9",
    line: "w-full min-w-0 max-w-full flex-wrap",
    place: "flex w-full min-w-0 max-w-full flex-wrap gap-y-1",
  },
};

/** Inside `NoTooltips`, the wrapper of the text a row of the sidebar draws in the box's place. */
const TEXT_PLACE = "inline-flex min-w-0 max-w-full";

/** Inside `NoTooltips`, the new issue page's colours: the box as `RepoControl` draws its box - the
 *  page's hairline rule, its paper and its ink, and `main`'s focus rule, the application's one
 *  focus indicator - the clear control in the muted grey that turns ink under the pointer, "None"
 *  in the quiet grey every empty row of the sidebar draws, which turns muted under the pointer,
 *  and the day in the ink. */
const ON_PAGE = {
  box: `${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusBorder}`,
  clear: `${pageMutedText} hover:text-page-ink`,
  day: pageInkText,
  none: `${pageQuietText} hover:text-page-muted`,
} as const;

/** The name the due date's box answers to on every page: the property it sets and the issue it
 *  is on, so a voice user saying what they read reaches it (WCAG 2.5.3). The text a row of the
 *  sidebar draws in the box's place answers to a name that begins with it
 *  (`dueDateTextControlName`). */
export function dueDateControlName(issueKey: string): string {
  return `Due date of ${issueKey}`;
}

/** The name of the button a row of the sidebar draws in the box's place: the text it shows, then
 *  the box's name - `None, Due date of <KEY>` while the issue has no due date, else
 *  `<YYYY-MM-DD>, Due date of <KEY>`. It takes the issue's state rather than the text, so a
 *  caller that finds the button by this name names the text the button draws. The words are the
 *  page's list's, passed in, since this file imports nothing of that list
 *  (`components/tooltips.tsx`). */
export function dueDateTextControlName(
  issueKey: string,
  state: {
    readonly dueDate: string | null;
    readonly words: Pick<PageWords, "CONTROL_LABELS">;
  }
): string {
  return `${state.dueDate ?? state.words.CONTROL_LABELS.none}, ${dueDateControlName(issueKey)}`;
}

/** What the due date control hands a host that says its failures in a line of its own
 *  (`sayFailure`): a write that stands refused or stopped. */
export type DueDateControlFailure = {
  /** What the line says: the pages' sentence for a refusal they have one for (`words`), else
   *  Dispatch's message, or what a save the reader stopped may have done. */
  readonly message: string;
  /** Makes the refused pick again; undefined where a newer write of the due date is live
   *  (`IssueFieldWrite.retry`), on a closed issue, and for a refusal the pages have a sentence
   *  for, which the same day sent again would meet again. */
  readonly retry: (() => void) | undefined;
  /** Whether the reader stopped the pick, which `message` then says may have been saved
   *  (`IssueFieldWrite.stopped`), rather than Dispatch refusing it. */
  readonly stopped: boolean;
  /** The refusal the pages have a sentence for (`DUE_DATE_REFUSAL_WORDS`), which a host says from
   *  its own list; undefined for every other failure. */
  readonly words: DueDateRefusalWords | undefined;
};

/**
 * The issue's due date, a day of the calendar or none: one date box (`<input type="date">`),
 * labelled `Due date of <KEY>`, holding the day the issue is due, and a clear control, labelled
 * `Clear the due date of <KEY>`, shown while the issue has a day, which writes none. It writes
 * through the page's write store as the issue's other single fields do (`useIssueDueDate`), so a
 * pick shows on every surface from its press and puts back the day Dispatch last confirmed where
 * it is refused.
 *
 * A date box tells its page of each part of a day the reader types, and a year typed digit by
 * digit is a whole day at each digit, so what is typed is held as a draft and written when the box
 * is left or Enter is pressed, never at each change, as `RepoControl` writes a repository.
 * Escape puts back the issue's day. An emptied box writes none, as the clear control does, and a
 * box left holding the issue's own day writes nothing. A box that holds part of a day, one whose
 * year, month or day the reader deleted, tells its page the same empty value as an emptied box,
 * and is no clearing: leaving it puts back the issue's day (`validity.badInput`).
 *
 * A refusal Dispatch has a code for that the pages have a sentence for (`DUE_DATE_INPUT`, a value
 * that is no day of the calendar) is said in those words (`due-date-words.ts`), with no Retry,
 * since the same day sent again would be refused again. Any other refusal is said as a refused
 * repository is: in Dispatch's words, with Retry where the write store offers it. A save the
 * reader stopped says what it may have done. A failed write shows `QueryError`, unless the host
 * says it in a line of its own (`sayFailure`), as the issue pages' sidebar does. In a row of that
 * sidebar a refusal is also reported to the row (`useSidebarRefusal`), which says it under the
 * header while the sidebar is folded away.
 *
 * On a closed issue Dispatch refuses its due date (`ISSUE_CLOSED`), so the box and its clear
 * control are disabled (`disabled`) and a refusal's line offers no Retry.
 *
 * Outside `NoTooltips` the control is the value of the Due date row of the sidebar as today's
 * issue page draws it, which names it, so it draws no label of its own. Inside `NoTooltips` (the
 * new issue page) it carries no `title`, and with `inRow` it is the value of a row of that
 * sidebar, which draws the label. There the row draws its value as text, as the other rows of
 * the sidebar do: "None", in the page's quiet words with their mark, while the issue has no due
 * date, else the day, the issue's value with the author's mark, in the ink. Each is a button
 * whose name begins with the words it draws (WCAG 2.5.3) and says what it sets -
 * `None, Due date of <KEY>`, `<YYYY-MM-DD>, Due date of <KEY>` - and whose press draws the box
 * in its place, at the row's full width, with the focus in it. The box gives the row back to the
 * text when it is left, on Escape in the box or on its clear control, and once a write made from
 * it is no longer out; while it holds a draft or a write that is out, it stays. Its clear control
 * is part of the box there: a focus moved between the two leaves neither, and the row is given
 * back to the text once the focus leaves both. A press of the control leaves the focus in the box
 * while its write is out. Whichever of the text and the box takes the other's place takes the
 * focus the other held, where that focus fell to the document with it. Escape in the box's place
 * is the box's alone there: marked `defaultPrevented` and stopped, it passes by the dialog
 * binding of a sheet the sidebar stands in, as the margin's is on a phone. On a closed issue the
 * row draws the day, or "None", as plain text, with no box to open.
 *
 * Its groups, in this order: the box (or the text in its place) with its clear control, one
 * group; then the line that says a refusal.
 */
export function DueDateControl({
  disabled = false,
  dueDate: hostDueDate,
  inRow = false,
  issueKey,
  sayFailure,
}: {
  /** The issue is closed. */
  disabled?: boolean;
  /** The issue's due date as the host reads it from the issue's caches, `YYYY-MM-DD` or null. */
  dueDate: string | null;
  /** Whether the control is the value of a row of the new issue page's Details. It acts inside
   *  `NoTooltips` alone. */
  inRow?: boolean;
  issueKey: string;
  /** Says a failed write in the host's own line, in place of `QueryError`, while it stands. The
   *  host draws the line, so the control imports nothing of the new issue page that passes it,
   *  and the page's word list loads with that page alone (`components/tooltips.tsx`). */
  sayFailure?: (failure: DueDateControlFailure) => ReactNode;
}): ReactNode {
  const page = usePageWords();
  const inDetails = page !== null && inRow;
  /** What the reader has typed since the box was last written, left or restored: `YYYY-MM-DD`, or
   *  `""` for a box that holds no whole day; null while the box shows the issue's day. */
  const [draft, setDraft] = useState<string | null>(null);
  /** Inside `NoTooltips`, in a row of Details, whether the reader has opened the box from the
   *  row's text and has not since left it and its clear control, pressed Escape in it or made a
   *  write from it. */
  const [opened, setOpened] = useState(false);
  const write = useIssueDueDate(issueKey, hostDueDate);
  // The day every part of the control draws: the write's `shown`. A Dispatch that predates due
  // dates answers an issue with no `due_date` at all, which is no day.
  const dueDate = write.shown ?? null;
  const stopped = write.stopped !== undefined;
  const words: DueDateRefusalWords | undefined =
    write.failed && !stopped && write.code === "DUE_DATE_INPUT" ? "input" : undefined;
  const message =
    words === undefined
      ? (write.error ?? `Could not update the due date of ${issueKey}.`)
      : DUE_DATE_REFUSAL_WORDS[words];
  const retry = disabled || words !== undefined ? undefined : write.retry;
  useSidebarRefusal(write.failed && !stopped ? message : null);
  const box = useRef<HTMLInputElement>(null);
  // The draft goes back to the issue's day as it is written: the control draws the day written
  // from the press on (`dueDate`), and a rollback puts the previous one back under it.
  const commit = () => {
    if (draft === null) return;
    setDraft(null);
    if (draft === "" && box.current?.validity.badInput === true) return;
    const next = draft === "" ? null : draft;
    if (next !== dueDate) {
      write.submit(next);
      setOpened(false);
    }
  };
  // Inside `NoTooltips` a row of Details draws its value as text until the reader opens the box
  // from it, and the box stays while it holds something of theirs: a draft or a write that is out.
  const showsText = inDetails && !opened && draft === null && !write.pending;
  const textControl = useRef<HTMLButtonElement>(null);
  /** The place the row's text or the box is drawn in, the box's clear control with it. */
  const place = useRef<HTMLSpanElement>(null);
  // Whether the focus is on the row's text or in the box, its clear control included. Whichever
  // of them takes the other's place takes the focus the other held, which the one leaving the
  // page drops to the document: a press of the text leaves it in the box; Escape, or a write that
  // lands, on the text. The text drawn again in its own place, as the day changes under it, hands
  // nothing on, since that change is no press of the reader's. Only a focus still on the document
  // is taken (`focusOnDocument`): anywhere else, the reader put it there.
  const focusHeld = useRef(false);
  const wasText = useRef(showsText);
  useEffect(() => {
    const drewText = wasText.current;
    wasText.current = showsText;
    if (drewText && showsText) {
      focusHeld.current = false;
      return;
    }
    if (!focusHeld.current || !focusOnDocument()) return;
    (showsText ? textControl : box).current?.focus();
  }, [showsText]);
  /** Whether a focus that leaves the box or its clear control for `next` leaves the box's place:
   *  outside `NoTooltips` any blur does. A blur while the document itself has no focus, as a
   *  switch to another tab or window makes, leaves the box drawn for the reader's return. */
  const leavesPlace = (next: EventTarget | null) =>
    page === null ||
    (document.hasFocus() && !(next instanceof Node && place.current?.contains(next) === true));
  const layout = DUE_DATE_LAYOUTS[page === null ? "today" : "page-details"];
  const lineText = page === null ? textSecondaryOnSurface : pageInkText;
  const text = dueDate ?? page?.CONTROL_LABELS.none;
  const textMark = dueDate === null ? page?.pageChrome : page?.authorText;
  return (
    <div className={`flex ${layout.line} items-center gap-2 text-sm ${lineText}`}>
      {/* `relative` places the clear control today's box lays over its right end, and
          `ds-press` carries the 44 px press square for the box inside it: a field draws no
          `::after` of its own (`styles.css`; the design's Part 5, 22.3). */}
      {/* biome-ignore lint/a11y/noStaticElementInteractions: the place takes no key of its own; it only hears an Escape the box or its clear control inside it sends up, so it needs no role. */}
      <span
        className={`ds-press relative ${showsText ? TEXT_PLACE : layout.place} items-center`}
        onKeyDown={
          page === null || showsText
            ? undefined
            : (event) => {
                // A press that ends an IME composition gives up what the reader was composing,
                // not the box: the place leaves it alone, unmarked, as the key registry does
                // (`inputMethodKey`).
                if (event.key !== "Escape" || inputMethodKey(event)) return;
                // Inside `NoTooltips` the press is the box's, from the box or from its clear
                // control: it puts back the issue's day, closes the box in a row of Details, and
                // closes nothing around it, as `RepoControl`'s place does.
                event.preventDefault();
                event.stopPropagation();
                setDraft(null);
                setOpened(false);
              }
        }
        ref={place}
      >
        {showsText && disabled ? (
          <span className={dueDate === null ? pageQuietText : ON_PAGE.day} {...textMark}>
            {text}
          </span>
        ) : showsText ? (
          <button
            aria-label={dueDateTextControlName(issueKey, { dueDate, words: page })}
            className={`ds-control min-h-7 min-w-0 max-w-full rounded-sm text-left [overflow-wrap:anywhere] outline-none focus-visible:ring-2 max-md:min-h-9 ${dueDate === null ? ON_PAGE.none : ON_PAGE.day} ${focusVisibleRing}`}
            onBlur={() => {
              focusHeld.current = false;
            }}
            onClick={() => {
              focusHeld.current = true;
              setOpened(true);
            }}
            onFocus={() => {
              focusHeld.current = true;
            }}
            ref={textControl}
            type="button"
            {...textMark}
          >
            {text}
          </button>
        ) : (
          <>
            <input
              aria-label={dueDateControlName(issueKey)}
              className={`ds-control h-7 ${layout.box} rounded-sm border px-2 text-sm outline-none focus-visible:ring-2 disabled:opacity-50 max-md:h-9 ${dueDate === null || page !== null ? "" : "pr-8"} ${page === null ? inputClasses(false) : ON_PAGE.box} ${focusVisibleRing}`}
              disabled={disabled}
              onBlur={(event) => {
                // Inside `NoTooltips` a focus moved from the box to its clear control stays in the
                // box's place, and the control gives the row back to the text once the focus
                // leaves the place from there (its `onBlur`). What was typed is written all the
                // same, as whenever the box is left.
                if (leavesPlace(event.relatedTarget)) {
                  focusHeld.current = false;
                  setOpened(false);
                }
                commit();
              }}
              onChange={(event) => setDraft(event.target.value)}
              onFocus={() => {
                focusHeld.current = true;
              }}
              onKeyDown={(event) => {
                if (inputMethodKey(event)) return;
                if (event.key === "Enter") {
                  event.preventDefault();
                  commit();
                } else if (event.key === "Escape" && page === null) {
                  // Inside `NoTooltips` the box's place takes Escape, the box's own included.
                  // `main`'s page leaves the press unmarked.
                  setDraft(null);
                }
              }}
              ref={box}
              type="date"
              value={draft ?? dueDate ?? ""}
            />
            {dueDate === null ? null : (
              <button
                aria-label={`Clear the due date of ${issueKey}`}
                className={`${layout.clear} items-center justify-center rounded-sm text-base outline-none focus-visible:ring-2 disabled:opacity-50 ${page === null ? textSecondaryHoverToPrimary : ON_PAGE.clear} ${focusVisibleRing}`}
                disabled={disabled}
                onBlur={
                  page === null
                    ? undefined
                    : (event) => {
                        if (leavesPlace(event.relatedTarget)) {
                          focusHeld.current = false;
                          setOpened(false);
                        }
                      }
                }
                onClick={() => {
                  // Inside `NoTooltips` the focus goes into the box first, where a pointer press
                  // leaves it (`onMouseDown`), so a press from the keyboard does not leave it on
                  // the body when the write's day takes this control off the page; once the write
                  // lands the box hands it to the row's text.
                  if (page !== null) box.current?.focus();
                  setDraft(null);
                  write.submit(null);
                  setOpened(false);
                }}
                onFocus={
                  page === null
                    ? undefined
                    : () => {
                        focusHeld.current = true;
                      }
                }
                // A press here must not take focus from the box. The box writes what was typed
                // when it is left, so the press would write a day the reader is throwing away and
                // the click after it would write the clear: two writes for one action.
                onMouseDown={(event) => event.preventDefault()}
                type="button"
              >
                <span aria-hidden="true">×</span>
              </button>
            )}
          </>
        )}
      </span>
      {sayFailure === undefined && write.failed ? (
        <QueryError message={message} onRetry={retry} retrying={write.pending} />
      ) : null}
      {write.failed && sayFailure !== undefined
        ? sayFailure({ message, retry, stopped, words })
        : null}
    </div>
  );
}
