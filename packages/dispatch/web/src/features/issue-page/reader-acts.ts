import {
  createContext,
  createElement,
  type ReactNode,
  type RefObject,
  useContext,
  useEffect,
  useLayoutEffect,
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

const FollowingReaderActs = createContext<ReaderActs | undefined>(undefined);

/**
 * One watch per following, shared by the stage and Details' portal. The issue page's chooser
 * (`IssuePage.tsx`) owns it above the choice between today's page and the new one, and passes
 * that choice; each page's own provider inherits the watch around it, so drawing the other page
 * at the same address starts no second watch. A page drawn on its own owns its watch.
 *
 * The shell's main stop, the stage's opening stop and Details' address stops belong to that
 * navigation; see the module doc of `components/focus-place.ts`. An address the page puts in
 * place of the one followed goes on with its following (`slots/following.ts`), and so with this
 * watch, the move to another issue's page among them (`ContinuedRedirect`), which today's page
 * makes too.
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
  return createElement(
    FollowingReaderActs.Provider,
    { value: inherited ?? own },
    inherited === undefined
      ? createElement(FollowingReaderActsWatch, { choice, into: own, key: following })
      : null,
    children
  );
}

/**
 * Starts the keyed watch before the page's sibling layout effects read its ref. A change of the
 * page choice under the same following - another tab's stored choice, at an unchanged address -
 * ends the watch, live or already ended, and nothing opens it again for that following: the page
 * drawn in the other's place mounts its stage and rows afresh, and a fresh mount is no new
 * following of the address, so it takes no initial landing. The choice is kept from the
 * following's first one, so a reveal after a suspended swap, or a second swap back, finds it
 * changed too. A new following, a move to another address, mounts a new watch.
 */
function FollowingReaderActsWatch({
  choice,
  into,
}: {
  choice: IssuePageChoice | undefined;
  into: ReaderActs;
}): null {
  const watch = useDelayedFocus();
  const opened = useRef(choice);
  const changed = useRef(false);
  useLayoutEffect(() => {
    if (choice !== opened.current) changed.current = true;
    if (changed.current) return;
    const landing = watch(
      (into) =>
        (into instanceof Element &&
          into.matches(
            `main, ${TAB_STOP_ROW}, [role="tree"], ${FAILED_READ_RETRY}, aside[${DETAILS_ATTRIBUTE}] [data-testid="details-close"], [data-testid="issue-history"], [data-details-row="collaborators"] button`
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
  return acts;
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
