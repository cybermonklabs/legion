import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { endedAs } from "@legion/test-fixtures/child-ending";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { exitOf, untilServing } from "../../test/envoy-stack";

const makeDirectory = temporaryDirectories("child-ending");

async function endedChild(script: string) {
  const child = Bun.spawn(["sh", "-c", script], { stdio: ["ignore", "ignore", "ignore"] });
  await child.exited;
  return child;
}

async function endingOf(script: string): Promise<string | undefined> {
  return endedAs(await endedChild(script));
}

const START = 'await server.start(deadline);\nconsole.log("started");';

const LOG = 'console.log("log " + JSON.stringify(await server.log(deadline)));';

async function underNatsServer(bin: string, step: string, deadlineMs: number, native?: string) {
  const module = join(import.meta.dir, "..", "..", "test", "nats-server.ts");
  const run = `import { natsServer } from ${JSON.stringify(module)};
const began = performance.now();
const deadline = began + ${deadlineMs};
const server = natsServer(${JSON.stringify(bin)});
try {
  ${step}
} catch (error) {
  console.log(String(error));
}
console.log(\`took \${Math.round(performance.now() - began)} ms\`);`;
  const { TESTNATS_SERVER_2_10_29: _native, ...inherited } = process.env;
  const child = Bun.spawn([process.execPath, "-e", run], {
    env: {
      ...inherited,
      PATH: `${bin}:${process.env.PATH}`,
      ...(native === undefined ? {} : { TESTNATS_SERVER_2_10_29: native }),
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { exitCode: child.exitCode, stdout, stderr };
}

function withStandInDocker(bin: string, script: string, step: string, deadlineMs: number) {
  writeFileSync(join(bin, "docker"), `#!/bin/sh\n${script}\n`, { mode: 0o755 });
  return underNatsServer(bin, step, deadlineMs);
}

function tookMs(stdout: string): number {
  expect(stdout).toMatch(/took \d+ ms/);
  return Number(/took (\d+) ms/.exec(stdout)?.[1]);
}

function killListed(file: string) {
  if (!existsSync(file)) return;
  for (const pid of readFileSync(file, "utf8").split("\n").filter(Boolean)) {
    try {
      process.kill(Number(pid), "SIGKILL");
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
    }
  }
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  test.each([
    ["kill -36 $$", "signal 36"],
    ["kill -64 $$", "signal 64"],
  ])("a child that `%s` ends is said to have ended by %s", async (script, ending) => {
    expect(await endingOf(script)).toBe(ending);
  });

  test("the Envoy stack's exit check says that the signal ended a part", async () => {
    const child = await endedChild("kill -36 $$");
    const failure = exitOf("natsd", child, "/nonexistent/natsd.log", 1);
    expect(failure).toContain("natsd");
    expect(failure).toMatch(/\bsignal 36\b/);
    expect(failure).toContain("(no log)");
  });

  test("the Envoy stack's readiness wait says that the signal ended a part", async () => {
    const child = await endedChild("kill -36 $$");
    const ready = async () => false;
    await expect(
      untilServing("natsd", child, "/nonexistent/natsd.log", undefined, ready)
    ).rejects.toThrow(/\bnatsd\b.*\bsignal 36\b.*\(no log\)/);
  });

  test.each([
    ["a numbered signal", "kill -36 $$", 15_000, /\bsignal 36\b/],
    ["its deadline", "exec sleep 60", 500, /\btime ran out\b/],
    [
      "a kill from outside while a child holds its output open",
      "sleep 3 & kill -KILL $$",
      2_000,
      /\bsignal SIGKILL\b/,
    ],
  ])(
    "the NATS test server's docker reader tells %s apart",
    async (_ending, script, deadlineMs, expected) => {
      const { exitCode, stdout, stderr } = await withStandInDocker(
        makeDirectory(),
        script,
        START,
        deadlineMs
      );
      expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" });
      expect(stdout).toContain("docker create");
      expect(stdout).toMatch(expected);
      expect(stdout.split("\n")).not.toContain("started");
    }
  );

  test("the NATS test server's native start fails at once when a numbered signal ends its server", async () => {
    const bin = makeDirectory();
    const native = join(bin, "nats-server");
    writeFileSync(native, "#!/bin/sh\nkill -36 $$\n", { mode: 0o755 });
    const { exitCode, stdout, stderr } = await underNatsServer(bin, START, 30_000, native);
    expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" });
    expect(stdout).toMatch(/\bsignal 36\b/);
    expect(stdout).toMatch(/\bbefore\b.*\bready\b/);
    expect(stdout.split("\n")).not.toContain("started");
    expect(tookMs(stdout)).toBeLessThan(10_000);
  });
});

test.each([
  ["kill -TERM $$", "signal SIGTERM"],
  ["exit 3", "3"],
  ["exit 0", "0"],
])("a child that `%s` ends is said to have ended by %s", async (script, ending) => {
  expect(await endingOf(script)).toBe(ending);
});

test("a child that still runs has not ended", async () => {
  const child = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore", stderr: "ignore" });
  try {
    expect(endedAs(child)).toBeUndefined();
  } finally {
    child.stdin.end();
  }
  await child.exited;
  expect(endedAs(child)).toBe("0");
});

test.each([
  [
    "while docker still runs",
    (descendants: string) => `sleep 20 & echo $! >> ${descendants}; wait`,
    /\bnot returned\b.*\btime ran out\b/,
  ],
  [
    "after docker has exited",
    (descendants: string) =>
      `case "$1" in create) sleep 20 & echo $! >> ${descendants}; exit 0 ;; *) exec sleep 60 ;; esac`,
    /\bexited 0\b.*\bcomplete output\b.*\btime ran out\b/,
  ],
])(
  "the NATS test server's docker reader fails at its deadline when a child of docker holds its output open %s",
  async (_when, script, expected) => {
    const bin = makeDirectory();
    const descendants = join(bin, "descendant");
    try {
      const { exitCode, stdout, stderr } = await withStandInDocker(
        bin,
        script(JSON.stringify(descendants)),
        START,
        2_000
      );
      expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" });
      expect(existsSync(descendants)).toBe(true);
      expect(stdout).toContain("docker create");
      expect(stdout).toMatch(expected);
      expect(stdout.split("\n")).not.toContain("started");
      expect(tookMs(stdout)).toBeLessThan(10_000);
    } finally {
      killListed(descendants);
    }
  }
);

test("the NATS test server's log read returns the whole log that docker wrote before it exited", async () => {
  const { exitCode, stdout, stderr } = await withStandInDocker(
    makeDirectory(),
    "printf 'first\\nlast\\n' >&2",
    LOG,
    2_000
  );
  expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" });
  expect(stdout).toContain('log "\\nfirst\\nlast"\n');
});

test("the NATS test server's log read fails, and returns no part of the log, when a process that docker started still writes it at the deadline", async () => {
  const bin = makeDirectory();
  const descendants = join(bin, "descendant");
  try {
    const { exitCode, stdout, stderr } = await withStandInDocker(
      bin,
      `printf 'first\\n' >&2; (sleep 20 & echo $! >> ${JSON.stringify(descendants)}; wait; printf 'last\\n' >&2) & echo $! >> ${JSON.stringify(descendants)}; exit 0`,
      LOG,
      2_000
    );
    expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" });
    expect(existsSync(descendants)).toBe(true);
    expect(stdout).toContain("docker logs");
    expect(stdout).toMatch(/\bexited 0\b.*\bcomplete output\b/);
    expect(stdout).toMatch(/\blog read\b.*\btime ran out\b/);
    expect(stdout).not.toMatch(/^log /m);
    expect(tookMs(stdout)).toBeLessThan(10_000);
  } finally {
    killListed(descendants);
  }
});
