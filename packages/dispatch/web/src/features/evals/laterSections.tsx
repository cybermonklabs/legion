// What the Evals tab's sections but the target cards draw of their views, in a module of its own:
// the tab loads it once the shell's later work goes (`LaterSection`, EvalsTab.tsx), on the tab's
// own address once its first screen has painted, and at once for a section that lies in that
// first screen, so the code the route loads and runs before the target cards draw is the cards',
// the tab's frame and each other section's box (`sectionBoxes.tsx`), which this module's
// sections draw into at the same size (dispatch://INFRA-2918).
import type { ReactNode } from "react";

import { CiHealth } from "./CiHealth";
import { DeploysSection } from "./DeploysSection";
import { LoggedEvals, UnnamedEvals } from "./EveryEval";
import { LegionSection } from "./LegionSection";
import type { LaterSectionId } from "./sectionCharts";
import type { EvalsScope, EvalsViewState } from "./useEvalsViews";

/** What section `id` draws of its views: its own charts and lists, then, for a kind's section,
 *  the computed evals of that kind it does not draw by name; the Logged section, every logged
 *  eval. */
export function LaterSectionContent({
  id,
  project,
  scope,
  views,
}: {
  id: LaterSectionId;
  project: string;
  scope: EvalsScope;
  views: readonly EvalsViewState[];
}): ReactNode {
  switch (id) {
    case "legion":
      return (
        <>
          <LegionSection project={project} repos={scope.repos} views={views} />
          <UnnamedEvals kind="legion" scope={scope} views={views} />
        </>
      );
    case "ci":
      return (
        <>
          <CiHealth scope={scope} views={views} />
          <UnnamedEvals kind="ci" scope={scope} views={views} />
        </>
      );
    case "deploys":
      return (
        <>
          <DeploysSection project={project} views={views} />
          <UnnamedEvals kind="delivery" scope={scope} views={views} />
        </>
      );
    case "logged":
      return <LoggedEvals scope={scope} views={views} />;
  }
}
