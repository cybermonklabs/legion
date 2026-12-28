import { type ReactNode, useEffect, useRef, useState } from "react";

import { dsHeight } from "../../components/design-controls";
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

type DueDateLayoutMode = "page-details" | "today";

interface DueDateLayout {
  readonly box: string;
  readonly clear: string;
  readonly line: string;
  readonly place: string;
}

const DUE_DATE_LAYOUTS: Readonly<Record<DueDateLayoutMode, DueDateLayout>> = {
  today: {
    box: "w-full min-w-0",
    clear:
      "ds-control absolute inset-y-0 right-0 my-auto inline-flex h-7 w-7 pointer-coarse:h-9 pointer-coarse:w-9",
    line: "w-full min-w-0 flex-wrap",
    place: "inline-flex w-full min-w-0 max-w-md",
  },
  "page-details": {
    box: "w-full min-w-0",
    clear: "inline-flex min-h-11 min-w-11 md:min-h-7 md:min-w-8",
    line: "w-full min-w-0 max-w-full flex-wrap",
    place: "flex w-full min-w-0 max-w-full flex-wrap gap-y-1",
  },
};

const TEXT_PLACE = "inline-flex min-w-0 max-w-full";

const ON_PAGE = {
  box: `${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusBorder}`,
  clear: `${pageMutedText} hover:text-page-ink`,
  day: pageInkText,
  none: `${pageQuietText} hover:text-page-muted`,
} as const;

export function dueDateControlName(issueKey: string): string {
  return `Due date of ${issueKey}`;
}

export function dueDateTextControlName(
  issueKey: string,
  state: {
    readonly dueDate: string | null;
    readonly words: Pick<PageWords, "CONTROL_LABELS">;
  }
): string {
  return `${state.dueDate ?? state.words.CONTROL_LABELS.none}, ${dueDateControlName(issueKey)}`;
}

export type DueDateControlFailure = {
  readonly message: string;
  readonly retry: (() => void) | undefined;
  readonly stopped: boolean;
  readonly words: DueDateRefusalWords | undefined;
};

export function DueDateControl({
  disabled = false,
  dueDate: hostDueDate,
  inRow = false,
  issueKey,
  sayFailure,
}: {
  disabled?: boolean;
  dueDate: string | null;
  inRow?: boolean;
  issueKey: string;
  sayFailure?: (failure: DueDateControlFailure) => ReactNode;
}): ReactNode {
  const page = usePageWords();
  const inDetails = page !== null && inRow;
  const [draft, setDraft] = useState<string | null>(null);
  const [opened, setOpened] = useState(false);
  const write = useIssueDueDate(issueKey, hostDueDate);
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
  const showsText = inDetails && !opened && draft === null && !write.pending;
  const textControl = useRef<HTMLButtonElement>(null);
  const place = useRef<HTMLSpanElement>(null);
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
  const leavesPlace = (next: EventTarget | null) =>
    page === null ||
    (document.hasFocus() && !(next instanceof Node && place.current?.contains(next) === true));
  const layout = DUE_DATE_LAYOUTS[page === null ? "today" : "page-details"];
  const lineText = page === null ? textSecondaryOnSurface : pageInkText;
  const text = dueDate ?? page?.CONTROL_LABELS.none;
  const textMark = dueDate === null ? page?.pageChrome : page?.authorText;
  return (
    <div className={`flex ${layout.line} items-center gap-2 text-sm ${lineText}`}>
      {}
      {/* biome-ignore lint/a11y/noStaticElementInteractions: the place takes no key of its own; it only hears an Escape the box or its clear control inside it sends up, so it needs no role. */}
      <span
        className={`relative ${showsText ? TEXT_PLACE : layout.place} items-center`}
        onKeyDown={
          page === null || showsText
            ? undefined
            : (event) => {
                if (event.key !== "Escape" || inputMethodKey(event)) return;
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
            className={`min-h-11 min-w-0 max-w-full rounded-sm text-left [overflow-wrap:anywhere] outline-none focus-visible:ring-2 md:min-h-7 ${dueDate === null ? ON_PAGE.none : ON_PAGE.day} ${focusVisibleRing}`}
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
              // Today's box is a design control of the one control height, 28 px with a mouse and
              // 36 px with a finger, its words 14 px at both and 8 px in from its edge (the
              // design's Part 5, 21.2 rules 1 and 3; `ds-control` keeps the 14 px a finger's
              // floor would raise). The new page's box keeps its own.
              className={`${page === null ? `ds-control ${dsHeight} px-2` : "min-h-11 py-0.5 pl-1.5 md:min-h-7"} ${layout.box} rounded-sm border text-sm outline-none focus-visible:ring-2 disabled:opacity-50 ${dueDate === null || page !== null ? (page === null ? "" : "pr-1.5") : "pr-8"} ${page === null ? inputClasses(false) : ON_PAGE.box} ${focusVisibleRing}`}
              disabled={disabled}
              onBlur={(event) => {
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
                className={`${layout.clear} items-center justify-center rounded-sm ${page === null ? "text-sm" : "text-base"} outline-none focus-visible:ring-2 disabled:opacity-50 ${page === null ? textSecondaryHoverToPrimary : ON_PAGE.clear} ${focusVisibleRing}`}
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
