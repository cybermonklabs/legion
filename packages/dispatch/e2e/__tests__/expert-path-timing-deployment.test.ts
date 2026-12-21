import { expect, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { stamp } from "../../scripts/expert-path/expert-path-inputs";
import { rowLimit } from "./bounded-subprocess";
import {
  merge,
  postRollFixture,
  switchAt,
  twoDeployments,
} from "./expert-path-timing-deployment-fixtures";
import { cli, servers } from "./expert-path-timing-fixtures";

const dirs = temporaryDirectories("expert-path-timing-deployment");
const stubDirs = temporaryDirectories("expert-path-timing-deployment-stubs", {
  root: bunModuleRoot(),
});

test(
  "a 1 ms gap, an early deployment with no end, missing evidence or a server build without the merge refuses the read",
  async () => {
    const directory = dirs();
    const stubs = stubDirs();
    const { flags, env } = await postRollFixture(directory, stubs, [servers[0]]);
    const noFetch = join(stubs, "no-fetch.js");
    const deployments = join(directory, "deployments.json");
    const [first, second] = twoDeployments.deployments;
    const variants = {
      gap: [
        { ...first, until: stamp(switchAt) },
        { ...second, since: stamp(switchAt + 1) },
      ],
      open: [{ ...first, until: undefined }, second],
      unproved: [{ ...first, rumEvidence: undefined }, second],
    };
    await Promise.all([
      Bun.write(noFetch, 'globalThis.fetch = () => { throw new Error("Unexpected fetch"); };\n'),
      Bun.write(deployments, JSON.stringify(twoDeployments)),
      ...Object.entries(variants).map(([name, list]) =>
        Bun.write(
          join(directory, `${name}.json`),
          JSON.stringify({ ...twoDeployments, deployments: list })
        )
      ),
      Bun.write(
        join(directory, "image.json"),
        JSON.stringify({
          ...twoDeployments,
          listenerImages: [{ image: "secret-example not an image", commit: "e".repeat(40) }],
        })
      ),
    ]);
    const read = (name: string) =>
      cli([...flags, "--deployments", join(directory, `${name}.json`)], env, noFetch);
    const gapRun = await read("gap");
    expect(gapRun.status).toBe(2);
    expect(gapRun.stdout).toBe("");
    expect(gapRun.stderr).toContain(stamp(switchAt));
    expect(gapRun.stderr).toContain(stamp(switchAt + 1));
    const openRun = await read("open");
    expect(openRun.status).toBe(2);
    expect(openRun.stderr).toContain(servers[0]);
    const unprovedRun = await read("unproved");
    expect(unprovedRun.status).toBe(2);
    expect(unprovedRun.stderr).toContain("rumEvidence");
    const imageRun = await read("image");
    expect(imageRun.status).toBe(2);
    expect(imageRun.stdout).toBe("");
    expect(imageRun.stderr).not.toContain("secret-example");
    const unmerged = await cli([...flags, "--deployments", deployments], env, noFetch);
    expect(unmerged.status).toBe(2);
    expect(unmerged.stdout).toBe("");
    expect(unmerged.stderr).toContain(servers[1]);
    expect(unmerged.stderr).toContain(merge);
    expect(unmerged.stderr).not.toContain(servers[0]);
  },
  rowLimit("short", "short", "short", "short", "short")
);
