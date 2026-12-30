import type { ComponentPropsWithRef } from "react";
import { CONTROL_TARGET } from "./control-size";
import { heldEnter } from "./held-enter";
import { Icon } from "./Icon";
import type { IconName } from "./icons";

export type ToggleIconButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  | "aria-disabled"
  | "aria-label"
  | "aria-labelledby"
  | "aria-pressed"
  | "children"
  | "className"
  | "disabled"
  | "style"
  | "type"
> & {
  readonly "aria-disabled"?: boolean;
  readonly label: string;
  readonly icon: IconName;
  readonly pressed: boolean;
  readonly quiet?: boolean;
};

export function ToggleIconButton({
  "aria-disabled": held,
  label,
  icon,
  onClick,
  onKeyDown,
  pressed,
  quiet = false,
  ...props
}: ToggleIconButtonProps) {
  const resting = quiet ? "text-ink-muted hover:text-text-muted" : "text-text-muted";
  return (
    <button
      {...props}
      aria-disabled={held}
      aria-label={label}
      className={`${CONTROL_TARGET} flex min-h-11 min-w-11 shrink-0 cursor-pointer items-center justify-center rounded-lg aria-disabled:cursor-not-allowed aria-disabled:opacity-50 ${quiet ? "" : "md:min-h-8 md:min-w-8"} ${pressed ? "bg-primary text-on-primary not-aria-disabled:hover:bg-primary-hover" : resting}`}
      data-design-focus=""
      onClick={held ? undefined : onClick}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (heldEnter(event)) event.preventDefault();
      }}
      type="button"
    >
      <Icon filled={pressed} name={icon} />
    </button>
  );
}
