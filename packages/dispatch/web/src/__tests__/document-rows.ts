import type { Artifact } from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { http, type RequestHandler } from "msw";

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
    const include = new URL(request.url).searchParams.getAll("include");
    return Response.json({
      ...documentRow(record),
      ...(include.includes("text") ? { markdown: "", token: "sha256:empty", unsettled: true } : {}),
      ...(include.includes("blocks") ? { blocks: [] } : {}),
    } satisfies ArtifactV2);
  });
}
