import { apiRoutes } from "../../../../shared/page-markers";
import type { FirstRead } from "../../surface";

/**
 * Overview's first read: the overview of the selection, at the checkpoint (`since`) and the
 * observation time (`observedAt`) when the address names them. The page's query and the server's
 * HTML answer both build it here.
 */
export const overviewFirstRead = {
  path: "/",
  queryParameters: [
    { name: "since", resetOnScopeChange: true },
    { name: "observedAt", resetOnScopeChange: true },
  ],
  read(selection, queryParameters) {
    const since = queryParameters.get("since");
    const observedAt = queryParameters.get("observedAt");
    return {
      path: apiRoutes.overview,
      selection,
      query: {
        ...(since === null ? {} : { since }),
        ...(observedAt === null ? {} : { observedAt }),
      },
    };
  },
} satisfies FirstRead;

// The name the server's discovery reads (server/first-reads.ts).
export { overviewFirstRead as firstRead };
