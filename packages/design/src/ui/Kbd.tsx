export function Kbd({ children }: { readonly children: string }) {
  return (
    <kbd className="inline-flex h-4 min-w-4 shrink-0 items-center justify-center rounded-xs border border-border group-hover/option:border-border-strong group-data-[active]/option:border-border-strong px-1 font-sans text-xs text-text-muted">
      {children}
    </kbd>
  );
}
