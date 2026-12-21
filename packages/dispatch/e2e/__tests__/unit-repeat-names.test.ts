/** The run of e2e/tools/unit-repeat.ts that reads a stopped file's rows' names, a names run: the
 *  command it runs (`testCommandOf`), and a stop of a real leg whose lane's script runs a
 *  preparation before its `bun test`.
 *
 *  The row that stops a leg copies the tool and its preload into a directory of its own, as a
 *  package of one test file whose row never ends, runs the tool there and stops it. The directory
 *  is outside packages/dispatch, so the package's bunfig.toml does not reach that run. HOME is
 *  the same directory, so no global bunfig of the host reaches it either.
 *
 *  Each row says which lie of a weekly result it catches.
 */

import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { type Report, testCommandOf } from "../tools/unit-repeat";
import { rowLimit, runBounded } from "./bounded-subprocess";

const scratch = temporaryDirectories("unit-repeat-names");

/** The scripts of this package's package.json, whose lanes the tool runs. */
function packageScripts(): Readonly<Record<string, unknown>> {
  const manifest: unknown = JSON.parse(
    readFileSync(fileURLToPath(new URL("../../package.json", import.meta.url)), "utf8")
  );
  const scripts =
    typeof manifest === "object" && manifest !== null && "scripts" in manifest
      ? manifest.scripts
      : null;
  if (typeof scripts !== "object" || scripts === null) {
    throw new Error("packages/dispatch/package.json holds no scripts");
  }
  return Object.fromEntries(Object.entries(scripts));
}

/** The script `name` of this package's package.json. */
function packageScript(name: string): string {
  const script = packageScripts()[name];
  if (typeof script !== "string") {
    throw new Error(`packages/dispatch/package.json has no script ${JSON.stringify(name)}`);
  }
  return script;
}

const SEED = 4242;

test(
  "a names run runs its lane's own bun test, with every flag and preload its script gives, and none of the preparation before it",
  () => {
    // The lie: the run that reads a stopped file's rows' names runs the lane's whole script, so
    // each one writes every generated contract file again, and the harness lane's builds
    // contracts' dist/ too, several at once inside the names bound, which then ends them with no
    // name read. Or it drops a flag or a preload the script gives, such as the held lazy loads
    // test:web:cold adds to test:web, so the names it reads are another run's.
    const own = "bun test --parallel=2 --timeout 60000 --preload ./held.ts";
    const words = own.split(" ");
    for (const before of ["", "bun run --cwd ../.. contracts && ", "bun run build:contracts && "]) {
      expect(testCommandOf({ "test:harness": `${before}${own}` }, "harness")).toEqual({ words });
    }
    const cold = {
      "test:web": `bun run --cwd ../.. contracts && ${own}`,
      "test:web:cold": "bun run test:web --preload ./cold.ts",
    };
    expect(testCommandOf(cold, "web-cold")).toEqual({
      words: [...words, "--preload", "./cold.ts"],
    });
    // Any other preparation, chain or form is refused before Bun starts, and never run.
    for (const script of [
      `bun run build:web && ${own}`,
      `bun run build:contracts; ${own}`,
      `bun run build:contracts && bun run --cwd ../.. contracts && ${own}`,
      `bun run build:contracts && ${own} | cat`,
      `${own} && true`,
      "bun run test:other --preload ./cold.ts",
      "bun run test:harness --preload ./cold.ts",
    ]) {
      const scripts = { "test:harness": script, "test:other": "bun run build:contracts" };
      expect(testCommandOf(scripts, "harness")).toEqual({
        problem: expect.stringContaining(
          `the script "test:harness" is ${JSON.stringify(script)}, not one \`bun test\` command`
        ),
      });
    }
    expect(testCommandOf({}, "harness")).toEqual({
      problem: 'package.json has no script "test:harness"',
    });
  },
  rowLimit()
);

/** The python3 `asSubreaper` runs, resolved once, here, under the caller's own HOME: never a mise
 *  shim, which under the row's HOME of its own refuses the caller's mise config, or finds no
 *  version, and exits 1 before the driver runs (`hostTool`). */
const python3 = hostTool("python3");

