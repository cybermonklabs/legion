// A fake of the GCS JSON API's object methods for the publish, retention and pod-step tests: every generation of an
// object name is kept (a read names one, or gets the live one), ifGenerationMatch, CRC32C in x-goog-hash, object listing
// with versions, a fake clock for timeCreated, the bucket lifecycle rules applied as the clock moves, per-bucket write
// and read faults, and a barrier that holds uploads until a set number have arrived. As in a versioned GCS bucket, each
// write makes its version the live one, and deleting the live version leaves no live object: the older versions stay
// noncurrent, seen only by reads and listings that ask for versions.
import http from "node:http";
import { crc32c, crc32cBase64 } from "../lib/crc32c.mjs";

const DAY_MS = 86_400_000;

export function fakeGcs({ start = Date.parse("2027-01-01T00:00:00Z") } = {}) {
  const buckets = new Map(); // bucket -> Map(name -> [version...]), oldest first
  const lives = new Map(); // bucket -> Map(name -> the live version's generation); no entry: no live version
  let nowMs = start;
  let lastGeneration = 0;
  const state = {
    requests: [],
    token: "tok-1",
    beforeUpload: null, // async (bucket, name) => void, runs before the precondition is read
    noHash: false,
    corruptMedia: false,
    // A proxy or a client library can drop x-goog-generation from a media answer; noGeneration leaves it out.
    noGeneration: false,
    beforeMedia: null, // async (bucket, name, generation) => void, runs before a media answer
    writeFaults: new Map(), // bucket -> HTTP status for every upload and delete
    readFaults: new Map(), // bucket -> HTTP status for every read, stat and list
    barriers: [],
  };
  const clock = {
    now: () => nowMs,
    advance(ms) {
      nowMs += ms;
      return nowMs;
    },
    set(ms) {
      nowMs = ms;
    },
  };
  const versions = (bucket, name) => buckets.get(bucket)?.get(name) ?? [];
  const live = (bucket, name) => {
    const generation = lives.get(bucket)?.get(name);
    return versions(bucket, name).find((v) => v.generation === generation) ?? null;
  };

  // Writes a version as an upload would, with no request: for seeding a bucket.
  function put(bucket, name, data, { timeCreated = nowMs } = {}) {
    lastGeneration = Math.max(lastGeneration + 1, timeCreated * 1000);
    const version = { generation: lastGeneration, data: Buffer.from(data), timeCreated };
    if (!buckets.has(bucket)) buckets.set(bucket, new Map());
    if (!buckets.get(bucket).has(name)) buckets.get(bucket).set(name, []);
    buckets.get(bucket).get(name).push(version);
    if (!lives.has(bucket)) lives.set(bucket, new Map());
    lives.get(bucket).set(name, version.generation);
    return version;
  }

  function drop(bucket, name, generation) {
    const kept = versions(bucket, name).filter((v) => v.generation !== generation);
    if (kept.length) buckets.get(bucket).set(name, kept);
    else buckets.get(bucket)?.delete(name);
    if (lives.get(bucket)?.get(name) === generation) lives.get(bucket).delete(name);
  }

  // Applies GCS lifecycle rules ({rule: [{action: {type: "Delete"}, condition: {age, matchesPrefix}}]}) at the
  // clock's time, to live and older versions alike. A condition this fake does not know is an error, not a match.
  function applyLifecycle(config) {
    const deleted = [];
    for (const rule of config.rule ?? []) {
      if (rule.action?.type !== "Delete") throw new Error(`lifecycle action ${rule.action?.type}`);
      const unknown = Object.keys(rule.condition ?? {}).filter(
        (k) => !["age", "matchesPrefix", "matchesSuffix"].includes(k)
      );
      if (unknown.length) throw new Error(`lifecycle conditions ${unknown.join(",")}`);
      const { age, matchesPrefix, matchesSuffix } = rule.condition ?? {};
      for (const [bucket, names] of buckets)
        for (const [name, list] of [...names])
          for (const version of [...list]) {
            if (age !== undefined && nowMs - version.timeCreated < age * DAY_MS) continue;
            if (matchesPrefix && !matchesPrefix.some((p) => name.startsWith(p))) continue;
            if (matchesSuffix && !matchesSuffix.some((s) => name.endsWith(s))) continue;
            drop(bucket, name, version.generation);
            deleted.push({ bucket, name, generation: version.generation });
          }
    }
    return deleted;
  }

  // Holds each upload whose object name matches until `count` such uploads have arrived, then lets them all go.
  function barrier(match, count) {
    const waiting = [];
    state.barriers.push({ match, count, waiting });
  }

  const meta = (bucket, name, v) => ({
    bucket,
    name,
    generation: String(v.generation),
    size: String(v.data.length),
    crc32c: crc32cBase64(crc32c(v.data)),
    timeCreated: new Date(v.timeCreated).toISOString(),
  });
  const json = (res, status, body) =>
    res.writeHead(status, { "content-type": "application/json" }).end(JSON.stringify(body));

  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://x");
    state.requests.push(`${req.method} ${url.pathname}${url.search}`);
    if (req.headers.authorization !== `Bearer ${state.token}`) return res.writeHead(401).end();
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const body = Buffer.concat(chunks);
    const upload =
      req.method === "POST" ? url.pathname.match(/^\/upload\/storage\/v1\/b\/([^/]+)\/o$/) : null;
    const listing =
      req.method === "GET" ? url.pathname.match(/^\/storage\/v1\/b\/([^/]+)\/o$/) : null;
    const object = url.pathname.match(/^\/storage\/v1\/b\/([^/]+)\/o\/(.+)$/);
    const bucket = decodeURIComponent((upload ?? listing ?? object)?.[1] ?? "");
    const writing = upload || (object && req.method === "DELETE");
    const fault = (writing ? state.writeFaults : state.readFaults).get(bucket);
    if (fault) return json(res, fault, { error: { code: fault } });
    if (upload) {
      const name = url.searchParams.get("name");
      for (const b of state.barriers)
        if (b.match(bucket, name) && b.waiting.length < b.count) {
          const gate = Promise.withResolvers();
          b.waiting.push(gate);
          if (b.waiting.length === b.count) for (const g of b.waiting) g.resolve();
          await gate.promise;
        }
      if (state.beforeUpload) await state.beforeUpload(bucket, name);
      const want = url.searchParams.get("ifGenerationMatch");
      const current = live(bucket, name);
      if (want !== null && String(current ? current.generation : 0) !== want)
        return json(res, 412, { error: { code: 412 } });
      return json(res, 200, meta(bucket, name, put(bucket, name, body)));
    }
    if (listing) {
      const prefix = url.searchParams.get("prefix") ?? "";
      const all = url.searchParams.get("versions") === "true";
      const items = [];
      for (const [name, list] of [...(buckets.get(bucket) ?? [])].sort(([a], [b]) =>
        a < b ? -1 : 1
      ))
        if (name.startsWith(prefix))
          for (const v of all ? list : [live(bucket, name)].filter(Boolean))
            items.push(meta(bucket, name, v));
      const page = Number(url.searchParams.get("maxResults") || 1000);
      const from = Number(url.searchParams.get("pageToken") || 0);
      const out = { kind: "storage#objects", items: items.slice(from, from + page) };
      if (from + page < items.length) out.nextPageToken = String(from + page);
      return json(res, 200, out);
    }
    if (object) {
      const name = decodeURIComponent(object[2]);
      const generation = url.searchParams.get("generation");
      const version = generation
        ? versions(bucket, name).find((v) => String(v.generation) === generation)
        : live(bucket, name);
      if (!version) return res.writeHead(404).end();
      if (req.method === "DELETE") {
        drop(bucket, name, version.generation);
        return res.writeHead(204).end();
      }
      if (url.searchParams.get("alt") === "media") {
        // GCS names the stored object's CRC32C in x-goog-hash; corruptMedia sends other bytes under it, noHash none.
        // beforeMedia runs before the answer (another writer can land there).
        if (state.beforeMedia) await state.beforeMedia(bucket, name, generation);
        const headers = state.noGeneration
          ? {}
          : { "x-goog-generation": String(version.generation) };
        if (!state.noHash)
          headers["x-goog-hash"] =
            `crc32c=${crc32cBase64(crc32c(version.data))},md5=AAAAAAAAAAAAAAAAAAAAAA==`;
        const data = Buffer.from(version.data);
        if (state.corruptMedia && data.length > 0) data[0] ^= 0x01;
        return res.writeHead(200, headers).end(data);
      }
      return json(res, 200, meta(bucket, name, version));
    }
    res.writeHead(400).end();
  });

  return {
    server,
    state,
    buckets,
    clock,
    versions,
    live,
    put,
    drop,
    applyLifecycle,
    barrier,
    failWrites: (bucket, status = 503) =>
      status ? state.writeFaults.set(bucket, status) : state.writeFaults.delete(bucket),
    failReads: (bucket, status = 503) =>
      status ? state.readFaults.set(bucket, status) : state.readFaults.delete(bucket),
    // Starts the server on a free port of 127.0.0.1 and returns its endpoint for createGcsBackend / CODEGRAPH_BASES_GCS_ENDPOINT.
    async listen() {
      await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
      return `http://127.0.0.1:${server.address().port}`;
    },
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}
