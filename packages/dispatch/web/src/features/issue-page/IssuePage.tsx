import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { issueMilestonesQuery } from "../../api/queries";
import { IssuePage as TodaysIssuePage } from "../issue/IssuePage";
import { parseIssuePath } from "../refs/page-routes";
import { useIssuePageChoice } from "./choice";
import { FollowingReaderActsProvider } from "./reader-acts";

const IssueOutlinePage = lazy(() =>
  import("./IssueOutlinePage").then((module) => ({ default: module.IssueOutlinePage }))
);

export function IssuePage(): ReactNode {
  const [choice] = useIssuePageChoice();
  const { pathname, search } = useLocation();
  const issue = parseIssuePath(pathname, search);
  useQuery({ ...issueMilestonesQuery(issue?.key), notifyOnChangeProps: [] });
  return (
    <FollowingReaderActsProvider choice={choice}>
      {choice === "outline" ? <IssueOutlinePage /> : <TodaysIssuePage />}
    </FollowingReaderActsProvider>
  );
}
