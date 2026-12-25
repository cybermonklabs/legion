import { hostname } from "node:os";
import type { EnvoyEnvironment } from "@legion/envoy-client/envoy-settings";
import { sessionConfigFile, sessionEnvoySettings } from "@legion/envoy-client/session-settings";
import {
  createEnvoyClient,
  type EnvoyFetch,
  type SessionInfo,
} from "@legion/envoy-client/transport";
import { z } from "zod";
import type { Coverage } from "../../../shared/contract";

type Registered = "live" | "unresponsive";

export interface FleetPlacement {
  host: string;
  id: string;
  title: string | null;
  kind: "box" | "pod";
  startedAt: number | null;
  node: string | null;
  cpu: string | null;
  memory: string | null;
  /** `none`: a running session pod on which no top-level session is registered. */
  registration: Registered | "none";
}

export interface FleetRuntime {
  placements: FleetPlacement[];
  coverage: Coverage[];
  observedAt: number;
  /** `partial`: some population other than the session registry was not read whole. */
  state: "complete" | "partial";
}

interface FleetRuntimeSettings {
  boxHosts: string[];
  podContexts: string[];
  podNamespace: string;
}

type Registration = Pick<SessionInfo, "host" | "session_id" | "state" | "title">;

interface FleetReaders {
  registry: (signal: AbortSignal) => Promise<readonly Registration[]>;
  command: (argv: string[], signal: AbortSignal) => Promise<string>;
}

// The roster lists top-level sessions; a subagent session is left out because its launch tree
// shows it. The listener's session record has no field that marks a subagent, so the rule is a
// title: one that ends `(@<agent> subagent)` marks a subagent session.
const subagentTitle = /\(@[^)]+ subagent\)$/;

const rowsSchema = z.array(z.unknown());
const nonblank = z.string().regex(/\S/);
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

const readCommand: FleetReaders["command"] = async (argv, signal) => {
  const commandSignal = AbortSignal.any([signal, AbortSignal.timeout(12_000)]);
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

/**
 * Reads the listener's live and unresponsive sessions, with the Envoy settings that a Legion
 * command resolves.
 */
export async function readEnvoyRegistry(
  env: EnvoyEnvironment,
  fetchImpl: EnvoyFetch,
  signal: AbortSignal
): Promise<readonly SessionInfo[]> {
  signal.throwIfAborted();
  const envoy = await sessionEnvoySettings(sessionConfigFile("command", env), env, {
    cwd: process.cwd(),
    nats: false,
  });
  if (!envoy.enabled) throw new Error(`Envoy is off: ${envoy.error ?? envoy.notice}`);
  const deadline = AbortSignal.any([signal, AbortSignal.timeout(30_000)]);
  const client = createEnvoyClient({
    baseUrl: envoy.url,
    credential: envoy.credential,
    timeoutMs: 15_000,
    fetch: (input, init) =>
      fetchImpl(input, {
        ...init,
        signal: init?.signal ? AbortSignal.any([init.signal, deadline]) : deadline,
      }),
  });
  try {
    return await client.listSessions({ include: "unresponsive" });
  } catch (error) {
    deadline.throwIfAborted();
    throw error;
  }
}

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
    {
      registry: (readSignal) => readEnvoyRegistry(process.env, fetch, readSignal),
      command: readCommand,
    },
    signal
  );
}

