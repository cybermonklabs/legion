import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

type StandardButtonVariant = "primary" | "secondary" | "ghost";
type OwnLookVariant = "secondary-compact" | "link" | "link-danger";
/** `link` and `link-danger` draw the label alone, in the link or the danger colour, with no border
 *  or fill; under a coarse pointer each takes a 44 px target without growing. */
export type ButtonVariant = StandardButtonVariant | OwnLookVariant;

const VARIANT: Readonly<Record<StandardButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text hover:bg-surface-hover",
};

const COMPACT_SECONDARY =
  "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent aria-disabled:text-text-disabled";

const TEXT_LINK = `${CONTROL_TARGET} inline-flex shrink-0 cursor-pointer select-none items-center justify-center whitespace-nowrap text-sm font-medium not-aria-disabled:hover:underline aria-disabled:cursor-default aria-disabled:opacity-60`;

const OWN_LOOK: Readonly<Record<OwnLookVariant, string>> = {
  "secondary-compact": COMPACT_SECONDARY,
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
    | { readonly square: true; readonly variant?: StandardButtonVariant }
    | { readonly square: false; readonly variant?: ButtonVariant }
  ) & { readonly children: ReactNode }) {
  const standard = variant === "primary" || variant === "secondary" || variant === "ghost";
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
        className={standard ? buttonLook(variant, square) : OWN_LOOK[variant]}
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

export type ButtonProps = Omit<PressProps, "variant"> & { readonly children: string } & (
    | { readonly variant?: StandardButtonVariant; readonly icon?: IconName }
    | { readonly variant: OwnLookVariant; readonly icon?: never }
  );

export function Button({ children, icon, ...props }: ButtonProps) {
  return (
    <PressButton {...props} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {children}
    </PressButton>
  );
}
