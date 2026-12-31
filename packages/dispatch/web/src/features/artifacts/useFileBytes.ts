import { queryOptions, skipToken, useQuery } from "@tanstack/react-query";

import { ApiError, api } from "../../api/client";
import { type PageRead, usePageRead } from "../../api/page-error";
import type { Artifact, ArtifactVersionContent, Version } from "../../api/types";
import { fileKind } from "./file-kind";
import { readFailed } from "./file-words";

type FileBytes = Extract<ArtifactVersionContent, { blob: Blob }>;

type BytesRead = "bytes" | "media";

const PLAYED = {
  gcTime: 0,
  structuralSharing: (previous: unknown, next: unknown) => previous ?? next,
};

function bytesReadOf(artifact: Artifact, version: Version): BytesRead {
  const kind = fileKind(artifact, version);
  return kind === "audio" || kind === "video" ? "media" : "bytes";
}

function fileBytesQuery(
  artifactId: string | undefined,
  version: number | undefined,
  read: BytesRead
) {
  return queryOptions({
    ...(read === "media" ? PLAYED : {}),
    queryFn:
      artifactId === undefined || version === undefined
        ? skipToken
        : async (): Promise<FileBytes> => {
            const content = await (read === "media"
              ? api.getArtifactVersion(artifactId, version, { cache: "no-store" })
              : api.getArtifactVersion(artifactId, version));
            if (!("blob" in content)) throw new Error("the version answered a document's text");
            return content;
          },
    queryKey: ["artifact", artifactId, "version", version, read],
  });
}

export function useFileBytes(
  artifact: Artifact,
  version: Version,
  { enabled }: { enabled: boolean }
) {
  const options = fileBytesQuery(artifact.id, version.number, bytesReadOf(artifact, version));
  const query = useQuery({ ...options, enabled });
  return { ...usePageRead(options.queryKey, query), data: query.data };
}

export function useFilePageReads(
  artifact: Artifact | undefined,
  version: number | undefined,
  metadata: PageRead | undefined
): readonly PageRead[] {
  const selected =
    version === undefined
      ? artifact?.versions?.reduce<Version | undefined>(
          (latest, item) => (latest === undefined || item.number > latest.number ? item : latest),
          undefined
        )
      : artifact?.versions?.find(({ number }) => number === version);
  const options = fileBytesQuery(
    artifact?.id,
    selected?.number,
    artifact === undefined || selected === undefined ? "bytes" : bytesReadOf(artifact, selected)
  );
  const query = useQuery({ ...options, enabled: false });
  const bytes = usePageRead(options.queryKey, query);
  return [
    ...(metadata === undefined ? [] : [metadata]),
    ...(artifact?.kind === "file" && selected !== undefined ? [bytes] : []),
  ];
}

export function readFailedLine(error: unknown): string {
  return readFailed(error instanceof ApiError ? error.status : "no answer");
}
