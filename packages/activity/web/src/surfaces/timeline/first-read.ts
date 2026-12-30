import { apiRoutes } from "../../../../shared/page-markers";
import type { FirstRead } from "../../surface";

/**
 * Timeline's first read: the first page of the selection's rows. The page's query and the
 * server's HTML answer both build it here.
 */
export const timelineFirstRead = {
  path: "/timeline",
  read(selection) {
    return { path: apiRoutes.timeline, selection, query: {} };
  },
} satisfies FirstRead;

// The name the server's discovery reads (server/first-reads.ts).
export { timelineFirstRead as firstRead };
