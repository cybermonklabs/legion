import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useContext, useState } from "react";

import type { PageRead } from "../../api/page-error";
import type { Artifact, Version } from "../../api/types";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { borderDefault } from "../../theme/shell-classes";
import { FileLine } from "./FileLine";
import { TEXT_FILE_BYTES } from "./file-bounds";
import { fileKind, nameExtension, storedType } from "./file-kind";
import { loading, otherType, pictureTooLarge, unreadablePicture } from "./file-words";
import { FileRefreshAtPage, readFailedLine, useFileBytes } from "./useFileBytes";
import { artifactVersionUrl } from "./version-address";

const FileText = lazy(() => import("./FileText").then((module) => ({ default: module.FileText })));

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
  const blob = bytes.replaced ? undefined : bytes.data?.blob;
  const address = useQuery({
    enabled: blob !== undefined,
    queryFn: () => (blob === undefined ? "" : dataAddress(blob, type)),
    queryKey: ["artifact", artifact.id, "version", version.number, "data", type],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const [undrawn, setUndrawn] = useState<string>();
  const refreshAtPage = useContext(FileRefreshAtPage);

  if (tooLarge) return <FileLine words={pictureTooLarge(version.size ?? 0, TEXT_FILE_BYTES)} />;
  if (bytes.replaced) return <PageError message={readFailedLine(bytes.error)} reads={[bytes]} />;
  const src = address.data;
  if (src !== undefined) {
    return (
      <div className="space-y-2">
        {refreshAtPage ? null : <RefreshFailed reads={[bytes]} what="this file" />}
        {undrawn === src ? (
          <FileLine words={unreadablePicture} />
        ) : (
          <img
            alt={`${artifact.name} version ${version.number}`}
            className={`h-auto max-w-full rounded-lg border ${borderDefault}`}
            data-file-view-drawn=""
            onError={() => setUndrawn(src)}
            src={src}
          />
        )}
      </div>
    );
  }
  if (address.isError) {
    return <FileLine failed words={readFailedLine(address.error)} />;
  }
  return <FileLine words={loading(artifact.name)} />;
}

export function FilePageReads({
  children,
  reads,
  what,
}: {
  readonly children: ReactNode;
  readonly reads: readonly PageRead[];
  readonly what: string;
}): ReactNode {
  return (
    <FileRefreshAtPage value>
      <RefreshFailed reads={reads} what={what} />
      {children}
    </FileRefreshAtPage>
  );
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
  switch (fileKind(artifact, version)) {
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
    case "text":
    case "json":
      return (
        <Suspense fallback={<FileLine words={loading(artifact.name)} />}>
          <FileText artifact={artifact} version={version} />
        </Suspense>
      );
    default:
      return <FileLine words={otherType(storedType(version))} />;
  }
}
