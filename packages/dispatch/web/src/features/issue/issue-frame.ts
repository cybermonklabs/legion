import type { Artifact, DecisionEntry, IssueDetails, UserIssueState } from "@legion/contracts";
import type { ComponentType, ReactNode } from "react";
import type { ListMoreValue } from "../../components/ShowMore";
import type { DashboardPage } from "../dashboard/WaitingList";
import type { IssueRoute, IssueTab } from "../refs/page-routes";
import type { VerificationTab } from "../verification/VerificationTab";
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
  readonly beside: HTMLElement | null;
  readonly head: IssueHead | undefined;
  readonly over: HTMLElement | null;
  readonly route: IssueRoute;
}

export interface VerificationTreeProps {
  readonly active: boolean;
  readonly children: ReactNode;
}

export interface IssueLoadingProps {
  readonly contents: boolean;
  readonly part?: "body" | "head";
}

export interface PageFrame {
  readonly Decisions?: ComponentType<DecisionsPartsSourceProps>;
  readonly Frame: ComponentType<IssueFrameProps>;
  readonly Loading?: ComponentType<IssueLoadingProps>;
  readonly OverPanels?: ComponentType<IssueOverPanelsProps>;
  readonly TabRow: ComponentType<IssueTabRowProps>;
  readonly Verification?: typeof VerificationTab;
  readonly VerificationTree?: ComponentType<VerificationTreeProps>;
  readonly body?: {
    readonly attributes: Readonly<Record<string, string>>;
    readonly className: string;
  };
  readonly contentsInSheet?: boolean;
  readonly dashboard: DashboardPage;
  readonly detailsHoldHistory?: boolean;
  readonly inset: string;
  readonly moreWords?: ListMoreValue["words"];
  readonly opened?: (
    route: IssueRoute,
    address: { readonly hash: string; readonly search: string }
  ) => IssueRoute;
  readonly planChart?: boolean;
  readonly root?: Readonly<Record<string, string>>;
  readonly threadsInset?: string;
}
