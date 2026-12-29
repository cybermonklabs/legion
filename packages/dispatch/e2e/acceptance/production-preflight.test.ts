import { expect, mock, spyOn, test } from "bun:test";
import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import * as os from "node:os";
import { join } from "node:path";
import { deploymentEvidence } from "./production-read-evidence";
import { withoutReadCredentials } from "./production-read-receipt";
import {
  fixtureRoute,
  fixtureRouteBytes,
  fixtureRouteSha256,
  writeS2MergeFixture,
} from "./production-route.fixture";
import { verifyServedRelease } from "./production-served-release";

let machine: string = fixtureRoute.kube.host;
const realOs = { ...os };
mock.module("node:os", () => ({ ...realOs, hostname: () => machine }));
mock.module("./production-route-pin", () => ({ productionRouteSha256: fixtureRouteSha256 }));
// Load the preflight after Bun replaces the profile's digest pin.
const { prepareSafeDeleteRun } = await import("./production-delete-preflight");

const tag = "fixture";
const image = `sha256:${"c".repeat(64)}`;
function releaseHistory(checkout: string) {
  const git = (...args: string[]) =>
    execFileSync("git", args, {
      cwd: checkout,
      env: withoutReadCredentials(process.env),
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
    }).trim();
  const save = (message: string) => {
    git(
      "-c",
      "user.name=Release Fixture",
      "-c",
      "user.email=fixture@example.invalid",
      "commit",
      "--allow-empty",
      "-qm",
      message
    );
    return git("rev-parse", "HEAD");
  };
  git("init", "-q");
  return {
    before: save("before S2"),
    mergeCommit: save("merge S2"),
    s2Tag: save("first S2 release"),
    served: save("later release"),
  };
}
const operator = fixtureRoute.kube.identity;
const kube = "--context fixture-production --namespace dispatch";
const who = `${kube} auth whoami -o json`;
const deploy = `${kube} get deployment dispatch -o json`;
const pods = `${kube} get pods -l app=dispatch -o json`;

interface Fixture {
  env: NodeJS.ProcessEnv;
  routeFile: string;
  pods: unknown[];
  fleet: unknown[];
  kubeCalls(): string[];
  requests: string[];
  preflight(): Promise<unknown>;
}

async function withFixture(check: (fixture: Fixture) => Promise<void>, deleteMode = "project") {
  const directory = mkdtempSync(join(realOs.tmpdir(), "safe-delete-pod-reader-"));
  const calls = join(directory, "calls");
  const podFile = join(directory, "pods.json");
  const routeFile = join(directory, "production-route.json");
  const { mergeCommit, s2Tag, served: commit } = releaseHistory(directory);
  const fleet = [{ pod: "dispatch-1", commit, document_delete: "project" }];
  const requests: string[] = [];
  const fakeFetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: Parameters<typeof globalThis.fetch>[0]) => {
        const url = new URL(input instanceof Request ? input.url : input);
        requests.push(url.pathname);
        expect(url.origin).toBe(fixtureRoute.origin);
        if (url.pathname === "/healthz") {
          return Response.json({
            commit,
            fleet_commit: commit,
            document_delete: deleteMode,
            fleet_pods: fleet,
          });
        }
        if (url.pathname === "/api/v1/whoami") {
          return Response.json({ kind: "agent", owner: "fixture", scopes: ["person"] });
        }
        throw new Error("unexpected preflight request");
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  try {
    writeFileSync(routeFile, fixtureRouteBytes, { mode: 0o600 });
    writeS2MergeFixture(directory, mergeCommit);
    writeFileSync(
      join(directory, "kubectl"),
      `#!/bin/sh
set -eu
[ -z "\${DISPATCH_CHECK_BEARER+x}" ]
[ -z "\${DATABASE_URL+x}" ]
printf '%s\\n' "$*" >> "$POD_READER_CALLS"
case "$*" in
  *" auth whoami "*) printf '{"status":{"userInfo":{"username":"%s"}}}\\n' "$POD_READER_ACCOUNT" ;;
  *" get deployment "*) printf '{"spec":{"replicas":1}}\\n' ;;
  *" get pods "*) /bin/cat "$POD_READER_RESPONSE" ;;
  *) exit 1 ;;
esac
`,
      { mode: 0o700 }
    );
    const env: NodeJS.ProcessEnv = {
      PATH: `${directory}:${process.env.PATH ?? ""}`,
      POD_READER_CALLS: calls,
      POD_READER_RESPONSE: podFile,
      POD_READER_ACCOUNT: operator,
      DISPATCH_URL: fixtureRoute.origin,
      DISPATCH_CHECK_PRODUCTION_ROUTE_FILE: routeFile,
      DISPATCH_CHECK_PROJECT: "FIXTURE",
      DISPATCH_CHECK_BEARER: "dsp_pod_reader_fixture",
      DATABASE_URL: "fixture-check-url",
      DISPATCH_SESSION_ID: "pod-reader-fixture",
      DISPATCH_CHECK_S1_TAG: tag,
      DISPATCH_CHECK_S1_DIGEST: image,
      DISPATCH_CHECK_S2_TAG: tag,
      DISPATCH_CHECK_S2_DIGEST: image,
      DISPATCH_CHECK_S2_COMMIT: s2Tag,
      DISPATCH_CHECK_S2_MERGE_COMMIT: mergeCommit,
      DISPATCH_CHECK_SERVED_COMMIT: commit,
      DISPATCH_CHECK_SERVED_DIGEST: image,
    };
    const fixture: Fixture = {
      env,
      routeFile,
      pods: [
        {
          metadata: { name: "dispatch-1" },
          status: {
            phase: "Running",
            containerStatuses: [
              { name: "envoy-dispatch", imageID: `fixture@${image}`, ready: true },
            ],
          },
        },
      ],
      fleet,
      kubeCalls: () => (existsSync(calls) ? readFileSync(calls, "utf8").trimEnd().split("\n") : []),
      requests,
      preflight: () => {
        writeFileSync(podFile, JSON.stringify({ items: fixture.pods }));
        return prepareSafeDeleteRun(
          env,
          "caa00000-0000-4000-8000-000000000001",
          directory,
          directory
        );
      },
    };
    await check(fixture);
  } finally {
    fakeFetch.mockRestore();
    machine = fixtureRoute.kube.host;
    rmSync(directory, { recursive: true, force: true });
  }
}

