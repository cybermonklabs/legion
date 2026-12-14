/** Job: the deployment rows of the expert-path timing CLI need the same two-build day, which no
 *  browser row produces, so this module builds it once: the deployment file of two server builds
 *  and their pods, and `postRollFixture`, which writes the request log, a preload that answers the
 *  RUM and journal reads, and a stand-in `git` that answers the merge-ancestry check, and returns
 *  the flags and environment the CLI runs with. The admission, deployment, deployment-cloud,
 *  real-use and window tests import it; `bun test` collects only files with a `test` or `spec`
 *  token in their names, so this module runs nowhere of its own. */

import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { DAY, ROUTES, stamp } from "../../scripts/expert-path/expert-path-inputs";
import {
  build,
  otherBuild,
  pods,
  pressExamples,
  required,
  scope,
  scopeFlags,
  servers,
  window,
} from "./expert-path-timing-fixtures";

export const merge = "1".repeat(40);
export const origin = "https://dispatch.example.test";
export const switchAt = window.from + 102_500;
export const twoDeployments = {
  deployments: [
    {
      server: servers[0],
      browser: build,
      since: stamp(window.from - DAY / 2),
      until: stamp(switchAt),
      recordedAt: stamp(window.from - DAY / 2),
      proof: "https://release.example.test/first",
      rumEvidence: "https://release.example.test/rum-settings",
    },
    {
      server: servers[1],
      browser: otherBuild,
      since: stamp(switchAt),
      until: stamp(window.to + DAY / 2),
      proof: "https://release.example.test/second",
      rumEvidence: "https://release.example.test/rum-settings",
    },
  ],
  podBuilds: { [pods[0]]: servers[0], [pods[1]]: servers[1] },
  listenerImages: [
    {
      image: `ghcr.io/example/envoy@sha256:${"d".repeat(64)}`,
      commit: "e".repeat(40),
      proof: "https://release.example.test/listener",
    },
  ],
};

export function deploymentExamples(
  second: (n: number) => boolean = (n) => n > 20,
  asset?: (n: number) => string
) {
  return Array.from({ length: 40 }, (_, i) => {
    const n = i + 1;
    // A test may give a press's request line to a pod other than these two.
    const pod: string = pods[second(n) ? 1 : 0];
    return pressExamples(n, ROUTES.ask, asset?.(n) ?? (second(n) ? otherBuild : build)).map(
      (example) => ({ ...example, pod })
    );
  }).flat();
}

export async function postRollFixture(
  directory: string,
  stubs: string,
  merged: readonly string[],
  examples = deploymentExamples(),
  gitFailure = 1
) {
  const requests = examples.map(({ request, pod }) => ({
    ...request,
    resource: { labels: { pod_name: pod } },
  }));
  const logFile = join(directory, "post.jsonl");
  const preload = join(stubs, "source-fixtures.js");
  const git = join(stubs, "git");
  await Promise.all([
    Bun.write(logFile, requests.map((entry) => JSON.stringify(entry)).join("\n")),
    Bun.write(
      preload,
      `globalThis.fetch = async (url, options) => {
  if (url.href === "https://api.datadoghq.com/api/v2/rum/events/search" && options?.method === "POST") {
    return Response.json({ data: ${JSON.stringify(examples.map(({ mark }) => mark))}, meta: { status: "done" } });
  }
  if (url.href === "${origin}/api/v2/events?sort=-id&limit=1000" && options?.method === "GET") {
    return Response.json({ items: [] });
  }
  throw new Error("Unexpected fixture fetch");
};
`
    ),
    Bun.write(
      git,
      `#!${process.execPath}
const [command, flag, base, server] = process.argv.slice(2);
if (command !== "merge-base" || flag !== "--is-ancestor" || base !== "${merge}") process.exit(128);
process.exit(${JSON.stringify(merged)}.includes(server) ? 0 : ${gitFailure});
`
    ),
  ]);
  await chmod(git, 0o755);
  const flags = [
    ...scopeFlags,
    "--rum",
    "--rum-site",
    scope.site,
    "--rum-application",
    scope.application,
    "--rum-environment",
    scope.environment,
    "--merge",
    merge,
    "--to",
    stamp(window.to),
    "--dispatch-url",
    origin,
    "--tq",
    "--log-file",
    logFile,
  ];
  const env = {
    PATH: stubs,
    DATADOG_DISPATCH_RUM_READ: "fixture-rum",
    DISPATCH_TOKEN: "fixture-journal",
  };
  return { flags, env, preload, logFile };
}

export function count(markdown: string, title: string, part: string, label: string): string {
  const prefix = `| ${title} | ${part} | All people | ${label} |`;
  const row = required(markdown.split("\n").find((line) => line.startsWith(prefix)));
  return required(row.split("|")[6]).trim();
}

export function table(markdown: string): string[] {
  return markdown.split("\n").filter((line) => line.startsWith("| "));
}
