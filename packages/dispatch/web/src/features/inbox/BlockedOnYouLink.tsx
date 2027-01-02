import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";

export function BlockedOnYou({
  className,
  count,
}: {
  className?: string;
  count: number | undefined;
}): ReactNode {
  if (count === undefined || count === 0) return null;
  return (
    <Link
      className={`${className ?? ""} inline-flex min-h-11 items-center rounded-full px-3 text-xs font-medium md:min-h-9 md:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface} ${textSecondaryHoverToPrimary}`}
      to="/"
    >
      {DISPATCH_NAMES.asks_waiting_on_you} · {count}
    </Link>
  );
}
