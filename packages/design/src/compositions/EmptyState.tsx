import type { ReactNode } from "react";

export interface EmptyStateProps {
  readonly children?: ReactNode;
  readonly elementTiming?: string | undefined;
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly message: string;
  readonly tabIndex?: -1;
}

export function EmptyState({
  children,
  elementTiming,
  label,
  marks,
  message,
  tabIndex,
}: EmptyStateProps) {
  const focusRing =
    tabIndex === undefined ? "" : "outline-none focus-visible:ring-2 focus-visible:ring-focus";
  return (
    <section
      {...marks}
      aria-label={label}
      className={`rounded-lg border border-dashed border-border-strong bg-surface-hover px-4 py-6 text-center text-sm text-empty-state ${focusRing}`}
      tabIndex={tabIndex}
    >
      <p {...{ elementtiming: elementTiming }}>{message}</p>
      {children === undefined ? null : <div className="mt-3">{children}</div>}
    </section>
  );
}
