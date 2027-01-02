/** @stack real the row writes two `check.state_changed` events into the stack's event log through
 *  its database and reads them back as the server serves the issue's event log, a read of the
 *  row's own write */
import type { CheckStateChangedEventPayload } from "@legion/contracts";

import { createIssue, createProject } from "./api";
import { historyEntries } from "./issue-page-m";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

const HEAD = "5e2d9c1b8a7f6e5d4c3b2a1f0e9d8c7b6a5f4e3d";

const CHECK_STATES = { id: "dispatch-check-states", kind: "system" } as const;

function stateAtHead(
  issue: string,
  serial: number,
  reading: Pick<CheckStateChangedEventPayload, "check" | "state" | "reason" | "ci_case">
): CheckStateChangedEventPayload {
  return {
    issue,
    check_artifact_id: null,
    repo: "acme/widgets",
    head: HEAD,
    pull_requests: [70],
    checks: ["k1", "k3"],
    check_version: 1,
    roles: [],
    results: [],
    serial,
    ...reading,
  };
}

// SLOW(>=2s): a fresh signed-in context's cold load of the issue page, which reads the issue and its event log.
test("the history in Details draws each check's state at a head, with its reason and CI case in words", async ({
  browser,
}) => {
  await createProject({ key: "ACME", name: "Acme" });
  const issue = await createIssue({ project: "ACME", title: "Widgets before merge" });
  const states = [
    stateAtHead(issue.key, 1, { check: "k1", ci_case: "", reason: "", state: "yes" }),
    stateAtHead(issue.key, 2, { check: "k3", ci_case: "failure", reason: "fail", state: "no" }),
  ];
  const values = states
    .map((payload, index) => `(${index + 1}, ${sqlLiteral(JSON.stringify(payload))}::jsonb)`)
    .join(", ");
  const seeded = await sql(`
    WITH bumped AS (
      UPDATE issues SET last_seq = last_seq + ${states.length}, last_event_at = now()
      WHERE key = ${sqlLiteral(issue.key)}
      RETURNING key, last_seq - ${states.length} AS before
    ), logged AS (
      INSERT INTO events (issue_key, seq, type, actor, payload, notify)
      SELECT bumped.key, bumped.before + seeded.n, 'check.state_changed',
             ${sqlLiteral(JSON.stringify(CHECK_STATES))}::jsonb, seeded.payload, false
      FROM bumped CROSS JOIN (VALUES ${values}) AS seeded(n, payload)
      RETURNING id, seq, payload->>'check' AS named
    ), delivered AS (
      INSERT INTO event_delivery_state (id, published_at) SELECT id, now() FROM logged
    )
    SELECT named FROM logged ORDER BY seq
  `);
  expect(seeded, `${issue.key}'s log took k1's state and then k3's`).toBe("k1\nk3");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    const rows = historyEntries(page);
    const head = `${HEAD} of acme/widgets#70`;
    const lines = [
      ["k1", `reported that check k1 reads yes at ${head}`],
      ["k3", `reported that check k3 reads no (a fail counts; its CI run failed) at ${head}`],
    ] as const;
    for (const [check, line] of lines) {
      await expect(
        rows.getByText(line, { exact: true }),
        `the history holds the line of check ${check}: "${line}"`
      ).toBeVisible();
    }
  } finally {
    await alice.close();
  }
});
