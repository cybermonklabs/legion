// codegraph-query ask: a small client of POST /v1/query for tests and operators, with the omp tool's protocol.
//   codegraph-query ask --repo <owner/name | github.com/owner/name> [--ref <ref>] [--url <service>] [--wait <seconds>] -- <argv...>
// The token is the caller's own, from `git credential fill` for https://github.com/<owner>/<name>.git (10 s limit, no
// prompt); with none the request goes without one. stdout is the service's JSON as it came; stderr names the HTTP
// status. Exit 0 answered, 2 preparing (after --wait seconds of asking again), 1 otherwise, 2 for bad arguments.
import { spawn } from "node:child_process";
import { DEFAULT_URL } from "./config.mjs";
import { request } from "./http.mjs";

const USAGE =
  "usage: codegraph-query ask --repo <owner/name> [--ref <ref>] [--url <service>] [--wait <seconds>] -- <argv...>";
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

export function parseAskArgs(args) {
  const out = { ref: "", url: null, wait: 0, argv: null, repo: null };
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--") {
      out.argv = args.slice(i + 1);
      break;
    }
    const value = args[i + 1];
    if (value === undefined) return null;
    if (a === "--repo") out.repo = value;
    else if (a === "--ref") out.ref = value;
    else if (a === "--url") out.url = value;
    else if (a === "--wait" && /^[0-9]{1,6}$/.test(value)) out.wait = Number(value);
    else return null;
    i++;
  }
  const m =
    /^(?:https?:\/\/)?(?:github\.com\/)?([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+?)(?:\.git)?\/?$/.exec(
      out.repo ?? ""
    );
  if (!m || !out.argv?.length) return null;
  return { ...out, owner: m[1], name: m[2], repo: `github.com/${m[1]}/${m[2]}` };
}

// The password git's credential helpers give for the repository, or null.
export function credentialFill(owner, name, env = process.env) {
  return new Promise((resolve) => {
    const child = spawn("git", ["credential", "fill"], {
      env: { ...env, GIT_TERMINAL_PROMPT: "0", GCM_INTERACTIVE: "never" },
      stdio: ["pipe", "pipe", "ignore"],
    });
    const out = [];
    const timer = setTimeout(() => child.kill("SIGKILL"), 10_000);
    child.stdout.on("data", (c) => out.push(c));
    child.on("error", () => resolve(null));
    child.on("close", (code) => {
      clearTimeout(timer);
      if (code !== 0) return resolve(null);
      const line = Buffer.concat(out)
        .toString("utf8")
        .split("\n")
        .find((l) => l.startsWith("password="));
      resolve(line ? line.slice("password=".length) || null : null);
    });
    child.stdin.on("error", () => {});
    child.stdin.end(`protocol=https\nhost=github.com\npath=${owner}/${name}.git\n\n`);
  });
}

export async function ask(
  args,
  env = process.env,
  { out = process.stdout, err = process.stderr } = {}
) {
  const parsed = parseAskArgs(args);
  if (!parsed) {
    err.write(`${USAGE}\n`);
    return 2;
  }
  const base = (parsed.url || env.CODEGRAPH_QUERY_URL || DEFAULT_URL).replace(/\/+$/, "");
  const pollMs = Number(env.CODEGRAPH_QUERY_ASK_POLL_MS) || 5000;
  const token = await credentialFill(parsed.owner, parsed.name, env);
  const body = Buffer.from(
    JSON.stringify({ repo: parsed.repo, ref: parsed.ref, argv: parsed.argv })
  );
  const headers = { "Content-Type": "application/json", "Content-Length": String(body.length) };
  if (token) headers.Authorization = `Bearer ${token}`;
  const deadline = Date.now() + parsed.wait * 1000;
  for (;;) {
    let res;
    try {
      res = await request(`${base}/v1/query`, {
        method: "POST",
        headers,
        body,
        timeoutMs: 120_000,
      });
    } catch (error) {
      err.write(`codegraph-query ask: ${error.message}\n`);
      return 1;
    }
    let state = null;
    try {
      state = JSON.parse(res.body.toString("utf8")).state;
    } catch {}
    if (state === "preparing" && Date.now() + pollMs <= deadline) {
      await sleep(pollMs);
      continue;
    }
    out.write(res.body);
    if (!res.body.toString("utf8").endsWith("\n")) out.write("\n");
    err.write(`codegraph-query ask: HTTP ${res.status}\n`);
    if (res.status === 200 && state === "answered") return 0;
    if (res.status === 202 && state === "preparing") return 2;
    return 1;
  }
}
