import { type QueryClient, type QueryKey, QueryObserver } from "@tanstack/react-query";

import { holdLiveFrames, releaseLiveBoot } from "../../api/live-socket";
import {
  evalsLayoutViewQuery,
  evalsViewQuery,
  itemsViewQuery,
  legionReadViewQuery,
} from "../../api/queries";
import type { DeliveryLiveView } from "../../api/types";
import { firstScreenPainted, holdBootWork, releaseBootWork } from "../shell/boot-work";
import { onceLaterShellWorkGoes } from "../shell/later-work";
import { firstPaintViews } from "./firstPaintViews";
import { JOB_LISTS, type JobListId } from "./jobLists";
import { LAYOUT_KINDS } from "./layoutViews";

/** The queries of the views the Evals tab's first paint reads (`firstPaintViews`); `ci`, the CI
 *  evals view's, which the tab observes only while it draws the CI section. */
function firstPaintQueries(project: string, search: URLSearchParams, now: number) {
  const views = firstPaintViews(project, search, now);
  return {
    ci: views.evals.filter(({ kind }) => kind === "ci").map(evalsViewQuery),
    evals: views.evals.map(evalsViewQuery),
    jobLists: views.jobLists.map(([id, params]) => [id, itemsViewQuery(params)] as const),
    layouts: views.layouts.map(evalsLayoutViewQuery),
    legionRead: legionReadViewQuery(views.legionRead),
  };
}

/** Whether the query at `queryKey` has an observer. */
function isObserved(queryClient: QueryClient, queryKey: QueryKey): boolean {
  return (
    (queryClient.getQueryCache().find({ exact: true, queryKey })?.getObserversCount() ?? 0) > 0
  );
}

/** A route's hold of the views it opened for the tab: the observers of the views the tab's first
 *  render opens (`views`), until the tab has mounted, and each job list's (`jobLists`), until the
 *  list the CI section draws observes its view, which it does only once the section draws: the
 *  section's box (`SectionBox`) observes the view too, but gives way to the list it draws. A route
 *  that finds the tab mounted opens no `views`. */
interface Hold {
  readonly views: (() => void)[];
  readonly jobLists: Map<JobListId, () => void>;
}

/** Each client's hold of the views a route opened for the tab, until the tab takes them over. */
const holds = new WeakMap<QueryClient, Hold>();

/** Stops each of `stops`, once. */
function letGo(stops: (() => void)[]): void {
  for (const stop of stops.splice(0)) stop();
}

/**
 * Opens the views the Evals tab's first paint reads (`firstPaintViews`) as its route matches,
 * before the page's code has loaded and before the tab draws, so their reads on Dispatch run while
 * the page loads (dispatch://INFRA-2918: the tab's own first subscribe came well after the
 * navigation, and the job lists' after the CI evals view's frame was drawn). Each is held by an
 * observer of its own: the views of the tab's first render until the tab has mounted
 * (`releaseFirstPaint`), whose own observers then hold the views it opened, so a view the tab
 * does not open after all is unsubscribed with the hold; each job list's until the list the CI
 * section draws has mounted (`releaseJobList`), so no view is dropped as the section's box gives
 * way to it, or until the tab draws no CI section (`releaseJobLists`); and every
 * one until the returned release, which the route calls as it leaves. Where one of the views of the
 * tab's first render is observed already, the tab is mounted, and its own observers hold those
 * views: the route holds the job lists' views alone, and only while the tab observes the CI evals
 * view, since the CI box opens the lists only once that view's answer has rendered, a turn after
 * the head's answer resolves, and nothing else would keep the head's subscriptions of them
 * (`releaseLiveBoot`) until then. A tab mounted with no CI section has let go of the lists
 * (`releaseJobLists`) before the route's effect runs, so the route holds none for it.
 *
 * Where the page's head subscribed these views as the document was parsed (`bootFirstPaint`), each
 * observer's query takes the head's subscription of its view over, with what Dispatch has sent of
 * it, and nothing is subscribed again; a view the head subscribed that none of them reads (an
 * address the head read otherwise, or a day that turned between the two reads) is unsubscribed
 * then (`releaseLiveBoot`).
 */
export function holdFirstPaint(
  queryClient: QueryClient,
  project: string,
  search: URLSearchParams,
  now: number
): () => void {
  const { ci, evals, jobLists, layouts, legionRead } = firstPaintQueries(project, search, now);
  const observed = [...evals.map((view) => view.queryKey), legionRead.queryKey].some((queryKey) =>
    isObserved(queryClient, queryKey)
  );
  const holdsJobLists = !observed || ci.some((view) => isObserved(queryClient, view.queryKey));
  const previous = holds.get(queryClient);
  if (previous !== undefined) {
    letGo(previous.views);
    releaseJobLists(queryClient);
  }
  const hold: Hold = {
    views: observed
      ? []
      : [
          ...evals.map((view) => new QueryObserver(queryClient, view).subscribe(() => {})),
          ...layouts.map((view) => new QueryObserver(queryClient, view).subscribe(() => {})),
          new QueryObserver(queryClient, legionRead).subscribe(() => {}),
        ],
    jobLists: new Map<JobListId, () => void>(
      holdsJobLists
        ? jobLists.map(([id, view]) => [
            id,
            new QueryObserver(queryClient, view).subscribe(() => {}),
          ])
        : []
    ),
  };
  holds.set(queryClient, hold);
  releaseLiveBoot(queryClient);
  return () => {
    if (holds.get(queryClient) !== hold) return;
    letGo(hold.views);
    releaseJobLists(queryClient);
    holds.delete(queryClient);
  };
}

