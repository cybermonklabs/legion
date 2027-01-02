// intercept: what the image's codegraph launcher runs, under the pod's build lock, for every full build (init, index,
// install with its init flag) when codegraph-base is installed. It decides there, just before CodeGraph would run,
// whether the checkout is listed (admit below). In an unlisted checkout it execs CodeGraph's CLI with the command as
// given. In a listed checkout no full build runs:
//   init with an index passes to CodeGraph, which only warns; init without one runs prepare.
//   index runs prepare when the index is missing or of another extraction or schema version, else stock sync.
//   install with its init flag runs prepare first, then install, whose init then only warns; without a usable base it
//   runs install without its init flag.
// Before a read in a checkout without an index, the launcher runs intercept's init with CODEGRAPH_BASE_INTERCEPT_READ=1:
// then an unlisted checkout runs nothing. Each outcome in a listed checkout prints one state line on stderr.
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { dbExists } from "./check.mjs";
import { loadConfig } from "./config.mjs";
import { codegraphCli, engineRoot, readEngine } from "./engine.mjs";
import { ClassifyError, classify } from "./origin.mjs";
import { EXIT, localSources, prepare, refreshSources, stateLine } from "./prepare.mjs";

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

// The command as CodeGraph 1.6.4 reads it: past --color, --no-color (and --color=... before the command) and one --.
export function commandOf(args) {
  let at = 0;
  while (
    at < args.length &&
    (args[at] === "--color" || args[at] === "--no-color" || args[at].startsWith("--color="))
  )
    at++;
  if (args[at] === "--") at++;
  while (at < args.length && (args[at] === "--color" || args[at] === "--no-color")) at++;
  return { command: args[at], rest: args.slice(at + 1) };
}

// install's arguments without its init flag, read as commander reads them (the launcher's flags()): the argument after
// --target, --location, --print-config, or a group ending in -t or -l, is a value; in a group, t or l takes the rest.
export function withoutInit(args) {
  const out = [];
  let value = false;
  let ended = false;
  for (const arg of args) {
    if (value || ended) {
      out.push(arg);
      value = false;
      continue;
    }
    if (arg === "--") {
      ended = true;
      out.push(arg);
      continue;
    }
    if (arg === "--init") continue;
    if (["--target", "--location", "--print-config"].includes(arg)) {
      value = true;
      out.push(arg);
      continue;
    }
    if (/^-[^-]/.test(arg)) {
      let group = "";
      const letters = arg.slice(1);
      for (let i = 0; i < letters.length; i++) {
        const letter = letters[i];
        if (letter === "t" || letter === "l") {
          group += letters.slice(i);
          if (i === letters.length - 1) value = true;
          break;
        }
        if (letter !== "i") group += letter;
      }
      if (group) out.push(`-${group}`);
      continue;
    }
    out.push(arg);
  }
  return out;
}

function passthrough(args, env) {
  const result = spawnSync(codegraphCli(env), args, { stdio: "inherit", env });
  if (result.error) {
    process.stderr.write(`codegraph: cannot run ${codegraphCli(env)}: ${result.error.message}\n`);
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
    process.stderr.write(`codegraph: cannot run ${cli}: ${error.message}\n`);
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

export async function intercept(args, env = process.env) {
  const { command, rest } = commandOf(args);
  const forRead = Boolean(env.CODEGRAPH_BASE_INTERCEPT_READ);
  if (!["init", "index", "install"].includes(command))
    return forRead ? EXIT.error : execStock(args, env);
  const positional = rest.find((arg) => !arg.startsWith("-"));
  const root = command === "install" ? process.cwd() : path.resolve(positional ?? process.cwd());
  let where;
  try {
    where = await admit(root, env);
  } catch (error) {
    if (!(error instanceof ClassifyError)) throw error;
    return forRead ? EXIT.error : execStock(args, env);
  }
  // A checkout that no list names, also after the refresh: CodeGraph runs the command as given; before a read, nothing.
  if (where.state !== "listed") return forRead ? EXIT.unlisted : execStock(args, env);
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

  if (command === "init") {
    if (dbExists(db)) {
      say("present");
      return passthrough(args, env);
    }
    const receipt = await prepared();
    if (receipt.state === "ready" && rest.includes("--local-only"))
      fs.writeFileSync(path.join(where.indexDir, ".gitignore"), "*\n");
    return EXIT[receipt.state] ?? 2;
  }
  if (command === "index") {
    const versions = dbExists(db) ? indexVersions(db) : null;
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
  // install with its init flag (the launcher routes no other install here).
  let receipt = null;
  if (!dbExists(db)) receipt = await prepared();
  else say("present");
  if (!receipt || receipt.state === "ready") return passthrough(args, env);
  const code = passthrough(
    [...args.slice(0, args.length - rest.length), ...withoutInit(rest)],
    env
  );
  return code === 0 ? (EXIT[receipt.state] ?? 2) : code;
}
