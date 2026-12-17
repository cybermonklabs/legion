/** The first blocks run the peer's prompt wait, the legs' whole-seconds reader and a leg that its
 *  bound stops, each in a bash child that sources only what the row needs. The blocks after them
 *  run the tailnet leg against stand-ins of what it drives, reading the rows it judges by its own
 *  controls PASS where those controls answer and not PASS where they do not.
 */

import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { memoryRoot, temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";

import { rowGuard, runBounded } from "./bounds";
import {
  acceptance,
  blankFreeScratch,
  type LegRun,
  legDirectories,
  rowsOf,
  script,
  textToolPath,
  verdictsOf,
} from "./outside-agent-fixture";
import {
  fullLogin,
  holderSelf,
  inviteUrl,
  linkToken,
  liveStandInDispatches,
  type PreparedStandIn,
  passingControls,
  prepareStandIn,
  proxyRepository,
  type StandInRun,
  type StandIns,
  serviceEnrollment,
  serviceGrant,
  unlistedPerson,
  workflowInputs,
  workflowRepository,
} from "./outside-agent-tailnet-stand-ins";

// Prefer tmpfs where it has room. Then this file's directories and its legs' own work do not wait
// on a shared disk. Up to eight concurrent runs may share the host. Each run holds this scratch once.
// The 32 MiB need is a free-space threshold for selecting tmpfs, not a reservation.
const scratchRoot = memoryRoot({ need: 32 * 2 ** 20 });
const scratch = temporaryDirectories("outside-agent-acceptance", { root: scratchRoot });
// The legs split each OUTSIDE_*_COMMAND on blanks, by design, so every script such a command names
// sits where the path holds no whitespace, even under a TMPDIR that holds some.
const blankFree = blankFreeScratch(scratch, scratchRoot, "outside-agent-acceptance-blank-free");

// The bound's-stop row hands tmux a socket to bind, `peer-tmux.sock` in a directory of its own.
// That directory goes under TMPDIR where the socket's path fits there and under /tmp otherwise
// (`socketRoot`): a long TMPDIR passes the bytes a socket path holds, and tmux refuses the path.
const peerBoundPrefix = "outside-agent-acceptance-peer-bound";
const peerBoundDirectory = temporaryDirectories(peerBoundPrefix, {
  root: socketRoot("outside-agent-acceptance.test.ts's peer tmux server", (root) =>
    socketPathRefusal(join(root, `${peerBoundPrefix}-XXXXXX`, "peer-tmux.sock"))
  ),
});

async function runLeg(
  leg: string,
  args: readonly string[],
  env: Record<string, string>
): Promise<LegRun> {
  const { code, stdout, stderr } = await runBounded({
    argv: ["bash", leg, ...args],
    bound: "short",
    cwd: scratch("cwd"),
    env,
    from: import.meta.url,
  });
  return { code, stdout, stderr };
}

/** The prepared leg's one run; its stand-in Dispatch stops when it ends. */
async function runStandIn(prepared: PreparedStandIn): Promise<StandInRun> {
  try {
    const run = await runLeg(prepared.leg, ["EXAMPLE"], prepared.env);
    return {
      ...run,
      seen: prepared.dispatch.seen(),
      state: prepared.state,
      repo: prepared.repo,
    };
  } finally {
    prepared.dispatch.stop();
  }
}

/** Prepares each run one at a time, then runs at most two legs at once. Every result keeps the
 *  input order, and a preparation that throws stops every stand-in Dispatch already prepared. */
async function runStandIns(...standIns: StandIns[]): Promise<StandInRun[]> {
  const prepared: PreparedStandIn[] = [];
  try {
    for (const each of standIns) prepared.push(await prepareStandIn(scratch, blankFree, each));
    const runs: StandInRun[] = [];
    for (let index = 0; index < prepared.length; index += 2) {
      runs.push(...(await Promise.all(prepared.slice(index, index + 2).map(runStandIn))));
    }
    return runs;
  } finally {
    for (const each of prepared) each.dispatch.stop();
  }
}

function noInput(): Record<string, string> {
  return {
    PATH: process.env.PATH ?? "",
    ...legDirectories(scratch),
  };
}

/* The peer's prompt wait (outside-agent-peer.sh's peer_start and peer_prompt_drawn), each row in a
 * bash child that sources outside-agent-lib.sh and outside-agent-peer.sh and runs only what the row
 * needs, with a stand-in `tmux` first on PATH: its `capture-pane` answers the fixtures in the
 * row's order and records each capture, and it records each `send-keys`. The fixtures are real
 * captures of the peer's pane: see "Peer pane captures" in outside-agent-acceptance.md. */
describe.skipIf(skipWithout("bash", "tr"))("the peer's prompt wait", () => {
  for (const { name, mode, before, trace } of [
    {
      name: "the prompt function reads peer-pane-before.txt as not drawn",
      mode: "function",
      before: 1,
      trace: ["before"],
    },
    {
      name: "the prompt function reads peer-pane-after.txt as drawn",
      mode: "function",
      before: 0,
      trace: ["after"],
    },
    {
      name: "a pane that answers before twice and then after gets the prompt once and Enter once, after the first after",
      mode: "start",
      before: 2,
      trace: ["type", "before", "pause", "before", "pause", "after", "enter"],
    },
    {
      name: "a pane that answers only before gets no Enter, and the peer's start ends at its named bound naming the prompt wait",
      mode: "start",
      before: -1,
      trace: null,
    },
    {
      name: "a pane that answers after at once gets Enter once, with no wait",
      mode: "start",
      before: 0,
      trace: ["type", "after", "enter"],
    },
  ]) {
    test(
      name,
      async () => {
        const bin = textToolPath(scratch);
        const work = scratch("peer");
        script(
          join(bin, "tmux"),
          `#!/usr/bin/env bash
case $3 in
  new-session) ;;
  capture-pane)
    # Before the prompt is typed, the pane names the peer's directory, as the TUI does once it runs.
    if [ "$mode" = start ] && [ ! -e typed ]; then echo outside-e2e-peer-example; exit; fi
    count=0
    [ ! -f count ] || read -r count <count
    echo "$((count + 1))" >count
    if [ "$before" = -1 ] || [ "$count" -lt "$before" ]; then capture=before; else capture=after; fi
    echo "$capture" >>trace
    cat "$fixtures/peer-pane-$capture.txt"
    ;;
  send-keys)
    case $6 in
      -l) [ "$7" = "$expected_prompt" ] || exit 70; echo type >>trace; : >typed ;;
      Enter) echo enter >>trace ;;
      *) exit 70 ;;
    esac
    ;;
  *) exit 70 ;;
esac
`
        );
        // The probe's session list names the peer at once.
        script(join(bin, "bun"), "#!/bin/sh\nprintf '%s\\n' '{\"at_dir\":\"example-peer\"}'\n");
        const run = await runBounded({
          argv: [
            "bash",
            "-c",
            `. "$here/outside-agent-lib.sh"
. "$here/outside-agent-peer.sh"
if [ "$mode" = function ]; then
  peer_prompt_drawn "$(tmux -S unused capture-pane -p -J -S -5000 -t outside-e2e-peer)"
  exit "$?"
fi
export expected_prompt="$peer_prompt"
work=$PWD nonce=example project=EXAMPLE peer_kind=omp peer_problem='' background=''
peer_tmux="$work/peer-tmux.sock" peer_sessions="$work/sessions" peer_plugin="$work"
peer_vars=("PATH=$PATH") probe_env=("PATH=$PATH")
say() { :; }
omp_clear_screens() { :; }
peer_watch() { :; }
pause() { echo pause >>trace; sleep "$pause_s"; }
peer_prompt_draw_s=2
peer_start
wait
printf '%s\\n' "$peer_problem"
`,
          ],
          bound: "short",
          cwd: work,
          env: {
            ...noInput(),
            PATH: bin,
            here: acceptance,
            fixtures: join(acceptance, "fixtures"),
            mode,
            before: String(before),
            OUTSIDE_LISTENER_URL: "http://127.0.0.1:1",
          },
          from: import.meta.url,
        });
        expect(run.stderr).toBe("");
        const calls = readFileSync(join(work, "trace"), "utf8").trim().split("\n");
        if (trace === null) {
          // The start ended by itself, exit 0 and no signal, at the 2 s bound the row sets, having
          // read the pane at every pause and pressed no Enter.
          expect(run.code).toBe(0);
          expect(run.stdout).toBe(
            "the peer's Oh My Pi TUI did not draw the typed prompt within 2 s\n"
          );
          expect(calls.slice(0, 4)).toEqual(["type", "before", "pause", "before"]);
          expect(calls.filter((call) => call !== "before" && call !== "pause")).toEqual(["type"]);
        } else if (mode === "function") {
          // The function's own answer: exit 0 for a drawn prompt, 1 for none, read over one capture.
          expect({ code: run.code, calls }).toEqual({ code: before === 0 ? 0 : 1, calls: trace });
        } else {
          expect({ code: run.code, stdout: run.stdout, calls }).toEqual({
            code: 0,
            stdout: "\n",
            calls: trace,
          });
        }
      },
      // The row's bash child, a bounded child under the short bound.
      rowGuard("short")
    );
  }

  /* peer_prompt_draw_s comes from the environment, and peer_start puts it into `$(( ))`, where bash
   * evaluates a value as an expression: a subscript runs its command substitution, a value that is
   * no number makes the assignment fail and leaves the deadline of an earlier wait, and a number
   * with a leading 0 reads as octal, so 08 fails the same way and 010 waits 8 s, and 20 digits wrap
   * past the largest number. A value of digits from 1 to 999999 is whole seconds in base 10; any
   * other value gives the 10 s bound. The pane never draws the prompt, so the start ends at the
   * bound it took, no sooner, and the verdict names that bound. */
  for (const { draw, seconds } of [
    { draw: "a[$(echo ran >injected)]", seconds: 10 },
    { draw: "10s", seconds: 10 },
    { draw: "08", seconds: 8 },
    { draw: "010", seconds: 10 },
    { draw: "99999999999999999999", seconds: 10 },
  ]) {
    test(
      `a peer_prompt_draw_s of ${JSON.stringify(draw)} runs nothing and the start ends at the ${seconds} s bound`,
      async () => {
        const bin = textToolPath(scratch);
        const work = scratch("peer-draw");
        script(
          join(bin, "tmux"),
          `#!/usr/bin/env bash
case $3 in
  new-session) ;;
  capture-pane)
    if [ ! -e typed ]; then echo outside-e2e-peer-example; exit; fi
    cat "$fixtures/peer-pane-before.txt"
    ;;
  send-keys)
    case $6 in
      -l) : >typed ;;
      Enter) : >entered ;;
      *) exit 70 ;;
    esac
    ;;
  *) exit 70 ;;
esac
`
        );
        script(join(bin, "bun"), "#!/bin/sh\nprintf '%s\\n' '{\"at_dir\":\"example-peer\"}'\n");
        const started = Date.now();
        const run = await runBounded({
          argv: [
            "bash",
            "-c",
            `. "$here/outside-agent-lib.sh"
. "$here/outside-agent-peer.sh"
work=$PWD nonce=example project=EXAMPLE peer_kind=omp peer_problem='' background=''
peer_tmux="$work/peer-tmux.sock" peer_sessions="$work/sessions" peer_plugin="$work"
peer_vars=("PATH=$PATH") probe_env=("PATH=$PATH")
say() { :; }
omp_clear_screens() { :; }
peer_watch() { :; }
peer_prompt_draw_s=$draw
peer_start
wait
printf '%s\\n' "$peer_problem"
`,
          ],
          bound: "short",
          cwd: work,
          env: {
            ...noInput(),
            PATH: bin,
            here: acceptance,
            fixtures: join(acceptance, "fixtures"),
            draw,
            OUTSIDE_LISTENER_URL: "http://127.0.0.1:1",
          },
          from: import.meta.url,
        });
        // The deadline is whole seconds read by `now`, so the start ends no sooner than one second
        // under its bound.
        const waited = Date.now() - started >= (seconds - 1) * 1000;
        expect({
          code: run.code,
          stdout: run.stdout,
          stderr: run.stderr,
          ran: existsSync(join(work, "injected")),
          entered: existsSync(join(work, "entered")),
          waited,
        }).toEqual({
          code: 0,
          stdout: `the peer's Oh My Pi TUI did not draw the typed prompt within ${seconds} s\n`,
          stderr: "",
          ran: false,
          entered: false,
          waited: true,
        });
      },
      // The row's bash child, a bounded child under the short bound.
      rowGuard("short")
    );
  }
});

/* `whole_seconds VALUE DEFAULT` of outside-agent-lib.sh reads the legs' five seconds inputs
 * (peer_prompt_draw_s, OUTSIDE_CODEX_LIST_SECONDS, OUTSIDE_CODEX_START_SECONDS,
 * OUTSIDE_GITHUB_EVENT_SECONDS and OUTSIDE_T5_SECONDS): a value of digits from 1 to 999999 is
 * whole seconds in base 10, whatever leading zeros it has, and any other value is DEFAULT. The
 * public leg has no stand-in of its own, so this row is the test of the reading of its two,
 * OUTSIDE_GITHUB_EVENT_SECONDS and OUTSIDE_T5_SECONDS, with the first one's default of 900. A
 * value is printed, never evaluated, so one that holds a command runs nothing. */
describe.skipIf(skipWithout("bash", "tr"))("the legs' whole-seconds reader", () => {
  test(
    "whole_seconds reads 1 to 999999 in base 10 and any other value as the default, running nothing",
    async () => {
      const cases: readonly (readonly [string, string])[] = [
        ["1", "1"],
        ["30", "30"],
        ["999999", "999999"],
        ["08", "8"],
        ["010", "10"],
        ["0000005", "5"],
        ["0000999999", "999999"],
        ["0001000000", "900"],
        ["0", "900"],
        ["000", "900"],
        ["1000000", "900"],
        ["99999999999999999999", "900"],
        ["", "900"],
        [" 5", "900"],
        ["5 ", "900"],
        ["-1", "900"],
        ["+5", "900"],
        ["10s", "900"],
        ["0x10", "900"],
        ["1e3", "900"],
        ["a[$(echo ran >injected)]", "900"],
      ];
      const work = scratch("whole-seconds");
      const values = join(work, "values");
      writeFileSync(values, `${cases.map(([value]) => value).join("\n")}\n`);
      const run = await runBounded({
        argv: [
          "bash",
          "-c",
          `. "$here/outside-agent-lib.sh"
while IFS= read -r value; do whole_seconds "$value" 900; done <"$values"
`,
        ],
        bound: "short",
        cwd: work,
        env: { ...noInput(), PATH: textToolPath(scratch), here: acceptance, values },
        from: import.meta.url,
      });
      expect({
        code: run.code,
        lines: run.stdout.split("\n").slice(0, -1),
        stderr: run.stderr,
        ran: existsSync(join(work, "injected")),
      }).toEqual({
        code: 0,
        lines: cases.map(([, seconds]) => seconds),
        stderr: "",
        ran: false,
      });
    },
    // The row's bash child, a bounded child under the short bound.
    rowGuard("short")
  );
});

/* Each `env -i` start of a kept driver passes on DISPATCH_E2E_BOUNDED_TOKENS, the token a bounded
 * run marks its children with, so a run that its bound stops leaves nothing running. peer_start
 * starts the Oh My Pi peer with `env -i` in a detached tmux session, which leaves the process tree,
 * so only that token leads the stop to the tmux server and the peer. The row stops peer_start at
 * the `peerStartOnPurpose` bound while it waits for the pane, with the host's tmux on a socket in
 * a directory made where its path fits (`peerBoundDirectory`), and a stand-in omp that writes its
 * own pid as its first act and then becomes a `sleep` of a number no other process runs. The stop's
 * failure names each process it found, so the row holds that it found the session: the tmux
 * server and, below it, that leaf. A start that never ran a session, as one on a socket path tmux
 * refuses, lists neither, and fails the row. The row skips where `/proc` is missing, because the
 * stop's failure names each process from it. The stop does not wait for the processes it kills to
 * end, so the row then waits until neither that stand-in, read by its pid from `/proc`, nor a tmux
 * server on the row's socket is left: a process the stop missed keeps that wait going to its
 * deadline, which ends before the row's guard. Whatever the last look found, the row stops by its
 * pid and by that socket. */
const skipsBoundStop = skipWithout("bash", "tmux", "sleep") || !existsSync("/proc/self/stat");

/** The stand-in omp's pid, as a one-element list, while the process that wrote PID_FILE still runs
 *  as that stand-in: its shell before the `exec`, or the `sleep` of LEAF after it. An empty list
 *  where it wrote no pid yet, where `/proc` holds no such process, where the process has exited
 *  and only waits to be reaped (state `Z`), or where another program now holds that pid. */
function standInLeft(pidFile: string, standIn: string, leaf: string): string[] {
  const pid = existsSync(pidFile) ? readFileSync(pidFile, "utf8").trim() : "";
  if (!/^[1-9][0-9]*$/.test(pid)) return [];
  let stat: string;
  let cmdline: string;
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    cmdline = readFileSync(`/proc/${pid}/cmdline`, "utf8");
  } catch {
    return [];
  }
  // The state is the first field after the command name, which ends at the last ")".
  if (stat[stat.lastIndexOf(")") + 2] === "Z") return [];
  const words = cmdline.split("\0");
  return words.includes(leaf) || words.includes(standIn) ? [pid] : [];
}

