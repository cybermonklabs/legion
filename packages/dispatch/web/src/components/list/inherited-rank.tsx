import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { DeliveryRankPage } from "../../features/issues-across/issues-across-rank";
import { buildIssuePath } from "../../features/refs/page-routes";
import { linkHoverText, linkText, textSecondaryOnCanvas } from "../../theme/shell-classes";

export type RankExplanation = DeliveryRankPage["order"][number];
export type RankStackLoan = DeliveryRankPage["stack_lending"][number];

function IssueRankLink({ issue }: { issue: string }) {
  return (
    <Link
      className={`${linkText} ${linkHoverText}`}
      to={buildIssuePath({ key: issue, kind: "issue" })}
    >
      {issue}
    </Link>
  );
}

export function InheritedRank({
  entry,
  loans,
}: {
  entry: RankExplanation | undefined;
  loans: readonly RankStackLoan[];
}): ReactNode {
  if (entry === undefined && loans.length === 0) return null;
  return (
    <div
      className={`mt-1 space-y-1 text-xs ${textSecondaryOnCanvas}`}
      data-list-part="inherited-rank"
    >
      {entry?.inherits && entry.rank_source ? (
        <p>
          Ranked by <IssueRankLink issue={entry.rank_source} />
          {entry.rank_chain.length > 1
            ? ` via ${entry.rank_chain
                .slice(0, -1)
                .map((edge) => edge.blocked_by)
                .join(" → ")}`
            : null}
        </p>
      ) : entry === undefined ? null : (
        <p>Own delivery rank</p>
      )}
      {loans.map((loan) => (
        <p key={`${loan.pull_request.repository}#${loan.pull_request.number}`}>
          Stack rank from <IssueRankLink issue={loan.lender} /> · {loan.stack.repository}#
          {loan.stack.number} ({loan.stack.trunk}) ·{" "}
          <time dateTime={loan.pass_at}>{new Date(loan.pass_at).toLocaleString()}</time>
        </p>
      ))}
    </div>
  );
}
