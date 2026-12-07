import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent } from "../../api/types";
import { issuesListQueryKey } from "./list-declaration";
import { issuesListRefreshTargets } from "./list-refresh";
import { type ListRefreshCapture, readListCapture } from "./list-test-capture";

const CASES = {
  E1: [100],
  E2: [100],
  E3: [0, 100, 200],
  E4: [100, 200],
  E5: [],
  E6: [],
  E7: [],
  E8: [0],
  E9: [100, 200],
  E10: [0, 100, 200],
  E11: [0, 100, 200],
  "E12-rank": [100],
  "E12-priority": [0, 100],
  "E13-claimed": [100],
  "E13-released": [100],
  E14: [],
  E15: [],
  E16: [0, 100, 200],
  E17: [0, 100, 200],
  E18: [],
  E19: [0, 100, 200],
  E20: [0, 100, 200],
  E21: [],
  E22: [0, 100, 200],
  E23: [0],
  E24: [],
  E25: [0, 100],
  E29: [0, 100, 200],
  E30: [],
  E31: [0, 100],
  E32: [],
  "E33-bob": [0, 100, 200],
  "E33-carol": [],
  "E34-0": [0, 100, 200],
  "E34-null": [],
  "E35-pinned": [0, 100, 200],
  "E35-unpinned": [],
  "E36-0": [0, 100, 200],
  "E36-2": [],
  E37: [100, 200],
  E38: [0, 100],
  "E39-matching": [0, 100, 200],
  "E39-nonmatching": [],
  "E40-L": [0, 100, 200],
  "E40-Z": [],
  E41: [0, 100, 200],
  "E12-filter": [100],
  "E12-group": [0, 100],
  "E17-message": [0, 100, 200],
  "E17-ask": [0, 100, 200],
  "updated-claim": [0, 100, 200],
  "filter-assignee-enter": [100, 200],
  "filter-assignee-exit": [100, 200],
  "filter-label-exit": [100, 200],
  "priority-payload-entry": [100],
  "priority-payload-exit": [100],
  "priority-null-excluded": [],
  "priority-payload-nonmatching-label": [],
  "priority-payload-bounded-group": [100],
  "priority-null-bounded-group": [200],
  "retained-no-envelope": [],
} as const;

function cachedCase(fixture: ListRefreshCapture) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const page of fixture.pages)
    client.setQueryData(issuesListQueryKey(fixture.address, page.offset), page);
  client.setQueryData(
    ["user-state"],
    Object.fromEntries(
      fixture.pins.map((key) => [key, { pinned: true, last_read_seq: 0, dismissed: [], seq: 1 }])
    )
  );
  return client;
}

