import { expect, test } from "bun:test";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { fixtureFence, framedExport, output, rows, run } from "./decode-updates.fixture";
import { readScenario, requestFor, type Scenario, sqlFor } from "./production-read-evidence";
import { productionReadIssue } from "./production-read-issue";
import { digest, namesFor, withoutReadCredentials } from "./production-read-receipt";
import { fixtureRegistryEvidence, fixtureRegistrySample } from "./production-registry.fixture";
import { writeS2MergeFixture } from "./production-route.fixture";

const releaseCommit = "b".repeat(40);
const releaseImage = `sha256:${"2".repeat(64)}`;
const deploymentScenario = run();
const deploymentOrigin = "https://dispatch.example";
const deploymentFleet = {
  ...deploymentScenario,
  origin: deploymentOrigin,
  documents: deploymentScenario.documents.map((doc) => ({
    ...doc,
    registry: [
      fixtureRegistryEvidence(
        deploymentScenario.runId,
        deploymentOrigin,
        productionReadIssue,
        `${doc.path}-step-1`,
        undefined,
        doc.artifactId
      ),
      fixtureRegistryEvidence(
        deploymentScenario.runId,
        deploymentOrigin,
        productionReadIssue,
        `${doc.path}-step-1-second`,
        undefined,
        doc.artifactId
      ),
      fixtureRegistryEvidence(
        deploymentScenario.runId,
        deploymentOrigin,
        productionReadIssue,
        `${doc.path}-step-3`,
        undefined,
        doc.artifactId
      ),
    ],
  })) as Scenario["documents"],
  mode: "deployment",
  deployment: {
    releases: {
      s1: { tag: "legion-envoy-v1.0.0", digest: `sha256:${"1".repeat(64)}` },
      s2: {
        tag: "legion-envoy-v2.0.0",
        digest: releaseImage,
        commit: releaseCommit,
        mergeCommit: releaseCommit,
      },
      served: { commit: releaseCommit, digest: releaseImage },
    },
    health: {
      commit: releaseCommit,
      document_delete: "project",
      fleet_commit: releaseCommit,
      fleet_pods: [
        { pod: "dispatch-1", commit: releaseCommit, document_delete: "project" },
        { pod: "dispatch-0", commit: releaseCommit, document_delete: "project" },
      ],
    },
    kubernetes: {
      replicas: 2,
      pods: [
        { name: "dispatch-0", phase: "Running", digest: releaseImage, ready: true },
        { name: "dispatch-1", phase: "Running", digest: releaseImage, ready: true },
      ],
    },
  },
} satisfies Scenario;

