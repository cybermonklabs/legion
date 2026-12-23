/** The sheet's label form: a full radius at the meta type. */
export function Badge({ children }: { readonly children: string }) {
  return (
    <span className="inline-flex h-5 shrink-0 items-center whitespace-nowrap rounded-full border border-border px-2 text-xs text-text-muted">
      {children}
    </span>
  );
}
