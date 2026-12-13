import {
  createContext,
  createElement,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
import { useNavigate } from "react-router-dom";

import { useDelayedFocus } from "../../components/reader-acts";
import { dialogOpenWithin } from "../shell/useDialog";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { type ContinuedFollowing, noteActsFollowing, useFollowing } from "./slots/following";
import type { IssuePageChoice } from "./stored-choice";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "./tree-focus";

type ReaderActs = RefObject<AbortController | undefined>;

interface FollowingWatch {
  readonly acts: ReaderActs;
  /** Aborted by a reader or host close of the sidebar fold; each following has its own. */
  readonly sidebarFoldClose: RefObject<AbortController | undefined>;
}

const FollowingReaderActs = createContext<FollowingWatch | undefined>(undefined);

/**
 * Shares one following's watch across both issue layouts, nested providers and Details' portal.
 * Opening stops and continued redirects retain that permission only while it remains live (see
 * `components/focus-place.ts`).
 * A fold close aborts a signal of its own, apart from the other ends of a focus grant: only that
 * close withdraws a Collaborators opening still waiting for its read, so the answer cannot
 * expand the list inside the closed fold.
 */
export function FollowingReaderActsProvider({
  children,
  choice,
}: {
  children: ReactNode;
  /** The page choice the chooser draws (`useIssuePageChoice`); undefined for a page's own. */
  choice?: IssuePageChoice;
}): ReactNode {
  const inherited = useContext(FollowingReaderActs);
  const following = useFollowing();
  const own = useRef<AbortController | undefined>(undefined);
  const sidebarFoldClose = useRef<AbortController | undefined>(undefined);
  const value = useMemo(() => ({ acts: own, sidebarFoldClose }), [own, sidebarFoldClose]);
  return createElement(
    FollowingReaderActs.Provider,
    { value: inherited ?? value },
    inherited === undefined
      ? createElement(FollowingReaderActsWatch, {
          choice,
          into: own,
          key: following,
          sidebarFoldClose,
        })
      : null,
    children
  );
}

/**
 * Starts the keyed watch, with a fresh fold-close signal for the following, before sibling
 * layout effects read it. A same-following choice swap expires the watch through suspended
 * reveals and swaps back, as required by `components/focus-place.ts`.
 */
function FollowingReaderActsWatch({
  choice,
  into,
  sidebarFoldClose,
}: {
  choice: IssuePageChoice | undefined;
  into: ReaderActs;
  sidebarFoldClose: RefObject<AbortController | undefined>;
}): null {
  const watch = useDelayedFocus();
  const following = useFollowing();
  const opened = useRef(choice);
  const changed = useRef(false);
  useLayoutEffect(() => {
    sidebarFoldClose.current = new AbortController();
  }, [sidebarFoldClose]);
  useLayoutEffect(() => {
    if (choice !== opened.current) changed.current = true;
    if (changed.current) return;
    const landing = watch(
      (into) =>
        (into instanceof Element &&
          into.matches(
            `main, ${TAB_STOP_ROW}, [role="tree"], ${FAILED_READ_RETRY}, aside[${DETAILS_ATTRIBUTE}] [data-testid="details-close"], [data-testid="issue-history"], [data-sidebar-row="Collaborators"] button`
          )) ||
        detailsDialogOpeningFocus(into)
    );
    noteActsFollowing(landing, following);
    into.current = landing;
    return () => landing.abort();
  }, [choice, following, into, watch]);
  return null;
}

/** The following's watch, supplied before the issue read by `FollowingReaderActsProvider`. */
export function useFollowingReaderActs(): ReaderActs {
  const acts = useContext(FollowingReaderActs);
  if (acts === undefined) throw new Error("the issue page has no following's reader-act watch");
  return acts.acts;
}

/** The signal of this following's sidebar fold close, read where a row acts on it, never in
 * render: a reader or host close aborts it, and each following has a fresh one. Legacy and
 * standalone sidebars have no following's fold watch, so it reads `undefined` there and their
 * address behavior is unchanged. */
export function useSidebarFoldClose(): () => AbortSignal | undefined {
  const close = useContext(FollowingReaderActs)?.sidebarFoldClose;
  return useCallback(() => close?.current?.signal, [close]);
}

/** Records a reader or host close of the sidebar fold: it aborts the following's fold-close
 * signal, which withdraws a sidebar opening still waiting for its read, then ends the following's
 * pending focus landing. A new following starts a fresh watch and signal. */
export function useMarkSidebarFoldClosed(): () => void {
  const watch = useContext(FollowingReaderActs);
  return useCallback(() => {
    if (watch === undefined) throw new Error("the issue page has no following's reader-act watch");
    watch.sidebarFoldClose.current?.abort();
    watch.acts.current?.abort();
  }, [watch]);
}

/**
 * Replaces the address with `to`, the page of the issue that owns the address's item
 * (`useItemLanding`'s `owner`), as the same following of the address (`ContinuedFollowing`):
 * the page's root keeps that following's watch across the move to the other issue
 * (`FollowingReaderActsProvider`), and the state says whether the watch had ended as the
 * address was replaced, for the shell's page-change landing (`app.tsx`). Both issue pages draw
 * it. See the module doc of `components/focus-place.ts`.
 */
export function ContinuedRedirect({ to }: { readonly to: string }): null {
  const following = useFollowing();
  const acts = useFollowingReaderActs();
  const navigate = useNavigate();
  useEffect(() => {
    const state: ContinuedFollowing = {
      continuedFrom: { address: to, expired: acts.current?.signal.aborted === true, following },
    };
    navigate(to, { replace: true, state });
  }, [acts, following, navigate, to]);
  return null;
}

/** Details' own modal stop as `useDialog` opens it, before it registers the open dialog. */
export function detailsDialogOpeningFocus(into: Node): boolean {
  return (
    into instanceof HTMLElement &&
    into ===
      document.querySelector(
        `aside[${DETAILS_ATTRIBUTE}][role="dialog"][aria-modal="true"]:not([hidden])`
      ) &&
    !dialogOpenWithin([into])
  );
}
