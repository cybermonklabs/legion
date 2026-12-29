import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";
import { usePaletteMark } from "./PaletteScope";
import { useTooltipsOn } from "./TooltipsOff";

type StandardButtonVariant = "primary" | "secondary" | "ghost";
type OwnLookVariant = "secondary-compact" | "secondary-small" | "link" | "link-danger";
export type ButtonVariant = StandardButtonVariant | OwnLookVariant;

const VARIANT: Readonly<Record<StandardButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text hover:bg-surface-hover",
};

const COMPACT_SECONDARY =
  "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent aria-disabled:text-text-disabled";

const SMALL_SECONDARY =
  "inline-flex min-h-6 min-w-6 shrink-0 items-center justify-center gap-1.5 rounded-[7px] border px-2.5 text-xs leading-5 font-medium md:min-h-0 md:min-w-0 md:py-px border-border bg-surface text-text-muted aria-disabled:opacity-50";

const TEXT_LINK = `${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer select-none items-center justify-center whitespace-nowrap text-sm font-medium not-aria-disabled:hover:underline aria-disabled:cursor-default aria-disabled:opacity-60`;

const OWN_LOOK: Readonly<Record<OwnLookVariant, string>> = {
  "secondary-compact": COMPACT_SECONDARY,
  "secondary-small": SMALL_SECONDARY,
  link: `${TEXT_LINK} text-primary dark:text-accent`,
  "link-danger": `${TEXT_LINK} text-danger`,
};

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
  pending,
  square,
  type = "button",
  onClick,
  "aria-describedby": describedBy,
  title,
  children,
  ...props
}: Omit<PressProps, "variant"> &
  (
    | { readonly square: true; readonly variant?: StandardButtonVariant }
    | { readonly square: false; readonly variant?: ButtonVariant }
  ) & { readonly children: ReactNode }) {
  const standard = variant === "primary" || variant === "secondary" || variant === "ghost";
  const ownReasonId = useId();
  const reason = typeof refused === "string" ? { id: ownReasonId, words: refused } : refused;
  const tooltips = useTooltipsOn();
  const held = pending === true || reason !== undefined;
  const nativeFocus = variant === "secondary-compact" || variant === "secondary-small";
  const description = [describedBy, reason?.id].filter((id) => id !== undefined).join(" ");
  return (
    <>
      <button
        data-acts-at-once={pending === undefined && type !== "submit" ? undefined : ""}
        {...props}
        {...usePaletteMark()}
        aria-busy={pending || undefined}
        aria-describedby={description === "" ? undefined : description}
        aria-disabled={held || undefined}
        className={standard ? buttonLook(variant, square) : OWN_LOOK[variant]}
        data-design-focus={nativeFocus ? undefined : ""}
        onClick={(event) => {
          if (held) {
            event.preventDefault();
            return;
          }
          onClick?.(event);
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

interface ButtonCount {
  readonly value: number;
  readonly unit: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
}

export type ButtonProps = Omit<PressProps, "variant"> & {
  readonly children: string;
  readonly count?: ButtonCount;
} & (
    | { readonly variant?: StandardButtonVariant; readonly icon?: IconName }
    | { readonly variant: OwnLookVariant; readonly icon?: never }
  );

export function Button({ children, count, icon, ...props }: ButtonProps) {
  return (
    <PressButton {...props} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {count === undefined ? (
        children
      ) : (
        <span>
          {children}
          {" · "}
          <span {...count.marks}>{count.value}</span>
          {` ${count.unit}`}
        </span>
      )}
    </PressButton>
  );
}
