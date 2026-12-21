import type { Artifact, Version } from "../../api/types";

/** The view a file's page draws for one version (INFRA-3895's spec, Design, "What a person sees"). */
export type FileKind =
  | "page"
  | "pdf"
  | "markdown"
  | "csv"
  | "tsv"
  | "json"
  | "text"
  | "picture"
  | "video"
  | "audio"
  | "other";

// The spec table's extension column. A person names a file for what it holds, and an upload can
// declare a wrong type, so the end of the name decides first.
const KIND_OF_EXTENSION: ReadonlyMap<string, FileKind> = new Map(
  Object.entries({
    audio: "mp3 wav ogg oga m4a flac opus aac wma",
    csv: "csv",
    json: "json",
    markdown: "md markdown mdx",
    page: "html htm",
    pdf: "pdf",
    picture: "png jpg jpeg gif webp svg bmp",
    text: "txt log err patch diff yaml yml toml ini cfg conf cnf cf properties prop hocon xml jsonl jsonnet ipynb rst pbtxt py py3 go ts tsx js sh rs c h cpp lean v sql env",
    tsv: "tsv",
    video: "mp4 webm mov m4v ogv mkv avi",
  }).flatMap(([kind, extensions]) =>
    extensions.split(" ").map((extension) => [extension, kind as FileKind] as const)
  )
);

// MLflow's two text files known by their whole name.
const TEXT_NAMES = new Set(["mlproject", "mlmodel"]);

// The spec table's type column, for a name the extension column does not list.
const KIND_OF_TYPE: ReadonlyMap<string, FileKind> = new Map([
  ["text/html", "page"],
  ["application/pdf", "pdf"],
  ["text/markdown", "markdown"],
  ["text/x-markdown", "markdown"],
  ["text/csv", "csv"],
  ["text/tab-separated-values", "tsv"],
  ["application/json", "json"],
  ["image/svg+xml", "picture"],
  ["image/bmp", "picture"],
]);

/** The essence of the version's stored type (its type and subtype, lower-cased, with no
 *  parameter), or application/octet-stream for a version stored with none. */
export function storedType(version: Version): string {
  const essence = (version.mime ?? "").split(";")[0]?.trim().toLowerCase() ?? "";
  return essence === "" ? "application/octet-stream" : essence;
}

/** The lower-cased end of `name` after its last dot, or "" for a name with no dot. */
export function nameExtension(name: string): string {
  const dot = name.lastIndexOf(".");
  return dot === -1 ? "" : name.slice(dot + 1).toLowerCase();
}

export function fileKind(artifact: Artifact, version: Version): FileKind {
  if (artifact.kind === "image") return "picture";
  const byName = KIND_OF_EXTENSION.get(nameExtension(artifact.name));
  if (byName !== undefined) return byName;
  if (TEXT_NAMES.has(artifact.name.toLowerCase())) return "text";
  const type = storedType(version);
  const byType = KIND_OF_TYPE.get(type);
  if (byType !== undefined) return byType;
  if (type.startsWith("text/")) return "text";
  if (type.startsWith("video/")) return "video";
  if (type.startsWith("audio/")) return "audio";
  return "other";
}
