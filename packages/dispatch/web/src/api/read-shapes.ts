import type {
  Artifact,Artifact, 
  CommentWithTrees,
  IssueCollaboratorAgent,IssueCollaboratorAgent, 
  IssueCollaboratorLegion,IssueCollaboratorLegion 
} from "@legion/contracts";
import type { ArtifactV2, 
  ArtifactV2,
  CheckV2,
  IssueChecksV2,SignedInUserV2, 
  SignedInUserV2,} from "@legion/contracts/dispatch-api-v2";

export type DispatchUser = Pick<SignedInUserV2, "login">;

export type ShownArtifact = Artifact | ArtifactV2;

/** A post of an agent's conversation, which the routes of either API version answer. */
export type AgentComment = CommentWithTrees & { send_request_key?: string };

export type AgentCommentRow = AgentComment & {
  replies: AgentComment[] | null;
  unread: boolean;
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
