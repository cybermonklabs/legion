import type { Artifact } from "@legion/contracts";
import type {
  ArtifactVersionRead,
  AsOfRead,
  DispatchClient,
  DocumentArtifact,
} from "../dispatch-http";
import { shownPictureLine } from "../dispatch-picture-tools";
import {
  oversizePictureText,
  PICTURE_SHOWN_MAX_BYTES,
  sniffPictureType,
  toolImage,
} from "../dispatch-pictures";
import { type DispatchToolResult, textWithStored } from "./context";

export function newestVersion<T extends { readonly number: number }>(
  versions: readonly T[]
): T | undefined {
  let newest: T | undefined;
  for (const version of versions) {
    if (newest === undefined || version.number > newest.number) newest = version;
  }
  return newest;
}

function versionsOf(artifact: DocumentArtifact): Artifact["versions"] | undefined {
  return "versions" in artifact ? artifact.versions : undefined;
}

export function latestVersionOf(artifact: DocumentArtifact): number | undefined {
  const latest =
    "latest_version" in artifact
      ? artifact.latest_version
      : newestVersion(versionsOf(artifact) ?? [])?.number;
  return latest ?? undefined;
}

export async function readUploadedFile(
  client: DispatchClient,
  artifact: DocumentArtifact,
  details: Record<string, unknown>,
  requested: number | undefined,
  owner: string,
  shown: Set<string> | undefined,
  read: AsOfRead = {},
  notes: readonly string[] = [],
  found?: ArtifactVersionRead
): Promise<DispatchToolResult> {
  const number = requested ?? latestVersionOf(artifact) ?? 0;
  const listed =
    found === undefined
      ? versionsOf(artifact)?.find((version) => version.number === number)
      : undefined;
  const { selected_version: stated, latest_version: latest } =
    listed === undefined
      ? (found ?? (await client.artifactVersion(artifact.id, number, read)))
      : { selected_version: listed, latest_version: latestVersionOf(artifact) };
  const of = number === latest ? "" : ` of ${latest}`;
  const bytesRoute = `GET /api/v2/artifacts/${artifact.id}/versions/${number} serves its bytes.`;
  const hashLine =
    (requested === undefined
      ? stated.token === undefined
        ? ""
        : `\nDocument token: ${stated.token}`
      : stated.sha256 === undefined
        ? ""
        : `\nContent: sha256:${stated.sha256}`) + notes.map((note) => `\n${note}`).join("");
  const tooLarge = (mime: string, bytes: number): DispatchToolResult => ({
    text:
      `${oversizePictureText(artifact.name, bytes)}, so dispatch doc-read cannot show this ` +
      `uploaded ${mime} picture (version ${number}${of}). ${bytesRoute}${hashLine}`,
    details,
  });
  if (
    artifact.kind === "image" &&
    stated.size !== undefined &&
    stated.size > PICTURE_SHOWN_MAX_BYTES
  ) {
    return tooLarge(stated.mime ?? "image", stated.size);
  }
  const file = await client.fileVersion(artifact.id, number, read);
  const size = `${file.bytes.length.toLocaleString("en-US")} bytes`;
  if (artifact.kind === "image") {
    const image = toolImage(file.bytes);
    if (image !== undefined) {
      const address = `dispatch://${owner}/artifact/${artifact.slug}@v${number}`;
      shown?.add(address);
      return {
        text:
          `Picture ${artifact.name}: ${image.mimeType}, version ${number}${of}, ${size}.${hashLine}\n` +
          shownPictureLine(1, address, artifact.name, image.mimeType, file.bytes.length),
        details,
        images: [image],
      };
    }
    if (sniffPictureType(file.bytes) !== undefined) return tooLarge(file.mime, file.bytes.length);
  }
  let text: string;
  try {
    text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(file.bytes);
  } catch {
    return {
      text:
        `${artifact.name} is an uploaded ${file.mime} file (version ${number}${of}, ${size}) that is not ` +
        `UTF-8 text, so dispatch doc-read cannot show it. ${bytesRoute}${hashLine}`,
      details,
    };
  }
  return {
    ...textWithStored(
      `File ${artifact.name}: ${file.mime}, version ${number}${of}, ${size}.${hashLine}\n\n`,
      text
    ),
    details,
  };
}