/** Runs the rest of its arguments as a child subreaper: `prctl(PR_SET_CHILD_SUBREAPER)`, which is
 *  option 36, and then an exec of them, which keeps it. So each process the command's tree leaves
 *  when its parent ends re-parents to the command, whatever process group or session it went to,
 *  and the command can list its whole tree from its own `/proc/<pid>/task/<tid>/children`, with no
 *  read of any other process on the machine. Where `prctl` refuses, it exits 1 saying so, and the
 *  command never runs. A host with no python3 but a mise shim fails the row here, by name. */
function asSubreaper(): string[] {
  if (python3 === null) throw new Error("this host has no python3 on PATH that is no mise shim");
  return [
    python3,
    "-c",
    "import ctypes, os, sys\n" +
      "if ctypes.CDLL(None, use_errno=True).prctl(36, 1, 0, 0, 0) != 0:\n" +
      "    sys.exit(f'prctl(PR_SET_CHILD_SUBREAPER) failed: errno {ctypes.get_errno()}')\n" +
      "os.execvp(sys.argv[1], sys.argv[1:])",
  ];
}

/** Bash for a driver that runs under `asSubreaper`. Once what it started has ended, `count` lists
 *  every process still below the driver, which is every process its tree left, and prints each one
 *  that nothing has killed or is ending as `left: <pid> <command line>`, then `left behind: <n>`.
 *  A process counts as killed once SIGKILL stands in its shared pending set (`ShdPnd`, where a kill
 *  of a process or a group puts it, and where it stays until the process is gone), and as ended
 *  once its stat, read after its status, says Z or X or carries PF_EXITING in its flags, or once
 *  its stat does not read and its pid's directory is gone. So a process that ends while the walk
 *  reads it is ended, whatever its status read gave: no file, an empty text (a read after the
 *  process is gone fails with ESRCH), or a text cut short. A file that does not read while its
 *  pid's directory is there, as one the reader may not read, says nothing of whether it ended.
 *  The walk reads with builtins only, so it starts no process that it would count itself, and it
 *  reads no process outside the driver's own tree.
 *
 *  `count` kills each process it finds that has not ended as soon as it has read it, so no process
 *  it has seen can start another, and the children of a process that ends go to the driver: each
 *  walk reads the driver's list again at its end, until that read finds no process the walk has
 *  not listed, or until it has read that list 12 times; a walk cut at that bound has not seen every
 *  process, and `count` never ends on one. A process that SIGKILL stands for can still adopt
 *  orphans until it begins to exit (the kernel skips only a reaper that is exiting). So `count`
 *  ends only on a whole walk that finds no process the walks before it had not seen, and that
 *  began once each process it saw alive had begun to exit or was gone; until then it walks again,
 *  after a wait of 10 ms where nothing new turned up. Each process it saw alive has 100 such waits
 *  from the moment it was seen, so 1 s or more after its SIGKILL, to begin to exit. That is its one
 *  wait, and only a tree that holds such a process waits. Such a walk has seen every process below
 *  the driver.
 *
 *  `shdpnd` reads a status whole, with one buffered `mapfile`, which never seeks back. A `read` per
 *  line seeks back after each line, and the kernel writes a status anew at each seek, so where a
 *  line above `ShdPnd:` changed width between two reads, the read after it begins inside its line,
 *  and `ShdPnd:` reads as `hdPnd:`. Several lines above it change width in a normal run: `State`,
 *  from `S (sleeping)` to `R (running)` each time a process wakes; `PPid`, when a process moves to
 *  the subreaper; `FDSize` and `Threads`, as a process opens files and starts threads, as Bun does;
 *  and `SigQ`, the count of signals queued for every process of the user, which on a busy runner
 *  can go from 10 to 9 between two reads. A process reads its own `State` as R, and `SigQ` moving
 *  is the explanation that reproduces a harness lane run where the driver read `no ShdPnd: line`
 *  in its own status on a kernel whose status has that line; no record shows the runner's `SigQ`
 *  at that moment. `mapfile` returns 0 where a read fails part way, with the lines it read: a
 *  status that reads no line counts as one that could not be read, and one cut short reads as a
 *  status with no `ShdPnd:` line, which is unknown; both fail closed.
 *  A children list is read with `read`, which assigns nothing where its file does not open, where
 *  its `2>` does not open, or where its read fails, before or after a part of the list: `c` then
 *  keeps `unread`, a word no list holds, and the list counts as one that could not be read.
 *
 *  It fails closed, printing `left behind: unknown: <why>`, wherever it could not tell: `capable`,
 *  before the driver starts anything, where the driver's own status has no `ShdPnd:` line, as
 *  under gVisor, or cannot be read, or its own children list is missing; `seen`, where that list
 *  does not show the pid the driver started, as `$1`; and `count`, where a process that has not
 *  ended has a status with no `ShdPnd:` line, which is unknown and not gone, where a status, a
 *  stat or a children list cannot be read while its process's directory is there, where the tree
 *  still changed after 10 walks, where the walk it would end on was cut at its bound, or where a
 *  process it saw alive had not begun to exit after its 100 waits. Each redirection of a read
 *  goes after its `2>`, since bash applies them in order and reports a file it cannot open before
 *  a later `2>` applies.
 *
 *  It needs bash 4.4 or later (`mapfile -d ''`, `exec {fd}<>`, a `read -t` of a fraction of a
 *  second), and its first line refuses an older one by name; macOS's `/bin/bash` is 3.2. */
