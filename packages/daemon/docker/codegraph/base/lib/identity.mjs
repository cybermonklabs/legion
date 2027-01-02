// Who a build is for and who runs it: the repository the list names for the ID the builder was given, confirmed by
// GitHub before any clone and fetched only from github.com (review finding H8, R18); and the Google account the build
// runs as, which must be the builder's (c-r10).
import { spawn } from "node:child_process";
import { REGIONS } from "./config.mjs";
import { errorReason } from "./reason.mjs";

export const GITHUB_API = "https://api.github.com";
export const BROKER_PROFILE = "GITHUB_CODEGRAPH_BASES_READ";

// The defaults of config.json's builderIdentity, testBuilderIdentity and testBuckets, for configs that lack them.
export const BUILDER_IDENTITY =
  "codegraph-base-builder@theorem-agent-infra.iam.gserviceaccount.com";
export const TEST_BUILDER_IDENTITY =
  "codegraph-bases-acceptance@theorem-agent-infra.iam.gserviceaccount.com";
export const TEST_BUCKETS = {
  "us-west1": "theorem-codegraph-bases-test",
  "us-central1": "theorem-codegraph-bases-test-us-central1",
};

// null when a build that runs as identity may write to buckets ({ region: bucket }), else the reason to refuse. The
// builder's account may write to any pair; the test builder's only to the test pair.
export function builderRefusal(config, identity, buckets) {
  const builder = config.builderIdentity ?? BUILDER_IDENTITY;
  const testBuilder = config.testBuilderIdentity ?? TEST_BUILDER_IDENTITY;
  const testPair = config.testBuckets ?? TEST_BUCKETS;
  if (identity && identity === builder) return null;
  if (identity && identity === testBuilder) {
    if (REGIONS.every((region) => buckets[region] === testPair[region])) return null;
    return `${identity} builds only the test bucket pair ${REGIONS.map((r) => testPair[r]).join(",")}`;
  }
  return `codegraph-base build runs only in a builder Job: it runs as ${identity || "no Google account"}, not ${builder}`;
}

// The broker's --target for a repository: ACCOUNT/REPOSITORY (agent-secrets --help), owner/name with no host.
export function brokerTarget(repo) {
  return repo.split("/").slice(1).join("/");
}

// The list entry (config.sources) of repositoryId when it names repo on github.com; else a reason to refuse.
export function sourceEntry(config, repo, repositoryId) {
  const entry = (config.sources?.sources ?? []).find((s) => s.repositoryId === repositoryId);
  if (!entry) return { refusal: `repository ID ${repositoryId} is in no list entry` };
  if (entry.repo !== repo)
    return {
      refusal: `the list names ${entry.repo} for repository ID ${repositoryId}, not --repo ${repo}`,
    };
  if (!/^github\.com\/[^/]+\/[^/]+$/.test(entry.repo))
    return { refusal: `the list entry of repository ID ${repositoryId} is not on github.com` };
  return { entry };
}

// The one URL a production build fetches: the list entry's repository on github.com.
export function githubUrl(repo) {
  return `https://github.com/${brokerTarget(repo)}.git`;
}

// Runs in a Node process of its own, under the broker when there is one: GET <url> with the token that the broker put
// in GITHUB_CODEGRAPH_BASES_READ (one token, or a JSON object of installations keyed by account), and prints
// {"status":N,"id":X}. It prints nothing else and never the token.
const ID_SCRIPT = `
const [url, owner] = process.argv.slice(1);
const raw = process.env.${BROKER_PROFILE} || "";
let token = raw;
try {
  const parsed = JSON.parse(raw);
  if (parsed && typeof parsed === "object") token = parsed.installations?.[owner]?.token ?? "";
} catch {}
const headers = { Accept: "application/vnd.github+json", "User-Agent": "codegraph-base", "X-GitHub-Api-Version": "2022-11-28" };
if (token) headers.Authorization = "Bearer " + token;
const done = (status, id) => process.stdout.write(JSON.stringify({ status, id }) + "\\n");
const req = require(url.startsWith("http:") ? "http" : "https").get(url, { headers, timeout: 30000 }, (res) => {
  let body = "";
  res.setEncoding("utf8");
  res.on("data", (chunk) => { if (body.length < 1 << 20) body += chunk; });
  res.on("end", () => {
    let id = null;
    try { id = JSON.parse(body).id ?? null; } catch {}
    done(res.statusCode, res.statusCode === 200 ? id : null);
  });
  res.on("error", () => done(0, null));
});
req.on("timeout", () => req.destroy(new Error("timeout")));
req.on("error", () => done(0, null));
`;

// GitHub's ID of repo (github.com/<owner>/<name>): { status, id } from GET <apiBase>/repos/<owner>/<name>, status 0
// when no answer came. With a broker, the call runs under agent-secrets with the credential profile, targeted at
// owner/name; without one it sends no credential (a public repository). Its stderr is counted, never printed.
export function githubRepositoryId({ repo, apiBase = GITHUB_API, broker, env }) {
  const name = brokerTarget(repo);
  const node = [process.execPath, "-e", ID_SCRIPT, `${apiBase.replace(/\/$/, "")}/repos/${name}`];
  node.push(name.split("/")[0]);
  const [command, ...args] = broker
    ? [
        "agent-secrets",
        BROKER_PROFILE,
        "--target",
        name,
        "--reason",
        "Read the repository's ID for a CodeGraph base Job",
        "--wait",
        "0s",
        "--",
        ...node,
      ]
    : node;
  const childEnv = { ...env, NODE_USE_ENV_PROXY: "1" };
  if (broker) childEnv.AGENT_SECRETS_URL = broker;
  return new Promise((resolve) => {
    const child = spawn(command, args, { env: childEnv, stdio: ["ignore", "pipe", "pipe"] });
    let out = "";
    let errLines = 0;
    child.stdout.setEncoding("utf8");
    child.stdout.on("data", (chunk) => (out += chunk));
    child.stderr.on("data", (chunk) => {
      for (const byte of chunk) if (byte === 10) errLines++;
    });
    child.on("error", (error) =>
      resolve({
        status: 0,
        id: null,
        reason: `${broker ? "agent-secrets" : "node"}: ${errorReason(error)}`,
      })
    );
    child.on("close", (code) => {
      try {
        const answer = JSON.parse(out.trim().split("\n").at(-1));
        resolve({ status: answer.status, id: answer.id });
      } catch {
        resolve({
          status: 0,
          id: null,
          reason: `${broker ? "agent-secrets" : "node"} exited ${code} (${errLines} lines on stderr, not shown)`,
        });
      }
    });
  });
}
