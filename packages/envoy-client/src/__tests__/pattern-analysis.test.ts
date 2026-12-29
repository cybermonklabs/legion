import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("pattern-analysis");
const analysis = fileURLToPath(new URL("../../test/pattern-analysis.ts", import.meta.url));

async function rewriteFailure(ending: string): Promise<string> {
  const directory = makeDirectory();
  const script = join(directory, "rewrite.ts");
  writeFileSync(
    script,
    `import { rewritePatternRecord } from ${JSON.stringify(analysis)};
const ending = process.env.PATTERN_ENDING ?? "";
if (process.argv[2] === "ends") {
  if (ending === "3") process.exit(3);
  process.kill(process.pid, /^[0-9]+$/.test(ending) ? Number(ending) : ending);
}
await rewritePatternRecord(${JSON.stringify(join(directory, "record.json"))}, { ends: /a/ }, "a row");
`
  );
  const child = Bun.spawn([process.execPath, script], {
    env: { ...process.env, PATTERN_ENDING: ending },
    stderr: "pipe",
    stdin: "ignore",
    stdout: "pipe",
  });
  const [stderr, code] = await Promise.all([new Response(child.stderr).text(), child.exited]);
  expect(code).toBe(1);
  return stderr;
}

test.each([
  ...(process.platform === "linux" ? [["36", "was killed by signal 36"] as const] : []),
  ["SIGTERM", "was killed by signal SIGTERM"],
])("a pattern record's rewrite names the signal %s that ended an analysis", async (ending, how) => {
  expect(await rewriteFailure(ending)).toContain(`the analysis of ends ${how}`);
});

test("a pattern record's rewrite gives the status that an analysis exited with", async () => {
  expect(await rewriteFailure("3")).toContain("the analysis of ends exited with 3");
});
