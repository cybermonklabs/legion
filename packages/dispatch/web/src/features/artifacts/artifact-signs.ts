import type { Artifact } from "../../api/types";

export function artifactSign(kind: Artifact["kind"]) {
  return kind === "doc" ? "document" : kind === "image" ? "image" : "file";
}
