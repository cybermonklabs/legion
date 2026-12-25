import { expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { coverageSchema } from "../../../shared/contract";
import { readEnvoyRegistry, readFleetRuntimeFrom } from "./runtime";

const sessionId = "11111111-1111-7111-8111-111111111111";
const slotId = "22222222-2222-7222-8222-222222222222";
const thirdId = "33333333-3333-7333-8333-333333333333";
const podHost = `agent-session-${slotId}`;
const podContext = "test-cluster-east";
const otherContext = "test-cluster-west";
const podNamespace = "fleet-fixture";
const boxHost = "fixture-devbox";
const settings = { boxHosts: [boxHost], podContexts: [podContext], podNamespace };
const runSignal = new AbortController().signal;

interface RegistryRow {
  host: string;
  session_id: string;
  state: "live" | "unresponsive" | "gone";
  title: string;
}

function registryRow(
  host: string,
  id: string,
  title = "Review build jobs",
  state: RegistryRow["state"] = "live"
): RegistryRow {
  return { host, session_id: id, state, title };
}

function sessionPod(host = podHost, start = "2024-01-01T00:00:45Z") {
  return {
    metadata: {
      name: host,
      namespace: podNamespace,
      labels: {
        "agent-session/owner": "fixture-operator",
        "agent-session/session": slotId,
        "agent-session/type": "session",
      },
    },
    spec: {
      nodeName: "worker-c3",
      containers: [
        { name: "sidecar", resources: { requests: { cpu: "100m", memory: "20Mi" } } },
        {
          name: "session",
          resources: { requests: { cpu: "4", memory: "16Gi" }, limits: { cpu: "8" } },
        },
      ],
    },
    status: {
      phase: "Running",
      startTime: "2024-01-01T00:00:38Z",
      containerStatuses: [
        { name: "sidecar", state: { running: { startedAt: "2024-01-01T00:00:42Z" } } },
        { name: "session", state: { running: { startedAt: start } } },
      ],
    },
  };
}

function flagValue(argv: readonly string[], flag: string): string | undefined {
  const at = argv.indexOf(flag);
  return at < 0 ? undefined : argv[at + 1];
}

function sources(registry: RegistryRow[] | Error, pods: Record<string, unknown>) {
  const kubectl: string[][] = [];
  return {
    kubectl,
    readers: {
      registry: async () => {
        if (registry instanceof Error) throw registry;
        return registry;
      },
      command: async (argv: string[]) => {
        kubectl.push(argv);
        const context = flagValue(argv, "--context");
        if (context === undefined || !Object.hasOwn(pods, context)) {
          throw new Error("The fixture has no pod list for this command.");
        }
        const response = pods[context];
        if (response instanceof Error) throw response;
        if (!Array.isArray(response)) return String(response);
        return JSON.stringify({ kind: "List", items: response });
      },
    },
  };
}

function podListInputs(argv: readonly string[]) {
  return {
    tool: argv[0],
    lists: argv.includes("get") && argv.includes("pods"),
    context: flagValue(argv, "--context"),
    namespace: flagValue(argv, "-n"),
    output: flagValue(argv, "-o"),
  };
}

test("uses the exact host and session identity and preserves the session container reservation and start", async () => {
  const { kubectl, readers } = sources(
    [
      registryRow(boxHost, sessionId, "Box conversation"),
      registryRow(podHost, sessionId, "Pod conversation"),
      registryRow("other-daemon", slotId, "Outside box scope"),
    ],
    { [podContext]: [sessionPod()] }
  );
  const runtime = await readFleetRuntimeFrom(settings, readers, runSignal);
  expect(kubectl.map(podListInputs)).toEqual([
    { tool: "kubectl", lists: true, context: podContext, namespace: podNamespace, output: "json" },
  ]);
  expect(runtime.placements).toEqual([
    {
      host: boxHost,
      id: sessionId,
      title: "Box conversation",
      kind: "box",
      startedAt: null,
      node: null,
      cpu: null,
      memory: null,
      registration: "live",
    },
    {
      host: podHost,
      id: sessionId,
      title: "Pod conversation",
      kind: "pod",
      startedAt: 1704067245000,
      node: "worker-c3",
      cpu: "4",
      memory: "16Gi",
      registration: "live",
    },
  ]);
  expect(runtime.state).toBe("complete");
  expect(runtime.coverage.map((receipt) => coverageSchema.parse(receipt).state)).toEqual([
    "complete",
    "complete",
  ]);
  for (const receipt of runtime.coverage) {
    expect(Date.parse(receipt.through!)).toBeLessThanOrEqual(runtime.observedAt);
  }
});

test("lists a running session pod with no registered session under its own name, with its node, reservation and start", async () => {
  const { readers } = sources([registryRow(boxHost, slotId)], { [podContext]: [sessionPod()] });
  const runtime = await readFleetRuntimeFrom(settings, readers, runSignal);
  expect(runtime.placements).toEqual([
    {
      host: boxHost,
      id: slotId,
      title: "Review build jobs",
      kind: "box",
      startedAt: null,
      node: null,
      cpu: null,
      memory: null,
      registration: "live",
    },
    {
      host: podHost,
      id: podHost,
      title: null,
      kind: "pod",
      startedAt: 1704067245000,
      node: "worker-c3",
      cpu: "4",
      memory: "16Gi",
      registration: "none",
    },
  ]);
  expect(runtime.state).toBe("complete");
  expect(runtime.coverage.map(({ state }) => state)).toEqual(["complete", "complete"]);
});

test("lists an unresponsive registration with its state and leaves a gone one out", async () => {
  const { readers } = sources(
    [
      registryRow(boxHost, sessionId, "Waiting on a build", "unresponsive"),
      registryRow(boxHost, slotId, "Finished review", "gone"),
      registryRow(podHost, sessionId, "Pod conversation", "unresponsive"),
    ],
    { [podContext]: [sessionPod()] }
  );
  const runtime = await readFleetRuntimeFrom(settings, readers, runSignal);
  expect(runtime.placements.map(({ host, id, registration }) => [host, id, registration])).toEqual([
    [boxHost, sessionId, "unresponsive"],
    [podHost, sessionId, "unresponsive"],
  ]);
});

test("leaves out a subagent session, which its launch tree shows, and keeps top-level sessions", async () => {
  const { readers } = sources(
    [
      registryRow(boxHost, sessionId, "Lead the release"),
      registryRow(boxHost, slotId, "Review the diff (@reviewer subagent)"),
      registryRow(boxHost, thirdId, "Fix slow subagent session creation"),
      registryRow(podHost, sessionId, "Pod conversation"),
      registryRow(podHost, thirdId, "Probe the node (@general subagent)"),
    ],
    { [podContext]: [sessionPod()] }
  );
  const runtime = await readFleetRuntimeFrom(settings, readers, runSignal);
  expect(runtime.placements.map(({ host, id }) => [host, id])).toEqual([
    [boxHost, sessionId],
    [boxHost, thirdId],
    [podHost, sessionId],
  ]);
  expect(runtime.state).toBe("complete");
});

test("keeps every registered session on the same running pod", async () => {
  const { readers } = sources([registryRow(podHost, sessionId), registryRow(podHost, thirdId)], {
    [podContext]: [sessionPod()],
  });
  const runtime = await readFleetRuntimeFrom(settings, readers, runSignal);
  expect(runtime.placements.map(({ host, id }) => [host, id])).toEqual([
    [podHost, sessionId],
    [podHost, thirdId],
  ]);
});

test("excludes deleting, pending and sidecar-only pods without hiding a running container with an invalid start time", async () => {
  const deleting = sessionPod("deleting");
  const pending = sessionPod("pending");
  const sidecarOnly = sessionPod("sidecar-only");
  const unrelated = sessionPod("unrelated");
  const { readers } = sources(
    [podHost, "deleting", "pending", "sidecar-only", "unrelated"].map((host) =>
      registryRow(host, sessionId, "")
    ),
    {
      [podContext]: [
        sessionPod(podHost, "invalid"),
        {
          ...deleting,
          metadata: { ...deleting.metadata, deletionTimestamp: "2024-01-01T01:00:00Z" },
        },
        { ...pending, status: { ...pending.status, phase: "Pending" } },
        {
          ...sidecarOnly,
          status: {
            ...sidecarOnly.status,
            containerStatuses: [sidecarOnly.status.containerStatuses[0]],
          },
        },
        {
          ...unrelated,
          metadata: { name: "unrelated", labels: { "app.kubernetes.io/name": "broker" } },
        },
      ],
    }
  );
  const runtime = await readFleetRuntimeFrom(settings, readers, runSignal);
  expect(runtime.placements).toHaveLength(1);
  expect(runtime.placements[0]).toMatchObject({ host: podHost, startedAt: null, title: null });
});

test("retains healthy rows and identifies the failed and partial source populations", async () => {
  const { readers } = sources(
    [registryRow(boxHost, sessionId), registryRow(podHost, sessionId), registryRow(boxHost, " ")],
    { [podContext]: [sessionPod(), null], [otherContext]: new Error("denied") }
  );
  const runtime = await readFleetRuntimeFrom(
    { ...settings, podContexts: [podContext, otherContext] },
    readers,
    runSignal
  );
  expect(runtime.placements).toHaveLength(2);
  expect(runtime.state).toBe("partial");
  expect(runtime.coverage.map(({ host, state }) => [host, state])).toEqual([
    [boxHost, "partial"],
    [null, "partial"],
    [null, "unknown"],
  ]);
  expect(runtime.coverage[2]?.detail).toContain(otherContext);
  expect(runtime.coverage[2]?.through).toBeNull();
});

test("gives each pod context its own coverage key", async () => {
  const { readers } = sources([registryRow(boxHost, sessionId)], {
    [podContext]: [sessionPod()],
    [otherContext]: [],
  });
  const runtime = await readFleetRuntimeFrom(
    { ...settings, podContexts: [podContext, otherContext] },
    readers,
    runSignal
  );
  const keys = runtime.coverage.map(({ source, host }) => JSON.stringify([source, host]));
  expect(keys).toHaveLength(3);
  expect(new Set(keys).size).toBe(keys.length);
});

test("a failed registry read with no pod list read leaves the roster state unknown", async () => {
  for (const [podContexts, pods] of [
    [[], {}],
    [[podContext], { [podContext]: new Error("forbidden") }],
  ] as const) {
    const { readers } = sources(new Error("registry unavailable"), pods);
    const runtime = await readFleetRuntimeFrom(
      { ...settings, podContexts: [...podContexts] },
      readers,
      runSignal
    );
    expect(runtime.placements).toEqual([]);
    expect(runtime.state).toBe("unknown");
    expect(runtime.coverage.every(({ state }) => state === "unknown")).toBe(true);
  }
});

test("a failed registry read beside a read pod list is partial and claims no pod has no session", async () => {
  const { readers } = sources(new Error("registry unavailable"), {
    [podContext]: [sessionPod()],
    empty: [],
    invalid: "not JSON",
  });
  const runtime = await readFleetRuntimeFrom(
    { ...settings, podContexts: [podContext, "empty", "invalid"] },
    readers,
    runSignal
  );
  expect(runtime.placements).toEqual([]);
  expect(runtime.state).toBe("partial");
  expect(runtime.coverage.map(({ state }) => state)).toEqual([
    "unknown",
    "unknown",
    "complete",
    "unknown",
  ]);
});

test("reports a timed-out registry apart from a registry that could not be read", async () => {
  const timedOut = await readFleetRuntimeFrom(
    settings,
    sources(new DOMException("Timed out", "TimeoutError"), { [podContext]: [] }).readers,
    runSignal
  );
  const failed = await readFleetRuntimeFrom(
    settings,
    sources(new Error("refused"), { [podContext]: [] }).readers,
    runSignal
  );
  expect(timedOut.coverage[0]?.state).toBe("unknown");
  expect(failed.coverage[0]?.state).toBe("unknown");
  expect(timedOut.coverage[0]?.detail).not.toBe(failed.coverage[0]?.detail);
});

test("reports unconfigured pod contexts as an unread population without treating kubectl's current context as the fleet", async () => {
  const { kubectl, readers } = sources([registryRow(boxHost, sessionId)], {});
  const runtime = await readFleetRuntimeFrom({ ...settings, podContexts: [] }, readers, runSignal);
  expect(kubectl).toEqual([]);
  expect(runtime.placements.map(({ host }) => host)).toEqual([boxHost]);
  expect(runtime.coverage.map(({ state }) => state)).toEqual(["complete", "unknown"]);
  expect(runtime.state).toBe("partial");
});

test("propagates cancellation rather than publishing a roster with failed sources", async () => {
  const abort = new AbortController();
  const reason = new Error("refresh superseded");
  const result = readFleetRuntimeFrom(
    settings,
    {
      registry: async (signal) => {
        abort.abort(reason);
        signal.throwIfAborted();
        return [];
      },
      command: async () => "[]",
    },
    abort.signal
  );
  await expect(result).rejects.toBe(reason);
});

test("reads the Envoy listener's sessions, unresponsive ones included, with the configured bearer", async () => {
  const home = mkdtempSync(join(tmpdir(), "fleet-registry-"));
  try {
    const requests: Request[] = [];
    const row = {
      session_id: sessionId,
      state: "unresponsive",
      machine_id: "fixture-listener",
      host: boxHost,
      dir: "/work",
      port: 0,
      title: "Waiting on a build",
      capabilities: [],
      self_subscribed: false,
      topics: [],
      roles: [],
      updated_at: 1704067300000,
      last_seen: 1704067300000,
      delivery: "consumer",
    };
    const rows = await readEnvoyRegistry(
      { HOME: home, ENVOY_URL: "http://listener.test", ENVOY_TOKEN: "fixture-listener-bearer" },
      async (input, init) => {
        requests.push(new Request(input, init));
        return Response.json([row]);
      },
      runSignal
    );
    expect(rows).toEqual([
      expect.objectContaining({ session_id: sessionId, state: "unresponsive" }),
    ]);
    expect(requests.map(({ method, url }) => [method, url])).toEqual([
      ["GET", "http://listener.test/v1/sessions?include=unresponsive"],
    ]);
    expect(requests[0]?.headers.get("authorization")).toBe("Bearer fixture-listener-bearer");
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});

test("refuses to read the registry when no Envoy listener is configured", async () => {
  const home = mkdtempSync(join(tmpdir(), "fleet-registry-"));
  try {
    let fetched = false;
    const read = readEnvoyRegistry(
      { HOME: home },
      async () => {
        fetched = true;
        return Response.json([]);
      },
      runSignal
    );
    await expect(read).rejects.toThrow();
    expect(fetched).toBe(false);
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});
