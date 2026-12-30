import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { buttonLook, isStandard, type StandardButtonVariant } from "./button-look";
import { CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

type OwnLookVariant = "secondary-compact" | "secondary-small" | "link" | "link-danger";
export type ButtonVariant = StandardButtonVariant | OwnLookVariant;
export type TextVariant = "text" | "text-muted" | "text-inherit";
export type IconButtonVariant = StandardButtonVariant | "secondary-small";

const COMPACT_SECONDARY =
  "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent aria-disabled:text-text-disabled";

const SMALL_SECONDARY =
  "inline-flex min-h-6 min-w-6 shrink-0 items-center justify-center gap-1.5 rounded-[7px] border px-2.5 text-xs leading-5 font-medium md:min-h-0 md:min-w-0 md:py-px border-border bg-surface text-text-muted aria-disabled:opacity-50";

const TEXT_LINK = `${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer select-none items-center justify-center whitespace-nowrap text-sm font-medium not-aria-disabled:hover:underline aria-disabled:cursor-default aria-disabled:opacity-60`;

const TEXT_NAME = `${CONTROL_TARGET} flex min-w-0 flex-1 cursor-pointer items-center text-left aria-disabled:cursor-default aria-disabled:opacity-60`;

const OWN_LOOK: Readonly<Record<OwnLookVariant | TextVariant, string>> = {
  "secondary-compact": COMPACT_SECONDARY,
  "secondary-small": SMALL_SECONDARY,
  link: `${TEXT_LINK} text-primary dark:text-accent`,
  "link-danger": `${TEXT_LINK} text-danger`,
  text: `${TEXT_NAME} text-sm font-medium text-text`,
  "text-muted": `${TEXT_NAME} text-sm font-medium text-text-muted`,
  "text-inherit": TEXT_NAME,
};

export { buttonLook };

const WRAPS =
  "h-auto! min-h-9 min-w-0 max-w-full shrink! whitespace-normal! text-left wrap-anywhere md:min-h-7";

const WRAPS_OVER_A_NOTE = `${WRAPS} py-[calc(0.5rem-1px)] max-md:px-2! md:py-[calc(0.25rem-1px)]`;

interface ShownReason {
  readonly id: string;
  readonly words: string;
}

export type PressProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly refused?: string | ShownReason;
  readonly pending?: boolean;
  readonly type?: "button" | "submit";
};

export function PressButton({
  variant = "secondary",
  refused,
  pending = false,
  square,
  wrap = false,
  type = "button",
  onClick,
  onKeyDown,
  "aria-describedby": describedBy,
  title,
  children,
  ...props
}: PressProps &
  (
    | { readonly square: true; readonly variant?: IconButtonVariant; readonly wrap?: never }
    | {
        readonly square: false;
        readonly variant?: ButtonVariant | TextVariant;
        readonly wrap?: boolean | "over-a-note";
      }
  ) & { readonly children: ReactNode }) {
  const ownReasonId = useId();
  const reason = typeof refused === "string" ? { id: ownReasonId, words: refused } : refused;
  const tooltips = useTooltipsOn();
  const held = pending || reason !== undefined;
  const nativeFocus = variant === "secondary-compact" || variant === "secondary-small";
  const wraps = wrap === "over-a-note" ? WRAPS_OVER_A_NOTE : WRAPS;
  const description = [describedBy, reason?.id].filter((id) => id !== undefined).join(" ");
  return (
    <>
      <button
        {...props}
        {...usePaletteMark()}
        aria-busy={pending || undefined}
        aria-describedby={description === "" ? undefined : description}
        aria-disabled={held || undefined}
        className={`${isStandard(variant) ? buttonLook(variant, square) : OWN_LOOK[variant]}${wrap ? ` ${wraps}` : ""}`}
        data-design-focus={nativeFocus ? undefined : ""}
        onClick={(event) => {
          if (held) {
            event.preventDefault();
            const { form, formNoValidate } = event.currentTarget;
            if (type !== "submit" || form === null || formNoValidate) return;
            if (Element.prototype.hasAttribute.call(form, "novalidate")) return;
            HTMLFormElement.prototype.reportValidity.call(form);
            return;
          }
          onClick?.(event);
        }}
        onKeyDown={pressOnce(onKeyDown)}
        title={tooltips ? (reason?.words ?? title) : undefined}
        type={type}
      >
        {children}
      </button>
      {typeof refused === "string" ? (
        <span className="sr-only" id={ownReasonId}>
          {refused}
        </span>
      ) : null}
    </>
  );
}

export type ButtonProps = PressProps & {
  readonly children: string;
  readonly enterKey?: boolean;
} & (
    | {
        readonly variant?: StandardButtonVariant;
        readonly icon?: IconName;
        readonly wrap?: boolean;
      }
    | { readonly variant: OwnLookVariant; readonly icon?: never }
  );

const ENTER_KEY_MARK = "M12.5 3.5v4a2 2 0 0 1-2 2H4M6.5 7 4 9.5 6.5 12";

export function Button({ children, icon, enterKey = false, ...props }: ButtonProps) {
  return (
    <PressButton {...props} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {children}
      {enterKey ? (
        <svg
          aria-hidden="true"
          className="hidden size-4 shrink-0 pointer-fine:block"
          data-enter-key=""
          fill="none"
          stroke="currentColor"
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeWidth={1.5}
          viewBox="0 0 16 16"
        >
          <path d={ENTER_KEY_MARK} />
        </svg>
      ) : null}
    </PressButton>
  );
}
