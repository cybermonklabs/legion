import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { IssueRecord, ReadCut, Sources } from "../sources/types";
import { type Model, openModel } from "./index";
import { issueTreeGap } from "./issue-tree";

const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 20, to: 120, observedAt: 300 };
const signal = () => new AbortController().signal;
const at = (issuedAt: number, eventId: number) =>
  `${String(issuedAt).padStart(15, "0")}${String(eventId).padStart(20, "0")}${String(issuedAt).padStart(15, "0")}`;

function sources(read: (cut: ReadCut) => IssueRecord[]): Sources & { cuts: ReadCut[] } {
  const cuts: ReadCut[] = [];
  return {
    cuts,
    async *issues(cut) {
      cuts.push(cut);
      yield* read(cut);
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async *changedSessions() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

/** An issue with a snapshot whose chain names its ancestors nearest first, as Dispatch does. */
const issue = (key: string, ancestors: string[], event: number): IssueRecord => ({
  key,
  project: key.split("-")[0] ?? key,
  title: key,
  status: "todo",
  ancestors,
  order: { newest: at(event, event), snapshot: at(event, event) },
});

const tree = (model: Model) => ({
  parents: model.db
    .query("SELECT issue_key, parent, parent_known FROM issue_tree_nodes ORDER BY issue_key")
    .all(),
  ancestors: model.db
    .query<{ ancestor: string; issue_key: string }, []>(
      "SELECT ancestor, issue_key FROM issue_ancestors ORDER BY issue_key, ancestor"
    )
    .all()
    .map(({ ancestor, issue_key }) => `${issue_key} < ${ancestor}`),
  // The issue-snapshot receipt, then the walk's own receipt, which only an issue-tree selection
  // takes into its issue-snapshot receipt.
  receipt: model.db
    .query(
      "SELECT source, state, detail FROM coverage WHERE source IN ('issue snapshots', 'issue tree') ORDER BY source"
    )
    .all(),
});

const snapshotsComplete = { source: "issue snapshots", state: "complete", detail: null };
const complete = [snapshotsComplete, { source: "issue tree", state: "complete", detail: null }];
const looped = (detail: string) => [
  snapshotsComplete,
  { source: "issue tree", state: "partial", detail },
];

test("an issue's ancestors are its parent's, not the older chain its own snapshot names", async () => {
  const model = openModel(":memory:");
  try {
    await model.refresh(
      sources(() => [
        issue("TREE-1", [], 1),
        issue("TREE-2", [], 2),
        // TREE-3 moved under TREE-2. TREE-4 did not change, so its snapshot still names the
        // chain it had under TREE-1.
        issue("TREE-3", ["TREE-2"], 3),
        issue("TREE-4", ["TREE-3", "TREE-1"], 4),
        // TREE-5's parent is not in the read model, so only its own chain places it.
        issue("TREE-5", ["OUTSIDE-1", "OUTSIDE-2"], 5),
        issue("TREE-6", ["TREE-5", "OUTSIDE-1", "OUTSIDE-2"], 6),
      ]),
      first,
      signal()
    );
    expect(tree(model)).toEqual({
      parents: [
        { issue_key: "TREE-1", parent: null, parent_known: 1 },
        { issue_key: "TREE-2", parent: null, parent_known: 1 },
        { issue_key: "TREE-3", parent: "TREE-2", parent_known: 1 },
        { issue_key: "TREE-4", parent: "TREE-3", parent_known: 1 },
        { issue_key: "TREE-5", parent: "OUTSIDE-1", parent_known: 1 },
        { issue_key: "TREE-6", parent: "TREE-5", parent_known: 1 },
      ],
      ancestors: [
        "TREE-3 < TREE-2",
        "TREE-4 < TREE-2",
        "TREE-4 < TREE-3",
        "TREE-5 < OUTSIDE-1",
        "TREE-5 < OUTSIDE-2",
        "TREE-6 < OUTSIDE-1",
        "TREE-6 < OUTSIDE-2",
        "TREE-6 < TREE-5",
      ],
      receipt: complete,
    });
    for (const roots of [["TREE-1"], ["TREE-2"], ["OUTSIDE-1"], ["TREE-5"]])
      expect([roots, issueTreeGap(model.db, roots)]).toEqual([roots, undefined]);
  } finally {
    model.close();
  }
});

// A window after the first that does not overlap it, so the model reads every issue again.
const apart = { from: 150, to: 250, observedAt: 300 };

const moves = [
  {
    to: "under the root TREE-2",
    chain: ["TREE-2"],
    parent: "TREE-2",
    ancestors: ["TREE-3 < TREE-2", "TREE-4 < TREE-2", "TREE-4 < TREE-3"],
    roots: ["TREE-1", "TREE-2"],
  },
  {
    to: "out to be a root itself",
    chain: [],
    parent: null,
    ancestors: ["TREE-4 < TREE-3"],
    roots: ["TREE-1", "TREE-2", "TREE-3"],
  },
];
const reads = [
  { read: "an incremental", cut: second, previous: [null, first.observedAt] },
  { read: "a full", cut: apart, previous: [null, null] },
];

test.each(moves.flatMap((move) => reads.map((read) => [move.to, read.read, move, read] as const)))(
  "a middle issue that moves %s takes its unchanged child with it on %s refresh",
  async (_to, _read, move, { read, cut, previous }) => {
    const model = openModel(":memory:");
    let moved = false;
    const input = sources(() =>
      !moved
        ? [
            issue("TREE-1", [], 1),
            issue("TREE-2", [], 2),
            issue("TREE-3", ["TREE-1"], 3),
            issue("TREE-4", ["TREE-3", "TREE-1"], 4),
          ]
        : read === "a full"
          ? [
              issue("TREE-1", [], 1),
              issue("TREE-2", [], 2),
              issue("TREE-3", move.chain, 110),
              // TREE-4 did not change, so its snapshot still names the chain it had under TREE-1.
              issue("TREE-4", ["TREE-3", "TREE-1"], 4),
            ]
          : // Only TREE-3 has a new event: Dispatch writes none for TREE-4 when TREE-3 moves
            // without a priority change.
            [issue("TREE-3", move.chain, 110)]
    );
    try {
      await model.refresh(input, first, signal());
      expect(tree(model).ancestors).toEqual([
        "TREE-3 < TREE-1",
        "TREE-4 < TREE-1",
        "TREE-4 < TREE-3",
      ]);
      moved = true;
      await model.refresh(input, cut, signal());
      // The incremental refresh took only the changes since the first; the full one read all.
      expect(input.cuts.map((asked) => asked.previous)).toEqual(previous);
      expect(tree(model)).toEqual({
        parents: [
          { issue_key: "TREE-1", parent: null, parent_known: 1 },
          { issue_key: "TREE-2", parent: null, parent_known: 1 },
          { issue_key: "TREE-3", parent: move.parent, parent_known: 1 },
          { issue_key: "TREE-4", parent: "TREE-3", parent_known: 1 },
        ],
        ancestors: move.ancestors,
        receipt: complete,
      });
      // The old root no longer holds the issues that moved.
      expect(
        model.db.query("SELECT issue_key FROM issue_ancestors WHERE ancestor = 'TREE-1'").all()
      ).toEqual([]);
      for (const root of move.roots)
        expect([root, issueTreeGap(model.db, [root])]).toEqual([root, undefined]);
    } finally {
      model.close();
    }
  }
);

test.each([
  ["no issue tree", "issue_tree_generation_id"],
  ["no snapshot chains", "issue_chains_generation_id"],
])("a refresh after a generation whose writer kept %s reads every issue", async (_kept, stamp) => {
  const model = openModel(":memory:");
  const input = sources(() => [issue("TREE-1", [], 1), issue("TREE-3", ["TREE-1"], 3)]);
  try {
    await model.refresh(input, first, signal());
    model.db.run(`UPDATE generation SET ${stamp} = NULL`);
    await model.refresh(input, second, signal());
    expect(input.cuts.map(({ previous }) => previous)).toEqual([null, null]);
    expect(tree(model).ancestors).toEqual(["TREE-3 < TREE-1"]);
  } finally {
    model.close();
  }
});

/** The ancestor links that the true parents give the issues read, as `tree` lists them. */
const placed = (parents: Record<string, string | null>, read: readonly string[]) =>
  read
    .flatMap((key) => {
      const links: string[] = [];
      for (let parent = parents[key]; parent; parent = parents[parent])
        links.push(`${key} < ${parent}`);
      return links;
    })
    .sort();

/** A newer event of an issue with no snapshot, so the read model keeps the snapshot of `kept`. */
const touch = (key: string, event: number, kept: number): IssueRecord => ({
  ...issue(key, [], kept),
  ancestors: null,
  order: { newest: at(event, event), snapshot: at(kept, kept) },
});

// Shapes in which the snapshot of an issue in the read model is older than a snapshot below it
// that names the issues above it. OUT issues are outside the read model; no read shows their
// moves, but a newer snapshot that names one does. `parents` is the truth after each read.
const newer: {
  name: string;
  steps: { read: IssueRecord[]; parents: Record<string, string | null> }[];
}[] = [
  {
    name: "an issue's newer snapshot shows a move of an issue past the first one with a snapshot",
    steps: [
      {
        read: [
          issue("TREE-1", [], 1),
          issue("TREE-2", [], 2),
          issue("TREE-3", ["OUT-2", "TREE-1"], 3),
          issue("TREE-4", ["OUT-1", "TREE-3", "OUT-2", "TREE-1"], 4),
        ],
        parents: { "TREE-3": "OUT-2", "OUT-2": "TREE-1", "TREE-4": "OUT-1", "OUT-1": "TREE-3" },
      },
      {
        // TREE-4 changes: its snapshot names OUT-2 under TREE-2 now, and TREE-3's does not.
        read: [issue("TREE-4", ["OUT-1", "TREE-3", "OUT-2", "TREE-2"], 110)],
        parents: { "TREE-3": "OUT-2", "OUT-2": "TREE-2", "TREE-4": "OUT-1", "OUT-1": "TREE-3" },
      },
      {
        read: [],
        parents: { "TREE-3": "OUT-2", "OUT-2": "TREE-2", "TREE-4": "OUT-1", "OUT-1": "TREE-3" },
      },
    ],
  },
  {
    name: "two issues under one issue outside the read model, one with a newer snapshot",
    steps: [
      {
        read: [
          issue("TREE-1", [], 1),
          issue("TREE-2", [], 2),
          issue("TREE-3", ["OUT-1", "TREE-1"], 3),
          issue("TREE-4", ["OUT-1", "TREE-1"], 4),
        ],
        parents: { "OUT-1": "TREE-1", "TREE-3": "OUT-1", "TREE-4": "OUT-1" },
      },
      {
        read: [issue("TREE-4", ["OUT-1", "TREE-2"], 110)],
        parents: { "OUT-1": "TREE-2", "TREE-3": "OUT-1", "TREE-4": "OUT-1" },
      },
      { read: [], parents: { "OUT-1": "TREE-2", "TREE-3": "OUT-1", "TREE-4": "OUT-1" } },
    ],
  },
  {
    name: "an issue whose parent has a snapshot shows a move above that parent",
    steps: [
      {
        read: [
          issue("TREE-1", [], 1),
          issue("TREE-2", [], 2),
          issue("TREE-3", ["OUT-2", "TREE-1"], 3),
          issue("TREE-4", ["TREE-3", "OUT-2", "TREE-1"], 4),
        ],
        parents: { "TREE-3": "OUT-2", "OUT-2": "TREE-1", "TREE-4": "TREE-3" },
      },
      {
        read: [issue("TREE-4", ["TREE-3", "OUT-2", "TREE-2"], 110)],
        parents: { "TREE-3": "OUT-2", "OUT-2": "TREE-2", "TREE-4": "TREE-3" },
      },
    ],
  },
  {
    name: "chains past issues with snapshots, one of which moves, then newer events with no snapshot",
    steps: [
      {
        read: [
          issue("TREE-1", [], 1),
          issue("TREE-2", [], 2),
          issue("TREE-3", ["OUT-2", "TREE-1"], 3),
          issue("TREE-4", ["OUT-1", "TREE-3", "OUT-2", "TREE-1"], 4),
          issue("TREE-5", ["OUT-3", "TREE-4", "OUT-1", "TREE-3", "OUT-2", "TREE-1"], 5),
        ],
        parents: {
          "TREE-3": "OUT-2",
          "OUT-2": "TREE-1",
          "TREE-4": "OUT-1",
          "OUT-1": "TREE-3",
          "TREE-5": "OUT-3",
          "OUT-3": "TREE-4",
        },
      },
      ...[
        [issue("TREE-3", ["TREE-2"], 110)],
        [],
        [touch("TREE-3", 120, 110)],
        [touch("TREE-4", 130, 4), touch("TREE-5", 131, 5)],
      ].map((read) => ({
        read,
        parents: {
          "TREE-3": "TREE-2",
          "TREE-4": "OUT-1",
          "OUT-1": "TREE-3",
          "TREE-5": "OUT-3",
          "OUT-3": "TREE-4",
        },
      })),
    ],
  },
  {
    name: "an issue's newer snapshot places the issue outside the read model that an older one named",
    steps: [
      {
        read: [
          issue("TREE-1", [], 1),
          issue("TREE-2", ["OUT-1", "TREE-1"], 2),
          issue("TREE-3", [], 3),
        ],
        parents: { "TREE-2": "OUT-1", "OUT-1": "TREE-1" },
      },
      ...[
        // TREE-1 moved under TREE-2 after OUT-1 moved to the top, which no read shows.
        [issue("TREE-1", ["TREE-2", "OUT-1"], 110)],
        [touch("TREE-2", 120, 2)],
        [],
        [issue("TREE-2", ["OUT-1"], 130)],
      ].map((read) => ({ read, parents: { "TREE-1": "TREE-2", "TREE-2": "OUT-1" } })),
    ],
  },
];

test.each(newer)(
  "an issue outside the read model takes its parent from the newest snapshot that names it: $name",
  async ({ steps }) => {
    const model = openModel(":memory:");
    let step = 0;
    const input = sources(() => steps[step]?.read ?? []);
    const cut = (i: number) => ({ from: 20 * i, to: 100 + 20 * i, observedAt: 200 + 100 * i });
    const read = new Set<string>();
    try {
      for (step = 0; step < steps.length; step++) {
        await model.refresh(input, cut(step), signal());
        const { read: records, parents } = steps[step] ?? { read: [], parents: {} };
        for (const record of records) read.add(record.key);
        expect([step, tree(model)]).toMatchObject([
          step,
          { ancestors: placed(parents, [...read]), receipt: complete },
        ]);
      }
    } finally {
      model.close();
    }
  }
);

// The row migrates and publishes a SQLite file, so a busy shared disk would set its time.
const chainFiles = temporaryDirectories("activity-issue-chains", {
  root: memoryRoot({ need: 1024 * 1024 }),
});

test("a read model whose chains an earlier writer kept without their places opens, and its next refresh reads every issue", async () => {
  const path = join(chainFiles(), "model.sqlite");
  const input = sources(() => [issue("TREE-1", [], 1), issue("TREE-2", ["OUT-1", "TREE-1"], 2)]);
  const earlier = openModel(path);
  try {
    await earlier.refresh(input, first, signal());
    // The schema and stamp that a writer of core.issue-chains.001 alone leaves: a chain table
    // with no places, its rows, and the chains stamp of the current generation.
    earlier.db.exec(`DELETE FROM schema_migrations WHERE id = 'core.issue-chains.002';
      DROP TABLE issue_chains;
      CREATE TABLE issue_chains (
        ancestor TEXT NOT NULL, issue_key TEXT NOT NULL, PRIMARY KEY (issue_key, ancestor)
      ) WITHOUT ROWID, STRICT;
      INSERT INTO issue_chains VALUES ('OUT-1', 'TREE-2'), ('TREE-1', 'TREE-2');`);
    expect(
      earlier.db.query("SELECT issue_chains_generation_id = id AS stamped FROM generation").get()
    ).toEqual({ stamped: 1 });
  } finally {
    earlier.close();
  }
  const model = openModel(path);
  try {
    await model.refresh(input, second, signal());
    expect(input.cuts.map(({ previous }) => previous)).toEqual([null, null]);
    expect(tree(model)).toMatchObject({
      ancestors: ["TREE-2 < OUT-1", "TREE-2 < TREE-1"],
      receipt: complete,
    });
    expect(model.db.query("SELECT ancestor, depth FROM issue_chains ORDER BY depth").all()).toEqual(
      [
        { ancestor: "OUT-1", depth: 1 },
        { ancestor: "TREE-1", depth: 2 },
      ]
    );
  } finally {
    model.close();
  }
});

test("the read finds an issue tree whose ancestor links disagree with the parents", async () => {
  const model = openModel(":memory:");
  try {
    await model.refresh(
      sources(() => [
        issue("TREE-1", [], 1),
        issue("TREE-2", [], 2),
        issue("TREE-3", ["TREE-1"], 3),
        issue("TREE-4", ["TREE-3", "TREE-1"], 4),
      ]),
      first,
      signal()
    );
    expect(issueTreeGap(model.db, ["TREE-1"])).toBeUndefined();
    // A link that the parents imply is missing: TREE-4's parent is under TREE-1, but TREE-4 is not.
    model.db.run("DELETE FROM issue_ancestors WHERE ancestor = 'TREE-1' AND issue_key = 'TREE-4'");
    expect(issueTreeGap(model.db, ["TREE-1"])).toBe(
      "1 issue whose parent is in this selection is not placed under it in the read model. Activity cannot verify which issues belong to this selection."
    );
    expect(issueTreeGap(model.db, ["TREE-3"])).toBeUndefined();
    // A link that no parent implies: TREE-4 is placed under TREE-2, but its parent is not.
    model.db.run("INSERT INTO issue_ancestors VALUES ('TREE-2', 'TREE-4')");
    expect(issueTreeGap(model.db, ["TREE-2"])).toBe(
      "1 issue placed under this selection in the read model has a parent outside it. Activity cannot verify which issues belong to this selection."
    );
  } finally {
    model.close();
  }
});

const loopOf = (count: number) =>
  count === 1
    ? "1 issue in the read model has parents that never reach a top-level issue, because an issue among them names itself or its own descendant as its parent. Its ancestors are unknown."
    : `${count} issues in the read model have parents that never reach a top-level issue, because an issue among them names itself or its own descendant as its parent. Their ancestors are unknown.`;

const loops = [
  {
    loop: "two issues that name each other as parent",
    // Both chains still name TREE-1, as they did before one move of each.
    records: [
      issue("TREE-2", ["TREE-3", "TREE-1"], 2),
      issue("TREE-3", ["TREE-2", "TREE-1"], 3),
      issue("TREE-4", ["TREE-2", "TREE-1"], 4),
    ],
    unplaced: 3,
  },
  {
    loop: "an issue that names itself as parent",
    records: [issue("TREE-2", ["TREE-2", "TREE-1"], 2), issue("TREE-4", ["TREE-2", "TREE-1"], 4)],
    unplaced: 2,
  },
];

test.each(loops.map((loop) => [loop.loop, loop] as const))(
  "the issue-tree receipt is partial, with the reason, when %s",
  async (_loop, { records, unplaced }) => {
    const model = openModel(":memory:");
    try {
      await model.refresh(
        sources(() => [issue("TREE-1", [], 1), ...records, issue("TREE-5", ["TREE-1"], 5)]),
        first,
        signal()
      );
      const read = tree(model);
      expect(read.receipt).toEqual(looped(loopOf(unplaced)));
      // The walk places no issue of the loop, or below it, under TREE-1; TREE-5 stays.
      expect(
        model.db.query("SELECT issue_key FROM issue_ancestors WHERE ancestor = 'TREE-1'").all()
      ).toEqual([{ issue_key: "TREE-5" }]);
    } finally {
      model.close();
    }
  }
);

test("a loop that one unread move makes on incremental refresh is partial until that move is read", async () => {
  const model = openModel(":memory:");
  let step = 0;
  const input = sources(() =>
    step === 0
      ? [
          issue("TREE-1", [], 1),
          issue("TREE-2", ["TREE-1"], 2),
          issue("TREE-3", ["TREE-2", "TREE-1"], 3),
          issue("TREE-4", ["TREE-3", "TREE-2", "TREE-1"], 4),
        ]
      : step === 1
        ? // TREE-4 moved out to be a root, then TREE-2 moved under it, but this read holds only
          // the event of TREE-2's move.
          [issue("TREE-2", ["TREE-4"], 110)]
        : [issue("TREE-4", [], 105)]
  );
  try {
    await model.refresh(input, first, signal());
    expect(tree(model).receipt).toEqual(complete);
    step = 1;
    await model.refresh(input, second, signal());
    expect(input.cuts.map(({ previous }) => previous)).toEqual([null, first.observedAt]);
    expect(tree(model).receipt).toEqual(looped(loopOf(3)));
    // Going round the loop would name each of the three as an ancestor of the others, which the
    // unread move may have undone, so none of them keeps an ancestor link.
    expect(tree(model).ancestors).toEqual([]);
    // With TREE-4's move read, the loop is gone and the receipt proves the tree again.
    step = 2;
    await model.refresh(input, { from: 40, to: 140, observedAt: 400 }, signal());
    expect(input.cuts.map(({ previous }) => previous)).toEqual([
      null,
      first.observedAt,
      second.observedAt,
    ]);
    expect(tree(model)).toMatchObject({
      ancestors: ["TREE-2 < TREE-4", "TREE-3 < TREE-2", "TREE-3 < TREE-4"],
      receipt: complete,
    });
  } finally {
    model.close();
  }
});

const chainOf = (count: number) =>
  `${count} issues in the read model have parents that cannot be followed to a top-level issue, because the snapshot of an issue among them names one of its own descendants as its ancestor. Their ancestors are unknown.`;

test("an issue outside the read model takes its parent from the newest snapshot that names it, on every refresh that keeps it", async () => {
  const model = openModel(":memory:");
  let step = 0;
  const input = sources(() => {
    switch (step) {
      case 0:
        // TREE-2's parent OUT-1 is not in the read model; TREE-2's snapshot names it under TREE-3.
        return [
          issue("TREE-1", [], 1),
          issue("TREE-2", ["OUT-1", "TREE-3", "TREE-1"], 2),
          issue("TREE-3", ["TREE-1"], 3),
          issue("TREE-5", ["TREE-1"], 5),
        ];
      case 1:
        // OUT-1 moved out from under TREE-3, which no read shows, then TREE-3 moved under
        // TREE-2 and TREE-4 was made under TREE-3. TREE-4's snapshot is the newest that names
        // OUT-1, and it names no issue above OUT-1: OUT-1 is a top-level issue.
        return [
          issue("TREE-3", ["TREE-2", "OUT-1"], 110),
          issue("TREE-4", ["TREE-3", "TREE-2", "OUT-1"], 111),
        ];
      case 2:
        // A newer event of TREE-2 with no snapshot, so the read model keeps TREE-2's snapshot.
        return [
          {
            ...issue("TREE-2", [], 2),
            ancestors: null,
            order: { newest: at(120, 120), snapshot: at(2, 2) },
          },
        ];
      case 3:
        return [];
      default:
        // TREE-2's own move: it is under TREE-1 now.
        return [issue("TREE-2", ["TREE-1"], 130)];
    }
  });
  const cut = (i: number) => ({ from: 20 * i, to: 100 + 20 * i, observedAt: 200 + 100 * i });
  try {
    await model.refresh(input, cut(0), signal());
    expect(tree(model).receipt).toEqual(complete);
    for (step = 1; step <= 3; step++) {
      await model.refresh(input, cut(step), signal());
      // TREE-2 is under OUT-1, and TREE-3 and TREE-4 below it, also when TREE-2's chain is kept
      // with its snapshot (step 2) or with no record of it at all (step 3).
      expect([step, tree(model).receipt]).toEqual([step, complete]);
      expect([step, tree(model).ancestors]).toEqual([
        step,
        [
          "TREE-2 < OUT-1",
          "TREE-3 < OUT-1",
          "TREE-3 < TREE-2",
          "TREE-4 < OUT-1",
          "TREE-4 < TREE-2",
          "TREE-4 < TREE-3",
          "TREE-5 < TREE-1",
        ],
      ]);
    }
    expect(input.cuts.map(({ previous }) => previous)).toEqual([null, 200, 300, 400]);
    await model.refresh(input, cut(4), signal());
    expect(tree(model)).toMatchObject({
      ancestors: [
        "TREE-2 < TREE-1",
        "TREE-3 < TREE-1",
        "TREE-3 < TREE-2",
        "TREE-4 < TREE-1",
        "TREE-4 < TREE-2",
        "TREE-4 < TREE-3",
        "TREE-5 < TREE-1",
      ],
      receipt: complete,
    });
  } finally {
    model.close();
  }
});

test("the walk's receipt states a loop of parents and a looping kept chain together", async () => {
  const model = openModel(":memory:");
  try {
    await model.refresh(
      sources(() => [
        issue("TREE-1", [], 1),
        issue("TREE-2", ["TREE-2"], 2),
        // The newest snapshot that names OUT-1 places it under TREE-7, and the one that names OUT-2
        // places it under TREE-6: a loop that no record resolves. TREE-8 is below that loop, so it
        // counts with it and keeps no ancestor link either.
        issue("TREE-6", ["OUT-1", "TREE-7"], 6),
        issue("TREE-7", ["OUT-2", "TREE-6"], 7),
        issue("TREE-8", ["TREE-6", "OUT-1", "TREE-7"], 5),
      ]),
      first,
      signal()
    );
    expect(tree(model).receipt).toEqual(looped(`${loopOf(1)} ${chainOf(3)}`));
    expect(tree(model).ancestors).toEqual([]);
  } finally {
    model.close();
  }
});

test("the receipts state both an issue with no snapshot and a loop of parents", async () => {
  const model = openModel(":memory:");
  try {
    await model.refresh(
      sources(() => [
        issue("TREE-1", [], 1),
        issue("TREE-2", ["TREE-2"], 2),
        {
          ...issue("TREE-3", [], 3),
          title: null,
          status: null,
          ancestors: null,
          order: { newest: at(3, 3), snapshot: null },
        },
      ]),
      first,
      signal()
    );
    expect(tree(model).receipt).toEqual([
      {
        source: "issue snapshots",
        state: "partial",
        detail:
          "1 issue in the read model has no retained snapshot. Its title, state, and ancestors are unknown.",
      },
      { source: "issue tree", state: "partial", detail: loopOf(1) },
    ]);
  } finally {
    model.close();
  }
});

// Three issues whose parents OUT-1, OUT-2 and OUT-3 are not in the read model. Each chain was
// true when it was written, and the moves of the OUT issues are not read. The newest snapshot
// that names each OUT issue places it under the next issue on its chain: TREE-1 < OUT-1 < TREE-2
// < OUT-2 < TREE-3 < OUT-3 < TREE-1, a loop through three chains, no two of which name each
// other. A move that no record shows broke the loop, and no record says which.
const threeChains = [
  issue("TREE-1", ["OUT-1", "TREE-2"], 2),
  issue("TREE-2", ["OUT-2", "TREE-3"], 110),
  issue("TREE-3", ["OUT-3", "TREE-1"], 120),
];

const untilNewer = [
  { name: "in one read", steps: [threeChains, []], before: [] as string[] },
  {
    // TREE-1's chain is read first, while it is true, and is kept on the refreshes after it, also
    // when a newer event of TREE-2 has no snapshot.
    name: "over refreshes",
    steps: [
      [issue("TREE-1", ["OUT-1", "TREE-2"], 2), issue("TREE-2", [], 1), issue("TREE-3", [], 3)],
      threeChains.slice(1),
      [
        {
          ...issue("TREE-2", [], 110),
          ancestors: null,
          order: { newest: at(125, 125), snapshot: at(110, 110) },
        },
      ],
      [],
    ],
    before: ["TREE-1 < OUT-1", "TREE-1 < TREE-2"],
  },
];

// TREE-1's newer snapshot names OUT-1 alone, and it is the newest that names OUT-1, so OUT-1 is a
// top-level issue: OUT-3 is under TREE-1 and OUT-2 under TREE-3, as the chains that name them say.
const placedUnderOut1 = [
  "TREE-1 < OUT-1",
  "TREE-2 < OUT-1",
  "TREE-2 < OUT-2",
  "TREE-2 < OUT-3",
  "TREE-2 < TREE-1",
  "TREE-2 < TREE-3",
  "TREE-3 < OUT-1",
  "TREE-3 < OUT-3",
  "TREE-3 < TREE-1",
];

test.each(untilNewer.map((shape) => [shape.name, shape] as const))(
  "a loop through three kept chains is partial %s, until a newer snapshot ends it",
  async (_name, { steps, before }) => {
    const model = openModel(":memory:");
    let step = 0;
    const input = sources(() => steps[step] ?? [issue("TREE-1", ["OUT-1"], 130)]);
    const cut = (i: number) => ({ from: 20 * i, to: 100 + 20 * i, observedAt: 200 + 100 * i });
    try {
      for (step = 0; step < steps.length; step++) {
        await model.refresh(input, cut(step), signal());
        const { ancestors, receipt } = tree(model);
        if (before.length > 0 && step === 0)
          expect([step, ancestors, receipt]).toEqual([step, before, complete]);
        // Each of the three is among its own ancestors: no record places them under a top-level
        // issue, also on a refresh that reads no new record.
        else expect([step, ancestors, receipt]).toEqual([step, [], looped(chainOf(3))]);
      }
      await model.refresh(input, cut(step), signal());
      expect(tree(model)).toMatchObject({ ancestors: placedUnderOut1, receipt: complete });
    } finally {
      model.close();
    }
  }
);

test.each([
  [
    "in one read",
    [[...threeChains.slice(0, 2), issue("TREE-3", ["OUT-3", "TREE-1", "OUT-1"], 120)]],
  ],
  [
    "over refreshes",
    [
      [issue("TREE-1", ["OUT-1", "TREE-2"], 2), issue("TREE-2", [], 1), issue("TREE-3", [], 3)],
      [threeChains[1], issue("TREE-3", ["OUT-3", "TREE-1", "OUT-1"], 120)],
      [],
    ],
  ],
] as const)(
  "three kept chains are placed as the newest snapshot that names each issue outside the read model says, %s",
  async (_name, steps) => {
    const model = openModel(":memory:");
    let step = 0;
    // TREE-3's snapshot is the newest that names OUT-1, and it names no issue above OUT-1, so
    // OUT-1 is a top-level issue and no chain loops.
    const input = sources(() => (steps[step] ?? []) as IssueRecord[]);
    const cut = (i: number) => ({ from: 20 * i, to: 100 + 20 * i, observedAt: 200 + 100 * i });
    try {
      for (step = 0; step < steps.length; step++) {
        await model.refresh(input, cut(step), signal());
        if (steps.length > 1 && step === 0) continue;
        expect([step, tree(model)]).toMatchObject([
          step,
          { ancestors: placedUnderOut1, receipt: complete },
        ]);
      }
    } finally {
      model.close();
    }
  }
);

test("an issue takes no ancestor from its chain past the first issue on it that the read model holds a snapshot of", async () => {
  const model = openModel(":memory:");
  let step = 0;
  // TREE-2's parent OUT-2 is not in the read model, and its snapshot names OUT-2 under TREE-3.
  // TREE-3 then moves under TREE-1. Every record is true: TREE-2 < OUT-2 < TREE-3 < TREE-1.
  const input = sources(() => {
    switch (step) {
      case 0:
        return [
          issue("TREE-1", [], 1),
          issue("TREE-3", [], 2),
          issue("TREE-2", ["OUT-2", "TREE-3", "OUT-9"], 3),
        ];
      case 1:
        return [issue("TREE-3", ["TREE-1"], 110)];
      default:
        // A newer event of TREE-2 with no snapshot, so the read model keeps TREE-2's snapshot
        // and its chain, nearest first.
        return [
          {
            ...issue("TREE-2", [], 3),
            ancestors: null,
            order: { newest: at(120, 120), snapshot: at(3, 3) },
          },
        ];
    }
  });
  const ancestors = ["TREE-2 < OUT-2", "TREE-2 < TREE-1", "TREE-2 < TREE-3", "TREE-3 < TREE-1"];
  try {
    await model.refresh(input, first, signal());
    expect(tree(model).ancestors).toEqual(["TREE-2 < OUT-2", "TREE-2 < TREE-3"]);
    step = 1;
    await model.refresh(input, second, signal());
    expect(tree(model)).toMatchObject({ ancestors, receipt: complete });
    expect(issueTreeGap(model.db, ["TREE-1"])).toBeUndefined();
    step = 2;
    await model.refresh(input, { from: 40, to: 140, observedAt: 400 }, signal());
    expect(tree(model)).toMatchObject({ ancestors, receipt: complete });
  } finally {
    model.close();
  }
});

test("an issue whose parent outside the read model is placed in a loop of parents is in that loop's count", async () => {
  const model = openModel(":memory:");
  try {
    await model.refresh(
      // The newest snapshot that names OUT-1, TREE-7's, places it under TREE-2, which names itself.
      sources(() => [
        issue("TREE-1", [], 1),
        issue("TREE-2", ["TREE-2"], 2),
        issue("TREE-6", ["OUT-1", "TREE-2", "TREE-1"], 6),
        issue("TREE-7", ["TREE-6", "OUT-1", "TREE-2", "TREE-1"], 7),
      ]),
      first,
      signal()
    );
    expect(tree(model).receipt).toEqual(looped(loopOf(3)));
    expect(tree(model).ancestors).toEqual([]);
  } finally {
    model.close();
  }
});
