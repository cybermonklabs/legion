import { itemOfBlock } from "./block-reference";
import type { DispatchReferenceRoute } from "./routes";
import { referenceTargetKind } from "./target-id";

/**
 * Whether the text a reference to `route` resolves to - what its card and its hover card draw -
 * is a whole stored text (`TextExtent.wholeText`), read past the one byte order mark it may start
 * with, as the server reads the text it answers for the target (`blockTextIsAPiece` in
 * `packages/envoy/internal/dispatch/api/reference_targets.go`). A block of a document, cut from
 * its document's markdown, and a block of a comment's or a message's body are pieces cut from
 * inside a whole text, whose leading U+FEFF is their first character. A part of an ask - its
 * question, an option or its answer - is a whole text, though a reference names it as a block of
 * its ask, and so is the text of every target that is no block.
 */
export function targetTextIsWhole(route: DispatchReferenceRoute): boolean {
  return referenceTargetKind(route) !== "block" || itemOfBlock(route)?.kind === "ask";
}
