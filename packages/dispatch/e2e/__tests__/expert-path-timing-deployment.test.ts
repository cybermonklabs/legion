import { expect, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { DAY, ROUTES, stamp } from "../../scripts/expert-path/expert-path-inputs";
import { checkRecord } from "../../scripts/expert-path/expert-path-record";
import { UNATTRIBUTED_BUILD } from "../../scripts/expert-path/expert-path-schema";
import { rowLimit } from "./bounded-subprocess";
import {
  count,
  deploymentExamples,
  merge,
  postRollFixture,
  switchAt,
  table,
  twoDeployments,
} from "./expert-path-timing-deployment-fixtures";
import {
  build,
  cli,
  firstBuild,
  login,
  other,
  otherBuild,
  pods,
  requestText,
  required,
  secondBuild,
  servers,
  timingRow,
  window,
} from "./expert-path-timing-fixtures";

const dirs = temporaryDirectories("expert-path-timing-deployment");
const stubDirs = temporaryDirectories("expert-path-timing-deployment-stubs", {
  root: bunModuleRoot(),
});

function deploymentTimes(markdown: string, server: string): number[] {
  const line = required(
    markdown.split("\n").find((line) => line.startsWith(`- Server build ${server},`))
  );
  return Array.from(line.matchAll(/\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z/g), ([at]) =>
    Date.parse(at)
  );
}

test(
  "a deployment file of two builds reads both assets and counts each press by its asset and pod",
  async () => {
    const directory = dirs();
    const { flags, env, preload } = await postRollFixture(directory, stubDirs(), servers);
    const deployments = join(directory, "deployments.json");
    await Bun.write(deployments, JSON.stringify(twoDeployments));
    const run = await cli([...flags, "--deployments", deployments], env, preload);
    expect(run.stderr).toBe("");
    expect(run.status).toBe(0);
    checkRecord(run.stdout);
    const asks = `Server GET ${ROUTES.ask}`;
    for (const part of ["Whole step", asks]) {
      expect(count(run.stdout, "Inbox open row", part, `${build}, ${otherBuild}`)).toBe("40");
      expect(count(run.stdout, "Inbox open row", part, firstBuild)).toBe("20");
      expect(count(run.stdout, "Inbox open row", part, secondBuild)).toBe("20");
      expect(count(run.stdout, "Inbox open row", part, UNATTRIBUTED_BUILD)).toBe("0");
    }
    const rumQuery = required(
      run.stdout.split("\n").find((line) => line.startsWith("- [Datadog RUM actions"))
    );
    expect(rumQuery).toContain(build);
    expect(rumQuery).toContain(otherBuild);
    expect(run.stdout).toContain("https://release.example.test/rum-settings");
    expect(run.stdout).toContain(`ghcr.io/example/envoy@sha256:${"d".repeat(64)}`);
    expect(run.stdout).toContain("e".repeat(40));
    const shareLabels = [firstBuild, secondBuild, UNATTRIBUTED_BUILD];
    const unsplit = run.stdout
      .split("\n")
      .filter((line) => !shareLabels.some((label) => line.includes(` | ${label} | `)))
      .join("\n");
    expect(() => checkRecord(unsplit)).toThrow(
      "Inbox first screen: the Whole step row for Configured login needs one per-build row"
    );
    const relabelled = run.stdout.replaceAll(
      ` | ${secondBuild} | `,
      ` | Server ${servers[1]}, asset /assets/index-Other.js | `
    );
    expect(() => checkRecord(relabelled)).toThrow(
      "Inbox first screen: the Whole step row for Configured login needs one per-build row"
    );
    expect(deploymentTimes(run.stdout, servers[0])).toEqual([
      window.from - DAY / 2,
      switchAt,
      window.from,
      switchAt,
      window.from - DAY / 2,
    ]);
    expect(deploymentTimes(run.stdout, servers[1])).toEqual([
      switchAt,
      window.to + DAY / 2,
      switchAt,
      window.to,
    ]);
  },
  rowLimit("short")
);

test(
  "a build ending at the window boundary still attributes its draining requests",
  async () => {
    const directory = dirs();
    const { flags, env, preload } = await postRollFixture(directory, stubDirs(), servers);
    const deployments = join(directory, "deployments.json");
    const [first, second] = twoDeployments.deployments;
    await Bun.write(
      deployments,
      JSON.stringify({
        ...twoDeployments,
        deployments: [
          {
            ...first,
            since: stamp(window.from - 1),
            until: stamp(window.from),
            recordedAt: undefined,
          },
          { ...second, since: stamp(window.from) },
        ],
      })
    );
    const run = await cli([...flags, "--deployments", deployments], env, preload);
    expect(run.status).toBe(0);
    expect(count(run.stdout, "Inbox open row", `Server GET ${ROUTES.ask}`, firstBuild)).toBe("20");
    expect(deploymentTimes(run.stdout, servers[0])).toEqual([window.from - 1, window.from]);
    expect(deploymentTimes(run.stdout, servers[1])).toEqual([
      window.from,
      window.to + DAY / 2,
      window.from,
      window.to,
    ]);
    checkRecord(run.stdout);
  },
  rowLimit("short")
);

test(
  "one deployment in a deployment file reads as the single-build flags do",
  async () => {
    const directory = dirs();
    const { flags, env, preload, logFile } = await postRollFixture(directory, stubDirs(), servers);
    const deployments = join(directory, "deployments.json");
    const proof = "https://release.example.test/proof";
    const requests = Array.from({ length: 40 }, (_, i) => {
      const n = i + 1;
      return JSON.stringify({
        textPayload: requestText(n)
          .replace(`caller=${login}`, `caller=${n <= 20 ? login : other}`)
          .replace(`web_build=${build}`, `web_build=${n <= 20 ? build : otherBuild}`),
        resource: { labels: { pod_name: pods[n <= 20 ? 0 : 1] } },
      });
    });
    await Bun.write(logFile, `${await Bun.file(logFile).text()}\n${requests.join("\n")}`);
    await Bun.write(
      deployments,
      JSON.stringify({
        deployments: [
          {
            server: servers[0],
            browser: build,
            since: stamp(window.from),
            proof,
            rumEvidence: "https://release.example.test/rum-settings",
          },
        ],
        podBuilds: { [pods[0]]: servers[0], [pods[1]]: servers[0] },
      })
    );
    const [fromFile, fromFlags] = await Promise.all([
      cli([...flags, "--deployments", deployments], env, preload),
      cli(
        [
          ...flags,
          "--browser-build",
          build,
          "--server-build",
          servers[0],
          "--fleet-since",
          stamp(window.from),
          "--release-proof",
          proof,
        ],
        env,
        preload
      ),
    ]);
    expect(fromFile.stderr).toBe("");
    expect(fromFile.status).toBe(0);
    expect(fromFlags.stderr).toBe("");
    expect(fromFlags.status).toBe(0);
    expect(table(fromFile.stdout)).toEqual(table(fromFlags.stdout));
    expect(fromFile.stdout).toContain("https://release.example.test/rum-settings");
    expect(fromFlags.stdout).not.toContain("https://release.example.test/rum-settings");
    expect(count(fromFile.stdout, "Inbox open row", "Whole step", build)).toBe("20");
    for (const run of [fromFile, fromFlags]) {
      const server = timingRow(
        run.stdout,
        "Inbox first screen",
        `Server GET ${ROUTES.inbox}`,
        "All people"
      );
      expect(server).toContain("| 20 | 10.5 | 18 | 20 |");
      expect(run.stdout).not.toContain(UNATTRIBUTED_BUILD);
      checkRecord(run.stdout);
    }
  },
  rowLimit({ atOnce: ["short", "short"] })
);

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

test(
  "git exit 128 refuses a build whose merge ancestry cannot be checked",
  async () => {
    const directory = dirs();
    const { flags, env, preload } = await postRollFixture(
      directory,
      stubDirs(),
      [servers[0]],
      [],
      128
    );
    const deployments = join(directory, "deployments.json");
    await Bun.write(deployments, JSON.stringify(twoDeployments));
    expect(await cli([...flags, "--deployments", deployments], env, preload)).toEqual({
      status: 2,
      stdout: "",
      stderr: `Cannot check whether server build ${servers[1]} contains merge ${merge}. The runner needs both commits locally.\n`,
    });
  },
  rowLimit("short")
);

test(
  "overlapping deployments listed out of order pass CLI coverage and attribute by asset and pod",
  async () => {
    const directory = dirs();
    const examples = deploymentExamples((n) => n % 4 === 0);
    const { flags, env, preload } = await postRollFixture(directory, stubDirs(), servers, examples);
    const deployments = join(directory, "deployments.json");
    const [first, second] = twoDeployments.deployments;
    await Bun.write(
      deployments,
      JSON.stringify({
        ...twoDeployments,
        deployments: [
          { ...second, since: stamp(window.from + 50_000) },
          { ...first, until: stamp(window.from + 150_000) },
        ],
      })
    );
    const run = await cli([...flags, "--deployments", deployments], env, preload);
    expect(run.status).toBe(0);
    expect(run.stderr).toBe("");
    for (const part of ["Whole step", `Server GET ${ROUTES.ask}`]) {
      expect(count(run.stdout, "Inbox open row", part, `${otherBuild}, ${build}`)).toBe("40");
      expect(count(run.stdout, "Inbox open row", part, firstBuild)).toBe("30");
      expect(count(run.stdout, "Inbox open row", part, secondBuild)).toBe("10");
      expect(count(run.stdout, "Inbox open row", part, UNATTRIBUTED_BUILD)).toBe("0");
    }
    checkRecord(run.stdout);
  },
  rowLimit("short")
);

test(
  "a deployment enclosing a one-hour rollout still covers the full UTC day",
  async () => {
    const directory = dirs();
    const { flags, env, preload } = await postRollFixture(directory, stubDirs(), servers);
    const deployments = join(directory, "deployments.json");
    const [first, second] = twoDeployments.deployments;
    await Bun.write(
      deployments,
      JSON.stringify({
        ...twoDeployments,
        deployments: [
          { ...first, until: stamp(window.to + DAY / 2) },
          { ...second, since: stamp(switchAt), until: stamp(switchAt + 3_600_000) },
        ],
      })
    );
    const run = await cli([...flags, "--deployments", deployments], env, preload);
    expect(run.status).toBe(0);
    expect(run.stderr).toBe("");
    for (const part of ["Whole step", `Server GET ${ROUTES.ask}`]) {
      expect(count(run.stdout, "Inbox open row", part, `${build}, ${otherBuild}`)).toBe("40");
      expect(count(run.stdout, "Inbox open row", part, firstBuild)).toBe("20");
      expect(count(run.stdout, "Inbox open row", part, secondBuild)).toBe("20");
      expect(count(run.stdout, "Inbox open row", part, UNATTRIBUTED_BUILD)).toBe("0");
    }
    checkRecord(run.stdout);
  },
  rowLimit("short")
);

test(
  "two server deployments sharing an asset leave RUM unattributed and split server parts by pod",
  async () => {
    const directory = dirs();
    const examples = deploymentExamples(undefined, () => build);
    const { flags, env, preload } = await postRollFixture(directory, stubDirs(), servers, examples);
    const deployments = join(directory, "deployments.json");
    await Bun.write(
      deployments,
      JSON.stringify({
        ...twoDeployments,
        deployments: twoDeployments.deployments.map((deployment) => ({
          ...deployment,
          browser: build,
        })),
      })
    );
    const run = await cli([...flags, "--deployments", deployments], env, preload);
    expect(run.status).toBe(0);
    expect(run.stderr).toBe("");
    const shares = [firstBuild, `Server ${servers[1]}, asset ${build}`, UNATTRIBUTED_BUILD];
    for (const [part, counts] of [
      ["Whole step", ["0", "0", "40"]],
      [`Server GET ${ROUTES.ask}`, ["20", "20", "0"]],
    ] as const) {
      expect(count(run.stdout, "Inbox open row", part, build)).toBe("40");
      const actual: readonly string[] = shares.map((label) =>
        count(run.stdout, "Inbox open row", part, label)
      );
      expect(actual).toEqual(counts);
    }
    checkRecord(run.stdout);
  },
  rowLimit("short")
);
