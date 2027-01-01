import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueQuery } from "../../api/queries";
import type { IssueFrameProps } from "../issue/issue-frame";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { useDrawerPage } from "./drawer-page";
import { FocusedNodeProvider } from "./focused-node";
import { useIssuePageDrawn } from "./issue-page-drawn";
import { DetailsSlot } from "./slots/details";
import { HeaderSlot } from "./slots/header";
import { TabsHoldHistoryProvider } from "./tabs-hold-history";

const INSET = "px-3 min-[761px]:px-6";

export default function NewIssueFrame({ children, head, page, route }: IssueFrameProps): ReactNode {
  useIssuePageDrawn();
  useSelectionBarKeys("issue");
  // The page reads the issue with its documents alone; Details lists its files too.
  const whole = useQuery(issueQuery(route.key, true)).data;
  const issue = head === undefined ? undefined : (whole ?? head.issue);
  useDrawerPage(issue);
  const column = route.kind === "threads" ? "flex min-h-0 flex-1 flex-col" : "";
  // The head draws no box of its own, so its sticky line sticks within this one.
  return (
    <section className={column} data-issue-page="" ref={page}>
      {issue === undefined ? (
        <div className={`pt-2 ${INSET} ${column}`}>{children}</div>
      ) : (
        <FocusedNodeProvider>
          <HeaderSlot issue={issue} route={route} />
          <div className={`${INSET} ${column}`}>{children}</div>
          <TabsHoldHistoryProvider value>
            <DetailsSlot issue={issue} route={route} />
          </TabsHoldHistoryProvider>
        </FocusedNodeProvider>
      )}
    </section>
  );
}
