import {
  createContext,
  createElement,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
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

const FollowingReaderActs = createContext<ReaderActs | undefined>(undefined);

export function FollowingReaderActsProvider({
  children,
  choice,
}: {
  children: ReactNode;
  choice?: IssuePageChoice;
}): ReactNode {
  const inherited = useContext(FollowingReaderActs);
  const following = useFollowing();
  const own = useRef<AbortController | undefined>(undefined);
  const land = useCallback((landing: AbortController) => {
    own.current = landing;
  }, []);
  return (
    <FollowingReaderActs.Provider value={inherited ?? own}>
      {inherited === undefined ? (
        <FollowingReaderActsWatch choice={choice} key={following} onLanding={land} />
      ) : null}
      {children}
    </FollowingReaderActs.Provider>
  );
}

function FollowingReaderActsWatch({
  choice,
  onLanding,
}: {
  choice: IssuePageChoice | undefined;
  onLanding: (landing: AbortController) => void;
}): null {
  const watch = useDelayedFocus();
  const following = useFollowing();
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
    noteActsFollowing(landing, following);
    onLanding(landing);
    return () => landing.abort();
  }, [choice, following, onLanding, watch]);
  return null;
}

export function useFollowingReaderActs(): ReaderActs {
  const acts = useContext(FollowingReaderActs);
  if (acts === undefined) throw new Error("the issue page has no following's reader-act watch");
  return acts;
}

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
