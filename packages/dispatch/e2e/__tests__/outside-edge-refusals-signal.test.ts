import { describe, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { rowLimit } from "./bounded-subprocess";
import {
  canaryBody,
  edgeFixtures,
  type Line,
  linesOf,
  passVerdict,
  planted,
  probeLine,
  production,
  refusals,
  routed,
  routedTable,
  said,
  script,
  scriptName,
  sent,
  standIn,
  withoutTools,
} from "./outside-edge-refusals-fixtures";
import { bash, closedPort, curl, verdict } from "./outside-path-reach-fixtures";

const { check, directoryOf, listFile, planLists } = edgeFixtures(import.meta.url);

describe(`${scriptName}: a signal`, () => {
  for (const mode of ["held open", "never opened"]) {
    test.skipIf(withoutTools)(
      `reads UNKNOWN at once, never 143 with nothing printed, when a signal to its own process comes while it reads a list ${mode}${mode === "held open" ? ", and leaves no reader on it" : ""}`,
      async () => {
        const fifo = join(directoryOf("fifo"), "refusals");
        const routedPipe = join(directoryOf("fifo"), "routed");
        const sleep = hostTool("sleep") ?? "sleep";
        const wrapper = [
          "shell=$1 script=$2 mode=$3 fifo=$4 routed=$5 table=$6",
          'mkfifo "$fifo" || exit 70',
          '[ "$mode" = "held open" ] || mkfifo "$routed" || exit 70',
          '"$shell" "$script" &',
          "pid=$!",
          'if [ "$mode" = "held open" ]; then exec 3>"$fifo"; else printf "%s\\n" "$table" >"$routed"; fi',
          `${sleep} 0.2`,
          'kill -TERM "$pid"',
          "end=$((SECONDS + 40))",
          `while kill -0 "$pid" 2>/dev/null && [ "$SECONDS" -lt "$end" ]; do ${sleep} 0.05; done`,
          'if kill -0 "$pid" 2>/dev/null; then held=no; else held=yes; fi',
          "left=''",
          'if [ "$mode" = "held open" ] && [ "$held" = yes ]; then',
          "  if (printf x >&3) 2>/dev/null; then left=', a reader left on it: yes'; else left=', a reader left on it: no'; fi",
          "fi",
          'if [ "$mode" = "held open" ]; then exec 3>&-; elif [ "$held" = no ]; then exec 3<>"$fifo"; exec 3>&-; fi',
          'wait "$pid"',
          'printf "exit %s, ended while the list was held: %s%s\\n" "$?" "$held" "$left" >&2',
        ].join("\n");
        const run = await check(
          `signal while reading, ${mode}`,
          {
            OUTSIDE_EDGE_ADDRESS: `http://127.0.0.1:${await closedPort()}`,
            OUTSIDE_EDGE_ROUTED: mode === "held open" ? listFile(routedTable) : routedPipe,
            OUTSIDE_EDGE_REFUSALS: fifo,
          },
          {
            argv: [
              bash,
              "-c",
              wrapper,
              "signal-while-reading",
              bash,
              script,
              mode,
              fifo,
              routedPipe,
              routedTable.join("\n"),
            ],
            bound: "short",
          }
        );
        expect(run.stdout, said(run)).toBe(
          "UNKNOWN: the run was stopped by a signal before its verdict\n"
        );
        expect(run.stderr, said(run)).toBe(
          `exit 2, ended while the list was held: yes${mode === "held open" ? ", a reader left on it: no" : ""}\n`
        );
        expect(run.code, said(run)).toBe(0);
      },
      rowLimit("short")
    );
  }

  function signallingCurl(when: string): string {
    const directory = directoryOf("path");
    writeFileSync(
      join(directory, "curl"),
      [
        `#!${bash}`,
        `case " $* " in *" --version "*) exec ${curl} "$@" ;; esac`,
        "signal() {",
        "  local p=$PPID target='' stat",
        '  while [ "$p" -gt 1 ] && [ -r "/proc/$p/stat" ]; do',
        `    case $(tr '\\0' ' ' <"/proc/$p/cmdline") in *"${script}"*) target=$p ;; esac`,
        '    stat=$(cat "/proc/$p/stat")',
        // biome-ignore lint/suspicious/noTemplateCurlyInString: bash's own expansion, the fields after the command name.
        "    set -- ${stat##*) }",
        "    p=$2",
        "  done",
        '  [ -z "$target" ] || kill -TERM "$target"',
        "}",
        `case " $* " in *'${when}'*) signal ;; esac`,
        `exec ${curl} "$@"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    return `${directory}:${process.env.PATH ?? ""}`;
  }

  test.skipIf(withoutTools || !existsSync("/proc/self/stat"))(
    "reads UNKNOWN, never PASS, when a signal stops the run before its verdict, and leaves no scratch behind",
    async () => {
      const edge = await standIn(production);
      try {
        const tmp = directoryOf("tmp");
        const run = await check(
          "signal",
          { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() },
          { path: signallingCurl(""), tmp }
        );
        expect(verdict(run), said(run)).toBe(
          "UNKNOWN: the run was stopped by a signal before its verdict"
        );
        expect(run.code, said(run)).toBe(2);
        expect(linesOf(run, "refused"), said(run)).toEqual([]);
        expect(await edge.seen()).toEqual([sent(routed[0] as Line)]);
        expect(readdirSync(tmp)).toEqual([]);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  test.skipIf(withoutTools || !existsSync("/proc/self/stat"))(
    "fails naming the line reached, never reads UNKNOWN, when a signal stops the run after a line was reached",
    async () => {
      const [first, second] = refusals as [Line, Line];
      const edge = await standIn([planted(first), ...production]);
      try {
        const tmp = directoryOf("tmp");
        const run = await check(
          "signal after reached",
          { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() },
          { path: signallingCurl(` Host: ${second.host} `), tmp }
        );
        expect(linesOf(run, "REACHED"), said(run)).toEqual([
          probeLine("REACHED", first.name, 200, "canary", canaryBody),
        ]);
        expect(verdict(run), said(run)).toBe(
          `FAIL: reached ${first.name}, before a signal stopped the run`
        );
        expect(run.code, said(run)).toBe(1);
        expect((await edge.seen()).at(-1)).toEqual(sent(second));
        expect(readdirSync(tmp)).toEqual([]);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  test.skipIf(withoutTools)(
    "fails naming the line reached when a signal comes between recording a REACHED line and printing it",
    async () => {
      const [first] = refusals as [Line];
      const text = readFileSync(script, "utf8");
      const branch = "    REACHED)\n";
      const at = text.indexOf(branch);
      expect(at, "the script's REACHED branch").toBeGreaterThan(-1);
      expect(text.indexOf(branch, at + 1), "a second REACHED branch").toBe(-1);
      let end = at + branch.length;
      while (text.slice(end).trimStart().startsWith("#")) end = text.indexOf("\n", end) + 1;
      end = text.indexOf("\n", end) + 1;
      const copy = join(directoryOf("copy"), scriptName);
      writeFileSync(copy, `${text.slice(0, end)}      kill -TERM $$\n${text.slice(end)}`, {
        mode: 0o755,
      });
      const edge = await standIn([planted(first), ...production]);
      try {
        const run = await check(
          "signal between record and print",
          { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() },
          { argv: [bash, copy] }
        );
        expect(verdict(run), said(run)).toBe(
          `FAIL: reached ${first.name}, before a signal stopped the run`
        );
        expect(run.code, said(run)).toBe(1);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );

  test.skipIf(withoutTools || hostTool("rm") === null)(
    "prints one verdict and leaves no directory when a signal comes during the exit's cleanup",
    async () => {
      const edge = await standIn(production);
      try {
        const directory = directoryOf("path");
        writeFileSync(
          join(directory, "rm"),
          [`#!${bash}`, 'kill -TERM "$PPID"', `exec ${hostTool("rm")} "$@"`, ""].join("\n"),
          { mode: 0o755 }
        );
        const tmp = directoryOf("tmp");
        const run = await check(
          "signal during cleanup",
          { OUTSIDE_EDGE_ADDRESS: edge.address, ...planLists() },
          { path: `${directory}:${process.env.PATH ?? ""}`, tmp }
        );
        expect(
          run.stdout.split("\n").filter((line) => /^(PASS|FAIL|UNKNOWN):/.test(line)),
          said(run)
        ).toEqual([passVerdict]);
        expect(run.code, said(run)).toBe(0);
        expect(readdirSync(tmp)).toEqual([]);
      } finally {
        await edge.stop();
      }
    },
    rowLimit("edgeRun")
  );
});
