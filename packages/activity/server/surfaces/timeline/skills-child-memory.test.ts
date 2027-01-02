import { expect } from "bun:test";
import { inline, runOn, storeTest } from "../../sources/store-fixture.test-helper";
import { transcriptSubagentsQuery } from "./skills";

// The transcript child page's `loading` flag compares the parent's open-batch child rows with the
// children that have a committed row or a name. A form that copies the second list once for each
// element of the first needs memory in proportion to the product of the two counts, and the store
// refuses a read over its memory cap (ClickHouse error 241), so the child page fails for a parent
// with many children while a large load is open. This case sends the page query through the
// store reader, with the reader's own cap, for a parent with 20,000 open-batch children and 15,000
// committed ones: such a copy needs several times the cap there. The store makes the rows from one
// literal row, so the statement stays small.
const committedChildren = 15_000;
const openChildren = 20_000;
const inside = "toDateTime64('2025-05-01 00:35:00.000', 3, 'UTC')";

const children = (prefix: string, batch: number, count: number) =>
  `SELECT 'h' AS host, concat('${prefix}', leftPad(toString(n), 6, '0')) AS session_id,
    toInt32(${batch}) AS batch, CAST('parent' AS Nullable(String)) AS parent_session,
    CAST('runner' AS Nullable(String)) AS role, CAST(${inside} AS Nullable(DateTime64(3, 'UTC'))) AS started_at
  FROM values('z UInt8', 0) ARRAY JOIN range(${count}) AS n`;

storeTest(
  "the transcript child page of a parent with 20,000 open-batch and 15,000 committed children stays under the store's memory cap",
  async () => {
    const rows = await runOn(
      transcriptSubagentsQuery,
      {
        "transcripts.loads": inline("host String, batch Int32, loaded_at DateTime64(3, 'UTC')", [
          "('h', 1, '2025-05-01 01:00:00.000')",
        ]),
        "transcripts.sessions": `(SELECT 'h' AS host, 'parent' AS session_id, toInt32(1) AS batch,
      CAST(NULL AS Nullable(String)) AS parent_session, CAST('runner' AS Nullable(String)) AS role,
      CAST(${inside} AS Nullable(DateTime64(3, 'UTC'))) AS started_at
    FROM values('z UInt8', 0)
    UNION ALL ${children("done-", 1, committedChildren)}
    UNION ALL ${children("open-", 2, openChildren)})`,
        "transcripts.resets": inline(
          "host String, batch Int32, session_id String, raw_file String, scope Nullable(String)",
          ["('other', 1, 'none', 'none', NULL)"]
        ),
        "events.session_batches": inline("host String, batch Int32, session_id String", [
          "('other', 1, 'none')",
        ]),
        "events.session_invalidations": inline(
          "at DateTime64(3, 'UTC'), host String, session_id String",
          ["('2025-05-01 00:00:00.000', 'other', 'none')"]
        ),
      },
      {
        host: "h",
        session: "parent",
        child: "",
        observedAt: Date.parse("2025-05-01T02:00:00.000Z"),
        to: Date.parse("2025-05-01T01:30:00.000Z"),
        offset: 0,
        limit: 3,
      }
    );
    expect(
      rows.map(({ sessionId, total, transcript, loading, replaced, contradicts }) => [
        sessionId,
        total === null ? null : Number(total),
        transcript,
        loading,
        replaced,
        contradicts,
      ])
    ).toEqual([
      // The batch that holds the open rows is not committed, so the parent's page is loading.
      ["", committedChildren, "present", 1, 0, 0],
      ["done-000000", null, null, 0, 0, 0],
      ["done-000001", null, null, 0, 0, 0],
      ["done-000002", null, null, 0, 0, 0],
    ]);
  }
);
