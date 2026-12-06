import { type UseQueryResult, useQueries } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";

import { evalsViewQuery } from "../../api/queries";
import {
  compareRange,
  DAY_MS,
  liveWindow,
  MAX_WINDOW_DAYS,
  midnightAfter,
  type WindowChoice,
  windowDays,
} from "../delivery/lib/window";
import { useLaterShellWorkGone } from "../shell/later-work";
import type { EvalsUrlState } from "./evals-url";
import type { EvalsScope } from "./useEvalsViews";

/**
 * The present a page reads its default compare range at: the moment it mounted, and again just
 * after each UTC midnight it stays open past. A preset window is subscribed by its days, so the
 * server moves it to the next day at midnight; this moves the range the tab compares it with to
 * the days before it on the same tick. The timer goes when the page does.
 */
export function useUtcDayClock(): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    // A millisecond past the midnight that ends the day `windowDays` reads `now` in: at midnight
    // itself a preset's days still end the day before. A timer that fires early still reads the
    // new day.
    const next = midnightAfter(now) + 1;
    const timer = setTimeout(
      () => setNow(Math.max(Date.now(), next)),
      Math.max(next - Date.now(), 0)
    );
    return () => clearTimeout(timer);
  }, [now]);
  return now;
}

/** What every evals view of the tab shares (plan D2, D3, D7a): the project, the header's window as
 *  the live socket names it, its compare range, read at the present `useUtcDayClock` keeps, the
 *  repositories, the merge timeline's facets but the repository and its search the tab subscribes
 *  (`narrowing`, `narrowingQuery`), the narrowing of the delivery view drawn while that of
 *  `narrowing` has not answered (`held`), and the one the facets set while the tab has not
 *  subscribed it yet (`wanted`, `useTabScopes`). It is the same object while none of those changes,
 *  so a render subscribes nothing again. */
export function useEvalsScope(
  project: string,
  state: EvalsUrlState,
  {
    narrowing = "",
    held = narrowing,
    wanted = narrowing,
  }: Partial<Pick<EvalsScope, "narrowing" | "held" | "wanted">> = {}
): EvalsScope {
  const now = useUtcDayClock();
  // The brush is the target cards' alone (`useCardsScope`), so it moves no other view's scope.
  const { compare, repos, window: choice } = state;
  return useMemo(
    () => ({
      project,
      window: liveWindow(choice),
      compare: compareRange(compare, choice, now),
      repos,
      narrowing,
      held,
      wanted,
    }),
    [project, choice, compare, repos, now, narrowing, held, wanted]
  );
}

/** The days the target cards read while the merge timeline's brush is set (decision 3): the whole
 *  UTC days the brushed span touches, at most the MAX_WINDOW_DAYS that end with its last, as a
 *  custom window; null with no brush. */
export function brushDays(brush: EvalsUrlState["brush"]): { from: string; to: string } | null {
  if (brush === null) return null;
  const days = windowDays({ kind: "custom", from: brush.start, to: brush.end }, Date.now());
  const to = Date.parse(days.to);
  const from = Math.max(Date.parse(days.from), to - MAX_WINDOW_DAYS * DAY_MS);
  return { from: new Date(from).toISOString(), to: days.to };
}

/** What the target cards' views share (decision 3): the tab's scope, or, while the merge
 *  timeline's brush is set, the same over the brushed days (`brushDays`), compared as the header
 *  compares a window of those days. The cards alone follow the brush; every other section keeps
 *  the header's window. */
function useCardsScope(scope: EvalsScope, state: EvalsUrlState): EvalsScope {
  const { brush, compare } = state;
  return useMemo(() => {
    const days = brushDays(brush);
    if (days === null) return scope;
    const choice: WindowChoice = { kind: "custom", ...days };
    return {
      ...scope,
      compare: compareRange(compare, choice, Date.now()),
      window: liveWindow(choice),
    };
  }, [scope, brush, compare]);
}

/** A view's select that keeps only that it has answered, so its reader renders again only when
 *  that changes. */
const answered = (): true => true;

/** Whether every view handed has answered. */
const allAnswered = (views: readonly UseQueryResult<true>[]): boolean =>
  views.every((view) => view.data === true);

/**
 * The scopes of the tab's views (plan D3, D7a, D25; "The tab's first paint is not narrowed"): the
 * header's (`useEvalsScope`) and the target cards' (`useCardsScope`). Both subscribe the narrowing
 * the tab drew last (`held`, none on the first paint), the facets set (`narrowing`) wanted
 * meanwhile, until every delivery view of it has landed or been refused, and, where the page
 * opened on the tab, until the tab's first screen has painted too: the tab's route holds the
 * shell's later work until then (`main.tsx`, `firstScreenDrawn`), and the tab waits for the moment
 * the shell's later parts wait for (`useLaterShellWorkGone`), BOOT_WORK_HOLD_MS after the page
 * started at the latest. So a tab opened from an address that sets a facet but the repository, or
 * the search, paints first from the unnarrowed delivery views alone, the narrowed cards under their
 * loading mark, and no narrowed read runs beside that paint, where it would share Dispatch's
 * database with the paint's own reads. Once that screen has painted, and on a tab the reader
 * opened from another page of the app, the narrowing waits for the held views alone. Then both
 * subscribe `narrowing`, holding the narrowing drawn last until every delivery view of `narrowing`
 * has answered: each section reads the held views beside the narrowed ones (`useEvalsViews`), so a
 * facet changed on an open tab, whose held views have landed already, leaves the views it drew on
 * screen until those of the facets set land. Then the tab holds `narrowing`, and the views it
 * held, which no section reads any more, are unsubscribed.
 */
export function useTabScopes(
  project: string,
  state: EvalsUrlState,
  narrowing: string
): { scope: EvalsScope; cards: EvalsScope } {
  const [held, setHeld] = useState("");
  const [subscribed, setSubscribed] = useState("");
  // Whether the first screen of the route that held the shell's later work has painted, or none
  // held it: once true, it stays true.
  const painted = useLaterShellWorkGone();
  const scope = useEvalsScope(project, state, { held, narrowing: subscribed, wanted: narrowing });
  const cards = useCardsScope(scope, state);
  const scopes = [...new Set([scope, cards])];
  const heldLanded = useQueries({
    queries:
      subscribed === narrowing
        ? []
        : scopes.map((each) => ({
            ...evalsViewQuery({ ...each, narrowing: held, kind: "delivery", offset: 0 }),
            select: answered,
          })),
    combine: (views) => views.every((view) => view.data === true || view.isError),
  });
  const landed = useQueries({
    queries:
      held === subscribed
        ? []
        : scopes.map((each) => ({
            ...evalsViewQuery({ ...each, kind: "delivery", offset: 0 }),
            select: answered,
          })),
    combine: allAnswered,
  });
  useEffect(() => {
    if (heldLanded && painted) setSubscribed(narrowing);
  }, [heldLanded, painted, narrowing]);
  useEffect(() => {
    if (landed) setHeld(subscribed);
  }, [landed, subscribed]);
  return { cards, scope };
}
