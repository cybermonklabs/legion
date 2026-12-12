/** Preloaded only by the cold ThreadRecord child, before the DOM and application preloads.
 *  Observe actual module loads without changing their source, exports or renderer behavior. */
import { readFileSync } from "node:fs";
import { basename } from "node:path";
import { plugin } from "bun";

export const rowEntryLoads: string[] = [];

plugin({
  name: "observe real row host entries",
  setup(build) {
    build.onLoad(
      {
        filter:
          /\/features\/(?:dashboard\/(?:DashboardTab|dashboard-ask-text)|issue-page\/IssueOutlinePage)\.tsx$/,
      },
      ({ path }) => {
        rowEntryLoads.push(basename(path));
        // Bun's onLoad must return contents. These are the real, unmodified module bytes, as
        // in hold-lazy-loads.ts; no component or import is replaced with a stand-in.
        return { contents: readFileSync(path, "utf8") };
      }
    );
  },
});
