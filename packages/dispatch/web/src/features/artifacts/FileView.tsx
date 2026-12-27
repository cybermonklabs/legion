import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useState } from "react";

import type { Artifact, Version } from "../../api/types";
import { borderDefault } from "../../theme/shell-classes";
import { FileLine } from "./FileLine";
import { TEXT_FILE_BYTES } from "./file-bounds";
import { fileKind, nameExtension, storedType } from "./file-kind";
import { loading, otherType, pictureTooLarge, unreadablePicture } from "./file-words";
import { readFailedLine, useFileBytes } from "./useFileBytes";
import { artifactVersionUrl } from "./version-address";

const FileMarkdown = lazy(() =>
  import("./FileMarkdown").then((module) => ({ default: module.FileMarkdown }))
);
const FileText = lazy(() => import("./FileText").then((module) => ({ default: module.FileText })));
const PageFrame = lazy(() =>
  import("./PageFrame").then((module) => ({ default: module.PageFrame }))
);
const MediaView = lazy(() =>
  import("./MediaView").then((module) => ({ default: module.MediaView }))
);
const FileTable = lazy(() => import("./FileTable").then((module) => ({ default: module.FileTable })));
const PdfView = lazy(() => import("./PdfView").then((module) => ({ default: module.PdfView })));

const PICTURE_TYPE: ReadonlyMap<string, string> = new Map([
  ["bmp", "image/bmp"],
  ["gif", "image/gif"],
  ["jpeg", "image/jpeg"],
  ["jpg", "image/jpeg"],
  ["png", "image/png"],
  ["svg", "image/svg+xml"],
  ["webp", "image/webp"],
]);

function dataAddress(blob: Blob, type: string): Promise<string> {
  const { promise, reject, resolve } = Promise.withResolvers<string>();
  const reader = new FileReader();
  reader.onload = () => {
    if (typeof reader.result === "string") resolve(reader.result);
    else reject(new Error("the picture's copy read as no address"));
  };
  reader.onerror = () => reject(reader.error);
  reader.readAsDataURL(new Blob([blob], { type }));
  return promise;
}

function TypedPicture({ artifact, version }: { artifact: Artifact; version: Version }): ReactNode {
  const tooLarge = version.size !== undefined && version.size > TEXT_FILE_BYTES;
  const bytes = useFileBytes(artifact, version, { enabled: !tooLarge });
  const type = PICTURE_TYPE.get(nameExtension(artifact.name)) ?? storedType(version);
  const blob = bytes.data?.blob;
  const address = useQuery({
    enabled: blob !== undefined,
    queryFn: () => (blob === undefined ? "" : dataAddress(blob, type)),
    queryKey: ["artifact", artifact.id, "version", version.number, "data", type],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const [undrawn, setUndrawn] = useState<string>();

  if (tooLarge) return <FileLine words={pictureTooLarge(version.size ?? 0, TEXT_FILE_BYTES)} />;
  const src = address.data;
  if (src !== undefined) {
    if (undrawn === src) return <FileLine words={unreadablePicture} />;
    return (
      <img
        alt={`${artifact.name} version ${version.number}`}
        className={`h-auto max-w-full rounded-lg border ${borderDefault}`}
        data-file-view-drawn=""
        onError={() => setUndrawn(src)}
        src={src}
      />
    );
  }
  if (bytes.isError || address.isError) {
    return <FileLine failed words={readFailedLine(bytes.error ?? address.error)} />;
  }
  return <FileLine words={loading(artifact.name)} />;
}

export function FileView({
  artifact,
  elementTiming,
  version,
}: {
  artifact: Artifact;
  elementTiming?: string | undefined;
  version: Version;
}): ReactNode {
  const kind = fileKind(artifact, version);
  switch (kind) {
    case "page":
      return (
        <Suspense fallback={<FileLine words={loading(artifact.name)} />}>
          <PageFrame
            key={`${artifact.id}:${version.number}`}
            artifact={artifact}
            version={version}
          />
        </Suspense>
      );
    case "picture":
      return artifact.kind === "image" ? (
        <img
          alt={`${artifact.name} version ${version.number}`}
          className={`h-auto w-full rounded-lg border ${borderDefault}`}
          {...{ elementtiming: elementTiming }}
          src={artifactVersionUrl(artifact.id, version.number)}
        />
      ) : (
        <TypedPicture artifact={artifact} version={version} />
      );
    case "audio":
    case "video":
      return (
        <Suspense fallback={<FileLine words={loading(artifact.name)} />}>
          <MediaView
            key={`${artifact.id}:${version.number}`}
            artifact={artifact}
            kind={kind}
            version={version}
          />
        </Suspense>
      );
    case "csv":
    case "tsv":
    case "json":
      return (
        <Suspense fallback={<FileLine words={loading(artifact.name)} />}>
          <FileTable key={`${artifact.id}:${version.number}`} artifact={artifact} version={version} format={kind} />
        </Suspense>
      );
    case "pdf":
      return (
        <Suspense fallback={<FileLine words={loading(artifact.name)} />}>
          <PdfView key={`${artifact.id}:${version.number}`} artifact={artifact} version={version} />
        </Suspense>
      );
    case "markdown":
      return (
        <Suspense fallback={<FileLine words={loading(artifact.name)} />}>
          <FileMarkdown
            key={`${artifact.id}:${version.number}`}
            artifact={artifact}
            version={version}
          />
        </Suspense>
      );
    case "text":
      return (
        <Suspense fallback={<FileLine words={loading(artifact.name)} />}>
          <FileText artifact={artifact} version={version} />
        </Suspense>
      );
    default:
      return <FileLine words={otherType(storedType(version))} />;
  }
}
