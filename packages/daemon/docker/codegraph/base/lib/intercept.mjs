// intercept: what the image's codegraph launcher runs, under the pod's build lock, for every full build (init, index,
// install with its init flag) when codegraph-base is installed. It decides there, just before CodeGraph would run,
// whether the checkout is listed (admit below). In an unlisted checkout it reads the list once more, the final
// admission read, from the buckets as admit's refresh reads it (the newest held list when no bucket can be read), since
// the bucket or another refresh may have a newer list meanwhile; then it execs CodeGraph's CLI with the command as
// given. In a listed checkout, or any directory in it, CodeGraph never gets init or index:
//   init with an index says present; init without one runs prepare.
//   index runs prepare when the index is missing or of another extraction or schema version, else stock sync.
//   install with its init flag runs prepare when there is no index, then install without its init flag.
// An index is a database with CodeGraph's schema (indexReady): prepare replaces any other file in its place. The
// command line is read as CodeGraph 1.6.4 and its parser, commander 14.0.3, read it (commandOf, pathOf, installFlags).
// Before a read in a checkout without an index, the launcher runs intercept's init with CODEGRAPH_BASE_INTERCEPT_READ=1:
// then an unlisted checkout runs nothing. Each outcome in a listed checkout prints one state line on stderr.
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { noteNamed } from "./census.mjs";
import { indexReady } from "./check.mjs";
import { loadConfig } from "./config.mjs";
import { codegraphCli, engineRoot, readEngine } from "./engine.mjs";
import { readReceipts, withdrawnOf } from "./marks.mjs";
import { ClassifyError, classify } from "./origin.mjs";
import { localSources } from "./podstore.mjs";
import { EXIT, GITIGNORE, prepare, receiptFor, refreshSources, stateLine } from "./prepare.mjs";
import { errorReason } from "./reason.mjs";
import { pausePoint } from "./testhooks.mjs";

// The longest that each bucket's read of the list may take when a full build or a read without an index refreshes it.
export const REFRESH_TIMEOUT_MS = 3000;

// Whether dir's checkout is listed, as R10 decides before a full build: classify with the local lists (the baked copy
// and the copy held in the pod store); for a checkout they do not name whose origin names a repository, refresh the
// list from the buckets (the pod's region first) and classify again. An unreadable bucket leaves the newest local
// list. Returns classify's result; throws ClassifyError as classify does.
export async function admit(dir, env = process.env) {
  const where = classify(dir, localSources(env, loadConfig(env)), env);
  if (where.state === "listed" || !where.repo) return where;
  let refreshed;
  try {
    refreshed = await refreshSources(env, { timeoutMs: REFRESH_TIMEOUT_MS });
  } catch {
    // A refresh that fails outright decides nothing: the local lists stand, as for an unreadable bucket.
    return where;
  }
  return classify(dir, refreshed.sources, env);
}

// The list at the final admission read: the same refresh as admit's (the pod region's bucket first, each bucket's read
// within REFRESH_TIMEOUT_MS), which keeps the newest of the bucket's, the held and the baked list and never installs an
// older revision; the newest local list when the refresh fails outright.
async function finalSources(env) {
  try {
    return (await refreshSources(env, { timeoutMs: REFRESH_TIMEOUT_MS })).sources;
  } catch {
    return localSources(env, loadConfig(env));
  }
}

const COLOR = new Set(["--color", "--no-color"]);

// The command as CodeGraph 1.6.4 reads it: it drops every --color and --no-color from its command line
// (bin/codegraph.js:119), then commander reads one -- before the command as the end of the options (--color=... before
// the command is an option, which CodeGraph refuses). at is the command's index in args; rest, its arguments without
// the color flags.
export function commandOf(args) {
  let at = 0;
  while (at < args.length && (COLOR.has(args[at]) || args[at].startsWith("--color="))) at++;
  if (args[at] === "--") {
    at++;
    while (at < args.length && COLOR.has(args[at])) at++;
  }
  return { at, command: args[at], rest: args.slice(at + 1).filter((arg) => !COLOR.has(arg)) };
}

// commander's negativeNumberArg: an operand, not an option, for a command without a digit option (init, index).
const NEGATIVE = /^-(\d+|\d*\.\d+)(e[+-]?\d+)?$/;

// The path that init or index works on, as commander gives their [path] operand (none of their options takes a value):
// the first argument that is not an option, or the argument after the first --, whatever it is, past the color flags
// that CodeGraph drops. null: none, and CodeGraph works on the working directory.
export function pathOf(rest) {
  const words = rest.filter((arg) => !COLOR.has(arg));
  for (let i = 0; i < words.length; i++) {
    const arg = words[i];
    if (arg === "--") return words[i + 1] ?? null;
    if (arg.length > 1 && arg[0] === "-" && !NEGATIVE.test(arg)) continue;
    return arg;
  }
  return null;
}

