export function textReadOf(request: URL | RequestInfo): string | undefined {
  const { pathname, searchParams } = urlOf(request);
  const id = /^\/api\/v2\/artifacts\/([^/]+)$/.exec(pathname)?.[1];
  return searchParams.get("include")?.split(",").includes("text") === true ? id : undefined;
}

export function blocksReadOf(request: URL | RequestInfo): string | undefined {
  const { pathname, search } = urlOf(request);
  return search === "?include=blocks"
    ? /^\/api\/v2\/artifacts\/([^/]+)$/.exec(pathname)?.[1]
    : undefined;
}

export function slugReadOf(request: URL | RequestInfo): string | undefined {
  const { pathname, searchParams } = urlOf(request);
  const owner = /^\/api\/v2\/((?:agents|issues|projects)\/[^/]+)\/artifacts$/.exec(pathname)?.[1];
  const slug = searchParams.get("slug");
  return owner === undefined || slug === null ? undefined : `${owner}/${slug}`;
}

function urlOf(request: URL | RequestInfo): URL {
  return new URL(request instanceof Request ? request.url : String(request));
}
