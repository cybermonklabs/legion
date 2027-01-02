// R18, "the principal may clone": the caller's own token must be accepted by the repository's git upload-pack endpoint,
// the request git ls-remote makes, which also resolves the ref, so the check spends no REST API budget. Decisions are
// cached per (SHA-256 of the token, repository) for 300 s; the token itself is never kept. A branch, pull request or
// default ref is read at GitHub on every check, so an answer names GitHub's head at the request (c-r35).
//
// The check is one protocol v2 ls-refs request with a ref-prefix for HEAD and the asked ref only. git ls-remote sends
// no ref-prefix for its patterns: it downloads every ref (118,769 for legion, about 2 s from the cluster; this request
// takes about 0.15 s) and filters them itself.
import crypto from "node:crypto";
import { basicHeader } from "./git.mjs";

const SHA = /^[0-9a-fA-F]{40}$/;

// The reply's reason when GitHub did not answer the access check (502), for /v1/query and /v1/status alike.
export const ACCESS_UNCHECKED = "GitHub did not answer the access check";

function validBranch(name) {
  if (typeof name !== "string" || name.length === 0 || Buffer.byteLength(name) > 255) return false;
  // A ref name holds no control character, space or DEL, and none of ~ ^ : ? * [ \.
  for (const ch of name) {
    const code = ch.codePointAt(0);
    if (code <= 0x20 || code === 0x7f) return false;
  }
  if (/[~^:?*[\\]/.test(name)) return false;
  if (name.includes("..") || name.includes("@{") || name.includes("//") || name === "@")
    return false;
  if (
    name.startsWith("/") ||
    name.startsWith("-") ||
    name.endsWith("/") ||
    name.endsWith(".") ||
    name.endsWith(".lock")
  )
    return false;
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

function pkt(line) {
  const bytes = Buffer.from(line, "utf8");
  return Buffer.concat([Buffer.from((bytes.length + 4).toString(16).padStart(4, "0")), bytes]);
}

// The ls-refs reply: "<oid> <name>[ symref-target:<ref>][ peeled:<oid>]" lines, then a flush packet. null when it is
// not one.
function parseLsRefs(buffer) {
  const refs = new Map();
  let head = null;
  for (let i = 0; ; ) {
    if (i + 4 > buffer.length) return null;
    const n = Number.parseInt(buffer.subarray(i, i + 4).toString("latin1"), 16);
    if (n === 0) return { refs, head };
    if (!(n >= 5) || i + n > buffer.length) return null;
    const [oid, name, ...attributes] = buffer
      .subarray(i + 4, i + n)
      .toString("utf8")
      .replace(/\n$/, "")
      .split(" ");
    if (!/^[0-9a-f]{40}$/.test(oid) || !name) return null;
    refs.set(name, oid);
    const target = attributes.find((a) => a.startsWith("symref-target:"));
    if (name === "HEAD" && target) head = target.slice("symref-target:".length);
    i += n;
  }
}

export function tokenHash(token) {
  return crypto.createHash("sha256").update(token).digest("hex");
}

export function createAccess({
  gitBase = "https://github.com",
  now = Date.now,
  accessTtlMs = 300_000,
  timeoutMs = 30_000,
} = {}) {
  const decisions = new Map(); // `${tokenHash}\n${repo}` -> { allowed, until }

  const sweep = (map) => {
    if (map.size < 4096) return;
    const t = now();
    for (const [key, value] of map) if (value.until <= t) map.delete(key);
  };

  // { status: "ok", refs, head } | { status: "refused" } (401, 403, 404: GitHub's answers to a credential that may not
  // read the repository) | { status: "failed" } (no answer, another status, or a reply that is not ls-refs). A null token
  // sends no credential.
  async function lsRefs(repo, token, prefixes) {
    const body = Buffer.concat([
      pkt("command=ls-refs\n"),
      pkt("object-format=sha1\n"),
      Buffer.from("0001"),
      pkt("symrefs\n"),
      ...prefixes.map((p) => pkt(`ref-prefix ${p}\n`)),
      Buffer.from("0000"),
    ]);
    try {
      const res = await fetch(`${repoUrl(gitBase, repo)}/git-upload-pack`, {
        method: "POST",
        headers: {
          ...(token === null
            ? {}
            : { Authorization: basicHeader(token).slice("Authorization: ".length) }),
          "Content-Type": "application/x-git-upload-pack-request",
          Accept: "application/x-git-upload-pack-result",
          "Git-Protocol": "version=2",
          "User-Agent": "git/codegraph-query",
        },
        body,
        redirect: "manual",
        signal: AbortSignal.timeout(timeoutMs),
      });
      const reply = Buffer.from(await res.arrayBuffer());
      if ([401, 403, 404].includes(res.status)) return { status: "refused" };
      if (res.status !== 200) return { status: "failed" };
      const listed = parseLsRefs(reply);
      return listed ? { status: "ok", ...listed } : { status: "failed" };
    } catch {
      return { status: "failed" };
    }
  }

  // { ok: true, commit, refKind, refName, authMs } or { ok: false, status, reason }. A branch ref that names the default
  // branch has refKind "default", as no ref has.
  async function check({ repo, token, ref }) {
    const started = now();
    const parsed = parseRef(ref);
    if (!parsed)
      return {
        ok: false,
        status: 400,
        reason: "the ref is not a branch name, pr:<N> or a 40-hex commit",
      };
    const decisionKey = `${tokenHash(token)}\n${repo}`;
    const t = now();
    const decision = decisions.get(decisionKey);
    if (decision && decision.until > t && !decision.allowed) return refusal(repo);
    if (decision && decision.until > t && decision.allowed && parsed.kind === "commit")
      return {
        ok: true,
        commit: parsed.commit,
        refKind: "commit",
        refName: null,
        authMs: now() - started,
      };
    // HEAD in every request: the default ref is HEAD, and a branch ref that names HEAD's branch is the default branch.
    const result = await lsRefs(
      repo,
      token,
      parsed.kind === "branch" || parsed.kind === "pr" ? ["HEAD", parsed.refName] : ["HEAD"]
    );
    if (result.status === "failed") return { ok: false, status: 502, reason: ACCESS_UNCHECKED };
    if (result.status === "refused") {
      sweep(decisions);
      decisions.set(decisionKey, { allowed: false, until: now() + accessTtlMs });
      return refusal(repo);
    }
    sweep(decisions);
    decisions.set(decisionKey, { allowed: true, until: now() + accessTtlMs });
    if (parsed.kind === "commit")
      return {
        ok: true,
        commit: parsed.commit,
        refKind: "commit",
        refName: null,
        authMs: now() - started,
      };
    const listed = result; // exact names: a ref-prefix also returns longer names (refs/heads/feat gives refs/heads/feature)
    const refName = parsed.kind === "default" ? listed.head : parsed.refName;
    const commit =
      parsed.kind === "default" ? listed.refs.get("HEAD") : listed.refs.get(parsed.refName);
    if (!commit || !refName)
      return { ok: false, status: 404, reason: "the ref does not exist in the repository" };
    const refKind =
      parsed.kind === "branch" && listed.head === parsed.refName ? "default" : parsed.kind;
    return { ok: true, commit, refKind, refName, authMs: now() - started };
  }

  function refusal(repo) {
    return {
      ok: false,
      status: 403,
      reason: `the caller's GitHub credential cannot clone ${repo}`,
    };
  }

  // Whether token may clone repo (/v1/status): "allowed" or "refused" by the decision held for this token and
  // repository, else by the default ref's check, which records one; "unchecked" when GitHub did not answer that check
  // (the check's 502: a timeout, a network error, a status other than 200, 401, 403 or 404), which decides nothing.
  async function canClone({ repo, token }) {
    const decision = decisions.get(`${tokenHash(token)}\n${repo}`);
    if (decision && decision.until > now()) return decision.allowed ? "allowed" : "refused";
    const checked = await check({ repo, token, ref: "" });
    if (checked.ok) return "allowed";
    if (checked.status === 403) return "refused";
    // 404: GitHub listed the refs for this token, with no HEAD (an empty repository), so the token may clone it.
    return checked.status === 404 ? "allowed" : "unchecked";
  }

  // The default ref's head as anyone may read it (a public repository, D7): the same ls-refs request with no credential.
  // { status: "ok", commit } | { status: "refused" } | { status: "failed" } (as lsRefs; also a reply without HEAD).
  async function defaultHead(repo) {
    const result = await lsRefs(repo, null, ["HEAD"]);
    if (result.status !== "ok") return { status: result.status };
    const commit = result.refs.get("HEAD");
    return commit ? { status: "ok", commit } : { status: "failed" };
  }

  return { check, canClone, defaultHead };
}
