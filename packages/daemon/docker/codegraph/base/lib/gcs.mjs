// A GCS JSON API client with no dependency: the token of the pod's service account from the metadata server (else
// gcloud), reads at a named object generation, uploads under ifGenerationMatch with a CRC32C comparison, and the
// region from the metadata server's zone.
import { execFile } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import https from "node:https";
import { setTimeout as sleep } from "node:timers/promises";
import { crc32c, crc32cBase64 } from "./crc32c.mjs";
import { digestBytes, digestFile } from "./digest.mjs";
import { Diagnostic, PreconditionFailed } from "./errors.mjs";

const DEFAULT_ENDPOINT = "https://storage.googleapis.com";
const METADATA_TIMEOUT_MS = 1500;
const TRIES = 5;

function metadataHosts(env) {
  if (env.CODEGRAPH_BASES_METADATA === "off") return [];
  if (env.CODEGRAPH_BASES_METADATA_HOSTS)
    return env.CODEGRAPH_BASES_METADATA_HOSTS.split(",").filter(Boolean);
  return [env.GCE_METADATA_HOST, "metadata.google.internal", "127.0.0.1:8169"].filter(Boolean);
}

function metadataGet(host, pathname) {
  return new Promise((resolve) => {
    const req = http.get(
      {
        host: host.split(":")[0],
        port: Number(host.split(":")[1] || 80),
        path: pathname,
        headers: { "Metadata-Flavor": "Google" },
        timeout: METADATA_TIMEOUT_MS,
      },
      (res) => {
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () =>
          resolve(res.statusCode === 200 ? Buffer.concat(chunks).toString("utf8") : null)
        );
        res.on("error", () => resolve(null));
      }
    );
    req.on("timeout", () => req.destroy());
    req.on("error", () => resolve(null));
  });
}

async function fromMetadata(env, pathname) {
  for (const host of metadataHosts(env)) {
    const body = await metadataGet(host, pathname);
    if (body !== null) return body;
  }
  return null;
}

// The region of the node this pod runs on (us-west1 from projects/N/zones/us-west1-b), or null when unknown.
export async function metadataRegion(env = process.env) {
  const zone = await fromMetadata(env, "/computeMetadata/v1/instance/zone");
  const match = zone?.trim().match(/zones\/([a-z]+-[a-z]+[0-9]+)-[a-z]$/);
  return match ? match[1] : null;
}

// An access token of the pod's default service account from the metadata server, or null.
export async function metadataToken(env = process.env) {
  return (await metadataTokenWithExpiry(env))?.token ?? null;
}

async function metadataTokenWithExpiry(env) {
  const body = await fromMetadata(
    env,
    "/computeMetadata/v1/instance/service-accounts/default/token"
  );
  if (!body) return null;
  try {
    const parsed = JSON.parse(body);
    return parsed.access_token
      ? { token: parsed.access_token, expiresIn: Number(parsed.expires_in) || 300 }
      : null;
  } catch {
    return null;
  }
}

function gcloudToken() {
  return new Promise((resolve) => {
    execFile("gcloud", ["auth", "print-access-token"], { timeout: 30_000 }, (error, stdout) =>
      resolve(error ? null : stdout.trim() || null)
    );
  });
}

// The default token source: CODEGRAPH_BASES_ACCESS_TOKEN (a gate step hands its workflow identity's token to the
// consumer image it runs), else the metadata server, then gcloud, cached until a minute before it expires.
export function defaultTokenSource(env = process.env) {
  let cached = null;
  return async () => {
    if (env.CODEGRAPH_BASES_ACCESS_TOKEN) return env.CODEGRAPH_BASES_ACCESS_TOKEN;
    if (cached && cached.until > Date.now()) return cached.token;
    const meta = await metadataTokenWithExpiry(env);
    if (meta) {
      cached = { token: meta.token, until: Date.now() + Math.max(0, meta.expiresIn - 60) * 1000 };
      return meta.token;
    }
    const token = await gcloudToken();
    if (!token)
      throw new Diagnostic(
        "no GCS credentials: the metadata server gave no token and gcloud auth print-access-token failed"
      );
    cached = { token, until: Date.now() + 5 * 60 * 1000 };
    return token;
  };
}

// A refused request: its message names the object, and what the build prints of it is the method and the status
// alone, since an object name can come from a record (an index entry) rather than from the tool.
class HttpError extends Diagnostic {
  constructor(status, method, what) {
    super(`GCS ${method} ${what}: HTTP ${status}`, `GCS ${method}: HTTP ${status}`);
    this.status = status;
  }
}

function transient(error) {
  return !error.status || error.status === 429 || error.status >= 500;
}

