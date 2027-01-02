import { type RefObject, useEffect } from "react";

import { focusForFollowing, useDelayedFocus } from "../../components/reader-acts";
import { focusIsLoose, isPageMainFocus } from "../../lib/roving";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "../issue-page/tree-focus";

export const PLAN_EMPTY = "data-plan-empty";

const WAITING_TREE = '[role="tree"]';

function landingIn(body: HTMLElement): HTMLElement | null {
  return (
    body.querySelector<HTMLElement>(TAB_STOP_ROW) ??
    body.querySelector<HTMLElement>(FAILED_READ_RETRY) ??
    body.querySelector<HTMLElement>(`[${PLAN_EMPTY}]`)
  );
}

export function usePlanLanding(
  body: HTMLElement | null,
  active: boolean,
  following: RefObject<AbortController | undefined>
): void {
  const watchFocus = useDelayedFocus();
  useEffect(() => {
    if (body === null || !active) return;
    const original = following.current?.signal;
    const acts = watchFocus(isPageMainFocus, original);
    const { signal } = acts;
    const frames = new Set<number>();
    const place = (to: HTMLElement): void => {
      if (!signal.aborted) focusForFollowing(original ?? signal, to, { preventScroll: true });
    };
    const take = (): boolean => {
      if (signal.aborted) return true;
      const focused = document.activeElement;
      const onTree = focused?.matches(WAITING_TREE) === true && body.contains(focused);
      if (!focusIsLoose(body) && !onTree) return true;
      const to = landingIn(body);
      if (to === null) return false;
      place(to);
      const frame = requestAnimationFrame(() => {
        frames.delete(frame);
        if (focusIsLoose(body)) place(to);
      });
      frames.add(frame);
      return true;
    };
    const drawn = new MutationObserver(() => {
      if (take()) drawn.disconnect();
    });
    signal.addEventListener("abort", () => drawn.disconnect(), { once: true });
    if (!take()) drawn.observe(body, { childList: true, subtree: true });
    return () => {
      drawn.disconnect();
      acts.abort();
      for (const frame of frames) cancelAnimationFrame(frame);
    };
  }, [active, body, following, watchFocus]);
}
