import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";
import { whoAmIQuery } from "../../api/queries";
import {
  capSearchQuery,
  useAddressNavigate,
  useNavigationState,
  usePageAddress,
} from "../../lib/page-address";
import { searchWords } from "../agents/agent-search";
import type { InboxFilterField } from "../refs/page-routes";
import { INBOX_ANSWERED_BY, type InboxAnsweredBy, type InboxShow } from "../refs/routes";
import { changedInboxViewFields, inboxEntryState, inboxSignInAddress } from "./entry-state";
import type { InboxFilters } from "./grouping";
import { buildInboxPath, type InboxRoute, parseInboxSearch, useInboxRoute } from "./inbox-route";
import {
  type InboxNarrowing,
  narrowingOf,
  useRememberedView,
  withRemembered,
} from "./remembered-view";

export type InboxView = ReturnType<typeof useInboxView>;

export function useInboxView(
  filterOverride: InboxRoute | undefined,
  onFilterChange: ((next: InboxRoute) => void) | undefined
) {
  const [addressRoute, goToRoute] = useInboxRoute();
  const { pathname, search } = usePageAddress();
  const entryState = useNavigationState();
  const navigate = useAddressNavigate();
  const whoAmI = useQuery(whoAmIQuery());
  const viewer = whoAmI.data?.login;
  const [rememberedView, rememberView] = useRememberedView();
  const savedEntry = inboxEntryState(entryState);
  const savedBy = savedEntry.inboxRememberedFor;
  const oldView =
    pathname === "/" &&
    viewer !== undefined &&
    ((savedBy !== undefined && savedBy !== viewer) ||
      (savedEntry.inboxDefaultPickFor !== undefined && savedEntry.inboxDefaultPickFor !== viewer));
  const explicitSearch = oldView
    ? inboxSignInAddress(pathname, search, entryState).slice(1)
    : search;
  const route = oldView ? parseInboxSearch(explicitSearch) : addressRoute;
  const addressWithView =
    pathname === "/" ? withRemembered(route, rememberedView, explicitSearch) : route;
  const filter = filterOverride ?? addressWithView;
  const restoredPath =
    filterOverride === undefined && (oldView || addressWithView !== route)
      ? buildInboxPath(addressWithView)
      : undefined;
  const restoredFor = addressWithView !== route ? viewer : undefined;
  useEffect(() => {
    if (restoredPath === undefined) return;
    const state = inboxEntryState(entryState);
    delete state.inboxRememberedFor;
    delete state.inboxRememberedFields;
    if (oldView) {
      delete state.inboxDefaultPick;
      delete state.inboxDefaultPickFor;
    }
    if (restoredFor !== undefined) {
      state.inboxRememberedFor = restoredFor;
      state.inboxRememberedFields = changedInboxViewFields(explicitSearch, restoredPath.slice(1));
    }
    navigate(restoredPath, { state });
  }, [entryState, explicitSearch, navigate, oldView, restoredFor, restoredPath]);
  /** Which of the reader's two lists is showing: their Inbox, or Done - what they have dismissed
   *  out of it and the asks they answered. Reading a thread alone does not dismiss it. */
  const show: InboxShow = filter.show ?? "inbox";
  const done = show === "done";
  /** Done's **Answered by**: what the address chose, and nothing outside Done. */
  const answeredByChosen: readonly InboxAnsweredBy[] = done ? (filter.answeredBy ?? []) : [];
  // The person reading is the default when neither the address nor saved view names an assignee.
  const selection = filter.assignees ?? (viewer === undefined ? [] : [viewer]);
  const sort = filter.sort ?? "newest";
  const groupBy = filter.group ?? "priority";
  const chosenFilters: InboxFilters = filter.filters ?? {};
  const changeFilter = (next: InboxRoute, remembered = false) => {
    if (onFilterChange) {
      onFilterChange(next);
    } else {
      // To the address, which `useInboxRoute` writes with `replace` rather than pushing: a
      // reader trying filters out would otherwise have to walk Back through every pick, the
      // rule every address-backed filter here holds to (`lib/page-address.ts`). A rewrite that
      // keeps the row the address names keeps what its history entry says of it too: who picked
      // the row, and whether opening it pushed over the list (`pane-selection.ts`).
      const current = next.item === filter.item ? entryState : undefined;
      const owner = remembered ? viewer : savedBy;
      const fields = owner === savedBy ? (savedEntry.inboxRememberedFields ?? []) : [];
      const changed = remembered
        ? changedInboxViewFields(
            buildInboxPath(narrowingOf(filter)).slice(1),
            buildInboxPath(narrowingOf(next)).slice(1)
          )
        : [];
      const state =
        owner === undefined
          ? current
          : {
              ...inboxEntryState(current),
              inboxRememberedFor: owner,
              inboxRememberedFields: [...new Set([...fields, ...changed])],
            };
      goToRoute(next, state);
    }
  };
  const keepingShownView = (next: InboxRoute, saved: InboxNarrowing = rememberedView) => {
    const bare = { ...next, item: undefined };
    return withRemembered(bare, saved) === bare ? next : { ...next, show: "inbox" as const };
  };
  const changeView = (next: InboxRoute, saved: InboxNarrowing) => {
    rememberView(saved);
    changeFilter(keepingShownView(next, narrowingOf({ ...rememberedView, ...saved })), true);
  };
  /** The Done control's press: into Done, or back to the Inbox from it. The row the address
   *  names is the other view's, so it goes, and so does a section switch Done draws none of,
   *  and Done's own narrowing on the way out. */
  const toggleDone = () =>
    changeFilter(
      done
        ? { ...filter, answeredBy: undefined, item: undefined, show: undefined }
        : { ...filter, item: undefined, section: undefined, show: "done" }
    );
  const words = searchWords(capSearchQuery(filter.q ?? ""));
  const typeQuery = (typed: string) => {
    // One cut, here as well as by the box's own `maxLength`: what the box writes and what the
    // list filters by are then the one rule, and the cut stays provable from a browser.
    const next = capSearchQuery(typed);
    // A keypress on a box already at the cap produces the text the filter holds, and writing it
    // would replace the history entry and re-render every row for nothing. React restores a
    // controlled input's DOM value when the state does not move, so the cap still holds in the
    // box.
    if (next === (filter.q ?? "")) return;
    // The typed text is a field of the route like any other, so it goes back the one way every
    // other narrowing does: to the host that owns the filter, or to the address, replacing
    // rather than pushing - a reader typing a word would otherwise have to walk Back through
    // every letter of it.
    changeFilter(keepingShownView({ ...filter, q: next === "" ? undefined : next }));
  };
  // Taking the agent narrowing off leaves for the Inbox of the same assignees, selection and
  // search text, with every other narrowing, the order, the banding and the view at their
  // defaults. On the page the move pushes a history entry, as following a link does, so Back
  // gives the agent's asks back. The entry it pushes keeps whether the column picked the row by
  // itself, but it is no row's opening (`inboxOverList`): a row opened below the split width, the window
  // widened and the filter cleared, the view's Inbox control still leaves in one step. A host
  // that owns the filter (the drawer) is told of the move instead, as it is of every other
  // chip's removal.
  const clearAgent = () => {
    const next = keepingShownView({
      assignees: filter.assignees,
      item: filter.item,
      q: filter.q,
    });
    if (onFilterChange) onFilterChange(next);
    else {
      navigate(buildInboxPath(next), {
        replace: false,
        state: {
          inboxDefaultPick: savedEntry.inboxDefaultPick,
          inboxDefaultPickFor: savedEntry.inboxDefaultPickFor,
          inboxRememberedFor: next.assignees === undefined ? undefined : savedBy,
          inboxRememberedFields: savedEntry.inboxRememberedFields,
        },
      });
    }
  };

  const chooseField = (field: InboxFilterField, chosen: readonly string[]) => {
    const filtersFor = (source: InboxFilters | undefined): InboxFilters | undefined => {
      const next = { ...source };
      if (chosen.length === 0) delete next[field];
      else next[field] = chosen;
      return Object.keys(next).length === 0 ? undefined : next;
    };
    changeView(
      { ...filter, filters: filtersFor(chosenFilters) },
      { filters: filtersFor(rememberedView.filters) }
    );
  };
  const chooseAssignees = (assignees: readonly string[] | undefined) =>
    changeView({ ...filter, assignees }, { assignees });
  /** Done's **Answered by**, in the vocabulary's own order, and absent once nothing is chosen. */
  const chooseAnsweredBy = (next: readonly string[]) => {
    const chosen = INBOX_ANSWERED_BY.filter((word) => next.includes(word));
    changeFilter({ ...filter, answeredBy: chosen.length === 0 ? undefined : chosen });
  };
  // **Clear filters**, given while a chip is on: every narrowing of the Filter panel off at once
  // - the four fields, who the list is for, Done's Answered by and the agent. What the reader
  // typed, the order, the banding, which of the two lists is showing and the switch's choice are
  // not narrowings of the panel and stay exactly as they are, so `section=needs-you` stays in the
  // address.
  const clearFilters = () =>
    changeView(
      {
        ...filter,
        agent: undefined,
        answeredBy: undefined,
        assignees: undefined,
        filters: undefined,
      },
      { assignees: undefined, filters: undefined }
    );
  return {
    answeredByChosen,
    changeFilter,
    changeView,
    chooseAnsweredBy,
    chooseAssignees,
    chooseField,
    chosenFilters,
    clearAgent,
    clearFilters,
    done,
    filter,
    groupBy,
    keepingShownView,
    navigate,
    rememberedView,
    restoredPath,
    savedEntry,
    selection,
    show,
    sort,
    toggleDone,
    typeQuery,
    viewer,
    whoAmI,
    words,
  };
}
