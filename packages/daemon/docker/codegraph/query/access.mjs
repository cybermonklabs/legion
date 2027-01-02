// R18, "the principal may clone": the caller's own token must succeed at `git ls-remote` of the repository, which also
// resolves the ref, so the check spends no REST API budget. Decisions are cached per (SHA-256 of the token,
// repository) for 300 s and refs for 30 s; the token itself is never kept.
import crypto from "node:crypto";
import { refusedByRemote, runGit } from "./git.mjs";

const SHA = /^[0-9a-fA-F]{40}$/;

function validBranch(name) {
  if (typeof name !== "string" || name.length === 0 || Buffer.byteLength(name) > 255) return false;
  if (/[\u0000-\u0020\u007f~^:?*[\\]/.test(name)) return false;
  if (name.includes("..") || name.includes("@{") || name.includes("//") || name === "@") return false;
  if (name.startsWith("/") || name.startsWith("-") || name.endsWith("/") || name.endsWith(".") || name.endsWith(".lock")) return false;
  return !name.split("/").some((part) => part.startsWith(".") || part.endsWith(".lock"));
}

// The ref forms of the protocol: omitted or "" = the default branch, pr:<N>, a 40-hex commit, else a branch. null when
// the ref is not a valid form.
export function parseRef(ref) {
  if (ref === undefined || ref === null || ref === "") return { kind: "default" };
  if (typeof ref !== "string") return null;
  if (ref.startsWith("pr:")) {
    if (!/^pr:[1-9][0-9]{0,9}$/.test(ref)) return null;
    const number = Number(ref.slice(3));
    return { kind: "pr", number, refName: `refs/pull/${number}/head` };
  }
  if (SHA.test(ref)) return { kind: "commit", commit: ref.toLowerCase() };
  return validBranch(ref) ? { kind: "branch", refName: `refs/heads/${ref}` } : null;
}

export function repoUrl(gitBase, repo) {
  const [, owner, name] = repo.split("/");
  return `${gitBase.replace(/\/+$/, "")}/${owner}/${name}.git`;
}

function parseLsRemote(text) {
  const refs = new Map();
  let head = null;
  for (const line of text.split("\n")) {
    if (line.startsWith("ref: ")) {
      const [target, name] = line.slice(5).split("\t");
      if (name === "HEAD") head = target;
      continue;
    }
    const [sha, name] = line.split("\t");
    if (name && /^[0-9a-f]{40}$/.test(sha)) refs.set(name, sha);
  }
  return { refs, head };
}

export function tokenHash(token) {
  return crypto.createHash("sha256").update(token).digest("hex");
}

export function createAccess({
  gitBase = "https://github.com",
  home,
  gitBinary,
  now = Date.now,
  accessTtlMs = 300_000,
  refTtlMs = 30_000,
  timeoutMs = 30_000,
} = {}) {
  const decisions = new Map(); // `${tokenHash}\n${repo}` -> { allowed, until }
  const refs = new Map(); // `${repo}\n${refKey}` -> { commit, refName, until }

  const sweep = (map) => {
    if (map.size < 4096) return;
    const t = now();
    for (const [key, value] of map) if (value.until <= t) map.delete(key);
  };

  async function lsRemote(repo, token, parsed) {
    const url = repoUrl(gitBase, repo);
    const args = ["ls-remote"];
    if (parsed.kind === "default") args.push("--symref", url, "HEAD");
    else if (parsed.kind === "commit") args.push(url, "HEAD");
    else args.push(url, parsed.refName);
    return runGit(args, { gitBinary, home, token, timeoutMs });
  }

  // { ok: true, commit, refKind, refName, authMs } or { ok: false, status, reason }.
  async function check({ repo, token, ref }) {
    const started = now();
    const parsed = parseRef(ref);
    if (!parsed) return { ok: false, status: 400, reason: "the ref is not a branch name, pr:<N> or a 40-hex commit" };
    const decisionKey = `${tokenHash(token)}\n${repo}`;
    const refKey = `${repo}\n${parsed.kind === "default" ? "" : parsed.refName ?? parsed.commit}`;
    const t = now();
    const decision = decisions.get(decisionKey);
    if (decision && decision.until > t && !decision.allowed) return refusal(repo);
    if (decision && decision.until > t && decision.allowed) {
      if (parsed.kind === "commit") return { ok: true, commit: parsed.commit, refKind: "commit", refName: null, authMs: now() - started };
      const cached = refs.get(refKey);
      if (cached && cached.until > t)
        return { ok: true, commit: cached.commit, refKind: parsed.kind, refName: cached.refName, authMs: now() - started };
    }
    const result = await lsRemote(repo, token, parsed);
    if (result.code !== 0) {
      if (result.timedOut || !refusedByRemote(result.stderr)) return { ok: false, status: 502, reason: "GitHub did not answer the access check" };
      sweep(decisions);
      decisions.set(decisionKey, { allowed: false, until: now() + accessTtlMs });
      return refusal(repo);
    }
    sweep(decisions);
    decisions.set(decisionKey, { allowed: true, until: now() + accessTtlMs });
    if (parsed.kind === "commit") return { ok: true, commit: parsed.commit, refKind: "commit", refName: null, authMs: now() - started };
    const listed = parseLsRemote(result.stdout.toString("utf8"));
    const refName = parsed.kind === "default" ? listed.head : parsed.refName;
    const commit = parsed.kind === "default" ? listed.refs.get("HEAD") : listed.refs.get(parsed.refName);
    if (!commit || !refName) return { ok: false, status: 404, reason: "the ref does not exist in the repository" };
    sweep(refs);
    refs.set(refKey, { commit, refName, until: now() + refTtlMs });
    return { ok: true, commit, refKind: parsed.kind, refName, authMs: now() - started };
  }

  function refusal(repo) {
    return { ok: false, status: 403, reason: `the caller's GitHub credential cannot clone ${repo}` };
  }

  return { check };
}
