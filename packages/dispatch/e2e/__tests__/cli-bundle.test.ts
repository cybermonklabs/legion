/** The run's one bundle of the `dispatch` command (`e2e/cli-bundle.ts`), which `runDispatch`
 *  (`e2e/dispatch-cli.ts`) starts in place of the command's TypeScript entry.
 *
 *  The browser suite's rows assert what the command prints, so the bundle must answer as the entry
 *  it was built from answers. The first row builds the bundle as `globalSetup` builds it, through
 *  `openCliBundle` and from `dispatchEntry`, the entry `globalSetup` hands it, and starts the
 *  bundle and the entry each under a HOME of its own with the variables `runDispatch` gives a
 *  command. Both print the same `dispatch artifact --help` and exit 0, and both refuse a flag
 *  `dispatch artifact` does not take with the same exit 2, the same stdout and the same stderr. A
 *  bundle built from any other entry, an older one among them, prints another help or another
 *  list of the flags it takes, and fails there. The bundle's start leaves its HOME empty: Bun
 *  writes no transpiler cache for a bundle, which is why the run names none. Then the row calls
 *  the function `globalSetup` hands Playwright, and reads the directory and the variable gone,
 *  which gives a later command its TypeScript entry again.
 *
 *  The second row bundles an entry that does not build: the setup throws with bun's own words and
 *  leaves no directory and no variable, so such a run stops before its rows rather than starting
 *  them on the TypeScript entry.
 *
 *  The third row runs with no `bun` on its `PATH`, as `e2e/visual-run.sh`'s container does:
 *  `openCliBundle` resolves, prints one line to stderr, leaves `DISPATCH_E2E_CLI_BUNDLE` unset
 *  and no directory behind, and returns a cleanup that removes nothing; beside it, a build that
 *  bun refuses because its entry does not exist (whose own stderr says `ENOENT`) still rejects as
 *  now.
 *
 *  No row starts a Dispatch: the command answers `--help` and refuses a flag before it calls
 *  one, and the URL it is given names a host under `.invalid`, which never resolves (RFC 2606).
 *  Each `bun build` is the one `openCliBundle` starts, so it runs outside `runBounded`, a stated
 *  edge of `bounded-subprocess.ts`. */
