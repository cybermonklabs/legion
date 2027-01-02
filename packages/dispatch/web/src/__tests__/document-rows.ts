import { spyOn } from "bun:test";
import type {
  IssueReferenceSummary,
  IssueReferenceSummaryDocument,
  Version,
} from "@legion/contracts";
import type { ArtifactReadV2, ArtifactsV2, PageOfVersion } from "@legion/contracts/dispatch-api-v2";
import { http, type RequestHandler } from "msw";

import { versionsNewestFirst } from "../api/artifact-version";
import { ApiError, api } from "../api/client";
import type { Artifact, ArtifactV2 } from "../api/types";

export function documentRow({ versions, ...record }: Artifact): ArtifactV2 {
  const newest = [...(versions ?? [])].sort((left, right) => left.number - right.number).at(-1);
  return {
    ...record,
    latest_version: newest?.number ?? null,
    latest_version_at: newest?.created_at ?? null,
    latest_version_size: newest?.size ?? null,
    unsettled: null,
    version_count: versions?.length ?? 0,
  };
}

/** The row of a project's document that a test names by what a reference shows of it. */
export function namedRow(
  shown: Pick<ArtifactV2, "id" | "name" | "slug"> & Partial<ArtifactV2>
): ArtifactV2 {
  return {
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    issue_key: null,
    kind: "doc",
    latest_version: 1,
    latest_version_at: "2026-09-10T00:00:00Z",
    latest_version_size: null,
    primary: false,
    project: "CORE",
    ref_key: `CORE/${shown.slug}`,
    session_id: null,
    unsettled: null,
    version_count: 1,
    ...shown,
  };
}

/** The page of these rows that a request asks for, as the list of documents answers it. */
export function listPage(
  rows: readonly ArtifactV2[],
  asked: { readonly limit?: number | undefined; readonly page_token?: string | undefined } = {}
): ArtifactsV2 {
  const { limit = 50, page_token = "0" } = asked;
  const end = Number(page_token) + limit;
  return {
    items: rows.slice(Number(page_token), end),
    next: end < rows.length ? `/api/v2/artifacts?limit=${limit}&page_token=${end}` : null,
    total: rows.length,
  };
}

export function listedRows(...documents: readonly Artifact[]): ArtifactsV2 {
  return listPage(documents.map(documentRow));
}

const VERSIONS_PAGE = 50;

export function versionsPage(document: Artifact, offset: number): PageOfVersion {
  const versions = versionsNewestFirst(document.versions);
  return {
    items: versions.slice(offset, offset + VERSIONS_PAGE),
    limit: VERSIONS_PAGE,
    offset,
    total: versions.length,
  };
}

/** Answers the page of a project's document: the row at the address's slug, and that document's
 *  versions, newest first, a page at a time. */
export function answerProjectDocuments(...documents: readonly Artifact[]) {
  const found = (is: (document: Artifact) => boolean): Artifact => {
    const document = documents.find(is);
    if (document !== undefined) return document;
    throw new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "no such document" });
  };
  return [
    spyOn(api, "getProjectArtifact").mockImplementation(async (_project, slug) =>
      documentRow(found((document) => document.slug === slug))
    ),
    spyOn(api, "listArtifactVersions").mockImplementation(async (id, offset) =>
      versionsPage(
        found((document) => document.id === id),
        offset
      )
    ),
  ];
}

function versionRecord(number: number): Version {
  return {
    authors: [],
    created_at: "2026-09-09T00:00:00Z",
    named: false,
    number,
    summary: null,
  };
}

export function fileVersion(number: number, mime = "application/json"): Version {
  return { ...versionRecord(number), mime, sha256: "sha256:file", size: 4 };
}

export function documentReadHandler(
  recordOf: (id: string) => Artifact | undefined
): RequestHandler {
  return http.get("/api/v2/artifacts/:id", ({ params, request }) => {
    const record = recordOf(String(params.id));
    if (record === undefined) {
      return Response.json(
        { code: "ARTIFACT_NOT_FOUND", error: `no artifact ${String(params.id)}` },
        { status: 404 }
      );
    }
    const query = new URL(request.url).searchParams;
    const include = query.getAll("include");
    const version = query.has("version") ? Number(query.get("version")) : undefined;
    const text =
      version === undefined
        ? { markdown: "", token: "sha256:empty", unsettled: true }
        : { markdown: "", unsettled: false, version };
    return Response.json({
      ...documentRow(record),
      ...(version === undefined ? {} : { selected_version: versionRecord(version) }),
      ...(include.includes("text") ? text : {}),
      ...(include.includes("blocks") ? { blocks: [] } : {}),
    } satisfies ArtifactReadV2);
  });
}

export function pictureDocument(slug: string): IssueReferenceSummaryDocument {
  return {
    id: `artifact-${slug}`,
    kind: "image",
    latest_version: 1,
    name: slug,
    primary: false,
    slug,
  };
}

export function issueSummary(
  documents: readonly IssueReferenceSummaryDocument[]
): IssueReferenceSummary {
  return {
    documents: [...documents],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  };
}
