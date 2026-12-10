import { rumMark, rumTracking } from "./rum";
import {
  DELIBERATE_DELETE_MARK,
  type DeliberateDeleteCase,
  type RumMarkContexts,
} from "./timing-contract";

export { DELIBERATE_DELETE_MARK, type DeliberateDeleteCase } from "./timing-contract";

/** The log checks `enabled()` before reporting each delete of another writer's content. */
export interface DeliberateDeleteReporter {
  enabled(): boolean;
  report(kind: DeliberateDeleteCase): void;
}

type ContextBuilder = (
  kind: DeliberateDeleteCase
) => RumMarkContexts[typeof DELIBERATE_DELETE_MARK];

/** The context builder is a test seam for proving that disabled monitoring builds nothing. */
export function createDeliberateDeleteReporter(
  buildContext: ContextBuilder = (kind) => ({ case: kind })
): DeliberateDeleteReporter {
  return {
    enabled: () => rumTracking(),
    report(kind) {
      // Recheck before allocating even if the caller already checked `enabled()`.
      if (!rumTracking()) return;
      rumMark(DELIBERATE_DELETE_MARK, buildContext(kind));
    },
  };
}
