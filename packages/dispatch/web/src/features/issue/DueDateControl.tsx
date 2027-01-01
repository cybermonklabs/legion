import { CONTROL_GAP, Field, IconButton, Input, PaletteScope } from "@legion/design/ui";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { armAcceptedPress, ownStopOf } from "../../components/focus-place";
import { heldField, refusedFor } from "../../components/held-press";
import { CONTROL_NAME_ATTRIBUTE } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { type PageWords, usePageWords } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { pageInkText, pageQuietText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { focusOnDocument } from "../shell/roving";
import { DUE_DATE_REFUSAL_WORDS, type DueDateRefusalWords } from "./due-date-words";
import { useDetailsRefusal } from "./HeaderDetails";
import { useIssueDueDate } from "./useIssueDueDate";
import { useKeptFailure } from "./useKeptFailure";
import { ValueTextControl } from "./ValueTextControl";

const CLOSED_ISSUE_DUE_DATE_REFUSAL = "This issue is closed. Reopen it to change the due date.";

type DueDateLayoutMode = "page-details" | "today";

interface DueDateLayout {
  readonly box: string;
  readonly line: string;
  readonly place: string;
}

const DUE_DATE_LAYOUTS: Readonly<Record<DueDateLayoutMode, DueDateLayout>> = {
  today: {
    box: "min-w-0 flex-1",
    line: "w-full min-w-0 flex-wrap",
    place: "flex w-full min-w-0 max-w-md",
  },
  "page-details": {
    box: "w-full min-w-0",
    line: "w-full min-w-0 max-w-full flex-wrap",
    place: "flex w-full min-w-0 max-w-full flex-wrap",
  },
};

const TEXT_PLACE = "inline-flex min-w-0 max-w-full";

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
  readonly saving: boolean;
  readonly stopped: boolean;
  readonly words: DueDateRefusalWords | undefined;
};

export function DueDateControl({
  children: sayFailure,
  disabled = false,
  dueDate: hostDueDate,
  inRow = false,
  issueKey,
}: {
  children?: (failure: DueDateControlFailure) => ReactNode;
  disabled?: boolean;
  dueDate: string | null;
  inRow?: boolean;
  issueKey: string;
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
  const { keep, retry, saving, shown } = useKeptFailure({
    failed: write.failed,
    pending: write.pending,
    retry: disabled || words !== undefined ? undefined : write.retry,
  });
  useDetailsRefusal(write.failed && !stopped ? message : null);
  const box = useRef<HTMLInputElement>(null);
  const handsOn = useRef(false);
  useEffect(() => {
    handsOn.current = saving;
  }, [saving]);
  const retryRef = useFocusHandOff(() => {
    const day = box.current;
    if (day?.disabled !== true) return day;
    const region = day.closest<HTMLElement>("header, section, main");
    return region && ownStopOf(region);
  }, handsOn);
  const commit = (leaving: boolean) => {
    if (draft === null) return;
    setDraft(null);
    if (draft === "" && box.current?.validity.badInput === true) return;
    const next = draft === "" ? null : draft;
    if (next !== dueDate) {
      if (leaving) keep();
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
        className={`relative ${showsText ? TEXT_PLACE : `${layout.place} ${CONTROL_GAP}`} items-center`}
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
          <span className={dueDate === null ? pageQuietText : pageInkText} {...textMark}>
            {text}
          </span>
        ) : showsText ? (
          <ValueTextControl
            aria-label={dueDateTextControlName(issueKey, { dueDate, words: page })}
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
            tone={dueDate === null ? "none" : "own"}
            {...textMark}
          >
            {text}
          </ValueTextControl>
        ) : (
          <PaletteScope name={page === null ? null : "page"}>
            <div className={layout.box}>
              <Field label={dueDateControlName(issueKey)} labelHidden>
                <Input
                  disabled={disabled}
                  onBlur={(event) => {
                    if (leavesPlace(event.relatedTarget)) {
                      focusHeld.current = false;
                      setOpened(false);
                    }
                    commit(true);
                  }}
                  onChange={(event) => setDraft(event.target.value)}
                  onFocus={() => {
                    focusHeld.current = true;
                  }}
                  onKeyDown={(event) => {
                    if (inputMethodKey(event)) return;
                    if (event.key === "Enter") {
                      event.preventDefault();
                      commit(false);
                    } else if (event.key === "Escape" && page === null) {
                      setDraft(null);
                    }
                  }}
                  ref={box}
                  type="date"
                  {...heldField(false)}
                  value={draft ?? dueDate ?? ""}
                  {...{ [CONTROL_NAME_ATTRIBUTE]: dueDateControlName(issueKey) }}
                />
              </Field>
            </div>
            {dueDate === null ? null : (
              <IconButton
                data-acts-at-once=""
                icon="close"
                label={`Clear the due date of ${issueKey}`}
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
                onClick={(event) => {
                  box.current?.focus();
                  armAcceptedPress(box.current ?? event.currentTarget);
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
                {...refusedFor(
                  disabled ? (page?.STATE_LINES.closed ?? CLOSED_ISSUE_DUE_DATE_REFUSAL) : undefined
                )}
              />
            )}
          </PaletteScope>
        )}
      </span>
      {sayFailure === undefined && shown ? (
        <QueryError
          message={saving ? "Saving…" : message}
          onRetry={retry}
          retryRef={retryRef}
          retrying={write.pending}
        />
      ) : null}
      {shown && sayFailure !== undefined
        ? sayFailure({ message: saving ? "Saving…" : message, retry, saving, stopped, words })
        : null}
    </div>
  );
}
