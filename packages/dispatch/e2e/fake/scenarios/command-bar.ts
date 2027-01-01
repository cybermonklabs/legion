/** The command bar over the shell's world: a question it answers with a citation and a table, a
 *  request it plans as one row for each issue it names, and one finished conversation in
 *  History. Type "Which issues wait on the lease handover?" to ask, and "Raise CORE-12 and CORE-9
 *  to P1" to plan; the plan runs once approved, and Undo sets the priorities back. */

import { goingEndpoints } from "../endpoints/going";
import { replacing } from "../hidden";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export function commandBarScenario(): Scenario {
  const shell = shellScenario();
  const going = goingEndpoints([
    { minutesAgo: 120, words: "Which search notice did we settle on?" },
  ]);
  const shellRoutes = going.filter((endpoint) =>
    shell.endpoints.some(
      (shared) => shared.method === endpoint.method && shared.path === endpoint.path
    )
  );
  return {
    ...shell,
    description: "the command bar: a cited answer with a table, a plan of two rows, and History",
    endpoints: [
      ...replacing(shell.endpoints, ...shellRoutes),
      ...going.filter((endpoint) => !shellRoutes.includes(endpoint)),
    ],
  };
}
