import { describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import { mergeCoverage } from "./read";
import { migrations, pullsSurface } from "./schema";

const at = (isoTime: string) => Date.parse(isoTime);
const from = at("2026-12-26T19:09:00Z");
const to = at("2026-12-27T01:09:00Z");
const repo = "acme/linux-exp-one";
const repositories = ["linux-exp-one"];

interface Pull {
  number: number;
  pullRepo?: string;
  loaded?: 0 | 1;
  behind?: boolean;
  mergedAt?: number | null;
  census?: { terminal: "merged" | "closed"; at: number | null } | null;
}

function model(pulls: readonly Pull[], read: number | null = to + 3_600_000) {
  const open = openModel(":memory:", migrations);
  const { db } = open;
  if (read !== null)
    db.run("INSERT INTO surface_preparations VALUES (?, 'g1', ?, NULL, NULL, NULL)", [
      pullsSurface,
      read,
    ]);
  for (const pull of pulls) {
    const pullRepo = pull.pullRepo ?? repo;
    const mergedAt = pull.mergedAt ?? null;
    db.run(
      `INSERT INTO pulls_pull (repo, number, search, state, merged_at, github_state, changed_at, loaded)
       VALUES (?, ?, '', ?, ?, ?, 0, ?)`,
      [
        pullRepo,
        pull.number,
        mergedAt === null ? "open" : "merged",
        mergedAt,
        mergedAt === null ? "open" : "merged",
        pull.loaded ?? 1,
      ]
    );
    db.run("INSERT INTO pulls_credit VALUES (?, ?, ?, 'X', ?, ?)", [
      `X-${pull.number}`,
      pullRepo,
      pull.number,
      pull.census?.terminal ?? null,
      pull.census?.at ?? null,
    ]);
    if (pull.behind)
      db.run("INSERT INTO pulls_behind VALUES (?, ?, ?)", [pullRepo, pull.number, from]);
  }
  return open;
}

const pendingOf = (pulls: readonly Pull[]) => {
  const open = model(pulls);
  try {
    return mergeCoverage(open.db, repositories, from, to).pending;
  } finally {
    open.close();
  }
};

describe("the credited pull requests whose merge in a span the Pulls surface does not know yet", () => {
  test("a pull request not loaded yet, with no census record, is pending", () => {
    expect(pendingOf([{ number: 1, loaded: 0 }])).toBe(1);
  });

  test("its control: a loaded pull request that is not behind is not pending", () => {
    expect(pendingOf([{ number: 1 }])).toBe(0);
  });

  test("a loaded pull request that is behind, with no merge time in its row, is pending", () => {
    expect(pendingOf([{ number: 1, behind: true }])).toBe(1);
  });

  test("a behind pull request whose census merged it in the span, while its row is stale, is pending", () => {
    expect(
      pendingOf([
        { number: 108, behind: true, census: { terminal: "merged", at: from + 3_600_000 } },
      ])
    ).toBe(1);
  });

  test("a pull request whose row holds its merge time is not pending, whatever its load state", () => {
    expect(
      pendingOf([
        {
          number: 1,
          loaded: 0,
          mergedAt: from + 60_000,
          census: { terminal: "merged", at: from + 60_000 },
        },
        { number: 2, behind: true, mergedAt: from - 60_000 },
      ])
    ).toBe(0);
  });

  test("a census that still says open does not drop a pull request that is not loaded", () => {
    expect(pendingOf([{ number: 1, loaded: 0, census: null }])).toBe(1);
  });

  const outside: [string, Pull["census"]][] = [
    ["closed before the span", { terminal: "closed", at: from - 1 }],
    ["closed at the span's end", { terminal: "closed", at: to }],
    ["merged before the span", { terminal: "merged", at: from - 1 }],
    ["merged at the span's end", { terminal: "merged", at: to }],
  ];
  for (const [name, census] of outside)
    test(`a pull request the census shows ${name} is not pending`, () => {
      expect(pendingOf([{ number: 1, loaded: 0, census }])).toBe(0);
    });

  const inside: [string, Pull["census"]][] = [
    ["closed at the span's start", { terminal: "closed", at: from }],
    ["closed inside the span", { terminal: "closed", at: to - 1 }],
    ["closed at an unknown time", { terminal: "closed", at: null }],
  ];
  for (const [name, census] of inside)
    test(`its control: a pull request the census shows ${name} stays pending`, () => {
      expect(pendingOf([{ number: 1, loaded: 0, census }])).toBe(1);
    });

  test("a pull request of another repository is not counted", () => {
    expect(pendingOf([{ number: 1, loaded: 0, pullRepo: "acme/linux-exp-two" }])).toBe(0);
  });

  test("each pending pull request counts once, however many issues credit it", () => {
    const open = model([{ number: 1, loaded: 0 }]);
    try {
      open.db.run("INSERT INTO pulls_credit VALUES ('Y-1', ?, 1, 'Y', NULL, NULL)", [repo]);
      expect(mergeCoverage(open.db, repositories, from, to).pending).toBe(1);
    } finally {
      open.close();
    }
  });
});

describe("the Pulls surface's read time for the merges", () => {
  test("is the time of its last kept read", () => {
    const read = to + 60_000;
    const open = model([], read);
    try {
      expect(mergeCoverage(open.db, repositories, from, to).readAt).toBe(read);
    } finally {
      open.close();
    }
  });

  test("is null, with no pending count, when the Pulls surface never kept a read", () => {
    const open = model([{ number: 1, loaded: 0 }], null);
    try {
      const { readAt, pending } = mergeCoverage(open.db, repositories, from, to);
      expect({ readAt, pending }).toEqual({ readAt: null, pending: null });
    } finally {
      open.close();
    }
  });
});
