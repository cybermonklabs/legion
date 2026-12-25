import { hostname } from "node:os";
import { z } from "zod";
import type { Coverage } from "../../../shared/contract";

export interface FleetPlacement {
  host: string;
  id: string;
  title: string | null;
  kind: "box" | "pod";
  startedAt: number | null;
  node: string | null;
  cpu: string | null;
  memory: string | null;
}

export interface FleetRuntime {
  placements: FleetPlacement[];
  coverage: Coverage[];
  observedAt: number;
}

interface FleetRuntimeSettings {
  boxHosts: string[];
  podContexts: string[];
  podNamespace: string;
}

type ReadCommand = (argv: string[], signal: AbortSignal) => Promise<string>;

const nonblank = z.string().regex(/\S/);
const rowsSchema = z.array(z.unknown());
const registryHost = z.object({ host: nonblank });
const registration = registryHost.extend({
  session_id: nonblank,
  title: z.string(),
  state: z.enum(["live", "unresponsive", "gone"]),
});
const podList = z.object({ kind: z.literal("List"), items: rowsSchema });
const requests = z.object({ cpu: nonblank.optional(), memory: nonblank.optional() });
const pod = z.object({
  metadata: z.object({
    name: nonblank,
    labels: z.object({ "agent-session/type": nonblank.optional() }).optional(),
    deletionTimestamp: nonblank.nullish(),
  }),
  spec: z.object({
    nodeName: nonblank.optional(),
    containers: z.array(
      z.object({
        name: nonblank,
        resources: z.object({ requests: requests.optional() }).optional(),
      })
    ),
  }),
  status: z.object({
    phase: z.enum(["Pending", "Running", "Succeeded", "Failed", "Unknown"]),
    containerStatuses: z
      .array(
        z.object({
          name: nonblank,
          state: z.object({ running: z.object({ startedAt: z.unknown() }).optional() }),
        })
      )
      .optional(),
  }),
});
const containerStart = z.iso.datetime();

const readCommand: ReadCommand = async (argv, signal) => {
  const timeoutMs = argv[0] === "envoy" ? 30_000 : 12_000;
  const commandSignal = AbortSignal.any([signal, AbortSignal.timeout(timeoutMs)]);
  const child = Bun.spawn(argv, {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "ignore",
    signal: commandSignal,
  });
  const [output, code] = await Promise.all([new Response(child.stdout).text(), child.exited]);
  commandSignal.throwIfAborted();
  if (code !== 0) throw new Error("Fleet source did not complete.");
  return output;
};

function csv(value: string | undefined): string[] {
  return [
    ...new Set(
      value
        ?.split(",")
        .map((item) => item.trim())
        .filter(Boolean)
    ),
  ];
}

export function readFleetRuntime(signal: AbortSignal): Promise<FleetRuntime> {
  const boxHosts = csv(process.env.ACTIVITY_FLEET_BOX_HOSTS);
  return readFleetRuntimeFrom(
    {
      boxHosts: boxHosts.length ? boxHosts : [hostname()],
      podContexts: csv(process.env.ACTIVITY_FLEET_POD_CONTEXTS),
      podNamespace: process.env.ACTIVITY_FLEET_POD_NAMESPACE?.trim() || "agent-sessions",
    },
    readCommand,
    signal
  );
}

