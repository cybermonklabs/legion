import type { DeliberateDeleteReporter } from "@legion/proof-editor";
import { rumMark, rumTracking } from "./rum";
import { DELIBERATE_DELETE_MARK, type RumMarkContexts } from "./timing-contract";

/** A report as the editor makes it: the case, and for an alignment fallback the two lengths. */
type DeliberateDeleteReport = Parameters<DeliberateDeleteReporter["report"]>;
type DeliberateDeleteContext = RumMarkContexts[typeof DELIBERATE_DELETE_MARK];

/** The mark's context of `report`. A case the editor adds and this does not name fails the
 *  typecheck here, before the mark sends a case its contract does not declare. */
function contextOf(...[kind, lengths]: DeliberateDeleteReport): DeliberateDeleteContext {
  switch (kind) {
    case "fresh-character":
    case "paste":
    case "answer-bound":
    case "no-marker-reconnect":
    case "relay-race-withheld":
      return { case: kind };
    case "alignment-fallback":
      return { case: kind, element_length: lengths[0], target_length: lengths[1] };
  }
}

type ContextBuilder = (...report: DeliberateDeleteReport) => DeliberateDeleteContext;

/** The editor checks `enabled()` before reporting each delete of another writer's content, each
 *  replaced element that takes the fallback above the alignment's size bound, and each reading it
 *  makes with no carry. The context builder is a test seam for proving that disabled monitoring
 *  builds nothing. */
export function createDeliberateDeleteReporter(
  buildContext: ContextBuilder = contextOf
): DeliberateDeleteReporter {
  return {
    enabled: () => rumTracking(),
    report(...report) {
      // Recheck before allocating even if the caller already checked `enabled()`.
      if (!rumTracking()) return;
      rumMark(DELIBERATE_DELETE_MARK, buildContext(...report));
    },
  };
}
