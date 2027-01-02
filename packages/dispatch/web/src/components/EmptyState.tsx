import type { ReactNode } from "react";

import {
  borderStrong,
  focusVisibleRing,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
} from "../theme/shell-classes";

export function EmptyState({
  children,
  elementTiming,
  label,
  marks,
  message,
  tabIndex,
}: {
  children?: ReactNode;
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
      className={`rounded-lg border border-dashed px-4 py-6 text-center text-sm ${borderStrong} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}${focusRing}`}
      tabIndex={tabIndex}
    >
      <p {...{ elementtiming: elementTiming }}>{message}</p>
      {children === undefined ? null : <div className="mt-3">{children}</div>}
    </section>
  );
}
