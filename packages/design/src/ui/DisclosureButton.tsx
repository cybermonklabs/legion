import type { ComponentPropsWithRef } from "react";
import { heldEnter } from "./held-enter";

export type DisclosureButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "aria-expanded" | "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly children: string;
  readonly open: boolean;
};

export function DisclosureButton({ children, onKeyDown, open, ...props }: DisclosureButtonProps) {
  return (
    <button
      {...props}
      aria-expanded={open}
      className="group inline-flex min-h-11 shrink-0 cursor-pointer select-none items-center gap-2 text-sm text-empty-state"
      data-design-focus=""
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (heldEnter(event)) event.preventDefault();
      }}
      type="button"
    >
      <svg
        aria-hidden="true"
        className={`size-2.5 shrink-0 text-text-disabled group-hover:text-text-muted ${open ? "rotate-90" : ""}`}
        fill="currentColor"
        viewBox="0 0 10 10"
      >
        <path d="M2 1l6 4-6 4z" />
      </svg>
      {children}
    </button>
  );
}
