import { hostname, userInfo } from "node:os";
import { z } from "zod";
import type { FleetPlacement } from "../../shared/fleet";

const registry = z.array(
  z.object({ session_id: z.string(), host: z.string(), state: z.string(), title: z.string() })
);
const container = z.object({
  name: z.string(),
  state: z.object({ running: z.object({ startedAt: z.string() }).optional() }),
});
const podList = z.object({
  items: z.array(
    z.object({
      metadata: z.object({
        name: z.string(),
        labels: z.record(z.string(), z.string()).optional(),
        deletionTimestamp: z.string().optional(),
      }),
      spec: z.object({
        nodeName: z.string().optional(),
        containers: z.array(
          z.object({
            name: z.string(),
            resources: z
              .object({ requests: z.object({ cpu: z.string(), memory: z.string() }).optional() })
              .optional(),
          })
        ),
      }),
      status: z.object({
        phase: z.string().optional(),
        containerStatuses: z.array(container).optional(),
      }),
    })
  ),
});

export async function readCommand(args: string[], signal: AbortSignal) {
  const child = Bun.spawn(args, {
    stdout: "pipe",
    stderr: "ignore",
    signal: AbortSignal.any([signal, AbortSignal.timeout(12_000)]),
  });
  const [output, code] = await Promise.all([new Response(child.stdout).text(), child.exited]);
  if (code !== 0) throw new Error("Fleet source did not complete.");
  return output;
}

const csv = (value: string | undefined, fallback: string[]) =>
  value
    ? value
        .split(",")
        .map((value) => value.trim())
        .filter(Boolean)
    : fallback;

export async function readRoster(cutoff: number | null, signal: AbortSignal) {
  const boxHosts = new Set(csv(process.env.ACTIVITY_FLEET_BOX_HOSTS, [hostname()]));
  const owners = new Set(
    csv(process.env.ACTIVITY_FLEET_POD_OWNERS, [userInfo().username, ...boxHosts, "superfans"])
  );
  const contexts = csv(process.env.ACTIVITY_FLEET_POD_CONTEXTS, [""]);
  const coverage: string[] = [];
  const [registryResult, ...podResults] = await Promise.allSettled([
    readCommand(["envoy", "ps", "--json"], signal).then((output) =>
      registry.parse(JSON.parse(output))
    ),
    ...contexts.map((context) =>
      readCommand(
        [
          "kubectl",
          ...(context ? ["--context", context] : []),
          "get",
          "pods",
          "-n",
          process.env.ACTIVITY_FLEET_POD_NAMESPACE ?? "agent-sessions",
          "--request-timeout=8s",
          "-o",
          "json",
        ],
        signal
      ).then((output) => podList.parse(JSON.parse(output)))
    ),
  ]);
  const live =
    registryResult.status === "fulfilled"
      ? registryResult.value.filter((row) => row.state === "live")
      : [];
  if (cutoff !== null)
    coverage.push(
      "Past box sessions and pods since removed: not recorded. Only pods whose current container was already running are shown."
    );
  else if (registryResult.status !== "fulfilled")
    coverage.push("Box session roster: not recorded in this read.");

  const placements = new Map<string, FleetPlacement>();
  if (cutoff === null) {
    for (const row of live) {
      if (!boxHosts.has(row.host)) continue;
      placements.set(row.session_id, {
        id: row.session_id,
        title: row.title,
        host: row.host,
        kind: "box",
      });
    }
  }
  const liveOnPod = new Map<string, typeof live>();
  for (const row of live) {
    const rows = liveOnPod.get(row.host);
    if (rows) rows.push(row);
    else liveOnPod.set(row.host, [row]);
  }
  let missingPodIdentity = false;
  const podStarts = new Map<string, number>();
  for (const source of podResults) {
    if (source.status !== "fulfilled") continue;
    for (const pod of source.value.items) {
      const { name, labels, deletionTimestamp } = pod.metadata;
      const owner = labels?.["agent-session/owner"] ?? "";
      if (!owners.has(owner) && !owner.startsWith("agent-session-")) continue;
      const startedAt = pod.status.containerStatuses?.find((status) => status.name === "session")
        ?.state.running?.startedAt;
      if (pod.status.phase !== "Running" || deletionTimestamp || !startedAt) continue;
      if (cutoff !== null && Date.parse(startedAt) > cutoff) continue;
      const reservation = pod.spec.containers.find((container) => container.name === "session")
        ?.resources?.requests;
      const podSession = labels?.["agent-session/session"];
      const entries = cutoff === null ? liveOnPod.get(name) : undefined;
      const id =
        podSession && /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i.test(podSession)
          ? podSession
          : undefined;
      const identities = entries?.length ? entries : id ? [{ session_id: id, title: "" }] : [];
      if (!identities.length) missingPodIdentity = true;
      for (const row of identities) {
        podStarts.set(row.session_id, Date.parse(startedAt));
        placements.set(row.session_id, {
          id: row.session_id,
          title: row.title,
          host: name,
          kind: "pod",
          node: pod.spec.nodeName,
          fan: owner === "superfans",
          reservation,
        });
      }
    }
  }
  if (podResults.some((source) => source.status !== "fulfilled"))
    coverage.push("Some pod rosters could not be read. This count is incomplete.");
  if (missingPodIdentity)
    coverage.push(
      "Some running pods have no session identity recorded for this moment and are not counted."
    );
  if (placements.size === 0)
    coverage.push("No running session could be confirmed in the sources read.");
  return { roster: [...placements.values()], coverage, podStarts };
}
