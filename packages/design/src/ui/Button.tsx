import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";
import { usePaletteMark } from "./PaletteScope";
import { useTooltipsOn } from "./TooltipsOff";

type StandardButtonVariant =
  | "primary"
  | "secondary"
  | "ghost"
  | "success-outline"
  | "danger-outline";
type LinkVariant = "link" | "link-danger";
type OwnLookVariant = "secondary-compact" | "secondary-small" | LinkVariant;
export type ButtonVariant = StandardButtonVariant | OwnLookVariant;
export type TextVariant = "text" | "text-muted" | "text-inherit";

const VARIANT: Readonly<Record<StandardButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text hover:bg-surface-hover",
  "success-outline":
    "border-callout-success-line bg-transparent text-success hover:bg-surface-hover",
  "danger-outline": "border-callout-danger-line bg-transparent text-danger hover:bg-surface-hover",
};

const COMPACT_SECONDARY =
  "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent aria-disabled:text-text-disabled";

const SMALL_SECONDARY =
  "inline-flex min-h-6 min-w-6 shrink-0 items-center justify-center gap-1.5 rounded-[7px] border px-2.5 text-xs leading-5 font-medium md:min-h-0 md:min-w-0 md:py-px border-border bg-surface text-text-muted aria-disabled:opacity-50";

const TEXT_LINK = `${CONTROL_TARGET} cursor-pointer select-none items-center text-sm font-medium not-aria-disabled:hover:underline aria-disabled:cursor-default aria-disabled:opacity-60`;

const LINK_FITS = "inline-flex shrink-0 justify-center whitespace-nowrap";

const LINK_WRAPS = "inline-flex min-w-0 text-left wrap-anywhere";

const LINK_TONE: Readonly<Record<LinkVariant, string>> = {
  link: "text-primary dark:text-accent",
  "link-danger": "text-danger",
};

const TEXT_NAME = `${CONTROL_TARGET} flex min-w-0 flex-1 cursor-pointer items-center text-left aria-disabled:cursor-default aria-disabled:opacity-60`;

const OWN_LOOK: Readonly<Record<Exclude<OwnLookVariant, LinkVariant> | TextVariant, string>> = {
  "secondary-compact": COMPACT_SECONDARY,
  "secondary-small": SMALL_SECONDARY,
  text: `${TEXT_NAME} text-sm font-medium text-text`,
  "text-muted": `${TEXT_NAME} text-sm font-medium text-text-muted`,
  "text-inherit": TEXT_NAME,
};

function isStandard(variant: ButtonVariant | TextVariant): variant is StandardButtonVariant {
  return variant in VARIANT;
}

function isLink(variant: ButtonVariant | TextVariant): variant is LinkVariant {
  return variant === "link" || variant === "link-danger";
}

function pressLook(variant: ButtonVariant | TextVariant, square: boolean, wrap: boolean): string {
  if (isStandard(variant)) return buttonLook(variant, square);
  if (isLink(variant)) return `${TEXT_LINK} ${wrap ? LINK_WRAPS : LINK_FITS} ${LINK_TONE[variant]}`;
  return OWN_LOOK[variant];
}

export function buttonLook(variant: StandardButtonVariant, square: boolean): string {
  return `${CONTROL_TARGET} ${square ? CONTROL_SQUARE : `${CONTROL_FACE} px-3`} inline-flex shrink-0 cursor-pointer select-none items-center justify-center gap-2 whitespace-nowrap rounded-md border text-sm font-medium aria-disabled:cursor-default aria-disabled:opacity-60 ${VARIANT[variant]}`;
}

interface ShownReason {
  readonly id: string;
  readonly words: string;
}

export type PressProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly variant?: StandardButtonVariant;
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
}: Omit<PressProps, "variant"> &
  (
    | { readonly square: true; readonly variant?: StandardButtonVariant; readonly wrap?: never }
    | {
        readonly square: false;
        readonly variant?: ButtonVariant | TextVariant;
        readonly wrap?: boolean;
      }
  ) & { readonly children: ReactNode }) {
  const ownReasonId = useId();
  const reason = typeof refused === "string" ? { id: ownReasonId, words: refused } : refused;
  const tooltips = useTooltipsOn();
  const held = pending || reason !== undefined;
  const nativeFocus = variant === "secondary-compact" || variant === "secondary-small";
  const description = [describedBy, reason?.id].filter((id) => id !== undefined).join(" ");
  return (
    <>
      <button
        {...props}
        {...usePaletteMark()}
        aria-busy={pending || undefined}
        aria-describedby={description === "" ? undefined : description}
        aria-disabled={held || undefined}
        className={pressLook(variant, square, wrap)}
        data-design-focus={nativeFocus ? undefined : ""}
        onClick={(event) => {
          if (held) {
            event.preventDefault();
            return;
          }
          onClick?.(event);
        }}
        onKeyDown={(event) => {
          onKeyDown?.(event);
          if (event.repeat && event.key === "Enter") event.preventDefault();
        }}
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
  readonly value: number;
  readonly atLeast?: boolean;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
}

export type ButtonCount =
  | (CountFace & { readonly place?: "after"; readonly unit: string })
  | (CountFace & { readonly place: "before" });

function countParts(count: ButtonCount, label: string): readonly [string, string, string] {
  const number = `${count.value.toLocaleString()}${count.atLeast === true ? "+" : ""}`;
  return count.place === "before"
    ? ["", number, ` ${label}`]
    : [`${label} · `, number, ` ${count.unit}`];
}

export function countWords(count: ButtonCount, label: string): string {
  return countParts(count, label).join("");
}

export function CountWords({
  count,
  label,
}: {
  readonly count: ButtonCount;
  readonly label: string;
}) {
  const [before, number, after] = countParts(count, label);
  return (
    <span>
      {before}
      <span {...count.marks}>{number}</span>
      {after}
    </span>
  );
}

export type ButtonProps = Omit<PressProps, "variant"> & {
  readonly children: string;
  readonly count?: ButtonCount;
} & (
    | { readonly variant?: StandardButtonVariant; readonly icon?: IconName }
    | { readonly variant: Exclude<OwnLookVariant, LinkVariant>; readonly icon?: never }
    | { readonly variant: LinkVariant; readonly icon?: never; readonly wrap?: boolean }
  );

export function Button({ children, count, icon, ...props }: ButtonProps) {
  return (
    <PressButton {...props} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {count === undefined ? children : <CountWords count={count} label={children} />}
    </PressButton>
  );
}