for (const [id, expectedOffsets] of Object.entries(CASES)) {
  test(`${id}: only the affected captured offset pages are selected`, async () => {
    const capture = await readListCapture();
    const fixture = capture.refresh.find((row) => row.id === id);
    expect(fixture, `missing real refresh capture ${id}`).toBeDefined();
    if (fixture === undefined) throw new Error(`missing real refresh capture ${id}`);
    expect(fixture.expectedOffsets, `${id}: capture must implement the declared state row`).toEqual(
      expectedOffsets
    );
    const client = cachedCase(fixture);
    try {
      // E25 derives the older-server reading from a real issue update, never from an invented
      // event. The original captured envelope remains unchanged on disk.
      const event =
        id === "E25" && fixture.event.type === "issue.updated"
          ? { ...fixture.event, payload: { ...fixture.event.payload, changed: undefined } }
          : fixture.event;
      const targets = eventRefreshTargets(event, fixture.login).filter(
        (target) => target.queryKey[0] === "issues-list"
      );
      const selected = client
        .getQueryCache()
        .findAll({ queryKey: ["issues-list"] })
        .filter((query) =>
          targets.some(
            (target) => target.when === undefined || target.when(query.state.data, query, client)
          )
        )
        .map((query) => query.queryKey[2])
        .sort((a, b) => Number(a) - Number(b));
      expect<readonly unknown[]>(selected, fixture.command).toEqual(expectedOffsets);
      expect(targets.every((target) => target.queryKey[0] !== "issues")).toBe(true);
      if (fixture.retained) {
        expect(event).toEqual(capture.retained.event);
        expect(Object.hasOwn(event, "issue_list")).toBe(false);
        expect(capture.retained.command).toContain("--capture-retained");
      } else if (event.issue_key !== null && event.type !== "user_state.updated") {
        expect(
          event.issue_list,
          `${id}: the real server's additive membership envelope`
        ).toBeDefined();
        expect(Object.hasOwn(event.issue_list!, "pinned")).toBe(false);
      }
      const missingEnvelopePriority =
        id.startsWith("E12") ||
        id.startsWith("priority-payload") ||
        id.startsWith("E36") ||
        id === "E37" ||
        id === "E38";
      if (missingEnvelopePriority) {
        expect(
          Object.hasOwn(event.issue_list!, "resolved_priority"),
          `${id}: the stored snapshot omits pending priority`
        ).toBe(false);
        expect(["issue.updated", "issue.created", "issue.closed"]).toContain(event.type);
        if (
          event.type === "issue.updated" ||
          event.type === "issue.created" ||
          event.type === "issue.closed"
        ) {
          expect(
            Object.hasOwn(event.payload, "resolved_priority"),
            `${id}: the full issue payload gives exact priority and placement`
          ).toBe(true);
        }
      } else if (id.startsWith("priority-null") || id === "E34-null") {
        expect(Object.hasOwn(event.issue_list!, "resolved_priority")).toBe(true);
        expect(event.issue_list!.resolved_priority).toBeNull();
      }
      if (fixture.sourceWrite !== undefined) {
        expect(id.startsWith("E39") || id.startsWith("E40") || id === "E41").toBe(true);
        const { parentBefore, childBefore, labelL, labelZ } = fixture.sourceWrite;
        expect(fixture.sourceWrite.method).toBe("POST");
        expect(fixture.sourceWrite.path).toBe(`/api/v1/issues/${parentBefore.key}/status-change`);
        expect(fixture.sourceWrite.input).toEqual({ status: "done", unlink_children: true });
        expect(parentBefore.priority).toBe(0);
        expect(parentBefore.resolved_priority).toBe(0);
        expect(parentBefore.parent).toBeNull();
        expect(childBefore.parent).toBe(parentBefore.key);
        expect(childBefore.priority).toBeNull();
        expect(childBefore.resolved_priority).toBe(0);
        expect(childBefore.labels).toContain(labelL);
        expect(childBefore.labels ?? []).not.toContain(labelZ);
        expect(labelL).not.toBe(labelZ);
        expect<DispatchEvent | undefined>(event).toEqual(
          fixture.sourceWrite.events.find((raw) => raw.id === event.id)
        );
        expect(Object.hasOwn(event.issue_list!, "resolved_priority")).toBe(false);
        if (id === "E41") {
          expect(event.type).toBe("child.removed");
          expect(event.issue_key).toBe(parentBefore.key);
          expect(event.payload).toEqual({ child_key: childBefore.key });
          expect(event.issue_list?.status).toBe(parentBefore.status);
          expect(event.issue_list?.labels).toEqual(parentBefore.labels ?? []);
          expect(event.issue_list?.assignee).toBe(parentBefore.assignee);
          expect(
            fixture.sourceWrite.events.some(
              (raw) =>
                raw.issue_key === parentBefore.key &&
                raw.id <= event.id &&
                (raw.type === "issue.created" ||
                  raw.type === "issue.updated" ||
                  raw.type === "issue.closed")
            )
          ).toBe(false);
          expect(
            fixture.pages
              .flatMap((page) => page.items ?? [])
              .some((row) => row.key === parentBefore.key)
          ).toBe(false);
          expect(fixture.after[0]?.items?.[0]?.key).toBe(parentBefore.key);
          // Closing the parent is a later status-change step; the removal snapshot still
          // holds its unchanged pre-close fields from the marked child-unlink transaction.
          const closed = fixture.sourceWrite.events.find(
            (raw) => raw.type === "issue.closed" && raw.issue_key === parentBefore.key
          );
          expect(closed).toBeDefined();
          if (closed?.type === "issue.closed") {
            expect(closed.id).toBeGreaterThan(event.id);
            expect(closed.payload.status).toBe("done");
            expect<number | null>(closed.payload.priority).toBe(parentBefore.priority);
            expect(closed.payload.parent).toBe(parentBefore.parent);
          }
        } else {
          expect(event.type).toBe("comment.created");
          expect(event.issue_key).toBe(childBefore.key);
          if (event.type === "comment.created") {
            expect(event.payload.body).toContain("Dispatch removed this issue from ");
            expect(Object.hasOwn(event.payload, "resolved_priority")).toBe(false);
          }
          const issueWrite = fixture.sourceWrite.events.find(
            (raw) => raw.type === "issue.updated" && raw.issue_key === childBefore.key
          );
          expect(issueWrite).toBeDefined();
          if (issueWrite?.type === "issue.updated") {
            expect(issueWrite.payload.parent).toBeNull();
            expect(issueWrite.payload.priority).toBeNull();
            expect(issueWrite.payload.resolved_priority).toBeNull();
            expect(Object.hasOwn(issueWrite.issue_list!, "resolved_priority")).toBe(false);
          }
        }
      } else if (
        !fixture.retained &&
        (event.type === "comment.created" ||
          event.type === "message.created" ||
          event.type === "ask.opened")
      ) {
        expect(
          Object.hasOwn(event.issue_list!, "resolved_priority"),
          `${id}: an ordinary post carries its stored priority, including a known null`
        ).toBe(true);
      }
      if (id === "E29" || id === "E30") {
        expect(event.type).toBe("comment.created");
        expect(event.issue_list?.status).toBe(id === "E29" ? "triage" : "todo");
      }
      if (id === "E31" || id === "E32" || id.startsWith("E40")) {
        const label = fixture.address.label[0]!;
        expect(event.issue_list?.labels.includes(label)).toBe(id === "E31" || id === "E40-L");
      }
      if (id.startsWith("E40")) {
        expect(fixture.address.priority).toEqual([]);
        expect(fixture.address.group).toBe("none");
        expect(fixture.address.sort).toBe("-updated");
        expect(fixture.address.label).toEqual([
          id === "E40-L" ? fixture.sourceWrite!.labelL : fixture.sourceWrite!.labelZ,
        ]);
        if (id === "E40-L") {
          expect(fixture.after[0]?.items?.[0]?.key).toBe(fixture.sourceWrite!.childBefore.key);
        }
      }
      if (id.startsWith("E33")) {
        expect(event.issue_list?.assignee).toBe(id === "E33-bob" ? fixture.login : "carol");
      }
      if (id === "E34-0") expect(event.issue_list?.resolved_priority).toBe(0);
      if (id.startsWith("E35")) {
        expect(fixture.pins.includes(event.issue_key!)).toBe(id === "E35-pinned");
      }
      if (id === "E37") {
        expect(event.notify).toBe(false);
        const held = fixture.pages[1]?.items?.find((row) => row.key === event.issue_key);
        expect(held?.resolved_priority).toBe(0);
        expect(
          fixture.after
            .flatMap((page) => page.items ?? [])
            .some((row) => row.key === event.issue_key)
        ).toBe(false);
      }
      if ((id === "E36-0" || id === "E36-2" || id === "E37") && event.type === "issue.updated") {
        expect(event.payload.resolved_priority).toBe(id === "E36-0" ? 0 : 2);
      }
      if (id === "E36-2") expect(selected).toEqual([]);
      if (id === "E38") {
        expect(fixture.address.priority).toEqual([]);
        if (event.type === "issue.updated") expect(event.payload.resolved_priority).toBe(0);
        expect(selected).toEqual([0, 100]);
        expect(fixture.pages[1]?.items?.some((row) => row.key === event.issue_key)).toBe(true);
        expect(fixture.after[0]?.items?.some((row) => row.key === event.issue_key)).toBe(true);
        expect(fixture.pages[2]?.items?.map((row) => row.key)).toEqual(
          fixture.after[2]?.items?.map((row) => row.key)
        );
      }
      if (id.startsWith("E12") && event.type === "issue.updated") {
        expect(event.notify).toBe(false);
        expect([...(event.payload.changed ?? [])].sort()).toEqual([
          "priority_from",
          "resolved_priority",
        ]);
      }
      if (event.type === "issue.claimed" || event.type === "issue.released") {
        expect(Object.hasOwn(event.payload, "changed")).toBe(false);
      }
      // Replacing only the selected pages must reconstruct BOTH loaded pages in v14 step 6,
      // including their boundaries. A first-page-only implementation fails this comparison.
      const reconstructed = fixture.pages.map((page) =>
        selected.includes(page.offset)
          ? fixture.after.find((after) => after.offset === page.offset)!
          : page
      );
      expect(reconstructed.map((page) => (page.items ?? []).map((row) => row.key))).toEqual(
        fixture.after.map((page) => (page.items ?? []).map((row) => row.key))
      );
      expect(
        reconstructed.map((page) =>
          (page.items ?? []).map((row) => ({
            key: row.key,
            title: row.title,
            status: row.status,
            labels: row.labels,
            assignee: row.assignee,
            priority: row.resolved_priority,
            claim: row.claim,
          }))
        )
      ).toEqual(
        fixture.after.map((page) =>
          (page.items ?? []).map((row) => ({
            key: row.key,
            title: row.title,
            status: row.status,
            labels: row.labels,
            assignee: row.assignee,
            priority: row.resolved_priority,
            claim: row.claim,
          }))
        )
      );
      if (id === "E31") {
        expect(fixture.expectedOffsets).toEqual([0, 100]);
        expect<string | null | undefined>(fixture.after[0]?.items?.[0]?.key).toBe(event.issue_key);
        expect(fixture.pages[1]?.items?.map((row) => row.key)).not.toEqual(
          fixture.after[1]?.items?.map((row) => row.key)
        );
      }
    } finally {
      client.clear();
    }
  });
}

