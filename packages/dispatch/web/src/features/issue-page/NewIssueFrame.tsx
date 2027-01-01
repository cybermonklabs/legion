import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";

import { issueQuery } from "../../api/queries";
import { useKeptElement } from "../../components/useKeptElement";
import type { IssueFrameProps } from "../issue/issue-frame";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { DrawerDock } from "./DrawerDock";
import { useDrawerPage } from "./drawer-page";
import { useIssuePageDrawn } from "./issue-page-drawn";
import { DetailsSlot } from "./slots/details";
import { HeaderSlot } from "./slots/header";
import { TabsHoldHistoryProvider } from "./tabs-hold-history";
import { IssueWritesProvider } from "./useIssueHeaderWrites";

export { ChildrenSection } from "./IssueChildrenSection";
export { NewIssueTabs } from "./NewIssueTabs";
export { PAGE_WORDS } from "./NoTooltips";

export default function NewIssueFrame({ beside, head, over, route }: IssueFrameProps): ReactNode {
  useIssuePageDrawn();
  useSelectionBarKeys("issue");
  // The page reads the issue with its documents alone; Details lists its files too.
  const whole = useQuery(issueQuery(route.key, true)).data;
  const issue = head === undefined ? undefined : (whole ?? head.issue);
  const [dock, holdDock] = useKeptElement();
  useDrawerPage(issue, dock);
  return (
    <>
      {/* The dock is there before the issue is, so the body has its width from the first draw. */}
      {beside === null ? null : createPortal(<DrawerDock onDock={holdDock} />, beside)}
      {issue === undefined || over === null ? null : (
        <TabsHoldHistoryProvider value>
          <IssueWritesProvider issue={issue}>
            {createPortal(<HeaderSlot issue={issue} route={route} />, over)}
            <DetailsSlot issue={issue} route={route} />
          </IssueWritesProvider>
        </TabsHoldHistoryProvider>
      )}
    </>
  );
}
