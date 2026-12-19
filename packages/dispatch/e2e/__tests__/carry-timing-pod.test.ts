import { expect, test } from "bun:test";
import { type AddressInfo, createServer, type Socket } from "node:net";
import { fileURLToPath } from "node:url";

import {
  cgroupCpuLimit,
  DIRECT_BOUND_MS,
  getDirect,
  metadataMachineType,
  nodeType,
} from "../tools/carry-timing-pod";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const podModule = fileURLToPath(new URL("../tools/carry-timing-pod.ts", import.meta.url));

test("a node of a node pool GKE made names its machine family and series, and any other name names none", () => {
  // Names in the form GKE gives a node of a pool it made itself, with placeholders for the
  // cluster name and the hash; the c2d-highcpu-112's name GKE cut to `c2d-highcp`.
  expect(nodeType("gk3-example-cluster-nap-e2-standard--nodehash-bdhv")).toBe("e2-standard");
  expect(nodeType("gk3-example-cluster-nap-c2d-highcpu--nodehash-wbzj")).toBe("c2d-highcpu");
  expect(nodeType("gk3-example-cluster-nap-c2d-standard--nodehash-k3mq")).toBe("c2d-standard");
  expect(nodeType("gk3-example-cluster-nap-c2d-highcp-1-nodehash-mcfl")).toBe("c2d-highcp");
  expect(nodeType("gk3-example-cluster-nap-e2-highmem-1-nodehash-vhnr")).toBe("e2-highmem");
  expect(nodeType("gk3-example-cluster-nap-e2-medium-nodehash-p7rt")).toBe("e2-medium");
  expect(nodeType("gk3-example-cluster-nap-nodehash-q2wd")).toBeUndefined();
  expect(nodeType("gke-example-cluster-default-pool-nodehash-x7k2")).toBeUndefined();
  expect(nodeType("")).toBeUndefined();
});

test("the cgroup's CPU limit is cgroup v2's cpu.max where it can be read, else cgroup v1's cfs quota over its period, none where the quota is max or -1, and unread where neither file can be read or holds a positive figure", () => {
  const read = (files: Record<string, string>) => (path: string) => files[path];
  const v2 = "/sys/fs/cgroup/cpu.max";
  const quota = "/sys/fs/cgroup/cpu/cpu.cfs_quota_us";
  const period = "/sys/fs/cgroup/cpu/cpu.cfs_period_us";
  expect(cgroupCpuLimit(read({ [v2]: "800000 100000\n" }))).toBe(8000);
  expect(cgroupCpuLimit(read({ [v2]: "400000 50000\n" }))).toBe(8000);
  expect(cgroupCpuLimit(read({ [v2]: "max 100000\n" }))).toBeNull();
  expect(cgroupCpuLimit(read({ [quota]: "800000\n", [period]: "100000\n" }))).toBe(8000);
  expect(cgroupCpuLimit(read({ [quota]: "400000\n", [period]: "50000\n" }))).toBe(8000);
  expect(cgroupCpuLimit(read({ [quota]: "-1\n", [period]: "100000\n" }))).toBeNull();
  expect(
    cgroupCpuLimit(read({ [v2]: "1600000 100000\n", [quota]: "800000\n", [period]: "100000\n" }))
  ).toBe(16000);
  expect(cgroupCpuLimit(read({ [v2]: "" }))).toBeUndefined();
  expect(cgroupCpuLimit(read({ [quota]: "800000\n" }))).toBeUndefined();
  expect(cgroupCpuLimit(read({}))).toBeUndefined();
});

test("the metadata server's machine type is the last segment of its answer, asked with Metadata-Flavor: Google, and none where it refuses, answers in another shape or cannot be reached", async () => {
  const asked: { url: string; flavor: string | undefined }[] = [];
  const answering =
    (status: number, body: string) =>
    async (url: string, headers: Readonly<Record<string, string>>) => {
      asked.push({ flavor: headers["Metadata-Flavor"], url });
      return { body, status };
    };
  expect(
    await metadataMachineType(answering(200, "projects/1234/machineTypes/e2-standard-32"))
  ).toBe("e2-standard-32");
  expect(asked).toEqual([
    { flavor: "Google", url: "http://169.254.169.254/computeMetadata/v1/instance/machine-type" },
  ]);
  expect(await metadataMachineType(answering(404, "Not Found\n"))).toBeUndefined();
  expect(
    await metadataMachineType(answering(403, "projects/1234/machineTypes/e2-standard-32"))
  ).toBeUndefined();
  expect(await metadataMachineType(answering(200, "<html>e2-standard-32</html>"))).toBeUndefined();
  expect(
    await metadataMachineType(async () => {
      throw new TypeError("fetch failed");
    })
  ).toBeUndefined();
});

/** How `getDirect` ends against a stand-in peer at `peer`: its answer's status, or its
 *  rejection's message, and whether it came within `DIRECT_BOUND_MS` and a second more for a
 *  loaded machine. */
