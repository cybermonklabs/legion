import type { Artifact, IssueCollaboratorAgent, IssueCollaboratorLegion } from "@legion/contracts";
import type {
  ArtifactV2,
  CheckV2,
  IssueChecksV2,
  SignedInUserV2,
} from "@legion/contracts/dispatch-api-v2";

export type DispatchUser = Pick<SignedInUserV2, "login">;

export type ShownArtifact = Artifact | ArtifactV2;

export type IssueChecks = Pick<IssueChecksV2, "issue" | "verification_artifact_id"> & {
  readonly checks: readonly CheckV2[];
};

export interface ProjectDefaultAssignee {
  readonly assignee: string;
  readonly project: string;
}

export type IssueCollaboratorLegionAgent = IssueCollaboratorAgent & {
  readonly legion: IssueCollaboratorLegion;
};
