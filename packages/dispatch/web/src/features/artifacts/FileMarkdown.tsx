import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";

import type { Artifact, Version } from "../../api/types";
import { borderDefault } from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { FileLine } from "./FileLine";
import { FileText, utf8Text } from "./FileText";
import { MARKDOWN_FORMATTED_BYTES } from "./file-bounds";
import { loading, markdownAsText, notUtf8 } from "./file-words";
import { readFailedLine, useFileBytes } from "./useFileBytes";

export function FileMarkdown({
  artifact,
  version,
}: {
  artifact: Artifact;
  version: Version;
}): ReactNode {
  if (version.size !== undefined && version.size > MARKDOWN_FORMATTED_BYTES) {
    return (
      <FileText
        artifact={artifact}
        version={version}
        lead={markdownAsText(version.size, MARKDOWN_FORMATTED_BYTES)}
      />
    );
  }
  return <FormattedMarkdown artifact={artifact} version={version} />;
}

function FormattedMarkdown({
  artifact,
  version,
}: {
  artifact: Artifact;
  version: Version;
}): ReactNode {
  const bytes = useFileBytes(artifact, version, { enabled: true });
  const blob = bytes.data?.blob;
  const tooLarge = blob !== undefined && blob.size > MARKDOWN_FORMATTED_BYTES;
  const text = useQuery({
    enabled: blob !== undefined && !tooLarge,
    queryFn: () => (blob === undefined ? null : utf8Text(blob)),
    queryKey: ["artifact", artifact.id, "version", version.number, "utf-8"],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const [drawn, setDrawn] = useState(false);
  const onRendered = useCallback(() => setDrawn(true), []);
  if (bytes.isError || text.isError)
    return <FileLine failed words={readFailedLine(bytes.error ?? text.error)} />;
  if (tooLarge)
    return (
      <FileText
        artifact={artifact}
        version={version}
        lead={markdownAsText(blob.size, MARKDOWN_FORMATTED_BYTES)}
      />
    );
  if (text.data === null) return <FileLine words={notUtf8} />;
  if (typeof text.data !== "string") return <FileLine words={loading(artifact.name)} />;
  return (
    <div
      className={`rounded-lg border ${borderDefault} p-3`}
      data-file-view-drawn={drawn ? "" : undefined}
    >
      <MarkdownBody
        markdown={text.data}
        onRendered={onRendered}
        rawHtml="text-with-comments"
        resolveReferences={false}
        surface="artifact-file-markdown"
        taskComments={WHOLE_TEXT}
        wholeText
      />
    </div>
  );
}
