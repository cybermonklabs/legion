/** One page of GET /api/v2/projects/{key}/artifacts over rows, as a Dispatch fixture answers it. */
export function projectDocumentPage<
  Row extends {
    readonly id: string;
    readonly slug: string;
    readonly name: string;
    readonly deleted_at?: string | null;
    readonly versions?:
      | readonly {
          readonly number?: number;
          readonly created_at?: string;
          readonly size?: number;
        }[]
      | null;
  },
>(url: URL, rows: readonly Row[]): Response {
  const reference = url.searchParams.get("reference");
  const includeDeleted = url.searchParams.get("include_deleted") === "true";
  const limit = Number(url.searchParams.get("limit"));
  const offset = Number(url.searchParams.get("offset"));
  const matches = rows.filter(
    (row) =>
      (includeDeleted || row.deleted_at === undefined || row.deleted_at === null) &&
      (reference === null || [row.id, row.slug, row.name].includes(reference))
  );
  return Response.json({
    items: matches.slice(offset, offset + limit).map(({ versions, ...row }) => ({
      ...row,
      latest_version: versions?.at(-1)?.number ?? null,
      latest_version_at: versions?.at(-1)?.created_at ?? null,
      latest_version_size: versions?.at(-1)?.size ?? null,
      version_count: versions?.length ?? 0,
      unsettled: null,
    })),
    limit,
    offset,
    total: matches.length,
  });
}
