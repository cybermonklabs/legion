function readOf(request: URL | RequestInfo, include: string) {
  const { pathname, searchParams } = new URL(
    request instanceof Request ? request.url : String(request)
  );
  const id = /^\/api\/v2\/artifacts\/([^/]+)$/.exec(pathname)?.[1];
  return id !== undefined && searchParams.get("include")?.split(",").includes(include) === true
    ? { id, version: searchParams.get("version") }
    : undefined;
}

export function textReadOf(request: URL | RequestInfo): string | undefined {
  const read = readOf(request, "text");
  return read?.version === null ? read.id : undefined;
}

export function versionReadOf(request: URL | RequestInfo): string | undefined {
  const read = readOf(request, "text");
  return read === undefined || read.version === null ? undefined : `${read.id}@${read.version}`;
}

export function versionRead(
  version: Readonly<Record<string, unknown>> & { readonly number: number },
  markdown?: string,
  latest = version.number
) {
  return {
    latest_version: latest,
    selected_version: version,
    ...(markdown === undefined ? {} : { markdown }),
  };
}

export function versionPage<Version>(versions: readonly Version[], request: URL | RequestInfo) {
  const { searchParams } = new URL(request instanceof Request ? request.url : String(request));
  const limit = Number(searchParams.get("limit"));
  const sorted = searchParams.get("sort") === "-number" ? [...versions].reverse() : versions;
  return {
    items: sorted.slice(0, limit),
    limit,
    offset: 0,
    total: versions.length,
  };
}
