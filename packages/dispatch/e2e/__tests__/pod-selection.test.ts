import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const pod = fileURLToPath(new URL("../tools/job/pod.sh", import.meta.url));
const scratch = mkdtempSync(join(tmpdir(), "pod-selection-"));
afterAll(() => rmSync(scratch, { force: true, recursive: true }));

// CI places some browser targets in a test-x86_64 or test-arm64 leg, so the targets a replay runs
// are every leg's labels among the suite's, not test-browser's alone.
test("the selected targets are every leg's labels among the universe's", () => {
  const p = "//packages/dispatch";
  const selection = join(scratch, "selection.json");
  writeFileSync(
    selection,
    JSON.stringify({
      legs: {
        "test-arm64": [{ labels: ["//tools/quality:census_test"] }],
        "test-browser": [{ labels: [`${p}:e2e_full_shard_1`] }],
        "test-x86_64": [{ labels: [`${p}:e2e_visual`, "//packages/envoy:go_test"] }],
      },
    })
  );
  const universe = join(scratch, "universe.txt");
  writeFileSync(universe, `${p}:e2e_visual\n${p}:e2e_full_shard_1\n${p}:e2e_full_shard_2\n`);
  const ran = Bun.spawnSync(
    ["bash", "-c", 'source "$1" && selected_labels "$2" "$3"', "bash", pod, selection, universe],
    { stderr: "pipe", stdout: "pipe" }
  );
  expect(ran.stderr.toString()).toBe("");
  expect(ran.stdout.toString()).toBe(`${p}:e2e_full_shard_1\n${p}:e2e_visual\n`);
  expect(ran.exitCode).toBe(0);
});

// A commit that ships dispatch-browser-runtime-inputs.sh runs its own copy; one that predates it
// runs the launcher's copy, the text pod.sh takes as its second argument.
for (const [name, own, ran] of [
  ["the tree's own runtime script runs where the tree has one", true, "own"],
  ["the launcher's copy runs where the tree has no runtime script", false, "launcher"],
] as const) {
  test(name, () => {
    const tree = mkdtempSync(join(scratch, "tree-"));
    const writes = (who: string) => `printf '${who} %s\\n' "$*" > "$2"\n`;
    if (own) {
      mkdirSync(join(tree, ".github/scripts"), { recursive: true });
      writeFileSync(
        join(tree, ".github/scripts/dispatch-browser-runtime-inputs.sh"),
        writes("own")
      );
    }
    const rc = join(scratch, `${ran}.bazelrc`);
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        'source "$1" && cd "$2" && browser_runtime_inputs "$3" "$4"',
        "bash",
        pod,
        tree,
        writes("launcher"),
        rc,
      ],
      { stderr: "pipe", stdout: "pipe" }
    );
    expect(result.stderr.toString()).toBe("");
    expect(result.exitCode).toBe(0);
    expect(readFileSync(rc, "utf8")).toBe(`${ran} --bazelrc ${rc}\n`);
  });
}
