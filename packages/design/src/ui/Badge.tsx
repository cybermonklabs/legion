import { PART_LINE } from "./list-row";

export function Badge({ children }: { readonly children: string }) {
  return (
    <span
      className={`inline-flex h-5 shrink-0 items-center whitespace-nowrap rounded-full px-2 text-xs text-text-muted ${PART_LINE}`}
    >
      {children}
    </span>
  );
}
