import { type ReactNode, useLayoutEffect, useMemo } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { addressPath } from "../../lib/page-address";
import { pageMutedText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "./page-structure";
import { VERIFICATION_WORDS } from "./page-words";
import { publishedValue, usePublishedValue } from "./published-value";
import { useFollowing } from "./slots/following";

/**
 * How a control of the view row writes the address's parameter `name`: in place, keeping the rest
 * of the address, by a replace marked with the following the reader is in (`slots/following.ts`),
 * so the stage never swaps a view for the outline while the reader types or presses (decision
 * 368). Undefined takes `name` out.
 */
function useWriteParameter(name: string): (value: string | undefined) => void {
  const navigate = useNavigate();
  const { hash, pathname, search } = useLocation();
  const following = useFollowing();
  return (value) => {
    const query = new URLSearchParams(search);
    if (value === undefined) query.delete(name);
    else query.set(name, value);
    navigate(addressPath(pathname, query, hash), { replace: true, state: { words: following } });
  };
}

/**
 * How the filter by words writes `?q=`, the words it holds (part N's R4): in place, keeping the
 * rest of the address, by a replace marked with the following the words were typed in
 * (`slots/following.ts`), so the stage never swaps a view for the outline while the reader types
 * (decision 368). No words take `?q=` out.
 */
export function useWriteWords(): (words: string) => void {
  const write = useWriteParameter("q");
  return (words) => write(words === "" ? undefined : words);
}

/**
 * The interface by which a view hands the view row's one Filter control its states (design part
 * 5): each view's own model says which states it has and how many of its rows stand in each, and
 * the view hands them over (`useOfferFilter`) while it is drawn; the row draws them in the
 * control's menu (`useOfferedFilter`, `IssuePresets.tsx`), with the words box. The state that is
 * on is the address's `?state=`, which a press in the menu writes (`useWriteState`) and every
 * view reads (`useStateOn`), each keeping only a token it offers (`stateIn`), so a link and a
 * reload keep it, as `?q=` keeps the words. A view that offers nothing - Conversation, Plan - has
 * the words box alone in its menu.
 */

/** One state of a view's Filter menu. */
export interface FilterState {
  /** How many of its group's rows stand in it, which the menu draws after its word; undefined
   *  while the view's reads cannot count it yet. */
  readonly count?: number;
  /** Its shape and the colour that repeats what its word says (`NodeGlyph`'s token, a class of
   *  `theme/classes.ts`), where it has one. */
  readonly glyph?: { readonly token: string; readonly tone: string };
  /** Its `?state=` token: one of the page's own (`NODE_STATE_WORDS.check`'s, a statement's
   *  `met`, `not_met`, `unknown` and `no_check`, a Decisions part's). */
  readonly token: string;
  /** The word it is named by, in the menu and on the control while it is on. */
  readonly word: string;
}

/** The states of one kind a view offers, under the heading the menu draws over them: a check's
 *  states and a statement's are two groups of Verification. */
export interface FilterGroup {
  readonly heading: string;
  readonly states: readonly FilterState[];
  /** What a state's count is out of, for the words of what is shown ("12 of 50 checks:
   *  Failed"); undefined while the view's reads cannot count it yet. */
  readonly total?: number;
  /** The noun the counts are in, for one and for several; none where the rows are of several
   *  kinds, as Decisions' entries are. */
  readonly unit?: { readonly many: string; readonly one: string };
}

/** What a view hands its Filter control: how many rows "All" stands for, and its groups of
 *  states, in the order the menu draws them. */
export interface ViewFilter {
  /** The count the menu draws after "All": what the view draws with no state on, in the unit
   *  its header counts (the issue's statements under Spec, the issue's checks, each once, under
   *  Verification, the entries of its parts under Decisions); undefined while the view's reads
   *  cannot count it yet. */
  readonly all?: number;
  readonly groups: readonly FilterGroup[];
}

/** The filter the view drawn now offers, which every reader of it shares; undefined while no
 *  view offers one. */
const offered = publishedValue<ViewFilter>();

/** Hands the view row's Filter control `filter`, a view's states, for as long as the caller is
 *  mounted: before the browser paints, so the control names a state that is on in the frame the
 *  view is first drawn in. `filter` is held by identity, so the caller memoises it. */
export function useOfferFilter(filter: ViewFilter): void {
  useLayoutEffect(() => {
    offered.publish(filter);
    return () => {
      if (offered.current() === filter) offered.publish(undefined);
    };
  }, [filter]);
}

/** The states the view drawn now offers its Filter control (`useOfferFilter`), or undefined. */
export function useOfferedFilter(): ViewFilter | undefined {
  return usePublishedValue(offered);
}

/** The address's parameter that holds the state the Filter menu has on. */
const STATE_PARAMETER = "state";

/** The address's `?state=`, as written; undefined where it holds none. A view keeps it only
 *  where it is one of the tokens it offers (`stateIn`). */
export function useStateOn(): string | undefined {
  const { search } = useLocation();
  const state = new URLSearchParams(search).get(STATE_PARAMETER);
  return state === null || state === "" ? undefined : state;
}

/** `state` where it is one of `tokens`, which narrows it to the view's own type; undefined for
 *  any other value, so an address naming a state the view has not filters nothing. */
export function stateIn<T extends string>(
  tokens: readonly T[],
  state: string | undefined
): T | undefined {
  return tokens.find((token) => token === state);
}

/**
 * How a press in the Filter menu writes `?state=`, as the words box writes `?q=`
 * (`useWriteWords`): in place, keeping the rest of the address, by a replace marked with the
 * following the reader is in, so the state is no part of a following either and the stage keeps
 * the view it draws. Undefined, which is "All", takes `?state=` out.
 */
export function useWriteState(): (state: string | undefined) => void {
  return useWriteParameter(STATE_PARAMETER);
}

/** The state of `filter` whose token is `on`, with the group it stands in; undefined where `on`
 *  names none of them. */
export function filterStateOf(
  filter: ViewFilter | undefined,
  on: string | undefined
): { readonly group: FilterGroup; readonly state: FilterState } | undefined {
  if (filter === undefined || on === undefined) return undefined;
  for (const group of filter.groups) {
    const state = group.states.find((one) => one.token === on);
    if (state !== undefined) return { group, state };
  }
  return undefined;
}

/** What a view shows while a state is on: how many rows stand in it, out of how many, in what
 *  noun, and the state's word ("12 of 50 checks: Failed"). */
export interface FilterShown {
  readonly count: number;
  readonly total: number;
  /** The noun, for `total` rows; none for rows of several kinds. */
  readonly unit?: string;
  readonly word: string;
}

/** What `filter` shows with `on` on (`FilterShown`): undefined where no state of it is on, and
 *  while its counts are not read yet. */
export function filterShown(
  filter: ViewFilter | undefined,
  on: string | undefined
): FilterShown | undefined {
  const found = filterStateOf(filter, on);
  if (found === undefined) return undefined;
  const { group, state } = found;
  if (state.count === undefined || group.total === undefined) return undefined;
  const unit =
    group.unit === undefined ? {} : { unit: group.total === 1 ? group.unit.one : group.unit.many };
  return { count: state.count, total: group.total, ...unit, word: state.word };
}

/** `filterShown` of `filter` with `on` on, for a view's render: the same object while neither
 *  changes, so a memo that reads it - a heading's cut of its line - is not read again at each
 *  render. */
export function useFilterShown(
  filter: ViewFilter | undefined,
  on: string | undefined
): FilterShown | undefined {
  return useMemo(() => filterShown(filter, on), [filter, on]);
}

/** The words `FilterShownWords` draws, as one run of text, for a line that measures them. */
export function filterShownText(shown: FilterShown): string {
  return `${shown.count} ${VERIFICATION_WORDS.of} ${shown.total}${shown.unit === undefined ? "" : ` ${shown.unit}`}: ${shown.word}`;
}

/** The words of what a view shows while a state is on (`FilterShown`), the counts as numbers
 *  and the rest the page's own, as one run of text: for a view's header and its heading line. */
export function FilterShownWords({ shown }: { shown: FilterShown }): ReactNode {
  return (
    <span {...pageChrome}>
      <span {...authorText}>{shown.count}</span> {VERIFICATION_WORDS.of}{" "}
      <span {...authorText}>{shown.total}</span>
      {shown.unit === undefined ? "" : ` ${shown.unit}`}: {shown.word}
    </span>
  );
}

/** A view's line of what it shows while a state is on, where its header stands (design part 5):
 *  nothing where none is on. */
export function FilterShownLine({ shown }: { shown: FilterShown | undefined }): ReactNode {
  if (shown === undefined) return null;
  return (
    <p className={`text-sm leading-5 ${pageMutedText}`} data-filter-shown="">
      <FilterShownWords shown={shown} />
    </p>
  );
}
