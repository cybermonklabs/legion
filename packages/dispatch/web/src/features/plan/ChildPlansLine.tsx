import type { ReactNode } from "react";
import { QueryError } from "../../components/QueryError";
import { STATE_LINES } from "../issue-page/page-words";
import type { ChildPlansRead } from "./plan-steps";

export function ChildPlansLine({ read }: { readonly read: ChildPlansRead }): ReactNode {
  if (!read.failed) return null;
  return (
    <div className="mb-3" data-plan-unreadable="children">
      <QueryError
        failure={read.errorUpdateCount}
        message={STATE_LINES.child_plans_unreadable}
        onRetry={read.retry}
        retrying={read.fetching}
      />
    </div>
  );
}
