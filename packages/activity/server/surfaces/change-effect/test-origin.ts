import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { deflateSync } from "node:zlib";
import {
  versionControlEnvironment,
  versionControlIdentity,
} from "@legion/test-fixtures/version-control-environment";
import { type Git, systemGit } from "./mirror";

type FixtureCommit = {
  ref: string;
  /** The first parent: a mark such as `:1` (this call's first commit) or a commit ID. */
  from?: string;
  merge?: string;
  message: string;
};

type ImportOptions = {
  /** Refs to point at a mark or commit once the commits are made. */
  refs?: Readonly<Record<string, string>>;
  /** Refs to delete. */
  discard?: readonly string[];
};

/** The bytes git keeps, before compression, for an object of `type` that holds `body`. */
const objectBytes = (type: string, body: string) =>
  Buffer.concat([Buffer.from(`${type} ${Buffer.byteLength(body)}\0`), Buffer.from(body)]);

/** Writes a loose object of `type` that holds `body` into the bare repository at `directory`. */
function writeObject(directory: string, type: string, body: string) {
  const bytes = objectBytes(type, body);
  const id = createHash("sha1").update(bytes).digest("hex");
  mkdirSync(join(directory, "objects", id.slice(0, 2)), { recursive: true });
  writeFileSync(join(directory, "objects", id.slice(0, 2), id.slice(2)), deflateSync(bytes));
  return id;
}

/**
 * A small origin repository for mirror tests, in `root`:
 *
 * - main: first, second, then `merged` (a merge of `feature`, which branched at first);
 * - refs/pull/7/head: `pull`, a commit on second;
 * - refs/pull/8/head: `synced`, which holds main only through its second parent;
 * - `lost`: a commit that no ref reaches.
 *
 * The origin is a bare repository written file by file, with no git process: on a busy machine
 * each process start costs a row hundreds of milliseconds, and the rows test the mirror's git,
 * not the origin's. Its commits have the empty tree and fixed times, as `git fast-import` made
 * them before; the mirror reads the origin with git, through upload-pack, as it reads GitHub.
 */
