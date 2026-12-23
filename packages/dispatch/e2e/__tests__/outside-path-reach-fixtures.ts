import { test } from "bun:test";
import { randomUUID } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { holdRefusedPort } from "@legion/test-fixtures/refused-port";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { shellQuote } from "../../scripts/shell-quote";
import type { Answers, Seen } from "./outside-path-reach-origin";

export const script = fileURLToPath(
  new URL("../acceptance/outside-path-reach.sh", import.meta.url)
);
export const withoutTools = skipWithout("bash", "curl", "sleep");
export const bash = hostTool("bash") ?? "bash";
export const curl = hostTool("curl") ?? "curl";
const hostSleep = hostTool("sleep") ?? "sleep";
const mkdir = hostTool("mkdir") ?? "mkdir";
const hostEnv = hostTool("env") ?? "env";

export const CURL_VERSION_LINE =
  "curl 7.40.0 (a stand-in for the curl of this host) libcurl/7.40.0";

const rowTimeout = 109_000;

export function row(skip: boolean) {
  return (name: string, body: () => Promise<void>) => test.skipIf(skip)(name, body, rowTimeout);
}

const probingRowTimeout = 435_000;

export function probingRow(skip: boolean) {
  return (name: string, body: () => Promise<void>) =>
    test.skipIf(skip)(name, body, probingRowTimeout);
}

const originSeconds = String((2 * probingRowTimeout) / 1000);

export function originProbe(origin: string): string {
  return `*'%{time_connect}'*' ${origin}/healthz'`;
}

export function untilExists(file: string): string {
  return `until [ -e ${file} ]; do kill -0 ${process.pid} 2>/dev/null || exit 70; ${hostSleep} 0.05; done`;
}

export const locales = ["C", "C.UTF-8", "en_US.UTF-8"];

export const blackhole = { host: "192.0.2.1", port: 4222 };

export interface Run {
  code: number;
  stdout: string;
  stderr: string;
}

export function lineFor(run: Run, name: string): string {
  const prefix = name === "origin" ? "control origin " : `target ${name} `;
  const lines = run.stdout.split("\n").filter((each) => each.startsWith(prefix));
  if (lines.length !== 1) {
    throw new Error(`${lines.length} lines for ${name} in:\n${run.stdout}\nstderr:\n${run.stderr}`);
  }
  return lines[0] ?? "";
}

export function verdict(run: Run): string {
  return run.stdout.trimEnd().split("\n").at(-1) ?? "";
}

export function byteRefusal(where: string, offset: number): string {
  const bytes = readFileSync(where);
  const line = bytes.subarray(0, offset).filter((byte) => byte === 0x0a).length + 1;
  const hex = (bytes[offset] ?? 0).toString(16).toUpperCase().padStart(2, "0");
  return (
    `UNKNOWN: line ${line} of ${where} holds byte 0x${hex} at offset ${offset}, which is not ` +
    "printable ASCII, a tab or LF: write the list in ASCII, one target per line, with LF or CRLF line endings"
  );
}

export interface Fake<Entry> {
  port: number;
  seen(): Promise<Entry[]>;
  stop(): Promise<void>;
}

