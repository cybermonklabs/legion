import { readFileSync } from "node:fs";

/** The script whose `case "$lane"` arms name what each lane runs. */
const LANE_SCRIPT = new URL(
  "../../../.github/scripts/dispatch-browser-shard-suite.sh",
  import.meta.url
);

/** The body of the script's `<lane>)` arm, its comments and indentation dropped. */
export function laneArm(lane: string): string {
  const script = readFileSync(LANE_SCRIPT, "utf8")
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "" && !line.startsWith("#"))
    .join("\n");
  return new RegExp(`^${lane}\\)$(.*?)^;;$`, "msu").exec(script)?.[1] ?? "";
}

/** The `--project=` names of an arm's `projects` assignment. */
export function laneProjects(arm: string): string[] {
  return [...(/^projects="([^"]+)"/mu.exec(arm)?.[1] ?? "").matchAll(/--project=(\S+)/gu)].map(
    (match) => match[1]
  );
}

/** The files in the `references)` arm's `lane_files` assignment, relative to packages/dispatch. */
export function referencesLaneFiles(): string[] {
  return (/^lane_files="([^"]*)"/mu.exec(laneArm("references"))?.[1] ?? "")
    .split(/\s+/u)
    .filter((entry) => entry !== "");
}
