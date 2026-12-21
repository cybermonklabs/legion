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

const FileText = lazy(() => import("./FileText").then((module) => ({ default: module.FileText })));

// The type a picture file's typed copy takes, by the end of its name. The version address answers
// the stored type, and a browser draws no SVG from an answer of another type.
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

/** A picture file that Dispatch stores as a file, an SVG or a BMP for one: drawn from a `data:`
 *  copy of its bytes typed by its name. In an img, a browser runs no script of an SVG. A copy the
 *  browser cannot draw shows a line, which a version with another copy draws again. */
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

/** The view of one version of a file, under the file page's header (INFRA-3895's spec, Design,
 *  "What a person sees"). `fileKind` chooses it; a kind this build draws no view of says so. */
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
