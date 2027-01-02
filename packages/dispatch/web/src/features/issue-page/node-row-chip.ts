import type { DispatchReferenceRoute } from "../refs/routes";
import { referenceTargetKind } from "../refs/target-id";
import { CHIP_LIMIT, chipWords } from "./chip-words";
import { NODE_REFERENCES_WORDS, PRESET_NAMES } from "./page-words";

export function documentWord(
  route: DispatchReferenceRoute | undefined,
  issue: string | undefined
): string | undefined {
  if (route === undefined || referenceTargetKind(route) === "block") return undefined;
  switch (route.kind) {
    case "agent-artifact":
    case "artifact":
    case "document":
    case "spec":
      return kindWord(route, issue);
    default:
      return undefined;
  }
}

export function kindWord(route: DispatchReferenceRoute, issue: string | undefined): string {
  const { kinds } = NODE_REFERENCES_WORDS;
  switch (route.kind) {
    case "agent-session":
      return kinds.session;
    case "ask":
    case "comment":
    case "component":
    case "message":
    case "person":
    case "role":
      return kinds[route.kind];
    case "document":
      return kinds[route.item?.kind ?? "artifact"];
    case "spec":
      return route.key === issue ? PRESET_NAMES.spec : kinds.artifact;
    case "agent-artifact":
    case "artifact":
      return kinds.artifact;
    case "requirement":
    case "check":
      return kinds[route.kind];
    default:
      return route.key;
  }
}

export { CHIP_LIMIT, chipWords };
