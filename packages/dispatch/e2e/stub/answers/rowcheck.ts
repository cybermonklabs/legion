/** The row check's core (plan D7 (2)) and the relation check (plan D5), which the value test runs
 *  on the real server.
 *
 *  The row check: for each row whose list holds a write entry answered with a 2xx status, in the
 *  row's state on a fresh setup, the value test reads each GET entry of the row twice, sends the
 *  write as its entry states it, and reads each GET entry again. A GET whose counted fields changed
 *  and that the read-back guard (`readback.ts`) does not match for that write fails the run: the
 *  table of writes misses a read the row could make after its write.
 *
 *  The relation check: a state's declared `ancestors`, which a line of the table binds through,
 *  against the `parent` chain the server's answers give.
 *
 *  Pure: the value test hands in what it read. */
import { fieldChanges, type ObservedRead } from "./compare";
import { inventoryById } from "./inventory";
import { createReadbackGuard, type GuardRequest, type ServedAnswer } from "./readback";
import { rowEntryIds, rowKey } from "./rows";
import { type RegisteredState, statesById } from "./states";
import type { HttpInventoryEntry, InventoryEntry, RowSpec, StateRelations } from "./types";
import { WRITES_TABLE, type WritesTable } from "./writes";

/** One check to run: a row, its state, one of its 2xx write entries, and its GET entries. */
export interface RowCheck {
  readonly file: string;
  readonly title: string;
  /** The row's state, made in the check's own fresh setup. */
  readonly state: string;
  readonly write: HttpInventoryEntry;
  /** Each GET entry of the row's list, read twice before the write and once after it. */
  readonly gets: readonly HttpInventoryEntry[];
}

/** The checks a set of row lists asks for: one for each write entry of each list answered with a
 *  2xx status, each with every GET entry of its list. A row whose writes are all refused asks for
 *  none, because a refused write records nothing. Throws on a list that names an entry or a state
 *  the registries do not hold, which the inventory test refuses too. */
export function rowChecks(
  rowList: readonly RowSpec[],
  inventory: ReadonlyMap<string, InventoryEntry> = inventoryById,
  states: ReadonlyMap<string, RegisteredState> = statesById
): RowCheck[] {
  const checks: RowCheck[] = [];
  for (const row of rowList) {
    const key = rowKey(row.file, row.title);
    const writes: HttpInventoryEntry[] = [];
    const gets: HttpInventoryEntry[] = [];
    for (const id of new Set(rowEntryIds(row.entries))) {
      const entry = inventory.get(id);
      if (entry === undefined) {
        throw new Error(`row ${key}: its list names ${id}, which the inventory does not hold`);
      }
      if (entry.kind !== "http") continue;
      const state = states.get(entry.state);
      if (state === undefined) {
        throw new Error(
          `row ${key}: ${id} names state ${entry.state}, which states.ts does not hold`
        );
      }
      const answer = entry.answer(state.fixed);
      if (answer.method === "GET") {
        gets.push(entry);
      } else if (answer.status >= 200 && answer.status < 300) {
        writes.push(entry);
      }
    }
    for (const write of writes) {
      checks.push({ file: row.file, title: row.title, state: row.state, write, gets });
    }
  }
  return checks;
}

/** One GET entry's reads in a check: its URL as sent, the two reads before the write and the one
 *  after it. */
export interface RowCheckRead {
  readonly url: string;
  /** Fields answered anew on each request, which the inventory excludes from the count. */
  readonly varies?: readonly string[];
  readonly before: readonly [ObservedRead, ObservedRead];
  readonly after: ObservedRead;
}

export interface RowCheckInput {
  readonly file: string;
  readonly title: string;
  /** The write as the row's entry states it, sent to the real server: its method, its URL and
   *  its JSON body. */
  readonly write: GuardRequest;
  /** What the real server answered the write with. */
  readonly answer: ServedAnswer;
  /** The relations the row's state declares for the ids it made. */
  readonly relations: StateRelations;
  readonly reads: readonly RowCheckRead[];
  readonly table?: WritesTable;
}

