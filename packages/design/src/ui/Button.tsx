import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

type StandardButtonVariant = "primary" | "secondary" | "ghost";
type BoxButtonVariant = StandardButtonVariant | "secondary-compact";
export type ButtonVariant = BoxButtonVariant | "inline";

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
  readonly refused?: string;
  readonly pending?: boolean;
  readonly type?: "button" | "submit";
};

type InlinePresentation =
  | { readonly presentation: "show-more"; readonly surface?: never }
  | { readonly presentation: "retry"; readonly surface: "app" | "page" };

type PressButtonProps = Omit<PressProps, "type" | "variant"> & { readonly children: ReactNode } & (
    | {
        readonly square: true;
        readonly variant?: StandardButtonVariant;
        readonly presentation?: never;
        readonly surface?: never;
        readonly type?: "button" | "submit";
      }
    | {
        readonly square: false;
        readonly variant?: BoxButtonVariant;
        readonly presentation?: never;
        readonly surface?: never;
        readonly type?: "button" | "submit";
      }
    | ({
        readonly square: false;
        readonly type?: "button";
        readonly variant: "inline";
      } & InlinePresentation)
  );

const INLINE_RETRY = {
  app: "font-medium underline aria-disabled:opacity-50 text-inline-link hover:text-inline-link-hover",
  page: "font-medium underline aria-disabled:opacity-50 text-inline-ink hover:text-inline-ink hover:underline",
} as const;

export function PressButton(all: PressButtonProps) {
  const look =
    all.variant === "inline"
      ? all.presentation === "show-more"
        ? "text-xs font-medium underline text-inline-muted aria-disabled:opacity-50"
        : INLINE_RETRY[all.surface]
      : all.variant === "secondary-compact"
        ? COMPACT_SECONDARY
        : buttonLook(all.variant ?? "secondary", all.square);
  const {
    variant,
    presentation,
    surface,
    refused,
    pending = false,
    square,
    type = "button",
    onClick,
    "aria-describedby": describedBy,
    children,
    ...props
  } = all;
  const nativeFocus = variant === "secondary-compact" || variant === "inline";
  const reasonId = useId();
  const held = pending || refused !== undefined;
  const description = [describedBy, refused === undefined ? undefined : reasonId]
    .filter((id) => id !== undefined)
    .join(" ");
  return (
    <>
      <button
        {...props}
        aria-busy={pending || undefined}
        aria-describedby={description === "" ? undefined : description}
        aria-disabled={held || undefined}
        className={look}
        data-design-focus={nativeFocus ? undefined : ""}
        data-design-inline={variant === "inline" ? presentation : undefined}
        onClick={(event) => {
          if (held) {
            event.preventDefault();
            return;
          }
          onClick?.(event);
        }}
        type={type}
      >
        {children}
      </button>
      {refused === undefined ? null : (
        <span className="sr-only" id={reasonId}>
          {refused}
        </span>
      )}
    </>
  );
}

export type ButtonProps =
  | (Omit<PressProps, "variant"> & {
      readonly children: string;
      readonly presentation?: never;
      readonly surface?: never;
    } & (
        | { readonly variant?: StandardButtonVariant; readonly icon?: IconName }
        | { readonly variant: "secondary-compact"; readonly icon?: never }
      ))
  | (Omit<PressProps, "type" | "variant"> &
      InlinePresentation & {
        readonly children: ReactNode;
        readonly icon?: never;
        readonly type?: "button";
        readonly variant: "inline";
      });

export function Button(props: ButtonProps) {
  if (props.variant === "inline") return <PressButton {...props} square={false} />;
  const { children, icon, ...press } = props;
  return (
    <PressButton {...press} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {children}
    </PressButton>
  );
}