export function fakeHost<Config, Entry>(
  program: string,
  what: string
): (config: Config) => Promise<Fake<Entry>> {
  return async (config) => {
    const child = Bun.spawn([process.execPath, program], {
      stdin: "pipe",
      stdout: "pipe",
      stderr: "inherit",
    });
    const stop = async () => {
      child.kill();
      await child.exited;
    };
    try {
      const reader = child.stdout.getReader();
      const decoder = new TextDecoder();
      let printed = "";
      while (!printed.includes("\n")) {
        const { done, value } = await reader.read();
        if (done) break;
        printed += decoder.decode(value, { stream: true });
      }
      await reader.cancel();
      const controlPort = Number(printed.split("\n")[0]);
      if (!(controlPort > 0)) {
        throw new Error(`${what} printed no port: ${JSON.stringify(printed)}`);
      }
      const call = async (path: string, init?: RequestInit) => {
        const named = `${init?.method ?? "GET"} ${path}`;
        let response: Response;
        try {
          response = await fetch(`http://127.0.0.1:${controlPort}${path}`, init);
        } catch (error) {
          throw new Error(`${what} did not answer ${named}`, { cause: error });
        }
        if (!response.ok) {
          throw new Error(
            `${what} answered ${named} with ${response.status}: ${await response.text()}`
          );
        }
        return response;
      };
      const started = await call("/", { method: "POST", body: JSON.stringify(config) });
      const { port } = (await started.json()) as { port: number };
      return {
        port,
        async seen() {
          return (await (await call("/seen")).json()) as Entry[];
        },
        stop,
      };
    } catch (error) {
      await stop();
      throw error;
    }
  };
}

const dispatchHost = fakeHost<Answers, Seen>(
  fileURLToPath(new URL("./outside-path-reach-origin.ts", import.meta.url)),
  "a fake Dispatch host"
);

export function fakeDispatch(
  health = 200,
  projects = 401,
  refusal: object = { code: "NO_IDENTITY" }
): Promise<Fake<Seen>> {
  return dispatchHost({ health, projects, refusal });
}

export async function closedPort(): Promise<number> {
  return holdRefusedPort().port;
}

export function closingTarget() {
  return Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        socket.end();
      },
      data() {},
    },
  });
}

export function holdingTarget(port = 0) {
  return Bun.listen({
    hostname: "127.0.0.1",
    port,
    socket: {
      open(socket) {
        socket.write("INFO {}\r\n");
      },
      data() {},
    },
  });
}

const listFeeder = [
  "via=$1 first=$2 later=$3 pause=$4 hold=$5 sleep=$6 mkfifo=$7 fifo=$8 ended=$9",
  "shift 9",
  "feed() {",
  '  printf "%s" "$first"',
  '  [ -z "$later" ] || {',
  '    n=0; while [ "$n" -lt 128 ]; do printf "#%*s\\n" 1022 ""; n=$((n + 1)); done',
  '    "$sleep" "$pause"; printf "%s" "$later"',
  "  }",
  '  [ -z "$hold" ] || until [ -e "$ended" ]; do kill -0 "$PPID" 2>/dev/null || exit 70; "$sleep" 0.05; done',
  "}",
  "case $via in",
  '  stdin) feed | { OUTSIDE_PATH_TARGETS=/dev/stdin "$@"; status=$?; : >"$ended"; exit "$status"; } ;;',
  "  fifo)",
  '    "$mkfifo" "$fifo" || exit 70',
  '    feed >"$fifo" &',
  "    writer=$!",
  '    OUTSIDE_PATH_TARGETS=$fifo "$@"',
  "    status=$?",
  '    : >"$ended"',
  '    kill "$writer" 2>/dev/null',
  '    exit "$status"',
  "    ;;",
  '  substitution) OUTSIDE_PATH_TARGETS=<(feed) "$@"; status=$?; : >"$ended"; exit "$status" ;;',
  "esac",
].join("\n");

const eachRunner = [
  "env=$1 shell=$2 script=$3 out=$4 together=$5",
  "shift 5",
  "n=0",
  'while [ "$#" -gt 0 ]; do',
  "  count=$1",
  "  shift",
  "  (",
  // biome-ignore lint/suspicious/noTemplateCurlyInString: bash's slice of its arguments, the run's variables.
  '    (exec "$env" -- "${@:1:count}" "$shell" "$script" </dev/null >"$out/$n.out" 2>"$out/$n.err")',
  '    printf "%s" "$?" >"$out/$n.code"',
  "  ) &",
  '  shift "$count"',
  "  n=$((n + 1))",
  "  [ $((n % together)) -ne 0 ] || wait",
  "done",
  "wait",
].join("\n");