import { expect, spyOn, test } from "bun:test";
import { existsSync, readdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";

import { cliBundleVariable, cliScript, openCliBundle } from "../cli-bundle";
import { cliEnvironment, cliSession, dispatchEntry } from "../dispatch-cli";
import { rowLimit, runBounded } from "./bounded-subprocess";

/** This file's temporary directory, where `openCliBundle` makes the run's directory. Nothing else
 *  of the file is made there, so the directory a setup leaves behind is the one entry it holds. */
const runRoot = temporaryTmpdir("cli-bundle-run");

/** The HOMEs of the command's starts and the broken entry's directory, made under the caller's
 *  temporary directory rather than `runRoot`, since the maker reads that directory as it is
 *  called, before the file's `TMPDIR` is set. */
const directories = temporaryDirectories("cli-bundle");

/** A flag `dispatch artifact` does not take, which the command refuses as a usage error. */
const unknownFlag = "--no-such-flag";

/** Starts `script` once with `args`, as `runDispatch` starts the command: a fresh Bun with `home`
 *  as its HOME, its state directory and its working directory, and the variables `runDispatch`
 *  writes (`cliEnvironment`). The Dispatch it names never resolves, since no start here calls
 *  one. */
function start(script: string, args: readonly string[], home: string) {
  return runBounded({
    argv: [process.execPath, script, ...args],
    bound: "short",
    cwd: home,
    env: cliEnvironment(home, {
      session: cliSession,
      token: "cli-bundle-row",
      url: "http://dispatch.invalid",
    }),
    from: import.meta.url,
  });
}

test(
  "the run's bundle of the dispatch command answers a help and an unknown flag as its TypeScript entry does, and the run's cleanup removes the bundle and its variable",
  async () => {
    const runEnv: NodeJS.ProcessEnv = {};
    const close = await openCliBundle(dispatchEntry, runEnv);
    const bundle = runEnv[cliBundleVariable] ?? "";
    try {
      // The bundle is one file in a directory of the run's own under the temporary directory, and
      // it is what a command of the run starts; a caller with no bundle starts the entry.
      expect(dirname(dirname(bundle))).toBe(runRoot);
      expect(cliScript(dispatchEntry, runEnv)).toBe(bundle);
      expect(cliScript(dispatchEntry, {})).toBe(dispatchEntry);

      // 1. The help: the same text from both, which exit 0 and print nothing on stderr. The
      // bundle's start writes nothing into its HOME, a transpiler cache included.
      const helpHome = directories("bundle-help");
      const help = ["artifact", "--help"];
      const [bundled, entered] = await Promise.all([
        start(bundle, help, helpHome),
        start(dispatchEntry, help, directories("entry-help")),
      ]);
      expect({ code: entered.code, stderr: entered.stderr }, entered.named).toEqual({
        code: 0,
        stderr: "",
      });
      expect(entered.stdout, entered.named).not.toBe("");
      expect(
        { code: bundled.code, stdout: bundled.stdout, stderr: bundled.stderr },
        bundled.named
      ).toEqual({ code: entered.code, stdout: entered.stdout, stderr: entered.stderr });
      expect(readdirSync(helpHome)).toEqual([]);

      // 2. The usage error: the entry refuses the flag, exit 2 and naming it, and the bundle
      // refuses it with the same exit, stdout and stderr.
      const refusal = ["artifact", unknownFlag];
      const [bundledRefusal, enteredRefusal] = await Promise.all([
        start(bundle, refusal, directories("bundle-refusal")),
        start(dispatchEntry, refusal, directories("entry-refusal")),
      ]);
      expect(enteredRefusal.code, enteredRefusal.named).toBe(2);
      expect(enteredRefusal.stdout, enteredRefusal.named).toContain(unknownFlag);
      expect(
        {
          code: bundledRefusal.code,
          stdout: bundledRefusal.stdout,
          stderr: bundledRefusal.stderr,
        },
        bundledRefusal.named
      ).toEqual({
        code: enteredRefusal.code,
        stdout: enteredRefusal.stdout,
        stderr: enteredRefusal.stderr,
      });
    } finally {
      close();
    }

    // The run's cleanup removed the directory and the variable, so a command started now runs
    // the TypeScript entry.
    expect(existsSync(dirname(bundle))).toBe(false);
    expect(readdirSync(runRoot)).toEqual([]);
    expect(runEnv[cliBundleVariable]).toBeUndefined();
    expect(cliScript(dispatchEntry, runEnv)).toBe(dispatchEntry);
  },
  rowLimit("short", { atOnce: ["short", "short"] }, { atOnce: ["short", "short"] })
);

test(
  "an entry that does not bundle stops the run's setup with bun's own words, and leaves no directory and no variable",
  async () => {
    const entry = join(directories("broken-entry"), "dispatch.ts");
    writeFileSync(entry, 'import { missing } from "./no-such-module";\nconsole.log(missing);\n');
    const runEnv: NodeJS.ProcessEnv = {};

    const refused = await openCliBundle(entry, runEnv).then(
      () => "the bundle built",
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );

    expect(refused).toContain(entry);
    expect(refused).toContain('Could not resolve: "./no-such-module"');
    expect(readdirSync(runRoot)).toEqual([]);
    expect(runEnv).toEqual({});
  },
  rowLimit("short")
);

test(
  "when PATH holds no bun, setup prints one line to stderr and leaves no bundle or directory, while a missing entry still stops setup",
  async () => {
    const emptyPath = directories("no-bun-path");
    const runEnv: NodeJS.ProcessEnv = { PATH: emptyPath };
    const lines: string[] = [];
    const errors = spyOn(console, "error").mockImplementation((...args: unknown[]) => {
      lines.push(args.map(String).join(" "));
    });
    let close: (() => void) | undefined;
    try {
      close = await openCliBundle(dispatchEntry, runEnv);
    } finally {
      errors.mockRestore();
    }

    expect(runEnv[cliBundleVariable]).toBeUndefined();
    expect(cliScript(dispatchEntry, runEnv)).toBe(dispatchEntry);
    expect(readdirSync(runRoot)).toEqual([]);
    expect(lines).toHaveLength(1);
    const line = lines[0] ?? "";
    expect(line).not.toContain("\n");
    expect(line).toContain("e2e/cli-bundle.ts:");
    expect(line).toContain("no bun on its PATH");
    expect(line).toContain("TypeScript entry");

    close();
    expect(existsSync(emptyPath)).toBe(true);
    expect(runEnv).toEqual({ PATH: emptyPath });
    expect(readdirSync(runRoot)).toEqual([]);

    // A missing entry makes `bun build` itself fail (and print `ENOENT` for a missing directory),
    // which must still reject rather than taking the no-`bun` fallback.
    const missingEntry = join(directories("missing-entry"), "no-such-dir", "dispatch.ts");
    const missingEnv: NodeJS.ProcessEnv = {};
    const refused = await openCliBundle(missingEntry, missingEnv).then(
      () => "the bundle built",
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    expect(refused).toContain(missingEntry);
    expect(readdirSync(runRoot)).toEqual([]);
    expect(missingEnv).toEqual({});
  },
  rowLimit("short", "short")
);