/** Lets go of the views of the tab's first render a route opened for the Evals tab
 *  (`holdFirstPaint`), once the tab's own observers hold those it opened. */
export function releaseFirstPaint(queryClient: QueryClient): void {
  const hold = holds.get(queryClient);
  if (hold !== undefined) letGo(hold.views);
}

/** Lets go of the items view of the job list `id` a route opened for the Evals tab, once the
 *  list's own observer holds it. */
export function releaseJobList(queryClient: QueryClient, id: JobListId): void {
  const jobLists = holds.get(queryClient)?.jobLists;
  jobLists?.get(id)?.();
  jobLists?.delete(id);
}

/** Lets go of both job lists' items views a route opened for the Evals tab: the tab draws no CI
 *  section, so no list takes them over. */
export function releaseJobLists(queryClient: QueryClient): void {
  for (const id of JOB_LISTS) releaseJobList(queryClient, id);
}

/** The Evals tab's name for its hold on the page's boot work (`features/shell/boot-work.ts`). */
const BOOT_WORK_HOLDER = "evals-tab";

/**
 * Holds the page's boot work until the tab has drawn every section (`bootWorkMayRun`), and the
 * shell's later work with it until the tab's first screen has painted (`firstScreenDrawn`): the
 * headless Markdown renderer's chunks, and the parts and the reads of the shell that nothing on
 * the tab's first screen shows (`features/shell/boot-work.ts`), so that their work on the main
 * thread does not delay the tab's first paint (dispatch://INFRA-2918). The page calls it
 * before its first render, on an address of the tab (main.tsx), since the shell asks for both as
 * it first commits, long before the tab's route renders.
 */
export function holdBootWorkForTab(): void {
  holdBootWork(BOOT_WORK_HOLDER);
}

/** Whether `view` is a view of kind `kind` (`evals` or `evals-layout`) of `project`: the view's
 *  own query names its eval kind. */
function readsKind(
  view: DeliveryLiveView,
  name: "evals" | "evals-layout",
  project: string,
  kind: string
): boolean {
  return (
    view.kind === name &&
    view.project === project &&
    new URLSearchParams(view.query).get("kind") === kind
  );
}

/**
 * Keeps the frames of the evals views of each of LAYOUT_KINDS unread, as they come off the page's
 * live socket (`holdLiveFrames`), until the tab's first screen has painted
 * (`firstScreenDrawn`, and `BOOT_WORK_HOLD_MS` at the latest), or Dispatch refuses the layout
 * view of the kind (an older build, which serves the tab's other views): the two largest answers
 * of the tab, 423 and 389 KB of JSON at 84 days, are then read and applied after the first screen
 * has painted rather than before it, in the order they arrived, a delta among them
 * (dispatch://INFRA-2918). Until then the boxes and the Legion target cards draw from the layout
 * views (`boxViewsOf`). The page calls it as it starts, on an address of the tab, after it holds
 * the boot work (`holdBootWorkForTab`) and before it takes its head's socket over
 * (`adoptLiveBoot`), whose frames are read as that socket is taken over. Of `project`'s views
 * alone.
 */
export function holdTabFrames(queryClient: QueryClient, project: string): void {
  const releases = LAYOUT_KINDS.map((kind) =>
    holdLiveFrames(queryClient, {
      endsOnRefusal: (view) => readsKind(view, "evals-layout", project, kind),
      keeps: (view) => readsKind(view, "evals", project, kind),
    })
  );
  onceLaterShellWorkGoes(() => {
    for (const release of releases) release();
  });
}

/**
 * The tab's first screen is drawn (`SectionDrawing`'s `onFirstScreenDrawn`): the shell's later
 * work, which the page held for the tab, may run, and the tab subscribe the narrowing its address
 * sets (`useTabScopes`), once the browser has presented that drawing, two animation frames on,
 * which is when a measurement of the tab's first paint reads it painted (packages/envoy's
 * evalbench/tab/lib.ts).
 */
export function firstScreenDrawn(): void {
  requestAnimationFrame(() => requestAnimationFrame(() => firstScreenPainted(BOOT_WORK_HOLDER)));
}

/** Lets the page's boot work run, the shell's later work with it: the tab has drawn every
 *  section, or its route has gone. */
export function bootWorkMayRun(): void {
  releaseBootWork(BOOT_WORK_HOLDER);
}