export async function origin(root: string) {
  const home = join(root, "home");
  // A fetch by the tests' git starts no maintenance process after it: on a busy machine each
  // process start costs a row hundreds of milliseconds, and the rows' small mirrors never need one.
  const gitconfig = join(home, "gitconfig");
  const env = { ...process.env, ...versionControlEnvironment(home), GIT_CONFIG_GLOBAL: gitconfig };
  writeFileSync(gitconfig, "[maintenance]\n\tauto = false\n");
  const work = join(root, "origin");
  mkdirSync(join(work, "objects"), { recursive: true });
  mkdirSync(join(work, "refs", "heads"), { recursive: true });
  writeFileSync(join(work, "HEAD"), "ref: refs/heads/main\n");
  // A file:// remote goes through upload-pack, which serves the treeless filter only when allowed.
  // Allowing any object to be asked for lets a lazy fetch succeed, so a test can see one happen.
  writeFileSync(
    join(work, "config"),
    [
      "[core]",
      "\trepositoryformatversion = 0",
      "\tbare = true",
      "[uploadpack]",
      "\tallowFilter = true",
      "\tallowAnySHA1InWant = true",
      "",
    ].join("\n")
  );
  const tree = writeObject(work, "tree", "");
  const { JJ_USER: name, JJ_EMAIL: email } = versionControlIdentity;
  const setRef = (ref: string, commit: string | null) => {
    const path = join(work, ref);
    if (commit === null) {
      rmSync(path, { force: true });
      return;
    }
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, `${commit}\n`);
  };
  /**
   * Makes `commits` as `git fast-import` would: a commit with no `from` follows the last commit
   * of its ref in this call, or starts a history of its own. Each ref then names its last commit.
   */
  const importCommits = async (
    commits: readonly FixtureCommit[],
    { refs = {}, discard = [] }: ImportOptions = {}
  ) => {
    const ids: string[] = [];
    const tips = new Map<string, string>();
    const resolve = (name: string) => {
      const id = name.startsWith(":") ? ids[Number(name.slice(1)) - 1] : name;
      assert(id && /^[0-9a-f]{40}$/.test(id), `No commit is named ${name}.`);
      return id;
    };
    for (const { ref, message, from, merge } of commits) {
      const first = from === undefined ? tips.get(ref) : resolve(from);
      const parents = [first, merge === undefined ? undefined : resolve(merge)].filter(
        (parent): parent is string => parent !== undefined
      );
      const id = writeObject(
        work,
        "commit",
        [
          `tree ${tree}`,
          ...parents.map((parent) => `parent ${parent}`),
          `author ${name} <${email}> 0 +0000`,
          `committer ${name} <${email}> 0 +0000`,
          "",
          `${message}\n`,
        ].join("\n")
      );
      ids.push(id);
      tips.set(ref, id);
    }
    for (const [ref, tip] of tips) setRef(ref, tip);
    for (const [ref, to] of Object.entries(refs)) setRef(ref, resolve(to));
    for (const ref of discard) setRef(ref, null);
    return ids;
  };
  const main = "refs/heads/main";
  const featureRef = "refs/heads/feature";
  const lostRef = "refs/heads/lost";
  const syncRef = "refs/heads/sync";
  const [first, feature, second, merged, pull, lost, , synced] = await importCommits(
    [
      { ref: main, message: "first" },
      { ref: featureRef, message: "feature", from: ":1" },
      { ref: main, message: "second", from: ":1" },
      { ref: main, message: "merge feature", from: ":3", merge: ":2" },
      { ref: "refs/pull/7/head", message: "pull request head", from: ":3" },
      { ref: lostRef, message: "never pushed anywhere the mirror reads", from: ":1" },
      { ref: syncRef, message: "sync work", from: ":1" },
      { ref: "refs/pull/8/head", message: "merge main", from: ":7", merge: ":4" },
    ],
    { discard: [featureRef, lostRef, syncRef] }
  );
  assert(first && feature && second && merged && pull && lost && synced);
  const remote = `file://${work}`;
  return {
    root,
    remote,
    git: systemGit(env),
    importCommits,
    first,
    second,
    feature,
    merged,
    pull,
    lost,
    synced,
  };
}

/**
 * A stand-in for the test origin and its git, for a row whose facts are not the mirror's
 * ancestry: it answers each git call of a mirror refresh at once, with main one commit long
 * (`main`) and every commit asked about held. A real origin and mirror start about ten git
 * processes a refresh, which on a busy machine took seconds of a row's time.
 */
export function standInOrigin() {
  const [main, pull, synced] = ["1".repeat(40), "7".repeat(40), "8".repeat(40)] as const;
  const git: Git = async (args, _signal, input = "") => {
    const asked = input.split("\n").filter((line) => line !== "");
    let stdout = "";
    if (args.includes("clone")) {
      // A clone leaves HEAD in the mirror, so a later refresh fetches into it.
      const directory = args.at(-1) ?? "";
      mkdirSync(directory, { recursive: true });
      writeFileSync(join(directory, "HEAD"), "ref: refs/heads/main\n");
    } else if (args.includes("symbolic-ref")) stdout = "main\n";
    else if (args.includes("for-each-ref")) {
      // With %(HEAD) in the format, a star marks the branch that HEAD names.
      const current = args.some((arg) => arg.includes("%(HEAD)")) ? "* " : "";
      stdout = `${current}${main} refs/heads/main\n`;
    } else if (args.includes("cat-file")) {
      stdout = asked.map((commit) => `${commit} commit\n`).join("");
    } else if (args.includes("rev-list")) {
      stdout = [...new Set([main, ...asked])].map((commit) => `${commit}\n`).join("");
    }
    return { code: 0, stdout, stderr: "" };
  };
  return { git, remote: "file:///no-origin", main, pull, synced };
}
