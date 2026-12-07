/** The CLI that shard-owed.sh runs as //packages/dispatch:e2e_leg_rows: it names every row-list
 * fault, refuses an absent or unreadable list, and prints the count only for a complete set. */
import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const tool = fileURLToPath(new URL("../tools/leg-rows.ts", import.meta.url));
const scratch = temporaryDirectories("leg-rows-cli");
const row = (name: string) => JSON.stringify(["chromium", `${name}.spec.ts`, name]);
const selection = ["A", "B", "C"].map(row);

function lists() {
  const dir = scratch();
  for (const [leg, ran] of [
    ["shard-1", [selection[0], selection[2]]],
    ["shard-2", [selection[1]]],
  ] as const) {
    writeFileSync(join(dir, `${leg}.selection.jsonl`), `${selection.join("\n")}\n`);
    writeFileSync(join(dir, `${leg}.ran.jsonl`), `${ran.join("\n")}\n`);
  }
  return dir;
}

async function compare(dir: string) {
  const summary = join(dir, "summary.md");
  const result = await runBounded({
    argv: [process.execPath, tool, dir, "shard-1", "shard-2"],
    env: { GITHUB_STEP_SUMMARY: summary },
    bound: "short",
    from: import.meta.url,
  });
  expect(result.stderr).toBe("");
  const text = readFileSync(summary, "utf8");
  expect(text).toBe(result.stdout.replace(/^::[^:]*::/gm, "").replaceAll("\n", "\n\n"));
  return result;
}

test(
  "a complete set prints the notice and its count, also in the step summary",
  async () => {
    const result = await compare(lists());
    expect(result.code).toBe(0);
    expect(result.stdout).toBe(
      "::notice title=dispatch-browser leg rows::the 2 shard legs read one selection of 3 rows " +
        "and ran each of them on exactly one leg\n"
    );
  },
  rowLimit("short")
);

const faults = [
  {
    name: "P2's equal-count plant names A on two targets and B on none",
    ran: [row("A")],
    messages: [
      "1 rows of the selection ran on no leg: [chromium] › B.spec.ts › B",
      "1 rows ran on more than one leg: [chromium] › A.spec.ts › A (on shard-1, shard-2)",
    ],
  },
  {
    name: "a row one leg ran twice is named with that leg",
    ran: [row("B"), row("B")],
    messages: ["1 rows ran more than once on one leg: [chromium] › B.spec.ts › B (on shard-2)"],
  },
  {
    name: "the planted reporter's missing last file is named",
    ran: [] as string[],
    messages: ["1 rows of the selection ran on no leg: [chromium] › B.spec.ts › B"],
  },
  {
    name: "a row outside the selection is named",
    ran: [row("B"), row("outside")],
    messages: [
      "1 rows ran that the selection does not hold: [chromium] › outside.spec.ts › outside",
    ],
  },
];
for (const fault of faults) {
  test(
    fault.name,
    async () => {
      const dir = lists();
      writeFileSync(join(dir, "shard-2.ran.jsonl"), fault.ran.join("\n"));
      const result = await compare(dir);
      expect(result.code).toBe(1);
      for (const message of fault.messages) {
        expect(result.stdout).toContain(`::error title=dispatch-browser leg rows::${message}`);
      }
      expect(result.stdout).not.toContain("::notice");
    },
    rowLimit("short")
  );
}

test(
  "two targets' different selections name their differing rows",
  async () => {
    const dir = lists();
    writeFileSync(join(dir, "shard-2.selection.jsonl"), [row("A"), row("B"), row("D")].join("\n"));
    const result = await compare(dir);
    expect(result.code).toBe(1);
    expect(result.stdout).toContain("shard-2 read a selection of 3 rows and shard-1 one of 3");
    expect(result.stdout).toContain("only shard-2's holds [chromium] › D.spec.ts › D");
    expect(result.stdout).toContain("only shard-1's holds [chromium] › C.spec.ts › C");
  },
  rowLimit("short")
);

test(
  "a fault's %, CR and LF are escaped in its ::error line, and the step summary keeps them as they are",
  async () => {
    const dir = lists();
    const odd = JSON.stringify(["chromium", "odd.spec.ts", "100% done\r\nnext line"]);
    writeFileSync(join(dir, "shard-2.ran.jsonl"), `${selection[1]}\n${odd}\n`);
    const summary = join(dir, "summary.md");
    const result = await runBounded({
      argv: [process.execPath, tool, dir, "shard-1", "shard-2"],
      env: { GITHUB_STEP_SUMMARY: summary },
      bound: "short",
      from: import.meta.url,
    });
    expect(result.code).toBe(1);
    expect(result.stderr).toBe("");
    const fault = "1 rows ran that the selection does not hold: [chromium] › odd.spec.ts › ";
    expect(result.stdout).toBe(
      `::error title=dispatch-browser leg rows::${fault}100%25 done%0D%0Anext line\n`
    );
    expect(readFileSync(summary, "utf8")).toBe(`${fault}100% done\r\nnext line\n\n`);
  },
  rowLimit("short")
);

for (const kind of ["absent", "directory"] as const) {
  test(
    `a ${kind} row list is named instead of comparing a subset`,
    async () => {
      const dir = lists();
      const path = join(dir, "shard-2.ran.jsonl");
      rmSync(path);
      if (kind === "directory") mkdirSync(path);
      const result = await compare(dir);
      expect(result.code).toBe(1);
      expect(result.stdout).toContain(path);
      expect(result.stdout).toContain(
        kind === "absent" ? "shard-2 wrote no row list" : "shard-2 could not read row list"
      );
      expect(result.stdout).not.toContain("ran on no leg");
    },
    rowLimit("short")
  );
}

test(
  "missing arguments print usage and exit 2",
  async () => {
    const result = await runBounded({
      argv: [process.execPath, tool],
      env: { GITHUB_STEP_SUMMARY: "" },
      bound: "short",
      from: import.meta.url,
    });
    expect(result.code).toBe(2);
    expect(result.stderr).toContain("usage: bun packages/dispatch/e2e/tools/leg-rows.ts");
  },
  rowLimit("short")
);
