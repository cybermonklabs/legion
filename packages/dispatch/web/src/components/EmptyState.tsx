import type { ReactNode } from "react";

import {
  borderStrong,
  focusVisibleRing,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
} from "../theme/shell-classes";

export function EmptyState({
  action,
  elementTiming,
  label,
  marks,
  message,
  tabIndex,
}: {
  action?: ReactNode;
  elementTiming?: string;
  label: string;
  marks?: Readonly<Record<`data-${string}`, string>>;
  message: string;
  tabIndex?: -1;
}): ReactNode {
  const focusRing =
    tabIndex === undefined ? "" : ` outline-none focus-visible:ring-2 ${focusVisibleRing}`;
  return (
    <section
      {...marks}
      aria-label={label}
      className={`rounded-xl border border-dashed px-4 py-6 text-center text-sm ${borderStrong} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}${focusRing}`}
      tabIndex={tabIndex}
    >
      <p {...{ elementtiming: elementTiming }}>{message}</p>
      {action === undefined ? null : <div className="mt-3">{action}</div>}
    </section>
  );
}
