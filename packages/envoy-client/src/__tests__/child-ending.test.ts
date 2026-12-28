import { describe, expect, test } from "bun:test";
import { endedAs } from "@legion/test-fixtures/child-ending";

async function endingOf(script: string): Promise<string | undefined> {
  const child = Bun.spawn(["sh", "-c", script], { stdio: ["ignore", "ignore", "ignore"] });
  await child.exited;
  return endedAs(child);
}

// Bun 1.4.4 reports a real-time signal by its number, which alone would read as an exit status.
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
    expect(endedAs(child)).toBeUndefined();
    child.stdin.end();
    await child.exited;
    expect(endedAs(child)).toBe("0");
  },
  20_000
);
