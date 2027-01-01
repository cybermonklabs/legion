export function versionPath(id: string, version: number): string {
  return `/api/v2/artifacts/${encodeURIComponent(id)}/versions/${version}`;
}

export function readsDocument(
  { pathname, searchParams }: URL,
  id: string,
  include: readonly string[] = []
): boolean {
  return (
    pathname === `/api/v2/artifacts/${encodeURIComponent(id)}` &&
    searchParams.getAll("include").join(",") === include.join(",")
  );
}

export function readsIssueDocument(
  { pathname, searchParams }: URL,
  key: string,
  slug: string
): boolean {
  return (
    pathname === `/api/v2/issues/${encodeURIComponent(key)}/artifacts` &&
    searchParams.get("slug") === slug
  );
}

export const readsBlocks = (url: URL, id: string) => readsDocument(url, id, ["blocks"]);