describe.skipIf(skipsBoundStop)("a leg that its bound stops", () => {
  test(
    "the stop at the bound reaches the detached tmux session that peer_start started with env -i",
    async () => {
      const leaf = `9${Math.floor(Math.random() * 1e6)
        .toString()
        .padStart(6, "0")}8`;
      const sleep = hostTool("sleep") as string;
      const tmux = hostTool("tmux") as string;
      const bin = textToolPath(scratch);
      const work = peerBoundDirectory();
      const socket = join(work, "peer-tmux.sock");
      const pidFile = join(work, "omp.pid");
      script(join(bin, "tmux"), `#!/bin/sh\nexec '${tmux}' "$@"\n`);
      script(join(bin, "omp"), `#!/bin/sh\necho $$ >'${pidFile}'\nexec '${sleep}' ${leaf}\n`);
      const failure = await runBounded({
        argv: [
          "bash",
          "-c",
          `. "$here/outside-agent-lib.sh"
. "$here/outside-agent-peer.sh"
work=$PWD nonce=example project=EXAMPLE peer_kind=omp peer_problem='' background=''
peer_tmux="$work/peer-tmux.sock" peer_sessions="$work/sessions" peer_plugin="$work"
peer_vars=("PATH=$PATH") probe_env=("PATH=$PATH")
say() { :; }
omp_clear_screens() { :; }
peer_watch() { :; }
peer_start
`,
        ],
        bound: "peerStartOnPurpose",
        cwd: work,
        env: {
          ...noInput(),
          PATH: bin,
          here: acceptance,
          OUTSIDE_LISTENER_URL: "http://127.0.0.1:1",
        },
        from: import.meta.url,
      }).then(
        ({ code }) => `the start ended by itself, with exit ${code}`,
        (error: unknown) => (error instanceof Error ? error.message : String(error))
      );
      let left: { peer: string[]; server: boolean } = { peer: [], server: false };
      const look = () => {
        left = {
          peer: standInLeft(pidFile, join(bin, "omp"), leaf),
          server:
            Bun.spawnSync([tmux, "-S", socket, "list-sessions"], {
              stderr: "ignore",
              stdout: "ignore",
            }).exitCode === 0,
        };
        return left.peer.length === 0 && !left.server;
      };
      const waited = await until(
        "the stand-in omp's sleep and the tmux server on the row's socket to have ended",
        look
      ).then(
        () => "",
        (error: unknown) => (error instanceof Error ? error.message : String(error))
      );
      for (const pid of left.peer) {
        try {
          process.kill(Number(pid), "SIGKILL");
        } catch {
          // It ended between the look and the kill.
        }
      }
      if (left.server) Bun.spawnSync([tmux, "-S", socket, "kill-server"]);
      // The positive control. The stop's failure lists each process it found as
      // `  pid=<pid> ppid=<ppid> name="<comm>"`: the session's tmux server, `tmux: server`, and
      // below it the stand-in omp's leaf, a `sleep`. The row's own bash pauses with `sleep` as
      // well, so only a `sleep` whose parent is that server is the leaf.
      const found = [...failure.matchAll(/^ {2}pid=(\d+) ppid=(\d+) name="([^"]*)"$/gm)].map(
        (match) => ({ pid: match[1], ppid: match[2], name: match[3] })
      );
      const servers = found.filter(({ name }) => name === "tmux: server").map(({ pid }) => pid);
      const leafUnderServer = found.some(
        ({ ppid, name }) => name === "sleep" && servers.includes(ppid)
      );
      expect(failure).toStartWith("the bounded child ");
      expect({ leafUnderServer, failure }).toMatchObject({ leafUnderServer: true });
      expect({ ...left, waited }).toEqual({ peer: [], server: false, waited: "" });
    },
    // The row's bash child, a bounded child under its own 5 s bound, and the wait after it, which
    // ends 3 s before the 60 s guard of `bun test --timeout 60000` counted from its own start:
    // together less than the short bound and its headroom.
    rowGuard("short")
  );
});

