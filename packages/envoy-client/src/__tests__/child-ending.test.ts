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

async function startWithStandInDocker(bin: string, script: string, deadlineMs: number) {
  writeFileSync(join(bin, "docker"), `#!/bin/sh\n${script}\n`, { mode: 0o755 });
  const module = join(import.meta.dir, "..", "..", "test", "nats-server.ts");
  const run = `import { natsServer } from ${JSON.stringify(module)};
const began = performance.now();
try {
  await natsServer(${JSON.stringify(bin)}).start(began + ${deadlineMs});
  console.log("started");
} catch (error) {
  console.log(String(error));
}
console.log(\`took \${Math.round(performance.now() - began)} ms\`);`;
  const { TESTNATS_SERVER_2_10_29: _native, ...inherited } = process.env;
  const child = Bun.spawn([process.execPath, "-e", run], {
    env: { ...inherited, PATH: `${bin}:${process.env.PATH}` },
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
    expect(exitOf("natsd", child, "/nonexistent/natsd.log", 1)).toBe(
      "natsd exited (signal 36): (no log)"
    );
  });

  test("the Envoy stack's readiness wait says that the signal ended a part", async () => {
    const child = await endedChild("kill -36 $$");
    const ready = async () => false;
    await expect(
      untilServing("natsd", child, "/nonexistent/natsd.log", undefined, ready)
    ).rejects.toThrow("natsd exited (signal 36): (no log)");
  });

  test.each([
    ["a numbered signal", "kill -36 $$", 15_000, "was killed by signal 36"],
    ["its deadline", "exec sleep 60", 500, "had not returned when the start's time ran out"],
    [
      "a kill from outside while a child holds its output open",
      "sleep 3 & kill -KILL $$",
      2_000,
      "was killed by signal SIGKILL",
    ],
  ])(
    "the NATS test server's docker reader tells %s apart",
    async (_ending, script, deadlineMs, expected) => {
      const { exitCode, stdout, stderr } = await startWithStandInDocker(
        makeDirectory(),
        script,
        deadlineMs
      );
      expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" });
      expect(stdout).toContain("docker create");
      expect(stdout).toContain(expected);
    }
  );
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
    "docker create ",
  ],
  [
    "after docker has exited",
    (descendants: string) =>
      `case "$1" in create) sleep 20 & echo $! >> ${descendants}; exit 0 ;; *) exec sleep 60 ;; esac`,
    "docker cp ",
  ],
])(
  "the NATS test server's docker reader returns at its deadline when a child of docker holds its output open %s",
  async (_when, script, call) => {
    const bin = makeDirectory();
    const descendants = join(bin, "descendant");
    try {
      const { exitCode, stdout, stderr } = await startWithStandInDocker(
        bin,
        script(JSON.stringify(descendants)),
        2_000
      );
      expect({ exitCode, stderr }).toEqual({ exitCode: 0, stderr: "" });
      expect(existsSync(descendants)).toBe(true);
      expect(stdout).toContain(call);
      expect(stdout).toContain("had not returned when the start's time ran out");
      expect(stdout).toMatch(/took \d+ ms/);
      expect(Number(/took (\d+) ms/.exec(stdout)?.[1])).toBeLessThan(10_000);
    } finally {
      killListed(descendants);
    }
  }
);
