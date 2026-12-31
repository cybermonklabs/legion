import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useState } from "react";

import { api } from "../../api/client";
import type { ShownArtifact, Version } from "../../api/types";
import { FileLine } from "./FileLine";
import { nameExtension, storedType } from "./file-kind";
import { loading, unplayable } from "./file-words";
import { type FileBytes, readFailedLine } from "./useFileBytes";

const MEDIA_TYPE: Readonly<Record<string, string>> = {
  aac: "audio/aac",
  avi: "video/x-msvideo",
  flac: "audio/flac",
  m4a: "audio/mp4",
  m4v: "video/mp4",
  mkv: "video/x-matroska",
  mov: "video/quicktime",
  mp3: "audio/mpeg",
  mp4: "video/mp4",
  oga: "audio/ogg",
  ogg: "audio/ogg",
  ogv: "video/ogg",
  opus: "audio/opus",
  wav: "audio/wav",
  webm: "video/webm",
  wma: "audio/x-ms-wma",
};

export function MediaView({
  artifact,
  kind,
  version,
}: {
  artifact: ShownArtifact;
  kind: "audio" | "video";
  version: Version;
}): ReactNode {
  const bytes = useQuery({
    gcTime: 0,
    queryFn: async (): Promise<FileBytes> => {
      const content = await api.getArtifactVersion(artifact.id, version.number, {
        cache: "no-store",
      });
      if (!("blob" in content)) throw new Error("the version answered a document's text");
      return content;
    },
    queryKey: ["artifact", artifact.id, "version", version.number, "media"],
    structuralSharing: (previous, next) => previous ?? next,
  });
  if (bytes.isError) return <FileLine failed words={readFailedLine(bytes.error)} />;
  const blob = bytes.data?.blob;
  if (blob === undefined) return <FileLine words={loading(artifact.name)} />;
  const extension = nameExtension(artifact.name);
  const type =
    (Object.hasOwn(MEDIA_TYPE, extension) ? MEDIA_TYPE[extension] : undefined) ??
    storedType(version);
  return <MediaPlayer key={type} blob={blob} kind={kind} name={artifact.name} type={type} />;
}

function MediaPlayer({
  blob,
  kind,
  name,
  type,
}: {
  blob: Blob;
  kind: "audio" | "video";
  name: string;
  type: string;
}): ReactNode {
  const [source, setSource] = useState<{ blob: Blob; type: string; url: string }>();
  const [failed, setFailed] = useState<string>();
  const [ready, setReady] = useState<string>();

  useEffect(() => {
    if (failed !== undefined) return;
    const url = URL.createObjectURL(new Blob([blob], { type }));
    setSource({ blob, type, url });
    return () => URL.revokeObjectURL(url);
  }, [blob, type, failed]);

  const url =
    source !== undefined && source.blob === blob && source.type === type ? source.url : undefined;
  if (url === undefined) {
    return <FileLine words={loading(name)} />;
  }
  if (failed === url) return <FileLine words={unplayable} />;
  const events = {
    onError: () => setFailed(url),
    onLoadedMetadata: () => setReady(url),
  };
  return kind === "video" ? (
    <video
      {...events}
      className="w-full rounded-lg"
      controls
      data-file-view-drawn={ready === url ? "" : undefined}
      preload="metadata"
      src={url}
    />
  ) : (
    <audio
      {...events}
      className="w-full"
      controls
      data-file-view-drawn={ready === url ? "" : undefined}
      preload="metadata"
      src={url}
    />
  );
}
