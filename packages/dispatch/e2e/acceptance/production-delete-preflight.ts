import { execFileSync } from "node:child_process";
import { hostname } from "node:os";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { devSignInPath, sessionCookieFrom } from "../api";
import {
  type SafeDeleteScenarioContext,
  ScenarioSetupError,
} from "../scenarios/safe-delete-scenario";
import {
  type Control,
  deploymentEvidence,
  enabledDeleteFlag,
  readOrigin,
  record,
  releaseCommitPattern,
  type Scenario,
} from "./production-read-evidence";
import { verifyServedRelease } from "./production-registry-evidence";
import { type ProductionRoute, productionRouteIn } from "./production-route";

const controls: readonly Control[] = [
  "none",
  "delete_count_fence_off",
  "capability_check_off",
  "generation_check_off",
];
const bearerPattern = /^dsp_[a-zA-Z0-9_-]+$/u;
const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/u;
const timeout = 15_000;

type Release = { tag: string; digest: string };
type Preflight = {
  context: SafeDeleteScenarioContext;
  mode: Scenario["mode"];
  control: Control;
  deployment: Record<string, unknown>;
  otherProject?: string;
  revoke?: () => Promise<number>;
};

function request(origin: string, path: string, init?: RequestInit): Promise<Response | undefined> {
  const url = new URL(path, origin);
  if (url.origin !== origin) throw new ScenarioSetupError("Preflight requested another origin");
  return fetch(url, { ...init, redirect: "manual", signal: AbortSignal.timeout(timeout) }).catch(
    () => undefined
  );
}

async function checkHealth(origin: string, project: string, mode: Scenario["mode"]) {
  const response = await request(origin, "/healthz");
  const body: unknown = await response?.json().catch(() => undefined);
  if (
    response?.status !== 200 ||
    !record(body) ||
    !enabledDeleteFlag(body.document_delete, project, mode)
  ) {
    throw new ScenarioSetupError(
      "/healthz does not report an allowed delete flag for this mode and project"
    );
  }
  if (mode === "deployment" && (!Array.isArray(body.fleet_pods) || body.fleet_pods.length === 0)) {
    throw new ScenarioSetupError("UNKNOWN: /healthz reported no production fleet pods");
  }
  return {
    commit: body.commit,
    document_delete: body.document_delete,
    fleet_commit:
      typeof body.fleet_commit === "string" && /^[0-9a-f]{7,40}$/u.test(body.fleet_commit)
        ? body.fleet_commit
        : null,
    fleet_pods: Array.isArray(body.fleet_pods)
      ? body.fleet_pods.map((entry: unknown) =>
          record(entry)
            ? { pod: entry.pod, commit: entry.commit, document_delete: entry.document_delete }
            : null
        )
      : null,
  };
}

function readKubernetes(env: NodeJS.ProcessEnv, kube: ProductionRoute["kube"]) {
  const host = hostname();
  if (host !== kube.host) {
    throw new ScenarioSetupError("Run the production pod read from the approved host");
  }
  const {
    context,
    namespace,
    deployment: deploymentName,
    selector,
    container: containerName,
  } = kube;
  const command = ["--context", context, "--namespace", namespace];
  const childEnv = { ...env };
  delete childEnv.DISPATCH_CHECK_BEARER;
  function kubectl<T>(args: string[]): T {
    try {
      return JSON.parse(
        execFileSync("kubectl", [...command, ...args, "-o", "json"], {
          encoding: "utf8",
          env: childEnv,
          stdio: ["ignore", "pipe", "pipe"],
          timeout,
        })
      ) as T;
    } catch {
      throw new ScenarioSetupError("kubectl could not read the production identity or pod roster");
    }
  }
  const identity = kubectl<{ status?: { userInfo?: { username?: string } } }>(["auth", "whoami"])
    .status?.userInfo?.username;
  if (identity !== kube.identity) {
    throw new ScenarioSetupError("kubectl must authenticate as the approved production identity");
  }
  const deployment = kubectl<{ spec?: { replicas: number } }>([
    "get",
    "deployment",
    deploymentName,
  ]);
  type Pod = {
    metadata: { name: string; deletionTimestamp?: string };
    status?: {
      phase?: string;
      containerStatuses?: { name: string; imageID: string; ready: boolean }[];
    };
  };
  const { items } = kubectl<{ items?: Pod[] }>(["get", "pods", "-l", selector]);
  const pods = items
    ?.filter((pod) => pod.metadata.deletionTimestamp === undefined)
    .map((pod) => {
      const container = pod.status?.containerStatuses?.find(({ name }) => name === containerName);
      const digest = /(?:^|@)(sha256:[0-9a-f]{64})$/u.exec(container?.imageID ?? "")?.[1];
      return { name: pod.metadata.name, phase: pod.status?.phase, digest, ready: container?.ready };
    });
  if (!pods?.length) {
    throw new ScenarioSetupError("UNKNOWN: the production selector matched no live pods");
  }
  return {
    host,
    identity,
    context,
    namespace,
    deployment: deploymentName,
    selector,
    container: containerName,
    replicas: deployment.spec?.replicas,
    pods,
  };
}

