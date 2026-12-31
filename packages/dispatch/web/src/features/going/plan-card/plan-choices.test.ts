import { expect, test } from "bun:test";

import type { FieldEdits, RowEdits } from "./plan-edits";
import { planRow } from "./plan-fixture";
import { placeChoices, setTick, type Ticks } from "./plan-review";
import type { PlanRow } from "./run-api";

type Atom =
  | { readonly kind: "priority"; readonly issue: string; readonly value: number }
  | { readonly kind: "create"; readonly title: string }
  | { readonly kind: "parent"; readonly issue: string; readonly under: string };

const ISSUES = ["DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4", "DEMO-5"];
const TITLES = ["Parser", "Writer", "Test suite", "Docs", "Lexer", "Linter"];

function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

function pick<T>(next: () => number, from: readonly T[]): T {
  const one = from[Math.floor(next() * from.length)];
  if (one === undefined) throw new Error("nothing to pick from");
  return one;
}

function shuffled<T>(next: () => number, items: readonly T[]): T[] {
  const out = [...items];
  for (let at = out.length - 1; at > 0; at -= 1) {
    const other = Math.floor(next() * (at + 1));
    const here = out[at] as T;
    out[at] = out[other] as T;
    out[other] = here;
  }
  return out;
}

function sameChange(left: Atom, right: Atom): boolean {
  return JSON.stringify(left) === JSON.stringify(right);
}

function editedAtom(atom: Atom, edit: FieldEdits | undefined): Atom {
  if (atom.kind === "priority" && edit?.priority !== undefined) {
    return { ...atom, value: Number(edit.priority) };
  }
  if (atom.kind === "create" && edit?.title !== undefined) return { ...atom, title: edit.title };
  return atom;
}

function lands(one: Atom, atom: Atom, edit: FieldEdits | undefined): boolean {
  return sameChange(one, atom) || sameChange(one, editedAtom(atom, edit));
}

function target(atom: Atom): string {
  return atom.kind === "create" ? `create:${atom.title}` : `${atom.kind}:${atom.issue}`;
}

function someAtoms(next: () => number): Atom[] {
  const atoms: Atom[] = [];
  const add = (atom: Atom) => {
    if (!atoms.some((one) => target(one) === target(atom))) atoms.push(atom);
  };
  const count = 1 + Math.floor(next() * 6);
  for (let made = 0; made < count; made += 1) {
    const roll = next();
    if (roll < 0.4)
      add({ issue: pick(next, ISSUES), kind: "priority", value: pick(next, [0, 1, 2, 3]) });
    else add({ kind: "create", title: pick(next, TITLES) });
  }
  const created = atoms.filter((atom) => atom.kind === "create");
  if (created.length > 0 && next() < 0.6) {
    const under = pick(next, created);
    if (under.kind === "create")
      add({ issue: pick(next, ISSUES), kind: "parent", under: under.title });
  }
  return atoms;
}

function rowsOf(atoms: readonly Atom[]): PlanRow[] {
  const numbers = new Map(
    atoms.flatMap((atom, at) => (atom.kind === "create" ? [[atom.title, at] as const] : []))
  );
  return atoms.map((atom, at) => {
    if (atom.kind === "priority") {
      return planRow(at, {
        after: { priority: atom.value },
        arguments: { issue: atom.issue, priority: atom.value },
        issue: atom.issue,
        item: atom.issue,
      });
    }
    if (atom.kind === "create") {
      return planRow(at, {
        after: { title: atom.title },
        arguments: { project: "DEMO", title: atom.title },
        before: null,
        class: "create_plain",
        fields: ["issue"],
        issue: undefined,
        item: "DEMO",
        tool: "dispatch_create_issue",
      });
    }
    const under = numbers.get(atom.under);
    if (under === undefined) throw new Error("a link to a new issue the plan does not file");
    return planRow(at, {
      after: { parent: `$${under}` },
      before: { parent: null },
      fields: ["parent"],
      issue: atom.issue,
      item: atom.issue,
      needs: [under],
    });
  });
}

