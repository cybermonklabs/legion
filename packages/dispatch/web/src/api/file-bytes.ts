import type { Artifact, Version } from "@legion/contracts";
import { queryOptions, skipToken, useQuery } from "@tanstack/react-query";
import { fileKind } from "../lib/file-kind";
import { api } from "./client";
import { type PageRead, usePageRead } from "./page-error";

type BytesRead = "bytes" | "media";

const PLAYED = {
  gcTime: 0,
  structuralSharing: (previous: unknown, next: unknown) => previous ?? next,
};

export function bytesReadOf(artifact: Artifact, version: Version): BytesRead {
  const kind = fileKind(artifact, version);
  return kind === "audio" || kind === "video" ? "media" : "bytes";
}

export function fileBytesQuery(
  artifactId: string | undefined,
  version: number | undefined,
  read: BytesRead
) {
  return queryOptions({
    ...(read === "media" ? PLAYED : {}),
    queryFn:
      artifactId === undefined || version === undefined
        ? skipToken
        : () =>
            read === "media"
              ? api.getArtifactVersionBytes(artifactId, version, { cache: "no-store" })
              : api.getArtifactVersionBytes(artifactId, version),
    queryKey: ["artifact", artifactId, "version", version, read],
  });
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
