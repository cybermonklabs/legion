import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";

import type { Artifact, Version } from "../../api/types";
import { borderDefault } from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { FileLine } from "./FileLine";
import { FileText, utf8Text } from "./FileText";
import { MARKDOWN_FORMATTED_BYTES } from "./file-bounds";
import { loading, markdownAsText, notUtf8 } from "./file-words";
import { chunkLines, markdownChunks } from "./markdown-chunks";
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
  return <ChunkedMarkdown text={text.data} onRendered={onRendered} drawn={drawn} />;
}

function ChunkedMarkdown({
  drawn,
  onRendered,
  text,
}: {
  drawn: boolean;
  onRendered: () => void;
  text: string;
}): ReactNode {
  const chunks = useMemo(() => markdownChunks(text), [text]);
  return (
    <div
      className={`rounded-lg border ${borderDefault} p-3`}
      data-file-view-drawn={drawn ? "" : undefined}
    >
      {chunks.map((chunk, index) => (
        <MarkdownChunk
          key={`${index}:${chunk.length}`}
          first={index === 0}
          markdown={chunk}
          onRendered={index === 0 ? onRendered : undefined}
        />
      ))}
    </div>
  );
}

const LINE_HEIGHT = 24;

function MarkdownChunk({
  first,
  markdown,
  onRendered,
}: {
  first: boolean;
  markdown: string;
  onRendered?: (() => void) | undefined;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const [near, setNear] = useState(first);
  useEffect(() => {
    const element = box.current;
    if (near || element === null) return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) setNear(true);
      },
      { rootMargin: "100% 0px" }
    );
    observer.observe(element);
    return () => observer.disconnect();
  }, [near]);
  return (
    <div
      data-markdown-chunk={near ? "drawn" : "waiting"}
      ref={box}
      style={near ? undefined : { minHeight: chunkLines(markdown) * LINE_HEIGHT }}
    >
      {near ? (
        <MarkdownBody
          markdown={markdown}
          onRendered={onRendered}
          resolveReferences={false}
          surface="artifact-file-markdown"
          taskComments={WHOLE_TEXT}
          wholeText
        />
      ) : null}
    </div>
  );
}
