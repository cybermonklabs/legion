import { execFile } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { type Dist, distCommit, readDist } from "./two-builds-pair";

const run = promisify(execFile);

const pinsFile = fileURLToPath(
  new URL("../../envoy/scripts/dispatch-build-pins.txt", import.meta.url)
);
const buildScript = fileURLToPath(
  new URL("../../envoy/scripts/build-dispatch-build.sh", import.meta.url)
);
const pinName = "BEFORE_UNSUBSCRIBE_REQUESTS_COMMIT";
const webDistVariable = "DISPATCH_E2E_EARLIER_WEB_DIST";
const repository = "https://github.com/cybermonklabs/legion.git";
const outputKept = 64 * 1024 * 1024;

export const earlierReleaseTimeout = 15 * 60_000;

export interface EarlierRelease {
  readonly dist: Dist;
  release(): void;
}

function pinnedCommit(): string {
  const commit = new RegExp(`^${pinName}=([0-9a-f]{40})$`, "m").exec(
    readFileSync(pinsFile, "utf8")
  )?.[1];
  if (commit === undefined) throw new Error(`${pinsFile} gives ${pinName} no full commit`);
  return commit;
}

/** The web app of the last release before unsubscribe requests: the build that
 *  DISPATCH_E2E_EARLIER_WEB_DIST names, else one made here from the pinned commit. */
export async function earlierRelease(): Promise<EarlierRelease> {
  const commit = pinnedCommit();
  const given = process.env[webDistVariable];
  if (given) {
    const held = distCommit(given);
    if (held !== commit) {
      throw new Error(
        `${webDistVariable}=${given} holds the build of ${held ?? "no commit"}, not of ${pinName}, ${commit}`
      );
    }
    return { dist: readDist(given), release: () => {} };
  }
  const root = mkdtempSync(join(tmpdir(), "dispatch-e2e-earlier-"));
  const release = () => rmSync(root, { force: true, recursive: true });
  const options = { maxBuffer: outputKept, timeout: earlierReleaseTimeout };
  const repo = join(root, "repo");
  const out = join(root, "build");
  try {
    await run("git", ["init", "-q", "--bare", repo], options);
    await run("git", ["-C", repo, "fetch", "-q", "--depth=1", repository, commit], options);
    await run(
      "bash",
      [buildScript, "--commit", commit, "--repo", repo, "--web-only", "--out", out],
      options
    );
    return { dist: readDist(join(out, "web")), release };
  } catch (error) {
    release();
    throw error;
  }
}