async function directTo(peer: URL) {
  const url = new URL("/computeMetadata/v1/instance/machine-type", peer).href;
  const started = performance.now();
  const outcome = await getDirect(url, { "Metadata-Flavor": "Google" }).then(
    ({ status }) => `answered ${status}`,
    (error: Error) => error.message
  );
  return { outcome, url, withinBound: performance.now() - started < DIRECT_BOUND_MS + 1_000 };
}

/** `directTo` a stand-in server that `fetch` answers for. */
async function directAgainst(fetch: () => Response | Promise<Response>) {
  const server = Bun.serve({ fetch, hostname: "127.0.0.1", port: 0 });
  try {
    return await directTo(server.url);
  } finally {
    await server.stop(true);
  }
}

test("a metadata read ends at its bound where the server trickles its answer, a byte every 250 ms for 10 s, which no idle timeout ends", async () => {
  const { outcome, url, withinBound } = await directAgainst(() => {
    let sent = 0;
    return new Response(
      new ReadableStream({
        async pull(controller) {
          // Real time: the bound is a real timer racing a real socket, which fake timers hold still.
          await Bun.sleep(250);
          controller.enqueue(new TextEncoder().encode("x"));
          sent += 1;
          if (sent === 40) controller.close();
        },
      })
    );
  });
  expect({ outcome, withinBound }).toEqual({
    outcome: `no whole answer from ${url} within ${DIRECT_BOUND_MS} ms`,
    withinBound: true,
  });
});

test("a metadata read ends at its bound where the server takes the request and never answers, which an idle timeout of the same length ends as well", async () => {
  // The row records what the read does; the trickle row is the one an idle timeout fails.
  const { outcome, url, withinBound } = await directAgainst(() => new Promise<Response>(() => {}));
  expect({ outcome, withinBound }).toEqual({
    outcome: `no whole answer from ${url} within ${DIRECT_BOUND_MS} ms`,
    withinBound: true,
  });
});

test("a metadata read ends at its bound where the peer accepts the connection and then neither reads nor writes, as a connection that drops packets after its handshake looks to the client, which an idle timeout of the same length ends as well", async () => {
  const held: Socket[] = [];
  const peer = createServer({ pauseOnConnect: true }, (socket) => {
    held.push(socket);
  });
  const listening = Promise.withResolvers<void>();
  peer.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  try {
    const { port } = peer.address() as AddressInfo;
    const { outcome, url, withinBound } = await directTo(new URL(`http://127.0.0.1:${port}`));
    expect({ bytesRead: held.map((socket) => socket.bytesRead), outcome, withinBound }).toEqual({
      bytesRead: [0],
      outcome: `no whole answer from ${url} within ${DIRECT_BOUND_MS} ms`,
      withinBound: true,
    });
  } finally {
    for (const socket of held) socket.destroy();
    const closed = Promise.withResolvers<void>();
    peer.close(() => closed.resolve());
    await closed.promise;
  }
});

test(
  "the metadata server is asked straight at its address: in a child whose HTTP_PROXY and http_proxy name a stand-in proxy, Bun's fetch of that address reaches the proxy, and the request reaches the stand-in server and never the proxy",
  async () => {
    const proxied: string[] = [];
    const proxy = Bun.serve({
      fetch: (request) => {
        proxied.push(request.url);
        return new Response("projects/1/machineTypes/from-the-proxy-1");
      },
      hostname: "127.0.0.1",
      port: 0,
    });
    const server = Bun.serve({
      fetch: (request) =>
        request.headers.get("Metadata-Flavor") === "Google"
          ? new Response("projects/1/machineTypes/direct-1")
          : new Response("no Metadata-Flavor", { status: 403 }),
      hostname: "127.0.0.1",
      port: 0,
    });
    try {
      const url = `http://127.0.0.1:${server.port}/computeMetadata/v1/instance/machine-type`;
      const script = `import { getDirect } from ${JSON.stringify(podModule)};
const headers = { "Metadata-Flavor": "Google" };
const direct = await getDirect(${JSON.stringify(url)}, headers);
const fetched = await fetch(${JSON.stringify(url)}, { headers });
console.log(JSON.stringify({ direct, fetched: { body: await fetched.text(), status: fetched.status } }));`;
      const proxyUrl = `http://127.0.0.1:${proxy.port}`;
      const { code, stderr, stdout } = await runBounded({
        argv: ["bun", "-e", script],
        bound: "short",
        cwd: dispatchPackage,
        env: {
          HOME: process.env.HOME ?? "",
          HTTP_PROXY: proxyUrl,
          PATH: process.env.PATH ?? "",
          http_proxy: proxyUrl,
        },
        from: import.meta.url,
      });
      expect({ code, proxied, stderr, stdout }).toEqual({
        code: 0,
        proxied: [url],
        stderr: "",
        stdout: `${JSON.stringify({
          direct: { body: "projects/1/machineTypes/direct-1", status: 200 },
          fetched: { body: "projects/1/machineTypes/from-the-proxy-1", status: 200 },
        })}\n`,
      });
    } finally {
      await proxy.stop(true);
      await server.stop(true);
    }
  },
  rowLimit("short")
);
