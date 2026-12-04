/** The row writes two `check.state_changed` events into the stack's event log through its
 *  database, and the page reads them back from the server's issue event log: a read of the row's
 *  own write that depends on the server's read of its log. */
import type { CheckStateChangedEventPayload } from "@legion/contracts";

import { createIssue, createProject } from "./api";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

/** The head both states are read at: a commit as Git names it, 40 lowercase hex digits. */
const HEAD = "5e2d9c1b8a7f6e5d4c3b2a1f0e9d8c7b6a5f4e3d";

/** The system actor Dispatch appends every `check.state_changed` as. */
const CHECK_STATES = { id: "dispatch-check-states", kind: "system" } as const;

/** The state of one check of `issue` at `HEAD`, the head of acme/widgets#70, as the server writes
 *  it: the issue has no Verification document, so the payload names none. */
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

// The Activity tab draws a line for each check state the server reports at a head: the check, its
// state and the head with its pull request, and for a state other than yes the reason and the CI
// case in words. No Dispatch writer appends the event yet, so the row writes two into the issue's
// log as the server would: its next two seqs, its system actor, notify off.
// SLOW(>=2s): a fresh signed-in context's cold load of the issue page, which reads the issue and
// its events before the Activity tab draws a line.
test("the Activity tab draws each check's state at a head, with its reason and CI case in words", async ({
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
      INSERT INTO events (issue_key, seq, type, actor, payload, notify, published_at)
      SELECT bumped.key, bumped.before + seeded.n, 'check.state_changed',
             ${sqlLiteral(JSON.stringify(CHECK_STATES))}::jsonb, seeded.payload, false, now()
      FROM bumped CROSS JOIN (VALUES ${values}) AS seeded(n, payload)
      RETURNING seq, payload->>'check' AS named
    )
    SELECT named FROM logged ORDER BY seq
  `);
  expect(seeded, `${issue.key}'s log took k1's state and then k3's`).toBe("k1\nk3");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    const head = `${HEAD} of acme/widgets#70`;
    const lines = [
      ["k1", `reported that check k1 reads yes at ${head}`],
      ["k3", `reported that check k3 reads no (a fail counts; its CI run failed) at ${head}`],
    ] as const;
    for (const [check, line] of lines) {
      // Exact: the one element whose whole text is the line, so a line that is missing, or that
      // says anything else of the check, fails here.
      await expect(
        rows.getByText(line, { exact: true }),
        `the Activity tab holds the line of check ${check}: "${line}"`
      ).toBeVisible();
    }
  } finally {
    await alice.close();
  }
});