// One HTTP request. body: undefined, a Buffer or { file }; sink: undefined (collect) or a path to stream into; signal:
// an AbortSignal whose abort ends the request (and a signal aborted already sends none).
function request(url, { method = "GET", headers = {}, body, sink, signal }) {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(signal.reason);
      return;
    }
    const u = new URL(url);
    const lib = u.protocol === "http:" ? http : https;
    const req = lib.request(u, { method, headers, signal }, (res) => {
      if (sink && res.statusCode === 200) {
        const hash = crypto.createHash("sha256");
        let crc = 0;
        let size = 0;
        const out = fs.createWriteStream(sink, { mode: 0o600 });
        res.on("data", (chunk) => {
          hash.update(chunk);
          crc = crc32c(chunk, crc);
          size += chunk.length;
        });
        res.on("error", reject);
        out.on("error", reject);
        out.on("finish", () =>
          resolve({
            status: 200,
            headers: res.headers,
            size,
            sha256: hash.digest("hex"),
            crc32c: crc32cBase64(crc),
          })
        );
        res.pipe(out);
        return;
      }
      const chunks = [];
      res.on("data", (c) => chunks.push(c));
      res.on("error", reject);
      res.on("end", () =>
        resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks) })
      );
    });
    req.on("error", reject);
    req.setTimeout(10 * 60 * 1000, () => req.destroy(new Diagnostic(`GCS ${method} timed out`)));
    if (body?.file) {
      const input = fs.createReadStream(body.file);
      input.on("error", (error) => req.destroy(error));
      input.pipe(req);
    } else {
      req.end(body);
    }
  });
}

// The wait before retry attempt + 1; an abort of signal ends it at once.
async function backoff(attempt, signal) {
  await sleep(Math.min(8000, 250 * 2 ** attempt), undefined, { signal });
}

// A generation GCS names (a decimal string or a number): a positive safe integer, or null.
function generationOf(value) {
  const text = typeof value === "number" ? String(value) : value;
  if (typeof text !== "string" || !/^[1-9][0-9]*$/.test(text)) return null;
  const generation = Number(text);
  return Number.isSafeInteger(generation) ? generation : null;
}

