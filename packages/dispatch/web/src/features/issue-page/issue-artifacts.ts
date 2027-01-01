import type { Artifact, IssueDetails } from "@legion/contracts";

export function artifactsBySlug(issue: IssueDetails): ReadonlyMap<string, Artifact> {
  return new Map((issue.artifacts ?? []).map((artifact) => [artifact.slug, artifact]));
}

export interface NodeDocument {
  readonly artifact: Artifact;
  readonly blockId: string;
}

export function documentOfNode(
  nodeId: string,
  bySlug: ReadonlyMap<string, Artifact>
): NodeDocument | undefined {
  const cut = nodeId.indexOf("#b-");
  if (cut === -1) return undefined;
  const artifact = bySlug.get(nodeId.slice(0, cut));
  return artifact === undefined ? undefined : { artifact, blockId: nodeId.slice(cut + 3) };
}
