import type { Artifact, ArtifactText, ArtifactVersionContent, Version } from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";

/** What a document's row tells of its versions: the list, or the newest one's facts and a count. */
export type DocumentVersions = Partial<
  Pick<Artifact, "versions"> &
    Pick<
      ArtifactV2,
      "latest_version" | "latest_version_at" | "latest_version_size" | "version_count"
    >
>;

interface NewestVersion {
  readonly created_at?: string | undefined;
  readonly number: number;
  readonly size?: number | undefined;
}

export function versionsNewestFirst(versions: readonly Version[] | null): Version[] {
  return [...(versions ?? [])].sort((left, right) => right.number - left.number);
}

export function newestVersion(document: DocumentVersions | undefined): NewestVersion | undefined {
  if (document?.latest_version == null) {
    return versionsNewestFirst(document?.versions ?? null)[0];
  }
  return {
    created_at: document.latest_version_at ?? undefined,
    number: document.latest_version,
    size: document.latest_version_size ?? undefined,
  };
}

export function versionCount({ version_count, versions }: DocumentVersions): number {
  return version_count ?? versions?.length ?? 0;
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
