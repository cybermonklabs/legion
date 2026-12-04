/** The two trees of dispatch://INFRA-7670's map rows (`e2e/issue-map.e2e.ts`), as its
 *  verification document states them. The server decides what the map draws of each: which
 *  children are lanes and which cards stand in the lane with no head, the column of each card by
 *  the blocked-by links of its lane, the arrows it lifts from the links of the whole subtree to the
 *  drawn cards above their two ends, the loop of lifted arrows it draws as one group in one column,
 *  the outside issue a card waits on, and each card's count of its subtree. This module writes each
 *  tree through the routes a person writes through (`createIssue`, `patchIssue`) and reads it back,
 *  so a row that fails fails on the tree it meant to draw. */

import { createIssue, createProject, getIssue, patchIssue } from "./api";

/** One issue a seed wrote: its key and its title, which the rows find on the map. */
export interface SeededIssue {
  readonly key: string;
  readonly title: string;
}

/**
 * The seed. R has three children: A in `todo`, B in `in_progress` and C in `backlog`. B has two
 * children: B1 in `done` and B2 in `in_progress`. B2 has one child, B2a. C has one child, C1 in
 * `todo`. B2 waits on B1. C1 waits on B2a. A waits on X, an issue of another tree, in `todo`.
 */
export interface MapSeed {
  readonly r: SeededIssue;
  readonly a: SeededIssue;
  readonly b: SeededIssue;
  readonly c: SeededIssue;
  readonly b1: SeededIssue;
  readonly b2: SeededIssue;
  readonly b2a: SeededIssue;
  readonly c1: SeededIssue;
  readonly x: SeededIssue;
}

/**
 * The loop seed. R2 has one child, L. L has three children: P, Q and S, each with two children of
 * its own (p1 and p2, q1 and q2, s1 and s2). p1 waits on q1, q2 waits on s1, s2 waits on p2, and q2
 * also waits on p1: no issue waits on itself through them, so Dispatch takes every link, and lifted
 * to the drawn cards they run from Q to P, from P to Q, from S to Q and from P to S.
 */
export interface LoopSeed {
  readonly r2: SeededIssue;
  readonly l: SeededIssue;
  readonly p: SeededIssue;
  readonly q: SeededIssue;
  readonly s: SeededIssue;
}

/** The seed's project. */
const MAP_PROJECT = "MAP";

/** The loop seed's project: a project of its own numbers P, Q and S 3, 4 and 5, so the order of
 *  their keys is the order they were written in, which is the order a group names them in. */
const LOOP_PROJECT = "LOOP";

/** What a seed reads back of one issue it wrote: its status, its parent and what it waits on. */
interface Written {
  readonly issue: SeededIssue;
  readonly status: string;
  readonly parent: string | null;
  readonly blockedBy: readonly string[];
}

async function write(project: string, title: string, parent?: SeededIssue): Promise<SeededIssue> {
  const created = await createIssue({ force: true, parent: parent?.key, project, title });
  return { key: created.key, title: created.title };
}

/** Fails naming each issue whose status, parent or links differ from what the seed wrote. A
 *  server that moved a parent with its child, or refused a link, would otherwise draw another
 *  tree than the rows read. */
async function expectWritten(written: readonly Written[]): Promise<void> {
  const wrong: string[] = [];
  for (const want of written) {
    const read = await getIssue(want.issue.key);
    const got = {
      blockedBy: [...(read.blocked_by ?? [])].sort(),
      parent: read.parent ?? null,
      status: read.status,
    };
    const expected = {
      blockedBy: [...want.blockedBy].sort(),
      parent: want.parent,
      status: want.status,
    };
    if (JSON.stringify(got) !== JSON.stringify(expected)) {
      wrong.push(
        `${want.issue.key}: read ${JSON.stringify(got)}, wrote ${JSON.stringify(expected)}`
      );
    }
  }
  if (wrong.length > 0) {
    throw new Error(`the map seed reads back another tree than it wrote:\n  ${wrong.join("\n  ")}`);
  }
}