describe.skipIf(skipWithout("bash", "curl", "git", "base64", "bun"))(
  "the tailnet leg's own controls, against stand-ins",
  () => {
    // T5's question on the owner's terminal, OUTSIDE_TTY, here a FIFO the row makes, with no
    // OUTSIDE_OWNER_REMOVE_COMMAND: the stand-ins' T5 window, its public leg holding
    // its window 10 s for the removal. The leg opens the FIFO once, read-write, so the open does
    // not wait for a writer; it asks on standard error, since a question written into the FIFO
    // would come back as the answer; and it waits for Enter at most OUTSIDE_OWNER_CONFIRM_SECONDS.
    // In `confirm`, the row acts as the owner once the question is on standard error: it makes the
    // removal through the stand-in Dispatch and writes Enter into the FIFO. A question read back as
    // the answer would record a removal before any was made, with no question on standard error.
    for (const [mode, name] of [
      [
        "confirm",
        "T5 goes on to the removal's time when Enter is written to the FIFO within the confirmation bound, and the question went to standard error and was not read back as that Enter",
      ],
      [
        "timeout",
        "with a FIFO that no one writes to, T5's preflight finds the owner's terminal and does not block, then T5 reads UNKNOWN naming the owner's confirmation at the confirmation bound and records no removal",
      ],
    ] as const) {
      test.skipIf(skipWithout("mkfifo"))(
        name,
        async () => {
          const prepared = await prepareStandIn(scratch, blankFree, {
            ...passingControls,
            window: { lastAnsweredAfter: 1000, holdSeconds: 10 },
          });
          const { env, leg, dispatch } = prepared;
          const remove = env.OUTSIDE_OWNER_REMOVE_COMMAND?.slice("sh ".length) ?? "";
          delete env.OUTSIDE_OWNER_REMOVE_COMMAND;
          const tty = join(prepared.state, "owner-terminal");
          const log = join(prepared.state, "terminal-stderr");
          const wrapper = [
            '"$1" "$OUTSIDE_TTY" || exit 70',
            'if [ "$2" = timeout ]; then exec bash "$3" EXAMPLE; fi',
            'bash "$3" EXAMPLE 2>"$4" &',
            "pid=$!",
            "until=$((SECONDS + 45))",
            'while kill -0 "$pid" 2>/dev/null && [ "$SECONDS" -lt "$until" ]; do',
            '  case $(<"$4") in',
            `    *'then press Enter here.'*)`,
            '      if sh "$5"; then printf "\\n" 8<>"$OUTSIDE_TTY" >&8; fi',
            "      break ;;",
            "  esac",
            `  ${hostTool("sleep") ?? "sleep"} 0.05`,
            "done",
            'wait "$pid"',
            "status=$?",
            'cat "$4" >&2',
            'exit "$status"',
          ].join("\n");
          try {
            const run = await runBounded({
              argv: [
                "bash",
                "-c",
                wrapper,
                "owner-terminal",
                hostTool("mkfifo") ?? "mkfifo",
                mode,
                leg,
                log,
                remove,
              ],
              bound: "short",
              cwd: scratch("cwd"),
              env: {
                ...env,
                OUTSIDE_TTY: tty,
                OUTSIDE_OWNER_CONFIRM_SECONDS: mode === "confirm" ? "10" : "2",
              },
              from: import.meta.url,
            });
            const prompt = "then press Enter here.";
            const t5 = rowsOf(run.stdout).get("T5");
            expect({ stderr: run.stderr, stdout: run.stdout }).toMatchObject({
              stderr: expect.stringContaining(prompt),
              stdout: expect.not.stringContaining(prompt),
            });
            expect(t5?.got).not.toContain("there is no terminal");
            if (mode === "confirm") {
              expect(run.stderr).toContain("T5: the removal made between");
              expect(t5).toMatchObject({
                got: expect.stringContaining("a trade was answered"),
                verdict: "FAIL",
              });
              expect(dispatch.seen()).toContain("POST /_remove");
            } else {
              expect(t5).toEqual({
                got: "the owner's confirmation of removal was not read within 2 s",
                verdict: "UNKNOWN",
              });
              expect(run.stderr).not.toContain("T5: the removal made between");
              expect(dispatch.seen()).not.toContain("POST /_remove");
            }
          } finally {
            dispatch.stop();
          }
        },
        // The run, a bounded child under the short bound.
        rowGuard("short")
      );
    }

    test(
      "the workflow gets only the inputs its file declares, on stdin, the sweep's project among them, only in a private or internal repository, and a refused dispatch holds the gate at once",
      async () => {
        const [started, refused, inPublic, unread, internal, failedView] = await runStandIns(
          { ...passingControls, workflow: {} },
          { ...passingControls, workflow: { inputs: "edge_host=dispatch.edge.example" } },
          { ...passingControls, workflow: { visibility: "PUBLIC" } },
          { ...passingControls, workflow: { visibility: "" } },
          { ...passingControls, workflow: { visibility: "INTERNAL" } },
          { ...passingControls, workflow: { visibility: "INTERNAL", viewExit: 1 } }
        );
        if (
          started === undefined ||
          refused === undefined ||
          inPublic === undefined ||
          unread === undefined ||
          internal === undefined ||
          failedView === undefined
        ) {
          throw new Error("six runs, want six");
        }
        // An INTERNAL repository, which only the owning enterprise's members read, gets its run.
        expect({ verdicts: verdictsOf(internal.stdout), stdout: internal.stdout }).toMatchObject({
          verdicts: { T1: "PASS", public: "PASS" },
        });
        expect(existsSync(join(internal.state, "workflow-args"))).toBe(true);
        // A repository read as neither PRIVATE nor INTERNAL gets no run, nor one whose `gh repo
        // view` printed INTERNAL and exited 1: that view read nothing. The controls are the first
        // run, in a PRIVATE one, and the one above.
        for (const [run, said] of [
          [inPublic, "is PUBLIC, not PRIVATE or INTERNAL"],
          [unread, "could not be read"],
          [failedView, "gh repo view exited 1"],
        ] as const) {
          expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
            verdicts: { T1: "UNKNOWN", public: "UNKNOWN" },
          });
          expect(rowsOf(run.stdout).get("public")?.got).toContain(said);
          expect(existsSync(join(run.state, "workflow-args"))).toBe(false);
        }
        // The words name no input: those reach `gh` on its stdin alone.
        expect(
          readFileSync(join(started.state, "workflow-args"), "utf8").trim().split("\n")
        ).toEqual(["workflow", "run", "outside-edge-e2e.yaml", "-R", workflowRepository, "--json"]);
        const inputs = JSON.parse(
          readFileSync(join(started.state, "workflow-inputs.json"), "utf8")
        ) as Record<string, string>;
        expect(Object.keys(inputs).filter((name) => !workflowInputs.includes(name))).toEqual([]);
        expect(inputs).toMatchObject({
          checks: "all",
          project: "EXAMPLE",
          tailnet_user_code: "TEST-0001",
          sweep_project: "PRIV",
          invite_url: inviteUrl,
        });
        expect(Buffer.from(inputs.sweep_fills ?? "", "base64").toString()).toContain(
          `proxy_repo\t${proxyRepository}`
        );
        // The run's artifacts read as the local command's files are.
        expect({ verdicts: verdictsOf(started.stdout), stdout: started.stdout }).toMatchObject({
          verdicts: { T1: "PASS", T4: "PASS", public: "PASS", sweep: "PASS" },
        });
        // The full member's agent token and helper login are revoked on the normal path.
        expect(started.seen).toEqual(
          expect.arrayContaining([
            "DELETE /api/v1/me/agent-tokens/token-1",
            "POST /api/v1/machine-logins/cred-full-0001/revoke",
          ])
        );
        // An input the workflow does not declare: GitHub's 422, and no wait on the login only the
        // run would have approved.
        expect({ verdicts: verdictsOf(refused.stdout), stdout: refused.stdout }).toMatchObject({
          verdicts: { T1: "UNKNOWN", public: "UNKNOWN" },
        });
        expect(rowsOf(refused.stdout).get("public")?.got).toContain(
          'Unexpected inputs provided: ["edge_host"]'
        );
        expect(rowsOf(refused.stdout).get("T1")?.got).toContain("only the public leg approves");
      },
      rowGuard(
        { atOnce: ["short", "short"] },
        { atOnce: ["short", "short"] },
        { atOnce: ["short", "short"] }
      )
    );

    test(
      "the full member's helper's login is revoked when a TERM ends the leg, and a failed preparation leaves no stand-in running",
      async () => {
        // A TERM after the full member's helper was approved: the leg's cleanup revokes its login.
        const [ended] = await runStandIns({ ...passingControls, t3Kills: true });
        if (ended === undefined) throw new Error("one run, want one");
        expect({ code: ended.code, seen: ended.seen }).toMatchObject({
          code: 143,
          seen: expect.arrayContaining(["POST /api/v1/machine-logins/cred-full-0001/revoke"]),
        });
        // A preparation that throws after its stand-in Dispatch started stops it, and stops each
        // stand-in of the runs prepared before it.
        const before = liveStandInDispatches();
        await expect(
          runStandIns(passingControls, { ...passingControls, failAfterDispatch: true })
        ).rejects.toThrow("a step after the stand-in Dispatch started failed");
        expect(liveStandInDispatches()).toBe(before);
      },
      // The one run, a bounded child under the short bound; the failed preparation runs no leg.
      rowGuard("short")
    );

    test(
      "under a TMPDIR too long for any socket below it, the leg's helpers still serve their sockets",
      async () => {
        // The stand-in helper refuses a socket path past the 107 bytes Linux holds, as the Go
        // helper does, so a leg that made its scratch directory under this TMPDIR reads these rows
        // UNKNOWN: its helper made no socket.
        const [run] = await runStandIns({ ...passingControls, longTmpdir: true });
        if (run === undefined) throw new Error("one run, want one");
        expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
          verdicts: { T1: "PASS", T2: "PASS", T3: "PASS", T4: "PASS" },
        });
        // The leg read the long TMPDIR and made its directory under /tmp, which it says.
        expect(run.stderr).toContain("the scratch directory goes under /tmp");
      },
      rowGuard("short")
    );
  }
);

