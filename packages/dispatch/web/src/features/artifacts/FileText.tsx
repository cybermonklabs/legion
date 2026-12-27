import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { Artifact, Version } from "../../api/types";
import { borderDefault } from "../../theme/shell-classes";
import { FileLine } from "./FileLine";
import { TEXT_FILE_BYTES } from "./file-bounds";
import { loading, notUtf8, textTooLarge } from "./file-words";
import { readFailedLine, useFileBytes } from "./useFileBytes";

export async function utf8Text(blob: Blob): Promise<string | null> {
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(await blob.arrayBuffer());
  } catch (error) {
    if (error instanceof TypeError) return null;
    throw error;
  }
}

export function FileText({
  artifact,
  lead,
  version,
}: {
  artifact: Artifact;
  lead?: string;
  version: Version;
}): ReactNode {
  const declaredTooLarge = version.size !== undefined && version.size > TEXT_FILE_BYTES;
  const bytes = useFileBytes(artifact, version, { enabled: !declaredTooLarge });
  const blob = bytes.data?.blob;
  const size = Math.max(version.size ?? 0, blob?.size ?? 0);
  const tooLarge = size > TEXT_FILE_BYTES;
  const text = useQuery({
    enabled: blob !== undefined && !tooLarge,
    queryFn: () => (blob === undefined ? null : utf8Text(blob)),
    queryKey: ["artifact", artifact.id, "version", version.number, "utf-8"],
    staleTime: Number.POSITIVE_INFINITY,
  });

  if (tooLarge) return <FileLine words={textTooLarge(size, TEXT_FILE_BYTES)} />;
  if (typeof text.data !== "string") {
    if (text.data === null) return <FileLine words={notUtf8} />;
    if (bytes.isError || text.isError) {
      return <FileLine failed words={readFailedLine(bytes.error ?? text.error)} />;
    }
    return <FileLine words={loading(artifact.name)} />;
  }

  const shown = (
    <div className={`rounded-lg border ${borderDefault} p-3`}>
      <pre className="whitespace-pre-wrap break-words font-mono text-sm" data-file-view-drawn="">
        {text.data}
      </pre>
    </div>
  );

  return lead === undefined ? (
    shown
  ) : (
    <div className="space-y-2">
      <FileLine words={lead} />
      {shown}
    </div>
  );
}
