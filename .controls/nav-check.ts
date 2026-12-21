// The navigation gate's stored-record control (W11, c-thread.run.74). Feeds each reply-pair record
// of one stored parity.json to `replyPairDifferences`, once as stored and once with its selected
// page's navigation count set to 1, and prints the navigation lines each gives. It exits 0 when every
// record gives none as stored and `<at>.navigations.selected: 0 -> 1` with the count at 1, and 1
// otherwise, so with .controls/W11-navigation-check-removed.patch applied it exits 1.
// Usage, from packages/dispatch: bun ../../.controls/nav-check.ts <parity.json>
import { readFileSync } from "node:fs";
import { replyPairDifferences } from "../packages/dispatch/e2e/acceptance/inbox-thread-parity-compare.ts";

type Pair = Parameters<typeof replyPairDifferences>[0];
interface StoredRecord {
  readonly key: string;
  readonly replyPair: Pair;
}

const path = process.argv[2];
if (path === undefined) throw new Error("usage: nav-check.ts <parity.json>");
const records: StoredRecord[] = [];
const walk = (node: unknown): void => {
  if (Array.isArray(node)) node.forEach(walk);
  else if (node !== null && typeof node === "object") {
    const record = node as Partial<StoredRecord>;
    if (record.replyPair !== undefined && typeof record.key === "string")
      records.push(record as StoredRecord);
    Object.values(node).forEach(walk);
  }
};
walk(JSON.parse(readFileSync(path, "utf8")));
if (records.length === 0) throw new Error(`${path} holds no reply-pair record`);

const navigationLines = (pair: Pair, at: string) =>
  replyPairDifferences(pair, at).filter((line) => line.includes(".navigations."));
let wrong = 0;
for (const { key, replyPair } of records) {
  const stored = navigationLines(replyPair, key);
  const moved = structuredClone(replyPair);
  if (moved.navigations === undefined) throw new Error(`${key}: no navigation count stored`);
  moved.navigations.selected = 1;
  const flagged = navigationLines(moved, key);
  const ok = stored.length === 0 && flagged.includes(`${key}.navigations.selected: 0 -> 1`);
  if (!ok) wrong += 1;
  console.log(`${ok ? "ok" : "WRONG"} ${key}: as stored ${JSON.stringify(stored)}; selected=1 ${JSON.stringify(flagged)}`);
}
console.log(`NAV-CHECK ${wrong === 0 ? "PASS" : "FAIL"}: ${records.length} records, ${wrong} wrong`);
process.exit(wrong === 0 ? 0 : 1);
