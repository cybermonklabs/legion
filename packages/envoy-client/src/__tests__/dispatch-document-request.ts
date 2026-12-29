function metadataQuery(
  params: URLSearchParams,
  collectionOwner?: string,
  legacy = false
): boolean {
  // A cut selects the snapshot. Inventory flags select rows, not their contents.
  let allowed = params.get("as_of") ? 1 : 0;
  if (
    (collectionOwner === "issues" || collectionOwner === "projects") &&
    params.get("include_deleted") === "true"
  ) {
    allowed += 1;
  }
  if (collectionOwner === "projects" && legacy && params.get("unlinked") === "true") {
    allowed += 1;
  }
  if (collectionOwner === "projects" && !legacy && params.has("issue")) {
    if (
      params.get("issue") !== "none" ||
      params.get("limit") !== "200" ||
      !/^(0|[1-9][0-9]*)$/.test(params.get("offset") ?? "") ||
      params.has("as_of")
    ) {
      return false;
    }
    allowed += 3 + Number(params.has("reference"));
  }
  // Count each allowed key once so that repeated keys are unsafe too.
  return params.size === allowed;
}

function pathSegment(value = ""): string {
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

export function classifyArtifactRequest(
  method: string,
  url: URL
): { kind: "artifact" | "socket"; id: string | undefined; metadata: boolean } | undefined {
  // ServeMux cleans separators in the escaped path, then unescapes each segment separately.
  const segments = url.pathname
    .replace(/\/{2,}/g, "/")
    .slice(1)
    .split("/")
    .map(pathSegment);
  const [api, version, resource, id] = segments;
  if (api === "ws" && version === "doc" && segments.length >= 3) {
    return { kind: "socket", id: resource || undefined, metadata: false };
  }
  if (api !== "api" || (version !== "v1" && version !== "v2") || !id) return undefined;
  if (resource === "artifacts") {
    return {
      kind: "artifact",
      id,
      metadata: method === "GET" && segments.length === 4 && metadataQuery(url.searchParams),
    };
  }
  if (
    (resource !== "issues" && resource !== "projects" && resource !== "agents") ||
    segments[4] !== "artifacts"
  ) {
    return undefined;
  }
  const collection = segments.length === 5;
  // Only v1 mounts a named artifact beneath an owner's collection.
  const named = version === "v1" && segments.length === 6 && Boolean(segments[5]);
  return {
    kind: "artifact",
    id: undefined,
    metadata:
      method === "GET" &&
      (collection || named) &&
      metadataQuery(url.searchParams, collection ? resource : undefined, version === "v1"),
  };
}

export async function serveFixtureRequest(
  request: Request,
  answer: (request: Request) => Response | Promise<Response>
): Promise<Response> {
  // Synthetic responses have no native redirect handling. Send each follow through the recorder.
  for (let redirects = 0; ; redirects += 1) {
    const replay =
      request.redirect === "follow" && request.body !== null ? request.clone() : request;
    const response = await answer(request);
    if (request.redirect === "manual" || ![301, 302, 303, 307, 308].includes(response.status)) {
      return response;
    }
    if (request.redirect === "error") throw new TypeError("Fixture request refused a redirect");
    const location = response.headers.get("location");
    if (location === null) return response;
    if (redirects === 20) throw new TypeError("Fixture request exceeded the redirect limit");
    const target = new URL(location, request.url);
    if (target.protocol !== "http:" && target.protocol !== "https:") {
      throw new TypeError(`Fixture request cannot follow ${target.protocol}`);
    }
    const toGet =
      ((response.status === 301 || response.status === 302) && request.method === "POST") ||
      (response.status === 303 && request.method !== "GET" && request.method !== "HEAD");
    request = new Request(target, {
      method: toGet ? "GET" : replay.method,
      body: toGet ? null : replay.body,
      headers: replay.headers,
      signal: replay.signal,
      redirect: replay.redirect,
    });
  }
}

export function projectDocumentInventory(project: string, reference?: string, offset = 0): string {
  const query = new URLSearchParams({ issue: "none" });
  if (reference !== undefined) {
    query.set("reference", reference);
    query.set("include_deleted", "true");
  }
  query.set("limit", "200");
  query.set("offset", String(offset));
  return `/api/v2/projects/${project}/artifacts?${query}`;
}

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