function reworded(next: () => number, atoms: readonly Atom[]): Atom[] {
  const kept: Atom[] = [];
  for (const atom of atoms) {
    const roll = next();
    if (roll < 0.2) continue;
    if (roll < 0.4 && atom.kind === "priority") {
      kept.push({ ...atom, value: (atom.value + 1 + Math.floor(next() * 3)) % 4 });
    } else if (roll < 0.4 && atom.kind === "create") {
      const title = pick(next, TITLES);
      if (!kept.concat(atoms).some((one) => one.kind === "create" && one.title === title)) {
        kept.push({ kind: "create", title });
      }
    } else kept.push(atom);
  }
  for (const atom of someAtoms(next)) {
    if (!kept.some((one) => target(one) === target(atom))) kept.push(atom);
  }
  return shuffled(
    next,
    kept.filter(
      (atom) =>
        atom.kind !== "parent" ||
        kept.some((one) => one.kind === "create" && one.title === atom.under)
    )
  );
}

interface Case {
  readonly edits: RowEdits;
  readonly next: readonly Atom[];
  readonly old: readonly Atom[];
  readonly ticks: Ticks;
}

function aCase(seed: number): Case {
  const next = random(seed);
  const old = someAtoms(next);
  const oldRows = rowsOf(old);
  let ticks: Ticks = {};
  const edits: Record<number, FieldEdits> = {};
  for (const row of oldRows) {
    if (next() < 0.35) ticks = setTick(oldRows, ticks, row.row, false);
    const atom = old[row.row];
    if (atom?.kind === "create" && next() < 0.35) edits[row.row] = { title: `${seed} edited` };
    if (atom?.kind === "priority" && next() < 0.35) {
      edits[row.row] = { priority: String((atom.value + 1 + Math.floor(next() * 3)) % 4) };
    }
  }
  return { edits, next: reworded(next, old), old, ticks };
}

const CASES = Array.from({ length: 3000 }, (_, at) => aCase(at + 1));

function needsReach(rows: readonly PlanRow[], from: number, to: ReadonlySet<number>): boolean {
  const seen = new Set<number>();
  const queue = [from];
  for (let at = queue.shift(); at !== undefined; at = queue.shift()) {
    if (to.has(at)) return true;
    if (seen.has(at)) continue;
    seen.add(at);
    queue.push(...(rows.find((row) => row.row === at)?.needs ?? []));
  }
  return false;
}

test("the generated cases hold moved unticks and titles, changed values and dropped rows", () => {
  let moved = 0;
  let titled = 0;
  let changed = 0;
  let dropped = 0;
  for (const { edits, next, old, ticks } of CASES) {
    old.forEach((atom, at) => {
      if (ticks[at] !== false && edits[at] === undefined) return;
      const same = next.findIndex((one) => sameChange(one, atom));
      if (same !== -1 && same !== at && ticks[at] === false) moved += 1;
      if (same !== -1 && same !== at && edits[at] !== undefined) titled += 1;
      if (same === -1 && next.some((one) => target(one) === target(atom))) changed += 1;
      if (!next.some((one) => target(one) === target(atom))) dropped += 1;
    });
  }
  expect(Math.min(moved, titled, changed, dropped)).toBeGreaterThan(200);
});

test("an unticked row stays unticked on the same change in the new plan, or the bar names it", () => {
  for (const { edits, next, old, ticks } of CASES) {
    const placed = placeChoices(rowsOf(old), ticks, edits, rowsOf(next));
    old.forEach((atom, at) => {
      if (ticks[at] !== false) return;
      const same = next.findIndex((one) => lands(one, atom, edits[at]));
      const named = placed.missed.some((row) => row.row === at);
      if (same === -1) expect({ atom, named }).toEqual({ atom, named: true });
      else expect({ atom, ticked: placed.ticks[same] !== false }).toEqual({ atom, ticked: false });
    });
  }
});

test("a choice lands only on the same change, never on another one", () => {
  for (const { edits, next, old, ticks } of CASES) {
    const nextRows = rowsOf(next);
    const placed = placeChoices(rowsOf(old), ticks, edits, nextRows);
    const unticked = new Set(
      next.flatMap((atom, at) =>
        old.some((one, from) => ticks[from] === false && lands(atom, one, edits[from])) ? [at] : []
      )
    );
    next.forEach((atom, at) => {
      if (placed.ticks[at] === false) {
        expect({ atom, reached: needsReach(nextRows, at, unticked) }).toEqual({
          atom,
          reached: true,
        });
      }
      const edit = placed.edits[at];
      if (edit !== undefined) {
        const from = old.findIndex((one, at) => lands(atom, one, edits[at]));
        expect({ atom, edit: edits[from] }).toEqual({ atom, edit });
      }
    });
  }
});

