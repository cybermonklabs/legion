import { type ReactNode, useId, useRef } from "react";

import type { EvalKind } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { type BoxView, boxViewsOf, keepBoxViews } from "./boxViews";
import { WINDOW_ONLY } from "./narrowing";
import { SectionCharts, useSectionDraw } from "./sectionDraw";
import { UnservedViews } from "./unserved";
import { useDrawnMark } from "./useDrawnMark";
import {
  type EvalsScope,
  type EvalsViewSelect,
  type EvalsViewState,
  type EvalsViewStatus,
  useEvalsViews,
} from "./useEvalsViews";
import { type LayoutViewSelect, useLayoutViews } from "./useLayoutViews";

/** A section's own state: `failed` while any of its views is refused, else `subscribed` while any
 *  has not answered, else `painted`. */
type SectionState = EvalsViewStatus;

function sectionState(statuses: readonly EvalsViewStatus[]): SectionState {
  if (statuses.includes("failed")) return "failed";
  return statuses.includes("subscribed") ? "subscribed" : "painted";
}

/**
 * One section of the Evals tab (dispatch://INFRA-2918/spec R2, R3, R5): its heading, and what its
 * own views answer, painted as each lands, whatever another section's views do. Each section reads
 * its views itself, keeping of each page what it draws (`select`), so a delta of one view renders
 * only the sections that draw something it moved. While a view has not answered the section says
 * so on a line of its own; a refused view shows its error with Retry. While the server does not
 * serve the tab's views (`unserved`, `useUnservedViews`), a section that has not painted says so
 * in place of both. What the section draws of its views is `children`'s: the target cards draw
 * their cards, each as its own view lands, and the other sections their box and then their charts.
 * A section of evals no facet narrows (`windowOnly`) says "window and repository only" under its
 * heading while a facet or the search is set (plan D3). A section shown only once it holds an eval
 * (`untilHeld`) draws nothing before, while its views stay open, unless the server does not serve
 * them or refuses them.
 *
 * Each kind's evals are read from two views where it has a layout view (`useLayoutViews`,
 * `boxViewsOf`): the evals view, which the page applies only once its first screen has painted,
 * and the small layout view that is sized from the same evals. The section's box state (`boxes`)
 * is read from whichever has answered, so the section is settled, shows its box, says "loading…"
 * or hides as soon as one has, and its box has the size it has once drawn, whichever view
 * answered; `data-state` is the evals views' own. A section that shows its box but whose evals
 * views have not all answered draws nothing in it until they have (`LaterSection`). The boxes'
 * views are the same objects while what they read stands (`keepBoxViews`), so a render of the
 * section that moves none of it, one of another view's frames among them, sizes no box again.
 *
 * Once every view has answered or been refused (or none is served), and nothing in it holds its
 * box back (a CI job list still out, `useHoldBox`), the section shows its header and its box: the
 * leading section everything it draws, any other one element of the height it draws at
 * (`SectionBox`, `sectionSizes.ts`), marked `dispatch:evals-section-box:<id>` on the page's
 * performance timeline.
 * It draws its charts when the tab's plan says (`useSectionDraw`: with its box where it leads the
 * page (`leads`), at once where it lies in the viewport, else in the page's idle time or as it is
 * scrolled into view, INFRA-979's ruling (A),
 * dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0), so nothing in its box moves
 * when it does; `data-drawn` says whether it has. The commit in which it first draws every view
 * painted with its charts is marked `dispatch:evals-section:<id>` (`useDrawnMark`).
 */
export function EvalsSection({
  children,
  id,
  kinds,
  leads = false,
  scope,
  select,
  title,
  unserved = false,
  untilHeld = false,
  windowOnly = false,
}: {
  /** Draws the section's views, each as it stands, and the boxes' views of them. */
  children: (views: readonly EvalsViewState[], boxes: readonly BoxView[]) => ReactNode;
  id: string;
  /** The kinds of eval the section reads, each its own view. */
  kinds: readonly EvalKind[];
  /** Whether the section is the page's first, which draws its charts with its box. */
  leads?: boolean;
  scope: EvalsScope;
  /** What the section keeps of each page, of the evals views and of the layout views; all of it
   *  where absent. */
  select?: EvalsViewSelect & LayoutViewSelect;
  title: string;
  /** Whether the server refused one of the tab's views as a frame it cannot read. */
  unserved?: boolean;
  /** Whether the section draws nothing until one of its views holds an eval: the Logged section
   *  of a project with every source missing (spec R19). */
  untilHeld?: boolean;
  /** Whether no eval the section draws is narrowed by the facets. */
  windowOnly?: boolean;
}): ReactNode {
  const headingId = useId();
  const element = useRef<HTMLElement>(null);
  const views = useEvalsViews(scope, kinds, select);
  const layouts = useLayoutViews(scope, kinds, select);
  // The same objects while what they read stands (`keepBoxViews`), so the boxes, memoized on them,
  // size nothing at a render that moves none of it.
  const kept = useRef<readonly BoxView[]>([]);
  const boxes = keepBoxViews(kept.current, boxViewsOf(views, layouts));
  kept.current = boxes;
  const state = sectionState(views.map((view) => view.status));
  // The box state: where each kind's box reads its evals from (`boxViewsOf`), which settles the
  // section, hides it, and says whether its views are out, as `state` did before the layout view.
  const boxState = sectionState(boxes.map((box) => box.status));
  const notServed = unserved && boxState !== "painted";
  const hidden =
    untilHeld &&
    !notServed &&
    boxState !== "failed" &&
    boxes.every((box) => box.items.length === 0);
  // Its size is its last once every box has been read or refused, or none is served.
  const settled = boxState !== "subscribed" || notServed;
  const draw = useSectionDraw(element, {
    box: settled && !hidden,
    boxMark: `dispatch:evals-section-box:${id}`,
    leads,
    settled,
  });
  useDrawnMark(`dispatch:evals-section:${id}`, boxState === "painted" && !hidden && draw.drawn);
  if (hidden) return null;
  return (
    <section
      aria-labelledby={headingId}
      className="flex flex-col gap-2"
      data-drawn={draw.drawn}
      data-section={id}
      data-state={state}
      ref={element}
    >
      <h2 className={`text-[15px] font-semibold ${textPrimaryOnCanvas}`} id={headingId}>
        {title}
      </h2>
      {windowOnly && views.some((view) => view.facets?.set === true) ? (
        <p className={`text-xs ${textMutedOnCanvas}`} data-narrowing="window-only">
          {WINDOW_ONLY}
        </p>
      ) : null}
      {notServed ? <UnservedViews what={title} /> : null}
      {boxState === "failed" && !notServed ? (
        <QueryError
          message={`${title}: could not load.`}
          onRetry={() => {
            for (const view of views) if (view.status === "failed") view.retry();
          }}
        />
      ) : null}
      {boxState === "subscribed" && !notServed ? (
        <p className={`text-sm ${textMutedOnCanvas}`} role="status">
          {title}: loading…
        </p>
      ) : null}
      <SectionCharts draw={draw}>{children(views, boxes)}</SectionCharts>
    </section>
  );
}
