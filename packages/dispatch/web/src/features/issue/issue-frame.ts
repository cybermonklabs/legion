import type { Artifact, IssueDetails, UserIssueState } from "@legion/contracts";
import type { ComponentType, ReactNode } from "react";
import type { DecisionEntry } from "../../api/types";
import type { DashboardPage } from "../dashboard/WaitingList";
import type { IssueRoute, IssueTab } from "../refs/page-routes";
import type { DecisionPartRules } from "./decision-parts";
import type { IssueTabRowProps } from "./issue-tab-list";

export type { DecisionChangeBy, DecisionPartRules } from "./decision-parts";

export interface DecisionsPartsWords {
  readonly agents: (count: number) => string;
  readonly open_questions: string;
  readonly others: string;
  readonly review: string;
  readonly yours: string;
}

export interface DecisionBesideProps {
  readonly children: ReactNode;
  readonly entry: DecisionEntry;
}

export interface DecisionsParts {
  readonly Beside: ComponentType<DecisionBesideProps>;
  readonly ready: boolean;
  readonly rules: DecisionPartRules;
  readonly words: DecisionsPartsWords;
}

export interface DecisionsPartsSourceProps {
  readonly children: (parts: DecisionsParts) => ReactNode;
  readonly issueKey: string;
}

export interface IssueHead {
  readonly issue: IssueDetails;
  readonly spec: Artifact;
  readonly specVersion: number | undefined;
  readonly state: UserIssueState;
}

export interface IssueOverPanelsProps {
  readonly activeTab: IssueTab;
  readonly issue: IssueDetails;
}

export interface IssueFrameProps {
  /** The box beside the tabs and panels; null until the page has drawn it. */
  readonly beside: HTMLElement | null;
  /** Absent while the page draws no issue: a load, a failed read or a not-found page. */
  readonly head: IssueHead | undefined;
  /** The box over the tabs; null until the page has drawn it. */
  readonly over: HTMLElement | null;
  readonly route: IssueRoute;
}

/**
 * What the one issue page draws round its tabs and panels. `Frame` draws into the two boxes the
 * page gives it, and holds no panel, so a change of frame leaves the panels mounted.
 */
export interface IssuePageFrame {
  readonly Decisions?: ComponentType<DecisionsPartsSourceProps>;
  readonly Frame: ComponentType<IssueFrameProps>;
  /** What stands between the tabs and the panels. */
  readonly OverPanels?: ComponentType<IssueOverPanelsProps>;
  readonly TabRow: ComponentType<IssueTabRowProps>;
  readonly body?: {
    readonly attributes: Readonly<Record<string, string>>;
    readonly className: string;
  };
  /** The tab row offers the list of the conversation as a sheet where the window is narrow. */
  readonly contentsInSheet?: boolean;
  readonly dashboard: DashboardPage;
  readonly detailsHoldHistory?: boolean;
  readonly inset: string;
  /** What the page opens for an address, where that is not the route the address names. */
  readonly opened?: (
    route: IssueRoute,
    address: { readonly hash: string; readonly search: string }
  ) => IssueRoute;
  readonly root?: Readonly<Record<string, string>>;
  readonly threadsInset?: string;
}
