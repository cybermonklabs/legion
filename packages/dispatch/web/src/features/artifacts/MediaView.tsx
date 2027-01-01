import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";

import { api } from "../../api/client";
import type { Artifact, Version } from "../../api/types";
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
  artifact: Artifact;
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
  const [failed, setFailed] = useState<Blob>();
  const [ready, setReady] = useState<Blob>();
  const play = useCallback(
    (node: HTMLMediaElement | null) => {
      if (node === null) return;
      const url = URL.createObjectURL(new Blob([blob], { type }));
      node.src = url;
      return () => URL.revokeObjectURL(url);
    },
    [blob, type]
  );

  if (failed !== undefined) {
    return <FileLine words={failed === blob ? unplayable : loading(name)} />;
  }
  const events = {
    onError: () => setFailed(blob),
    onLoadedMetadata: () => setReady(blob),
  };
  return kind === "video" ? (
    <video
      {...events}
      className="w-full rounded-lg"
      controls
      data-file-view-drawn={ready === blob ? "" : undefined}
      preload="metadata"
      ref={play}
    />
  ) : (
    <audio
      {...events}
      className="w-full"
      controls
      data-file-view-drawn={ready === blob ? "" : undefined}
      preload="metadata"
      ref={play}
    />
  );
}
