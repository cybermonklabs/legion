import { readFileSync } from "node:fs";

/** The script whose `projects="..."` assignment names the full lane's projects. */
const LANE_SCRIPT = new URL(
  "../../../../../.github/scripts/dispatch-browser-shard-suite.sh",
  import.meta.url
);

/** The `--project=` names of the script's one `projects="..."` assignment, the full lane's
 *  projects. A script that assigns none, or more than one, is an error rather than an empty
 *  list, which would hold the lane to nothing. */
export function fullLaneProjects(): string[] {
  const assignments = [...readFileSync(LANE_SCRIPT, "utf8").matchAll(/^projects="([^"]*)"/gmu)];
  if (assignments.length !== 1) {
    throw new Error(
      `${LANE_SCRIPT.pathname} assigns projects="..." ${assignments.length} times, not once`
    );
  }
  return [...assignments[0][1].matchAll(/--project=(\S+)/gu)].map((match) => match[1]);
}
