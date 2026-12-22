import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { Artifact, Version } from "../../api/types";
import { borderDefault } from "../../theme/shell-classes";
import { FileLine } from "./FileLine";
import { TEXT_FILE_BYTES } from "./file-bounds";
import { loading, notUtf8, textTooLarge } from "./file-words";
import { readFailedLine, useFileBytes } from "./useFileBytes";

/** The text of the version's bytes, or `null` for bytes that are not UTF-8. */
async function utf8Text(blob: Blob): Promise<string | null> {
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(await blob.arrayBuffer());
  } catch (error) {
    if (error instanceof TypeError) return null;
    throw error;
  }
}

/** A file's text, in a fixed-width font, with long lines wrapped. A file over `TEXT_FILE_BYTES`
 *  is not read: its size and the limit show instead. `lead` is a line drawn above the text, for a
 *  view that shows a file as text in place of its own drawing. */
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
  const blob = bytes.data?.blob;
  const text = useQuery({
    enabled: blob !== undefined,
    queryFn: () => (blob === undefined ? null : utf8Text(blob)),
    queryKey: ["artifact", artifact.id, "version", version.number, "utf-8"],
    staleTime: Number.POSITIVE_INFINITY,
  });

  // What has been drawn stays drawn: a failed refetch keeps a query's data and also sets its error.
  let shown: ReactNode;
  if (tooLarge) {
    shown = <FileLine words={textTooLarge(version.size ?? 0, TEXT_FILE_BYTES)} />;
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
  } else if (bytes.isError || text.isError) {
    shown = <FileLine failed words={readFailedLine(bytes.error ?? text.error)} />;
  } else {
    shown = <FileLine words={loading(artifact.name)} />;
  }

  return lead === undefined ? (
    shown
  ) : (
    <div className="space-y-2">
      <FileLine words={lead} />
      {shown}
    </div>
  );
}
