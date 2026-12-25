import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { linkHoverText, linkText, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { timeTitle } from "../refs/Timestamp";
import type { RankExplanation, RankStackLoan } from "./issues-across-rank";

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

/** Shows the delivery rank source followed by any stack loans. */
export function InheritedRank({
  entry,
  loans = [],
}: {
  entry?: RankExplanation | undefined;
  loans?: readonly RankStackLoan[] | undefined;
}): ReactNode {
  const source = entry?.inherits ? entry.rank_source : undefined;
  const ownRank = entry?.inherits === false;
  if (!source && !ownRank && loans.length === 0) return null;
  return (
    <div className={`mt-1 space-y-1 text-xs wrap-anywhere ${textSecondaryOnCanvas}`}>
      {source && entry ? (
        <p>
          Ranked by <IssueRankLink issue={source} />
          {entry.rank_chain.length > 1
            ? ` via ${entry.rank_chain
                .slice(0, -1)
                .map(({ blocked_by }) => blocked_by)
                .join(" → ")}`
            : null}
        </p>
      ) : ownRank ? (
        <p>Own delivery rank</p>
      ) : null}
      {loans.map(({ lender, pass_at, pull_request, stack }) => (
        <p key={`${pull_request.repository}#${pull_request.number}`}>
          Stack rank from <IssueRankLink issue={lender} /> · {stack.repository}#{stack.number} (
          {stack.trunk}) · <time dateTime={pass_at}>{timeTitle(new Date(pass_at))}</time>
        </p>
      ))}
    </div>
  );
}
