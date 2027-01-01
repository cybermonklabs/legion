import type { IssueCollaboratorAgent, IssueCollaboratorLegion } from "@legion/contracts";
import type { SignedInUserV2 } from "@legion/contracts/dispatch-api-v2";

export type DispatchUser = Pick<SignedInUserV2, "login">;

export interface ProjectDefaultAssignee {
  readonly assignee: string;
  readonly project: string;
}

export type IssueCollaboratorLegionAgent = IssueCollaboratorAgent & {
  readonly legion: IssueCollaboratorLegion;
};
