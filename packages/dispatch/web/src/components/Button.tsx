import type { ButtonHTMLAttributes, MouseEvent, ReactNode, Ref } from "react";

import { primaryButtonDisabled } from "../theme/classes";
import {
  dangerText,
  focusVisibleRing,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  surfaceBg,
} from "../theme/shell-classes";
import { type ControlSize, controlPadding } from "./control-names";

/** The one button (`DESIGN.md`). */
export type ButtonVariant = "danger" | "ghost" | "primary" | "secondary";

/** A toggle while it is on (`aria-pressed`): the muted fill. Only the variants whose text keeps
 *  its contrast on that fill take it: the primary's text is drawn for the accent fill, so a
 *  toggle is never `primary`. Written whole so Tailwind's scanner sees the class. */
const PRESSED = "aria-pressed:bg-surface-muted";

const VARIANTS: Record<ButtonVariant, string> = {
  danger: `border ${secondaryButtonBorder} ${surfaceBg} ${dangerText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText} refused:cursor-not-allowed ${PRESSED}`,
  ghost: `${secondaryButtonText} not-refused:hover:bg-surface-muted not-refused:hover:text-ink-primary ${secondaryButtonDisabledText} refused:cursor-not-allowed ${PRESSED}`,
  primary: `${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`,
  secondary: `border ${secondaryButtonBorder} ${surfaceBg} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText} refused:cursor-not-allowed ${PRESSED}`,
};

/** The size is the page's, as every shared control's is (`control-names.ts`): the height and
 *  the 44 px touch target come from `controlPadding`. The text is `text-sm` at every size, as
 *  `SearchBox`'s is, so a button and a search box in one row read alike. */
const GAP: Record<ControlSize, string> = {
  comfortable: "gap-2",
  compact: "gap-1",
  toolbar: "gap-1",
};

/** The square form of each size, for a button that holds one icon and no words. */
const ICON_SIZES: Record<ControlSize, string> = {
  comfortable: "min-h-11 min-w-11",
  compact: "min-h-11 min-w-11 md:min-h-8 md:min-w-8",
  toolbar: "min-h-11 min-w-11 xl:h-8.5 xl:min-h-0 xl:w-8.5 xl:min-w-0",
};

/** The focus ring is the one `SegmentedControl` and `SearchBox` draw: `styles.css` defines the
 *  focus colour, and each control draws its own ring in it. */
const SHAPE = `inline-flex shrink-0 items-center justify-center rounded-md text-sm font-medium whitespace-nowrap select-none outline-none focus-visible:ring-2 ${focusVisibleRing}`;

export interface ButtonLook {
  /** A square button holding one icon. It needs an `aria-label`. */
  iconOnly?: boolean;
  size?: ControlSize;
  variant?: ButtonVariant;
}

/**
 * The button's whole class string, for an element that must look like a button without being
 * `Button`: a router `Link` that is a call to action, a `summary`, a `label` over a file input.
 * A `<button>` uses `Button`.
 */
export function buttonClassName({
  iconOnly = false,
  size = "comfortable",
  variant = "secondary",
}: ButtonLook = {}): string {
  return [
    SHAPE,
    iconOnly ? ICON_SIZES[size] : `${controlPadding[size]} ${GAP[size]}`,
    VARIANTS[variant],
  ].join(" ");
}

export interface ButtonProps
  extends Omit<ButtonHTMLAttributes<HTMLButtonElement>, "className">,
    ButtonLook {
  children?: ReactNode;
  /** Placement only (margin, `w-full`, grid position, `hidden` at a breakpoint). The look is
   *  the variant's: never a colour, a height, a radius or a padding. */
  className?: string;
  /** A press is in flight. The button is held, as `heldPress` holds one (`held-press.ts`):
   *  `aria-disabled` and `aria-busy`, never `disabled`, so it keeps the focus and its Tab stop,
   *  and a press or a form's submission through it does nothing until the press lands. It draws
   *  a spinner before its label. Change the label too where the wait is long ("Saving…"). */
  loading?: boolean;
  ref?: Ref<HTMLButtonElement>;
}

/**
 * `primary` is the filled accent, one per view; `secondary` the default; `ghost` for an action
 * inside a row or a toolbar; `danger` for what destroys. `type` defaults to `button`, so a
 * button inside a form submits only when it says `submit`. A toggle passes `aria-pressed` and
 * takes the pressed fill from it.
 */
export function Button({
  "aria-disabled": ariaDisabled,
  children,
  className,
  iconOnly = false,
  loading = false,
  onClick,
  size = "comfortable",
  type = "button",
  variant = "secondary",
  ...rest
}: ButtonProps): ReactNode {
  return (
    <button
      aria-busy={loading || undefined}
      aria-disabled={loading ? true : ariaDisabled}
      className={`${buttonClassName({ iconOnly, size, variant })} ${className ?? ""}`}
      onClick={(event: MouseEvent<HTMLButtonElement>) => {
        // A held press, a form's submission through this button included, does nothing.
        if (loading) {
          event.preventDefault();
          return;
        }
        onClick?.(event);
      }}
      type={type}
      {...rest}
    >
      {loading ? <Spinner /> : null}
      {loading && iconOnly ? null : children}
    </button>
  );
}

/** The mark of a press in flight: a ring in the button's own text colour. */
function Spinner(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-3.5 shrink-0 animate-spin motion-reduce:animate-none"
      fill="none"
      viewBox="0 0 16 16"
    >
      <circle cx="8" cy="8" opacity="0.25" r="6" stroke="currentColor" strokeWidth="2" />
      <path d="M14 8a6 6 0 0 0-6-6" stroke="currentColor" strokeLinecap="round" strokeWidth="2" />
    </svg>
  );
}
