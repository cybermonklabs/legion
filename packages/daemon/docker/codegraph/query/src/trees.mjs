// Commits onto the service's disk. Inside the request that carries a caller's token: the commit and its ancestry go
// into the commits-only mirror (--filter=tree:0; ancestry for branch answers), and its tree into the shallow object
// store (git fetch --depth=1; earlier commits are advertised as haves, so a later commit sends only new objects).
// Later, with no token: a checkout is a new depth-1 repository fetched from the object store and checked out detached,
// so its .git is self-contained (the build Job gets it as a tar).
import fs from "node:fs";
import path from "node:path";
import { repoUrl } from "./access.mjs";
import { refusedByRemote, runGit } from "./git.mjs";

const MISSING_COMMIT =
  /not our ref|unadvertised object|couldn't find remote ref|no such remote ref|bad object|did not send all necessary objects/i;
const REPACK_AT = 64;

function createLocks() {
  const tails = new Map();
  return async (key, fn) => {
    const previous = tails.get(key) ?? Promise.resolve();
    let release;
    const mine = new Promise((resolve) => (release = resolve));
    const tail = previous.then(() => mine);
    tails.set(key, tail);
    await previous;
    try {
      return await fn();
    } finally {
      release();
      if (tails.get(key) === tail) tails.delete(key);
    }
  };
}

export function createTrees({
  store,
  gitBase = "https://github.com",
  gitBinary,
  timeoutMs = 20 * 60_000,
}) {
  const home = path.join(store.dataRoot, "home");
  fs.mkdirSync(home, { recursive: true, mode: 0o700 });
  const withLock = createLocks();
  const local = { extra: { GIT_NO_LAZY_FETCH: "1" } };
  const git = (args, options = {}) =>
    runGit(args, { gitBinary, home, timeoutMs, ...local, ...options });

  async function ensureBare(dir, config) {
    if (fs.existsSync(path.join(dir, "HEAD"))) return;
    const tmp = `${dir}.init-${process.pid}`;
    fs.rmSync(tmp, { recursive: true, force: true });
    const init = await git(["init", "--quiet", "--bare", tmp]);
    if (init.code !== 0) throw new Error("git init --bare failed");
    for (const [key, value] of config) {
      const set = await git(["-C", tmp, "config", key, value]);
      if (set.code !== 0) throw new Error(`git config ${key} failed`);
    }
    fs.renameSync(tmp, dir);
  }

  async function hasCommit(dir, commit) {
    return (await git(["-C", dir, "cat-file", "-e", `${commit}^{commit}`])).code === 0;
  }

  async function repackWhenMany(dir) {
    let packs = 0;
    try {
      packs = fs
        .readdirSync(path.join(dir, "objects", "pack"))
        .filter((n) => n.endsWith(".pack")).length;
    } catch {}
    if (packs > REPACK_AT) await git(["-C", dir, "repack", "-a", "-d", "-q"]);
  }

  function failure(result) {
    const stderr = result.stderr.toString("utf8");
    if (MISSING_COMMIT.test(stderr))
      return { ok: false, status: 404, reason: "the commit does not exist in the repository" };
    if (!result.timedOut && refusedByRemote(stderr))
      return {
        ok: false,
        status: 403,
        reason: "the caller's GitHub credential cannot fetch the commit",
      };
    return { ok: false, status: 502, reason: "GitHub did not send the commit" };
  }

  async function fetchInto(dir, key, config, fetchArgs, commit, token) {
    return withLock(key, async () => {
      await ensureBare(dir, config);
      if (await hasCommit(dir, commit)) return { ok: true };
      const fetched = await git(
        ["-C", dir, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", ...fetchArgs, commit],
        {
          token,
          extra: {},
        }
      );
      if (fetched.code !== 0 || !(await hasCommit(dir, commit))) return failure(fetched);
      await git(["-C", dir, "update-ref", `refs/hs/${commit}`, commit]);
      await repackWhenMany(dir);
      return { ok: true };
    });
  }

  // Inside the request: the commit's ancestry into the mirror and its tree into the object store, with the caller's
  // token. { ok: true } or { ok: false, status, reason }.
  async function ensureCommit({ repo, repositoryId: id, commit, token }) {
    const url = repoUrl(gitBase, repo);
    const [mirror, objects] = await Promise.all([
      fetchInto(
        store.mirrorPath(id),
        `mirror/${id}`,
        [
          ["core.repositoryFormatVersion", "1"],
          ["extensions.partialClone", "origin"],
          ["remote.origin.url", url],
          ["remote.origin.promisor", "true"],
          ["remote.origin.partialCloneFilter", "tree:0"],
        ],
        ["--filter=tree:0", "origin"],
        commit,
        token
      ),
      fetchInto(
        store.objectsPath(id),
        `objects/${id}`,
        [["uploadpack.allowAnySHA1InWant", "true"]],
        ["--depth=1", url],
        commit,
        token
      ),
    ]);
    if (!mirror.ok) return mirror;
    return objects;
  }

  // With no token: <staging>/<name> becomes a detached depth-1 checkout of commit. Returns its path.
  async function makeCheckout({ repositoryId: id, commit, staging, name }) {
    const dir = path.join(staging, name);
    const steps = [
      ["init", "--quiet", dir],
      [
        "-C",
        dir,
        "fetch",
        "--quiet",
        "--no-tags",
        "--depth=1",
        `file://${store.objectsPath(id)}`,
        commit,
      ],
      ["-C", dir, "-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", commit],
    ];
    for (const args of steps) {
      const result = await git(args);
      if (result.code !== 0)
        throw new Error(
          `checkout of ${commit} failed at git ${args.includes("fetch") ? "fetch" : args.includes("checkout") ? "checkout" : "init"}`
        );
    }
    return dir;
  }

  async function isAncestor(id, ancestor, descendant) {
    return (
      (await git(["-C", store.mirrorPath(id), "merge-base", "--is-ancestor", ancestor, descendant]))
        .code === 0
    );
  }

  // The ready commit nearest to head among its ancestors (head itself included), or null.
  async function newestReadyAncestor(id, head, readyCommits) {
    const ready = new Set(readyCommits);
    if (ready.has(head)) return head;
    if (ready.size === 0) return null;
    const listed = await git(["-C", store.mirrorPath(id), "rev-list", "--topo-order", head]);
    if (listed.code !== 0) return null;
    for (const line of listed.stdout.toString("utf8").split("\n")) if (ready.has(line)) return line;
    return null;
  }

  // The tree ID of a commit in the object store, read with no token and no fetch; null when the store lacks the commit
  // or the ID names no commit object. A bucket base names the tree it was built from, and only a base of the commit's
  // own tree is installed. The ID itself must be a commit object: an annotated tag's ID peels to a commit and its tree,
  // but a checkout of it is the tagged commit, whose ID is another.
  async function treeOf(id, commit) {
    if (!/^[0-9a-f]{40}$/.test(commit)) return null;
    const read = await git([
      "-C",
      store.objectsPath(id),
      "rev-parse",
      // Two names, so no --verify (which takes one): a name that is missing or peels to no commit exits nonzero.
      `${commit}^{commit}`,
      `${commit}^{commit}^{tree}`,
    ]);
    const [peeled, tree] = read.stdout.toString("utf8").trim().split("\n");
    return read.code === 0 && peeled === commit && /^[0-9a-f]{40}$/.test(tree ?? "") ? tree : null;
  }

  return { ensureCommit, makeCheckout, isAncestor, newestReadyAncestor, treeOf, home };
}
