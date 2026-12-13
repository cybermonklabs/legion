import { expect, test } from "bun:test";
import { readFileSync, realpathSync } from "node:fs";
import { join } from "node:path";

test("wrapped Bun contract", () => {
  expect(process.env.FIXTURE_ORIGINAL).toBe("original environment value");
  expect(process.env.FIXTURE_INHERITED).toBe("inherited environment value");
  expect(process.env.TEST_TARGET!.replace(/^@+/, "")).toBe(process.env.FIXTURE_PUBLIC_LABEL);
  expect(readFileSync(join(process.env.FIXTURE_DATA_DIRECTORY!, "message.txt"), "utf8")).toBe("declared fixture data\n");
  expect(readFileSync(join(process.env.FIXTURE_DATA_DIRECTORY!, "before.txt"), "utf8")).toBe("before-ran\n");
  expect(process.env.PATH!.split(":")).toContain(process.env.FIXTURE_POISON_DIR!);

  const args = readFileSync("/proc/self/cmdline", "utf8").split("\0").filter(Boolean);
  for (const arg of ["test", "./contract.test.ts", "--test-name-pattern", "^wrapped Bun contract$", "--timeout=10000", "--reporter=junit"]) {
    expect(args.filter((word) => word === arg).length).toBe(1);
  }
  expect(args.filter((word) => word.startsWith("--reporter-outfile=")).length).toBe(1);
  expect(args).toContain(`--reporter-outfile=${process.env.XML_OUTPUT_FILE}`);

  const toolSet = process.env.FIXTURE_TOOL_SET!.split(" ");
  for (const [name, variable, flags, prefix] of [
    ["go", "FIXTURE_GO", ["version"], "go version go"],
    ["bun", "FIXTURE_BUN", ["--version"], ""],
    ["psql", "FIXTURE_PSQL", ["--version"], "psql (PostgreSQL) 18"],
  ] as const) {
    if (!toolSet.includes(name)) continue;
    const selected = Bun.which(name);
    expect(selected).not.toBeNull();
    const declared = join(process.env.TEST_SRCDIR!, process.env[variable]!);
    expect(realpathSync(selected!)).toBe(realpathSync(declared));
    const result = Bun.spawnSync([name, ...flags]);
    expect(result.exitCode).toBe(0);
    const version = result.stdout.toString().trim();
    expect(version.length).toBeGreaterThan(0);
    expect(version.startsWith(prefix)).toBe(true);
    console.log(`declared ${name} selected=${selected} version=${version}`);
  }
  if (toolSet.includes("go")) {
    const go = realpathSync(join(process.env.TEST_SRCDIR!, process.env.FIXTURE_GO!));
    expect(process.env.GOROOT).toBe(go.slice(0, -"/bin/go".length));
  }
  console.log(`WRAPPER_FIXTURE_BUN_OK label=${process.env.TEST_TARGET}`);
});
