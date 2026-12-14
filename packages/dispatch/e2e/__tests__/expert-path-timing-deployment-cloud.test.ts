/** Job: no browser row reads real use, so this row runs the expert-path timing CLI over a
 *  deployment file twice, once reading the request log from a file and once through Cloud Logging
 *  answered by a stand-in `gcloud`, and holds that the read through request pod labels gives the
 *  same per-build figures as the file read. */

import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { ACCEPT_WINDOW, ROUTES, stamp } from "../../scripts/expert-path/expert-path-inputs";
import { checkRecord } from "../../scripts/expert-path/expert-path-record";
import { UNATTRIBUTED_BUILD } from "../../scripts/expert-path/expert-path-schema";
import {
  count,
  deploymentExamples,
  postRollFixture,
  table,
  twoDeployments,
} from "./expert-path-timing-deployment-fixtures";
import {
  build,
  cli,
  cloudFlags,
  firstBuild,
  fixtureAccessFilters,
  otherBuild,
  pods,
  secondBuild,
  servers,
  window,
} from "./expert-path-timing-fixtures";

const dirs = temporaryDirectories("expert-path-timing-deployment-cloud");
const stubDirs = temporaryDirectories("expert-path-timing-deployment-cloud-stubs", {
  root: bunModuleRoot(),
});

test("deployment-file Cloud Logging consumes request pod labels and matches file-read per-build figures", async () => {
  const directory = dirs();
  const stubs = stubDirs();
  const examples = deploymentExamples().map((example) => {
    const n = Number(example.request.insertId.split("-").at(-1));
    return { ...example, pod: pods[n % 4 === 0 ? 1 : 0] };
  });
  const { flags, env, preload, logFile } = await postRollFixture(
    directory,
    stubs,
    servers,
    examples
  );
  const deployments = join(directory, "deployments.json");
  const gcloud = join(stubs, "gcloud");
  const requests = (await Bun.file(logFile).text()).split("\n").map((line) => JSON.parse(line));
  const filters = fixtureAccessFilters(
    stamp(window.from - 20_000),
    stamp(window.to + ACCEPT_WINDOW)
  );
  await Promise.all([
    Bun.write(deployments, JSON.stringify(twoDeployments)),
    Bun.write(
      gcloud,
      `#!${process.execPath}
const [resource, action, filter, ...flags] = process.argv.slice(2);
if (resource !== "logging" || action !== "read") process.exit(1);
if (!["--view=fixture-view", "--order=desc", "--limit=20000"].every((flag) => flags.includes(flag))) process.exit(1);
const responses = {
  [${JSON.stringify(filters.first)}]: [],
  [${JSON.stringify(filters.telemetrySupplement)}]: ${JSON.stringify(requests)},
};
if (!Object.hasOwn(responses, filter)) process.exit(1);
const format = flags.find((flag) => flag.startsWith("--format="));
let rows = responses[filter];
if (format !== "--format=json") {
  const fields = /^--format=json\\(([^)]+)\\)$/.exec(format ?? "")?.[1]?.split(",");
  if (!fields) process.exit(1);
  rows = rows.map((entry) => {
    const projected = {};
    for (const field of fields) {
      const keys = field.split(".");
      let value = entry;
      for (const key of keys) value = value?.[key];
      if (value === undefined) continue;
      let target = projected;
      for (const key of keys.slice(0, -1)) target = target[key] ??= {};
      target[keys.at(-1)] = value;
    }
    return projected;
  });
}
console.log(JSON.stringify(rows));
`
    ),
  ]);
  await chmod(gcloud, 0o755);
  const local = flags.indexOf("--log-file");
  const sourceFlags = [...flags.slice(0, local), ...flags.slice(local + 2)];
  const [cloud, file] = await Promise.all([
    cli([...sourceFlags, ...cloudFlags, "--deployments", deployments], env, preload),
    cli([...flags, "--deployments", deployments], env, preload),
  ]);
  for (const run of [cloud, file]) {
    expect(run.status).toBe(0);
    expect(run.stderr).toBe("");
    for (const [part, first, second] of [
      ["Whole step", "20", "20"],
      [`Server GET ${ROUTES.ask}`, "30", "10"],
    ] as const) {
      expect(count(run.stdout, "Inbox open row", part, `${build}, ${otherBuild}`)).toBe("40");
      expect(count(run.stdout, "Inbox open row", part, firstBuild)).toBe(first);
      expect(count(run.stdout, "Inbox open row", part, secondBuild)).toBe(second);
      expect(count(run.stdout, "Inbox open row", part, UNATTRIBUTED_BUILD)).toBe("0");
    }
    checkRecord(run.stdout);
  }
  expect(table(cloud.stdout).map((row) => row.split("|").slice(1, 10))).toEqual(
    table(file.stdout).map((row) => row.split("|").slice(1, 10))
  );
});