const leftBehind = `
((BASH_VERSINFO[0] * 100 + BASH_VERSINFO[1] >= 404)) || { echo "left behind: unknown: the walk needs bash 4.4 or later, and this is bash $BASH_VERSION"; exit 2; }
proc=/proc
root=$$
scratch=$(mktemp -d) && mkfifo "$scratch/never" || { echo "left behind: unknown: no scratch directory"; exit 2; }
trap 'rm -rf "$scratch"' EXIT
shdpnd() {
  local line status=()
  shd=""
  mapfile -t status 2>/dev/null <"$proc/$1/status" && ((\${#status[@]})) || return 1
  for line in "\${status[@]}"; do
    case $line in ShdPnd:*) shd=\${line#ShdPnd:}; shd=\${shd//[[:space:]]/}; return 0 ;; esac
  done
}
ended() {
  local stat fields
  if ! read -r stat 2>/dev/null <"$proc/$1/stat"; then
    [ -e "$proc/$1" ] && return 2
    return 0
  fi
  fields=(\${stat##*) })
  case \${fields[0]} in Z | X) return 0 ;; esac
  ((fields[6] & 4)) && return 0
  return 1
}
capable() {
  local shd children=no t
  shdpnd "$root" || { echo "left behind: unknown: could not read $proc/$root/status"; return 1; }
  for t in "$proc/$root"/task/*/children; do [ -r "$t" ] && children=yes; done
  [ -n "$shd" ] || { echo "left behind: unknown: no ShdPnd: line in $proc/$root/status"; return 1; }
  [ "$children" = yes ] || { echo "left behind: unknown: no children list under $proc/$root/task"; return 1; }
}
seen() {
  local t c
  for t in "$proc/$root"/task/*/children; do
    c=""; read -r c 2>/dev/null <"$t"
    case " $c " in *" $1 "*) return 0 ;; esac
  done
  return 1
}
children() {
  local d c
  kids=""
  for d in "$proc/$1"/task/*; do
    if [ "$d" = "$proc/$1/task/*" ]; then
      [ -e "$proc/$1" ] && hidden+=("$proc/$1/task")
      return
    fi
    c=unread
    read -r c 2>/dev/null <"$d/children"
    if [ "$c" = unread ]; then
      [ -e "$d" ] && hidden+=("$d/children")
      continue
    fi
    kids+=" $c"
  done
}
take() {
  local k
  for k in $kids; do
    case $listed in *" $k "*) ;; *) listed+="$k "; tree+=("$k"); queue+=("$k") ;; esac
  done
}
walk() {
  local queue=("$root") p kids listed=" " again=0
  tree=() hidden=() cut=no
  while :; do
    while ((\${#queue[@]})); do
      p=\${queue[0]}; queue=("\${queue[@]:1}")
      children "$p"
      take
    done
    children "$root"
    take
    ((\${#queue[@]})) || break
    ((++again <= 10)) || { cut=yes; break; }
  done
}
judge() {
  local shd
  if ! shdpnd "$1"; then
    ended "$1"
    case $? in 0) verdict=ended ;; *) verdict=unread; unreadable+=("$proc/$1/status") ;; esac
    return
  fi
  if [ -n "$shd" ] && ((0x$shd & 0x100)); then verdict=killed; return; fi
  ended "$1"
  case $? in
    0) verdict=ended ;;
    2) verdict=unread; unreadable+=("$proc/$1/stat") ;;
    *) if [ -n "$shd" ]; then verdict=left; else verdict=unknown; fi ;;
  esac
}
count() {
  local p t line verdict walks=0 waits=0 never counted=" " fresh argv lines=() alive=() dying=()
  local unknown=() unread=() unreadable=() late=() since=() changing=no short=no cut
  left=()
  exec {never}<>"$scratch/never"
  while :; do
    # Which processes seen alive can still adopt, read before the walk, so that the walk that
    # ends the count begins once none can.
    dying=()
    for p in "\${alive[@]}"; do
      kill -0 "$p" 2>/dev/null || continue
      ended "$p"
      (($? == 1)) && dying+=("$p")
    done
    walk
    for t in "\${hidden[@]}"; do case " \${unreadable[*]} " in *" $t "*) ;; *) unreadable+=("$t") ;; esac; done
    fresh=()
    for p in "\${tree[@]}"; do case $counted in *" $p "*) ;; *) fresh+=("$p"); counted+="$p " ;; esac; done
    if ((\${#fresh[@]} == 0)); then
      # The walk this count would end on stopped at its bound with processes still to read.
      [ "$cut" = yes ] && { short=yes; break; }
      ((\${#dying[@]})) || break
      for p in "\${dying[@]}"; do ((waits - since[$p] >= 100)) && late+=("$p"); done
      ((\${#late[@]})) && break
      ((++waits))
      read -t 0.01 -u "$never"
      continue
    fi
    ((++walks > 10)) && { changing=yes; break; }
    for p in "\${fresh[@]}"; do
      judge "$p"
      [ "$verdict" = ended ] && continue
      alive+=("$p"); since[$p]=$waits
      [ "$verdict" = killed ] && continue
      argv=(); line=""
      mapfile -d '' -t argv 2>/dev/null <"$proc/$p/cmdline"
      ((\${#argv[@]})) && printf -v line '%s ' "\${argv[@]}"
      lines+=("left: $p $line")
      kill -KILL "$p" 2>/dev/null
      case $verdict in left) left+=("$p") ;; unknown) unknown+=("$p") ;; unread) unread+=("$p") ;; esac
    done
  done
  exec {never}<&-
  for line in "\${lines[@]}"; do echo "$line"; done
  ((\${#unknown[@]})) && echo "left behind: unknown: no ShdPnd: line in the status of \${unknown[*]}"
  ((\${#unreadable[@]})) && echo "left behind: unknown: could not read \${unreadable[*]}"
  [ "$changing" = no ] || echo "left behind: unknown: the tree under $root still changed after 10 walks"
  [ "$short" = no ] || echo "left behind: unknown: the last walk under $root read the children of $root 12 times and still found processes it had not read"
  ((\${#late[@]})) && echo "left behind: unknown: \${late[*]} had not begun to exit 1 s after SIGKILL"
  ((\${#unknown[@]} + \${#unreadable[@]} + \${#late[@]})) || [ "$changing" = yes ] || [ "$short" = yes ] || echo "left behind: \${#left[@]}"
}
`;

