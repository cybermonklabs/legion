import { createIssue, createProject, getIssue, patchIssue } from "./api";

export interface SeededIssue {
  readonly key: string;
  readonly title: string;
}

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

export interface LoopSeed {
  readonly r2: SeededIssue;
  readonly l: SeededIssue;
  readonly p: SeededIssue;
  readonly q: SeededIssue;
  readonly s: SeededIssue;
}

const MAP_PROJECT = "MAP";

const LOOP_PROJECT = "LOOP";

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
