export function apiPath(pathname: string): string | undefined {
  return /^\/api\/(?:v[12]|internal)\/(.+)$/.exec(pathname)?.[1];
}

export function issueKeyOf(request: string): string | undefined {
  const path = apiPath(request.split("?", 1)[0] ?? "") ?? "";
  return /^issues\/([^/]+)(\/summary)?$/.exec(path)?.[1];
}

export function isApiPath(pathname: string): boolean {
  return apiPath(pathname) !== undefined;
}
