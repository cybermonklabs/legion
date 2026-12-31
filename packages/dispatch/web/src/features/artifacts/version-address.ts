import { routeUrl } from "../../api/paths";

export function artifactVersionUrl(
  artifactID: string,
  version: number,
  options: { download?: boolean } = {}
): string {
  return routeUrl(
    "/api/v2/artifacts/{id}/versions/{number}",
    { id: artifactID, number: version },
    options.download === true ? { download: true } : undefined
  );
}
