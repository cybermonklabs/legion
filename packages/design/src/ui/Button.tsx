import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { buttonLook, isStandard, type StandardButtonVariant } from "./button-look";
import { CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";
import { useTooltipsOn } from "./TooltipsOff";

type LinkVariant = "link" | "link-danger";
type OwnLookVariant = "secondary-compact" | "secondary-small" | LinkVariant;
export type ButtonVariant = StandardButtonVariant | OwnLookVariant | "inline";
export type TextVariant = "text" | "text-muted" | "text-inherit";
export type TextCorner = "lg" | "full";
export type IconButtonVariant = StandardButtonVariant | "secondary-small";

export const COMPACT_SECONDARY = `${CONTROL_TARGET} inline-flex min-h-11 shrink-0 items-center justify-center rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:not-disabled:hover:border-accent aria-disabled:not-data-palette:opacity-60 aria-disabled:data-palette:text-text-disabled disabled:not-data-palette:opacity-60 disabled:data-palette:text-text-disabled`;

const SMALL_SECONDARY = `${CONTROL_TARGET} inline-flex min-h-6 items-center justify-center gap-1.5 rounded-[7px] border text-xs leading-5 font-medium md:min-h-0 md:py-px border-border bg-surface text-text-muted aria-disabled:opacity-50`;

const SMALL_FITS = "min-w-6 shrink-0 px-2.5 whitespace-nowrap md:min-w-0";

const SMALL_WRAPS = "min-w-0 max-w-full px-[min(0.625rem,10px)] text-left wrap-anywhere";

const TEXT_LINK = `${CONTROL_TARGET} cursor-pointer select-none items-center text-sm font-medium not-aria-disabled:hover:underline aria-disabled:cursor-default aria-disabled:opacity-60`;

const LINK_FITS = "inline-flex shrink-0 justify-center whitespace-nowrap";

const WRAPS =
  "h-auto! min-h-9 min-w-0 max-w-full shrink! whitespace-normal! text-left wrap-anywhere md:min-h-7";

const WRAPS_OVER_A_NOTE = `${WRAPS} py-[calc(0.5rem-1px)] max-md:px-2! md:py-[calc(0.25rem-1px)]`;

const LINK_WRAPS = "inline-flex min-w-min text-left wrap-break-word";

const LINK_TONE: Readonly<Record<LinkVariant, string>> = {
  link: "text-link",
  "link-danger": "text-danger",
};

const TEXT_NAME = `${CONTROL_TARGET} flex min-w-0 flex-1 cursor-pointer items-center text-left aria-disabled:cursor-default aria-disabled:opacity-60`;

const OWN_LOOK: Readonly<Record<"secondary-compact" | TextVariant, string>> = {
  "secondary-compact": COMPACT_SECONDARY,
  text: `${TEXT_NAME} text-sm font-medium text-text`,
  "text-muted": `${TEXT_NAME} text-sm font-medium text-text-muted`,
  "text-inherit": TEXT_NAME,
};

const CORNER: Readonly<Record<TextCorner, string>> = {
  lg: "rounded-lg any-pointer-coarse:before:rounded-lg",
  full: "rounded-full any-pointer-coarse:before:rounded-full",
};

function isLink(
  variant: StandardButtonVariant | OwnLookVariant | TextVariant
): variant is LinkVariant {
  return variant === "link" || variant === "link-danger";
}

function pressLook(
  variant: StandardButtonVariant | OwnLookVariant | TextVariant,
  square: boolean,
  wrap: boolean | "over-a-note"
): string {
  if (isStandard(variant)) {
    const wraps = wrap === "over-a-note" ? WRAPS_OVER_A_NOTE : WRAPS;
    return `${buttonLook(variant, square)}${wrap ? ` ${wraps}` : ""}`;
  }
  if (isLink(variant)) return `${TEXT_LINK} ${wrap ? LINK_WRAPS : LINK_FITS} ${LINK_TONE[variant]}`;
  if (variant === "secondary-small") {
    return `${SMALL_SECONDARY} ${wrap ? SMALL_WRAPS : SMALL_FITS}`;
  }
  return OWN_LOOK[variant];
}

export { buttonLook };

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
        readonly corner?: never;
        readonly type?: "button" | "submit";
      }
    | {
        readonly square: false;
        readonly variant?: StandardButtonVariant | OwnLookVariant;
        readonly presentation?: never;
        readonly surface?: never;
        readonly wrap?: boolean | "over-a-note";
        readonly corner?: never;
        readonly type?: "button" | "submit";
      }
    | {
        readonly square: false;
        readonly variant: TextVariant;
        readonly presentation?: never;
        readonly surface?: never;
        readonly wrap?: never;
        readonly corner?: TextCorner;
        readonly type?: "button" | "submit";
      }
    | ({
        readonly square: false;
        readonly type?: "button";
        readonly variant: "inline";
        readonly wrap?: never;
        readonly corner?: never;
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
  const look = pressLook(all.variant ?? "secondary", all.square, all.wrap ?? false);
  return all.corner === undefined ? look : `${look} ${CORNER[all.corner]}`;
}

export function PressButton(all: PressButtonProps) {
  const look = pressButtonLook(all);
  const {
    variant,
    presentation,
    surface,
    wrap,
    corner,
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
        data-design-focus={variant === "inline" ? undefined : ""}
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

interface CountFace {
  readonly value: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
}

type ButtonCount =
  | (CountFace & { readonly place?: "after"; readonly unit: string })
  | (CountFace & { readonly place: "before" });

function CountWords({ count, label }: { readonly count: ButtonCount; readonly label: string }) {
  const value = <span {...count.marks}>{count.value}</span>;
  return count.place === "before" ? (
    <span>
      {value}
      {` ${label}`}
    </span>
  ) : (
    <span>
      {label}
      {" · "}
      {value}
      {` ${count.unit}`}
    </span>
  );
}

export type ButtonProps = PressProps & { readonly enterKey?: boolean } & (
    | {
        readonly children: string;
        readonly count?: ButtonCount;
        readonly variant?: StandardButtonVariant;
        readonly icon?: IconName;
        readonly wrap?: boolean;
      }
    | {
        readonly children: string;
        readonly count?: ButtonCount;
        readonly variant: "secondary-compact";
        readonly icon?: never;
      }
    | {
        readonly children: string;
        readonly count?: ButtonCount;
        readonly variant: LinkVariant | "secondary-small";
        readonly icon?: never;
        readonly wrap?: boolean;
      }
    | {
        readonly "aria-label": string;
        readonly children?: never;
        readonly count?: never;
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
  const { children, count, icon, enterKey = false, ...press } = props;
  return (
    <PressButton {...press} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {count === undefined || children === undefined ? (
        children
      ) : (
        <CountWords count={count} label={children} />
      )}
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
