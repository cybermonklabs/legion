// What the Evals tab says where the server it reached does not serve its views
// (dispatch://INFRA-2918/artifact/plan-md): a server of the release before
// this page's knows no view kind of the tab's (`evals`, `evals-layout`, `items`, `legion-read`,
// `project-timeline`) and refuses each subscription of one as a frame it cannot read
// (INVALID_FRAME). The page then closes its socket and reconnects (`createLiveSocket`), which drops
// the refusals of the tab's other views, so a refusal of one of them stands for every view of the
// tab that has not answered. A view a later process answers paints as ever.
//
// The page's queries ask a refused view twice more (`queryRetry`), and each such refusal costs a
// socket and a longer backoff, so a view's query fails (`error`) only on its third refusal, many
// seconds on. A refusal is therefore read as it arrives, from the attempt it failed
// (`failureReason`), not from the query's last word.
import { useQueries } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { ApiError } from "../../api/client";
import {
  type EvalKind,
  evalsLayoutViewQuery,
  evalsViewQuery,
  legionReadViewQuery,
} from "../../api/queries";
import { textMutedOnCanvas } from "../../theme/classes";
import { LAYOUT_KINDS } from "./layoutViews";
import type { EvalsScope } from "./useEvalsViews";

/** Whether `error` is the server refusing one of the tab's views as a frame it cannot read. */
export function isUnservedView(error: unknown): boolean {
  return error instanceof ApiError && error.code === "INVALID_FRAME";
}

/** Whether the query of one of the tab's views holds the server's refusal of it as a frame it
 *  cannot read: as its error, or, while the page asks the view again, as the reason the attempt
 *  last failed. */
function refused(result: { readonly error: unknown; readonly failureReason: unknown }): boolean {
  return isUnservedView(result.error) || isUnservedView(result.failureReason);
}

/** Whether the server refused one of the tab's first views so: the evals views of `kinds`, and the
 *  header's daemon read where the project has a daemon (`daemon`); or a layout view of a kind that
 *  has one (`LAYOUT_KINDS`) while none of the others has answered. The layout view is one the page
 *  can do without (`optionalView`, `api/live-socket.ts`): a server that answers another view of
 *  the tab and lacks that alone serves the tab, so its refusal stands for the tab's views only
 *  until another answers. The tab renders again only when that answer changes, and the views'
 *  queries are built again only for another scope, other kinds or another daemon answer, as each
 *  section's (`useEvalsViews`, `useLayoutViews`). */
export function useUnservedViews(
  scope: EvalsScope,
  kinds: readonly EvalKind[],
  daemon: boolean
): boolean {
  // The views the server serves or lacks as one come first, the layout views, which it may lack
  // alone, after them.
  const { layouts, queries } = useMemo(() => {
    const layoutKinds = kinds.filter((kind) => LAYOUT_KINDS.includes(kind));
    return {
      layouts: layoutKinds.length,
      queries: [
        ...kinds.map((kind) => evalsViewQuery({ ...scope, kind, offset: 0 })),
        ...(daemon ? [legionReadViewQuery(scope.project)] : []),
        ...layoutKinds.map((kind) => evalsLayoutViewQuery({ ...scope, kind, offset: 0 })),
      ],
    };
  }, [daemon, kinds, scope]);
  return useQueries({
    queries,
    combine: (results) => {
      const others = results.slice(0, results.length - layouts);
      return (
        others.some(refused) ||
        (results.slice(others.length).some(refused) && !others.some((result) => result.isSuccess))
      );
    },
  });
}

/** The line a part of the tab (`what`) shows in place of its numbers while the server does not
 *  serve the tab's views. */
export function UnservedViews({ what }: { what: string }): ReactNode {
  return (
    <p className={`text-sm ${textMutedOnCanvas}`} data-unserved role="status">
      {`${what}: the server does not serve the Evals tab's views yet.`}
    </p>
  );
}
