import { cutText } from "@legion/contracts/text-cut";

import type { DispatchReferenceRoute } from "../refs/routes";
import { referenceTargetKind } from "../refs/target-id";
import { NODE_TYPE_NAMES, PRESET_NAMES } from "./page-words";

export const CHIP_LIMIT = 32;

const TRAILING_MARKS = /[\s,;:.!?·–—-]+$/u;

export function chipWords(name: string): string {
  const whole = name.replace(/\s+/gu, " ").trim();
  if (whole.length <= CHIP_LIMIT) return whole;
  const room = CHIP_LIMIT - 1;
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
  return route === undefined || referenceTargetKind(route) === "block"
    ? undefined
    : heldDocumentWord(route, issue);
}

export function kindWord(
  route: DispatchReferenceRoute,
  issue: string | undefined
): string | undefined {
  switch (route.kind) {
    case "ask":
    case "comment":
    case "component":
    case "message":
      return NODE_TYPE_NAMES[route.kind];
    default:
      return heldDocumentWord(route, issue);
  }
}

function heldDocumentWord(
  route: DispatchReferenceRoute,
  issue: string | undefined
): string | undefined {
  if (route.kind === "spec") {
    return route.key === issue ? PRESET_NAMES.spec : NODE_TYPE_NAMES.document;
  }
  return route.kind === "artifact" || route.kind === "document" || route.kind === "agent-artifact"
    ? NODE_TYPE_NAMES.document
    : undefined;
}
