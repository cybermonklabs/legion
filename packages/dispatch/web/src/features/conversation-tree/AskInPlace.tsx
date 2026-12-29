import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueAsksQuery } from "../../api/queries";
import { DashboardAskBody } from "../dashboard/DashboardAskBody";

export function AskInPlace({
  askId,
  issueKey,
}: {
  readonly askId: string;
  readonly issueKey: string;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey));
  const ask = asks.data?.find((row) => row.id === askId);
  if (ask === undefined) return null;
  return (
    <div className="pt-2" data-tree-answering={askId}>
      <DashboardAskBody ask={ask} />
    </div>
  );
}
