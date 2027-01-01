import { routeUrl } from "../../api/paths";

export function artifactVersionUrl(artifactID: string, version: number): string {
  return routeUrl("/api/v2/documents/{id}", { id: artifactID }, { version, raw: true });
}
