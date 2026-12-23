/** A key, as a shortcut names it. */
export function Kbd({ children }: { readonly children: string }) {
  return (
    <kbd className="inline-flex h-4 min-w-4 shrink-0 items-center justify-center rounded-xs border border-border px-1 font-sans text-xs text-text-muted">
      {children}
    </kbd>
  );
}
