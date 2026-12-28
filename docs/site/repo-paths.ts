import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const repoPathKeys = ["repository_url", "docs_site", "docs_base", "docs_edit_base"] as const;

type RepoPathKey = (typeof repoPathKeys)[number];

const script = fileURLToPath(new URL("../../.github/scripts/repo-paths.sh", import.meta.url));

const parsed = Object.fromEntries(
  execFileSync(script, { encoding: "utf8" })
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => {
      const split = line.indexOf("=");
      return [line.slice(0, split), line.slice(split + 1)];
    })
);

for (const key of repoPathKeys) {
  if (typeof parsed[key] !== "string") {
    throw new Error(`.github/scripts/repo-paths.sh printed no ${key}: the docs build reads it`);
  }
}

export const repoPaths = parsed as Record<RepoPathKey, string>;
