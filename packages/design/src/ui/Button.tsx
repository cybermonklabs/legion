import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

type StandardButtonVariant = "primary" | "secondary" | "ghost";
type OwnLookVariant = "secondary-compact" | "text" | "link" | "link-danger";
export type ButtonVariant = StandardButtonVariant | OwnLookVariant;

const VARIANT: Readonly<Record<StandardButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text hover:bg-surface-hover",
};

const TEXT_LINK = `${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer select-none items-center justify-center whitespace-nowrap text-sm font-medium not-aria-disabled:hover:underline aria-disabled:cursor-default aria-disabled:opacity-60`;

const OWN_LOOK: Readonly<Record<OwnLookVariant, string>> = {
  "secondary-compact":
    "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent aria-disabled:text-text-disabled",
  text: `${CONTROL_TARGET} inline-flex items-center text-left text-sm font-medium`,
  link: `${TEXT_LINK} text-primary dark:text-accent`,
  "link-danger": `${TEXT_LINK} text-danger`,
};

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

export function PressButton({
  variant = "secondary",
  className,
  refused,
  pending = false,
  square,
  type = "button",
  onClick,
  "aria-describedby": describedBy,
  children,
  ...props
}: Omit<PressProps, "variant"> &
  (
    | {
        readonly square: true;
        readonly variant?: StandardButtonVariant;
        readonly className?: never;
      }
    | {
        readonly square: false;
        readonly variant?: ButtonVariant;
        readonly className?: string;
      }
  ) & { readonly children: ReactNode }) {
  const standard = variant === "primary" || variant === "secondary" || variant === "ghost";
  const look = standard ? buttonLook(variant, square) : OWN_LOOK[variant];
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
        className={className === undefined ? look : `${look} ${className}`}
        data-design-focus={variant === "secondary-compact" ? undefined : ""}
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

/** A `text` button is the words of the place it stands in, which gives it its box and its colours in
 *  `className`, as the triggers take theirs. The type, the focus outline, the touch target and the
 *  held state are the package's. */
export type ButtonProps = Omit<PressProps, "variant"> &
  (
    | {
        readonly children: string;
        readonly className?: never;
        readonly icon?: IconName;
        readonly variant?: StandardButtonVariant;
      }
    | {
        readonly children: string;
        readonly className?: never;
        readonly icon?: never;
        readonly variant: Exclude<OwnLookVariant, "text">;
      }
    | {
        readonly children: ReactNode;
        readonly className?: string;
        readonly icon?: never;
        readonly variant: "text";
      }
  );

export function Button({ children, icon, ...props }: ButtonProps) {
  return (
    <PressButton {...props} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {children}
    </PressButton>
  );
}
