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
import { type ContinuedFollowing, useFollowing } from "./slots/following";
import type { IssuePageChoice } from "./stored-choice";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "./tree-focus";

type ReaderActs = RefObject<AbortController | undefined>;

interface FollowingWatch {
  readonly acts: ReaderActs;
  readonly sidebarFoldClosed: RefObject<boolean>;
}

const FollowingReaderActs = createContext<FollowingWatch | undefined>(undefined);

/**
 * Shares one following's watch across both issue layouts, nested providers and Details' portal.
 * Opening stops and continued redirects retain that permission only while it remains live (see
 * `components/focus-place.ts`).
 * A fold close is recorded separately from other expired focus grants: only that close prevents
 * a deferred Collaborators row from expanding inside the closed fold.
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
  const sidebarFoldClosed = useRef(false);
  const value = useMemo(() => ({ acts: own, sidebarFoldClosed }), [own, sidebarFoldClosed]);
  return createElement(
    FollowingReaderActs.Provider,
    { value: inherited ?? value },
    inherited === undefined
      ? createElement(FollowingReaderActsWatch, {
          choice,
          into: own,
          key: following,
          sidebarFoldClosed,
        })
      : null,
    children
  );
}

/**
 * Starts the keyed watch before sibling layout effects read it. A same-following choice swap
 * expires it through suspended reveals and swaps back, as required by `components/focus-place.ts`.
 */
function FollowingReaderActsWatch({
  choice,
  into,
  sidebarFoldClosed,
}: {
  choice: IssuePageChoice | undefined;
  into: ReaderActs;
  sidebarFoldClosed: RefObject<boolean>;
}): null {
  const watch = useDelayedFocus();
  const opened = useRef(choice);
  const changed = useRef(false);
  useLayoutEffect(() => {
    sidebarFoldClosed.current = false;
  }, [sidebarFoldClosed]);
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
    into.current = landing;
    return () => landing.abort();
  }, [choice, into, watch]);
  return null;
}

/** The following's watch, supplied before the issue read by `FollowingReaderActsProvider`. */
export function useFollowingReaderActs(): ReaderActs {
  const acts = useContext(FollowingReaderActs);
  if (acts === undefined) throw new Error("the issue page has no following's reader-act watch");
  return acts.acts;
}

/** Reads a fold close at the time a deferred row expands. Legacy and standalone sidebars have
 * no following's fold watch, so their address behavior is unchanged. */
export function useSidebarFoldClosed(): () => boolean {
  const closed = useContext(FollowingReaderActs)?.sidebarFoldClosed;
  return useCallback(() => closed?.current === true, [closed]);
}

/** Records a reader or host close before deferred sidebar content can mount. The close also
 * ends the following's pending focus landing; a new following starts a fresh watch. */
export function useMarkSidebarFoldClosed(): () => void {
  const watch = useContext(FollowingReaderActs);
  return useCallback(() => {
    if (watch === undefined) throw new Error("the issue page has no following's reader-act watch");
    watch.sidebarFoldClosed.current = true;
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
