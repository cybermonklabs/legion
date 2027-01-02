import type {
  Artifact,
  CommentWithTrees,
  IssueCollaboratorAgent,
  IssueCollaboratorLegion,
} from "@legion/contracts";
import type { ArtifactV2, MarkV2, SignedInUserV2 } from "@legion/contracts/dispatch-api-v2";

export type DispatchUser = Pick<SignedInUserV2, "login">;

export type ShownArtifact = Artifact | ArtifactV2;

export type UserIssueState = Required<
  Pick<MarkV2, "last_read_seq" | "pinned" | "pinned_items" | "seq">
>;

export type UserState = Readonly<Record<string, UserIssueState>>;

export type UserAgentState = Pick<
  MarkV2,
  "cleared_before" | "pinned_at" | "read_through" | "unread_replies"
>;

export type UserAgentStates = Readonly<Record<string, UserAgentState>>;

/** A post of an agent's conversation, which the routes of either API version answer. */
export type AgentComment = CommentWithTrees & { send_request_key?: string };

export type AgentCommentRow = AgentComment & {
  replies: AgentComment[] | null;
  unread: boolean;
};

export interface ProjectDefaultAssignee {
  readonly assignee: string;
  readonly project: string;
}

export type IssueCollaboratorLegionAgent = IssueCollaboratorAgent & {
  readonly legion: IssueCollaboratorLegion;
};