test("production reads the roster with the approved profile and authenticated account", async () => {
  await withFixture(async (fixture) => {
    expect(await fixture.preflight()).toMatchObject({
      mode: "deployment",
      deployment: {
        kubernetes: {
          host: "fixture-read-box",
          identity: "fixture-kube-reader@example.invalid",
          replicas: 1,
        },
      },
    });
    expect(fixture.kubeCalls()).toEqual([who, deploy, pods]);
    expect(fixture.requests).toEqual(["/healthz", "/api/v1/whoami"]);
  });
});

test.each(["project:FIXTURE", "future-mode"])(
  "production refuses top-level /healthz document_delete=%s",
  async (mode) => {
    await withFixture(async (fixture) => {
      await expect(fixture.preflight()).rejects.toThrow(
        "/healthz does not report an allowed document-delete mode"
      );
      expect(fixture.requests).toEqual(["/healthz"]);
    }, mode);
  }
);

test("the served release lookup strips credentials before starting Git and GitHub CLI", () => {
  const checkout = mkdtempSync(join(realOs.tmpdir(), "safe-delete-release-credentials-"));
  try {
    const { mergeCommit, s2Tag } = releaseHistory(checkout);
    writeS2MergeFixture(checkout, mergeCommit);
    const inherited = {
      DISPATCH_CHECK_BEARER: "fixture-bearer",
      DISPATCH_TOKEN: "fixture-cli-token",
      DISPATCH_TOKEN_FILE: "/fixture/dispatch-token",
      DISPATCH_CHECK_REGISTRY_DATABASE_URL: "fixture-registry-url",
      DISPATCH_CHECK_DATABASE_URL: "fixture-check-url",
      DATABASE_URL: "fixture-database-url",
    };
    const gh = join(checkout, "gh");
    const checks = Object.keys(inherited)
      .map((name) => `[ -z "\${${name}+x}" ] || exit 90`)
      .join("\n");
    writeFileSync(gh, readFileSync(gh, "utf8").replace("#!/bin/sh\n", `#!/bin/sh\n${checks}\n`));
    const realGit = Bun.which("git");
    if (realGit === null) throw new Error("the release fixture requires Git on PATH");
    const git = join(checkout, "git");
    const gitCall = join(checkout, "git-call");
    writeFileSync(
      git,
      `#!/bin/sh
set -eu
${checks}
printf '%s\\n' "$*" > "$FIXTURE_GIT_CALL"
exec "$FIXTURE_REAL_GIT" "$@"
`,
      { mode: 0o700 }
    );
    const env = {
      ...inherited,
      PATH: checkout,
      FIXTURE_GIT_CALL: gitCall,
      FIXTURE_REAL_GIT: realGit,
      DISPATCH_CHECK_S1_TAG: tag,
      DISPATCH_CHECK_S1_DIGEST: image,
      DISPATCH_CHECK_S2_TAG: tag,
      DISPATCH_CHECK_S2_DIGEST: image,
      DISPATCH_CHECK_S2_COMMIT: s2Tag,
      DISPATCH_CHECK_S2_MERGE_COMMIT: mergeCommit,
    };
    const ancestryArgs = [
      "--no-replace-objects",
      "merge-base",
      "--is-ancestor",
      mergeCommit,
      s2Tag,
    ];
    expect(spawnSync(git, ancestryArgs, { cwd: checkout, env, stdio: "ignore" }).status).toBe(90);
    expect(existsSync(gitCall)).toBe(false);
    expect(() =>
      verifyServedRelease(
        {
          releases: {
            s1: { tag, digest: image },
            s2: { tag, digest: image, commit: s2Tag, mergeCommit },
            served: { commit: s2Tag, digest: image },
          },
        },
        env,
        checkout
      )
    ).not.toThrow();
    expect(readFileSync(gitCall, "utf8")).toBe(`${ancestryArgs.join(" ")}\n`);
  } finally {
    rmSync(checkout, { recursive: true, force: true });
  }
});