test("E19 under a project filter: a pin outside the filtered project reads no page, one inside it every page", async () => {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === "E19")!;
  expect(fixture.event.type).toBe("user_state.updated");
  const pinnedProject = fixture.event.project!;
  const other = fixture.pages[0]!.visible_projects!.find((project) => project !== pinnedProject);
  expect(other, "a visible project other than the pin's").toBeDefined();
  const selected = (project: string) => {
    const client = cachedCase({ ...fixture, address: { ...fixture.address, project: [project] } });
    try {
      const targets = issuesListRefreshTargets(fixture.event, fixture.login);
      return client
        .getQueryCache()
        .findAll({ queryKey: ["issues-list"] })
        .filter((query) =>
          targets.some(
            (target) => target.when === undefined || target.when(query.state.data, query, client)
          )
        )
        .map((query) => query.queryKey[2])
        .sort((a, b) => Number(a) - Number(b));
    } finally {
      client.clear();
    }
  };
  expect(selected(other!)).toEqual([]);
  expect(selected(pinnedProject)).toEqual([0, 100, 200]);
});

test("inactive cached views are marked stale, not fetched; a project access change reaches every cached page", async () => {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === "E22")!;
  const client = cachedCase(fixture);
  let reads = 0;
  try {
    for (const page of fixture.pages)
      client.setQueryDefaults(issuesListQueryKey(fixture.address, page.offset), {
        queryFn: async () => {
          reads += 1;
          return page;
        },
      });
    refreshQueries(client, issuesListRefreshTargets(fixture.event, fixture.login));
    expect(reads).toBe(0);
    expect(
      client
        .getQueryCache()
        .findAll({ queryKey: ["issues-list"] })
        .every((query) => query.state.isInvalidated)
    ).toBe(true);
  } finally {
    client.clear();
  }
});

