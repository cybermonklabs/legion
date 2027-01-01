import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { buttonLook, isStandard, PRESSABLE, type StandardButtonVariant } from "./button-look";
import { CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

type OwnLookVariant = "secondary-compact" | "secondary-small" | "link" | "link-danger";
export type ButtonVariant = StandardButtonVariant | OwnLookVariant | "inline";
export type TextVariant = "text" | "text-muted" | "text-inherit";
export type IconButtonVariant = StandardButtonVariant | "secondary-small";

export const COMPACT_SECONDARY =
  "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:not-disabled:hover:border-accent aria-disabled:text-text-disabled disabled:text-text-disabled";

const SMALL_SECONDARY =
  "inline-flex min-h-6 min-w-6 shrink-0 items-center justify-center gap-1.5 rounded-[7px] border px-2.5 text-xs leading-5 font-medium md:min-h-0 md:min-w-0 md:py-px border-border bg-surface text-text-muted aria-disabled:opacity-50";

const TEXT_LINK = `${PRESSABLE} not-aria-disabled:hover:underline`;

const TEXT_NAME = `${CONTROL_TARGET} flex min-w-0 flex-1 cursor-pointer items-center text-left aria-disabled:cursor-default aria-disabled:opacity-60`;

const OWN_LOOK: Readonly<Record<OwnLookVariant | TextVariant, string>> = {
  "secondary-compact": COMPACT_SECONDARY,
  "secondary-small": SMALL_SECONDARY,
  link: `${TEXT_LINK} text-link`,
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

type InlinePresentation =
  | { readonly presentation: "show-more"; readonly surface?: never }
  | { readonly presentation: "retry"; readonly surface: "app" | "page" };

type PressButtonProps = Omit<PressProps, "type"> & { readonly children: ReactNode } & (
    | {
        readonly square: true;
        readonly variant?: IconButtonVariant;
        readonly presentation?: never;
        readonly surface?: never;
        readonly wrap?: never;
        readonly type?: "button" | "submit";
      }
    | {
        readonly square: false;
        readonly variant?: StandardButtonVariant | OwnLookVariant | TextVariant;
        readonly presentation?: never;
        readonly surface?: never;
        readonly wrap?: boolean | "over-a-note";
        readonly type?: "button" | "submit";
      }
    | ({
        readonly square: false;
        readonly type?: "button";
        readonly variant: "inline";
        readonly wrap?: never;
      } & InlinePresentation)
  );

const INLINE_RETRY = {
  app: "font-medium underline aria-disabled:opacity-50 text-link hover:text-link-hover",
  page: "font-medium underline aria-disabled:opacity-50 text-page-ink hover:text-page-ink hover:underline",
} as const;

function pressButtonLook(all: PressButtonProps): string {
  if (all.variant === "inline") {
    return all.presentation === "show-more"
      ? "text-xs font-medium underline text-page-muted aria-disabled:opacity-50"
      : INLINE_RETRY[all.surface];
  }
  const variant = all.variant ?? "secondary";
  const look = isStandard(variant) ? buttonLook(variant, all.square) : OWN_LOOK[variant];
  if (!all.wrap) return look;
  return `${look} ${all.wrap === "over-a-note" ? WRAPS_OVER_A_NOTE : WRAPS}`;
}

export function PressButton(all: PressButtonProps) {
  const look = pressButtonLook(all);
  const {
    variant,
    presentation,
    surface,
    wrap,
    refused,
    pending = false,
    square,
    type = "button",
    onClick,
    onKeyDown,
    "aria-describedby": describedBy,
    title,
    children,
    ...props
  } = all;
  const nativeFocus =
    variant === "secondary-compact" || variant === "secondary-small" || variant === "inline";
  const ownReasonId = useId();
  const reason = typeof refused === "string" ? { id: ownReasonId, words: refused } : refused;
  const tooltips = useTooltipsOn();
  const held = pending || reason !== undefined;
  const description = [describedBy, reason?.id].filter((id) => id !== undefined).join(" ");
  return (
    <>
      <button
        {...props}
        {...usePaletteMark()}
        aria-busy={pending || undefined}
        aria-describedby={description === "" ? undefined : description}
        aria-disabled={held || undefined}
        className={look}
        data-design-focus={nativeFocus ? undefined : ""}
        data-design-inline={variant === "inline" ? presentation : undefined}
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

export type ButtonProps = PressProps & { readonly enterKey?: boolean } & (
    | {
        readonly children: string;
        readonly variant?: StandardButtonVariant;
        readonly icon?: IconName;
        readonly wrap?: boolean;
      }
    | { readonly children: string; readonly variant: OwnLookVariant; readonly icon?: never }
    | {
        readonly "aria-label": string;
        readonly children?: never;
        readonly variant: OwnLookVariant;
        readonly icon: IconName;
      }
  );

const ENTER_KEY_MARK = "M12.5 3.5v4a2 2 0 0 1-2 2H4M6.5 7 4 9.5 6.5 12";

export type InlineButtonProps = Omit<PressProps, "type"> &
  InlinePresentation & {
    readonly children: ReactNode;
    readonly icon?: never;
    readonly type?: "button";
    readonly variant: "inline";
  };

export function Button(props: ButtonProps | InlineButtonProps) {
  if (props.variant === "inline") return <PressButton {...props} square={false} />;
  const { children, icon, enterKey = false, ...press } = props;
  return (
    <PressButton {...press} square={false}>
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
