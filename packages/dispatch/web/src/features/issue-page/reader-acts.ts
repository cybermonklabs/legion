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

import { watchFocusLeaving } from "../shell/roving";
import { dialogOpenWithin } from "../shell/useDialog";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { type ContinuedFollowing, useFollowing } from "./slots/following";
import type { IssuePageChoice } from "./stored-choice";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "./tree-focus";

/** A reader's own acts, any of which ends the page's own placing of the focus - the tree's
 *  (`IssueTree.tsx`), and the caret's in the row being edited (`useNodeEditing.ts`): a key, a
 *  press, a wheel and a touch. */
export const READER_ACTS = ["keydown", "pointerdown", "wheel", "touchstart"] as const;

/** A controller the reader's first act (`READER_ACTS`, read on the window in the capture phase)
 *  aborts, calling `then` after it. Aborted any other way, it calls nothing. `belongs` accepts
 *  only an act that continues this still-pending landing; it never renews an aborted one. */
export function abortOnReaderAct(
  then?: () => void,
  belongs?: (event: Event) => boolean
): AbortController {
  const acts = new AbortController();
  for (const type of READER_ACTS) {
    window.addEventListener(
      type,
      (event) => {
        if (belongs?.(event) === true) return;
        acts.abort();
        then?.();
      },
      { capture: true, signal: acts.signal }
    );
  }
  return acts;
}

/** One focus landing a reader's own act grants (`useFocusGrant`): opened at the act, and taken at
 *  most once. */
export interface FocusGrant {
  /** Opens the landing, ending the one before; its signal ends at expiry or consumption so an
   *  opening gesture can share that lifetime. `destination` accepts its own opening stops. */
  readonly grant: (
    destination?: (into: Node) => boolean,
    belongs?: (event: Event) => boolean
  ) => AbortSignal;
  /** True once while the landing is open, which spends it; false after that. */
  readonly take: () => boolean;
}

/**
 * A focus landing that the reader's own act grants to what it draws: their submit that offers a
 * choice, their compose. `useDelayedFocus` watches the source and the caller's opening stops,
 * while `take` spends the landing once. See the module doc of `components/focus-place.ts`.
 */
export function useFocusGrant(): FocusGrant {
  const granted = useRef<AbortController | undefined>(undefined);
  const watch = useDelayedFocus();
  return useMemo<FocusGrant>(
    () => ({
      grant: (destination, belongs) => {
        const landing = watch((into) => destination?.(into) === true, undefined, belongs);
        granted.current = landing;
        return landing.signal;
      },
      take: () => {
        const open = granted.current;
        if (open === undefined || open.signal.aborted) return false;
        open.abort();
        return true;
      },
    }),
    [watch]
  );
}

/**
 * Starts each delayed landing at its act and ends the previous one, or the last at unmount.
 * `destination` names the act's stops beside its source; `focusForFollowing` marks placements
 * by the same following. See `components/focus-place.ts`'s module doc. Its signal also ends it.
 */
export function useDelayedFocus(): (
  destination: (into: Node) => boolean,
  following?: AbortSignal,
  belongs?: (event: Event) => boolean
) => AbortController {
  const pending = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => pending.current?.abort(), []);
  return useCallback((destination, following, belongs) => {
    pending.current?.abort();
    const source = document.activeElement;
    const landing = abortOnReaderAct(undefined, belongs);
    pending.current = landing;
    const stop = watchFocusLeaving(
      (into) =>
        into === source || isFollowingFocus(following ?? landing.signal, into) || destination(into),
      () => landing.abort()
    );
    landing.signal.addEventListener("abort", stop, { once: true });
    if (following?.aborted === true) landing.abort();
    else {
      following?.addEventListener("abort", () => landing.abort(), {
        once: true,
        signal: landing.signal,
      });
    }
    return landing;
  }, []);
}

let focusingFollowing: AbortSignal | undefined;
let followingTarget: HTMLElement | undefined;

/** Marks a view's synchronous placement for its following's watch, without renewing permission;
 * see the module doc of `components/focus-place.ts`. */
export function focusForFollowing(
  following: AbortSignal | undefined,
  element: HTMLElement,
  options?: FocusOptions
): void {
  const previousFollowing = focusingFollowing;
  const previousTarget = followingTarget;
  focusingFollowing = following;
  followingTarget = element;
  try {
    element.focus(options);
  } finally {
    focusingFollowing = previousFollowing;
    followingTarget = previousTarget;
  }
}

function isFollowingFocus(following: AbortSignal | undefined, element: Node): boolean {
  return following !== undefined && following === focusingFollowing && element === followingTarget;
}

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
