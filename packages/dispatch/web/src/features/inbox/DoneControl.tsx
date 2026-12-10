import type { ReactNode } from "react";

import { barButton } from "../../components/bar-look";
import type { ControlSize } from "../../components/control-names";
import { FIELD_CHOICE } from "../../components/field-list";
import { linkText, surfaceMutedBg, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { DONE_WORDS } from "./done-words";

/** Done's glyph: a tray, at the size the bar's drawn glyphs read at, hidden from a screen reader,
 *  which hears the control's name. */
const TRAY_GLYPH = (
  <svg
    aria-hidden="true"
    className="size-4 shrink-0"
    fill="none"
    stroke="currentColor"
    strokeLinecap="round"
    strokeLinejoin="round"
    strokeWidth="1.4"
    viewBox="0 0 16 16"
  >
    <path d="M2 9.5 4 3h8l2 6.5V13a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1zM2 9.5h3.5l1 1.5h3l1-1.5H14" />
  </svg>
);

/**
 * **Done**, the one control that opens the Inbox's view of what the reader handled (the panels
 * design, 6.2): the tray glyph and the word, a toggle pressed (`aria-pressed`) while Done shows,
 * whose press there goes back to the Inbox. It stands where "Answered by you" stood - the end of
 * the head line from 1280 px, the end of the head's one row from the split width, between the
 * drawer's search box and its Close - in the bar's quiet look at the design language's control
 * height for the width (`ds-control bar-control`, `styles.css`), and on a phone as the first row
 * of the "Inbox options" sheet (`sheet`), with a chevron, and a check in the selected blue while
 * Done shows. Where the control stands is questions 3 and 4 of the design's section 14: this one
 * control, and its row in the phone's sheet, are the places the Inbox draws (`Inbox.tsx`'s
 * `doneControl` and `phone.lead`).
 */
export function DoneControl({
  done,
  onPress,
  size = "comfortable",
  variant = "bar",
}: {
  /** Whether Done is showing. */
  done: boolean;
  onPress: () => void;
  size?: ControlSize;
  /** The bar's button, or the row of the phone's sheet. */
  variant?: "bar" | "sheet";
}): ReactNode {
  if (variant === "sheet") {
    return (
      <button
        aria-pressed={done}
        className={`${FIELD_CHOICE} ${textSecondaryOnCanvas} ${done ? surfaceMutedBg : ""}`}
        data-done-control=""
        data-field-row=""
        onClick={onPress}
        type="button"
      >
        {TRAY_GLYPH}
        <span className="truncate font-medium">{DONE_WORDS.name}</span>
        <span aria-hidden="true" className={done ? linkText : undefined}>
          {done ? "✓" : "›"}
        </span>
      </button>
    );
  }
  return (
    <button
      aria-pressed={done}
      className={`ds-control bar-control self-center ${barButton(size, done ? "pressed" : "quiet")}`}
      data-done-control=""
      onClick={onPress}
      type="button"
    >
      {TRAY_GLYPH}
      {DONE_WORDS.name}
    </button>
  );
}

/**
 * **Dismissed**, the control that opens main's windowed Dismissed thread list (`?show=dismissed`)
 * on the Inbox's header line beside **Answered by you** and **Done**, and at the lead of the
 * phone's options sheet (`Inbox.tsx`'s `doneControl` and `phone.lead`).
 */
export function DismissedControl({
  dismissed,
  onPress,
  size = "comfortable",
  variant = "bar",
}: {
  /** Whether the Dismissed view is showing. */
  dismissed: boolean;
  onPress: () => void;
  size?: ControlSize;
  /** The bar's button, or the row of the phone's sheet. */
  variant?: "bar" | "sheet";
}): ReactNode {
  if (variant === "sheet") {
    return (
      <button
        aria-pressed={dismissed}
        className={`${FIELD_CHOICE} ${textSecondaryOnCanvas} ${dismissed ? surfaceMutedBg : ""}`}
        data-dismissed-control=""
        data-field-row=""
        onClick={onPress}
        type="button"
      >
        <span aria-hidden="true" />
        <span className="truncate font-medium">Dismissed</span>
        <span aria-hidden="true" className={dismissed ? linkText : undefined}>
          {dismissed ? "✓" : "›"}
        </span>
      </button>
    );
  }
  return (
    <button
      aria-pressed={dismissed}
      className={`ds-control bar-control self-center whitespace-nowrap ${barButton(size, dismissed ? "pressed" : "quiet")}`}
      data-dismissed-control=""
      onClick={onPress}
      type="button"
    >
      Dismissed
    </button>
  );
}