// install's arguments as commander reads them (the launcher's flags()), past the color flags that CodeGraph drops:
// { init, without }. init: whether install runs its init: they hold its init flag (-i, alone or in a group of one-letter
// flags, or --init), and neither --refresh nor a --print-config whose last value is not "", since bin/codegraph.js's
// install action returns for each of those before it reads the flag. without: the same arguments with the flag and the
// color flags taken out. --target, --location, --print-config, and a group that ends in t or l, take the next argument
// as their value, whatever it is (--print-config=VALUE, the same value); in a group, t or l takes the rest of the group.
// After a -- that no option takes, every argument is an operand.
export function installFlags(rest) {
  const words = rest.filter((arg) => !COLOR.has(arg));
  const without = [];
  let init = false;
  let refresh = false;
  let printConfig = "";
  // The option whose value the next argument is, or null.
  let value = null;
  for (let i = 0; i < words.length; i++) {
    const arg = words[i];
    if (value) {
      if (value === "--print-config") printConfig = arg;
      without.push(arg);
      value = null;
    } else if (arg === "--") {
      without.push(...words.slice(i));
      break;
    } else if (arg === "--init") {
      init = true;
    } else if (arg === "--refresh") {
      refresh = true;
      without.push(arg);
    } else if (arg.startsWith("--print-config=")) {
      printConfig = arg.slice("--print-config=".length);
      without.push(arg);
    } else if (arg === "--target" || arg === "--location" || arg === "--print-config") {
      without.push(arg);
      value = arg;
    } else if (arg.length > 1 && arg[0] === "-" && arg[1] !== "-") {
      let kept = "";
      for (let j = 1; j < arg.length; j++) {
        if (arg[j] === "t" || arg[j] === "l") {
          kept += arg.slice(j);
          value = j === arg.length - 1 ? `-${arg[j]}` : null;
          break;
        }
        if (arg[j] === "i") init = true;
        else kept += arg[j];
      }
      if (kept) without.push(`-${kept}`);
    } else {
      without.push(arg);
    }
  }
  return { init: init && !refresh && printConfig === "", without };
}

export function hasInit(rest) {
  return installFlags(rest).init;
}

export function withoutInit(rest) {
  return installFlags(rest).without;
}

// CodeGraph 1.6.4's --local-only on an index (directory.js makeGitignoreLocalOnly): the index directory's .gitignore
// becomes "*\n", which ignores itself too, unless it holds rules of the user's own or Git tracks it.
function localOnly(indexDir) {
  const file = path.join(indexDir, ".gitignore");
  let existing = null;
  try {
    existing = fs.readFileSync(file, "utf8").replace(/\r\n/g, "\n");
  } catch {}
  if (existing === "*\n") return;
  if (existing !== null) {
    const stale =
      existing.trimStart().startsWith("# CodeGraph data files") &&
      !existing.split("\n").some((line) => line.trim() === "*");
    if (existing !== GITIGNORE && !stale) return;
    const tracked = spawnSync("git", ["ls-files", "--error-unmatch", "--", ".gitignore"], {
      cwd: indexDir,
      stdio: "ignore",
      timeout: 10_000,
    });
    if (tracked.status === 0) return;
  }
  fs.writeFileSync(file, "*\n");
}

function passthrough(args, env) {
  const result = spawnSync(codegraphCli(env), args, { stdio: "inherit", env });
  if (result.error) {
    process.stderr.write(`codegraph: cannot run CodeGraph's CLI: ${errorReason(result.error)}\n`);
    return 127;
  }
  return result.status ?? 128 + (os.constants.signals[result.signal] || 0);
}

// Runs CodeGraph's CLI with args in place of this process (exec(2), keeping its PID), so the CLI is the build lock
// helper's own child, as it was before intercept: the helper's signals, its record in the lock file and its wait reach
// CodeGraph itself. Returns only when the CLI cannot run.
function execStock(args, env) {
  const cli = codegraphCli(env);
  try {
    fs.accessSync(cli, fs.constants.X_OK);
  } catch (error) {
    process.stderr.write(`codegraph: cannot run CodeGraph's CLI: ${errorReason(error)}\n`);
    return 127;
  }
  // process.execve (Node 22.15 and later) aborts this process when exec(2) fails, hence the check above.
  if (typeof process.execve === "function") process.execve(cli, [cli, ...args], env);
  return passthrough(args, env);
}