test("production accepts a served descendant of the S2 merge and still checks every pod", () => {
  const checkout = mkdtempSync(join(realOs.tmpdir(), "safe-delete-release-"));
  try {
    const { before, mergeCommit, s2Tag, served } = releaseHistory(checkout);
    const laterImage = `sha256:${"e".repeat(64)}`;
    const evidence = {
      releases: {
        s1: { tag: "s1", digest: image },
        s2: { tag: "s2", digest: image, commit: s2Tag, mergeCommit },
        served: { commit: served, digest: laterImage },
      },
      health: {
        commit: served,
        fleet_commit: served,
        document_delete: "project",
        fleet_pods: [{ pod: "dispatch-1", commit: served, document_delete: "project" }],
      },
      kubernetes: {
        context: "fixture",
        replicas: 1,
        pods: [{ name: "dispatch-1", phase: "Running", ready: true, digest: laterImage }],
      },
    };
    expect(() => deploymentEvidence(evidence, "deployment")).not.toThrow();
    writeS2MergeFixture(checkout, mergeCommit);
    const env = {
      PATH: `${checkout}:${process.env.PATH ?? ""}`,
      DISPATCH_CHECK_S1_TAG: "s1",
      DISPATCH_CHECK_S1_DIGEST: image,
      DISPATCH_CHECK_S2_TAG: "s2",
      DISPATCH_CHECK_S2_DIGEST: image,
      DISPATCH_CHECK_S2_COMMIT: s2Tag,
      DISPATCH_CHECK_S2_MERGE_COMMIT: mergeCommit,
      DISPATCH_CHECK_SERVED_COMMIT: served,
      DISPATCH_CHECK_SERVED_DIGEST: laterImage,
    };
    expect(() => verifyServedRelease(evidence, env, checkout)).not.toThrow();

    const old = structuredClone(evidence);
    old.releases.served.commit = old.health.commit = old.health.fleet_commit = before;
    old.health.fleet_pods = old.health.fleet_pods.map((pod) => ({ ...pod, commit: before }));
    expect(() => verifyServedRelease(old, env, checkout)).toThrow("does not contain the S2 merge");

    const wrongPod = structuredClone(evidence);
    wrongPod.health.fleet_pods = wrongPod.health.fleet_pods.map((pod) => ({
      ...pod,
      commit: s2Tag,
    }));
    expect(() => deploymentEvidence(wrongPod, "deployment")).toThrow("pod commit does not match");

    const wrongImage = structuredClone(evidence);
    wrongImage.kubernetes.pods = wrongImage.kubernetes.pods.map((pod) => ({
      ...pod,
      digest: image,
    }));
    expect(() => deploymentEvidence(wrongImage, "deployment")).toThrow(
      "image digest does not match"
    );
  } finally {
    rmSync(checkout, { recursive: true, force: true });
  }
});

test("production rejects a changed profile before Kubernetes or HTTP", async () => {
  await withFixture(async (fixture) => {
    writeFileSync(
      fixture.routeFile,
      fixtureRouteBytes.replace("fixture-read-box", "fixture-other-box"),
      { mode: 0o600 }
    );
    await expect(fixture.preflight()).rejects.toThrow("does not match the approved profile");
    expect(fixture.kubeCalls()).toEqual([]);
    expect(fixture.requests).toEqual([]);
  });
});

