// HTTP with no dependency: one request (a Buffer, a string or a stream as the body; the answer collected, or streamed
// into a file), and the Google access token of the pod's service account from the metadata server.
import fs from "node:fs";
import http from "node:http";
import https from "node:https";

export function request(
  url,
  { method = "GET", headers = {}, body, ca, timeoutMs = 60_000, sink, agent } = {}
) {
  return new Promise((resolve, reject) => {
    const u = new URL(url);
    const lib = u.protocol === "http:" ? http : https;
    const req = lib.request(u, { method, headers, ca, agent }, (res) => {
      if (sink && res.statusCode >= 200 && res.statusCode < 300) {
        const out = fs.createWriteStream(sink, { mode: 0o600 });
        res.pipe(out);
        out.on("finish", () =>
          resolve({ status: res.statusCode, headers: res.headers, body: null })
        );
        out.on("error", reject);
        res.on("error", reject);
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
    // The code of a socket timeout, so a log row can say what happened without the message (errorFields).
    req.setTimeout(timeoutMs, () =>
      req.destroy(Object.assign(new Error(`${method} ${u.host} timed out`), { code: "ETIMEDOUT" }))
    );
    if (body && typeof body.pipe === "function") {
      body.on("error", (error) => req.destroy(error));
      body.pipe(req);
    } else {
      req.end(body);
    }
  });
}

export function json(res) {
  try {
    return JSON.parse(res.body.toString("utf8"));
  } catch {
    return null;
  }
}

// A token source for the metadata server of host (GCE_METADATA_HOST, else metadata.google.internal), cached until a
// minute before it expires. Resolves null when the server gives none.
export function metadataTokenSource(host, { now = Date.now } = {}) {
  let cached = null;
  return async () => {
    if (cached && cached.until > now()) return cached.token;
    let res;
    try {
      res = await request(
        `http://${host}/computeMetadata/v1/instance/service-accounts/default/token`,
        {
          headers: { "Metadata-Flavor": "Google" },
          timeoutMs: 5000,
        }
      );
    } catch {
      return null;
    }
    const value = res.status === 200 ? json(res) : null;
    if (!value?.access_token) return null;
    cached = {
      token: value.access_token,
      until: now() + Math.max(0, (Number(value.expires_in) || 300) - 60) * 1000,
    };
    return cached.token;
  };
}

export function defaultMetadataHost(env = process.env) {
  return env.CODEGRAPH_QUERY_METADATA_HOST || env.GCE_METADATA_HOST || "metadata.google.internal";
}