/* The browser gate (OUTSIDE_GATE=browser): the browser leg alone, run while nothing of the agents'
 * path serves. Against the stand-ins' owner commands, `dispatch` and workflow run (whose step `The
 * delisting window` the stand-in `gh` reports), every row passes and the agents' path is never
 * asked; each plant then makes the one row it aims at, and only that row's kin, not PASS. */
const browserRows = [
  "pins",
  "issue",
  "unlisted",
  "T5",
  "refusals",
  "reach",
  "sign-in",
  "projects",
  "limits",
  "grants",
  "public",
  "sweep",
  "pins-end",
  "gate",
];

/** The browser gate's run against stand-ins with `browser`'s plants. */
function browserRun(browser: StandIns["browser"]): StandIns {
  return { ...passingControls, browser };
}

describe.skipIf(skipWithout("bash", "curl", "git", "base64", "bun"))(
  "the browser gate against stand-ins",
  () => {
    const probeOf = (run: StandInRun): unknown =>
      JSON.parse(readFileSync(join(run.state, "workflow-inputs.json"), "utf8")).grants_probe_id;
    const holderReadBefore = "before\tkey-dir:existing-service-pod\n";
    const holderReadsAround = `${holderReadBefore}after\tkey-dir:existing-service-pod\n`;

    test(
      "every row passes on the owner commands, the workflow's checks and its window step, with no edge listener pin, no agents' input and no owner's browser session; the same stand-ins under OUTSIDE_GATE=all read the edge listener's pin",
      async () => {
        const [run] = await runStandIns(browserRun({}));
        if (run === undefined) throw new Error("one run, want one");
        const prepared = await prepareStandIn(scratch, blankFree, browserRun({}));
        const control = await runStandIn({
          ...prepared,
          env: { ...prepared.env, OUTSIDE_GATE: "all" },
        });
        const rows = rowsOf(run.stdout);
        // Every row PASS, in the gate's order, and the gate's exit 0.
        expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
          verdicts: Object.fromEntries(browserRows.map((name) => [name, "PASS"])),
        });
        expect([...rows.keys()]).toEqual(browserRows);
        expect(run.code).toBe(0);
        // The pins of the broker and Dispatch alone, though the pins file names an edge listener
        // whose file the deployment repository lacks.
        expect(rows.get("pins")?.got).not.toContain("edge-listener");
        expect(rows.get("unlisted")?.got).toContain("refused 409 PERSON_NOT_LISTED");
        expect(rows.get("T5")?.got).toContain("T5-cookie at at most");
        expect(rows.get("T5")?.got).toContain("T5-passkey at at most");
        // The workflow got the browser checks, Dispatch's routed control, the owner's one link
        // (not the link OUTSIDE_WORKFLOW_INPUTS held), the issue row's key and the probe grant,
        // the safe grant discovered only through its existing holder's self metadata, on stdin.
        const links = readFileSync(join(run.state, "links"), "utf8").trim().split("\n");
        expect(links).toHaveLength(1);
        const inputs = JSON.parse(
          readFileSync(join(run.state, "workflow-inputs.json"), "utf8")
        ) as Record<string, string>;
        expect(inputs).toEqual({
          checks: "browser",
          project: "EXAMPLE",
          routed_controls: "dispatch-healthz",
          invite_url: links[0],
          sweep_member_issue: "EXAMPLE-7",
          grants_probe_id: serviceGrant,
          sweep_project: "PRIV",
          sweep_fills: expect.any(String),
        });
        // The grants control came from the holder's two self reads, never a full member's list.
        expect(rows.get("grants")?.got).toContain(
          `the same service holder ${serviceEnrollment} held safe grant ${serviceGrant} before and after the run`
        );
        expect(run.seen).not.toContain("GET /api/v1/credential-grants");
        expect(readFileSync(join(run.state, "self-reads"), "utf8")).toBe(holderReadsAround);
        expect(readFileSync(join(run.state, "workflow-args"), "utf8")).not.toContain(linkToken);
        expect(`${run.stdout}${run.stderr}`).not.toContain(linkToken);
        // The window was read from the step's status; the owner's remove took the person off.
        expect(existsSync(join(run.state, "window-reads"))).toBe(true);
        expect(readFileSync(join(run.state, "listed"), "utf8")).not.toContain(
          "outside-e2e@example.com"
        );
        // Only the existing holder's identity and self reads; no helper, enrollment or secret read.
        expect(readFileSync(join(run.state, "agent-secrets-calls"), "utf8")).toBe(
          "identity --source\nself --json\nidentity --source\nself --json\n"
        );
        expect(run.seen).not.toContain("POST /api/v1/me/agent-tokens");
        expect(run.seen).not.toContain("GET /api/v1/projects/EXAMPLE/access");
        // The control: under OUTSIDE_GATE=all the edge listener's pin is read, and holds the gate.
        expect(rowsOf(control.stdout).get("pins")).toMatchObject({ verdict: "UNKNOWN" });
        expect(rowsOf(control.stdout).get("pins")?.got).toContain("edge-listener");
      },
      // Two preparations, then the control run and the browser run one after another, each a
      // bounded child under the short bound.
      rowGuard("short", "short")
    );

    test(
      "the owner rows: a token refused 403 BROWSER_SESSION_REQUIRED starts no run, an address already listed gets a link and fails unlisted, a remove that removes nobody holds T5, and OUTSIDE_PUBLIC_COMMAND is refused",
      async () => {
        const [session, listed, kept, local] = await runStandIns(
          browserRun({ invite: "browser-session" }),
          browserRun({ unlistedListed: true }),
          browserRun({ removeNothing: true }),
          browserRun({ publicCommand: true })
        );
        if (
          session === undefined ||
          listed === undefined ||
          kept === undefined ||
          local === undefined
        ) {
          throw new Error("four runs, want four");
        }
        // Today's Dispatch answers an owner's token on the invite route 403
        // BROWSER_SESSION_REQUIRED: no link, so no run, and nothing reads PASS from it.
        expect({ verdicts: verdictsOf(session.stdout), stdout: session.stdout }).toMatchObject({
          verdicts: {
            unlisted: "UNKNOWN",
            T5: "UNKNOWN",
            refusals: "UNKNOWN",
            "sign-in": "UNKNOWN",
            public: "UNKNOWN",
            sweep: "UNKNOWN",
          },
        });
        expect(rowsOf(session.stdout).get("unlisted")?.got).toContain(
          "refused 403 BROWSER_SESSION_REQUIRED"
        );
        expect(rowsOf(session.stdout).get("public")?.got).toContain("no invitation link");
        expect(existsSync(join(session.state, "workflow-args"))).toBe(false);
        expect(session.code).toBe(2);
        // An address on the list gets its link: unlisted FAILs, and prints no link.
        expect({ verdicts: verdictsOf(listed.stdout), stdout: listed.stdout }).toMatchObject({
          verdicts: { unlisted: "FAIL", T5: "PASS", public: "PASS" },
        });
        expect(rowsOf(listed.stdout).get("unlisted")?.got).toContain(
          `made a link for ${unlistedPerson}`
        );
        expect(readFileSync(join(listed.state, "links"), "utf8").trim().split("\n")).toHaveLength(
          2
        );
        expect(`${listed.stdout}${listed.stderr}`).not.toContain(linkToken);
        expect(listed.code).toBe(1);
        // The run's own T5 rows pass, yet the list still names the person: no removal was made.
        expect({ verdicts: verdictsOf(kept.stdout), stdout: kept.stdout }).toMatchObject({
          verdicts: { T5: "UNKNOWN", unlisted: "PASS", public: "PASS" },
        });
        expect(rowsOf(kept.stdout).get("T5")?.got).toContain("the access list reads true");
        expect(kept.code).toBe(2);
        // A local public command cannot open the browser gate's window: no run starts.
        expect({ verdicts: verdictsOf(local.stdout), stdout: local.stdout }).toMatchObject({
          verdicts: { T5: "UNKNOWN", public: "UNKNOWN", refusals: "UNKNOWN" },
        });
        expect(rowsOf(local.stdout).get("public")?.got).toContain("OUTSIDE_PUBLIC_COMMAND");
        expect(existsSync(join(local.state, "workflow-args"))).toBe(false);
      },
      rowGuard({ atOnce: ["short", "short"] }, { atOnce: ["short", "short"] })
    );

    test.each([
      { rows: ["FAIL", "PASS"] as const, self: undefined, verdict: "FAIL" },
      { rows: ["PASS", "FAIL"] as const, self: undefined, verdict: "FAIL" },
      { rows: ["FAIL", "PASS"] as const, self: "absent" as const, verdict: "FAIL" },
      { rows: ["PASS", "FAIL"] as const, self: "absent" as const, verdict: "FAIL" },
      { rows: ["UNKNOWN", "PASS"] as const, self: undefined, verdict: "UNKNOWN" },
      { rows: ["PASS", "UNKNOWN"] as const, self: undefined, verdict: "UNKNOWN" },
      { rows: ["PASS", "unexpected"] as const, self: undefined, verdict: "UNKNOWN" },
      { rows: ["PASS", ""] as const, self: undefined, verdict: "UNKNOWN" },
      { rows: "none" as const, self: undefined, verdict: "UNKNOWN" },
    ])(
      "grants driver rows $rows with holder $self read $verdict",
      async ({ rows, self, verdict }) => {
        const [run] = await runStandIns(browserRun({ grantRows: rows, self }));
        if (run === undefined) throw new Error("one run, want one");
        expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
          verdicts: { grants: verdict, gate: verdict },
        });
        expect(run.code).toBe(verdict === "FAIL" ? 1 : 2);
        expect(probeOf(run)).toBe(self === "absent" ? undefined : serviceGrant);
        if (self === "absent") {
          expect(existsSync(join(run.state, "self-reads"))).toBe(false);
        } else {
          expect(readFileSync(join(run.state, "self-reads"), "utf8")).toBe(holderReadsAround);
        }
        if (rows === "none") {
          expect(rowsOf(run.stdout).get("grants")?.got).toContain(
            "the run left no outside-edge-grants.tsv"
          );
        }
      },
      rowGuard("short")
    );

    const unsafeHolderReads = [
      ["failed command", holderSelf(), 1],
      ["empty output", "", 0],
      ["whitespace output", " \n\t", 0],
      ["malformed JSON", `${holderSelf()} trailing`, 0],
      ["null response", "null", 0],
      ["null enrollment", holderSelf({ enrollment_id: null }), 0],
      ["missing enrollment", holderSelf({ enrollment_id: undefined }), 0],
      ["empty enrollment", holderSelf({ enrollment_id: "" }), 0],
      ["missing operator", holderSelf({ operator: undefined, nested: { operator: null } }), 0],
      ["named operator", holderSelf({ operator: fullLogin }), 0],
      ["missing kind", holderSelf({ kind: undefined }), 0],
      ["non-pod kind", holderSelf({ kind: "machine" }), 0],
      ["missing approver", holderSelf({}, { approver: undefined, nested: { approver: null } }), 0],
      ["named approver", holderSelf({}, { approver: fullLogin }), 0],
      ["anyone approver", holderSelf({}, { approver: "anyone" }), 0],
      ["missing grant id", holderSelf({}, { grant_id: undefined }), 0],
      ["empty grant id", holderSelf({}, { grant_id: "" }), 0],
      ["missing expiry", holderSelf({}, { expires_at: undefined }), 0],
      ["invalid expiry", holderSelf({}, { expires_at: "2099-02-30T00:00:00Z" }), 0],
      ["expired grant", holderSelf({}, { expires_at: "2000-01-01T00:00:00Z" }), 0],
      ["empty grants", holderSelf({ grants: [] }), 0],
      ["null grants", holderSelf({ grants: null }), 0],
      ["missing grants", holderSelf({ grants: undefined }), 0],
    ] as const;

    test.each(unsafeHolderReads.map(([fault, stdout, exit]) => ({ fault, stdout, exit })))(
      "grants reject $fault before and after the workflow",
      async ({ fault, stdout, exit }) => {
        const [before, after] = await runStandIns(
          browserRun({ self: { before: { stdout, exit } } }),
          browserRun({ self: { after: { stdout, exit } } })
        );
        if (before === undefined || after === undefined) throw new Error("two runs, want two");
        for (const [phase, run] of [
          ["before", before],
          ["after", after],
        ] as const) {
          const where = `${fault} ${phase} the workflow`;
          expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }, where).toMatchObject({
            verdicts: { grants: "UNKNOWN", gate: "UNKNOWN" },
          });
          expect(run.code, where).toBe(2);
          expect(probeOf(run), where).toBe(phase === "before" ? undefined : serviceGrant);
          // A first read that fails retains no holder, so no second read is made after it.
          expect(readFileSync(join(run.state, "self-reads"), "utf8"), where).toBe(
            phase === "before" ? holderReadBefore : holderReadsAround
          );
          expect(run.seen, where).not.toContain("GET /api/v1/credential-grants");
          expect(`${run.stdout}${run.stderr}`, where).not.toContain("trailing");
          expect(`${run.stdout}${run.stderr}`, where).not.toContain(
            "holder adapter private diagnostic"
          );
        }
      },
      rowGuard({ atOnce: ["short", "short"] })
    );

    test.each([
      {
        change: "enrollment changed",
        after: holderSelf({ enrollment_id: "another-holder" }),
        verdict: "UNKNOWN",
      },
      {
        change: "original grant missing",
        after: holderSelf({}, { grant_id: "another-grant" }),
        verdict: "UNKNOWN",
      },
      {
        change: "list reordered with a different eligible first grant",
        after: holderSelf({
          grants: [
            {
              grant_id: "another-grant",
              request_id: "another-request",
              approver: null,
              expires_at: null,
            },
            {
              grant_id: serviceGrant,
              request_id: "original-request",
              approver: null,
              expires_at: "2099-01-01T00:00:00Z",
            },
          ],
        }),
        verdict: "PASS",
      },
    ])(
      "grants retain holder and probe: $change",
      async ({ after, verdict }) => {
        const [run] = await runStandIns(browserRun({ self: { after: { stdout: after } } }));
        if (run === undefined) throw new Error("one run, want one");
        expect({ verdicts: verdictsOf(run.stdout), stdout: run.stdout }).toMatchObject({
          verdicts: { grants: verdict, gate: verdict },
        });
        expect(run.code).toBe(verdict === "PASS" ? 0 : 2);
        expect(probeOf(run)).toBe(serviceGrant);
        expect(readFileSync(join(run.state, "self-reads"), "utf8")).toBe(holderReadsAround);
      },
      rowGuard("short")
    );

    test(
      "the owner's acts by the owner's browser session, with the called origin's Origin: every row passes with no owner command; a write sent another Origin is refused 403 ORIGIN_REFUSED, which the rows name; and with neither, the rows read UNKNOWN naming both",
      async () => {
        const origin = '--origin "$OUTSIDE_TAILNET_DISPATCH_URL"';
        let originReplacements = 0;
        const [byCookie, otherOrigin, neither] = await runStandIns(
          browserRun({ ownerByCookie: true }),
          {
            ...browserRun({ ownerByCookie: true }),
            legChange: (text) => {
              // The copy hook also sees the files sourced by the tailnet leg.
              if (!text.includes(origin)) return text;
              originReplacements++;
              return text.replace(origin, '--origin "https://elsewhere.example"');
            },
          },
          { ...browserRun({ ownerByCookie: true }), cookie: "absent" }
        );
        expect(originReplacements).toBe(1);
        if (byCookie === undefined || otherOrigin === undefined || neither === undefined) {
          throw new Error("three runs, want three");
        }
        expect({ verdicts: verdictsOf(byCookie.stdout), stdout: byCookie.stdout }).toMatchObject({
          verdicts: Object.fromEntries(browserRows.map((name) => [name, "PASS"])),
        });
        expect(byCookie.seen).toEqual(
          expect.arrayContaining([
            "PUT /api/v1/projects/EXAMPLE/access/people/outside-e2e@example.com",
            "GET /api/v1/projects/EXAMPLE/access",
            "POST /api/v1/projects/EXAMPLE/access/people/outside-e2e@example.com/invitations",
            "DELETE /api/v1/projects/EXAMPLE/access/people/outside-e2e@example.com",
          ])
        );
        expect(rowsOf(byCookie.stdout).get("unlisted")?.got).toContain(
          "refused 409 PERSON_NOT_LISTED"
        );
        expect(`${byCookie.stdout}${byCookie.stderr}`).not.toContain(linkToken);
        // The control: the same acts sent another Origin are refused, and no run starts.
        expect({
          verdicts: verdictsOf(otherOrigin.stdout),
          stdout: otherOrigin.stdout,
        }).toMatchObject({ verdicts: { unlisted: "UNKNOWN", public: "UNKNOWN", T5: "UNKNOWN" } });
        expect(rowsOf(otherOrigin.stdout).get("unlisted")?.got).toContain(
          "refused 403 ORIGIN_REFUSED"
        );
        expect(rowsOf(otherOrigin.stdout).get("public")?.got).toContain(
          "exited 1 (403 ORIGIN_REFUSED)"
        );
        expect(existsSync(join(otherOrigin.state, "workflow-args"))).toBe(false);
        // Neither a command nor the session: each owner row names both.
        expect(verdictsOf(neither.stdout)).toMatchObject({
          unlisted: "UNKNOWN",
          public: "UNKNOWN",
        });
        expect(rowsOf(neither.stdout).get("unlisted")?.got).toContain(
          "neither OUTSIDE_OWNER_INVITE_COMMAND nor the owner's browser session OUTSIDE_FULL_COOKIE_FILE is given"
        );
        expect(existsSync(join(neither.state, "workflow-args"))).toBe(false);
      },
      rowGuard({ atOnce: ["short", "short"] }, "short")
    );
  }
);
