import { describe, expect, test } from "bun:test";
import type { IssueReadV2 } from "@legion/contracts/dispatch-api-v2";
import { legionLines } from "../dispatch-commands/legion-state";

type Legion = NonNullable<IssueReadV2["legion"]>;
type State = NonNullable<Legion["state"]>;

const LABELED = ["legion"];

const STATE: State = {
  phase: "admitted",
  phase_since: "2027-01-01T10:00:00Z",
  phase_start_seen: false,
  roles: null,
  slot: null,
  waiting_line: null,
  blocked_by: null,
  needs: null,
  waiting_on: null,
};

function read(
  fields: Pick<IssueReadV2, "start_wait" | "start_hold_reason">,
  state: State | null = null,
  legion: Partial<Legion> = {},
  status: IssueReadV2["status"] = "todo"
): IssueReadV2 {
  const answer: Legion = {
    issue: "ACME-2",
    project: "ACME",
    configured: true,
    state,
    read: null,
    runs_revision: 0,
    ...legion,
  };
  return { key: "ACME-2", status, legion: answer, ...fields } as IssueReadV2;
}

describe("the line Legion of an issue's read", () => {
  const failed = { at: "2027-01-01T10:00:00Z", ok: false, error: "connection refused" };
  const inLine = { ...STATE, waiting_line: { place: 2, length: 5 } };
  const blocked = { ...STATE, blocked_by: ["ACME-1", "ACME-7"] };
  const asking = { ...STATE, phase: "held", waiting_on: { kind: "ask", ask: "ask-1" } };
  for (const [name, issue, want] of [
    [
      "no daemon",
      read({ start_wait: "daemon_not_configured" }),
      "has not started it: the project has no Legion daemon",
    ],
    [
      "a daemon that Dispatch cannot read",
      read({ start_wait: "daemon_unreachable" }, null, { read: failed }),
      "has not started it: Dispatch cannot read the project's Legion daemon: connection refused",
    ],
    [
      "named blockers",
      read({ start_wait: "dependency" }, blocked),
      "has not started it: it waits for ACME-1, ACME-7",
    ],
    [
      "a blocker that the read does not name",
      read({ start_wait: "dependency" }),
      "has not started it: it waits for its blockers",
    ],
    [
      "a place in the line",
      read({ start_wait: "capacity" }, inLine),
      "has not started it: it waits for a free place, as number 2 of 5 in the line",
    ],
    [
      "the line without a record",
      read({ start_wait: "capacity" }),
      "has not started it: it waits for a free place",
    ],
    [
      "the gate",
      read({ start_wait: "approval", start_hold_reason: "design_gate" }),
      "has not started it: it waits for the approval of its tree's design",
    ],
    [
      "a hold",
      read({ start_wait: "held", start_hold_reason: "tree_parked" }),
      "has not started it: the daemon holds it (tree_parked)",
    ],
    [
      "a wait without a reason",
      read({ start_wait: "awaiting_daemon" }),
      "has not started it: the daemon has reported no start, and Dispatch gives no reason for the wait",
    ],
    [
      "a running issue",
      read({}, STATE, {}, "in_progress"),
      "phase admitted since 2027-01-01T10:00:00Z",
    ],
    [
      "an issue that waits",
      read({}, { ...asking, blocked_by: ["ACME-1"] }, {}, "in_progress"),
      "phase held since 2027-01-01T10:00:00Z; it waits for ACME-1; it waits for ask (ask ask-1)",
    ],
    ["a read that failed", "unavailable", "unavailable"],
  ] as const) {
    test(name, () => {
      expect(legionLines(issue, ["cli", "Legion"])).toEqual([`Legion: ${want}`]);
    });
  }

  test("an issue that Legion does not work has no such line", () => {
    expect(legionLines(read({}), LABELED)).toEqual([]);
    expect(legionLines(read({}, null, {}, "done"), LABELED)).toEqual([]);
    expect(legionLines(read({}, null, { configured: false }), LABELED)).toEqual([]);
    expect(legionLines({ key: "ACME-2", status: "todo" } as IssueReadV2, LABELED)).toEqual([]);
  });

  test("an issue without the label legion has none for an earlier run", () => {
    const retired = [{ role: "implementer", state: "retired", in_turn: false }];
    expect(legionLines(read({}, STATE), ["cli"])).toEqual([]);
    expect(legionLines(read({}, { ...STATE, roles: retired }, {}, "in_progress"), [])).toEqual([]);
    expect(legionLines(read({}, STATE), LABELED)).toHaveLength(1);
    expect(legionLines(read({}, STATE, {}, "in_progress"), [])).toEqual([]);
    expect(legionLines(read({ start_wait: "capacity" }, STATE), [])).toHaveLength(1);
  });

  for (const [name, work] of [
    ["an agent", { roles: [{ role: "architect", state: "idle", in_turn: false }] }],
    ["a slot", { slot: 0 }],
    ["a place in the line", { waiting_line: { place: 1, length: 3 } }],
  ] as const) {
    test(`an issue without the label legion has one while Legion keeps ${name} for it`, () => {
      const state = { ...STATE, ...work, roles: "roles" in work ? [...work.roles] : null };
      expect(legionLines(read({}, state, {}, "in_progress"), [])).toHaveLength(1);
    });
  }
});
