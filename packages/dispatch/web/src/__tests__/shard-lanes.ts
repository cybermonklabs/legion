import { readFileSync } from "node:fs";

/** The script whose `projects="..."` assignment names the full lane's projects. */
const LANE_SCRIPT = new URL(
  "../../../../../.github/scripts/dispatch-browser-shard-suite.sh",
  import.meta.url
);

/** The `--project=` names of the script's one `projects="..."` assignment, the full lane's
 *  projects. A script that assigns none or more than one, or whose assignment names no project,
 *  is an error rather than an empty list: a listing given no `--project` selects the config's
 *  default projects, so an empty list would hold the lane to a selection the script never runs. */
export function fullLaneProjects(): readonly string[] {
  const assignments = [...readFileSync(LANE_SCRIPT, "utf8").matchAll(/^projects="([^"]*)"/gmu)];
  if (assignments.length !== 1) {
    throw new Error(
      `${LANE_SCRIPT.pathname} assigns projects="..." ${assignments.length} times, not once`
    );
  }
  const projects = [...assignments[0][1].matchAll(/--project=(\S+)/gu)].map((match) => match[1]);
  if (projects.length === 0) {
    throw new Error(`${LANE_SCRIPT.pathname}'s projects="..." names no --project=<name>`);
  }
  return projects;
}
