import { queryOptions, useQuery } from "@tanstack/react-query";

import { api } from "./client";
import { type PageRead, usePageRead } from "./page-error";
import type { ArtifactVersionContent, ArtifactVersionText } from "./types";

export function isText(
  content: ArtifactVersionContent | undefined
): content is ArtifactVersionText {
  return content !== undefined && "markdown" in content;
}

function versionTextQuery(artifactId: string, version: number) {
  return queryOptions({
    queryFn: async (): Promise<ArtifactVersionText> => {
      const content = await api.getArtifactVersion(artifactId, version);
      if (!isText(content)) throw new TypeError("The version was answered with no text.");
      return content;
    },
    queryKey: ["artifact", artifactId, "version", version],
  });
}

export type VersionTextRead = PageRead & { readonly data: ArtifactVersionText | undefined };

/**
 * The text of one version of a document, and how its last read ended. An answer that is not text,
 * such as a proxy's page or a stored file's bytes, is no answer to this read.
 */
export function useVersionText(
  artifactId: string,
  version: number | undefined,
  { enabled = true }: { readonly enabled?: boolean } = {}
): VersionTextRead {
  const options = versionTextQuery(artifactId, version ?? 0);
  const query = useQuery({ ...options, enabled: enabled && version !== undefined });
  return { ...usePageRead(options.queryKey, query), data: query.data };
}

export function comparedTexts(
  before: Pick<VersionTextRead, "data" | "replaced">,
  after: Pick<VersionTextRead, "data" | "replaced">
): { before: string; after: string } | "failed" | "loading" {
  if (before.replaced || after.replaced) return "failed";
  if (before.data === undefined || after.data === undefined) return "loading";
  return { after: after.data.markdown, before: before.data.markdown };
}
