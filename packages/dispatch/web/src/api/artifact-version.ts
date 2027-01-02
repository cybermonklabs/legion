import type { ArtifactText, ArtifactVersionContent, Version } from "@legion/contracts";
import type { ShownArtifact } from "./read-shapes";

export function versionCountOf(artifact: ShownArtifact): number | undefined {
  return "version_count" in artifact ? artifact.version_count : undefined;
}

export function versionsNewestFirst(versions: readonly Version[] | null): Version[] {
  return [...(versions ?? [])].sort((left, right) => right.number - left.number);
}

export function isText<Content extends ArtifactText | ArtifactVersionContent>(
  content: Content | undefined
): content is Extract<Content, { markdown: string }> {
  return content !== undefined && "markdown" in content;
}

export interface ComparedRead {
  readonly data: ArtifactText | ArtifactVersionContent | undefined;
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
