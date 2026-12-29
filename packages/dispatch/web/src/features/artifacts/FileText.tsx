import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";

import type { Artifact, Version } from "../../api/types";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { borderDefault } from "../../theme/shell-classes";
import { FileLine } from "./FileLine";
import { TEXT_FILE_BYTES } from "./file-bounds";
import { loading, notUtf8, textTooLarge } from "./file-words";
import { FileRefreshAtPage, readFailedLine, useFileBytes } from "./useFileBytes";

async function utf8Text(blob: Blob): Promise<string | null> {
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
  const tooLarge = version.size !== undefined && version.size > TEXT_FILE_BYTES;
  const bytes = useFileBytes(artifact, version, { enabled: !tooLarge });
  const blob = bytes.replaced ? undefined : bytes.data?.blob;
  const text = useQuery({
    enabled: blob !== undefined,
    queryFn: () => (blob === undefined ? null : utf8Text(blob)),
    queryKey: ["artifact", artifact.id, "version", version.number, "utf-8"],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const refreshAtPage = useContext(FileRefreshAtPage);

  let shown: ReactNode;
  if (tooLarge) {
    shown = <FileLine words={textTooLarge(version.size ?? 0, TEXT_FILE_BYTES)} />;
  } else if (bytes.replaced) {
    shown = <PageError message={readFailedLine(bytes.error)} reads={[bytes]} />;
  } else if (typeof text.data === "string") {
    shown = (
      <div className={`rounded-lg border ${borderDefault} p-3`}>
        <pre className="whitespace-pre-wrap break-words font-mono text-sm" data-file-view-drawn="">
          {text.data}
        </pre>
      </div>
    );
  } else if (text.data === null) {
    shown = <FileLine words={notUtf8} />;
  } else if (text.isError) {
    shown = <FileLine failed words={readFailedLine(text.error)} />;
  } else {
    shown = <FileLine words={loading(artifact.name)} />;
  }

  return (
    <div className="space-y-2">
      {refreshAtPage ? null : <RefreshFailed reads={[bytes]} what="this file" />}
      {lead === undefined ? null : <FileLine words={lead} />}
      {shown}
    </div>
  );
}
