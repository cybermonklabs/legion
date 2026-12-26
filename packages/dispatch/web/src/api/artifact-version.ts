import type { ArtifactVersionContent, ArtifactVersionText } from "./types";

export function artifactVersionKey(artifactId: string, version: number | undefined) {
  return ["artifact", artifactId, "version", version] as const;
}

export const RENDERED_DOCUMENT_VERSION = "data-rendered-document-version";

export function isText(
  content: ArtifactVersionContent | undefined
): content is ArtifactVersionText {
  return content !== undefined && "markdown" in content;
}

export interface ComparedRead {
  readonly data: ArtifactVersionContent | undefined;
  readonly isError: boolean;
  readonly isSuccess: boolean;
}

export function comparedTexts(
  before: ComparedRead,
  after: ComparedRead
): { before: string; after: string } | "failed" | "loading" {
  if (
    before.isError ||
    after.isError ||
    (before.isSuccess && !isText(before.data)) ||
    (after.isSuccess && !isText(after.data))
  ) {
    return "failed";
  }
  if (isText(before.data) && isText(after.data)) {
    return { after: after.data.markdown, before: before.data.markdown };
  }
  return "loading";
}
