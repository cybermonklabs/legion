export function artifactVersionUrl(
  artifactID: string,
  version: number,
  options: { download?: boolean } = {}
): string {
  const url = `/api/v2/artifacts/${encodeURIComponent(artifactID)}/versions/${version}`;
  return options.download === true ? `${url}?download=true` : url;
}
