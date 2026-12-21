import { expect, test } from "bun:test";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { ISSUE_TABS } from "../../web/src/features/refs/page-routes";

// The RUM reader (`e2e/acceptance/page-reads-rum.sh`) end to end against a stand-in `pup` that
// answers `pup rum aggregate` as Datadog does for a group-by: an event that lacks any of the
// group-by's attributes is in no bucket. Read live on 2026-12-17 against the Dispatch RUM
// application, over the 2,793 `dispatch.first-screen` actions of 7 days: `--group-by
// @context.render_source` gave two buckets (1,283 and 1,510); `--group-by
// @context.render_source,@context.no_such_field` gave none. The records are shaped as
// `lib/first-load.ts` writes them: an issue tab's record carries `tab` and no `lanes`, the Board's
// carries `lanes` and no `tab`. (The acceptance review of #10119 wrote this case.)

const script = join(import.meta.dir, "../acceptance/page-reads-rum.sh");

const FAKE_PUP = `#!/usr/bin/env bun
const args = process.argv.slice(2);
const value = (flag) => args[args.indexOf(flag) + 1] ?? "";
const query = value("--query");
const groupBy = value("--group-by").split(",").filter(Boolean);
const compute = value("--compute");
const records = JSON.parse(await Bun.file(process.env.FAKE_RUM_RECORDS).text());
if (!query.includes("dispatch.first-load")) {
  console.log(JSON.stringify({ data: { buckets: [] } }));
  process.exit(0);
}
let matched = records;
if (query.includes("@context.total_bytes:>2000000")) matched = matched.filter((r) => r.total_bytes > 2000000);
if (query.includes("first_screen_missing:true")) matched = matched.filter((r) => r.first_screen_missing);
if (query.includes("first_screen_readable:false")) matched = matched.filter((r) => r.first_screen_readable === false);
const issues = query.match(/@context\\.issue_key:\\(([^)]*)\\)/);
if (issues) {
  const keys = issues[1].split(" OR ");
  matched = matched.filter((r) => r.view === "issue" && keys.includes(r.issue_key));
}
const attribute = (name) => name.replace(/^@context\\./, "");
const groups = new Map();
for (const record of matched) {
  if (!groupBy.every((name) => attribute(name) in record)) continue;
  const by = Object.fromEntries(groupBy.map((name) => [name, String(record[attribute(name)])]));
  const key = JSON.stringify(by);
  groups.set(key, { by, rows: [...(groups.get(key)?.rows ?? []), record] });
}
const rank = (values, p) => {
  const sorted = values.filter((v) => typeof v === "number").sort((a, b) => a - b);
  return sorted.length === 0 ? null : sorted[Math.min(sorted.length - 1, Math.ceil((p / 100) * sorted.length) - 1)];
};
const one = (term, rows) => {
  if (term === "count") return rows.length;
  const m = term.match(/^(median|percentile|max|sum)\\(@context\\.([a-z_]+)(?:,(\\d+))?\\)$/);
  const values = rows.map((r) => r[m[2]]);
  if (m[1] === "median") return rank(values, 50);
  if (m[1] === "percentile") return rank(values, Number(m[3]));
  if (m[1] === "max") return Math.max(...values);
  return values.reduce((s, v) => s + v, 0);
};
const terms = compute.split(/,(?![0-9]+\\))/);
const buckets = [...groups.values()].map(({ by, rows }) => ({
  by,
  computes: Object.fromEntries(terms.map((term, index) => ["c" + index, one(term, rows)])),
}));
console.log(JSON.stringify({ data: { buckets } }));
`;

function record(overrides: Record<string, unknown>) {
  return {
    first_screen_missing: false,
    first_screen_ms: 800,
    first_screen_readable: true,
    json_bytes: 300_000,
    lcp_ms: 700,
    reads: 12,
    refetch_bytes: 0,
    settled_ms: 2_400,
    socket_bytes: 0,
    total_bytes: 300_000,
    trigger: "navigation",
    ...overrides,
  };
}

test("the RUM reader groups issue-tab and Board records as lib/first-load.ts writes them", () => {
  const dir = mkdtempSync(join(tmpdir(), "rum-groups-"));
  try {
    const pup = join(dir, "pup");
    writeFileSync(pup, FAKE_PUP);
    chmodSync(pup, 0o755);
    const records = [
      ...ISSUE_TABS.flatMap((tab) =>
        Array.from({ length: 25 }, () => record({ issue_key: "CORE-1", tab, view: "issue" }))
      ),
      ...[false, true].flatMap((lanes) =>
        Array.from({ length: 25 }, () => record({ lanes, project: "CORE", view: "board" }))
      ),
    ];
    writeFileSync(join(dir, "records.json"), JSON.stringify(records));
    const run = Bun.spawnSync(["bash", script], {
      env: {
        ...process.env,
        FAKE_RUM_RECORDS: join(dir, "records.json"),
        PATH: `${dir}:${process.env.PATH}`,
        DISPATCH_RUM_APPLICATION_ID: "app",
      },
    });
    const output = `${run.stdout.toString()}${run.stderr.toString()}`;
    expect(output).toContain("page-reads-rum view=issue tab=spec views=25");
    expect(output).toContain("page-reads-rum view=board lanes=false views=25");
    expect(output).toContain("page-reads-rum view=board lanes=true views=25");
    expect(output).not.toContain("UNKNOWN");
    expect(run.exitCode).toBe(0);
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
});
