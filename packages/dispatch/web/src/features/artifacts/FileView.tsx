import type { Artifact, Version } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useState } from "react";
import type { PageRead } from "../../api/page-error";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { fileKind, nameExtension, storedType } from "../../lib/file-kind";
import { borderDefault } from "../../theme/shell-classes";
import { dataAddress } from "./data-address";
import { FileLine } from "./FileLine";
import { TEXT_FILE_BYTES } from "./file-bounds";
import { loading, otherType, pictureTooLarge, unreadablePicture } from "./file-words";
import { readFailedLine, useFileBytes } from "./useFileBytes";
import { artifactVersionUrl } from "./version-address";

const FileText = lazy(() => import("./FileText").then((module) => ({ default: module.FileText })));
const MediaView = lazy(() =>
  import("./MediaView").then((module) => ({ default: module.MediaView }))
);

const PICTURE_TYPE: ReadonlyMap<string, string> = new Map([
  ["bmp", "image/bmp"],
  ["gif", "image/gif"],
  ["jpeg", "image/jpeg"],
  ["jpg", "image/jpeg"],
  ["png", "image/png"],
  ["svg", "image/svg+xml"],
  ["webp", "image/webp"],
]);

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

  if (tooLarge) return <FileLine words={pictureTooLarge(version.size ?? 0, TEXT_FILE_BYTES)} />;
  if (bytes.replaced) return <PageError message={readFailedLine(bytes.error)} reads={[bytes]} />;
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
    <>
      <RefreshFailed reads={reads} what={what} />
      {children}
    </>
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
  const kind = fileKind(artifact, version);
  switch (kind) {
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
