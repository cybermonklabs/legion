import { expect, test } from "bun:test";
import { coverageSchema } from "../../../shared/contract";
import { readFleetRuntimeFrom } from "./runtime";

const sessionId = "11111111-1111-7111-8111-111111111111";
const slotId = "22222222-2222-7222-8222-222222222222";
const podHost = `agent-session-${slotId}`;
const podContext = "test-cluster-east";
const podNamespace = "fleet-fixture";
const boxHost = "fixture-devbox";
const settings = { boxHosts: [boxHost], podContexts: [podContext], podNamespace };
const runSignal = new AbortController().signal;

function registryRow(host: string, id: string, title = "Review build jobs", state = "live") {
  return {
    host,
    session_id: id,
    state,
    title,
    machine_id: "fixture-listener",
    last_seen: 1704067300000,
  };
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

function recordedCommands(registry: unknown, pods: Record<string, unknown>) {
  return async (argv: string[]) => {
    if (argv[0] === "envoy") {
      expect(argv).toEqual(["envoy", "ps", "--json"]);
      if (registry instanceof Error) throw registry;
      return JSON.stringify(registry);
    }
    const context = argv[2]!;
    expect(argv).toEqual([
      "kubectl",
      "--context",
      context,
      "get",
      "pods",
      "-n",
      podNamespace,
      "--request-timeout=8s",
      "-o",
      "json",
    ]);
    const response = pods[context];
    if (response instanceof Error) throw response;
    if (!Array.isArray(response)) return String(response);
    return JSON.stringify({ kind: "List", items: response });
  };
}

test("uses the exact host and session identity and preserves the session container reservation and start", async () => {
  const commands = recordedCommands(
    [
      registryRow(boxHost, sessionId, "Box conversation"),
      registryRow(podHost, sessionId, "Pod conversation"),
      registryRow(boxHost, slotId, "", "unresponsive"),
      registryRow("other-daemon", slotId, "Outside box scope"),
    ],
    { [podContext]: [sessionPod()] }
  );
  const runtime = await readFleetRuntimeFrom(settings, commands, runSignal);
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
    },
  ]);
  expect(runtime.coverage.map((receipt) => coverageSchema.parse(receipt).state)).toEqual([
    "complete",
    "complete",
  ]);
  for (const receipt of runtime.coverage) {
    expect(Date.parse(receipt.through!)).toBeLessThanOrEqual(runtime.observedAt);
  }
});

test("does not use a launcher label or another host's registration as a pod session ID", async () => {
  const commands = recordedCommands(
    [registryRow(boxHost, slotId), registryRow(podHost, sessionId, "", "unresponsive")],
    { [podContext]: [sessionPod()] }
  );
  const runtime = await readFleetRuntimeFrom(settings, commands, runSignal);
  expect(runtime.placements.map(({ host, id }) => [host, id])).toEqual([[boxHost, slotId]]);
  expect(runtime.coverage.map(({ state }) => state)).toEqual(["complete", "unknown"]);
  expect(runtime.coverage[1]?.detail).toContain(podContext);
});

test("keeps every registered session on the same running pod", async () => {
  const secondId = "33333333-3333-7333-8333-333333333333";
  const commands = recordedCommands(
    [registryRow(podHost, sessionId), registryRow(podHost, secondId)],
    { [podContext]: [sessionPod()] }
  );
  const runtime = await readFleetRuntimeFrom(settings, commands, runSignal);
  expect(runtime.placements.map(({ host, id }) => [host, id])).toEqual([
    [podHost, sessionId],
    [podHost, secondId],
  ]);
});

test("excludes deleting, pending and sidecar-only pods without hiding a running container with an invalid start time", async () => {
  const deleting = sessionPod("deleting");
  const pending = sessionPod("pending");
  const sidecarOnly = sessionPod("sidecar-only");
  const unrelated = sessionPod("unrelated");
  const commands = recordedCommands(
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
  const runtime = await readFleetRuntimeFrom(settings, commands, runSignal);
  expect(runtime.placements).toHaveLength(1);
  expect(runtime.placements[0]).toMatchObject({ host: podHost, startedAt: null, title: null });
});

test("retains healthy rows and identifies the failed and partial source populations", async () => {
  const failed = "test-cluster-west";
  const commands = recordedCommands(
    [
      registryRow(boxHost, sessionId),
      registryRow(podHost, sessionId),
      { host: boxHost, state: "live" },
    ],
    { [podContext]: [sessionPod(), null], [failed]: new Error("denied") }
  );
  const runtime = await readFleetRuntimeFrom(
    { ...settings, podContexts: [podContext, failed] },
    commands,
    runSignal
  );
  expect(runtime.placements).toHaveLength(2);
  expect(runtime.coverage.map(({ host, state }) => [host, state])).toEqual([
    [boxHost, "partial"],
    [null, "partial"],
    [null, "unknown"],
  ]);
  expect(runtime.coverage[2]?.detail).toContain(failed);
  expect(runtime.coverage[2]?.through).toBeNull();
});

test("reports a timed-out registry separately from a failed pod list", async () => {
  const commands = recordedCommands(new DOMException("Timed out", "TimeoutError"), {
    [podContext]: new Error("forbidden"),
  });
  const runtime = await readFleetRuntimeFrom(settings, commands, runSignal);
  expect(runtime.coverage.map(({ state }) => state)).toEqual(["unknown", "unknown"]);
  expect(runtime.coverage[0]?.detail).toContain("timed out");
  expect(runtime.coverage[1]?.detail).toContain("could not read");
});

test("distinguishes unavailable roster reads from a successfully read empty pod list", async () => {
  const commands = recordedCommands(new Error("registry unavailable"), {
    [podContext]: [sessionPod()],
    empty: [],
    invalid: "not JSON",
  });
  const runtime = await readFleetRuntimeFrom(
    { ...settings, podContexts: [podContext, "empty", "invalid"] },
    commands,
    runSignal
  );
  expect(runtime.placements).toEqual([]);
  expect(runtime.coverage.map(({ state }) => state)).toEqual([
    "unknown",
    "unknown",
    "complete",
    "unknown",
  ]);
});

test("reports unconfigured pod contexts without treating kubectl's current context as the fleet", async () => {
  const commands = recordedCommands([registryRow(boxHost, sessionId)], {});
  const tools: string[] = [];
  const runtime = await readFleetRuntimeFrom(
    { ...settings, podContexts: [] },
    (argv) => {
      tools.push(argv[0]!);
      return commands(argv);
    },
    runSignal
  );
  expect(tools).toEqual(["envoy"]);
  expect(runtime.placements.map(({ host }) => host)).toEqual([boxHost]);
  expect(runtime.coverage.map(({ state }) => state)).toEqual(["complete", "unknown"]);
});

test("propagates cancellation rather than publishing a roster with failed sources", async () => {
  const abort = new AbortController();
  const reason = new Error("refresh superseded");
  const result = readFleetRuntimeFrom(
    settings,
    async (_argv, signal) => {
      abort.abort(reason);
      signal.throwIfAborted();
      return "[]";
    },
    abort.signal
  );
  await expect(result).rejects.toBe(reason);
});
