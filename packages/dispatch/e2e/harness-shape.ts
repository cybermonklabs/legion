/** A run's stacks on a named data shape: with
 *  `DISPATCH_E2E_SHAPE=<name>`, each stack's Dispatch server starts on a clone of the shape's
 *  template, a database `dispatch-seed` makes from the server's one migrated template, and no row
 *  resets it (`freshDatabase`, `e2e/test.ts`).
 *
 *  Every step of that is `dispatch-seed`'s, run here as a process, and none is this module's own
 *  statement to the database: the template step (`--counts <file> --template-on <server url>
 *  --shape <name> --template-out <file> --subjects <file>`) finds or makes the shape's template on
 *  a server, and the clone step (`--clone-from <template> --database-url <url> --replace`) drops
 *  the stack's database and makes it a copy of that template, before the stack's server starts.
 *  `packages/envoy/cmd/dispatch-seed` (`template.go`, `clone.go`) says what each step does on the
 *  server and what it prints. Every line the seed writes is copied onto this process's stderr, the
 *  harness's own lines' stream, so a run's log holds the migrated template line and each
 *  `shape-seed {json}` line, and `e2e/harness-up.ts`'s standard output stays its exports alone.
 *
 *  Where each step runs is the pool's and the provider's: the binaries provider runs the template
 *  step on its template cluster, inside `makeTemplate`, and each stack takes that cluster's data
 *  directory (`stackDataDirectory`); a run of one stack against a `DATABASE_URL` it was given runs
 *  the template step on that URL's server, where a second run finds the template again; and the
 *  pool runs the clone step into each stack's database (`e2e/harness-postgres.ts`,
 *  `e2e/harness-pool.ts`). The image provider is refused under a shape
 *  (`stackPostgres`, `e2e/harness-postgres.ts`).
 *
 *  The template step writes the shape's subjects file on every run, found or made, since every
 *  value of it is a function of the counts. Each stack carries its path in
 *  `DISPATCH_E2E_SHAPE_SUBJECTS` beside `DISPATCH_E2E_SHAPE`, where `shapeSubjects()` and
 *  `stackSubjectsFile` read it, and the shape's roster, which Dispatch holds
 *  only as the fake Envoy's session list, is loaded into the stack's fake listener by
 *  `loadShapeRoster`. */

