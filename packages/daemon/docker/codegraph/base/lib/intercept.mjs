// intercept: what the image's codegraph launcher runs, under the pod's build lock, in place of CodeGraph's full build
// (init, index, install with its init flag) in a checkout of a listed repository. No full build runs there:
//   init with an index passes to CodeGraph, which only warns; init without one runs prepare.
//   index runs prepare when the index is missing or of another extraction or schema version, else stock sync.
//   install with its init flag runs prepare first, then install, whose init then only warns; without a usable base it
//   runs install without its init flag.
// Each outcome prints one state line on stderr.
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { dbExists } from "./check.mjs";
import { loadConfig } from "./config.mjs";
import { cowChildEnv, openDatabase } from "./cow.mjs";
import { codegraphCli, engineRoot, readEngine } from "./engine.mjs";
import { classify } from "./origin.mjs";
import { EXIT, localSources, prepare, stateLine } from "./prepare.mjs";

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

// Runs stock CodeGraph with the shared-page layer preloaded where it is installed, as the image's launcher does, so it
// reads and writes a pointer as the index it is.
function passthrough(args, env) {
  const result = spawnSync(codegraphCli(env), args, { stdio: "inherit", env: cowChildEnv(env) });
  if (result.error) {
    process.stderr.write(`codegraph: cannot run ${codegraphCli(env)}: ${result.error.message}\n`);
    return 127;
  }
  return result.status ?? 128 + (os.constants.signals[result.signal] || 0);
}

function indexVersions(db) {
  try {
    const handle = openDatabase(db, { readOnly: true });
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
  const positional = rest.find((arg) => !arg.startsWith("-"));
  const root = command === "install" ? process.cwd() : path.resolve(positional ?? process.cwd());
  let where;
  try {
    where = classify(root, localSources(env, loadConfig(env)), env);
  } catch {
    return passthrough(args, env);
  }
  if (where.state !== "listed" || !["init", "index", "install"].includes(command))
    return passthrough(args, env);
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
