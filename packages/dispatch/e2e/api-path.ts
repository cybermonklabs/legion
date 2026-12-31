export function apiPath(pathname: string): string | undefined {
  return /^\/api\/v[12]\/(.+)$/.exec(pathname)?.[1];
}

export function isApiPath(pathname: string): boolean {
  return apiPath(pathname) !== undefined;
}
