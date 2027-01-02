import type { Artifact } from "@legion/contracts";
import type {
  ArtifactV2,
  CollaboratorV2,
  IssueCollaboratorLegion,
  IssueCollaboratorsV2,
  SignedInUserV2,
} from "@legion/contracts/dispatch-api-v2";

export type DispatchUser = Pick<SignedInUserV2, "login">;

export type ShownArtifact = Artifact | ArtifactV2;

export interface ProjectDefaultAssignee {
  readonly assignee: string;
  readonly project: string;
}

export interface CollaboratorList {
  readonly legion_registry: IssueCollaboratorsV2["legion_registry"];
  readonly rows: readonly CollaboratorV2[];
}

export type CollaboratorPerson = CollaboratorV2 & { readonly login: string };

export type CollaboratorAgent = CollaboratorV2 & { readonly session_id: string };

export type CollaboratorLegionAgent = CollaboratorAgent & {
  readonly legion: IssueCollaboratorLegion;
};