export async function readFleetRuntimeFrom(
  { boxHosts, podContexts, podNamespace }: FleetRuntimeSettings,
  { registry: readRegistry, command }: FleetReaders,
  signal: AbortSignal
): Promise<FleetRuntime> {
  signal.throwIfAborted();
  async function timed<T>(read: () => Promise<T>) {
    const output = await read();
    return { output, at: Date.now() };
  }

  const [registry, ...clusters] = await Promise.allSettled([
    timed(() => readRegistry(signal)),
    ...podContexts.map((context) =>
      timed(async () =>
        podList.parse(
          JSON.parse(
            await command(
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
              signal
            )
          )
        )
      )
    ),
  ] as const);
  signal.throwIfAborted();
  // Without the registry no session can be named and no pod can be said to hold none. The refresh
  // fails, so the page keeps its last good roster.
  if (registry.status === "rejected")
    throw new Error(
      registry.reason instanceof DOMException && registry.reason.name === "TimeoutError"
        ? "reading the Envoy session registry timed out"
        : "the Envoy session registry could not be read",
      { cause: registry.reason }
    );

  const registered = new Map<string, Map<string, { title: string | null; state: Registered }>>();
  // Hosts with any live registration, subagent sessions included: such a pod is not empty.
  const occupied = new Set<string>();
  const unreadableHosts = new Set<string | null>();
  for (const row of registry.value.output) {
    const host = nonblank.safeParse(row.host);
    if (!host.success || !nonblank.safeParse(row.session_id).success) {
      unreadableHosts.add(host.success ? host.data : null);
      continue;
    }
    if (row.state === "gone") continue;
    occupied.add(host.data);
    if (subagentTitle.test(row.title.trimEnd())) continue;
    let sessions = registered.get(host.data);
    if (!sessions) {
      sessions = new Map();
      registered.set(host.data, sessions);
    }
    sessions.set(row.session_id, {
      title: row.title.trim() ? row.title : null,
      state: row.state,
    });
  }

  const placements = new Map<string, FleetPlacement>();
  const coverage: Coverage[] = [];
  for (const host of boxHosts) {
    const sessions = registered.get(host);
    for (const [id, { title, state }] of sessions ?? []) {
      placements.set(JSON.stringify([host, id]), {
        host,
        id,
        title,
        kind: "box",
        startedAt: null,
        node: null,
        cpu: null,
        memory: null,
        registration: state,
      });
    }
    const incomplete = unreadableHosts.has(null) || unreadableHosts.has(host);
    coverage.push({
      source: "fleet-box-roster",
      host,
      state: incomplete ? "partial" : "complete",
      through: new Date(registry.value.at).toISOString(),
      detail: incomplete ? "The Envoy session registry returned unreadable records." : null,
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
    const context = podContexts[index]!;
    const source = `fleet-pod-roster:${context}`;
    const population = `Session pods in ${context} / ${podNamespace}`;
    if (cluster.status === "rejected") {
      coverage.push({
        source,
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

    let listed = 0;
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
      const unreadable = unreadableHosts.has(null) || unreadableHosts.has(host);
      if (unreadable) missing++;
      listed++;
      const start = containerStart.safeParse(running.startedAt);
      const reservation = spec.containers.find(({ name }) => name === "session")?.resources
        ?.requests;
      const machine = {
        host,
        kind: "pod" as const,
        startedAt: start.success ? Date.parse(start.data) : null,
        node: spec.nodeName ?? null,
        cpu: reservation?.cpu ?? null,
        memory: reservation?.memory ?? null,
      };
      // The pod's session label names the launch slot, not the live conversation.
      const sessions = registered.get(host);
      if (!sessions?.size) {
        // An unreadable record or a subagent session may be this pod's, so it is not called empty.
        // A pod that holds only subagent sessions is running, but its top-level session is not
        // registered, so the population is not complete.
        if (unreadable) continue;
        if (occupied.has(host)) {
          missing++;
          continue;
        }
        placements.set(JSON.stringify([host, host]), {
          ...machine,
          id: host,
          title: null,
          registration: "none",
        });
        continue;
      }
      for (const [id, { title, state }] of sessions) {
        placements.set(JSON.stringify([host, id]), { ...machine, id, title, registration: state });
      }
    }
    const state = missing ? (listed ? "partial" : "unknown") : "complete";
    const through = Math.min(registry.value.at, cluster.value.at);
    coverage.push({
      source,
      host: null,
      state,
      through: state === "unknown" ? null : new Date(through).toISOString(),
      detail: missing
        ? `${population}: ${missing} pod records could not be read or linked completely to registered sessions.`
        : `${population}.`,
    });
  }

  return {
    placements: [...placements.values()],
    coverage,
    observedAt: Date.now(),
    state: coverage.every(({ state }) => state === "complete") ? "complete" : "partial",
  };
}
