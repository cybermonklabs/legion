/** The steps of `e2e/harness-shape.ts` that need no Postgres: how a stack takes the template
 *  cluster's data directory, the hand-off file the clone reads its template from, and the image
 *  provider's refusal under a shape. Each row works on files under a directory of its own, which
 *  it removes. */
import { afterEach, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { pgBinVariable, pgImageVariable, stackPostgres } from "../harness-postgres";
import { handOffTemplate, stackDataDirectory } from "../harness-shape";
import { shapeVariable } from "../shape-names";

/** The row's own directory, removed after it. */
let directory = "";
const platform = Object.getOwnPropertyDescriptor(process, "platform");
afterEach(() => {
  if (directory !== "") rmSync(directory, { force: true, recursive: true });
  directory = "";
  if (platform !== undefined) Object.defineProperty(process, "platform", platform);
});

/** A template data directory under the row's own: two files, one of them in a subdirectory, as
 *  a cluster's `PG_VERSION` and `base/1/…` are. */
function templateDirectory(): string {
  directory = mkdtempSync(join(tmpdir(), "harness-shape-"));
  const template = join(directory, "template", "pgdata");
  mkdirSync(join(template, "base"), { recursive: true, mode: 0o700 });
  writeFileSync(join(template, "PG_VERSION"), "18\n");
  writeFileSync(join(template, "base", "1"), "a relation's bytes");
  return template;
}

/** The inode of each file of the template's, under `root`. */
function inodes(root: string): readonly number[] {
  return ["PG_VERSION", join("base", "1")].map((file) => statSync(join(root, file)).ino);
}

test("one stack takes the template's data directory by a rename", async () => {
  const template = templateDirectory();
  const before = inodes(template);
  const stack = join(directory, "worker-0", "pgdata");
  mkdirSync(join(directory, "worker-0"));
  await stackDataDirectory(template, stack, 1);
  expect(() => statSync(template), "the template's path after the move").toThrow("ENOENT");
  expect(inodes(stack), "the stack's files are the template's own").toEqual(before);
  expect(readFileSync(join(stack, "base", "1"), "utf8")).toBe("a relation's bytes");
});

test("more stacks each take a copy, and the template stays", async () => {
  const template = templateDirectory();
  const before = inodes(template);
  const stacks = [0, 1].map((index) => {
    mkdirSync(join(directory, `worker-${index}`));
    return join(directory, `worker-${index}`, "pgdata");
  });
  for (const stack of stacks) await stackDataDirectory(template, stack, stacks.length);
  expect(inodes(template), "the template keeps its files").toEqual(before);
  for (const stack of stacks) {
    const copied = inodes(stack);
    expect(
      copied.filter((inode) => before.includes(inode)),
      `${stack} holds copies, none the template's own file`
    ).toEqual([]);
    expect(readFileSync(join(stack, "base", "1"), "utf8")).toBe("a relation's bytes");
    expect(statSync(stack).mode & 0o777, `${stack} keeps the template's 0700`).toBe(0o700);
  }
});

test("the clone takes the template the hand-off file names", () => {
  directory = mkdtempSync(join(tmpdir(), "harness-shape-"));
  const file = join(directory, "shape-ci.template.json");
  writeFileSync(
    file,
    `${JSON.stringify({
      found: false,
      holder_pid: 12345,
      slot_holder_pid: 12345,
      migrated_template: "dispatch_tmpl_0123456789abcdef",
      server: "127.0.0.1:5432",
      template: "dispatch_shape_ci_0123456789abcdef",
    })}\n`
  );
  expect(handOffTemplate(file)).toEqual({
    template: "dispatch_shape_ci_0123456789abcdef",
    holderPid: 12345,
    slotHolderPid: 12345,
  });

  writeFileSync(file, `${JSON.stringify({ found: true, server: "127.0.0.1:5432" })}\n`);
  expect(() => handOffTemplate(file), "a file with no template").toThrow(
    `dispatch-seed's hand-off file ${file} holds no \`template\``
  );
  writeFileSync(file, `${JSON.stringify({ template: 7 })}\n`);
  expect(() => handOffTemplate(file), "a template that is no name").toThrow(
    `dispatch-seed's hand-off file ${file} holds no \`template\``
  );
  writeFileSync(file, "template: dispatch_shape_ci_0123456789abcdef\n");
  expect(() => handOffTemplate(file), "a file that is no JSON").toThrow(
    `dispatch-seed's hand-off file ${file} is no JSON, so it names no \`template\``
  );
  writeFileSync(file, JSON.stringify({ template: "dispatch_shape_ci_0123456789abcdef" }));
  expect(() => handOffTemplate(file)).toThrow("holds no valid `holder_pid`");
  for (const slotHolderPid of [undefined, 0, -1, 1.5, "12345"]) {
    writeFileSync(
      file,
      JSON.stringify({
        template: "dispatch_shape_ci_0123456789abcdef",
        holder_pid: 12345,
        slot_holder_pid: slotHolderPid,
      })
    );
    expect(() => handOffTemplate(file)).toThrow("holds no valid `slot_holder_pid`");
  }

  const fixtures = new URL("./fixtures/shapes-template/", import.meta.url);
  for (const kind of ["made", "found"]) {
    const handoff = handOffTemplate(fileURLToPath(new URL(`${kind}.json`, fixtures)));
    expect(handoff, `${kind}: the real CLI hand-off`).toEqual({
      template: "dispatch_shape_ci_0123456789abcdef",
      holderPid: 12345,
      slotHolderPid: 12345,
    });
    expect(readFileSync(new URL(`${kind}.stdout`, fixtures), "utf8")).toBe(
      `dispatch-seed: holding shape template ${handoff.template} until stdin closes\n`
    );
  }
});

test("the image provider is refused under a shape, naming DISPATCH_E2E_PG_BIN", () => {
  // The image provider is refused on darwin whatever the shape (harness-postgres-darwin.test.ts),
  // so the row reads it as linux chooses it.
  Object.defineProperty(process, "platform", { configurable: true, value: "linux" });
  const image = "example.invalid/postgres@sha256:0";
  const dir = "/nonexistent";
  expect(() =>
    stackPostgres({ dir, env: { [pgImageVariable]: image, [shapeVariable]: "ci" }, run: "shape" })
  ).toThrow(`in ${pgBinVariable}, and unset ${pgImageVariable}`);
  expect(stackPostgres({ dir, env: { [pgImageVariable]: image }, run: "shape" })?.name).toBe(
    `the Postgres image ${image}`
  );
});
