import { cutText } from "@legion/contracts/text-cut";

import type { DispatchReferenceRoute } from "../refs/routes";
import { referenceTargetKind } from "../refs/target-id";
import { NODE_REFERENCES_WORDS, PRESET_NAMES } from "./page-words";

export const CHIP_LIMIT = 32;

const TRAILING_MARKS = /[\s,;:.!?·–—-]+$/u;

export function chipWords(name: string, limit: number = CHIP_LIMIT): string {
  const whole = name.replace(/\s+/gu, " ").trim();
  if (whole.length <= limit) return whole;
  const room = limit - 1;
  const window = whole.slice(0, room + 1);
  const space = window.lastIndexOf(" ");
  const kept = space <= 0 ? cutText(whole, room) : whole.slice(0, space);
  const words = kept.replace(TRAILING_MARKS, "");
  return `${words === "" ? kept : words}…`;
}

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
    case "activity":
    case "agent-session":
    case "artifacts":
    case "ask":
    case "check":
    case "children":
    case "collaborators":
    case "comment":
    case "component":
    case "conversation":
    case "dashboard":
    case "decisions":
    case "handoff":
    case "issue":
    case "message":
    case "person":
    case "plan":
    case "requirement":
    case "role":
    case "steps":
    case "threads":
    case "verification":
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
    case "activity":
    case "artifacts":
    case "children":
    case "collaborators":
    case "conversation":
    case "dashboard":
    case "decisions":
    case "handoff":
    case "issue":
    case "plan":
    case "steps":
    case "threads":
    case "verification":
      return route.key;
  }
}
