import { posix } from "node:path";

import type { CensusGroup } from "../census";
import { git } from "../git";

const allowed = [
  "packages/dispatch/package.json",
  "packages/dispatch/e2e/package.json",
  "packages/dispatch/web/src/fonts/inter/package.json",
];

const manifests: CensusGroup = {
  name: "manifests",
  async run(root) {
    const tracked = await git(["ls-files", "-z", "--", "packages/dispatch/"], root);
    const paths = new Set(
      tracked.split("\0").filter((path) => posix.basename(path) === "package.json")
    );
    const hits = [...paths]
      .filter((path) => !allowed.includes(path))
      .map((path) => ({
        path,
        detail: "a package.json under packages/dispatch beyond the three it holds",
      }));
    return {
      filesRead: paths.size,
      hits,
      counts: { "unexpected Dispatch manifests": hits.length },
    };
  },
};

export default manifests;
