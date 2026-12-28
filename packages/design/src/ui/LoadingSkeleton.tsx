import type { ReactNode } from "react";

export function LoadingSkeleton({ label }: { label: string }): ReactNode {
  return (
    <div
      aria-busy="true"
      aria-label={label}
      className="space-y-3 rounded-xl border border-border bg-surface p-4"
      role="status"
    >
      <div aria-hidden="true" className="h-4 animate-pulse rounded bg-surface-muted" />
      <div aria-hidden="true" className="h-4 animate-pulse rounded bg-surface-muted" />
      <div aria-hidden="true" className="h-4 w-2/3 animate-pulse rounded bg-surface-muted" />
    </div>
  );
}