export function reachFixtures() {
  const scratch = temporaryDirectory("outside-path-reach", {
    root: memoryRoot({ need: 6 * 8 * 2 ** 20 }),
  });
  const standIns = join(scratch, "curl-stand-in");
  const curlStandIn = join(standIns, "curl");
  function writeCurlStandIn(): void {
    if (existsSync(curlStandIn)) return;
    mkdirSync(standIns, { recursive: true });
    writeFileSync(
      curlStandIn,
      `#!${bash}\ncase "$*" in "-q --version") echo '${CURL_VERSION_LINE}'; exit 0 ;; esac\nexec ${curl} "$@"\n`,
      { mode: 0o755 }
    );
  }

  function runEnvironment(home: string, path: string | undefined): Record<string, string> {
    writeCurlStandIn();
    return {
      HOME: home,
      PATH: path ?? `${standIns}:${process.env.PATH ?? ""}`,
      TMPDIR: tmpdir(),
      OUTSIDE_PATH_ALLOW_HTTP: "1",
      OUTSIDE_PATH_ORIGIN_CONNECT_SECONDS: originSeconds,
      OUTSIDE_PATH_ORIGIN_READ_SECONDS: originSeconds,
    };
  }

  async function drive(
    env: Record<string, string>,
    options: {
      path?: string;
      curlrc?: string;
      shell?: string;
      stdin?: string;
      stdinLater?: string;
      stdinPause?: string;
      stdinHeld?: boolean;
      via?: "stdin" | "fifo" | "substitution";
    } = {}
  ): Promise<Run> {
    const home = join(scratch, `home-${randomUUID()}`);
    if (options.curlrc !== undefined) {
      mkdirSync(home);
      writeFileSync(join(home, ".curlrc"), options.curlrc);
    }
    const argv =
      options.stdin === undefined
        ? [options.shell ?? bash, script]
        : [
            bash,
            "-c",
            listFeeder,
            "drive",
            options.via ?? "stdin",
            options.stdin,
            options.stdinLater ?? "",
            options.stdinPause ?? "0",
            options.stdinHeld === true ? "held" : "",
            hostSleep,
            hostTool("mkfifo") ?? "mkfifo",
            join(scratch, `fifo-${randomUUID()}`),
            join(scratch, `ended-${randomUUID()}`),
            options.shell ?? bash,
            script,
          ];
    const child = Bun.spawn(argv, {
      env: { ...runEnvironment(home, options.path), ...env },
      stdin: "ignore",
      stderr: "pipe",
      stdout: "pipe",
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { code, stdout, stderr };
  }

  async function driveEach(
    runs: Record<string, string>[],
    options: { path?: string; together?: number } = {}
  ): Promise<Run[]> {
    for (const name of runs.flatMap(Object.keys)) {
      if (name === "" || name.includes("=")) {
        throw new Error(`driveEach cannot pass ${JSON.stringify(name)}: no environment holds it`);
      }
    }
    const out = join(scratch, `each-${randomUUID()}`);
    mkdirSync(out);
    const child = Bun.spawn(
      [
        bash,
        "-c",
        eachRunner,
        "each",
        hostEnv,
        bash,
        script,
        out,
        String(options.together ?? runs.length),
        ...runs.flatMap((env) => [
          String(Object.keys(env).length),
          ...Object.entries(env).map(([name, value]) => `${name}=${value}`),
        ]),
      ],
      {
        env: runEnvironment(join(scratch, `home-${randomUUID()}`), options.path),
        stdin: "ignore",
        stdout: "ignore",
        stderr: "pipe",
      }
    );
    const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    if (code !== 0) throw new Error(`the runner of ${runs.length} runs exited ${code}:\n${stderr}`);
    try {
      return runs.map((_, n) => {
        try {
          const exit = readFileSync(join(out, `${n}.code`), "utf8");
          if (!/^\d+$/.test(exit))
            throw new Error(`it left no exit code (${JSON.stringify(exit)})`);
          return {
            code: Number(exit),
            stdout: readFileSync(join(out, `${n}.out`), "utf8"),
            stderr: readFileSync(join(out, `${n}.err`), "utf8"),
          };
        } catch (error) {
          throw new Error(
            `run ${n} of ${runs.length}: ${(error as Error).message}; the runner's stderr:\n${stderr}`
          );
        }
      });
    } finally {
      rmSync(out, { recursive: true, force: true });
    }
  }

  function targets(...lines: string[]): string {
    return written(lines.map((line) => `${line}\n`).join(""));
  }

  function written(text: string | Uint8Array): string {
    const path = join(scratch, `targets-${randomUUID()}.txt`);
    writeFileSync(path, text);
    return path;
  }

  async function list(...extra: string[]): Promise<string> {
    return targets(
      "# name host port, the address each name stands for beside it",
      `closed-a 127.0.0.1 ${await closedPort()}`,
      `closed-b 127.0.0.1 ${await closedPort()} # 127.0.0.1`,
      ...extra
    );
  }

  function pathOf(...programs: string[]): string {
    const directory = join(scratch, `path-${randomUUID()}`);
    mkdirSync(directory);
    for (const program of programs) {
      const found = program === "curl" ? curlStandIn : hostTool(program);
      if (found === null) throw new Error(`${program} is not on this host's PATH`);
      symlinkSync(found, join(directory, program));
    }
    return directory;
  }

  function pathWithCurl(answers: string): string {
    const path = pathOf("bash", "sleep");
    writeFileSync(
      join(path, "curl"),
      `#!${bash}\n${answers}\nexec ${shellQuote(curlStandIn)} "$@"\n`,
      { mode: 0o755 }
    );
    return path;
  }

  function standInSleep(path: string, body: string): void {
    const sleep = join(path, "sleep");
    unlinkSync(sleep);
    writeFileSync(sleep, `#!${bash}\n${body}\n`, { mode: 0o755 });
  }

  function pathRounds(
    paced: Record<string, string>,
    answers: string
  ): { path: string; log: string } {
    const rounds = join(scratch, `rounds-${randomUUID()}`);
    mkdirSync(rounds);
    const log = join(rounds, "log");
    const claim = (name: string) =>
      `round=1; until ${mkdir} "$rounds/${name}-$round" 2>/dev/null; do ` +
      `[ -d "$rounds/${name}-$round" ] || exit 70; round=$((round + 1)); done`;
    const path = pathWithCurl(
      [
        `rounds=${shellQuote(rounds)} log=${shellQuote(log)} target= round=`,
        'case "$*" in',
        ...Object.entries(paced).map(
          ([name, at]) => `  *telnet://${at} | ${originProbe(`http://${at}`)}) target=${name} ;;`
        ),
        "esac",
        'if [ -n "$target" ]; then',
        `  ${claim("$target")}`,
        '  echo "probe $target $round" >>"$log"',
        '  : >"$rounds/$target-$round/logged"',
        "fi",
        answers,
      ].join("\n")
    );
    standInSleep(
      path,
      [
        `rounds=${shellQuote(rounds)} log=${shellQuote(log)}`,
        claim("sleep"),
        `for target in ${Object.keys(paced).join(" ")}; do`,
        `  ${untilExists('"$rounds/$target-$round/logged"')}`,
        "done",
        `${hostSleep} "$@"`,
        "status=$?",
        'echo "slept $*" >>"$log"',
        'exit "$status"',
      ].join("\n")
    );
    return { path, log };
  }

  const v6Only = () =>
    pathWithCurl(`case "$*" in *'telnet://['*) printf '0.000010 0.000000'; exit 7 ;; esac`);

  return {
    scratch,
    drive,
    driveEach,
    targets,
    written,
    list,
    pathOf,
    pathWithCurl,
    standInSleep,
    pathRounds,
    v6Only,
  };
}
