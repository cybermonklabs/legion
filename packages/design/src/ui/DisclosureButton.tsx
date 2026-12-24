import type { ComponentPropsWithRef } from "react";

export type DisclosureButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "aria-expanded" | "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly children: string;
  /** Whether the content the button shows and hides is open. */
  readonly open: boolean;
};

/** A button that shows and hides content drawn apart from it, such as rows further down a table,
 *  with a triangle before its label that turns down while the content is open. Use Collapsible
 *  where the content follows the button. */
export function DisclosureButton({ children, open, ...props }: DisclosureButtonProps) {
  return (
    <button
      {...props}
      aria-expanded={open}
      className="group inline-flex min-h-11 shrink-0 cursor-pointer select-none items-center gap-2 text-sm text-empty-state"
      data-design-focus=""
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
