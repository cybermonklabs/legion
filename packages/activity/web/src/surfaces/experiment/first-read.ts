import { apiRoutes } from "../../../../shared/page-markers";
import type { ActivityRead, FirstRead } from "../../surface";

/**
 * The experiments one page of the chooser's list holds. The page's own paging and this first
 * read take the same limit, so the address below is the address the page asks for.
 */
export const experimentListLimit = 50;

/**
 * Experiment's first read: the chosen experiments when the scope names them, otherwise the first
 * page of the list of experiments with sessions in the window, which the page offers to choose
 * from. The page's two queries and the server's HTML answer all build it here.
 */
export const experimentFirstRead = {
  path: "/experiment",
  read(selection): ActivityRead {
    return selection.scope.kind === "experiments"
      ? { path: apiRoutes.experiment, selection, query: {} }
      : {
          path: apiRoutes.experimentList,
          selection: { scope: { kind: "all" }, window: selection.window },
          query: { limit: String(experimentListLimit), offset: "0" },
        };
  },
} satisfies FirstRead;

// The name the server's discovery reads (server/first-reads.ts).
export { experimentFirstRead as firstRead };