function decodeFleet(scenario: Scenario, ancestry?: "descendant" | "ancestor" | "forged-merge") {
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-deployment-"));
  let releaseEnv: NodeJS.ProcessEnv = {};
  try {
    if (ancestry !== undefined) {
      const git = (...args: string[]) =>
        execFileSync("git", args, {
          cwd: directory,
          env: withoutReadCredentials(process.env),
          encoding: "utf8",
          input: "",
        }).trim();
      git("init", "--quiet");
      const tree = git("mktree");
      const commit = (subject: string, ...parents: string[]) =>
        git(
          "-c",
          "user.name=fixture",
          "-c",
          "user.email=fixture@example.invalid",
          "-c",
          "commit.gpgsign=false",
          "commit-tree",
          tree,
          ...parents.flatMap((parent) => ["-p", parent]),
          "-m",
          subject
        );
      const before = commit("before S2");
      const merge = commit("S2 merge", before);
      const after = commit("later release", merge);
      const served = ancestry === "descendant" ? after : before;
      const recordedMerge = ancestry === "forged-merge" ? before : merge;
      writeS2MergeFixture(directory, merge);
      releaseEnv = {
        PATH: `${directory}:${process.env.PATH ?? ""}`,
        DISPATCH_CHECK_S2_MERGE_COMMIT: recordedMerge,
        DISPATCH_CHECK_S1_TAG: deploymentFleet.deployment.releases.s1.tag,
        DISPATCH_CHECK_S1_DIGEST: deploymentFleet.deployment.releases.s1.digest,
        DISPATCH_CHECK_S2_TAG: deploymentFleet.deployment.releases.s2.tag,
        DISPATCH_CHECK_S2_COMMIT: merge,
        DISPATCH_CHECK_S2_DIGEST: releaseImage,
        DISPATCH_CHECK_SERVED_COMMIT: served,
        DISPATCH_CHECK_SERVED_DIGEST: releaseImage,
      };
      const { deployment } = deploymentFleet;
      const health = structuredClone(deployment.health);
      health.commit = health.fleet_commit = served;
      for (const pod of health.fleet_pods) pod.commit = served;
      scenario = {
        ...scenario,
        deployment: {
          ...deployment,
          health,
          releases: {
            ...deployment.releases,
            s2: { ...deployment.releases.s2, mergeCommit: recordedMerge, commit: merge },
            served: { ...deployment.releases.served, commit: served },
          },
        },
      };
    }
    const raw = output(...scenario.documents.flatMap((doc) => rows(doc)));
    const framed = Buffer.from(framedExport(raw, fixtureFence(scenario)));
    const saved = JSON.stringify(scenario);
    const request = requestFor(scenario, digest(saved), "TEST-3");
    const { outputSlug, requestRef, outputRef } = namesFor(request, 1);
    const sql = sqlFor(scenario);
    const save = (name: string, content: string | Uint8Array) =>
      writeFileSync(join(directory, name), content, { mode: 0o600 });
    save("scenario.json", saved);
    save("read-request.json", JSON.stringify({ ...request, coordinationOrigin: scenario.origin }));
    save("doc-updates-read.sql", sql);
    save(`${outputSlug}.stdout`, framed);
    save(
      `${outputSlug}.receipt.json`,
      JSON.stringify({
        attempt: 1,
        artifactSha256: "d".repeat(64),
        receipt: {
          schema: 1,
          runId: scenario.runId,
          readOrigin: scenario.origin,
          sqlSha256: digest(sql),
          requestRef,
          outputRef,
          psqlStatus: 0,
          stdoutBytes: framed.length,
          stdoutSha256: digest(framed),
          retry: null,
        },
      })
    );
    return spawnSync(
      process.execPath,
      [fileURLToPath(new URL("./decode-updates.ts", import.meta.url)), "--from-artifact"],
      {
        cwd: ancestry === undefined ? undefined : directory,
        env: {
          ...withoutReadCredentials(process.env),
          ...releaseEnv,
          DISPATCH_CHECK_DIR: directory,
          DISPATCH_CHECK_MODE: "deployment",
        },
        encoding: "utf8",
      }
    );
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

test("production refuses a record without a Kubernetes roster before requesting or decoding the read", () => {
  const { kubernetes } = deploymentFleet.deployment;
  for (const roster of [
    { context: "none", skipped: true },
    { ...kubernetes, pods: [] },
  ]) {
    const scenario = {
      ...deploymentFleet,
      deployment: { ...deploymentFleet.deployment, kubernetes: roster },
    };
    const directory = mkdtempSync(join(tmpdir(), "safe-delete-prod-roster-"));
    try {
      writeFileSync(join(directory, "scenario.json"), JSON.stringify(scenario), { mode: 0o600 });
      for (const [script, arg] of [
        ["./production-read.ts", "request"],
        ["./production-read.ts", "wait"],
        ["./decode-updates.ts", "--from-artifact"],
      ]) {
        const read = spawnSync(
          process.execPath,
          [fileURLToPath(new URL(script, import.meta.url)), arg],
          {
            env: { DISPATCH_CHECK_DIR: directory, DISPATCH_URL: scenario.origin, PATH: "" },
            encoding: "utf8",
          }
        );
        expect(read.status, read.stderr).toBe(3);
        expect(read.stderr).toContain(
          "the deployed scenario does not enumerate the healthy replica count"
        );
      }
      expect(readdirSync(directory).filter((name) => name !== "final.json")).toEqual([
        "scenario.json",
      ]);
    } finally {
      rmSync(directory, { recursive: true });
    }
  }
});

test("the decoder accepts a later release when every pod serves it", () => {
  const decoded = decodeFleet(deploymentFleet, "descendant");
  expect(decoded.status, decoded.stderr).toBe(0);
  expect(decoded.stdout.trim()).toBe("PASS");
});

test("the decoder rejects a release before the S2 merge even when every pod matches", () => {
  const decoded = decodeFleet(deploymentFleet, "ancestor");
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the selected release does not contain the S2 merge");
});

test("the decoder rejects an earlier fleet recorded with a forged S2 merge", () => {
  const decoded = decodeFleet(deploymentFleet, "forged-merge");
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the recorded S2 merge does not match the merged pull request");
});

test("the scenario rejects a registry artifact with the wrong controller digest", () => {
  const scenario = structuredClone(deploymentFleet);
  const evidence = scenario.documents[0].registry?.[0];
  if (evidence === undefined) throw new Error("fixture lacks its first registry receipt");
  evidence.artifactSha256 =
    evidence.artifactSha256 === "a".repeat(64) ? "b".repeat(64) : "a".repeat(64);
  expect(() => readScenario(scenario)).toThrow(
    "controller artifact does not match its saved digest"
  );
});

test("the scenario rejects registry evidence recorded for a different browser document", () => {
  const scenario = structuredClone(deploymentFleet);
  const socket = scenario.documents[0].registry?.[0].socket;
  if (socket === undefined) throw new Error("fixture lacks its browser socket");
  socket.artifactId = scenario.documents[1].artifactId;
  expect(() => readScenario(scenario)).toThrow("is missing its verified browser socket");
});

test("the scenario accepts an ordered production registry read beyond the local window", () => {
  const scenario = structuredClone(deploymentFleet);
  const evidence = scenario.documents[0].registry?.[0];
  const socket = evidence?.socket;
  if (evidence === undefined || socket === undefined) {
    throw new Error("fixture lacks its first registry receipt and browser socket");
  }
  evidence.requestedAt = socket.observedAt - 15_000;
  evidence.capturedAt = socket.observedAt - 500;
  expect(() => readScenario(scenario)).not.toThrow();
});

test.each([
  ["missing", "the page-step-1-after-auth registry receipt is missing or invalid"],
  ["replayed", "the output does not refer to the requested query, run and database origin"],
  ["early", "the registry reads do not bracket socket authentication"],
  ["changed", "the registry pair changed after authentication"],
] as const)("the decoder rejects a %s post-authentication registry sample", (fault, reason) => {
  const scenario = structuredClone(deploymentFleet);
  const evidence = scenario.documents[0].registry?.[0];
  if (evidence?.after === undefined || evidence.socket === undefined) {
    throw new Error("fixture lacks its authenticated registry samples");
  }
  if (fault === "missing") {
    delete evidence.after;
  } else if (fault === "replayed") {
    evidence.after.receipt = evidence.receipt;
  } else if (fault === "early") {
    evidence.after.requestedAt = evidence.socket.observedAt - 1;
  } else {
    const { version, creatable } = evidence.snapshot.served;
    evidence.after = fixtureRegistrySample(
      scenario.runId,
      scenario.origin,
      productionReadIssue,
      "page-step-1-after-auth",
      { version: version + 1, creatable }
    );
  }
  expect(() => readScenario(scenario)).toThrow(reason);
});

test("production rejects a global flag despite a matching observed fleet", () => {
  const scenario = structuredClone(deploymentFleet);
  scenario.deployment.health.document_delete = "on";
  for (const pod of scenario.deployment.health.fleet_pods) pod.document_delete = "on";
  const decoded = decodeFleet(scenario);
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the health delete flag mode is invalid for the scenario");
});

test("production rejects a skipped Kubernetes read", () => {
  const scenario = {
    ...deploymentFleet,
    deployment: { ...deploymentFleet.deployment, kubernetes: { context: "none", skipped: true } },
  };
  const decoded = decodeFleet(scenario);
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain(
    "the deployed scenario does not enumerate the healthy replica count"
  );
});

type FleetDeployment = typeof deploymentFleet.deployment;
const badFleetCases: [string, (deployment: FleetDeployment) => void, string][] = [
  [
    "all ready pods use the S1 image while health reports S2",
    ({ kubernetes, releases }) => {
      for (const pod of kubernetes.pods) pod.digest = releases.s1.digest;
    },
    "image digest",
  ],
  [
    "one ready pod uses an unrelated image",
    ({ kubernetes }) => {
      kubernetes.pods[1].digest = `sha256:${"3".repeat(64)}`;
    },
    "image digest",
  ],
  [
    "health reports an older commit",
    ({ health }) => {
      health.commit = "a".repeat(40);
    },
    "health commit",
  ],
  [
    "fleet health reports an older commit",
    ({ health }) => {
      health.fleet_commit = "a".repeat(40);
    },
    "fleet commit",
  ],
  [
    "one pod reports an older commit",
    ({ health }) => {
      health.fleet_pods[1].commit = "a".repeat(40);
    },
    "pod commit",
  ],
  [
    "health and every pod agree on an older commit",
    ({ health }) => {
      const older = "a".repeat(40);
      health.commit = older;
      health.fleet_commit = older;
      for (const pod of health.fleet_pods) pod.commit = older;
    },
    "health commit",
  ],
  [
    "the release commit is missing",
    ({ releases }) => {
      Reflect.deleteProperty(releases.served, "commit");
    },
    "selected release commit",
  ],
  [
    "the release commit is abbreviated",
    ({ releases, health }) => {
      const short = "b".repeat(7);
      releases.served.commit = short;
      health.commit = short;
      health.fleet_commit = short;
      for (const pod of health.fleet_pods) pod.commit = short;
    },
    "selected release commit",
  ],
  [
    "the health roster omits a pod",
    ({ health }) => {
      health.fleet_pods.pop();
    },
    "replica count",
  ],
  [
    "the health roster names a pod outside the deployment",
    ({ health }) => {
      health.fleet_pods[1].pod = "unrelated-pod";
    },
    "pod roster",
  ],
  [
    "one pod reports a different mode",
    ({ health }) => {
      health.fleet_pods[1].document_delete = "off";
    },
    "delete flag mode",
  ],
  [
    "one pod reports a project key in place of a mode",
    ({ health }) => {
      health.fleet_pods[1].document_delete = "project:OTHER";
    },
    "delete flag",
  ],
];

for (const [name, change, reason] of badFleetCases) {
  test(`deployment fleet is UNKNOWN when ${name}`, () => {
    const scenario = structuredClone(deploymentFleet);
    change(scenario.deployment);
    const decoded = decodeFleet(scenario);
    expect(decoded.status, decoded.stderr).toBe(3);
    expect(decoded.stdout.trim()).toBe("UNKNOWN");
    expect(decoded.stderr).toContain(reason);
  });
}
