import type { Artifact, Version } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "../../api/client";
import { bytesReadOf, fileBytesQuery } from "../../api/file-bytes";
import { usePageRead } from "../../api/page-error";
import { readFailed } from "./file-words";

export function useFileBytes(
  artifact: Artifact,
  version: Version,
  { enabled }: { enabled: boolean }
) {
  const options = fileBytesQuery(artifact.id, version.number, bytesReadOf(artifact, version));
  const query = useQuery({ ...options, enabled });
  return { ...usePageRead(options.queryKey, query), data: query.data };
}

export function readFailedLine(error: unknown): string {
  return readFailed(error instanceof ApiError ? error.status : "no answer");
}