import { execFile } from "node:child_process";
import { accessSync, constants, readFileSync, renameSync, statSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import type { Stream, Writable } from "node:stream";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import type { FakeSession } from "./agents";
import type { Stack } from "./harness-pool";
import { harnessPort, harnessVariables, stackValue } from "./harness-ports";
import { Interrupted, Supervisor, startRefusal, watchOutput } from "./local-instance-support";
import { isShapeName, type ShapeName, shapeCountsJson, shapeNames } from "./shapes";
import { member } from "./shapes/read";

const execFileAsync = promisify(execFile);

/** The shape every stack of the run starts on, by its name in `e2e/shapes.ts`. */
export const shapeVariable = "DISPATCH_E2E_SHAPE";
/** The variable that names the subjects file of the shape a stack runs on, which the pool sets
 *  beside `DISPATCH_E2E_SHAPE` (e2e/harness-shape.ts). */
export const shapeSubjectsVariable = "DISPATCH_E2E_SHAPE_SUBJECTS";
/** A built `dispatch-seed` every step of the run executes in place of the one the run builds
 *  (`seedExecutable`), as `e2e/run-server.sh` takes `DISPATCH_E2E_SERVER_BIN` for the server. */
export const seedBinVariable = "DISPATCH_E2E_SEED_BIN";
/** A counts file the template step takes in place of the shape's own counts, so a run can seed a
 *  shape whose counts differ from the module's. */
export const shapeCountsVariable = "DISPATCH_E2E_SHAPE_COUNTS";

/** packages/envoy, the Go module `dispatch-seed` runs in. */
const envoyDirectory = fileURLToPath(new URL("../../envoy", import.meta.url));

/** The shape's template a template step found or made: its name, which the clone step copies,
 *  the subjects file the step wrote, and the `dispatch-seed` executable it ran, which each clone
 *  step of the run runs too. */
export interface ShapeTemplate {
  readonly shape: ShapeName;
  readonly template: string;
  readonly subjects: string;
  readonly seed: string;
}

/** A live shared hold, retained until every clone sharing its stdin descriptor has exited. */
export interface HeldShapeTemplate extends ShapeTemplate {
  readonly holderPid: number;
  readonly leaseInput: Writable;
  readonly slotHolder: string;
  assertHeld(): void;
  release(): Promise<void>;
}

/** The shape `env`'s stack names in `DISPATCH_E2E_SHAPE`, or undefined where it names none. A
 *  value that is no shape of `e2e/shapes.ts` is refused, naming the shapes. It reads the stack's
 *  own variables (`stackValue`), so a Playwright worker reads the shape its stack started on and
 *  the pool the one its caller named. */
export function namedShape(env: NodeJS.ProcessEnv = process.env): ShapeName | undefined {
  const given = (stackValue(env, shapeVariable) ?? "").trim();
  if (given === "") return undefined;
  if (!isShapeName(given)) {
    throw new Error(
      `The Dispatch e2e harness cannot start: ${shapeVariable}=${JSON.stringify(given)} names no ` +
        `shape; the shapes are ${shapeNames.join(", ")}.`
    );
  }
  return given;
}

/** The `dispatch-seed` executable the steps of the run whose directory is `dir` run: the one
 *  `DISPATCH_E2E_SEED_BIN` names, made absolute against this process's directory, else the one
 *  `go build` makes into `dir` from packages/envoy. The template step asks for it once in a run,
 *  and each clone step runs the executable the template step ran (`ShapeTemplate`), so a run
 *  builds the seed once. The build stamps no version control information, as `go run` stamps
 *  none, so its digest, which names the shape's template, moves with the seed's code and not with
 *  the commit. A `DISPATCH_E2E_SEED_BIN` that names no executable file is refused. */
async function seedExecutable(
  env: NodeJS.ProcessEnv,
  dir: string,
  signal: AbortSignal | undefined
): Promise<string> {
  const given = (env[seedBinVariable] ?? "").trim();
  if (given === "") {
    const built = join(dir, "dispatch-seed");
    await runInEnvoy(
      ["go", "build", "-buildvcs=false", "-o", built, "./cmd/dispatch-seed"],
      env,
      "the go build of dispatch-seed",
      signal
    );
    return built;
  }
  const path = resolve(given);
  try {
    accessSync(path, constants.X_OK);
    if (statSync(path).isFile()) return path;
  } catch {
    // Refused below, as a path that is not there or that this user may not execute.
  }
  throw new Error(
    `The Dispatch e2e harness cannot start: ${seedBinVariable}=${given} is not an executable file.`
  );
}

/** Runs `argv` in packages/envoy with `env`, as the leader of a process group of its own, and
 *  copies everything it writes onto this process's stderr. `signal` stops the whole group, a `go`
 *  command and what it started both, and the run then reads as interrupted; a `signal` that has
 *  already aborted starts nothing and reads as interrupted at once. A step that exits non-zero is
 *  refused, naming it (`what`) and quoting its last lines. */
async function runInEnvoy(
  argv: readonly string[],
  env: NodeJS.ProcessEnv,
  what: string,
  signal: AbortSignal | undefined,
  extraFiles: readonly Stream[] = []
): Promise<void> {
  // A call, so the read after the wait below is not narrowed by the one before it.
  const aborted = (): boolean => signal?.aborted === true;
  if (aborted()) throw new Interrupted();
  const supervisor = new Supervisor();
  const running = supervisor.startPiped(what, argv, envoyDirectory, env, { extraFiles });
  const watched = watchOutput(running, undefined, () => {});
  const stop = (): void => {
    void supervisor.stop();
  };
  signal?.addEventListener("abort", stop, { once: true });
  if (aborted()) stop();
  try {
    const code = await running.exited;
    await watched.drained;
    if (aborted()) throw new Interrupted();
    if (code !== 0) throw startRefusal(watched, `${what} exited ${code}`);
  } finally {
    signal?.removeEventListener("abort", stop);
    await supervisor.stop();
  }
}

/** The counts file the template step reads: the one `DISPATCH_E2E_SHAPE_COUNTS` names, made
 *  absolute, since the seed runs in packages/envoy, else `shape`'s counts written into `dir` with
 *  the bytes `bun run shapes:counts` writes (`e2e/shapes/counts.ts`), which are what name the
 *  template the step finds again. */
function countsFile(shape: ShapeName, dir: string, env: NodeJS.ProcessEnv): string {
  const given = (env[shapeCountsVariable] ?? "").trim();
  if (given !== "") return resolve(given);
  const file = join(dir, `shape-${shape}.counts.json`);
  writeFileSync(file, shapeCountsJson(shape));
  return file;
}

/** Finds or makes a template and keeps the seed process's shared hold and slot alive. The caller
 *  owns release: stop and await all clones before releasing, including on cancellation. */
export async function makeShapeTemplate(
  shape: ShapeName,
  server: string,
  dir: string,
  env: NodeJS.ProcessEnv,
  signal?: AbortSignal
): Promise<HeldShapeTemplate> {
  const handOff = join(dir, `shape-${shape}.template.json`);
  const subjects = join(dir, `shape-${shape}.subjects.json`);
  const counts = countsFile(shape, dir, env);
  const seed = await seedExecutable(env, dir, signal);
  if (signal?.aborted) throw new Interrupted();
  const supervisor = new Supervisor();
  const running = supervisor.startPiped(
    "dispatch-seed's held template step",
    [
      seed,
      "--counts",
      counts,
      "--template-on",
      server,
      "--shape",
      shape,
      "--template-out",
      handOff,
      "--subjects",
      subjects,
      "--hold",
    ],
    envoyDirectory,
    env,
    { stdin: "pipe" }
  );
  const ready = Promise.withResolvers<string>();
  const watched = watchOutput(running, undefined, (line) => {
    const match = /^dispatch-seed: holding shape template (\S+) until stdin closes$/u.exec(line);
    if (match !== null) ready.resolve(match[1]);
  });
  const stop = (): void => {
    void supervisor.stop();
  };
  signal?.addEventListener("abort", stop, { once: true });
  if (signal?.aborted) stop();
  const assertHeld = (): void => {
    if (running.child.exitCode !== null || running.child.signalCode !== null) {
      throw startRefusal(
        watched,
        `shape template holder exited ${running.child.exitCode ?? running.child.signalCode} before release`
      );
    }
  };
  try {
    const name = await Promise.race([
      ready.promise,
      running.exited.then(async (code) => {
        await watched.drained;
        throw startRefusal(watched, `shape template holder exited ${code} before readiness`);
      }),
    ]);
    if (signal?.aborted) throw new Interrupted();
    const handoff = handOffTemplate(handOff);
    if (handoff.template !== name || handoff.holderPid !== running.child.pid) {
      throw startRefusal(
        watched,
        "shape template ready line and holder_pid do not match the hand-off"
      );
    }
    assertHeld();
    let released: Promise<void> | undefined;
    return {
      seed,
      shape,
      subjects,
      template: name,
      holderPid: handoff.holderPid,
      leaseInput: running.child.stdin,
      // The seed reports the budget's resolved owner, not an unchecked inherited value.
      slotHolder: String(handoff.slotHolderPid),
      assertHeld,
      release: () => {
        released ??= (async () => {
          assertHeld();
          supervisor.expectExit(running.child);
          running.child.stdin.end();
          const code = await running.exited;
          await watched.drained;
          if (code !== 0)
            throw startRefusal(watched, `shape template holder exited ${code} on release`);
        })().finally(() => supervisor.stop());
        return released;
      },
    };
  } catch (error) {
    await supervisor.stop();
    await watched.drained;
    throw error;
  } finally {
    signal?.removeEventListener("abort", stop);
  }
}

/** The clone step: drops the database `databaseUrl` names and makes it a copy of `template`'s,
 *  which the template step made on the same server, with the executable that step ran. */
export async function cloneShapeTemplate(
  template: ShapeTemplate,
  databaseUrl: string,
  env: NodeJS.ProcessEnv,
  signal?: AbortSignal,
  lease?: HeldShapeTemplate
): Promise<void> {
  lease?.assertHeld();
  await runInEnvoy(
    [template.seed, "--clone-from", template.template, "--database-url", databaseUrl, "--replace"],
    lease === undefined ? env : { ...env, DISPATCH_TEST_SLOT_HOLDER: lease.slotHolder },
    "dispatch-seed's clone step",
    signal,
    lease === undefined ? [] : [lease.leaseInput]
  );
}

/** The held hand-off's template, actual seed pid and resolved budget owner. Invalid fields fail
 *  startup before the pool starts any clone. A one-shot hand-off grants no lease. */
export function handOffTemplate(file: string): {
  readonly template: string;
  readonly holderPid: number;
  readonly slotHolderPid: number;
} {
  const text = readFileSync(file, "utf8");
  let read: unknown;
  try {
    read = JSON.parse(text);
  } catch (error) {
    throw new Error(
      `The Dispatch e2e harness cannot start: dispatch-seed's hand-off file ${file} is no JSON, ` +
        `so it names no \`template\` to clone: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  const template =
    typeof read === "object" && read !== null && "template" in read ? read.template : undefined;
  if (typeof template !== "string" || template === "") {
    throw new Error(
      `The Dispatch e2e harness cannot start: dispatch-seed's hand-off file ${file} holds no ` +
        "`template`, the shape's template a stack's database is cloned from."
    );
  }
  const holderPid = member(read, "holder_pid");
  if (typeof holderPid !== "number" || !Number.isSafeInteger(holderPid) || holderPid <= 0) {
    throw new Error(
      `The Dispatch e2e harness cannot start: dispatch-seed's hand-off file ${file} holds no ` +
        "valid `holder_pid`"
    );
  }
  const slotHolderPid = member(read, "slot_holder_pid");
  if (
    typeof slotHolderPid !== "number" ||
    !Number.isSafeInteger(slotHolderPid) ||
    slotHolderPid <= 0
  ) {
    throw new Error(
      `The Dispatch e2e harness cannot start: dispatch-seed's hand-off file ${file} holds no ` +
        "valid `slot_holder_pid`"
    );
  }
  return { template, holderPid, slotHolderPid };
}

/** Gives a stack the template cluster's data directory `template` as its own, `stack`: with one
 *  stack, `template` itself, renamed, so the disk holds one shape template and, once the stack's
 *  database is cloned, one clone, which a copy of a large shape would double; with more, a copy
 *  for each, and `template` stays for the next. */
export async function stackDataDirectory(
  template: string,
  stack: string,
  stacks: number
): Promise<void> {
  if (stacks === 1) {
    renameSync(template, stack);
    return;
  }
  // `cp -a` keeps the 0700 a data directory's server refuses to start without.
  await execFileAsync("cp", ["-a", template, stack]);
}

/** The rows each reader binds from the subjects file `dispatch-seed` writes: the people,
 *  projects, issues, A's spec and question blocks, its first open ask and linked URLs, the
 *  roster, copies and events day. At `empty`, every key is "" and every list is empty. */
export interface ShapeSubjects {
  readonly empty: boolean;
  readonly reader: string;
  readonly other_person: string;
  readonly project: string;
  readonly marker_project: string;
  readonly projects: readonly { readonly key: string }[];
  readonly subject_issue: string;
  readonly second_issue: string;
  readonly marker_issue: string;
  readonly spec_slug: string;
  readonly spec_artifact_id: string;
  readonly block_ids: readonly string[];
  readonly subject_ask_id: string;
  readonly pull_request_url: string;
  readonly github_card_url: string;
  readonly roster_sessions: readonly string[];
  readonly largest_issue: string;
  readonly copies: Readonly<Record<string, string>>;
  readonly events_day: string;
}

/** The subjects file `file`, as `dispatch-seed`'s template step writes it. A file that is no
 *  JSON or lacks a field a reader uses is refused, naming the file and the field. */
export function readShapeSubjects(file: string): ShapeSubjects {
  const read: unknown = JSON.parse(readFileSync(file, "utf8"));
  const stringField = (value: unknown, name: string): string => {
    const field = member(value, name);
    if (typeof field !== "string") {
      throw new Error(`the subjects file ${file} holds no string ${name}`);
    }
    return field;
  };
  const list = (name: string): unknown[] => {
    const value = member(read, name);
    if (!Array.isArray(value)) throw new Error(`the subjects file ${file} holds no list ${name}`);
    return value;
  };
  const strings = (name: string): string[] => {
    const values = list(name);
    if (!values.every((value): value is string => typeof value === "string")) {
      throw new Error(`the subjects file ${file} holds a ${name} entry that is no string`);
    }
    return values;
  };
  const copies = member(read, "copies");
  if (typeof copies !== "object" || copies === null) {
    throw new Error(`the subjects file ${file} holds no copies`);
  }
  const empty = member(read, "empty");
  if (typeof empty !== "boolean") {
    throw new Error(`the subjects file ${file} holds no boolean empty`);
  }
  return {
    block_ids: strings("block_ids"),
    copies: Object.fromEntries(
      Object.keys(copies).map((name) => [name, stringField(copies, name)])
    ),
    empty,
    events_day: stringField(read, "events_day"),
    github_card_url: stringField(read, "github_card_url"),
    largest_issue: stringField(read, "largest_issue"),
    marker_issue: stringField(read, "marker_issue"),
    marker_project: stringField(read, "marker_project"),
    other_person: stringField(read, "other_person"),
    project: stringField(read, "project"),
    projects: list("projects").map((project) => ({ key: stringField(project, "key") })),
    pull_request_url: stringField(read, "pull_request_url"),
    reader: stringField(read, "reader"),
    roster_sessions: strings("roster_sessions"),
    second_issue: stringField(read, "second_issue"),
    spec_artifact_id: stringField(read, "spec_artifact_id"),
    spec_slug: stringField(read, "spec_slug"),
    subject_ask_id: stringField(read, "subject_ask_id"),
    subject_issue: stringField(read, "subject_issue"),
  };
}

/** Refuses a stack that names no subjects file. */
function requireSubjectsFile(file: string | undefined): string {
  if (file === undefined || file === "") {
    throw new Error(
      `${shapeSubjectsVariable} names no subjects file: a stack carries it only when it runs on a ` +
        "shape (DISPATCH_E2E_SHAPE, e2e/harness-shape.ts)"
    );
  }
  return file;
}

/** The subjects of `env`'s stack, read through the one parser after resolving its subjects
 *  file from the worker manifest or the stack's own variables. */
export function shapeSubjects(env: NodeJS.ProcessEnv = process.env): ShapeSubjects {
  return readShapeSubjects(requireSubjectsFile(stackValue(env, shapeSubjectsVariable)));
}

/** The subjects file of the shape `stack` runs on, the one its `DISPATCH_E2E_SHAPE_SUBJECTS`
 *  names; a stack that names none is refused. */
export function stackSubjectsFile(stack: Stack): string {
  return requireSubjectsFile(stack.env[shapeSubjectsVariable]);
}

/** Loads the shape's roster into `stack`'s fake Envoy listener: one listed session for each id of
 *  the subjects file's `roster_sessions`, which holds only that id as its `session_id` and
 *  `Roster <n>` as its `title`, so the server's agents list answers the shape's `roster_agents`.
 *  A stack on no shape is left as it is. The pool calls it as each stack starts
 *  (`e2e/harness-pool.ts`), and the preflight again after the reset that empties the listener
 *  (`checkStack`, `e2e/global-setup.ts`).
 *
 *  The sessions go to the listener's fixture route here, rather than through `setLiveSessions`
 *  of `e2e/agents.ts`: that module imports `e2e/api.ts`, whose module scope fixes the server's
 *  address from this process's variables the first time it is imported, and a process that starts
 *  a stack (`e2e/tools/capture-live.ts`) imports it only once it has the stack's ports. */
export async function loadShapeRoster(stack: Stack): Promise<void> {
  if (stack.env[shapeVariable] === undefined) return;
  const roster = shapeSubjects(stack.env).roster_sessions;
  const sessions: FakeSession[] = roster.map((id, at) => ({
    session_id: id,
    title: `Roster ${at + 1}`,
  }));
  const { port } = harnessPort(stack.env, harnessVariables.fakeEnvoy);
  const loaded = await fetch(`http://127.0.0.1:${port}/__fixture/sessions`, {
    body: JSON.stringify(sessions),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  });
  if (!loaded.ok) {
    throw new Error(
      `The Dispatch e2e harness cannot start: stack ${stack.index}'s fake Envoy refused the ` +
        `shape's roster: ${loaded.status} ${await loaded.text()}`
    );
  }
}
