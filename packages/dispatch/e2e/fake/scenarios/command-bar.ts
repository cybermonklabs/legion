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
