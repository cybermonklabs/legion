import type { ArtifactVersionContent, ArtifactVersionText } from "./types";

/**
 * Whether a fetched version (`api.getArtifactVersion`) is a document's text, the variant that
 * carries `markdown`, rather than a blob's bytes and checksum.
 */
export function isText(
  content: ArtifactVersionContent | undefined
): content is ArtifactVersionText {
  return content !== undefined && "markdown" in content;
}

/**
 * Whether a fetched version is a file's bytes, the variant that carries `blob` and `mime`, rather
 * than a document's text: a read still in flight is neither.
 */
export function isFile(
  content: ArtifactVersionContent | undefined
): content is Exclude<ArtifactVersionContent, ArtifactVersionText> {
  return content !== undefined && !isText(content);
}
