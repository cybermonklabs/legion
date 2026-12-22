/** The address of one version's bytes. */
export function artifactVersionUrl(
  artifactID: string,
  version: number,
  // Links only: the server answers no-cache there, and a document as its Markdown file;
  // pictures keep the year-long cache.
  options: { download?: boolean } = {}
): string {
  const url = `/api/v1/artifacts/${encodeURIComponent(artifactID)}/versions/${version}`;
  return options.download === true ? `${url}?download=true` : url;
}