function answerLine(response: Response | undefined): string {
  return response === undefined ? "no response" : `HTTP ${response.status}`;
}

async function checkCredential(origin: string, bearer: string): Promise<void> {
  const response = await request(origin, "/api/v1/whoami", {
    headers: { Authorization: `Bearer ${bearer}` },
  });
  const body: unknown = await response?.json().catch(() => undefined);
  if (
    response?.status !== 200 ||
    !record(body) ||
    body.kind !== "agent" ||
    typeof body.owner !== "string" ||
    body.owner.length === 0 ||
    !Array.isArray(body.scopes) ||
    !body.scopes.includes("person") ||
    body.scopes.includes("read")
  ) {
    throw new ScenarioSetupError(
      `A writable personal bearer with person scope is required: ${answerLine(response)}`
    );
  }
}

async function testCredential(origin: string, projectKeys: string[], login: string, runId: string) {
  const signIn = await request(origin, devSignInPath(login));
  const cookie = signIn?.status === 302 ? sessionCookieFrom(signIn) : undefined;
  if (cookie === undefined) {
    throw new ScenarioSetupError("Private harness dev sign-in returned no session cookie");
  }
  const headers = { Cookie: cookie, Origin: origin };
  const post = (path: string, body: object) =>
    request(origin, path, {
      method: "POST",
      headers: { ...headers, "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  const existing = await request(origin, "/api/v1/projects", { headers });
  const projects: unknown = await existing?.json().catch(() => undefined);
  if (existing?.status !== 200 || !Array.isArray(projects)) {
    throw new ScenarioSetupError(`Harness project list: ${answerLine(existing)}`);
  }
  for (const project of projectKeys) {
    if (projects.some((entry: unknown) => record(entry) && entry.key === project)) continue;
    const made = await post("/api/v1/projects", {
      key: project,
      name: "Document delete acceptance",
    });
    if (made?.status !== 201) {
      throw new ScenarioSetupError(`Harness project creation: ${answerLine(made)}`);
    }
  }
  const minted = await post("/api/v1/me/agent-tokens", {
    name: `Document delete check ${runId}`,
    projects: projectKeys,
    scopes: ["person"],
    expires_at: new Date(Date.now() + 30 * 60_000).toISOString(),
  });
  const body: unknown = await minted?.json().catch(() => undefined);
  if (
    minted?.status !== 201 ||
    !record(body) ||
    typeof body.id !== "string" ||
    !uuid.test(body.id) ||
    typeof body.token !== "string" ||
    !bearerPattern.test(body.token)
  ) {
    throw new ScenarioSetupError(`Harness personal token mint: ${answerLine(minted)}`);
  }
  const { id, token } = body;
  return {
    bearer: token,
    async revoke() {
      const answer = await request(origin, `/api/v1/me/agent-tokens/${id}`, {
        method: "DELETE",
        headers,
      });
      return answer?.status ?? 0;
    },
  };
}

export async function prepareSafeDeleteRun(
  env: NodeJS.ProcessEnv,
  runId: string,
  directory: string,
  checkout = process.cwd()
): Promise<Preflight> {
  const take = (name: string, pattern: RegExp): string => {
    const value = env[name];
    if (value === undefined || !pattern.test(value)) {
      throw new ScenarioSetupError(`${name} is missing or invalid`);
    }
    return value;
  };
  const selection = env.DISPATCH_CHECK_MODE ?? "deployment";
  const staging = env.DISPATCH_CHECK_KUBE_CONTEXT === "none";
  if (selection === "staging" && !staging) {
    throw new ScenarioSetupError(
      "DISPATCH_CHECK_MODE=staging requires DISPATCH_CHECK_KUBE_CONTEXT=none"
    );
  }
  const testHarness = selection === "test";
  const mode = staging ? "staging" : testHarness ? "test" : "deployment";
  const control = controls.find((value) => value === (env.DISPATCH_CHECK_CONTROL ?? "none"));
  if (
    (selection !== "test" && selection !== "deployment" && selection !== "staging") ||
    control === undefined ||
    (mode !== "test" && control !== "none")
  ) {
    throw new ScenarioSetupError("Invalid scenario mode or control");
  }
  if (env.DISPATCH_CHECK_TEST_COMPACTION === "1" && mode !== "test") {
    throw new ScenarioSetupError("Compaction is a control for the test stack only");
  }
  const origin = readOrigin(env.DISPATCH_URL, testHarness ? "test" : mode);
  const project = take("DISPATCH_CHECK_PROJECT", PROJECT_KEY_PATTERN);
  const otherProject = staging
    ? take("DISPATCH_CHECK_OTHER_PROJECT", PROJECT_KEY_PATTERN)
    : undefined;
  if (otherProject === project) {
    throw new ScenarioSetupError(
      "DISPATCH_CHECK_OTHER_PROJECT must differ from DISPATCH_CHECK_PROJECT"
    );
  }
  const site = { origin, project, runId, directory };
  if (
    testHarness &&
    (new URL(origin).port !== env.DISPATCH_E2E_PORT || env.DISPATCH_E2E_REUSE_SERVERS !== "1")
  ) {
    throw new ScenarioSetupError("Test mode requires the private loopback with-harness.sh server");
  }
  const supplied = testHarness
    ? undefined
    : {
        bearer: take("DISPATCH_CHECK_BEARER", bearerPattern),
        session: take("DISPATCH_SESSION_ID", /^[a-zA-Z0-9][a-zA-Z0-9._:-]*$/u),
      };
  let deployment: Preflight["deployment"];
  if (mode === "test") {
    const { commit } = await checkHealth(origin, project, mode);
    deployment = {
      health: {
        commit: typeof commit === "string" && /^[0-9a-f]{7,40}$/u.test(commit) ? commit : null,
      },
    };
  } else {
    const release = (label: "S1" | "S2"): Release => ({
      tag: take(`DISPATCH_CHECK_${label}_TAG`, /^[a-zA-Z0-9][a-zA-Z0-9._-]*$/u),
      digest: take(`DISPATCH_CHECK_${label}_DIGEST`, /^sha256:[0-9a-f]{64}$/u),
    });
    const s2 = { ...release("S2"), commit: take("DISPATCH_CHECK_S2_COMMIT", releaseCommitPattern) };
    const route = staging ? undefined : await productionRouteIn(env);
    if (route !== undefined && origin !== route.origin) {
      throw new ScenarioSetupError("DISPATCH_URL must match the approved production route");
    }
    const kubernetes =
      route === undefined ? { context: "none", skipped: true } : readKubernetes(env, route.kube);
    const health = await checkHealth(origin, project, mode);
    const releases = {
      s1: release("S1"),
      s2,
      ...(mode === "deployment"
        ? {
            s2: {
              ...s2,
              mergeCommit: take("DISPATCH_CHECK_S2_MERGE_COMMIT", releaseCommitPattern),
            },
            served:
              health.commit === s2.commit
                ? { commit: s2.commit, digest: s2.digest }
                : {
                    commit: take("DISPATCH_CHECK_SERVED_COMMIT", releaseCommitPattern),
                    digest: take("DISPATCH_CHECK_SERVED_DIGEST", /^sha256:[0-9a-f]{64}$/u),
                  },
          }
        : {}),
    };
    deployment = {
      health,
      releases,
      kubernetes,
      ...(testHarness ? { testHarness: true } : {}),
    };
    deploymentEvidence(deployment, project, mode);
    if (mode === "deployment") verifyServedRelease(deployment, env, checkout);
  }
  const prepared: Omit<Preflight, "context" | "revoke"> = {
    mode,
    control,
    deployment,
    ...(otherProject === undefined ? {} : { otherProject }),
  };
  if (supplied !== undefined) {
    await checkCredential(origin, supplied.bearer);
    return { ...prepared, context: { ...site, ...supplied } };
  }
  const { bearer, revoke } = await testCredential(
    origin,
    otherProject === undefined ? [project] : [project, otherProject],
    env.DEV_SIGNIN_LOGIN ?? "alice",
    runId
  );
  try {
    await checkCredential(origin, bearer);
  } catch (error) {
    await revoke();
    throw error;
  }
  return {
    ...prepared,
    context: { ...site, bearer, session: `safe-delete-${runId}` },
    revoke,
  };
}
