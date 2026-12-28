import type { FirstRead } from "../../surface";

/**
 * Experiment's first read: the chosen experiments when the scope names them, otherwise the list
 * of experiments with sessions in the window, which the page offers to choose from. The page's
 * two queries and the server's HTML answer all build it here.
 */
export const experimentFirstRead = {
  path: "/experiment",
  read(selection) {
    return selection.scope.kind === "experiments"
      ? { path: "/api/experiment", selection, query: {} }
      : {
          path: "/api/experiment/list",
          selection: { scope: { kind: "all" }, window: selection.window },
          query: {},
        };
  },
} satisfies FirstRead;

// The name the server's discovery reads (server/first-reads.ts).
export { experimentFirstRead as firstRead };
