import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

const processExit = fileURLToPath(new URL("./process-exit.ts", import.meta.url));
const playwrightConfig = fileURLToPath(new URL("./playwright.config.ts", import.meta.url));

const exitWhileBackgroundWorkRuns = `
  import { pbkdf2 } from "node:crypto";
  await import(process.argv[1]);
  process.on("exit", (code) => console.log("the exit event has code " + code));
  pbkdf2("password", "salt", 2 ** 31 - 1, 64, "sha512", () => {});
  setTimeout(() => {
    process.on("exit", () => console.log("a later listener ran"));
    process.exit(Number(process.argv[2]));
  }, 100);
`;

test.each([0, 1, 130])(
  "process.exit(%i) ends the process after its exit listeners, also while a background thread of Node still works",
  async (code) => {
    const child = Bun.spawn(
      ["node", "--input-type=module", "-e", exitWhileBackgroundWorkRuns, processExit, String(code)],
      { stdout: "pipe", stderr: "inherit", timeout: 10_000, killSignal: "SIGKILL" }
    );
    const [exitCode, output] = await Promise.all([child.exited, new Response(child.stdout).text()]);
    expect(child.signalCode).toBeNull();
    expect(exitCode).toBe(code);
    expect(output).toBe(`the exit event has code ${code}\na later listener ran\n`);
  },
  15_000
);

const endlessBackgroundWork = `data:text/javascript,
  import { pbkdf2 } from "node:crypto";
  pbkdf2("password", "salt", 2 ** 31 - 1, 64, "sha512", () => {});
`;

test("a run of the shared Playwright config ends while a background thread of Node still works", async () => {
  const child = Bun.spawn(
    [
      "node",
      `--import=${encodeURI(endlessBackgroundWork)}`,
      Bun.resolveSync("@playwright/test/cli", import.meta.dir),
      "test",
      `--config=${playwrightConfig}`,
      "--reporter=line",
      "--list",
      "no-such-file",
    ],
    { stdout: "pipe", stderr: "pipe", timeout: 20_000, killSignal: "SIGKILL" }
  );
  const [exitCode, output] = await Promise.all([child.exited, new Response(child.stderr).text()]);
  expect(child.signalCode).toBeNull();
  expect(output).toContain("No tests found");
  expect(exitCode).toBe(1);
}, 25_000);