/** What one GET entry did across the write. */
export interface RowCheckReadResult {
  readonly url: string;
  /** The counted fields that changed; none when the write left the read as it was. */
  readonly changed: readonly string[];
  /** The fields that differ between the two reads before the write, which are not counted. */
  readonly volatile: readonly string[];
  /** Whether the guard holds this read for the write, so a row that reads it after the write
   *  fails in the browser. */
  readonly guarded: boolean;
}

export interface RowCheckResult {
  readonly failures: readonly string[];
  readonly reads: readonly RowCheckReadResult[];
}

/** The message D7 (2) fails the run with. */
export function rowCheckFailure(
  file: string,
  title: string,
  write: GuardRequest,
  getUrl: string,
  changed: readonly string[]
): string {
  return `row ${rowKey(file, title)}: ${write.method.toUpperCase()} ${write.url} changes ${getUrl} (fields: ${JSON.stringify(changed)}), which e2e/stub/answers/writes.ts does not name`;
}

/** Judges one check from its reads: a GET whose counted fields changed across the write, and
 *  which the guard, given the write as it was sent and answered and the state's relations, does
 *  not match, fails, naming the row, the write and the read. A GET that did not change passes
 *  whatever the guard says. */
export function judgeRowCheck(input: RowCheckInput): RowCheckResult {
  const guard = createReadbackGuard(input.table ?? WRITES_TABLE);
  guard.answered(input.write, input.answer, input.relations);
  const failures: string[] = [];
  const reads: RowCheckReadResult[] = [];
  for (const read of input.reads) {
    const { changed, volatile } = fieldChanges(read.before, read.after, read.varies);
    const guarded = guard.judge({ method: "GET", url: read.url }).kind === "refuse";
    reads.push({ url: read.url, changed, volatile, guarded });
    if (changed.length > 0 && !guarded) {
      failures.push(rowCheckFailure(input.file, input.title, input.write, read.url, changed));
    }
  }
  return { failures, reads };
}

export interface RelationCheckInput {
  readonly state: string;
  /** The relations the state declares for the ids it made. */
  readonly relations: StateRelations;
  /** Each issue of the state, by key, with the `parent` its `GET /api/v1/issues/{key}` answered
   *  (`null` for a root). */
  readonly parents: ReadonlyMap<string, string | null>;
}

/** The relation check of D5: for each issue of the state, the chain of `parent`s from it up to its
 *  root, against the `ancestors` the state declares for it (none declared is an empty list). Each
 *  difference names the state, the issue and both lists; a declared issue the server's answers do
 *  not hold, a parent whose answer was not read, and a chain that loops each fail too. */
export function checkDeclaredAncestors(input: RelationCheckInput): string[] {
  const failures: string[] = [];
  const declared = input.relations.ancestors ?? {};
  for (const key of Object.keys(declared)) {
    if (!input.parents.has(key)) {
      failures.push(
        `state ${input.state}: it declares ancestors of ${key}, and the server's answers hold no issue ${key}`
      );
    }
  }
  for (const [key, first] of input.parents) {
    const chain: string[] = [];
    let parent = first;
    let broken: string | undefined;
    while (parent !== null) {
      if (chain.includes(parent) || parent === key) {
        broken = `state ${input.state}: the parent chain of ${key} loops at ${parent}`;
        break;
      }
      chain.push(parent);
      const next = input.parents.get(parent);
      if (next === undefined) {
        broken = `state ${input.state}: the parent chain of ${key} reaches ${parent}, whose answer was not read`;
        break;
      }
      parent = next;
    }
    if (broken !== undefined) {
      failures.push(broken);
      continue;
    }
    const expected = declared[key] ?? [];
    if (expected.length !== chain.length || expected.some((held, i) => held !== chain[i])) {
      failures.push(
        `state ${input.state}: ${key} declares the ancestors [${expected.join(", ")}], and the server's parent chain is [${chain.join(", ")}]`
      );
    }
  }
  return failures;
}
