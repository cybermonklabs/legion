import type { ComponentType, ReactNode, RefObject } from "react";

import type { Artifact, IssueDetails, UserIssueState } from "../../api/types";
import type { DashboardPage } from "../dashboard/WaitingList";
import type { IssueRoute } from "../refs/page-routes";

export interface IssueHead {
  readonly issue: IssueDetails;
  readonly spec: Artifact;
  readonly specVersion: number | undefined;
  readonly state: UserIssueState;
}

export interface IssueFrameProps {
  readonly children: ReactNode;
  /** Absent while the page draws no issue: a load, a failed read or a not-found page. */
  readonly head?: IssueHead;
  /** The box round the head and the panels: each tab's scroll place is kept in what scrolls it. */
  readonly page: RefObject<HTMLElement | null>;
  readonly route: IssueRoute;
}

/** What stands round the tabs and panels of the one issue page. */
export interface IssuePageFrame {
  readonly Frame: ComponentType<IssueFrameProps>;
  readonly dashboard: DashboardPage;
}
