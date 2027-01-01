import { PART_LINE } from "./list-row";

export function Kbd({ children }: { readonly children: string }) {
  return (
    <kbd
      className={`inline-flex h-4 min-w-4 shrink-0 items-center justify-center rounded-xs px-1 font-sans text-xs text-text-muted ${PART_LINE}`}
    >
      {children}
    </kbd>
  );
}
