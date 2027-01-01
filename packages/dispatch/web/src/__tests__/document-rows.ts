import { http, type RequestHandler } from "msw";

import type { Artifact, ArtifactV2, IssueReferenceSummaryDocument, Version } from "../api/types";

const histories = new Map<string, readonly Version[]>();

export function forgetHistories(): void {
  histories.clear();
}

export function documentRow({ versions, ...record }: Artifact): ArtifactV2 {
  histories.set(record.id, versions ?? []);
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

export function pageOf<Row>(rows: readonly Row[], address: string) {
  const { searchParams } = new URL(address, "https://dispatch.test");
  const limit = Number(searchParams.get("limit") ?? 50);
  const offset = Number(searchParams.get("offset") ?? 0);
  return { items: rows.slice(offset, offset + limit), limit, offset, total: rows.length };
}

export function versionsHandler(
  recordOf: (id: string) => Artifact | undefined = () => undefined
): RequestHandler {
  return http.get("/api/v2/artifacts/:id/versions", ({ params, request }) => {
    const id = String(params.id);
    const versions = histories.get(id) ?? recordOf(id)?.versions;
    return versions === undefined || versions === null
      ? Response.json({ code: "ARTIFACT_NOT_FOUND", error: `no artifact ${id}` }, { status: 404 })
      : Response.json(
          pageOf(
            [...versions].sort((left, right) => left.number - right.number),
            request.url
          )
        );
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

export function pictureReads(...slugs: readonly string[]): RequestHandler[] {
  return [
    http.get("/api/v1/issues/:key/summary", ({ params }) =>
      Response.json({
        documents: slugs.map(pictureDocument),
        key: String(params.key),
        project: "CORE",
        status: "in_progress",
        title: String(params.key),
      })
    ),
    http.get("/api/v2/agents/:session/artifacts", ({ params, request }) => {
      const session = String(params.session);
      const slug = new URL(request.url).searchParams.get("slug") ?? "";
      const row = documentRow({
        created_at: "2026-09-09T00:00:00Z",
        created_by: { id: session, kind: "session" },
        id: `artifact-${slug}`,
        issue_key: null,
        kind: "image",
        name: slug,
        primary: false,
        project: "",
        ref_key: `agent/${session}/${slug}`,
        session_id: session,
        slug,
        versions: [],
      });
      return Response.json(pageOf([row], request.url));
    }),
  ];
}
