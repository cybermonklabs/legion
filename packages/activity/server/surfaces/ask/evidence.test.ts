import { expect, test } from "bun:test";
import {
  dispatchEvidence,
  issuesEvidence,
  sessionsEvidence,
  statusSinceText,
} from "./evidence";

const statement = (name: string) => ({ name, sql: "SELECT 1", params: {}, limit: 20 });
const window = { from: "2025-01-01T00:00:00.000Z", to: "2025-01-08T00:00:00.000Z" };
const at = (time: string) => Date.parse(`2025-01-0${time}Z`);

function marker(id: number, issueKey: string, kind: string, label: string, time: string) {
  return {
    issueKey,
    id: `dispatch-${id}`,
    at: at(time),
    kind,
    label,
    href: `dispatch://${issueKey}`,
    total: 1,
    named: issueKey === "DEMO-16" ? 1 : 0,
  };
}

// Fails if plain text loses characters that are not Markdown markup, such as "_" in a status or
// "#" in a pull request reference.
test("Dispatch labels keep underscores and number signs and drop only Markdown markup", () => {
  const evidence = dispatchEvidence(
    statement("dispatch"),
    {
      rows: [
        {
          issueKey: "DEMO-16",
          id: "dispatch-1",
          at: Date.parse("2025-01-02T00:00:00.000Z"),
          kind: "comment.created",
          label: "**needs_review** for legion#98153, see [the run](https://example.test/run)",
          href: "dispatch://DEMO-16/comment/00000000-0000-4000-8000-000000000001",
          total: 1,
          named: 0,
        },
      ],
      truncated: false,
    },
    "https://dispatch.example.test"
  );
  expect(evidence.links?.[0]?.label).toBe("DEMO-16: needs_review for legion#98153, see the run");
  expect(evidence.text).toContain("needs_review for legion#98153, see the run");
});

// Fails if the issues part lists rows line by line without sentences, drops the done and unknown
// counts, or leaves any row it read without a link.
test("the issues part answers in sentences, names the asked issue first and links every row", () => {
  const rows = [
    ["DEMO-16", "Ship the export", "in_progress", 1],
    ["DEMO-17", "Write the guide", "needs_review", 0],
    ["DEMO-18", null, null, 0],
    ["DEMO-19", "Old work", "done", 0],
  ].map(([issueKey, title, status, named]) => ({
    issueKey,
    title,
    status,
    total: 4,
    doneTotal: 1,
    unknownTotal: 1,
    named,
  }));
  const evidence = issuesEvidence(statement("issues"), { rows, truncated: false });
  expect(evidence.text).toBe(
    "DEMO-16, “Ship the export”, is in progress. Activity holds records of 4 issues in the selection: 2 not done and 1 done, and 1 with no recorded status. Not done: DEMO-17 “Write the guide” (needs review)."
  );
  expect(evidence.text).not.toContain("\n");
  expect(evidence.links).toEqual([
    { kind: "issue", issue: "DEMO-16", label: "DEMO-16: Ship the export" },
    { kind: "issue", issue: "DEMO-17", label: "DEMO-17: Write the guide" },
    { kind: "issue", issue: "DEMO-18", label: "DEMO-18" },
    { kind: "issue", issue: "DEMO-19", label: "DEMO-19: Old work" },
  ]);
});

// Fails if the sessions part names sessions without a role or an issue, or leaves a session row
// it read without a transcript link.
test("the sessions part names each session in a sentence and links every row", () => {
  const row = (sessionId: string, title: string | null) => ({
    issueKey: "DEMO-16",
    host: "host-a",
    sessionId,
    title,
    role: "worker",
    belongingFrom: at("2T00:00:00.000"),
    belongingTo: at("3T00:00:00.000"),
    evidence: "claim",
    total: 2,
  });
  const evidence = sessionsEvidence(
    statement("sessions"),
    { rows: [row("session-1", "Export work"), row("session-2", null)], truncated: false },
    window
  );
  expect(evidence.text).toContain("Export work, worker, on DEMO-16; session-2, worker, on DEMO-16");
  expect(evidence.links).toHaveLength(2);
  const link = evidence.links?.[0];
  expect(link).toMatchObject({ kind: "transcript", label: "DEMO-16 · Export work · host-a" });
  const href = new URL(link && "href" in link ? link.href : "", "http://localhost");
  expect(href.pathname).toBe("/api/ask/transcript");
  expect(href.searchParams.get("session")).toBe("session-1");
  expect(href.searchParams.get("host")).toBe("host-a");
  expect(href.searchParams.getAll("root")).toEqual(["DEMO-16"]);
});

// Fails if a truncated Dispatch part says it shows rows it does not quote, or quotes events as
// raw kinds and ISO times instead of sentences.
test("the Dispatch part says how many events it read and quotes events as sentences", () => {
  const rows = Array.from({ length: 20 }, (_, index) => ({
    ...marker(index, "DEMO-3", "comment.created", `Comment ${index}`, "2T10:00:00.000"),
    total: 35,
  }));
  rows[0] = { ...marker(99, "DEMO-3", "issue.claimed", "issue.claimed", "2T11:00:00.000"), total: 35 };
  const evidence = dispatchEvidence(statement("dispatch"), { rows, truncated: true }, "");
  expect(evidence.text).toStartWith(
    "35 recorded Dispatch events in the window. Comments, asks and documents come first, newest first. On DEMO-3 at 2025-01-02 11:00 UTC, a claim. On DEMO-3 at 2025-01-02 10:00 UTC, a comment: “Comment 1”."
  );
  expect(evidence.text).toContain("Activity read 20 of the 35 events");
  expect(evidence.text).not.toContain("are shown");
});

// Fails if "since when" gets no dated answer, calls a closed issue "issue.closed", or claims a
// change is missing when the read could not see it.
test("the status-since sentence dates the newest status change of each named issue", () => {
  const result = (rows: Record<string, unknown>[], truncated = false) => ({ rows, truncated });
  const changed = result([
    marker(3, "DEMO-16", "issue.updated", "needs_review", "5T09:30:00.000"),
    marker(2, "DEMO-16", "issue.updated", "in_progress", "3T08:00:00.000"),
    marker(1, "DEMO-3", "comment.created", "A comment", "6T08:00:00.000"),
  ]);
  expect(statusSinceText(changed, ["DEMO-16"], window)).toBe(
    "DEMO-16 changed to needs review at 2025-01-05 09:30 UTC, its newest status change in the window."
  );
  const closed = result([marker(4, "DEMO-16", "issue.closed", "issue.closed", "4T12:00:00.000")]);
  expect(statusSinceText(closed, ["DEMO-16"], window)).toContain("changed to closed at");
  expect(statusSinceText(changed, ["DEMO-3"], window)).toBe(
    "No status change of DEMO-3 is recorded in the window, from 2025-01-01 00:00 UTC to 2025-01-08 00:00 UTC."
  );
  const full = result(
    [marker(5, "DEMO-16", "issue.updated", "todo", "2T00:00:00.000")],
    true
  );
  expect(statusSinceText(full, ["DEMO-17"], window)).toBe(
    "Activity read only the first 1 status changes of the named issues, and none of them is a status change of DEMO-17."
  );
});