/** Writes the seed. R's children are written A, B, C, so the board ranks them in that order and B's
 *  lane stands before C's. */
export async function seedMap(): Promise<MapSeed> {
  await createProject({ key: MAP_PROJECT, name: "Map" });
  const r = await write(MAP_PROJECT, "Ship the release");
  const a = await write(MAP_PROJECT, "Write the release notes", r);
  const b = await write(MAP_PROJECT, "Build the installer", r);
  const c = await write(MAP_PROJECT, "Announce the release", r);
  const b1 = await write(MAP_PROJECT, "Pin the toolchain", b);
  const b2 = await write(MAP_PROJECT, "Sign the packages", b);
  const b2a = await write(MAP_PROJECT, "Rotate the signing key", b2);
  const c1 = await write(MAP_PROJECT, "Draft the announcement", c);
  const x = await write(MAP_PROJECT, "Approve the legal review");

  await patchIssue(b2.key, { blocked_by: [b1.key] });
  await patchIssue(c1.key, { blocked_by: [b2a.key] });
  await patchIssue(a.key, { blocked_by: [x.key] });
  // The leaves first and each parent after its children, so a parent's own status is the last
  // write it takes.
  await patchIssue(b1.key, { status: "done" });
  await patchIssue(b2.key, { status: "in_progress" });
  await patchIssue(c1.key, { status: "todo" });
  await patchIssue(a.key, { status: "todo" });
  await patchIssue(b.key, { status: "in_progress" });
  await patchIssue(c.key, { status: "backlog" });
  await patchIssue(x.key, { status: "todo" });

  await expectWritten([
    { blockedBy: [x.key], issue: a, parent: r.key, status: "todo" },
    { blockedBy: [], issue: b, parent: r.key, status: "in_progress" },
    { blockedBy: [], issue: c, parent: r.key, status: "backlog" },
    { blockedBy: [], issue: b1, parent: b.key, status: "done" },
    { blockedBy: [b1.key], issue: b2, parent: b.key, status: "in_progress" },
    { blockedBy: [b2a.key], issue: c1, parent: c.key, status: "todo" },
    { blockedBy: [], issue: x, parent: null, status: "todo" },
  ]);
  return { a, b, b1, b2, b2a, c, c1, r, x };
}

/** Writes the loop seed, P, Q and S in that order. */
export async function seedLoop(): Promise<LoopSeed> {
  await createProject({ key: LOOP_PROJECT, name: "Loop" });
  const r2 = await write(LOOP_PROJECT, "Run the migration");
  const l = await write(LOOP_PROJECT, "Move the tables", r2);
  const p = await write(LOOP_PROJECT, "Move the people table", l);
  const q = await write(LOOP_PROJECT, "Move the issues table", l);
  const s = await write(LOOP_PROJECT, "Move the links table", l);
  const p1 = await write(LOOP_PROJECT, "Copy the people rows", p);
  const p2 = await write(LOOP_PROJECT, "Drop the old people table", p);
  const q1 = await write(LOOP_PROJECT, "Copy the issue rows", q);
  const q2 = await write(LOOP_PROJECT, "Drop the old issues table", q);
  const s1 = await write(LOOP_PROJECT, "Copy the link rows", s);
  const s2 = await write(LOOP_PROJECT, "Drop the old links table", s);

  await patchIssue(p1.key, { blocked_by: [q1.key] });
  await patchIssue(q2.key, { blocked_by: [s1.key, p1.key] });
  await patchIssue(s2.key, { blocked_by: [p2.key] });

  await expectWritten([
    { blockedBy: [q1.key], issue: p1, parent: p.key, status: "triage" },
    { blockedBy: [s1.key, p1.key], issue: q2, parent: q.key, status: "triage" },
    { blockedBy: [p2.key], issue: s2, parent: s.key, status: "triage" },
  ]);
  return { l, p, q, r2, s };
}
