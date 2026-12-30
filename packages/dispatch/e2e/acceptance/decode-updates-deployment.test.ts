import { expect, spyOn, test } from "bun:test";
import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { fixtureFence, framedExport, output, rows, run } from "./decode-updates.fixture";
import { prepareSafeDeleteRun } from "./production-delete-preflight";
import {
  readScenario,
  requestFor,
  type Scenario,
  sqlFor,
  stagingSmokeRecord,
} from "./production-read-evidence";
import { productionReadIssue } from "./production-read-issue";
import { digest, namesFor, withoutReadCredentials } from "./production-read-receipt";
import { fixtureRegistryEvidence, fixtureRegistrySample } from "./production-registry.fixture";
import { writeS2MergeFixture } from "./production-route.fixture";

const stagingCommit = "b".repeat(40);
const stagingImage = `sha256:${"2".repeat(64)}`;
const deploymentScenario = run();
const deploymentOrigin = "https://dispatch.staging.example";
const stagingFleet = {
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
        digest: stagingImage,
        commit: stagingCommit,
        mergeCommit: stagingCommit,
      },
      served: { commit: stagingCommit, digest: stagingImage },
    },
    health: {
      commit: stagingCommit,
      document_delete: "project",
      fleet_commit: stagingCommit,
      fleet_pods: [
        { pod: "dispatch-1", commit: stagingCommit, document_delete: "project" },
        { pod: "dispatch-0", commit: stagingCommit, document_delete: "project" },
      ],
    },
    kubernetes: {
      replicas: 2,
      pods: [
        { name: "dispatch-0", phase: "Running", digest: stagingImage, ready: true },
        { name: "dispatch-1", phase: "Running", digest: stagingImage, ready: true },
      ],
    },
  },
} satisfies Scenario;

function decodeStagingFleet(
  scenario: Scenario,
  decoderMode = "deployment",
  ancestry?: "descendant" | "ancestor" | "forged-merge"
) {
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-staging-"));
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
        DISPATCH_CHECK_S1_TAG: stagingFleet.deployment.releases.s1.tag,
        DISPATCH_CHECK_S1_DIGEST: stagingFleet.deployment.releases.s1.digest,
        DISPATCH_CHECK_S2_TAG: stagingFleet.deployment.releases.s2.tag,
        DISPATCH_CHECK_S2_COMMIT: merge,
        DISPATCH_CHECK_S2_DIGEST: stagingImage,
        DISPATCH_CHECK_SERVED_COMMIT: served,
        DISPATCH_CHECK_SERVED_DIGEST: stagingImage,
      };
      const { deployment } = stagingFleet;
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
          DISPATCH_CHECK_MODE: decoderMode,
        },
        encoding: "utf8",
      }
    );
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

function stagingSmoke(flag: "on" | "project"): Scenario {
  const source = structuredClone(stagingFleet);
  const { health, releases } = source.deployment;
  return {
    ...source,
    project: "SDCHECK",
    mode: "staging",
    deployment: {
      health: {
        ...health,
        document_delete: flag,
        fleet_pods: health.fleet_pods.map((pod) => ({ ...pod, document_delete: flag })),
      },
      releases: {
        s1: releases.s1,
        s2: { tag: releases.s2.tag, digest: releases.s2.digest, commit: releases.s2.commit },
      },
      kubernetes: { context: "none", skipped: true },
    },
    documents: source.documents.map((doc, index) => ({
      ...doc,
      registry: undefined,
      issueKey: `SDCHECK-${index + 1}`,
      storage: "NOT_RUN",
      checks: [
        ...doc.checks,
        {
          name: "restored text exactly matches its pre-delete text",
          passed: true,
          observed: "HTTP 200 before delete; HTTP 200 after restore",
        },
      ],
    })) as Scenario["documents"],
  };
}