test("an issue event's routing keeps its original page boundaries as selected reads answer", async () => {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === "E3")!;
  const client = cachedCase(fixture);
  try {
    const target = issuesListRefreshTargets(fixture.event, fixture.login)[0]!;
    for (const page of fixture.pages) {
      const query = client
        .getQueryCache()
        .find({ queryKey: issuesListQueryKey(fixture.address, page.offset), exact: true })!;
      expect(target.when?.(query.state.data, query, client)).toBe(true);
      client.setQueryData(
        query.queryKey,
        fixture.after.find((after) => after.offset === page.offset)
      );
    }
  } finally {
    client.clear();
  }
});

test("E22/E26: an in-flight page uses the visibility of its arriving answer", async () => {
  const capture = await readListCapture();
  const access = capture.refresh.find((row) => row.id === "E22")!;
  const title = capture.refresh.find((row) => row.id === "E1")!;
  // Reverse the real access snapshots to model a grant in this unit transition; no event or
  // stored API fixture is rewritten. An earlier page saw only A, while this answer sees B too.
  const client = cachedCase({ ...access, pages: access.after });
  try {
    const target = issuesListRefreshTargets(title.event, title.login)[0]!;
    const first = client.getQueryCache().find({
      queryKey: issuesListQueryKey(access.address, 0),
      exact: true,
    })!;
    expect(target.when?.(first.state.data, first, client)).toBe(false);
    const answer = access.pages.find((page) => page.offset === 100)!;
    expect(answer.items?.some((row) => row.key === title.event.issue_key)).toBe(true);
    const key = issuesListQueryKey(access.address, 100);
    client.setQueryData(key, answer);
    const arrived = client.getQueryCache().find({ queryKey: key, exact: true })!;
    expect(target.when?.(answer, arrived, client)).toBe(true);
  } finally {
    client.clear();
  }
});

test("E39–E41 share one real unlink response without editing captured events", async () => {
  const capture = await readListCapture();
  const cases = capture.refresh.filter((fixture) => fixture.sourceWrite !== undefined);
  expect(cases.map((fixture) => fixture.id).sort()).toEqual([
    "E39-matching",
    "E39-nonmatching",
    "E40-L",
    "E40-Z",
    "E41",
  ]);
  const comments = cases.filter((fixture) => fixture.event.type === "comment.created");
  expect(comments).toHaveLength(4);
  for (const fixture of cases) {
    expect(fixture.sourceWrite).toEqual(cases[0]!.sourceWrite);
    expect(fixture.command).toContain(`POST ${fixture.sourceWrite!.path}`);
    expect(fixture.command).toContain('"unlink_children":true');
    expect(fixture.command).toContain("GET /api/v2/events?after=");
    expect(fixture.command).toContain(`P=${fixture.sourceWrite!.parentBefore.key}`);
    expect(fixture.command).toContain(`CHILD=${fixture.sourceWrite!.childBefore.key}`);
    expect<DispatchEvent | undefined>(fixture.event).toEqual(
      fixture.sourceWrite!.events.find((raw) => raw.id === fixture.event.id)
    );
  }
  for (const fixture of comments) expect(fixture.event).toEqual(comments[0]!.event);
});
