// The views the Evals tab's first paint reads, from its address alone (dispatch://INFRA-2918):
// the route opens them as it matches (`holdFirstPaint`, firstPaint.ts), and before that the page's
// head subscribes them as the document is parsed (`bootFirstPaint`), so Dispatch reads them while
// the page's scripts load. Both read them here, so the head's views are the route's, which the
// page's live socket gives the route's queries rather than subscribing them again. Nothing here
// imports React or the query cache: `web/vite.config.ts` writes `bootFirstPaint` into the head
// whole.
import { startLiveBoot } from "../../api/live-boot";
import {
  evalsLayoutLiveView,
  evalsLiveView,
  itemsLiveView,
  legionReadLiveView,
} from "../../api/live-views";
import type { EvalKind, EvalsViewParams, ItemsViewParams } from "../../api/queries";
import type { DeliveryLiveView } from "../../api/types";
import {
  compareRange,
  liveWindow,
  readCompare,
  readRepos,
  readWindow,
} from "../delivery/lib/window";
import { JOB_LISTS, type JobListId, jobListView } from "./jobLists";
import { LAYOUT_KINDS } from "./layoutViews";

/**
 * The kinds whose evals views the Evals tab's first render opens: every kind, since the reads that
 * hide the Legion or the delivery and CI sections (the project's Legion daemon and its delivery
 * settings) have not answered yet (`EvalsTab`, `sectionsOf`).
 */
const FIRST_PAINT_KINDS: readonly EvalKind[] = ["delivery", "legion", "ci", "experiment"];

/** The views of the tab's first paint (`firstPaintViews`). */
export interface FirstPaintViews {
  /** One evals view of each of FIRST_PAINT_KINDS. */
  readonly evals: readonly EvalsViewParams[];
  /** One layout view of each of LAYOUT_KINDS (`layoutViews.ts`), over the evals views' scope: the
   *  small answer the boxes are sized from while those kinds' evals views are held. */
  readonly layouts: readonly EvalsViewParams[];
  /** The CI section's two job lists' items views. */
  readonly jobLists: readonly (readonly [JobListId, ItemsViewParams])[];
  /** The project whose daemon's newest read the header's legion-read view reads. */
  readonly legionRead: string;
}

/**
 * The live views the Evals tab of `project` opens for its first paint at an address whose query is
 * `search`, at `now`: one evals view of each of FIRST_PAINT_KINDS over the header's window, its
 * compare range and the repositories the address names, none narrowed, since the first paint is
 * never narrowed (plan D25, `useTabScopes`), the layout view of each of LAYOUT_KINDS over the same
 * scope, which Dispatch answers from the read of the evals view of that kind, and the header's
 * legion-read view (plan D23), which its first render opens; and the CI section's two job lists'
 * items views, which the lists open only once the CI evals view has answered (`CiHealth`). They
 * are the views `useEvalsScope`, `useEvalsViews`, `useLayoutViews` and the job lists build from
 * the same address, so the tab takes over their subscriptions rather than opening its own.
 */
export function firstPaintViews(
  project: string,
  search: URLSearchParams,
  now: number
): FirstPaintViews {
  const choice = readWindow(search);
  const scope = {
    project,
    window: liveWindow(choice),
    compare: compareRange(readCompare(search), choice, now),
    repos: readRepos(search),
    narrowing: "",
  };
  return {
    evals: FIRST_PAINT_KINDS.map((kind) => ({ ...scope, kind, offset: 0 })),
    layouts: LAYOUT_KINDS.map((kind) => ({ ...scope, kind, offset: 0 })),
    jobLists: JOB_LISTS.map((id) => [id, jobListView(id, scope)] as const),
    legionRead: project,
  };
}

/** The Evals tab's route as app.tsx's router matches it (`/projects/:key/evals`): in any case,
 *  with any trailing slashes, its key one segment. */
const EVALS_TAB_ROUTE = /^\/projects\/([^/]+)\/evals\/*$/i;

/** The project whose Evals tab `pathname` addresses, its key decoded as the router decodes it, or
 *  null for any other address and for a key that does not decode. */
export function evalsTabProject(pathname: string): string | null {
  const key = EVALS_TAB_ROUTE.exec(pathname)?.[1];
  if (key === undefined) return null;
  try {
    return decodeURIComponent(key);
  } catch {
    return null;
  }
}

/** The views of the tab's first paint (`firstPaintViews`) as the live socket subscribes them: the
 *  evals views, then the layout views, so each evals view is subscribed before the layout view
 *  that follows it (`evals-layout` follows the evals view of its query, as Dispatch holds it). */
export function firstPaintLiveViews(views: FirstPaintViews): DeliveryLiveView[] {
  return [
    ...views.evals.map(evalsLiveView),
    ...views.layouts.map(evalsLayoutLiveView),
    ...views.jobLists.map(([, params]) => itemsLiveView(params)),
    legionReadLiveView(views.legionRead),
  ];
}

/**
 * What the page's head runs (`web/src/head.ts`): on an address of the Evals tab, it opens the
 * page's live socket and subscribes the views of the tab's first paint at `now`
 * (`startLiveBoot`), so Dispatch reads them while the page's scripts load
 * (dispatch://INFRA-2918). On any other address it does nothing.
 */
export function bootFirstPaint(location: { pathname: string; search: string }, now: number): void {
  const project = evalsTabProject(location.pathname);
  if (project === null) return;
  startLiveBoot(
    firstPaintLiveViews(firstPaintViews(project, new URLSearchParams(location.search), now))
  );
}