test("where a row stands in the new plan changes nothing about what it keeps", () => {
  for (const [seed, { edits, next, old, ticks }] of CASES.entries()) {
    const order = random(seed + 7919);
    const moved = shuffled(order, next);
    const first = placeChoices(rowsOf(old), ticks, edits, rowsOf(next));
    const second = placeChoices(rowsOf(old), ticks, edits, rowsOf(moved));
    const view = (atoms: readonly Atom[], placed: typeof first) =>
      atoms
        .map((atom, at) => ({ atom, edit: placed.edits[at], unticked: placed.ticks[at] === false }))
        .sort((left, right) => JSON.stringify(left.atom).localeCompare(JSON.stringify(right.atom)));
    expect(view(moved, second)).toEqual(view(next, first));
    expect(second.missed).toEqual(first.missed);
  }
});

test("an edited title moves with its new issue when the plan drops another one before it", () => {
  const old = rowsOf([
    { kind: "create", title: "Parser" },
    { kind: "create", title: "Writer" },
    { kind: "create", title: "Test suite" },
  ]);
  const next = rowsOf([
    { kind: "create", title: "Writer" },
    { kind: "create", title: "Test suite" },
  ]);
  const placed = placeChoices(old, { 1: false }, { 2: { title: "Tests for the writer" } }, next);
  expect(placed.ticks).toEqual({ 0: false });
  expect(placed.edits).toEqual({ 1: { title: "Tests for the writer" } });
  expect(placed.missed).toEqual([]);
});

test("the newest words win: a choice on a value the correction changed is not kept, and is named", () => {
  const old = rowsOf([
    { issue: "DEMO-1", kind: "priority", value: 1 },
    { kind: "create", title: "Parser" },
  ]);
  const next = rowsOf([
    { issue: "DEMO-1", kind: "priority", value: 2 },
    { kind: "create", title: "Parser core" },
  ]);
  const placed = placeChoices(old, { 0: false }, { 1: { title: "Parser v2" } }, next);
  expect(placed.ticks).toEqual({});
  expect(placed.edits).toEqual({});
  expect(placed.missed.map((row) => row.row)).toEqual([0, 1]);
});

test("a new plan that proposes the title the person wrote keeps it as the same new issue", () => {
  const old = rowsOf([{ kind: "create", title: "Parser" }]);
  const next = rowsOf([{ kind: "create", title: "Parser v2" }]);
  const placed = placeChoices(old, { 0: false }, { 0: { title: "Parser v2" } }, next);
  expect(placed.ticks).toEqual({ 0: false });
  expect(placed.missed).toEqual([]);
});

test("a choice whose change shows twice in the new plan is not guessed, and is named", () => {
  const old = rowsOf([{ issue: "DEMO-1", kind: "priority", value: 1 }]);
  const twice = [...rowsOf([{ issue: "DEMO-1", kind: "priority", value: 1 }]), planRow(1)];
  const placed = placeChoices(
    old,
    { 0: false },
    {},
    twice.map((row, at) => ({ ...row, issue: "DEMO-1", item: "DEMO-1", row: at }))
  );
  expect(placed.ticks).toEqual({});
  expect(placed.missed.map((row) => row.row)).toEqual([0]);
});

test("an edited value moves with its row to the same change in the new plan", () => {
  const old = rowsOf([
    { kind: "create", title: "Parser" },
    { issue: "DEMO-1", kind: "priority", value: 1 },
  ]);
  const next = rowsOf([{ issue: "DEMO-1", kind: "priority", value: 1 }]);
  const placed = placeChoices(old, {}, { 1: { priority: "0" } }, next);
  expect(placed.edits).toEqual({ 0: { priority: "0" } });
  expect(placed.missed).toEqual([]);
});

test("an edit of a value the new plan's row no longer proposes is not kept, and is named", () => {
  const dated = planRow(0, {
    arguments: { due_date: "2027-01-09", issue: "DEMO-1", priority: 1 },
    issue: "DEMO-1",
    item: "DEMO-1",
    tool: "dispatch_issue_update",
  });
  const undated = { ...dated, arguments: { issue: "DEMO-1", priority: 1 } };
  const placed = placeChoices([dated], {}, { 0: { due_date: "2027-02-01" } }, [undated]);
  expect(placed.edits).toEqual({});
  expect(placed.missed.map((row) => row.row)).toEqual([0]);
});