export async function readFleetRuntimeFrom(
  { boxHosts, podContexts, podNamespace }: FleetRuntimeSettings,
  run: ReadCommand,
  signal: AbortSignal
): Promise<FleetRuntime> {
  signal.throwIfAborted();
  async function sample<T>(argv: string[], schema: z.ZodType<T>) {
    const output = schema.parse(JSON.parse(await run(argv, signal)));
    return { output, at: Date.now() };
  }

  const [registry, ...clusters] = await Promise.allSettled([
    sample(["envoy", "ps", "--json"], rowsSchema),
    ...podContexts.map((context) =>
      sample(
        [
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
        ],
        podList
      )
    ),
  ] as const);
  signal.throwIfAborted();

  const live = new Map<string, Map<string, string | null>>();
  const unreadableHosts = new Set<string | null>();
  if (registry.status === "fulfilled") {
    for (const raw of registry.value.output) {
      const row = registration.safeParse(raw);
      if (!row.success) {
        const candidate = registryHost.safeParse(raw);
        unreadableHosts.add(candidate.success ? candidate.data.host : null);
        continue;
      }
      const { host, session_id: id, state, title } = row.data;
      if (state !== "live") continue;
      let sessions = live.get(host);
      if (!sessions) {
        sessions = new Map();
        live.set(host, sessions);
      }
      sessions.set(id, title.trim() ? title : null);
    }
  }

  const placements = new Map<string, FleetPlacement>();
  const coverage: Coverage[] = [];
  for (const host of boxHosts) {
    const sessions = live.get(host);
    for (const [id, title] of sessions ?? []) {
      placements.set(JSON.stringify([host, id]), {
        host,
        id,
        title,
        kind: "box",
        startedAt: null,
        node: null,
        cpu: null,
        memory: null,
      });
    }
    const incomplete = unreadableHosts.has(null) || unreadableHosts.has(host);
    const state =
      registry.status === "rejected" || (incomplete && !sessions?.size)
        ? "unknown"
        : incomplete
          ? "partial"
          : "complete";
    coverage.push({
      source: "fleet-box-roster",
      host,
      state,
      through:
        state !== "unknown" && registry.status === "fulfilled"
          ? new Date(registry.value.at).toISOString()
          : null,
      detail:
        registry.status === "rejected"
          ? registry.reason instanceof DOMException && registry.reason.name === "TimeoutError"
            ? "Reading the Envoy session registry timed out."
            : "Could not read the Envoy session registry."
          : incomplete
            ? "The Envoy session registry returned unreadable records."
            : null,
    });
  }

  if (!podContexts.length) {
    coverage.push({
      source: "fleet-pod-roster",
      host: null,
      state: "unknown",
      through: null,
      detail: "No Kubernetes contexts are configured for the pod roster.",
    });
  }
  for (const [index, cluster] of clusters.entries()) {
    const population = `Session pods in ${podContexts[index]} / ${podNamespace}`;
    if (cluster.status === "rejected") {
      coverage.push({
        source: "fleet-pod-roster",
        host: null,
        state: "unknown",
        through: null,
        detail:
          cluster.reason instanceof DOMException && cluster.reason.name === "TimeoutError"
            ? `${population}: reading the Kubernetes pod list timed out.`
            : `${population}: could not read the Kubernetes pod list.`,
      });
      continue;
    }

    let included = 0;
    let missing = 0;
    for (const raw of cluster.value.output.items) {
      const decoded = pod.safeParse(raw);
      if (!decoded.success) {
        missing++;
        continue;
      }
      const { metadata, spec, status } = decoded.data;
      if (metadata.labels?.["agent-session/type"] !== "session" || metadata.deletionTimestamp)
        continue;
      if (status.phase === "Unknown") missing++;
      if (status.phase !== "Running") continue;
      const running = status.containerStatuses?.find(({ name }) => name === "session")?.state
        .running;
      if (!running) continue;
      const host = metadata.name;
      // The pod's session label names the launch slot, not the live conversation.
      const sessions = live.get(host);
      if (!sessions?.size || unreadableHosts.has(null) || unreadableHosts.has(host)) missing++;
      if (!sessions?.size) continue;
      included++;
      const start = containerStart.safeParse(running.startedAt);
      const startedAt = start.success ? Date.parse(start.data) : null;
      const reservation = spec.containers.find(({ name }) => name === "session")?.resources
        ?.requests;
      for (const [id, title] of sessions) {
        placements.set(JSON.stringify([host, id]), {
          host,
          id,
          title,
          kind: "pod",
          startedAt,
          node: spec.nodeName ?? null,
          cpu: reservation?.cpu ?? null,
          memory: reservation?.memory ?? null,
        });
      }
    }
    const state = missing ? (included ? "partial" : "unknown") : "complete";
    const through =
      included && registry.status === "fulfilled"
        ? Math.min(registry.value.at, cluster.value.at)
        : cluster.value.at;
    coverage.push({
      source: "fleet-pod-roster",
      host: null,
      state,
      through: state === "unknown" ? null : new Date(through).toISOString(),
      detail: missing
        ? `${population}: ${missing} pod records could not be read or linked completely to live sessions.`
        : `${population}.`,
    });
  }

  return { placements: [...placements.values()], coverage, observedAt: Date.now() };
}
