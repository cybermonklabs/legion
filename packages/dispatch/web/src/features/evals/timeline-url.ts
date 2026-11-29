// The merge timeline's facets, search and view, read from and written to the URL under the keys
// the Delivery page gave them, so an old `/delivery` link keeps them through the redirect
// (dispatch://INFRA-2918/artifact/plan-md, D8; decision 2): each facet's repeatable key
// (`FACET_KEYS`), the search `q`, `colorBy`, `lanes=1`, `mode=list` and each `agents` value. The
// Repository facet's key, `repo`, is the header's repository filter too (`evals-url.ts`), so a
// pick of it sets the repository every number reads (decision 3).
import { useCallback, useMemo } from "react";

import { useSettled } from "../../hooks/useSettled";
import {
  choiceParam,
  flagParam,
  repeatedParam,
  useAddressParams,
  useAddressUpdate,
  useRepeatableAddressParams,
} from "../../lib/page-address";
import { COLOR_FACET_OPTIONS, type ColorFacet } from "../delivery/lib/colorScale";
import { FACET_KEYS, FACET_PARAMS, type Filters, priorityValues } from "../delivery/lib/facets";

/** The colour-by facet, `repo` where the URL names none, as the prototype does. */
const COLOR_BY = choiceParam<ColorFacet>(
  COLOR_FACET_OPTIONS.map((option) => option.value),
  "repo"
);
/** The Swimlanes switch, `lanes=1`. */
const LANES = flagParam();
/** The chart or the list, `mode=list`. */
const MODE = choiceParam<TimelineMode>(["timeline", "list"], "timeline");
/** A repeatable parameter: each facet's, and the Parent agent values'. */
const VALUES = repeatedParam();

/** The repeatable URL parameter that names the Parent agent values given their own colour and
 *  lane, kept apart from the facet filters, which narrow the rows. */
const AGENTS_PARAM = ["agents"] as const;

/** How the timeline shows its rows: the chart (`timeline`, with its graph and its table) or the
 *  merged pull request list. */
export type TimelineMode = "timeline" | "list";

/** The facet the merges are coloured by, whether the chart splits them into one column per value,
 *  the chart or the list, and, coloured by Parent agent, the values chosen to have their own
 *  colour and lane. */
export interface TimelineView {
  readonly colorBy: ColorFacet;
  readonly lanes: boolean;
  readonly mode: TimelineMode;
  readonly agents: readonly string[];
}

export interface TimelineUrlState {
  readonly filters: Filters;
  readonly view: TimelineView;
}

/** The query `GET /api/v1/projects/{key}/timeline` takes for `filters` and `search`, without its
 *  window and its limit: the search as `q`, then each facet value under its own key. */
export function timelineQuery(filters: Filters, search: string): string {
  const params = new URLSearchParams();
  if (search !== "") params.set("q", search);
  for (const key of FACET_KEYS) {
    for (const value of filters[key]) params.append(FACET_PARAMS[key], value);
  }
  return params.toString();
}

/** The query the evals views take for `filters` and `search` (dispatch://INFRA-2918/artifact/
 *  plan-md, D7a): `timelineQuery`'s without the Repository facet, which the header's repository
 *  filter names every view by already. Empty with no other facet and no search. */
export function narrowingQuery(filters: Filters, search: string): string {
  return timelineQuery({ ...filters, repo: [] }, search);
}

/** How long the search waits after the last keystroke before a view is subscribed again. */
const SEARCH_DEBOUNCE_MS = 250;

/** The search `filters` holds, trimmed, once it has held still for SEARCH_DEBOUNCE_MS, which the
 *  views the search narrows are read by, so a view is not subscribed again at each keystroke. A
 *  search the URL holds when the page opens is read at once. */
export function useSettledSearch(filters: Filters): string {
  return useSettled(filters.search.trim(), SEARCH_DEBOUNCE_MS);
}

/** The timeline's facets, search and view, and their one writer, which replaces the URL's entry
 *  rather than pushing one. Each part is memoized on its own parameters' values, so a render after
 *  a write of any other parameter hands the view the same query. */
export function useTimelineUrlState(): [TimelineUrlState, (next: TimelineUrlState) => void] {
  const params = useAddressParams();
  const update = useAddressUpdate();
  const search = params.get("q") ?? "";
  const colorBy = COLOR_BY.read(params, "colorBy");
  const lanes = LANES.read(params, "lanes");
  const mode = MODE.read(params, "mode");
  const { agents: agentParams } = useRepeatableAddressParams(AGENTS_PARAM);
  const agentsKey = JSON.stringify(agentParams);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `agentsKey` is the trigger: the list's values, which a new array of the same values keeps
  const agents = useMemo(() => [...new Set(agentParams)], [agentsKey]);
  const view = useMemo(() => ({ agents, colorBy, lanes, mode }), [agents, colorBy, lanes, mode]);
  const arrayParams = useRepeatableAddressParams(FACET_KEYS);
  const facetsKey = JSON.stringify(arrayParams);
  // Every facet keeps every value the address names, one that names no value of the facet
  // included: Dispatch selects no row by it, so `?priority=P9` alone lists none and beside a known
  // value lists what the known one does, and the timeline draws it as a chip the reader can take
  // off. A priority reads as Dispatch reads it (`priorityValues`): `?priority=p1` and `?priority=1`
  // select P1's rows there, so here they are P1 too, with P1's chip, row and count.
  // biome-ignore lint/correctness/useExhaustiveDependencies: `facetsKey` is the trigger: the facets' values, which new arrays of the same values keep
  const filters: Filters = useMemo(
    () => ({
      ...arrayParams,
      priority: priorityValues(arrayParams.priority),
      search,
    }),
    [facetsKey, search]
  );
  const state = useMemo(() => ({ filters, view }), [filters, view]);

  const setState = useCallback(
    (next: TimelineUrlState) => {
      update((query) => {
        for (const key of FACET_KEYS) VALUES.write(query, key, next.filters[key]);
        if (next.filters.search.trim() === "") query.delete("q");
        else query.set("q", next.filters.search);
        COLOR_BY.write(query, "colorBy", next.view.colorBy);
        LANES.write(query, "lanes", next.view.lanes);
        MODE.write(query, "mode", next.view.mode);
        VALUES.write(query, "agents", next.view.agents);
        return query;
      });
    },
    [update]
  );
  return [state, setState];
}
