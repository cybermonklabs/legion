import { type ButtonActionValue, PlaceActions } from "./places";

export interface EmptyValue {
  readonly label: string;
  readonly message: string;
  readonly action?: ButtonActionValue;
}

export interface EmptyStateProps extends EmptyValue {
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly tabIndex?: -1;
  readonly elementTiming?: string;
}

export function EmptyState({
  action,
  elementTiming,
  label,
  marks,
  message,
  tabIndex,
}: EmptyStateProps) {
  const focusRing =
    tabIndex === undefined ? "" : " outline-none focus-visible:ring-2 focus-visible:ring-focus";
  return (
    <section
      {...marks}
      aria-label={label}
      className={`rounded-xl border border-dashed border-border-strong bg-surface-hover px-4 py-6 text-center text-sm text-empty-state${focusRing}`}
      tabIndex={tabIndex}
    >
      <p {...{ elementtiming: elementTiming }}>{message}</p>
      {action === undefined ? null : (
        <div className="mt-3">
          <PlaceActions actions={[action]} />
        </div>
      )}
    </section>
  );
}
