/** Matchers for the reads a row holds, refuses or rewrites with `page.route`, which `/api/v2` writes
 *  as a member of one route's `include` where `/api/v1` gave the read a route of its own. */

/** A document's blocks: `GET /api/v2/artifacts/{id}?include=blocks` (`getArtifactBlocks`), of the
 *  document `artifactId` names, or of any document when it names none. */
export function isBlocksRead(url: URL, artifactId?: string): boolean {
  return (
    (artifactId === undefined
      ? /^\/api\/v2\/artifacts\/[^/]+$/.test(url.pathname)
      : url.pathname === `/api/v2/artifacts/${artifactId}`) &&
    url.searchParams.getAll("include").includes("blocks")
  );
}

/** An issue's summary, the read a reference to it draws its status mark from:
 *  `GET /api/v2/issues/{key}` with no `include` (`getIssueSummary`, `web/src/api/client.ts`). The
 *  page's read of the issue's details names an `include`, so this matcher leaves it out. */
export function isIssueSummaryRead(url: URL): boolean {
  return /^\/api\/v2\/issues\/[^/]+$/.test(url.pathname) && !url.searchParams.has("include");
}
