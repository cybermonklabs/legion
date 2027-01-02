import type { ReactNode } from "react";
import { QueryError } from "../../components/QueryError";
import type { ChildPlansRead } from "./plan-steps";
import { CHILD_PLANS_UNREADABLE } from "./words";

export function ChildPlansLine({ read }: { readonly read: ChildPlansRead }): ReactNode {
  if (!read.failed) return null;
  return (
    <div className="mb-3" data-plan-unreadable="children">
      <QueryError
        failure={read.errorUpdateCount}
        message={CHILD_PLANS_UNREADABLE}
        onRetry={read.retry}
        retrying={read.fetching}
      />
    </div>
  );
}
