// The code of every section of the Evals tab but the target cards (`laterSections.tsx`), in a
// module of its own so that the tab asks for it by a call a unit test can count: the tab loads it
// once the shell's later work goes (`LaterSection`, EvalsTab.tsx), never before the first paint.
import type * as Later from "./laterSections";

/** The code of every section but the target cards (`laterSections.tsx`). */
export type LaterSections = typeof Later;
let loading: Promise<LaterSections> | undefined;
/** That code, once it has loaded, so a section mounted after draws from it at once. */
let loaded: LaterSections | undefined;

/** Loads the code of every section but the target cards, once: a load that fails is tried again
 *  by the next section that asks. */
export function loadLaterSections(): Promise<LaterSections> {
  loading ??= import("./laterSections").then(
    (code) => {
      loaded = code;
      return code;
    },
    (error: unknown) => {
      loading = undefined;
      throw error;
    }
  );
  return loading;
}

/** That code, once it has loaded (`loadLaterSections`), and none before. */
export function loadedLaterSections(): LaterSections | undefined {
  return loaded;
}

/** Forgets that the code has loaded, for the unit tests: a row about when the tab asks for the
 *  code starts from a page that has not loaded it, whatever an earlier row of the same worker
 *  loaded. */
export function forgetLaterSections(): void {
  loading = undefined;
  loaded = undefined;
}
