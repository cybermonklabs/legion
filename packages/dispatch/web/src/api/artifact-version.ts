import type { ArtifactVersionText, Version } from "./types";

export function isText(
  content: ArtifactVersionText | Version | undefined
): content is ArtifactVersionText {
  return content !== undefined && "markdown" in content;
}

export interface ComparedRead {
  readonly data: ArtifactVersionText | Version | undefined;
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
