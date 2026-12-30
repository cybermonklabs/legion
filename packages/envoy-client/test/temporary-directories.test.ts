import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("temporary-directories-behavior", {
  root: bunModuleRoot(),
});
const fixture = join(import.meta.dir, "../../test-fixtures/src/temporary-directories.ts");
const clock = join(import.meta.dir, "../../test-fixtures/src/row-clock.ts");
const removal = join(import.meta.dir, "../../test-fixtures/src/remove-trees.ts");

async function runFixture(work: string, source: string) {
  const file = join(work, "cleanup.test.ts");
  writeFileSync(file, source);
  const tmp = join(work, "tmp");
  mkdirSync(tmp);
  return await spawnWithinAsync(
    { part: "the temporary-directory fixture's child test", boundMs: Number.POSITIVE_INFINITY },
    [process.execPath, "test", "--timeout", "45000", file],
    { cwd: work, env: { ...process.env, ...bunCacheOff, TMPDIR: tmp } }
  );
}

test("unbounded hooks await read-only tree removal without a child or changes through links", async () => {
  const work = scratch();
  const result = await runFixture(
    work,
    `import { afterAll, beforeAll, describe, expect, type Mock, spyOn, test } from "bun:test";
import { chmodSync, existsSync, linkSync, mkdirSync, readFileSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories, temporaryDirectory } from ${JSON.stringify(fixture)};

const outside = temporaryDirectory("outside");
const make = temporaryDirectories("read-only");
let tree = "";
let sibling = "";
let scoped = "";
let children: Mock<typeof Bun.spawn>;
beforeAll(() => { children = spyOn(Bun, "spawn"); });
afterAll(() => { children.mockRestore(); });

test("makes read-only trees linked to an external sentinel", () => {
  const sealed = join(outside, "sealed");
  mkdirSync(sealed);
  const sentinel = join(sealed, "sentinel.txt");
  writeFileSync(sentinel, "unchanged", { mode: 0o444 });
  tree = make("linked");
  sibling = make("sibling");
  const inner = join(tree, "cache", "download");
  mkdirSync(inner, { recursive: true });
  linkSync(sentinel, join(inner, "hard-link"));
  symlinkSync(outside, join(inner, "symbolic-link"));
  expect(statSync(sentinel).nlink).toBe(2);
  for (const directory of [inner, join(tree, "cache"), tree, sibling, sealed]) chmodSync(directory, 0o555);
});

test("finds both roots gone and the external content and modes unchanged", () => {
  expect(tree).not.toBe("");
  expect(sibling).not.toBe("");
  expect(existsSync(tree)).toBe(false);
  expect(existsSync(sibling)).toBe(false);
  const sealed = join(outside, "sealed");
  const sentinel = join(sealed, "sentinel.txt");
  expect(readFileSync(sentinel, "utf8")).toBe("unchanged");
  expect(statSync(sentinel).mode & 0o777).toBe(0o444);
  expect(statSync(sentinel).nlink).toBe(1);
  expect(statSync(sealed).mode & 0o777).toBe(0o555);
  expect(children.mock.calls.filter(([command]) => Array.isArray(command) && command.includes(${JSON.stringify(removal)}))).toHaveLength(0);
});

describe("a scope-owned directory", () => {
  const directory = temporaryDirectory("scope-owned");
  test("writes into the directory", () => {
    scoped = directory;
    writeFileSync(join(directory, "owned.txt"), "owned");
  });
});

test("finds the scope-owned directory gone after its awaited hook", () => {
  expect(scoped).not.toBe("");
  expect(existsSync(scoped)).toBe(false);
  expect(children.mock.calls.filter(([command]) => Array.isArray(command) && command.includes(${JSON.stringify(removal)}))).toHaveLength(0);
});
`
  );
  expect(result.exitCode, result.stderr).toBe(0);
  expect(readdirSync(join(work, "tmp"))).toEqual([]);
});

test("in-process removal attempts every root and reports failures in reverse root order", async () => {
  const work = scratch();
  const first = join(work, "first");
  const middle = join(work, "middle");
  const last = join(work, "last");
  const result = await runFixture(
    work,
    `import { expect, test } from "bun:test";
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { removeTrees } from ${JSON.stringify(removal)};

test("attempts valid roots on both sides of two invalid paths", async () => {
  const roots = ${JSON.stringify([first, middle, last])};
  for (const directory of roots) {
    mkdirSync(directory);
    writeFileSync(join(directory, "entry"), "remove me");
  }
  const error = await removeTrees([roots[0], "invalid\\0one", roots[1], "invalid\\0two", roots[2]]).then(
    () => undefined,
    (failure: unknown) => failure
  );
  expect(error).toBeInstanceOf(Error);
  const message = (error as Error).message;
  expect(message).toStartWith("temporary directories left behind:\\n  invalid\\0two:");
  expect(message).toContain("\\n  invalid\\0one:");
  expect(roots.map((directory) => existsSync(directory))).toEqual([false, false, false]);
});
`
  );
  expect(result.exitCode, result.stderr).toBe(0);
});

test("a finite file clock keeps the removal child and kills it at the hook deadline", async () => {
  const work = scratch();
  const signal = join(work, "signal.txt");
  const requested = join(work, "requested.json");
  const result = await runFixture(
    work,
    `import { afterAll, beforeAll, type Mock, setDefaultTimeout, spyOn, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { fileLimit } from ${JSON.stringify(clock)};
import { temporaryDirectories } from ${JSON.stringify(fixture)};

setDefaultTimeout(fileLimit(10_000));
const make = temporaryDirectories("bounded");
const spawn = Bun.spawn;
let children: Mock<typeof Bun.spawn>;
beforeAll(() => {
  children = spyOn(Bun, "spawn").mockImplementation(((command, options) => {
    if (!Array.isArray(command) || command[1] !== ${JSON.stringify(removal)}) return spawn(command, options);
    writeFileSync(${JSON.stringify(requested)}, JSON.stringify(command));
    const child = spawn([process.execPath, "-e", 'Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => new Response("held") }); process.stderr.write("held cleanup child\\\\n");'], options);
    void child.exited.then(() => { writeFileSync(${JSON.stringify(signal)}, String(child.signalCode)); });
    return child;
  }) as typeof Bun.spawn);
});
afterAll(() => { children.mockRestore(); });

test("makes a directory whose removal stays held", () => { make(); });
`
  );
  expect(result.exitCode).not.toBe(0);
  expect(result.stderr).toContain("the removal of ");
  expect(result.stderr).toMatch(
    /did not end within the \d+ ms the file's limit of 10000 ms left it/
  );
  expect(result.stderr).toContain("held cleanup child");
  expect(result.stderr).not.toContain("hook timed out");
  const command = await Bun.file(requested).json();
  expect(command.slice(0, 2)).toEqual([process.execPath, removal]);
  expect(command).toHaveLength(3);
  expect(command[2]).toStartWith(join(work, "tmp", "bounded-"));
  expect(await Bun.file(signal).text()).toBe("SIGKILL");
});
