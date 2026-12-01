import type { ReactNode } from "react";

import { focusVisibleRing, linkHoverText, linkText } from "../../theme/shell-classes";

/** A square control of the Inbox's two phone bars, the list's bar (`PhoneInboxBar`) and an opened
 *  item's strip (`PhoneReadingView`): 44 px, a shape and no word. Its `text-xl` is the size of the
 *  shell's own navigation shape inside it (`ShellNavigationButton`, one `em`). */
export const phoneControl = `inline-flex size-11 shrink-0 items-center justify-center rounded-lg text-xl outline-none focus-visible:ring-2 disabled:opacity-40 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

/** The strokes of each shape the phone bars draw, on a 16 px grid. */
const PHONE_SHAPES = {
  back: "M13.5 8h-11M6.5 4 2.5 8l4 4",
  close: "M4 4l8 8M12 4l-8 8",
  more: "M3 8h.01M8 8h.01M13 8h.01",
  next: "M6 3.5 10.5 8 6 12.5",
  options: "M2 4h12M2 12h12M5 2.5v3M11 10.5v3",
  previous: "M10 3.5 5.5 8l4.5 4.5",
  search: "M7 12a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM10.5 10.5 14 14",
} as const;

/** A control's shape, one `em` of its type, drawn as strokes so that no typeface decides its
 *  width. It hides itself from assistive technology: the control's own label names it. */
export function PhoneShape({ shape }: { shape: keyof typeof PHONE_SHAPES }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-[1em]"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={shape === "more" ? 2.5 : 1.5}
      viewBox="0 0 16 16"
    >
      <path d={PHONE_SHAPES[shape]} />
    </svg>
  );
}

/** The leading control that returns from a phone's reading view to the Inbox list. */
export function PhoneBackButton({ onBack }: { onBack: () => void }): ReactNode {
  return (
    <button
      aria-label="Back to the Inbox list"
      className={phoneControl}
      data-inbox-back=""
      onClick={onBack}
      type="button"
    >
      <PhoneShape shape="back" />
    </button>
  );
}
