/** The layout rows' reading plan: the reads one layout case runs, at which widths and in which
 *  states (`layoutReadsOf`), and the time its row gets for them (`layoutRowTimeoutMs`), counted
 *  from that same list so the time follows the reads. `checkLayout` (`e2e/layout-check.ts`) runs
 *  the plan. */
import { BODY_FRAME_TUPLES, LIVE_BODY_WIDTHS } from "./layout-issue-routes";
import { LAYOUT_WIDTHS } from "./layout-measure";
import {
  ISSUE_DETAILS_GROUPS,
  type LayoutCase,
  type LayoutRoute,
  type LayoutState,
} from "./layout-routes";

/** The groups a reading of `route` must mark: the route's own, and in a state the state's too,
 *  since a state draws on the page its route loads. */
export function requiredGroupsOf(
  route: Pick<LayoutRoute, "requiredGroups">,
  state?: Pick<LayoutState, "requiredGroups">
): string[] {
  return [...(route.requiredGroups ?? []), ...(state?.requiredGroups ?? [])];
}

/** Both the time budget and the readings use this sorted union. */
export function layoutWidthsOf(route: Pick<LayoutRoute, "extraWidths">): number[] {
  return [...new Set([...LAYOUT_WIDTHS, ...(route.extraWidths ?? [])])].sort((a, b) => a - b);
}

export type LayoutRead =
  | { readonly kind: "route"; readonly width: number; readonly state?: LayoutState }
  | {
      readonly kind: "pair";
      readonly width: number;
      readonly body?: number;
      readonly state: LayoutState;
    }
  | {
      readonly kind: "inset" | "contents-switch" | "text-resize";
      readonly width: number;
      readonly body: number;
    };

/** The case descriptor partitions comparisons and counts only the loads this mode executes. */
export function layoutReadsOf({ route, mode }: LayoutCase): LayoutRead[] {
  const reads: LayoutRead[] = [];
  if (mode !== "pairs") {
    for (const width of layoutWidthsOf(route)) {
      reads.push({ kind: "route", width });
      for (const state of route.states ?? []) {
        if (state.widths === undefined || state.widths.includes(width))
          reads.push({ kind: "route", state, width });
      }
    }
  }
  if (mode !== "unmodified" && route.newIssuePage === true) {
    for (const state of route.bodyStates ?? []) {
      for (const width of LIVE_BODY_WIDTHS) reads.push({ kind: "pair", state, width });
      for (const { viewport, body } of BODY_FRAME_TUPLES)
        reads.push({ kind: "pair", state, width: viewport, body });
    }
    reads.push({ kind: "inset", width: 896, body: 544 });
    if (route.issueView === "conversation")
      reads.push({ kind: "contents-switch", width: 1440, body: 1056 });
    if (["conversation", "decisions", "verification"].includes(route.issueView ?? ""))
      reads.push({ kind: "text-resize", width: 1440, body: 1056 });
  }
  return reads;
}

/** The widths at which a plain route read of a route with document comments holds them through
 *  every sidebar disclosure (`preserveDocumentComments`): a phone, the middle band, a desktop. */
export const COMMENT_PRESERVATION_WIDTHS: readonly number[] = [390, 900, 1440];

/** The steps of `preserveDocumentComments` at `width` that wait on the page, in the bands it
 *  reads from the viewport. Each list of the stress issue's sidebar drawn past its cap takes one
 *  press of its "+N"; `ISSUE_DETAILS_GROUPS` names those lists, so their count is that list's
 *  length. History and the collaborators are one disclosure each. A phone first exercises the
 *  sidebar with the sheet closed, then reopens the sheet and proves the page under it inert
 *  (`expectSheetInert`); the middle band folds the sidebar by press and by Shift+M, and opens it
 *  again where it is shut. */
function commentPreservationSteps(width: number): number {
  const disclosures = ISSUE_DETAILS_GROUPS.length + 2;
  if (width <= 761) return 2 + disclosures;
  if (width < 1280) return 3 + disclosures;
  return disclosures;
}

/** The reads one `read` of `route` counts toward its row's time: each fresh load, a pair's
 *  reference among them. A route with document comments counts its real work as reads too: the
 *  document's opening on each load (Enter on the anchored block's row and the draw), a route
 *  read's press on the mark that opens the drawer or the phone's sheet, and, on a plain route
 *  read at a preservation width, each step of `preserveDocumentComments` that waits on the
 *  page. A route read at 3840 px in the state that holds open a list the reader sets
 *  (`readerSetList`) counts two more: its second load and the drag of the divider in it, which
 *  puts the list at its widest (`readWidestList`). */
export function countedReadsOf(
  route: Pick<LayoutRoute, "documentComments" | "newIssuePage" | "readerSetList">,
  read: LayoutRead
): number {
  const loads = read.kind === "pair" ? 2 : 1;
  const widest =
    read.kind === "route" &&
    read.width === 3840 &&
    route.readerSetList !== undefined &&
    read.state?.name === route.readerSetList.state
      ? 2
      : 0;
  if (route.documentComments !== true) return loads + widest;
  if (read.kind !== "route") return loads * 2;
  const preserved =
    route.newIssuePage === true &&
    read.state === undefined &&
    COMMENT_PRESERVATION_WIDTHS.includes(read.width);
  return 3 + widest + (preserved ? commentPreservationSteps(read.width) : 0);
}

/** Six seconds per counted read (`countedReadsOf`), each pair's reference among them, never
 *  under 60 s; no duplicated route cost. */
export function layoutRowTimeoutMs(layoutCase: LayoutCase): number {
  const counted = layoutReadsOf(layoutCase).reduce(
    (total, read) => total + countedReadsOf(layoutCase.route, read),
    0
  );
  return Math.max(60_000, counted * 6_000);
}