test("production requires the route file before Kubernetes or HTTP", async () => {
  await withFixture(async (fixture) => {
    delete fixture.env.DISPATCH_CHECK_PRODUCTION_ROUTE_FILE;
    await expect(fixture.preflight()).rejects.toThrow("DISPATCH_CHECK_PRODUCTION_ROUTE_FILE");
    expect(fixture.kubeCalls()).toEqual([]);
    expect(fixture.requests).toEqual([]);
  });
});

test("production refuses even matching and empty route overrides", async () => {
  await withFixture(async (fixture) => {
    for (const [key, value] of Object.entries({
      DISPATCH_CHECK_KUBE_CONTEXT: "fixture-production",
      DISPATCH_CHECK_KUBE_NAMESPACE: "dispatch",
      DISPATCH_CHECK_KUBE_SELECTOR: "app=dispatch",
      DISPATCH_CHECK_KUBE_DEPLOYMENT: "dispatch",
      DISPATCH_CHECK_KUBE_CONTAINER: "envoy-dispatch",
      DISPATCH_CHECK_READ_CONTROLLER: "legion-example-controller",
      DISPATCH_CHECK_READ_ORIGIN: "https://production.example",
      DISPATCH_CHECK_COORDINATION_URL: "https://production.example",
      DISPATCH_CHECK_DATABASE_URL: "",
    })) {
      fixture.env[key] = value;
      const refused = await fixture.preflight().then(
        () => false,
        (error) => error instanceof Error && error.message.includes(key)
      );
      expect(refused, key).toBe(true);
      delete fixture.env[key];
    }
    expect(fixture.kubeCalls()).toEqual([]);
    expect(fixture.requests).toEqual([]);
  });
});

test("production refuses an origin outside the approved profile before Kubernetes or HTTP", async () => {
  await withFixture(async (fixture) => {
    fixture.env.DISPATCH_URL = "https://elsewhere.example";
    await expect(fixture.preflight()).rejects.toThrow(/DISPATCH_URL.*approved production route/u);
    expect(fixture.kubeCalls()).toEqual([]);
    expect(fixture.requests).toEqual([]);
  });
});

test("production refuses another local host without giving the approved hostname", async () => {
  await withFixture(async (fixture) => {
    machine = "fixture-other-box";
    await expect(fixture.preflight()).rejects.toThrow(/^(?!.*fixture-).*host/u);
    expect(fixture.kubeCalls()).toEqual([]);
    expect(fixture.requests).toEqual([]);
  });
});

test("production refuses an alternate Kubernetes identity before reading pods", async () => {
  await withFixture(async (fixture) => {
    fixture.env.POD_READER_ACCOUNT = "somebody-else@example.invalid";
    await expect(fixture.preflight()).rejects.toThrow(/^(?!.*@).*kubectl.*identity/u);
    expect(fixture.kubeCalls()).toEqual([who]);
    expect(fixture.requests).toEqual([]);
  });
});

test("production treats an empty Kubernetes pod list as unknown", async () => {
  await withFixture(async (fixture) => {
    fixture.pods.length = 0;
    await expect(fixture.preflight()).rejects.toThrow(/^UNKNOWN: .*no .*pods/u);
    expect(fixture.kubeCalls()).toEqual([who, deploy, pods]);
    expect(fixture.requests).toEqual([]);
  });
});

test("production treats an empty health roster as unknown even with a ready pod", async () => {
  await withFixture(async (fixture) => {
    fixture.fleet.length = 0;
    await expect(fixture.preflight()).rejects.toThrow(/^UNKNOWN: .*no .*pods/u);
    expect(fixture.kubeCalls()).toEqual([who, deploy, pods]);
    expect(fixture.requests).toEqual(["/healthz"]);
  });
});

test("staging ignores the production route file and checks health and identity only", async () => {
  await withFixture(async (fixture) => {
    machine = "fixture-other-box";
    fixture.env.DISPATCH_CHECK_KUBE_CONTEXT = "none";
    fixture.env.DISPATCH_CHECK_OTHER_PROJECT = "OTHER";
    fixture.env.DISPATCH_CHECK_PRODUCTION_ROUTE_FILE = `${fixture.routeFile}.missing`;
    fixture.env.DISPATCH_CHECK_S2_COMMIT = fixture.env.DISPATCH_CHECK_SERVED_COMMIT;
    expect(await fixture.preflight()).toMatchObject({
      mode: "staging",
      deployment: { kubernetes: { context: "none", skipped: true } },
    });
    expect(fixture.kubeCalls()).toEqual([]);
    expect(fixture.requests).toEqual(["/healthz", "/api/v1/whoami"]);
  });
});
