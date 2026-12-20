/** `e2e/tools/browser-cover/`, BrowserSelect's coverage Job, and `e2e/tools/replay/`, the inputs
 *  the browser suite's baseline was replayed from (INFRA-8839). Nothing here reaches a cluster:
 *  `render.sh` prints the Job that `run.sh` would create, and the rows read that Job, and each
 *  recorded input as the program that reads it does (`selection-replay.ts` and `replay.py`). */

import { afterAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { readChanges } from "../tools/selection-replay";
import { rowLimit, runBounded } from "./bounded-subprocess";

/** A path from this file, as an absolute one. */
const at = (path: string) => fileURLToPath(new URL(path, import.meta.url));
const scratch = mkdtempSync(join(tmpdir(), "browser-cover-test-"));
afterAll(() => rmSync(scratch, { force: true, recursive: true }));

describe("render.sh prints the Job of one browser-cover shard", () => {
  const sha = "0123456789abcdef0123456789abcdef01234567";
  /** Each plant, as a path from this file, and the name the pod receives it under. */
  const plants = [
    ["../tools/browser-cover/plant/assemble.py", "assemble.py"],
    ["../tools/browser-cover/plant/closure.ts.plant", "closure.ts"],
    ["../tools/browser-cover/plant/cover-hook.ts.plant", "cover-hook.ts"],
    ["../tools/browser-cover/plant/cover_control.go.plant", "cover_control.go"],
    ["../tools/browser-cover/plant/js-map.ts.plant", "js-map.ts"],
  ] as const;

  test(
    "the template with each value filled, pod.sh as the container's script, and each plant under its own name",
    async () => {
      const ran = await runBounded({
        argv: ["bash", at("../tools/browser-cover/render.sh"), sha, "real", "3", "20", "600"],
        bound: "short",
        env: {
          BS_LABEL_DOMAIN: "example.invalid",
          BS_NAMESPACE: "example-builds",
          BS_STORAGE_CLASS: "example-disk",
          PATH: process.env.PATH ?? "",
        },
        from: import.meta.url,
      });
      expect({ code: ran.code, stderr: ran.stderr }).toEqual({ code: 0, stderr: "" });
      const job = ran.stdout;

      // Every line of the template that holds no value is in the Job, and no value is left.
      const template = readFileSync(at("../tools/browser-cover/job.template.yaml"), "utf8");
      const jobLines = new Set(job.split("\n"));
      const fixedLines = template.split("\n").filter((line) => !line.includes("@"));
      expect(fixedLines.filter((line) => !jobLines.has(line))).toEqual([]);
      expect(job.match(/@[A-Z_]+@/g)).toBeNull();
      for (const filled of [
        `- {name: BS_SHA, value: "${sha}"}`,
        '- {name: BS_STACK, value: "real"}',
        '- {name: BS_SHARD, value: "3"}',
        '- {name: BS_SHARDS, value: "20"}',
        "activeDeadlineSeconds: 600",
        "namespace: example-builds",
        "storageClassName: example-disk",
        "example.invalid/kind: legion-browser-cover",
      ]) {
        expect(job).toContain(filled);
      }

      // The container runs pod.sh whole, each of its lines under the args' block scalar.
      const pod = readFileSync(at("../tools/browser-cover/pod.sh"), "utf8");
      const script = pod
        .replace(/\n$/, "")
        .split("\n")
        .map((line) => (line === "" ? "" : `          ${line}`))
        .join("\n");
      expect(job).toContain(`        - |\n${script}\n        - browser-cover\n`);

      // BS_PLANTS unpacks to each plant, byte for byte, under the name the pod runs it by.
      const encoded = /- \{name: BS_PLANTS, value: "([A-Za-z0-9+/=]+)"\}/.exec(job)?.[1] ?? "";
      expect(encoded).not.toBe("");
      const dir = mkdtempSync(join(scratch, "render-"));
      const archive = join(dir, "plants.tar.gz");
      writeFileSync(archive, Buffer.from(encoded, "base64"));
      const unpacked = join(dir, "plants");
      mkdirSync(unpacked);
      const untar = await runBounded({
        argv: ["tar", "-xzf", archive, "-C", unpacked],
        bound: "short",
        from: import.meta.url,
      });
      expect({ code: untar.code, stderr: untar.stderr }).toEqual({ code: 0, stderr: "" });
      expect(readdirSync(unpacked).sort()).toEqual(plants.map(([, name]) => name).sort());
      for (const [path, name] of plants) {
        const shipped = readFileSync(join(unpacked, name), "utf8");
        expect(shipped, name).toBe(readFileSync(at(path), "utf8"));
      }
    },
    rowLimit("short", "short")
  );
});

describe("the replay's recorded inputs are what their readers take", () => {
  test("changes.json: a day's 47 commits and the last 100 merged pull requests, as selection-replay.ts reads them", () => {
    const changes = readChanges(readFileSync(at("../../../../docs/solutions/browser-replay/changes.json"), "utf8"));
    expect([...new Set(changes.map((change) => change.set))]).toEqual(["today", "last100"]);
    expect(changes.filter((change) => change.set === "today")).toHaveLength(47);
    const merged = changes.filter((change) => change.set === "last100");
    expect(merged).toHaveLength(100);
    expect(merged.filter((change) => change.number === undefined)).toEqual([]);
  });

  test("defects.json: the merge-group change of each defect e2e/planted-faults/defects/ plants, with the rows it failed", () => {
    const defects = JSON.parse(readFileSync(at("../tools/replay/defects.json"), "utf8")) as {
      readonly failing: readonly unknown[];
      readonly files: readonly unknown[];
      readonly number: number;
      readonly sha: string;
    }[];
    const planted = readdirSync(at("../planted-faults/defects/"))
      .map((file) => Number(file.replace(/\.patch$/, "")))
      .sort((a, b) => a - b);
    expect(defects.map((defect) => defect.number).sort((a, b) => a - b)).toEqual(planted);
    for (const defect of defects) {
      expect(defect.sha, `#${defect.number}`).toMatch(/^[0-9a-f]{40}$/);
      expect(defect.failing.length, `#${defect.number}`).toBeGreaterThan(0);
      expect(defect.files.length, `#${defect.number}`).toBeGreaterThan(0);
    }
  });

  test("rows.tsv: each line is a row's project, spec file, title, seconds, status and attempts, the six fields replay.py splits", () => {
    const tsv = readFileSync(at("../tools/replay/rows.tsv"), "utf8");
    const lines = tsv.replace(/\n$/, "").split("\n");
    expect(lines).toHaveLength(4585);
    const malformed = lines.filter((line) => {
      const [project, spec, title, seconds, status, attempts, ...rest] = line.split("\t");
      return (
        rest.length > 0 ||
        !project ||
        !spec?.endsWith(".e2e.ts") ||
        !title ||
        !/^[0-9]+(\.[0-9]+)?$/.test(seconds ?? "") ||
        !/^(passed|skipped|failed|flaky|timedOut|interrupted)$/.test(status ?? "") ||
        !/^[1-9][0-9]*$/.test(attempts ?? "")
      );
    });
    expect(malformed).toEqual([]);
  });
});
