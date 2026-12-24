import { itemOfBlock } from "./block-reference";
import type { DispatchReferenceRoute } from "./routes";
import { referenceTargetKind } from "./target-id";

export function targetTextIsWhole(route: DispatchReferenceRoute): boolean {
  return referenceTargetKind(route) !== "block" || itemOfBlock(route)?.kind === "ask";
}
