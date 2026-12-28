import { describe, expect, test } from "bun:test";
import { endedAs } from "@legion/test-fixtures/child-ending";
import { exitOf, untilServing } from "../../test/envoy-stack";

async function endedChild(script: string) {
  const child = Bun.spawn(["sh", "-c", script], { stdio: ["ignore", "ignore", "ignore"] });
  await child.exited;
  return child;
}

async function endingOf(script: string): Promise<string | undefined> {
  return endedAs(await endedChild(script));
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  test.each([
    ["kill -36 $$", "signal 36"],
    ["kill -64 $$", "signal 64"],
  ])(
    "a child that `%s` ends is said to have ended by %s",
    async (script, ending) => {
      expect(await endingOf(script)).toBe(ending);
    },
    20_000
  );

  test(
    "the Envoy stack's exit check says that the signal ended a part",
    async () => {
      const child = await endedChild("kill -36 $$");
      expect(exitOf("natsd", child, "/nonexistent/natsd.log", 1)).toBe(
        "natsd exited (signal 36): (no log)"
      );
    },
    20_000
  );

  test(
    "the Envoy stack's readiness wait says that the signal ended a part",
    async () => {
      const child = await endedChild("kill -36 $$");
      const ready = async () => false;
      await expect(
        untilServing("natsd", child, "/nonexistent/natsd.log", undefined, ready)
      ).rejects.toThrow("natsd exited (signal 36): (no log)");
    },
    20_000
  );
});

test.each([
  ["kill -TERM $$", "signal SIGTERM"],
  ["exit 3", "3"],
  ["exit 0", "0"],
])(
  "a child that `%s` ends is said to have ended by %s",
  async (script, ending) => {
    expect(await endingOf(script)).toBe(ending);
  },
  20_000
);

test(
  "a child that still runs has not ended",
  async () => {
    const child = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore", stderr: "ignore" });
    try {
      expect(endedAs(child)).toBeUndefined();
    } finally {
      child.stdin.end();
    }
    await child.exited;
    expect(endedAs(child)).toBe("0");
  },
  20_000
);
