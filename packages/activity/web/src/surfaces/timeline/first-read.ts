import type { FirstRead } from "../../surface";

/** The first page of Timeline data. */
export const timelineReadPath = "/api/timeline";

/**
 * Timeline's first read: the first page of the selection's rows. The page's query and the
 * server's HTML answer both build it here.
 */
export const timelineFirstRead = {
  path: "/timeline",
  read(selection) {
    return { path: timelineReadPath, selection, query: {} };
  },
} satisfies FirstRead;

// The name the server's discovery reads (server/first-reads.ts).
export { timelineFirstRead as firstRead };
