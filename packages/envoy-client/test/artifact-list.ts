import type { ArtifactBlock, ArtifactV2 } from "@legion/contracts/dispatch-api-v2";

const ARTIFACT_LIST = "/api/v2/artifacts";

export function listsArtifacts({ pathname, search }: URL, method = "GET"): boolean {
  return method === "GET" && pathname === ARTIFACT_LIST && search !== "";
}

export interface HeldArtifact {
  readonly id: string;
  readonly slug: string;
  readonly name?: string;
  readonly kind?: string;
  readonly issue_key?: string | null;
  readonly project?: string;
  readonly session_id?: string | null;
  readonly deleted_at?: string;
  readonly deleted_by?: unknown;
  readonly retired?: boolean;
  readonly versions?: readonly object[] | null;
}

interface HeldVersion {
  readonly number: number;
  readonly created_at?: string;
  readonly size?: number;
}

const PAGE_KEYS = ["slug", "as_of", "limit", "page_token"];

const LIST_KEYS: Readonly<Record<string, readonly string[]>> = {
  issue: [...PAGE_KEYS, "include_deleted", "include"],
  project: [...PAGE_KEYS, "include_deleted", "include", "issue", "reference"],
  agent: PAGE_KEYS,
};

export function artifactRow({ versions, ...artifact }: HeldArtifact): ArtifactV2 {
  if (versions === undefined) return artifact as ArtifactV2;
  const held = [...(versions ?? [])] as HeldVersion[];
  const newest = held.sort((a, b) => a.number - b.number).at(-1);
  return {
    ...artifact,
    latest_version: newest?.number ?? null,
    latest_version_at: newest?.created_at ?? null,
    latest_version_size: newest?.size ?? null,
    version_count: held.length,
    unsettled: null,
  } as ArtifactV2;
}

export function heldArtifactAnswer(url: URL, held: readonly HeldArtifact[]): Response | undefined {
  if (listsArtifacts(url)) return artifactListAnswer(url, held);
  const artifact = held.find(({ id }) => url.pathname === `/api/v2/artifacts/${id}`);
  if (artifact === undefined) return undefined;
  const asked = url.searchParams.get("version");
  const row = artifactRow(artifact);
  if (asked === null) return Response.json(row);
  const version = (artifact.versions ?? []).find(
    (candidate) => (candidate as HeldVersion).number === Number(asked)
  );
  return version === undefined
    ? Response.json({ code: "VERSION_NOT_FOUND", error: `no version ${asked}` }, { status: 404 })
    : Response.json({ ...row, selected_version: version });
}

function refused(code: string, error: string): Response {
  return Response.json({ code, error }, { status: 400 });
}

export function artifactListAnswer(
  url: URL,
  held: readonly HeldArtifact[],
  blocks: Readonly<Record<string, readonly ArtifactBlock[]>> = {}
): Response {
  const query = url.searchParams;
  const owner = ["project", "issue", "agent"].find((name) => query.has(name)) ?? "";
  const key = query.get(owner);
  const unfit = [...query.keys()].find(
    (name) => name !== owner && !LIST_KEYS[owner]?.includes(name)
  );
  if (unfit !== undefined) {
    return refused("INVALID_INPUT", `${unfit} does not go with ${owner}`);
  }
  const slug = query.get("slug");
  const reference = query.get("reference");
  if (reference !== null && query.has("as_of")) {
    return refused("AS_OF_NOT_SERVED", "a project's list at a past time looks no reference up");
  }
  const withBlocks = query.get("include") === "blocks";
  const limit = Number(query.get("limit") ?? (withBlocks ? 20 : 50));
  if (limit > (withBlocks ? 20 : 200)) {
    return refused("INVALID_INPUT", "limit is past the most rows of a page");
  }
  const start = Number(query.get("page_token") ?? 0);
  const ownerless = (row: ArtifactV2) =>
    row.issue_key === undefined && row.project === undefined && row.session_id === undefined;
  const owned = (row: ArtifactV2) => {
    if (owner === "agent") return row.session_id === key;
    if (owner === "issue") return row.issue_key === key;
    return row.project === key && (!query.has("issue") || (row.issue_key ?? null) === null);
  };
  const rows = held
    .map(artifactRow)
    .filter((row) => ownerless(row) || owned(row))
    .filter((row) => query.get("include_deleted") === "true" || row.deleted_at === undefined)
    .filter((row) => {
      if (slug !== null && row.slug === slug) return true;
      if (row.retired === true) return false;
      if (slug === null) return true;
      return owner !== "agent" && (row.kind ?? "doc") === "doc" && row.name === slug;
    })
    .filter((row) => reference === null || [row.id, row.slug, row.name].includes(reference));
  const end = start + limit;
  const behind = new URL(url);
  behind.searchParams.set("page_token", String(end));
  return Response.json({
    items: rows.slice(start, end).map((row) => {
      const listed = blocks[row.id];
      return withBlocks && listed !== undefined ? { ...row, blocks: listed } : row;
    }),
    total: rows.length,
    next: end < rows.length ? `${behind.pathname}${behind.search}` : null,
  });
}
