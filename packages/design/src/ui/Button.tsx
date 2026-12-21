import { type ComponentPropsWithRef, type ReactNode, useId } from "react";
import { CONTROL_FACE, CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

export type ButtonVariant = "primary" | "secondary" | "ghost";

const VARIANT: Readonly<Record<ButtonVariant, string>> = {
  primary: "border-transparent bg-primary text-on-primary",
  secondary: "border-border-strong bg-surface text-text hover:bg-surface-hover",
  ghost: "border-transparent bg-transparent text-text hover:bg-surface-hover",
};

/** The look of a button of the package, square for one that holds only an icon. */
export function buttonLook(variant: ButtonVariant, square: boolean): string {
  return `${CONTROL_TARGET} ${square ? CONTROL_SQUARE : `${CONTROL_FACE} px-3`} inline-flex shrink-0 cursor-pointer select-none items-center justify-center gap-2 whitespace-nowrap rounded-md border text-sm font-medium aria-disabled:cursor-default aria-disabled:opacity-60 ${VARIANT[variant]}`;
}

export type PressProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly variant?: ButtonVariant;
  /** Why the button cannot be pressed. It keeps its label and its Tab stop, a press does
   *  nothing, and the reason is its description. */
  readonly refused?: string;
  /** A press in flight: the label and the focus stay, and another press does nothing. */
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
}: PressProps & { readonly square: boolean; readonly children: ReactNode }) {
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
        className={buttonLook(variant, square)}
        data-design-focus=""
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

export type ButtonProps = PressProps & {
  readonly children: string;
  readonly icon?: IconName;
};

export function Button({ children, icon, ...props }: ButtonProps) {
  return (
    <PressButton {...props} square={false}>
      {icon === undefined ? null : <Icon name={icon} />}
      {children}
    </PressButton>
  );
}
