import { lazy, type ReactNode } from "react";

import { IssuePage as TodaysIssuePage } from "../issue/IssuePage";
import { useIssuePageChoice } from "./choice";
import { FollowingReaderActsProvider } from "./reader-acts";

const IssueOutlinePage = lazy(() =>
  import("./IssueOutlinePage").then((module) => ({ default: module.IssueOutlinePage }))
);

export function IssuePage(): ReactNode {
  const [choice] = useIssuePageChoice();
  return (
    <FollowingReaderActsProvider choice={choice}>
      {choice === "outline" ? <IssueOutlinePage /> : <TodaysIssuePage />}
    </FollowingReaderActsProvider>
  );
}
