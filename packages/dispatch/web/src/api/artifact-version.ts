import { isReadRefusal } from "./client";
import type { ArtifactVersionContent, ArtifactVersionText } from "./types";

export function isText(
  content: ArtifactVersionContent | undefined
): content is ArtifactVersionText {
  return content !== undefined && "markdown" in content;
}

export interface ComparedRead {
  readonly data: ArtifactVersionContent | undefined;
  readonly error: unknown;
  readonly isError: boolean;
}

function comparesNothing({ data, error, isError }: ComparedRead): boolean {
  if (data === undefined) return isError;
  return !isText(data) || (isError && isReadRefusal(error));
}

export function comparedTexts(
  before: ComparedRead,
  after: ComparedRead
): { before: string; after: string } | "failed" | "loading" {
  if (comparesNothing(before) || comparesNothing(after)) return "failed";
  if (isText(before.data) && isText(after.data)) {
    return { after: after.data.markdown, before: before.data.markdown };
  }
  return "loading";
}
