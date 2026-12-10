import { describe, expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import { issueProject } from "../../lib/issue-key";
import { compareTimestamps } from "../../lib/timestamps";
import {
  controlSet,
  defaultListAddress,
  type ListAddress,
  type ListGrouping,
  type ListSort,
} from "./list-declaration";
import {
  compareListBytes,
  compareListGroups,
  compareListIssues,
  type ListMembership,
  type ListPosition,
  listIssuePredicate,
  listLogin,
  listPosition,
} from "./list-order";
import { readListCapture } from "./list-test-capture";

// These rows require the real server capture. A missing capture fails; it is not a skipped
// proof or a synthetic substitute. The capture driver is e2e/capture-list-model.ts.
describe("the server's captured issue lists", () => {
  for (const { value: sort } of controlSet.sort.options) {
    for (const { value: group } of controlSet.group.options) {
      test(`${sort}/${group}: the comparator gives the server's exact order`, async () => {
        const capture = await readListCapture();
        const fixture = capture.orders.find(
          (row) => row.address.sort === sort && row.address.group === group
        );
        expect(fixture, `missing captured order ${sort}/${group}`).toBeDefined();
        if (fixture === undefined) throw new Error("missing captured order");
        const rows = fixture.answer.items ?? [];
        expect(rows.length).toBeGreaterThan(1);
        expect(
          [...rows].reverse().sort((a, b) => compareListIssues(a, b, fixture.address))
        ).toEqual(rows);
      });
    }
  }

  test("each captured filter keeps exactly the server's rows, including Unicode label and login cases", async () => {
    const capture = await readListCapture();
    expect(capture.filters.length).toBeGreaterThan(0);
    for (const fixture of capture.filters) {
      const matches = listIssuePredicate(fixture.address, {
        pinnedKeys: new Set(capture.pins),
        signedInLogin: capture.login,
        visibleProjects: fixture.answer.visible_projects,
      });
      const expected = [...capture.reference]
        .filter(matches)
        .sort((a, b) => compareListIssues(a, b, fixture.address))
        .slice(fixture.answer.offset, fixture.answer.offset + fixture.answer.limit);
      expect(
        expected.map((row) => row.key),
        fixture.name
      ).toEqual((fixture.answer.items ?? []).map((row) => row.key));
    }
  });
});

/** What TestTheListOrderFixtureIsTheServersAnswer (packages/envoy/internal/dispatch/api) writes
 *  to testdata/list-order-ties.json: each list the page sends, read whole from the real handler
 *  over real Postgres, on a corpus whose board ranks, creation times and newest events tie. Each
 *  row holds the fields compareListIssues reads, as the server wrote them. */
interface ServerTiedList {
  readonly sort: ListSort;
  readonly group: ListGrouping;
  readonly items: readonly ListPosition[];
}

let serverTiedLists: Promise<readonly ServerTiedList[]> | undefined;

/** The committed file is read once per test process. A missing file fails every row that reads
 *  it: no skip and no stand-in, since these rows prove something only on the server's answer. */
function readServerTiedLists(): Promise<readonly ServerTiedList[]> {
  serverTiedLists ??= (async () => {
    let text: string;
    try {
      text = await readFile(new URL("./testdata/list-order-ties.json", import.meta.url), "utf8");
    } catch (cause) {
      throw new Error(
        "The server's answers over ties are required at features/issues-list/testdata/list-order-ties.json: from packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a test Postgres, run `UPDATE_LIST_ORDER_FIXTURE=1 go test -run TestTheListOrderFixtureIsTheServersAnswer ./internal/dispatch/api`, then commit what it writes with these tests.",
        { cause }
      );
    }
    const parsed: unknown = JSON.parse(text);
    if (
      typeof parsed !== "object" ||
      parsed === null ||
      !("lists" in parsed) ||
      !Array.isArray(parsed.lists)
    ) {
      throw new Error("testdata/list-order-ties.json holds no lists");
    }
    // The Go test writes each list as its sort, its group and rows of ListPosition's fields.
    const lists: readonly ServerTiedList[] = parsed.lists;
    return lists;
  })();
  return serverTiedLists;
}

async function serverTiedList(sort: ListSort, group: ListGrouping): Promise<ServerTiedList> {
  const lists = await readServerTiedLists();
  const list = lists.find((row) => row.sort === sort && row.group === group);
  if (list === undefined) {
    throw new Error(`testdata/list-order-ties.json holds no list sort=${sort} group=${group}`);
  }
  return list;
}

const keysOf = (rows: readonly ListPosition[]) => rows.map((row) => row.key);

/** The keys of rows in compareListIssues' order for address, sorted from the reverse of the
 *  order given, so that a pair the comparator calls equal shows. */
function comparatorKeys(
  rows: readonly ListPosition[],
  address: Pick<ListAddress, "group" | "sort">
): string[] {
  return keysOf([...rows].reverse().sort((a, b) => compareListIssues(a, b, address)));
}

/** In every list of the file, the rows picked selects stand in compareListIssues' order exactly
 *  as the server answered them. */
async function expectServerOrderOf(picked: (row: ListPosition) => boolean) {
  for (const list of await readServerTiedLists()) {
    const rows = list.items.filter(picked);
    expect(comparatorKeys(rows, list), `${list.sort}/${list.group}`).toEqual(keysOf(rows));
  }
}

/** The sets of rows that share value, each of two rows or more. */
function sharing(rows: readonly ListPosition[], value: (row: ListPosition) => string) {
  const sets = new Map<string, ListPosition[]>();
  for (const row of rows) {
    sets.set(value(row), [...(sets.get(value(row)) ?? []), row]);
  }
  return [...sets.values()].filter((set) => set.length > 1);
}

const projectCount = (rows: readonly ListPosition[]) =>
  new Set(rows.map((row) => issueProject(row.key))).size;

/** Whether creation time orders two of rows against their keys. */
function createdAgainstKeys(rows: readonly ListPosition[]): boolean {
  for (const a of rows) {
    for (const b of rows) {
      const created = compareTimestamps(a.created_at, b.created_at);
      if (created < 0 && compareListBytes(a.key, b.key) > 0) return true;
    }
  }
  return false;
}

// These rows require testdata/list-order-ties.json, which a Go test of the real handler over real
// Postgres writes (TestTheListOrderFixtureIsTheServersAnswer): its corpus ties board ranks and
// times by SQL, which the capture above, made by API writes alone, cannot hold. A missing file
// fails; it is not a skipped proof or a synthetic substitute.
describe("the server's answers over ties", () => {
  for (const { value: sort } of controlSet.sort.options) {
    for (const { value: group } of controlSet.group.options) {
      test(`${sort}/${group}: the comparator gives the server's exact order`, async () => {
        const list = await serverTiedList(sort, group);
        expect(list.items.length).toBeGreaterThan(1);
        expect(comparatorKeys(list.items, list)).toEqual(keysOf(list.items));
      });
    }
  }

  test("equal board ranks", async () => {
    const { items } = await serverTiedList("rank", "none");
    const tied = sharing(items, (row) => row.rank).filter((set) => projectCount(set) > 1);
    // A rank that issues of three projects or more share, where creation time orders two of them
    // against their keys: the tie falls to creation time before the key.
    expect(tied.some((set) => projectCount(set) >= 3 && createdAgainstKeys(set))).toBe(true);
    const keys = new Set(keysOf(tied.flat()));
    await expectServerOrderOf((row) => keys.has(row.key));
  });

  test("equal creation times", async () => {
    const { items } = await serverTiedList("-created", "none");
    const tied = sharing(items, (row) => row.created_at).filter((set) => projectCount(set) > 1);
    // A creation time that issues of several projects share, some of them also at one rank, so
    // the key decides the board order as well as the newest-first one, and some at other ranks.
    expect(tied.some((set) => sharing(set, (row) => row.rank).length > 0)).toBe(true);
    expect(tied.some((set) => new Set(set.map((row) => row.rank)).size > 1)).toBe(true);
    const keys = new Set(keysOf(tied.flat()));
    await expectServerOrderOf((row) => keys.has(row.key));
  });

  test("equal newest events", async () => {
    const { items } = await serverTiedList("-updated", "none");
    const tied = sharing(items, (row) => String(row.last_event_id)).filter(
      (set) => projectCount(set) > 1
    );
    // Issues of several projects with no event, whose null last_event_id the server sorts as 0:
    // three or more of them, so the descending key orders them last in the newest first list.
    expect(
      tied.some((set) => set.length >= 3 && set.every((row) => row.last_event_id === null))
    ).toBe(true);
    expect(items.slice(-tied[0]!.length).every((row) => row.last_event_id === null)).toBe(true);
    const keys = new Set(keysOf(tied.flat()));
    await expectServerOrderOf((row) => keys.has(row.key));
  });

  test("no priority", async () => {
    const { items } = await serverTiedList("priority", "none");
    // Issues of no priority beside two or more issues of each priority from P0 to P3.
    for (const priority of [0, 1, 2, 3, null]) {
      const count = items.filter((row) => row.resolved_priority === priority).length;
      expect(count, `issues of priority ${priority}`).toBeGreaterThan(1);
    }
    for (const list of await readServerTiedLists()) {
      if (list.sort !== "priority" && list.group !== "priority") continue;
      const name = `${list.sort}/${list.group}`;
      // The server puts each issue of no priority after every issue that has one: in the whole
      // list where it groups by priority, in each group where it sorts by priority.
      let unprioritized = false;
      for (const [at, row] of list.items.entries()) {
        const previous = list.items[at - 1];
        if (
          previous !== undefined &&
          list.group !== "priority" &&
          compareListGroups(previous, row, list.group) !== 0
        ) {
          unprioritized = false;
        }
        expect(unprioritized && row.resolved_priority !== null, `${name}: ${row.key}`).toBe(false);
        if (row.resolved_priority === null) unprioritized = true;
      }
      expect(comparatorKeys(list.items, list), name).toEqual(keysOf(list.items));
    }
  });

  test("project keys in C collation", async () => {
    const { items } = await serverTiedList("rank", "project");
    const projects = [...new Set(items.map((row) => issueProject(row.key)))];
    // Project keys whose byte order is not a numeric collation's, which puts A9 before A10.
    expect(projects).toEqual([...projects].sort(compareListBytes));
    const numeric = new Intl.Collator("en", { numeric: true });
    expect([...projects].sort(numeric.compare)).not.toEqual(projects);
    for (const list of await readServerTiedLists()) {
      if (list.group !== "project") continue;
      const name = `${list.sort}/${list.group}`;
      // Each project's issues stand together, the projects in that byte order.
      const inOrder = keysOf(list.items).map(issueProject);
      const runs = inOrder.filter((project, at) => project !== inOrder[at - 1]);
      expect(runs, name).toEqual(projects);
      expect(comparatorKeys(list.items, list), name).toEqual(keysOf(list.items));
    }
  });

  test("issue keys around -", async () => {
    const { items } = await serverTiedList("rank", "none");
    const ties: readonly (readonly string[])[] = [
      ["AB-2", "AB-11", "AB-12", "AB1-1"],
      ["AB-8", "AB1-2"],
    ];
    for (const tie of ties) {
      // Keys of two projects that differ around the project's `-`, at one rank and one creation
      // time, so the key alone orders them in the board order wherever no group parts them.
      const tied = items.filter((row) => tie.includes(row.key));
      expect(keysOf(tied).sort(), tie.join(" ")).toEqual([...tie].sort());
      const positions = tied.map((row) => `${row.rank} ${row.created_at}`);
      expect(new Set(positions).size, tie.join(" ")).toBe(1);
    }
    // The first set holds no event, so its issues also tie on the newest event, where the key
    // orders them too; the second set's events have ids of their own, which order its issues in
    // the newest-update order before the key does.
    const [noEvents, events] = ties.map((tie) => items.filter((row) => tie.includes(row.key)));
    expect(noEvents!.every((row) => row.last_event_id === null)).toBe(true);
    expect(new Set(events!.map((row) => row.last_event_id)).size).toBe(events!.length);
    const keys = new Set(ties.flat());
    await expectServerOrderOf((row) => keys.has(row.key));
  });
});

// Synthetic unit inputs below exercise comparison boundaries that a public create API cannot
// set (equal creation timestamps, for example). They are not the real-server fixture proof.
test("rank and project use bytes; priority ties use rank, creation time and ascending key", () => {
  const left: ListPosition = {
    key: "ALPHA-10",
    status: "todo",
    rank: "Z",
    resolved_priority: 1,
    created_at: "2026-01-01T00:00:00.12Z",
    last_event_id: 7,
  };
  const right: ListPosition = { ...left, key: "ALPHA-2" };
  expect(compareListBytes("Z", "a")).toBeLessThan(0);
  expect(compareListBytes("\u{10000}", "\ue000")).toBeGreaterThan(0);
  expect(compareListIssues(left, right, { group: "none", sort: "priority" })).toBeLessThan(0);
  expect(
    compareListIssues(
      left,
      { ...right, resolved_priority: null },
      { group: "none", sort: "priority" }
    )
  ).toBeLessThan(0);
  expect(
    compareListIssues(
      left,
      { ...right, created_at: "2026-01-01T00:00:00.123456Z" },
      { group: "none", sort: "rank" }
    )
  ).toBeLessThan(0);
  expect(
    compareListIssues({ ...left, key: "BRAVO-1", rank: "0" }, right, {
      group: "project",
      sort: "rank",
    })
  ).toBeGreaterThan(0);
});

test("newest creation and newest update sorts break ties by descending key; creation keeps submilliseconds", () => {
  const left: ListPosition = {
    key: "ALPHA-2",
    status: "triage",
    rank: "Z",
    resolved_priority: null,
    created_at: "2026-01-01T00:00:00.123456Z",
    last_event_id: 41,
  };
  const right: ListPosition = { ...left, key: "ALPHA-10" };
  for (const sort of ["-created", "-updated"] as const) {
    expect(compareListIssues(left, right, { group: "none", sort })).toBeLessThan(0);
    expect(
      compareListIssues(
        left,
        { ...right, created_at: "2026-01-01T00:00:00.12Z", last_event_id: 40 },
        { group: "none", sort }
      )
    ).toBeLessThan(0);
    expect(
      compareListIssues(
        left,
        { ...right, status: "done", resolved_priority: 0 },
        { group: "status", sort }
      )
    ).toBeLessThan(0);
    expect(
      compareListIssues(left, { ...right, resolved_priority: 0 }, { group: "priority", sort })
    ).toBeGreaterThan(0);
  }
});

test("newest update sorts by last_event_id, an issue with none last, and its position writes 0", () => {
  const base: ListPosition = {
    key: "ALPHA-2",
    status: "todo",
    rank: "Z",
    resolved_priority: null,
    created_at: "2026-01-01T00:00:00Z",
    last_event_id: 9,
  };
  const address = { group: "none", sort: "-updated" } as const;
  // A newer event first, whatever the key; ids compare as numbers, not as text.
  expect(compareListIssues({ ...base, last_event_id: 10 }, base, address)).toBeLessThan(0);
  expect(
    compareListIssues({ ...base, key: "ALPHA-1", last_event_id: 100 }, base, address)
  ).toBeLessThan(0);
  // An issue with no event sorts after every issue that has one, and ties fall to the key.
  expect(compareListIssues({ ...base, last_event_id: null }, base, address)).toBeGreaterThan(0);
  expect(
    compareListIssues(
      { ...base, last_event_id: null },
      { ...base, key: "ALPHA-10", last_event_id: null },
      address
    )
  ).toBeLessThan(0);
  expect(listPosition(base, address)).toBe("9,ALPHA-2");
  expect(listPosition({ ...base, last_event_id: null }, address)).toBe("0,ALPHA-2");
  expect(
    listPosition({ ...base, last_event_id: null }, { group: "project", sort: "-updated" })
  ).toBe("ALPHA,0,ALPHA-2");
});

test("membership uses Unicode simple label folding, ASCII-only logins, AND filters and reader pins", () => {
  const issue: ListMembership = {
    key: "ALPHA-1",
    status: "triage",
    labels: ["K", "Σ", "ß", "İ", "a.b[1]"],
    assignee: "bob",
    resolved_priority: null,
  };
  const reader = {
    visibleProjects: ["ALPHA"],
    signedInLogin: "bob",
    pinnedKeys: new Set(["ALPHA-1"]),
  };
  const matches = (fields: Partial<typeof defaultListAddress>, row = issue) =>
    listIssuePredicate({ ...defaultListAddress, ...fields }, reader)(row);
  expect(matches({ label: ["K", "ς", "ß", "İ", "a.b[1]"] })).toBe(true);
  for (const label of ["ss", "i", "ı", "aXb1"]) expect(matches({ label: [label] })).toBe(false);
  expect(matches({ label: ["k"] }, { ...issue, labels: ["K\n"] })).toBe(false);
  expect(matches({ label: ["\u0085k\u0085"] })).toBe(true);
  expect(matches({ label: ["\ufeffk"] })).toBe(false);
  expect(matches({ label: ["k"], nolabel: ["σ"] })).toBe(false);
  expect(matches({ view: "mine", assignee: "carol" })).toBe(true);
  expect(matches({ view: "triage", status: ["done"] })).toBe(true);
  expect(matches({ view: "pinned", priority: ["none"], assignee: "me" })).toBe(true);
  expect(matches({ assignee: "ME" })).toBe(false);
  expect(matches({ assignee: "BOB" })).toBe(true);
  expect(matches({ assignee: "NONE" }, { ...issue, assignee: "none" })).toBe(true);
  expect(matches({ assignee: "NONE" }, { ...issue, assignee: null })).toBe(false);
  expect(matches({ assignee: "none" }, { ...issue, assignee: null })).toBe(true);
  expect(matches({ view: "pinned" }, { ...issue, key: "ALPHA-2" })).toBe(false);
  expect(matches({}, { ...issue, key: "CHARLIE-1" })).toBe(false);
  expect(listLogin(" \u0085BOB\u0085 ")).toBe("bob");
  expect(listLogin("\ufeffBOB")).toBe("\ufeffbob");
  expect(listLogin("Kate")).not.toBe(listLogin("kate"));
});
