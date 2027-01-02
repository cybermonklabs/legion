import { expect } from "bun:test";
import { cutSessionsSql } from "./cut-guard";
import { inline, quote, runOn, storeTest } from "./store-fixture.test-helper";

const observedAt = 1_900_000_000_000;

type SessionRow = { host: string; sessionId: string; reason: string };

storeTest(
  "the session check takes a late commit before the cut as the cut's, and refuses each reset and change of a batch the cut did not commit",
  async () => {
    const at = (offset: number) =>
      `fromUnixTimestamp64Milli(toInt64(${observedAt + offset}), 'UTC')`;
    const row = (...values: (string | number)[]) =>
      `(${values.map((v) => (typeof v === "number" ? String(v) : v === "NULL" || v.startsWith("from") ? v : quote(v))).join(", ")})`;
    // box-1 committed batch 1 early and batch 2 a millisecond before the cut, after any first look;
    // batch 3 commits after the cut and batch 4 not at all. box-2 committed its batch 3 early.
    const relations = {
      "transcripts.loads": inline("host String, batch Int32, loaded_at DateTime64(3, 'UTC')", [
        row("box-1", 1, at(-600_000)),
        row("box-1", 2, at(-1)),
        row("box-1", 3, at(1)),
        row("box-2", 3, at(-600_000)),
      ]),
      "transcripts.resets": inline(
        "host String, batch Int32, session_id String, scope Nullable(String)",
        [
          row("box-1", 1, "early-reset", "NULL"),
          row("box-1", 2, "late-reset", "NULL"),
          row("box-1", 3, "after-reset", "NULL"),
          row("box-1", 3, "usage", "usage"),
          row("box-1", 4, "open-reset", "NULL"),
          row("box-2", 3, "other-host", "NULL"),
        ]
      ),
      "transcripts.tool_calls": inline(
        "host String, session_id String, batch Int32, started_at Nullable(DateTime64(3, 'UTC'))",
        [
          row("box-1", "late-call", 2, at(-10)),
          row("box-1", "after-call", 3, at(-10)),
          row("box-1", "future-call", 3, at(5)),
          row("box-1", "nostart-call", 4, "NULL"),
        ]
      ),
      "transcripts.sessions": inline("host String, session_id String, batch Int32", [
        row("box-1", "late-row", 2),
        row("box-1", "after-row", 3),
        row("box-1", "open-row", 4),
      ]),
    };
    const keys: [string, string][] = [
      ["box-1", "early-reset"],
      ["box-1", "late-reset"],
      ["box-1", "after-reset"],
      ["box-1", "usage"],
      ["box-1", "open-reset"],
      ["box-2", "other-host"],
      ["box-1", "late-call"],
      ["box-1", "after-call"],
      ["box-1", "future-call"],
      ["box-1", "nostart-call"],
      ["box-1", "late-row"],
      ["box-1", "after-row"],
      ["box-1", "open-row"],
    ];
    const refused = (await runOn(
      cutSessionsSql({ toolCalls: true, sessionsLatest: true }),
      relations,
      {
        hosts: keys.map(([host]) => host),
        sessions: keys.map(([, session]) => session),
        observedAt,
      }
    )) as SessionRow[];
    expect(
      refused.map(({ host, sessionId, reason }) => `${host} ${sessionId} ${reason}`).sort()
    ).toEqual([
      "box-1 after-call unproven_call",
      "box-1 after-reset reset",
      "box-1 after-row newer_session_row",
      "box-1 nostart-call unproven_call",
      "box-1 open-reset reset",
      "box-1 open-row newer_session_row",
    ]);
  }
);
