import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";

import { issueQuery } from "../../api/queries";
import { useKeptElement } from "../../components/useKeptElement";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import type { IssueFrameProps, PageFrame } from "../issue/issue-frame";
import { OnePageVerification } from "../issue/OnePageVerification";
import { openedOnNewPage } from "../refs/page-routes";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { DecisionsPartsPanel } from "./DecisionsPartsPanel";
import { DrawerDock } from "./DrawerDock";
import { LIST_MORE_WORDS } from "./details-leaves";
import { useDrawerPage } from "./drawer-page";
import { PAGE_INSET } from "./frame-places";
import { ChildrenSection } from "./IssueChildrenSection";
import { IssuePageFrame } from "./IssuePageFrame";
import { useIssuePageDrawn } from "./issue-page-drawn";
import { NewIssueTabs } from "./NewIssueTabs";
import { DetailsSlot } from "./slots/details";
import { HeaderSlot } from "./slots/header";
import { TreeCheckLanding } from "./TreeCheckLanding";
import { IssueWritesProvider } from "./useIssueHeaderWrites";

export { PAGE_WORDS } from "./NoTooltips";

function NewIssueFrame({ beside, head, over, route }: IssueFrameProps): ReactNode {
  useIssuePageDrawn();
  useSelectionBarKeys("issue");
  // The panels see the issue's documents alone; Details lists its files too.
  const whole = useQuery(issueQuery(route.key, true)).data;
  const issue = head === undefined ? undefined : (whole ?? head.issue);
  const [dock, holdDock] = useKeptElement();
  useDrawerPage(issue, dock);
  return (
    <>
      {/* The dock is there before the issue is, so the body has its width from the first draw. */}
      {beside === null ? null : createPortal(<DrawerDock onDock={holdDock} />, beside)}
      {issue === undefined || over === null ? null : (
        <IssueWritesProvider issue={issue}>
          {createPortal(<HeaderSlot issue={issue} route={route} />, over)}
          <DetailsSlot issue={issue} route={route} />
        </IssueWritesProvider>
      )}
    </>
  );
}

export const NEW_FRAME: PageFrame = {
  Decisions: DecisionsPartsPanel,
  Frame: NewIssueFrame,
  Loading: IssuePageFrame,
  OverPanels: ChildrenSection,
  TabRow: NewIssueTabs,
  Verification: OnePageVerification,
  VerificationTree: TreeCheckLanding,
  body: {
    attributes: { [DOCUMENT_SCROLL_ATTRIBUTE]: "" },
    // biome-ignore lint/plugin: the end room the shell gives every other page
    className: "pb-32 xl:pb-6",
  },
  contentsInSheet: true,
  dashboard: "new",
  detailsHoldHistory: true,
  inset: PAGE_INSET,
  moreWords: LIST_MORE_WORDS,
  opened: openedOnNewPage,
  planChart: true,
  root: { "data-issue-page": "" },
  threadsInset: "max-[761px]:px-2",
};
