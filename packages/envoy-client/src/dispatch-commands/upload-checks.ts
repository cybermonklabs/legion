import { resolve } from "node:path";
import type { Artifact } from "@legion/contracts";
import {
  ARTIFACT_NAME_EXISTS_RULE,
  artifactKindConflictRule,
  fileNameExistsRule,
  uploadStoredName,
  uploadTypeFrom,
} from "@legion/contracts";
import { actorText } from "../actor-text";
import type { DispatchClient, DocumentArtifact } from "../dispatch-http";
import type { Owner } from "../dispatch-owner";
import { sniffPictureType } from "../dispatch-pictures";
import { resolveArtifact } from "./document-targets";
import { DocumentNotFoundError } from "./failures";
import { normalizeUUID } from "./refs";

const MARKDOWN_PATH = /\.(md|markdown)$/i;

export function uploadIsDocument(args: Readonly<Record<string, unknown>>, cwd: string): boolean {
  const { content, name, path } = args;
  if (typeof content === "string") return true;
  if (typeof path !== "string") return false;
  const from = typeof name === "string" ? uploadTypeFrom(name) : "path";
  if (from !== "path") return from === "markdown";
  return MARKDOWN_PATH.test(resolve(cwd, path));
}

export async function heldArtifactForUpload(
  client: DispatchClient,
  owner: Owner,
  name: string,
  force: boolean
): Promise<DocumentArtifact | undefined> {
  const reference = uploadStoredName(name);
  try {
    return (
      await resolveArtifact(client, owner, reference, { uploadName: force ? "replace" : "create" })
    ).artifact;
  } catch (error) {
    if (
      error instanceof DocumentNotFoundError &&
      (!force || normalizeUUID(reference) === undefined)
    ) {
      return undefined;
    }
    throw error;
  }
}

export async function uploadKindOf(
  name: string,
  path: string | undefined,
  cwd: string,
  head: (path: string) => Promise<Uint8Array>
): Promise<Artifact["kind"]> {
  if (path === undefined || uploadIsDocument({ name, path }, cwd)) return "doc";
  return sniffPictureType(await head(path)) === undefined ? "file" : "image";
}

const ISSUE_ROLE_DOCUMENT_SLUGS: ReadonlySet<string> = new Set(["plan-md", "verification-md"]);

function convertsRoleArtifactToDocument(held: Artifact, upload: Artifact["kind"]): boolean {
  return (
    upload === "doc" &&
    held.kind !== "doc" &&
    held.issue_key !== null &&
    held.issue_key !== "" &&
    ISSUE_ROLE_DOCUMENT_SLUGS.has(held.slug)
  );
}

function roleDocumentConversionRule(held: Artifact): string {
  const what = held.kind === "image" ? "picture" : "file";
  return `An upload under the name of a ${what} the owner already holds is refused. This one is Markdown, and the ${what}'s slug, ${held.slug}, is that of one of the documents an issue holds beside its spec (its plan or Verification document), so Dispatch takes the upload as the ${what}'s next version and makes the ${what} that document, over the bytes it holds. To write that version, send the upload again with force (--force) alone: no document stands under the name yet, so Dispatch refuses a token on this upload 409 PRECONDITION_FAILED.`;
}

export function artifactNameExistsProblem(
  held: Artifact,
  owner: string,
  upload: Artifact["kind"]
): string {
  const versions = held.versions ?? [];
  const newest = versions[versions.length - 1];
  const rule = convertsRoleArtifactToDocument(held, upload)
    ? roleDocumentConversionRule(held)
    : upload !== held.kind
      ? artifactKindConflictRule(held.kind, upload)
      : held.kind === "doc"
        ? ARTIFACT_NAME_EXISTS_RULE
        : fileNameExistsRule(held.kind, newest?.token !== undefined);
  if (newest === undefined) {
    return `${owner} already holds ${held.name} (slug ${held.slug}, kind ${held.kind}), which has no version yet and which ${actorText(held.created_by)} created. ${rule}`;
  }
  const authors = (newest.authors ?? []).map(actorText);
  const wroteIt = authors.length === 0 ? actorText(held.created_by) : authors.join(" and ");
  return `${owner} already holds ${held.name} (slug ${held.slug}, kind ${held.kind}) at version ${newest.number}, which ${wroteIt} wrote. ${rule}`;
}
