import { Skeleton } from "@legion/design/ui";
import type { ReactNode } from "react";

import { borderDefault, card } from "../theme/shell-classes";

export function LoadingSkeleton({ label }: { label: string }): ReactNode {
  return (
    <div
      aria-busy="true"
      aria-label={label}
      className={`space-y-3 rounded-lg border p-4 ${card} ${borderDefault}`}
      role="status"
    >
      <Skeleton />
      <Skeleton />
      <Skeleton className="w-2/3" />
    </div>
  );
}