export function createGcsBackend({ endpoint, token, env = process.env } = {}) {
  const base = (endpoint || env.CODEGRAPH_BASES_GCS_ENDPOINT || DEFAULT_ENDPOINT).replace(
    /\/$/,
    ""
  );
  const getToken = token || defaultTokenSource(env);
  const objectUrl = (bucket, name, query = {}) => {
    const search = new URLSearchParams(
      Object.entries(query)
        .filter(([, v]) => v !== undefined && v !== null)
        .map(([k, v]) => [k, String(v)])
    );
    const q = search.toString();
    return `${base}/storage/v1/b/${encodeURIComponent(bucket)}/o/${encodeURIComponent(name)}${q ? `?${q}` : ""}`;
  };

  // One request, retried after a transient failure; options.signal's abort ends it, and no retry or wait follows.
  async function call(url, options, what) {
    for (let attempt = 0; ; attempt++) {
      try {
        options.signal?.throwIfAborted();
        const res = await request(url, {
          ...options,
          headers: { ...(options.headers || {}), Authorization: `Bearer ${await getToken()}` },
        });
        if (res.status >= 500 || res.status === 429)
          throw new HttpError(res.status, options.method || "GET", what);
        return res;
      } catch (error) {
        if (options.signal?.aborted || !transient(error) || attempt + 1 >= TRIES || options.once)
          throw error;
        await backoff(attempt, options.signal);
      }
    }
  }

  const describe = (json, what) => {
    const generation = generationOf(json.generation);
    if (generation === null) throw new Error(`GCS named no generation for ${what}`);
    return { generation, size: Number(json.size), crc32c: json.crc32c };
  };

  async function media(bucket, name, generation, signal) {
    const res = await call(
      objectUrl(bucket, name, { alt: "media", generation }),
      { signal },
      `read gs://${bucket}/${name}`
    );
    if (res.status === 404) return null;
    if (res.status !== 200) throw new HttpError(res.status, "GET", `gs://${bucket}/${name}`);
    return res;
  }

  return {
    kind: "gcs",
    async stat(bucket, name, { generation, signal } = {}) {
      generation ??= undefined;
      if (generation !== undefined && generationOf(generation) === null)
        throw new Error(`stat of gs://${bucket}/${name} names generation ${generation}`);
      const res = await call(
        objectUrl(bucket, name, { generation }),
        { signal },
        `stat gs://${bucket}/${name}`
      );
      if (res.status === 404) return null;
      if (res.status !== 200) throw new HttpError(res.status, "GET", `gs://${bucket}/${name}`);
      return describe(JSON.parse(res.body), `gs://${bucket}/${name}`);
    },
    // The object's bytes with the generation they are: at generation when it names one; else the live object, whose
    // generation is x-goog-generation, or, when the media response lacks that header, the generation a metadata
    // read names, with the bytes read again at exactly that generation.
    async read(bucket, name, { generation, signal } = {}) {
      generation ??= undefined;
      if (generation !== undefined && generationOf(generation) === null)
        throw new Error(`read of gs://${bucket}/${name} names generation ${generation}`);
      for (let attempt = 0; ; attempt++) {
        const res = await media(bucket, name, generation, signal);
        if (!res) return null;
        if (generation !== undefined) return { data: res.body, generation: Number(generation) };
        const named = generationOf(res.headers["x-goog-generation"]);
        if (named !== null) return { data: res.body, generation: named };
        const live = await this.stat(bucket, name, { signal });
        if (!live) return null;
        const pinned = await media(bucket, name, live.generation, signal);
        if (pinned) return { data: pinned.body, generation: live.generation };
        // That generation went between the two reads: read the new live one.
        if (attempt + 1 >= TRIES)
          throw new Error(`gs://${bucket}/${name} changed under every pinned read`);
      }
    },
    async download(bucket, name, generation, dest) {
      if (!generation) throw new Error("download names an object generation");
      const res = await call(
        objectUrl(bucket, name, { alt: "media", generation }),
        { sink: dest },
        `download gs://${bucket}/${name}`
      );
      if (res.status !== 200)
        throw new HttpError(res.status, "GET", `gs://${bucket}/${name}#${generation}`);
      // GCS names the stored object's CRC32C in x-goog-hash on every media read; a read without it is not trusted.
      const reported = String(res.headers["x-goog-hash"] || "").match(/crc32c=([^,]+)/);
      if (!reported)
        throw new Error(`GCS named no CRC32C for gs://${bucket}/${name}#${generation}`);
      if (reported[1] !== res.crc32c)
        throw new Error(`CRC32C of gs://${bucket}/${name}#${generation} differs from GCS's`);
      return { size: res.size, sha256: res.sha256 };
    },
    async upload(bucket, name, source, { ifGenerationMatch } = {}) {
      // A precondition that is not a generation (NaN from a read that named none) never leaves the client.
      if (
        ifGenerationMatch !== undefined &&
        !(Number.isSafeInteger(ifGenerationMatch) && ifGenerationMatch >= 0)
      )
        throw new Error(
          `upload of gs://${bucket}/${name}: ifGenerationMatch ${ifGenerationMatch} is not a generation`
        );
      const digest = source.file ? digestFile(source.file) : digestBytes(source.data);
      const search = new URLSearchParams({ uploadType: "media", name });
      if (ifGenerationMatch !== undefined)
        search.set("ifGenerationMatch", String(ifGenerationMatch));
      const url = `${base}/upload/storage/v1/b/${encodeURIComponent(bucket)}/o?${search}`;
      const headers = {
        "Content-Type": name.endsWith(".json") ? "application/json" : "application/octet-stream",
        "Content-Length": String(digest.size),
      };
      for (let attempt = 0; ; attempt++) {
        let res;
        try {
          res = await call(
            url,
            {
              method: "POST",
              headers,
              body: source.file ? { file: source.file } : source.data,
              once: true,
            },
            `upload gs://${bucket}/${name}`
          );
        } catch (error) {
          if (!transient(error) || attempt + 1 >= TRIES) throw error;
          await backoff(attempt);
          continue;
        }
        if (res.status === 412) {
          // After a lost response the first write may have landed: the same bytes at the live generation are ours.
          if (attempt > 0) {
            const live = await this.stat(bucket, name);
            if (live && live.crc32c === digest.crc32c && live.size === digest.size) return live;
          }
          throw new PreconditionFailed(bucket, name, ifGenerationMatch);
        }
        if (res.status !== 200) throw new HttpError(res.status, "POST", `gs://${bucket}/${name}`);
        const put = describe(JSON.parse(res.body), `gs://${bucket}/${name}`);
        if (put.crc32c !== digest.crc32c)
          throw new Error(
            `CRC32C of gs://${bucket}/${name}#${put.generation} is ${put.crc32c}, the upload's is ${digest.crc32c}`
          );
        return put;
      }
    },
    // The objects whose names start with prefix, over every page: the live version of each name, or with versions
    // every version. Each is { name, generation, size, crc32c, timeCreated } (ms since the epoch).
    async list(bucket, prefix = "", { versions = false, pageSize = 1000 } = {}) {
      const found = [];
      let pageToken;
      do {
        const search = new URLSearchParams({ prefix, maxResults: String(pageSize) });
        if (versions) search.set("versions", "true");
        if (pageToken) search.set("pageToken", pageToken);
        const res = await call(
          `${base}/storage/v1/b/${encodeURIComponent(bucket)}/o?${search}`,
          {},
          `list gs://${bucket}/${prefix}`
        );
        if (res.status !== 200) throw new HttpError(res.status, "GET", `gs://${bucket}/${prefix}`);
        const page = JSON.parse(res.body);
        for (const item of page.items ?? []) {
          const generation = generationOf(item.generation);
          if (generation === null)
            throw new Error(`GCS named no generation for gs://${bucket}/${item.name}`);
          found.push({
            name: item.name,
            generation,
            size: Number(item.size),
            crc32c: item.crc32c,
            timeCreated: Date.parse(item.timeCreated),
          });
        }
        pageToken = page.nextPageToken;
      } while (pageToken);
      return found;
    },
    async remove(bucket, name, { generation } = {}) {
      const res = await call(
        objectUrl(bucket, name, { generation }),
        { method: "DELETE" },
        `delete gs://${bucket}/${name}`
      );
      if (res.status !== 204 && res.status !== 200 && res.status !== 404)
        throw new HttpError(res.status, "DELETE", `gs://${bucket}/${name}`);
    },
  };
}
