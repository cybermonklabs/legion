export function apiPath(pathname: string): string | undefined {
  return /^\/api\/(?:v[12]|internal)\/(.+)$/.exec(pathname)?.[1];
}

export function issueKeysOf(request: string): string[] {
  const { pathname, searchParams } = new URL(request, "http://request.invalid");
  const path = apiPath(pathname) ?? "";
  if (path === "issues") return searchParams.getAll("key");
  const key = /^issues\/([^/]+)(\/artifacts)?$/.exec(path);
  if (key?.[1] === undefined || (key[2] !== undefined && !searchParams.has("slug"))) return [];
  return [decodeURIComponent(key[1])];
}

export function isApiPath(pathname: string): boolean {
  return apiPath(pathname) !== undefined;
}
