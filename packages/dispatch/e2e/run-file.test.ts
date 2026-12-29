import { describe, expect, test } from "bun:test";
import { chmodSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { runFile } from "./run-file";

const makeDirectory = temporaryDirectories("run-file");

function outcome(run: Promise<unknown>): Promise<unknown> {
  return run.then(
    (output) => ({ output }),
    (error: unknown) => error
  );
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  test.each([36, 64])("runFile fails a child that signal %d ends, and names it", async (signal) => {
    const script = `echo out; echo err >&2; kill -${signal} $$`;
    expect(await outcome(runFile("sh", ["-c", script]))).toMatchObject({
      cmd: `sh -c ${script}`,
      code: null,
      message: expect.stringMatching(new RegExp(`\\bsignal ${signal}\\nerr\\n$`)),
      signal,
      stderr: "err\n",
      stdout: "out\n",
    });
  });
});

test("runFile names the SIGTERM that ends a child", async () => {
  expect(await outcome(runFile("sh", ["-c", "kill -TERM $$"]))).toMatchObject({
    cmd: "sh -c kill -TERM $$",
    code: null,
    message: expect.stringMatching(/\bsignal SIGTERM\n$/),
    signal: "SIGTERM",
  });
});

test("runFile fails a child that exits 3, with its status and both streams", async () => {
  expect(await outcome(runFile("sh", ["-c", "echo out; echo err >&2; exit 3"]))).toMatchObject({
    cmd: "sh -c echo out; echo err >&2; exit 3",
    code: 3,
    message: expect.stringMatching(/\bexited 3\nerr\n$/),
    signal: null,
    stderr: "err\n",
    stdout: "out\n",
  });
});

test("runFile gives both streams of a child that exits 0, keeping a byte-order mark", async () => {
  expect(await runFile("sh", ["-c", "printf '\\357\\273\\277out'; printf err >&2"])).toEqual({
    stderr: "err",
    stdout: "\uFEFFout",
  });
});

test("runFile runs the child in its directory with its environment, finding the program on its PATH", async () => {
  const directory = makeDirectory();
  const program = join(directory, "standin");
  writeFileSync(program, '#!/bin/sh\nprintf "%s %s" "$PWD" "$RUN_FILE_ROW"\n');
  chmodSync(program, 0o755);
  const env = { PATH: `${directory}:${process.env.PATH ?? ""}`, RUN_FILE_ROW: "seen" };
  expect(await runFile("standin", [], { cwd: directory, env })).toEqual({
    stderr: "",
    stdout: `${directory} seen`,
  });
});

test("runFile refuses a missing program with its system error code", async () => {
  expect(await outcome(runFile(join(makeDirectory(), "missing-program"), []))).toMatchObject({
    code: "ENOENT",
  });
});

test("runFile gives the pid of the child it started", async () => {
  const run = runFile("sh", ["-c", "echo $$"]);
  expect((await run).stdout).toBe(`${run.pid}\n`);
});

test.each(["stdout", "stderr"])(
  "runFile refuses a child that writes past maxBuffer to %s and keeps the first maxBuffer bytes",
  async (stream) => {
    const redirect = stream === "stderr" ? " >&2" : "";
    const error = await outcome(
      runFile("sh", ["-c", `head -c 2000 /dev/zero | tr '\\0' x${redirect}`], { maxBuffer: 1000 })
    );
    expect(error).toMatchObject({ code: "ERR_CHILD_PROCESS_STDIO_MAXBUFFER" });
    expect((error as Record<string, string>)[stream]).toBe("x".repeat(1000));
  }
);

test("runFile rejects at once when it is stopped, while a process its child started holds the output", async () => {
  const directory = makeDirectory();
  const pidFile = join(directory, "pids");
  const stopping = new AbortController();
  const run = outcome(
    runFile("sh", ["-c", `sleep 30 & echo $$ $! > ${pidFile}; wait`], { signal: stopping.signal })
  );
  while (!existsSync(pidFile) || !readFileSync(pidFile, "utf8").endsWith("\n")) await sleep(10);
  const [child, descendant] = readFileSync(pidFile, "utf8").trim().split(" ").map(Number);
  try {
    const since = performance.now();
    stopping.abort();
    expect(await run).toMatchObject({ code: "ABORT_ERR", name: "AbortError" });
    expect(performance.now() - since).toBeLessThan(5_000);
    for (let tries = 0; tries < 200 && isRunning(child); tries++) await sleep(10);
    expect(isRunning(child)).toBe(false);
  } finally {
    if (descendant !== undefined && isRunning(descendant)) process.kill(descendant, "SIGKILL");
  }
});

function isRunning(pid: number | undefined): boolean {
  if (pid === undefined) return false;
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

test("runFile runs under Node, where Playwright loads the harness, through node:child_process", async () => {
  const module = new URL("./run-file.ts", import.meta.url).href;
  const script = `
    const { runFile } = await import(${JSON.stringify(module)});
    const said = (await runFile("sh", ["-c", "echo ok"])).stdout.trim();
    const failed = await runFile("sh", ["-c", "exit 3"]).then(() => "finished", (error) => error.code);
    console.log(JSON.stringify([said, failed]));
  `;
  const node = Bun.spawn(["node", "--input-type=module", "-e", script], {
    cwd: fileURLToPath(new URL(".", import.meta.url)),
    env: { ...process.env },
    stderr: "pipe",
    stdout: "pipe",
  });
  const [out, err, code] = await Promise.all([
    new Response(node.stdout).text(),
    new Response(node.stderr).text(),
    node.exited,
  ]);
  expect({ code, err, out }).toEqual({ code: 0, err: "", out: '["ok",3]\n' });
});
