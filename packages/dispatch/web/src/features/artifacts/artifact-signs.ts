import type { Artifact } from "@legion/contracts";

export function artifactSign(kind: Artifact["kind"]) {
  return kind === "doc" ? "document" : kind === "image" ? "image" : "file";
}