/** What a leg the tool was stopped on left behind. */
interface StoppedLeg {
  readonly code: number;
  readonly report: Report;
  /** Each process the leg left running once the tool had ended, nothing having killed it, as
   *  `<pid> <command line>`. */
  readonly left: readonly string[];
}

/** The processes a driver that ran `leftBehind` printed as left, or a throw, with the driver's
 *  output and its stderr, where it printed no count, `unknown`, or a count that disagrees with its
 *  list. `asSubreaper` prints a refused `prctl` on stderr, before the driver prints anything. */
function leftOf(stdout: string, stderr: string): string[] {
  const count = /^left behind: (\d+)$/m.exec(stdout);
  const left = [...stdout.matchAll(/^left: (.*)$/gm)].map((line) => line[1]);
  if (count === null || Number(count[1]) !== left.length) {
    throw new Error(
      `the driver could not list what the leg left behind:\n${stdout}\nits stderr:\n${stderr}`
    );
  }
  return left;
}

/** Whether this machine's `/proc/<pid>/status` has the `ShdPnd:` line `leftBehind` reads a kill
 *  from. gVisor's has none. */
const shdPnd = (() => {
  try {
    return /^ShdPnd:/m.test(readFileSync("/proc/self/status", "utf8"));
  } catch {
    return false;
  }
})();