function runStageCommand(stage: Scenario) {
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-stage-command-"));
  try {
    const fixture = join(directory, "playwright-result.json");
    writeFileSync(fixture, JSON.stringify(stage), { mode: 0o600 });
    writeFileSync(
      join(directory, "bun"),
      `#!/bin/sh
if [ "\${4:-}" = playwright ]; then
  cp "$STAGE_FIXTURE" "$DISPATCH_CHECK_DIR/staging-smoke.json"
else
  exec "$REAL_BUN" "$@"
fi
`,
      { mode: 0o700 }
    );
    const result = spawnSync(
      "/bin/bash",
      [fileURLToPath(new URL("./production-delete-check.sh", import.meta.url))],
      {
        env: {
          PATH: `${directory}:${process.env.PATH}`,
          DISPATCH_CHECK_DIR: directory,
          DISPATCH_CHECK_KUBE_CONTEXT: "none",
          DISPATCH_URL: stage.origin,
          STAGE_FIXTURE: fixture,
          REAL_BUN: process.execPath,
        },
        encoding: "utf8",
      }
    );
    expect(JSON.parse(readFileSync(join(directory, "staging-smoke.json"), "utf8"))).toEqual(
      JSON.parse(JSON.stringify(stage))
    );
    expect(existsSync(join(directory, "doc-updates-read.sql"))).toBe(false);
    return result;
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

for (const flag of ["on", "project"] as const) {
  test(`staging smoke with flag ${flag} skips Kubernetes and never decodes database evidence`, async () => {
    const scenario = stagingSmoke(flag);
    const paths: string[] = [];
    const fetch = spyOn(globalThis, "fetch").mockImplementation(
      Object.assign(
        async (input: Parameters<typeof globalThis.fetch>[0]) => {
          const url = new URL(input instanceof Request ? input.url : input);
          if (url.origin !== scenario.origin) throw new Error("wrong fixture origin");
          paths.push(url.pathname);
          if (url.pathname === "/healthz") return Response.json(scenario.deployment.health);
          if (url.pathname === "/api/v1/whoami")
            return Response.json({ kind: "agent", owner: "fixture-human", scopes: ["person"] });
          throw new Error("unexpected fixture request");
        },
        { preconnect: globalThis.fetch.preconnect }
      )
    );
    try {
      const env = {
        DISPATCH_CHECK_OTHER_PROJECT: "OTHER",
        DISPATCH_CHECK_PROJECT: scenario.project,
        DISPATCH_URL: scenario.origin,
        DISPATCH_CHECK_BEARER: "dsp_fixture_staging_only",
        DISPATCH_SESSION_ID: "fixture-staging-session",
        DISPATCH_CHECK_S1_TAG: stagingFleet.deployment.releases.s1.tag,
        DISPATCH_CHECK_S1_DIGEST: stagingFleet.deployment.releases.s1.digest,
        DISPATCH_CHECK_S2_TAG: stagingFleet.deployment.releases.s2.tag,
        DISPATCH_CHECK_S2_DIGEST: stagingImage,
        DISPATCH_CHECK_S2_COMMIT: stagingCommit,
        DISPATCH_CHECK_KUBE_CONTEXT: "none",
        PATH: "",
      };
      for (const [change, reason] of [
        [
          { DISPATCH_CHECK_MODE: "staging", DISPATCH_CHECK_KUBE_CONTEXT: "named-kube" },
          /staging|Staging/u,
        ],
        [{ DISPATCH_CHECK_OTHER_PROJECT: env.DISPATCH_CHECK_PROJECT }, /OTHER_PROJECT/u],
        [{ DISPATCH_CHECK_OTHER_PROJECT: undefined }, /OTHER_PROJECT/u],
      ] as const) {
        await expect(
          prepareSafeDeleteRun({ ...env, ...change }, scenario.runId, "/fixture")
        ).rejects.toThrow(reason);
        expect(paths).toEqual([]);
      }
      const prepared = await prepareSafeDeleteRun(env, scenario.runId, "/fixture");
      expect(prepared.mode).toBe("staging");
      expect(paths).toEqual(["/healthz", "/api/v1/whoami"]);
      expect(prepared.deployment).toEqual(scenario.deployment);
      const enabled = flag === "on";
      const smokeProject = {
        artifactId: "c0000000-0000-4000-8000-000000000003",
        issueKey: "OTHER-1",
        initialMatches: true,
        deleteStatus: enabled ? 200 : 409,
        deleteCode: enabled ? undefined : "ARTIFACT_NOT_UNTOUCHED",
        deleteExit: enabled ? 0 : 1,
        deleteRecipientsEnvelope: enabled,
        deleteNamesProjectFlag: !enabled,
        readAfterDeleteStatus: enabled ? 410 : 200,
        readAfterDeleteCode: enabled ? "ARTIFACT_DELETED" : undefined,
        textUnchangedAfterDeleteRefusal: !enabled,
        restoreStatus: enabled ? 200 : 409,
        restoreCode: enabled ? undefined : "RESTORE_NOT_AVAILABLE",
        restoreExit: enabled ? 0 : 1,
        finalReadStatus: 200,
        finalTextMatches: true,
      };
      const value = { ...scenario, deployment: prepared.deployment };
      const smoke = stagingSmokeRecord(value, smokeProject, "OTHER");
      expect(smoke).toMatchObject({
        mode: "staging",
        verdict: "PASS",
        smokeProject,
        documents: [{ storage: "NOT_RUN" }, { storage: "NOT_RUN" }],
      });
      for (const change of [{ restoreStatus: 202 }, { finalTextMatches: false }]) {
        expect(stagingSmokeRecord(scenario, { ...smokeProject, ...change }, "OTHER").verdict).toBe(
          "FAIL"
        );
      }
      const changed = structuredClone(scenario);
      const doc = changed.documents[0].checks.find(
        ({ name }) => name === "restored text exactly matches its pre-delete text"
      );
      if (!doc) throw new Error("the test has no exact restore observation");
      doc.passed = false;
      const failed = stagingSmokeRecord(changed, smokeProject, "OTHER");
      expect(failed.verdict).toBe("FAIL");
      expect(failed.reasons.join("\n")).toContain("restored text exactly matches");
      const passedCommand = runStageCommand(smoke);
      const failedCommand = runStageCommand(failed);
      expect(passedCommand.status, passedCommand.stderr).toBe(0);
      expect(failedCommand.status, failedCommand.stderr).toBe(1);
      const decoded = decodeStagingFleet(smoke, "staging");
      expect(decoded.status, decoded.stderr).toBe(3);
      expect(decoded.stderr).toContain("staging smoke records do not have a database read");
    } finally {
      fetch.mockRestore();
    }
  });
}

test("production refuses the staging record before requesting or decoding the read", () => {
  const stage = stagingSmoke("project");
  for (const [scenario, file, kubeContext, why] of [
    [stage, "staging-smoke.json", "", "staging smoke records do not have a database read"],
    [stage, "scenario.json", "", "staging smoke records do not have a database read"],
    [stagingFleet, "scenario.json", "none", "DISPATCH_CHECK_KUBE_CONTEXT=none selects staging"],
  ] as const) {
    const directory = mkdtempSync(join(tmpdir(), "safe-delete-prod-mode-"));
    try {
      const saved = JSON.stringify(scenario);
      writeFileSync(join(directory, file), saved, { mode: 0o600 });
      for (const [script, arg] of [
        ["./production-read.ts", "request"],
        ["./production-read.ts", "wait"],
        ["./decode-updates.ts", "--from-artifact"],
      ]) {
        const read = spawnSync(
          process.execPath,
          [fileURLToPath(new URL(script, import.meta.url)), arg],
          {
            env: {
              DISPATCH_CHECK_DIR: directory,
              DISPATCH_CHECK_KUBE_CONTEXT: kubeContext,
              DISPATCH_URL: scenario.origin,
              PATH: "",
            },
            encoding: "utf8",
          }
        );
        expect(read.status, read.stderr).toBe(3);
        expect(read.stderr).toContain(why);
      }
      expect(readdirSync(directory)).toEqual([file]);
    } finally {
      rmSync(directory, { recursive: true });
    }
  }
});

test("the decoder accepts a later release when every pod serves it", () => {
  const decoded = decodeStagingFleet(stagingFleet, "deployment", "descendant");
  expect(decoded.status, decoded.stderr).toBe(0);
  expect(decoded.stdout.trim()).toBe("PASS");
});

test("the decoder rejects a release before the S2 merge even when every pod matches", () => {
  const decoded = decodeStagingFleet(stagingFleet, "deployment", "ancestor");
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the selected release does not contain the S2 merge");
});

test("the decoder rejects an earlier fleet recorded with a forged S2 merge", () => {
  const decoded = decodeStagingFleet(stagingFleet, "deployment", "forged-merge");
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the recorded S2 merge does not match the merged pull request");
});

test("the scenario rejects a registry artifact with the wrong controller digest", () => {
  const scenario = structuredClone(stagingFleet);
  const evidence = scenario.documents[0].registry?.[0];
  if (evidence === undefined) throw new Error("fixture lacks its first registry receipt");
  evidence.artifactSha256 =
    evidence.artifactSha256 === "a".repeat(64) ? "b".repeat(64) : "a".repeat(64);
  expect(() => readScenario(scenario)).toThrow(
    "controller artifact does not match its saved digest"
  );
});

test("the scenario rejects registry evidence recorded for a different browser document", () => {
  const scenario = structuredClone(stagingFleet);
  const socket = scenario.documents[0].registry?.[0].socket;
  if (socket === undefined) throw new Error("fixture lacks its browser socket");
  socket.artifactId = scenario.documents[1].artifactId;
  expect(() => readScenario(scenario)).toThrow("is missing its verified browser socket");
});

test("the scenario accepts an ordered production registry read beyond the local window", () => {
  const scenario = structuredClone(stagingFleet);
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
  const scenario = structuredClone(stagingFleet);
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
  const scenario = structuredClone(stagingFleet);
  scenario.deployment.health.document_delete = "on";
  for (const pod of scenario.deployment.health.fleet_pods) pod.document_delete = "on";
  const decoded = decodeStagingFleet(scenario);
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the health delete flag mode is invalid for the scenario");
});

test("production rejects a skipped Kubernetes read", () => {
  const scenario = {
    ...stagingFleet,
    deployment: { ...stagingFleet.deployment, kubernetes: { context: "none", skipped: true } },
  };
  const decoded = decodeStagingFleet(scenario);
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain(
    "the deployed scenario does not enumerate the healthy replica count"
  );
});

type StagingDeployment = typeof stagingFleet.deployment;
const badFleetCases: [string, (deployment: StagingDeployment) => void, string][] = [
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
  test(`staging fleet is UNKNOWN when ${name}`, () => {
    const scenario = structuredClone(stagingFleet);
    change(scenario.deployment);
    const decoded = decodeStagingFleet(scenario);
    expect(decoded.status, decoded.stderr).toBe(3);
    expect(decoded.stdout.trim()).toBe("UNKNOWN");
    expect(decoded.stderr).toContain(reason);
  });
}
