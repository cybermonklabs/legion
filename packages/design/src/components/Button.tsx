import { type ComponentPropsWithRef, useId } from "react";
import { heldPress, useHeldThroughAnswer } from "./held-press";
import { type ButtonVariant, buttonClassName } from "./recipes";

export type { ButtonVariant } from "./recipes";

type IconOnlyProps =
  | { iconOnly?: false }
  | ({ iconOnly: true } & ({ "aria-label": string } | { "aria-labelledby": string }));

export type ButtonProps = ComponentPropsWithRef<"button"> &
  IconOnlyProps & {
    variant?: ButtonVariant;
    pending?: boolean;
    refused?: string | boolean;
    held?: string | boolean;
    onPress?: () => void;
  };

/** A native button whose pending, refused and held states retain its label and Tab stop. */
export function Button({
  children,
  className,
  variant = "secondary",
  iconOnly,
  pending = false,
  refused = false,
  held = false,
  onPress,
  onClick,
  type = "button",
  "aria-describedby": describedBy,
  ...props
}: ButtonProps) {
  const reasonId = useId();
  const pendingHold = useHeldThroughAnswer(pending);
  const isHeld =
    pendingHold ||
    refused === true ||
    typeof refused === "string" ||
    held === true ||
    typeof held === "string";
  const reason =
    typeof refused === "string" ? refused : typeof held === "string" ? held : undefined;
  const press = heldPress(isHeld, () => onPress?.());
  return (
    <>
      <button
        {...props}
        type={type}
        className={buttonClassName({ variant, iconOnly, className })}
        aria-busy={pending ? true : props["aria-busy"]}
        aria-disabled={press["aria-disabled"] ?? props["aria-disabled"]}
        aria-describedby={
          [describedBy, reason ? reasonId : undefined].filter(Boolean).join(" ") || undefined
        }
        onClick={(event) => {
          if (isHeld) {
            event.preventDefault();
            return;
          }
          onClick?.(event);
          if (!event.defaultPrevented) press.onClick();
        }}
      >
        {children}
      </button>
      {reason && (
        <span id={reasonId} className="sr-only" role="status">
          {reason}
        </span>
      )}
    </>
  );
}
