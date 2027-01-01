import type { ComponentPropsWithRef } from "react";
import { BAR_FACE } from "./control-size";

export type SearchFieldProps = Omit<
  ComponentPropsWithRef<"input">,
  | "aria-disabled"
  | "aria-label"
  | "aria-labelledby"
  | "children"
  | "className"
  | "disabled"
  | "size"
  | "style"
  | "type"
> & {
  readonly "aria-disabled"?: never;
  readonly "aria-labelledby"?: never;
  readonly label: string;
  readonly beside?: boolean;
};

export function SearchField({ label, beside = false, ...props }: SearchFieldProps) {
  return (
    <input
      {...props}
      aria-label={label}
      className={`block min-w-0 rounded-lg border border-border-strong bg-surface-recessed text-sm text-ellipsis focus:border-focus ${BAR_FACE.comfortable} ${beside ? "flex-1" : "w-full"}`}
      data-design-focus=""
      type="search"
    />
  );
}