/** What keeps the first bash on `PATH`, the one the driver row here starts, from running
 *  `leftBehind`: a version older than the 4.4 it needs, or no bash at all; null where none. */
const oldBash = (() => {
  let version = "";
  try {
    version = Bun.spawnSync(["bash", "-c", 'printf %s "$BASH_VERSION"']).stdout.toString();
  } catch {
    version = "";
  }
  const [major = 0, minor = 0] = version.split(".").map(Number);
  if (major > 4 || (major === 4 && minor >= 4)) return null;
  return version === "" ? "no bash runs" : `the first bash on PATH is ${version}`;
})();

/** What keeps the driver row from running on this machine (`shdPnd`, `oldBash`), a clause each.
 *  Where anything does, the row is skipped outside CI, and this file says why once; under
 *  `GITHUB_ACTIONS` it runs, and its driver refuses by name (`left behind: unknown: no ShdPnd:
 *  line …`, `left behind: unknown: the walk needs bash 4.4 or later, …`) and the row fails with
 *  that line. */
const driverLacks = [
  ...(shdPnd ? [] : ["this machine's /proc/self/status has no ShdPnd: line"]),
  ...(oldBash === null ? [] : [`the walk needs bash 4.4 or later and ${oldBash}`]),
];
const driverSkipped = driverLacks.length > 0 && process.env.GITHUB_ACTIONS !== "true";
if (driverSkipped) {
  console.error(
    `packages/dispatch/e2e/__tests__/unit-repeat-names.test.ts: the row that runs a driver over the walk (leftBehind) is skipped, since ${driverLacks.join(", and ")}.`
  );
}

/** The row that runs a driver over `leftBehind`: run wherever `ShdPnd` can be read and bash is
 *  4.4 or later, and under `GITHUB_ACTIONS` in any case (`driverLacks`). */
const driverRow = test.skipIf(driverSkipped);

/** Copies the tool and its preload into `directory` as a package of `files` under
 *  `e2e/__tests__`, whose scripts are `scripts`. Runs the tool there as the harness lane with two
 *  reruns, and sends the tool alone the SIGTERM the step's `timeout` sends, once every one of
 *  `marks` exists, or once the tool has ended first. The driver runs as its tree's subreaper
 *  (`asSubreaper`), and once the tool has ended it lists what the leg left (`leftBehind`): no
 *  read of the machine's other processes, and no wait for one to die. `bounds` are the tool's two
 *  stop bounds, which the caller sets so that its verdict rests on its marks and not on how long
 *  Bun or a names run takes. */
