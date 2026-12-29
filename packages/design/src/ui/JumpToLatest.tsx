import type { ComponentPropsWithRef } from "react";

export type JumpToLatestProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "disabled" | "style" | "title" | "type"
> & { readonly newCount: number };

export function JumpToLatest({ className, newCount, ...props }: JumpToLatestProps) {
  return (
    <button
      {...props}
      className={`min-h-11 cursor-pointer select-none rounded-full bg-primary px-4 text-sm font-semibold whitespace-nowrap text-on-primary shadow-lg hover:bg-primary-hover ${className ?? ""}`}
      data-design-focus=""
      type="button"
    >
      Jump to latest{newCount === 0 ? "" : ` · ${newCount} new`}
    </button>
  );
}