function indexVersions(db) {
  try {
    const handle = new DatabaseSync(db, { readOnly: true });
    try {
      const extraction = handle
        .prepare("SELECT value FROM project_metadata WHERE key = 'indexed_with_extraction_version'")
        .get();
      const schema = handle.prepare("SELECT MAX(version) AS version FROM schema_versions").get();
      return {
        extraction: extraction ? Number(extraction.value) : null,
        schema: schema?.version ?? null,
      };
    } finally {
      handle.close();
    }
  } catch {
    return { extraction: null, schema: null };
  }
}

// Whether the checkout's index came from a generation that the pod has read withdrawn (after a read of the marks when
// they are older than one hour): the receipt of its database in place (receiptFor), or each ready record of a receipt
// file that names no database in place. An unreadable receipt or mark is no withdrawal here: read refuses at release.
async function withdrawnReceipt(indexDir, env) {
  try {
    return Boolean(await withdrawnOf(readReceipts(indexDir, receiptFor(indexDir)), env));
  } catch {
    return false;
  }
}

export async function intercept(args, env = process.env) {
  const { at, command, rest } = commandOf(args);
  const forRead = Boolean(env.CODEGRAPH_BASE_INTERCEPT_READ);
  const install = command === "install" ? installFlags(rest) : null;
  if (!(command === "init" || command === "index" || install?.init))
    return forRead ? EXIT.error : execStock(args, env);
  // install runs init on the working directory; init and index, on their path or the working directory. Either may be
  // a directory below the checkout's top level, which is the checkout that admit reads.
  const operand = install ? null : pathOf(rest);
  const root = operand === null ? process.cwd() : path.resolve(operand);
  let where;
  try {
    where = await admit(root, env);
  } catch (error) {
    if (!(error instanceof ClassifyError)) throw error;
    return forRead ? EXIT.error : execStock(args, env);
  }
  // A checkout that no list names, also after the refresh: before a read, nothing runs. Before a full build, the final
  // admission read (c-r10-list): the bucket may have a newer list since admit read it, or another refresh (a pod step,
  // or a build that held the lock before this one) may have installed one, so the list decides once more, just before
  // CodeGraph runs: the bucket's, refreshed as admit refreshes it, or the newest held list when no bucket can be read.
  if (where.state !== "listed") {
    if (forRead) return EXIT.unlisted;
    await pausePoint("final-admission", env);
    try {
      where = classify(root, await finalSources(env), env);
    } catch (error) {
      if (!(error instanceof ClassifyError)) throw error;
      return execStock(args, env);
    }
    if (where.state !== "listed") return execStock(args, env);
  }
  // Every path below prints a state line for this checkout; the census compares the checkouts it reads with them.
  noteNamed(env, where.root, where.repositoryId, "state-line");
  const { engine, hash } = readEngine(engineRoot(env), env);
  const say = (state) =>
    process.stderr.write(`${stateLine({ state, repo: where.repo, engineHash: hash })}\n`);
  const db = path.join(where.indexDir, "codegraph.db");
  const prepared = async () => {
    const receipt = await prepare(where.root, env);
    process.stderr.write(
      `${stateLine({ ...receipt, repo: receipt.repo ?? where.repo, engineHash: receipt.engineHash ?? hash })}\n`
    );
    return receipt;
  };
  // An index that came from a withdrawn generation (R20) gets the pod step again, with another base.
  const withdrawn = indexReady(db) && (await withdrawnReceipt(where.indexDir, env));
  if (withdrawn) say("base-withdrawn");

  // The options before any --: after it, --local-only would be the path.
  const options = rest.includes("--") ? rest.slice(0, rest.indexOf("--")) : rest;
  if (command === "init") {
    let state = "present";
    if (indexReady(db) && !withdrawn) say(state);
    else state = (await prepared()).state;
    if ((state === "present" || state === "ready") && options.includes("--local-only"))
      localOnly(where.indexDir);
    return state === "present" ? 0 : (EXIT[state] ?? 2);
  }
  if (command === "index") {
    const versions = indexReady(db) && !withdrawn ? indexVersions(db) : null;
    if (
      versions &&
      versions.extraction === engine.extraction &&
      versions.schema === engine.schema
    ) {
      say("synced");
      return passthrough(["sync", where.root], env);
    }
    const receipt = await prepared();
    return EXIT[receipt.state] ?? 2;
  }
  // install with its init flag: the index first, then install without the flag, whose init would work on the working
  // directory, which may be below the checkout's top level. The color flags keep their meaning wherever they stand.
  let receipt = null;
  if (indexReady(db) && !withdrawn) say("present");
  else receipt = await prepared();
  const colors = args.slice(at + 1).filter((arg) => COLOR.has(arg));
  const code = passthrough([...args.slice(0, at + 1), ...colors, ...install.without], env);
  if (!receipt || receipt.state === "ready" || code !== 0) return code;
  return EXIT[receipt.state] ?? 2;
}
