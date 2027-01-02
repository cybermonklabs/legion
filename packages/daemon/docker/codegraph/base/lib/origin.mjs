// The repository of a checkout: its root, its origin in normalized form (host/owner/name), its entry in the list, and
// the index directory CodeGraph uses there.
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

// host/owner/name of an origin URL (https, ssh, git, scp form), or null for a path, a file URL or another shape. The
// user, a port, .git and a trailing slash go; the host is lower case, and ssh.github.com is github.com.
export function normalizeOrigin(url) {
  if (!url || typeof url !== "string") return null;
  let host;
  let rest;
  const scheme = url.match(/^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/(.*)$/);
  if (scheme) {
    if (!["https", "http", "ssh", "git", "git+ssh", "ssh+git"].includes(scheme[1].toLowerCase()))
      return null;
    const afterScheme = scheme[2];
    const slash = afterScheme.indexOf("/");
    if (slash < 0) return null;
    host = afterScheme.slice(0, slash);
    rest = afterScheme.slice(slash + 1);
    host = host.slice(host.lastIndexOf("@") + 1).replace(/:\d*$/, "");
  } else {
    // scp form: [user@]host:owner/name, where the host holds no slash.
    const scp = url.match(/^(?:[^@/]+@)?([^:/]+):(?!\/\/)(.+)$/);
    if (!scp) return null;
    host = scp[1];
    rest = scp[2];
  }
  host = host.toLowerCase();
  if (!host || !/^[a-z0-9][a-z0-9.-]*$/.test(host)) return null;
  if (host === "ssh.github.com") host = "github.com";
  const parts = rest
    .replace(/\/+$/, "")
    .replace(/\.git$/, "")
    .split("/")
    .filter(Boolean);
  if (parts.length !== 2) return null;
  if (!parts.every((p) => /^[A-Za-z0-9_.-]+$/.test(p) && p !== "." && p !== "..")) return null;
  return `${host}/${parts[0]}/${parts[1]}`;
}

// The key two normalized origins match by: GitHub's owner and name are not case-sensitive.
export function repoKey(repo) {
  const [host, ...rest] = repo.split("/");
  return host === "github.com" ? `github.com/${rest.join("/").toLowerCase()}` : repo;
}

export function findSource(sources, repo) {
  const key = repoKey(repo);
  return sources.sources.find((s) => repoKey(s.repo) === key) ?? null;
}

function git(dir, args) {
  try {
    return execFileSync("git", ["-C", dir, ...args], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    }).trim();
  } catch {
    return null;
  }
}

// The index directory name as CodeGraph 1.6.4 reads CODEGRAPH_DIR (directory.js codeGraphDirName).
export function indexDirName(env = process.env) {
  const raw = env.CODEGRAPH_DIR?.trim();
  if (!raw) return ".codegraph";
  if (
    raw === "." ||
    raw.includes("..") ||
    raw.includes("/") ||
    raw.includes("\\") ||
    path.isAbsolute(raw)
  )
    return ".codegraph";
  return raw;
}

// A checkout that cannot be classified. Its code (not-a-directory, git-cannot-run) is what a log line prints.
export class ClassifyError extends Error {
  constructor(message, code) {
    super(message);
    this.code = code;
  }
}

// { state: "listed"|"unlisted", root, repo, repositoryId, defaultBranch, indexDir } of the checkout that holds dir. It is
// listed when either of its origins is: the URL Git uses (insteadOf applied) or the configured remote.origin.url, so a
// mirror that insteadOf puts in place of a listed GitHub origin leaves the checkout listed. An unlisted checkout's repo
// is the first origin that names a repository, or null when neither does (then no list can name it).
// Throws ClassifyError for a directory that does not exist or a Git that cannot run.
export function classify(dir, sources, env = process.env) {
  let real;
  try {
    real = fs.realpathSync(dir);
    if (!fs.statSync(real).isDirectory()) throw new Error("not a directory");
  } catch {
    throw new ClassifyError("the path to classify is not a directory", "not-a-directory");
  }
  try {
    execFileSync("git", ["--version"], { stdio: "ignore" });
  } catch {
    throw new ClassifyError("git cannot run", "git-cannot-run");
  }
  const top = git(real, ["rev-parse", "--show-toplevel"]);
  const root = top ? fs.realpathSync(top) : real;
  const indexDir = path.join(root, indexDirName(env));
  if (!top) return { state: "unlisted", root, repo: null, indexDir };
  // The URL Git uses echoes the name back when origin is not configured.
  const effective = git(root, ["ls-remote", "--get-url", "origin"]);
  const configured = (git(root, ["config", "--get-all", "remote.origin.url"]) || "").split("\n")[0];
  const repos = [effective && effective !== "origin" ? effective : null, configured]
    .map((url) => normalizeOrigin(url))
    .filter(Boolean);
  if (repos.length === 0) return { state: "unlisted", root, repo: null, indexDir };
  const source = repos.map((repo) => findSource(sources, repo)).find(Boolean);
  if (!source) return { state: "unlisted", root, repo: repos[0], indexDir };
  return {
    state: "listed",
    root,
    repo: source.repo,
    repositoryId: source.repositoryId,
    defaultBranch: source.defaultBranch,
    indexDir,
  };
}
