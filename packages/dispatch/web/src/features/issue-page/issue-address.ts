import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import type { Preset } from "./page-words";

export interface AddressedItem {
  readonly id: string;
  readonly inDocument: boolean;
  readonly kind: "ask" | "comment" | "mark";
}

export function presetPath(key: string, preset: Preset): string {
  return buildIssuePath({ key, kind: preset });
}

function pinsVersion(route: IssueRoute, query: URLSearchParams): boolean {
  return (
    (route.kind === "artifact" && route.version !== undefined) ||
    /^[1-9]\d*$/.test(query.get("v") ?? "")
  );
}

export function addressedItem(
  route: IssueRoute,
  search: string,
  specSlug: string | undefined
): AddressedItem | undefined {
  if (route.kind === "ask" || route.kind === "comment" || route.kind === "message") {
    return { id: route.id, inDocument: false, kind: route.kind === "ask" ? "ask" : "comment" };
  }
  const query = new URLSearchParams(search);
  const item = itemFromSearch(search) ?? undefined;
  const document =
    route.kind === "artifact" ? route.slug : route.kind === "spec" ? specSlug : undefined;
  if (document !== undefined) {
    if (item !== undefined && pinsVersion(route, query)) return { ...item, inDocument: true };
    const mark = query.get("mark") ?? "";
    if (mark !== "") return { id: mark, inDocument: true, kind: "mark" };
  }
  return item === undefined ? undefined : { ...item, inDocument: false };
}
