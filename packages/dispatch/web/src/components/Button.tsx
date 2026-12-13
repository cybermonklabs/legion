import type { ButtonHTMLAttributes, ReactNode, Ref } from "react";

import { primaryButtonDisabled } from "../theme/classes";
import {
  borderDefault,
  dangerText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  surfaceBg,
} from "../theme/shell-classes";
import { type ControlSize, controlPadding } from "./control-names";

/**
 * The one button (`DESIGN.md`). Nothing on `main` draws it yet: a page takes it when it is moved
 * onto the control system, and until then keeps the button it draws today.
 */
export type ButtonVariant = "danger" | "ghost" | "primary" | "secondary";

/** Each variant's colours, built only from the theme's own composites, so every pair of text
 *  and fill a button draws is one `classes.ts` already holds to its contrast. */
const VARIANTS: Record<ButtonVariant, string> = {
  danger: `border ${secondaryButtonBorder} ${surfaceBg} ${dangerText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText} refused:cursor-not-allowed`,
  ghost: `${secondaryButtonText} not-refused:hover:bg-surface-muted not-refused:hover:text-ink-primary ${secondaryButtonDisabledText} refused:cursor-not-allowed`,
  primary: `${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`,
  secondary: `border ${secondaryButtonBorder} ${surfaceBg} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText} refused:cursor-not-allowed`,
};

/** A toggle while it is on (`aria-pressed`), over any variant: the muted fill. Written whole so
 *  Tailwind's scanner sees the class. */
const PRESSED = "aria-pressed:bg-surface-muted";

/** The size is the page's, as every shared control's is (`control-names.ts`): the height and
 *  the 44 px touch target come from `controlPadding`. The type is the button's own: 14 px at the
 *  comfortable size, 13 px at the compact ones. 12 px is for metadata, never a control. */
const TYPE: Record<ControlSize, string> = {
  comfortable: "gap-1.5 text-sm",
  compact: "gap-1 text-[13px]",
  toolbar: "gap-1 text-[13px]",
};

/** The square form of each size, for a button that holds one icon and no words. */
const ICON_SIZES: Record<ControlSize, string> = {
  comfortable: "min-h-11 min-w-11",
  compact: "min-h-11 min-w-11 md:min-h-8 md:min-w-8",
  toolbar: "min-h-11 min-w-11 xl:h-8.5 xl:min-h-0 xl:w-8.5 xl:min-w-0",
};

const SHAPE =
  "inline-flex shrink-0 items-center justify-center rounded-md font-medium whitespace-nowrap select-none";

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
    iconOnly ? ICON_SIZES[size] : `${controlPadding[size]} ${TYPE[size]}`,
    VARIANTS[variant],
    PRESSED,
  ].join(" ");
}

/**
 * The box of a view switch (List | Board, Timeline | List): one bordered control holding
 * `ghost` toggle Buttons, the chosen one filled by `aria-pressed`. Put it on the `fieldset`
 * that names the group.
 */
export const segmentedClassName = `inline-flex shrink-0 items-center gap-0.5 rounded-md border p-px ${borderDefault} ${surfaceBg}`;

export interface ButtonProps
  extends Omit<ButtonHTMLAttributes<HTMLButtonElement>, "className">,
    ButtonLook {
  children?: ReactNode;
  /** Placement only (margin, `w-full`, grid position, `hidden` at a breakpoint). The look is
   *  the variant's: never a colour, a height, a radius or a padding. */
  className?: string;
  /** A press is in flight: the button is disabled, says so (`aria-busy`) and draws a spinner
   *  before its label. Change the label too where the wait is long ("Saving…"). */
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
  children,
  className,
  disabled,
  iconOnly = false,
  loading = false,
  size = "comfortable",
  type = "button",
  variant = "secondary",
  ...rest
}: ButtonProps): ReactNode {
  return (
    <button
      aria-busy={loading || undefined}
      className={`${buttonClassName({ iconOnly, size, variant })} ${className ?? ""}`}
      disabled={disabled === true || loading}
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
