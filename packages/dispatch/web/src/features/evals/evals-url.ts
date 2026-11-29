// The Evals tab's header state, read from and written to the URL, so a shared link opens the same
// window, compare range, repositories and brush (dispatch://INFRA-2918/artifact/plan-md, D2,
// D8). The window is the Delivery page's (`window`, or `from` and `to`), so an old `/delivery`
// link keeps it through the redirect; the compare range is `compare=off` or `compare_from` and
// `compare_to`, and names nothing for the default, the days before the window; each repository is
// a `repo`; the merge timeline's brush is the Delivery page's `ws` and `we`.
import { useCallback, useEffect, useMemo } from "react";

import {
  useAddressParams,
  useAddressUpdate,
  useRepeatableAddressParams,
} from "../../lib/page-address";
import {
  type CompareChoice,
  DEFAULT_WINDOW_PRESET,
  hasMalformedWindowParams,
  readCompare,
  readRepos,
  readWindow,
  type WindowChoice,
} from "../delivery/lib/window";

/** A span of the window a drag on the merge timeline set (`ws`/`we`): the timeline draws its rows
 *  of that span, and the target cards read the whole UTC days it touches (decision 3). */
export interface BrushWindow {
  readonly start: string;
  readonly end: string;
}

export interface EvalsUrlState {
  readonly window: WindowChoice;
  readonly compare: CompareChoice;
  /** The repositories whose day rows every number folds in place of the project's own; none,
   *  the project's. The merge timeline's Repository facet is the same parameter. */
  readonly repos: readonly string[];
  /** The merge timeline's brush; null for none. */
  readonly brush: BrushWindow | null;
}

const REPO_PARAM = ["repo"] as const;
/** The parameters `readCompare` and `readWindow` read. */
const COMPARE_PARAMS = ["compare", "compare_from", "compare_to"] as const;
const WINDOW_PARAMS = ["from", "to", "window"] as const;

/** The header's state and its one writer, which replaces the URL's entry rather than pushing one.
 *  Each part is memoized on its own parameters' values, so a render after a write of any other
 *  parameter (a search keystroke, a facet, the brush) hands the tab's views the same state and
 *  subscribes nothing again. A window or a compare range the URL names malformed is dropped from
 *  it, as the Delivery page dropped a malformed window. */
export function useEvalsUrlState(): [EvalsUrlState, (next: EvalsUrlState) => void] {
  const searchParams = useAddressParams();
  const update = useAddressUpdate();
  const malformedWindow = hasMalformedWindowParams(searchParams);
  const compareKey = JSON.stringify(COMPARE_PARAMS.map((name) => searchParams.get(name)));
  // biome-ignore lint/correctness/useExhaustiveDependencies: `compareKey` is the trigger: `readCompare` reads only those parameters
  const compare = useMemo(() => readCompare(searchParams), [compareKey]);
  const malformedCompare =
    (searchParams.has("compare_from") || searchParams.has("compare_to")) &&
    compare.kind !== "custom";
  useEffect(() => {
    if (!malformedWindow && !malformedCompare) return;
    update((params) => {
      if (malformedWindow) {
        params.delete("from");
        params.delete("to");
        params.delete("window");
      }
      if (malformedCompare) {
        params.delete("compare_from");
        params.delete("compare_to");
      }
      return params;
    });
  }, [malformedWindow, malformedCompare, update]);
  const windowKey = JSON.stringify(WINDOW_PARAMS.map((name) => searchParams.get(name)));
  // biome-ignore lint/correctness/useExhaustiveDependencies: `windowKey` is the trigger: `readWindow` reads only those parameters
  const windowChoice = useMemo(() => readWindow(searchParams), [windowKey]);
  const { repo } = useRepeatableAddressParams(REPO_PARAM);
  const repoKey = JSON.stringify(repo);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `repoKey` is the trigger: `readRepos` reads only those values, which a new array of the same values keeps
  const repos = useMemo(() => readRepos(searchParams), [repoKey]);
  const ws = searchParams.get("ws");
  const we = searchParams.get("we");
  const brush = useMemo(
    () =>
      ws === null || we === null || !(Date.parse(we) > Date.parse(ws))
        ? null
        : { start: ws, end: we },
    [ws, we]
  );
  const state = useMemo(
    () => ({ window: windowChoice, compare, repos, brush }),
    [windowChoice, compare, repos, brush]
  );

  const setState = useCallback(
    (next: EvalsUrlState) => {
      update((params) => {
        if (next.window.kind === "custom") {
          params.set("from", next.window.from);
          params.set("to", next.window.to);
          params.delete("window");
        } else {
          params.delete("from");
          params.delete("to");
          if (next.window.preset === DEFAULT_WINDOW_PRESET) params.delete("window");
          else params.set("window", next.window.preset);
        }
        params.delete("compare");
        params.delete("compare_from");
        params.delete("compare_to");
        if (next.compare.kind === "off") params.set("compare", "off");
        if (next.compare.kind === "custom") {
          params.set("compare_from", next.compare.from);
          params.set("compare_to", next.compare.to);
        }
        params.delete("repo");
        for (const name of next.repos) params.append("repo", name);
        if (next.brush === null) {
          params.delete("ws");
          params.delete("we");
        } else {
          params.set("ws", next.brush.start);
          params.set("we", next.brush.end);
        }
        return params;
      });
    },
    [update]
  );
  return [state, setState];
}
