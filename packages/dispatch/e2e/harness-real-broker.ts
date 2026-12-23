import { realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";

import {
  busProjectNames,
  clockProjectNames,
  type FileSelection,
  filesOnCommandLine,
  nestingLayoutProjectName,
  projectsOnCommandLine,
  stubProjectNames,
  viewAckTimingProjectNames,
} from "./configurations";
import { usesFakeBroker } from "./harness-broker";
import { harnessProcessCount } from "./harness-processes";

export const realBrokerVariable = "DISPATCH_E2E_REAL_BROKER";

const brokerSpec = fileURLToPath(new URL("./broker-approval.e2e.ts", import.meta.url));

const projectsWithoutTheSpec: readonly string[] = [
  ...clockProjectNames,
  ...viewAckTimingProjectNames,
  ...busProjectNames,
  ...stubProjectNames,
  nestingLayoutProjectName,
];

function reachesTheSpec(files: FileSelection, projects: readonly string[]): boolean {
  if (files.userInterface) return true;
  if (projects.length > 0 && projects.every((name) => projectsWithoutTheSpec.includes(name))) {
    return false;
  }
  return files.keeps(brokerSpec) || files.keeps(realpathSync(brokerSpec));
}

function realBrokerSelection(argv: readonly string[], env: NodeJS.ProcessEnv): boolean {
  const possible = usesFakeBroker && harnessProcessCount === 1;
  const grouped = env.DISPATCH_E2E_GROUP_BROKER;
  if (grouped !== undefined) {
    if (grouped !== "0" && grouped !== "1") {
      throw new Error(
        `DISPATCH_E2E_GROUP_BROKER must be "0" or "1", not ${JSON.stringify(grouped)}`
      );
    }
    const answer = possible && grouped === "1";
    env[realBrokerVariable] = answer ? "1" : "0";
    return answer;
  }
  const files = filesOnCommandLine(argv);
  if (files !== undefined) {
    const answer = possible && reachesTheSpec(files, projectsOnCommandLine(argv));
    env[realBrokerVariable] = answer ? "1" : "0";
    return answer;
  }
  const handed = env[realBrokerVariable] ?? "";
  if (handed === "0") return false;
  if (handed === "" || handed === "1") return possible;
  throw new Error(
    `${realBrokerVariable} must be "1", "0" or unset, not ${JSON.stringify(handed)}. A ` +
      "`playwright test` run writes it for its workers and listeners from the files and projects " +
      "its command line selects (e2e/harness-real-broker.ts). Unset it, or set it to 0 to start " +
      "this harness without the real secrets broker and its dev OIDC issuer."
  );
}

export const usesRealBroker = realBrokerSelection(process.argv, process.env);