async function stoppedLeg(
  directory: string,
  files: Readonly<Record<string, string>>,
  marks: readonly string[],
  bounds: { readonly graceMs: number; readonly namesMs: number },
  { scripts }: { readonly scripts: Readonly<Record<string, string>> }
): Promise<StoppedLeg> {
  const tools = join(directory, "e2e", "tools");
  const rows = join(directory, "e2e", "__tests__");
  mkdirSync(tools, { recursive: true });
  mkdirSync(rows, { recursive: true });
  for (const name of ["unit-repeat.ts", "unit-repeat-progress.ts"]) {
    copyFileSync(fileURLToPath(new URL(`../tools/${name}`, import.meta.url)), join(tools, name));
  }
  await Bun.write(
    join(directory, "package.json"),
    `${JSON.stringify({ name: "stopped-leg", private: true, scripts })}\n`
  );
  for (const [name, text] of Object.entries(files)) await Bun.write(join(rows, name), text);
  const out = join(directory, "out");
  const driver =
    leftBehind +
    'capable || exit 2; "$@" & tool=$!; ' +
    'seen "$tool" || { echo "left behind: unknown: the driver\'s own children do not list the tool $tool"; kill -KILL "$tool" 2>/dev/null; exit 2; }; ' +
    'ready() { while IFS= read -r m; do [ -e "$m" ] || return 1; done <<<"$MARKS"; }; ' +
    'until ready || ! kill -0 "$tool" 2>/dev/null; do sleep 0.05; done; ' +
    'kill -TERM "$tool" 2>/dev/null; wait "$tool"; code=$?; count; exit "$code"';
  const { code, stdout, stderr } = await runBounded({
    argv: [
      ...asSubreaper(),
      "bash",
      "-c",
      driver,
      "driver",
      process.execPath,
      join(tools, "unit-repeat.ts"),
      "--lane",
      "harness",
      "--reruns",
      "2",
      "--seed",
      String(SEED),
      "--out",
      out,
    ],
    bound: "stoppedLeg",
    cwd: directory,
    env: {
      HOME: directory,
      PATH: process.env.PATH ?? "",
      TMPDIR: tmpdir(),
      GITHUB_ACTIONS: "true",
      MARKS: marks.join("\n"),
      DISPATCH_UNIT_REPEAT_STOP_GRACE_MS: String(bounds.graceMs),
      DISPATCH_UNIT_REPEAT_NAMES_BOUND_MS: String(bounds.namesMs),
    },
    from: import.meta.url,
  });
  // What the leg left is read first: a driver that could not tell fails here with its reason,
  // before a report it may never have let the tool write.
  const left = leftOf(stdout, stderr);
  return {
    code,
    report: JSON.parse(readFileSync(join(out, "report.json"), "utf8")),
    left,
  };
}

/** A row that writes `mark` and then spins without yielding, which no timer of Bun's ends. */
function spinningRow(row: string, mark: string): string {
  return `test(${JSON.stringify(row)}, () => {\n  writeFileSync(${JSON.stringify(mark)}, "");\n  for (;;) {}\n});\n`;
}

const spinningHead = `import { afterAll, test } from "bun:test";\nimport { writeFileSync } from "node:fs";\n\n`;

/** A `build:contracts` for a copy of the package: it leaves a mark of each run, in the leg or in
 *  a names run (the tool marks that run with DISPATCH_UNIT_REPEAT_NAMES_ONLY), and exits 3 in a
 *  names run, so a names run that runs it prints no row. */
const preparationThatFailsInANamesRun =
  "bun -e \"const names = process.env.DISPATCH_UNIT_REPEAT_NAMES_ONLY === '1'; " +
  "require('node:fs').writeFileSync(names ? 'prepared-in-a-names-run' : 'prepared-in-the-leg', ''); " +
  'process.exit(names ? 3 : 0)"';

driverRow(
  "a names run reads the row's name without running again the preparation its lane's script runs first",
  async () => {
    // The lie: the run that reads a stopped file's rows' names runs the lane's whole script, its
    // preparation first. This package's `test:harness` runs `build:contracts` before its tests,
    // which writes every generated contract file and builds contracts' dist/: run again in each
    // names run, several at once, it spends the names bound, which then ends the run with no
    // name read. Here the copy's `test:harness` is this package's own, and its
    // `build:contracts` exits 3 in a names run, so a names run that ran it would read no name,
    // whatever the machine's load. The leg's own run must still run it. Both bounds are past the
    // row's own, so neither decides.
    const directory = scratch();
    const mark = join(directory, "row-began");
    const { code, report, left } = await stoppedLeg(
      directory,
      { "prepared.test.ts": `${spinningHead}${spinningRow("spins after its preparation", mark)}` },
      [mark],
      { graceMs: 120_000, namesMs: 120_000 },
      {
        scripts: {
          "test:harness": packageScript("test:harness"),
          "build:contracts": preparationThatFailsInANamesRun,
        },
      }
    );
    expect(code).toBe(1);
    expect(report.stop?.running).toEqual([
      expect.objectContaining({
        file: "e2e/__tests__/prepared.test.ts",
        run: 1,
        place: "row",
        rowsBegun: 1,
        rowName: "spins after its preparation",
        nameUnread: null,
      }),
    ]);
    expect(report.stop?.namesRuns["e2e/__tests__/prepared.test.ts"]).toEqual(
      expect.objectContaining({ boundMs: 120_000, killed: false, read: true })
    );
    expect(existsSync(join(directory, "prepared-in-the-leg"))).toBe(true);
    expect(existsSync(join(directory, "prepared-in-a-names-run"))).toBe(false);
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);
