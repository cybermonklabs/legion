import { artifactAtAddress, primarySpec, roleDocument } from "../../api/issue-cache";
import type { Artifact, IssueDetails, ShownArtifact } from "../../api/types";
import {
  type IssueRoute,
  type IssueTab,
  isPrimaryDocumentArtifactRoute,
  issueTabForRoute,
} from "../refs/page-routes";

export type DocumentTab = Extract<IssueTab, "spec" | "verification" | "plan" | "artifacts">;

export interface IssueDocuments {
  activeTab: IssueTab;
  isPrimaryArtifactRoute: boolean;
  drawn: Record<Exclude<DocumentTab, "artifacts">, Artifact | undefined> & {
    artifacts: ShownArtifact | undefined;
  };
}

export function issueDocuments(
  route: IssueRoute,
  issue:
    | Pick<
        IssueDetails,
        "artifacts" | "primary_artifact_id" | "verification_artifact_id" | "plan_artifact_id"
      >
    | undefined,
  artifactAtRoute?: ShownArtifact
): IssueDocuments {
  const primaryArtifact = primarySpec(issue);
  const selectedArtifact =
    route.kind === "artifact"
      ? (artifactAtRoute ?? artifactAtAddress(issue?.artifacts, route.slug))
      : primaryArtifact;
  const isPrimaryArtifactRoute = isPrimaryDocumentArtifactRoute(route, selectedArtifact);
  return {
    activeTab: issueTabForRoute(route, selectedArtifact),
    isPrimaryArtifactRoute,
    drawn: {
      spec: primaryArtifact,
      verification: roleDocument(issue, "verification"),
      plan: roleDocument(issue, "plan"),
      artifacts:
        route.kind === "artifact" && !isPrimaryArtifactRoute ? selectedArtifact : undefined,
    },
  };
}
