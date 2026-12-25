function metadataQuery(params: URLSearchParams, collectionOwner?: string, legacy = false): boolean {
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
): { id: string | undefined; metadata: boolean } | undefined {
  // Dispatch's route matcher unescapes each segment without turning an encoded slash into a separator.
  const segments = url.pathname.slice(1).split("/");
  const [api, version, resource] = segments.slice(0, 3).map(pathSegment);
  const id = segments[3];
  if (api !== "api" || (version !== "v1" && version !== "v2") || !id) return undefined;
  if (resource === "artifacts") {
    return {
      id,
      metadata: method === "GET" && segments.length === 4 && metadataQuery(url.searchParams),
    };
  }
  if (
    (resource !== "issues" && resource !== "projects" && resource !== "agents") ||
    pathSegment(segments[4]) !== "artifacts"
  ) {
    return undefined;
  }
  const collection = segments.length === 5;
  return {
    id: undefined,
    metadata:
      method === "GET" &&
      (collection || (segments.length === 6 && Boolean(segments[5]))) &&
      metadataQuery(url.searchParams, collection ? resource : undefined, version === "v1"),
  };
}
