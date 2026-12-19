/** What `carry-timing.ts` reads of the pod a timing Job runs in, beside what the Job states: the
 *  machine type a GKE node's name holds, the CPU limit the pod's cgroup enforces, the machine type
 *  the metadata server names, and the machine types whose node shares its cores. */
import http from "node:http";

/** The machine types whose node shares its cores with other machines, on which no run times. */
export const SHARED_CORE_TYPES: readonly string[] = [
  "e2-micro",
  "e2-small",
  "e2-medium",
  "f1-micro",
  "g1-small",
];

/** The machine type a GKE node's name holds, as far as the name keeps it: GKE names a node of a
 *  node pool it made itself `gk3-<cluster>-nap-<machine type>-<hash>-<suffix>`, the machine type
 *  cut to fit, so the name keeps its family and as much of its series as fits (`c2d-highcp` of a
 *  c2d-highcpu-112, `c2d-highcpu` of a c2d-highcpu-56, `e2-standard` of every e2-standard) and
 *  seldom its size. Undefined for any other name. */
export function nodeType(node: string): string | undefined {
  return /-nap-([a-z][a-z0-9]*-[a-z]+)-/.exec(node)?.[1];
}

/** The CPU limit the pod's cgroup enforces, in millicores: from cgroup v2's `cpu.max`, else from
 *  cgroup v1's `cpu.cfs_quota_us` over `cpu.cfs_period_us`. Null where the cgroup sets none (a
 *  quota of `max` or -1); undefined where neither can be read or a figure is no positive number.
 *  `read` answers a file's text, or undefined where it cannot read the file. */
export function cgroupCpuLimit(
  read: (path: string) => string | undefined
): number | null | undefined {
  const limit = (quota: string | undefined, period: string | undefined) => {
    if (quota === "max" || quota === "-1") return null;
    const millicores = (Number(quota) * 1_000) / Number(period);
    return Number.isFinite(millicores) && millicores > 0 ? millicores : undefined;
  };
  const v2 = read("/sys/fs/cgroup/cpu.max");
  if (v2 !== undefined) {
    const [quota, period] = v2.trim().split(/\s+/);
    return limit(quota, period);
  }
  return limit(
    read("/sys/fs/cgroup/cpu/cpu.cfs_quota_us")?.trim(),
    read("/sys/fs/cgroup/cpu/cpu.cfs_period_us")?.trim()
  );
}

/** Where the metadata server answers this instance's machine type, as
 *  `projects/<number>/machineTypes/<type>`, to a request that carries `Metadata-Flavor: Google`. */
const METADATA_MACHINE_TYPE = "http://169.254.169.254/computeMetadata/v1/instance/machine-type";

/** How long a request of `getDirect` may take, from its start to the last byte of its answer. */
export const DIRECT_BOUND_MS = 2_000;

/** A GET of `url` with `headers`, straight to its host: Bun's fetch sends a request through the
 *  proxy `HTTP_PROXY` or `http_proxy` names, loopback and link-local hosts included, where
 *  node:http with no agent takes no proxy from the environment, so no proxy can answer for the
 *  metadata server. It answers the status and the body, and rejects where the whole answer has
 *  not come within `DIRECT_BOUND_MS` of the request, whatever the socket does meanwhile: an idle
 *  timeout never ends a server that trickles its answer, and Bun's does not end a connection to
 *  an address that drops packets. */
export function getDirect(
  url: string,
  headers: Readonly<Record<string, string>>
): Promise<{ readonly status: number; readonly body: string }> {
  const { promise, reject, resolve } = Promise.withResolvers<{ status: number; body: string }>();
  const request = http.get(url, { agent: false, headers }, (response) => {
    let body = "";
    response.setEncoding("utf8");
    response.on("data", (chunk: string) => {
      body += chunk;
    });
    response.on("end", () => resolve({ body, status: response.statusCode ?? 0 }));
    response.on("error", reject);
  });
  request.on("error", reject);
  const bound = setTimeout(() => {
    reject(new Error(`no whole answer from ${url} within ${DIRECT_BOUND_MS} ms`));
    request.destroy();
  }, DIRECT_BOUND_MS);
  return promise.finally(() => clearTimeout(bound));
}

/** The machine type the metadata server names for this instance, or undefined where it names
 *  none within `DIRECT_BOUND_MS`: no server, a refusal such as a 404, or an answer of another
 *  shape. `get` is the request, `getDirect` but in a row. */
export async function metadataMachineType(
  get: typeof getDirect = getDirect
): Promise<string | undefined> {
  try {
    const { body, status } = await get(METADATA_MACHINE_TYPE, { "Metadata-Flavor": "Google" });
    if (status < 200 || status > 299) return undefined;
    return /\/machineTypes\/([a-z0-9-]+)$/.exec(body.trim())?.[1];
  } catch {
    return undefined;
  }
}
