/** bun e2e/witness/compare-controls.ts <head records dir> <merge-base records dir>
 *  Compare each ordinary row's stored tree (block IDs masked) and each surface's Markdown bytes:
 *  every row of line 6, the single-writer controls and the ordinary cases such as the API's move
 *  of a paragraph a page types into (`K-api-move-paragraph`), and the deliberate deletes beside a
 *  page that types elsewhere (`deliberateDeletes`), whose result is main's.
 *  Retype controls also compare head's kept IDs, unmasked, with head's own seed IDs: main
 *  deliberately used fresh IDs and each run's seed IDs are random.
 *  A row whose merge-base record is classed `not producible`, a control of a case whose step main's
 *  schema cannot produce, ran no step there and stored no document, so it is listed as not compared.
 *  Exits 0 where every ordinary row it compares is the same on both sides, 1 where one differs, is
 *  missing from a side or recorded an error, 2 on a usage error, and 3 where it compares no
 *  ordinary row, as neither directory holds one or main produces none of them:
 *  scripts/e2e/structural-witness-job.sh reads 3 as the comparison a run whose --grep selects no
 *  control cannot make. */
import { readFileSync } from "node:fs";

import { keptRetypeIdFailures, maskBlockIds } from "./control-ids";
import { deliberateDeletes } from "./expectations";
import type { WitnessRecord } from "./record";
import { recordFiles } from "./report";

/** A row's result: the same on both sides, its first difference, or why it is not compared. */
export type ControlResult =
  | { readonly kind: "same" }
  | { readonly kind: "different"; readonly difference: string }
  | { readonly kind: "not compared"; readonly why: string };

export interface ControlComparison {
  readonly control: string;
  readonly result: ControlResult;
}

/** The first different byte/field, with its path. Object key order is not document content. */
function firstDifference(a: unknown, b: unknown, path: string): string | null {
  if (Object.is(a, b)) return null;
  if (Array.isArray(a) && Array.isArray(b)) {
    if (a.length !== b.length) return `${path}.length: ${a.length} != ${b.length}`;
    for (let index = 0; index < a.length; index += 1) {
      const different = firstDifference(a[index], b[index], `${path}[${index}]`);
      if (different !== null) return different;
    }
    return null;
  }
  if (typeof a === "object" && a !== null && typeof b === "object" && b !== null) {
    const left = a as Record<string, unknown>;
    const right = b as Record<string, unknown>;
    for (const key of [...new Set([...Object.keys(left), ...Object.keys(right)])].sort()) {
      if (!Object.hasOwn(left, key) || !Object.hasOwn(right, key)) return `${path}.${key}: missing`;
      const different = firstDifference(left[key], right[key], `${path}.${key}`);
      if (different !== null) return different;
    }
    return null;
  }
  if (typeof a === "string" && typeof b === "string") {
    const left = Buffer.from(a);
    const right = Buffer.from(b);
    let byte = 0;
    while (byte < left.length && byte < right.length && left[byte] === right[byte]) byte += 1;
    return `${path}: byte ${byte}: ${JSON.stringify(a)} != ${JSON.stringify(b)}`;
  }
  return `${path}: ${JSON.stringify(a)} != ${JSON.stringify(b)}`;
}

/** Key each ordinary row by its case, order and topology. A rerun's latest record wins;
 *  Playwright's attachment copies are already excluded by recordFiles. */
function controls(records: readonly WitnessRecord[]): Map<string, WitnessRecord> {
  const held = new Map<string, WitnessRecord>();
  for (const record of records) {
    const ordinary = record.case.line === 6 || deliberateDeletes[record.case.id] === true;
    if (!ordinary || record.rollback !== undefined) continue;
    const key =
      `${record.case.id} ${record.order.id} ${record.topology.processes} process(es)` +
      ` @${record.topology.name ?? "default"}`;
    const previous = held.get(key);
    if (previous === undefined || previous.startedAt < record.startedAt) held.set(key, record);
  }
  return held;
}

/** One line's result for every control present on either side, missing controls included. */
export function compareControls(
  head: readonly WitnessRecord[],
  base: readonly WitnessRecord[]
): ControlComparison[] {
  const left = controls(head);
  const right = controls(base);
  const keys = [...new Set([...left.keys(), ...right.keys()])].sort();
  return keys.map((control): ControlComparison => {
    const a = left.get(control);
    const b = right.get(control);
    let difference: string | null = null;
    if (a === undefined || b === undefined) {
      difference = `missing from ${a === undefined ? "head" : "merge-base"}`;
    } else if (a.errors.length > 0 || b.errors.length > 0) {
      difference = `record errors: head ${a.errors.join("; ")}; merge-base ${b.errors.join("; ")}`;
    } else if (b.expectation?.class === "not producible") {
      return { control, result: { kind: "not compared", why: "main cannot produce its step" } };
    } else if (a.stored.final === null || b.stored.final === null) {
      difference = "stored.final: missing";
    } else {
      difference = keptRetypeIdFailures(a)[0] ?? null;
      difference ??= firstDifference(
        maskBlockIds(a.stored.final.tree),
        maskBlockIds(b.stored.final.tree),
        "stored.final.tree"
      );
      for (const target of [...new Set([...Object.keys(a.markdown), ...Object.keys(b.markdown)])]) {
        for (const surface of ["live", "newest"] as const) {
          const process = target as "a" | "b";
          const before = a.markdown[process]?.[surface]?.markdown;
          const after = b.markdown[process]?.[surface]?.markdown;
          difference ??=
            before === undefined || after === undefined
              ? `markdown.${target}.${surface}: missing`
              : firstDifference(before, after, `markdown.${target}.${surface}`);
        }
      }
      if (Object.keys(a.markdown).length === 0) difference ??= "markdown: no surface recorded";
    }
    return {
      control,
      result: difference === null ? { kind: "same" } : { kind: "different", difference },
    };
  });
}

if (import.meta.main) {
  const [head, base, ...extra] = process.argv.slice(2);
  if (head === undefined || base === undefined || extra.length > 0) {
    console.error(
      "usage: bun e2e/witness/compare-controls.ts <head records dir> <merge-base records dir>"
    );
    process.exit(2);
  }
  const read = (directory: string) =>
    recordFiles(directory)
      .map((path) => JSON.parse(readFileSync(path, "utf8")) as WitnessRecord)
      .filter((record) => record.witness === 1);
  const compared = compareControls(read(head), read(base));
  for (const { control, result } of compared) {
    if (result.kind === "same") console.log(`${control}: same`);
    else if (result.kind === "different") console.log(`${control}: ${result.difference}`);
    else console.log(`${control}: not compared, ${result.why}`);
  }
  if (compared.length === 0) {
    console.error("no control in either records directory");
    process.exit(3);
  }
  if (compared.every(({ result }) => result.kind === "not compared")) {
    console.error("no control in either records directory that main can produce");
    process.exit(3);
  }
  process.exit(compared.some(({ result }) => result.kind === "different") ? 1 : 0);
}
