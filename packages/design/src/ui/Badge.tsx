export function Badge({ children }: { readonly children: string }) {
  return (
    <span className="inline-flex h-5 shrink-0 items-center whitespace-nowrap rounded-full border border-border group-hover/option:border-border-strong group-data-[active]/option:border-border-strong px-2 text-xs text-text-muted">
      {children}
    </span>
  );
}
