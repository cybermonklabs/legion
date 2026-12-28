import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import {
  CONTROL_FACE,
  CONTROL_SQUARE,
  CONTROL_TARGET,
  controlPadding,
  type ControlSize,
} from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";
import { Kbd } from "./Kbd";
import { useTooltipsOn } from "./TooltipsOff";

type StandardButtonVariant = "primary" | "secondary" | "ghost";
export type ButtonVariant = StandardButtonVariant | "secondary-compact" | "step";

const VARIANT: Readonly<Record<StandardButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text hover:bg-surface-hover",
};

const COMPACT_SECONDARY =
  "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent aria-disabled:text-text-disabled";

export function buttonLook(variant: StandardButtonVariant, square: boolean): string {
  return `${CONTROL_TARGET} ${square ? CONTROL_SQUARE : `${CONTROL_FACE} px-3`} inline-flex shrink-0 cursor-pointer select-none items-center justify-center gap-2 whitespace-nowrap rounded-md border text-sm font-medium aria-disabled:cursor-default aria-disabled:opacity-60 ${VARIANT[variant]}`;
}

export type PressProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly variant?: StandardButtonVariant;
  readonly refused?: string | null | undefined;
  readonly refusalShownBy?: string | undefined;
  readonly onRefusedPress?: () => void;
  readonly busy?: string | undefined;
  readonly pending?: boolean;
  readonly type?: "button" | "submit";
};

export function PressButton({
  variant = "secondary",
  stepSize = "comfortable",
  refused,
  refusalShownBy,
  onRefusedPress,
  busy,
  pending = false,
  square,
  type = "button",
  onClick,
  title,
  "aria-disabled": disabled,
  "aria-describedby": describedBy,
  children,
  ...props
}: Omit<PressProps, "variant"> &
  (
    | { readonly square: true; readonly variant?: StandardButtonVariant }
    | { readonly square: false; readonly variant?: ButtonVariant }
  ) & { readonly children: ReactNode; readonly stepSize?: ControlSize }) {
  const look =
    variant === "step"
      ? `rounded-lg border border-border text-sm hover:bg-surface-hover aria-disabled:opacity-40 ${controlPadding[stepSize]}`
      : variant === "secondary-compact"
        ? COMPACT_SECONDARY
        : buttonLook(variant, square);
  const reasonId = useId();
  const tips = useTooltipsOn();
  const waiting = pending || busy !== undefined;
  const blocked = refused !== undefined && refused !== null;
  const held = waiting || blocked || disabled === true || disabled === "true";
  const description = [describedBy, blocked ? (refusalShownBy ?? reasonId) : undefined]
    .filter((id) => id !== undefined)
    .join(" ");
  return (
    <>
      <button
        {...props}
        aria-busy={waiting || undefined}
        aria-describedby={description === "" ? undefined : description}
        aria-disabled={held || undefined}
        className={look}
        data-design-focus={variant === "secondary-compact" ? undefined : ""}
        onClick={(event) => {
          if (held) {
            event.preventDefault();
            if (blocked && !waiting) onRefusedPress?.();
            return;
          }
          onClick?.(event);
        }}
        title={tips ? (refused ?? title) : undefined}
        type={type}
      >
        {busy ?? children}
      </button>
      {!blocked || refusalShownBy !== undefined ? null : (
        <span className="sr-only" id={reasonId}>
          {refused}
        </span>
      )}
    </>
  );
}

export type ButtonProps = Omit<PressProps, "variant"> & {
  readonly children: string;
  readonly shortcut?: string;
} & (
    | { readonly variant?: StandardButtonVariant; readonly icon?: IconName }
    | { readonly variant: "secondary-compact"; readonly icon?: never }
    | { readonly variant: "step"; readonly icon?: never; readonly stepSize?: ControlSize }
  );

export function Button({ children, icon, shortcut, ...props }: ButtonProps) {
  return (
    <PressButton {...props} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {children}
      {shortcut ? <Kbd>{shortcut}</Kbd> : null}
    </PressButton>
  );
}
