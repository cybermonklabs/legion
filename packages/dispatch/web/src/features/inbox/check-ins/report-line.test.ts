import { expect, test } from "bun:test";
import type { MyReplyThreadRow } from "@legion/contracts";
import { replyRow } from "../../threads/replies-fixture";
import { drawnThreadGate } from "../list-row";
import { checkInReportLine } from "./report-line";

const CHECK_IN = {
  id: "check-in-1",
  mark: { kind: "", since: null },
  next_due_at: null,
  state: "active",
} as const;

function checkIn(firstLine: string, overrides: Partial<MyReplyThreadRow> = {}): MyReplyThreadRow {
  const row = replyRow("t", { check_in: CHECK_IN, ...overrides });
  return { ...row, reply: { ...row.reply, first_line: firstLine } };
}

test("a check-in row's words are the newest report's first line without its Overall label, in any of the label's forms", () => {
  for (const line of [
    "Overall: the proxy runs.",
    "**Overall:** the proxy runs.",
    "__Overall__: the proxy runs.",
    "  OVERALL :  the proxy runs.",
  ]) {
    expect(checkInReportLine(checkIn(line))?.line, line).toBe("the proxy runs.");
  }
  expect(checkInReportLine(checkIn("The proxy runs overall."))?.line).toBe(
    "The proxy runs overall."
  );
  expect(
    checkInReportLine(checkIn("Overall the rollout is stopped. Roll back now."))?.line,
    "a free answer shows its first sentence as written, as the pane's head does"
  ).toBe("Overall the rollout is stopped.");
});

test("a row has no report words where the thread has no check-in, is no comment thread, has no reply yet, the newest reply is a person's, or the report says nothing after its label", () => {
  expect(checkInReportLine(replyRow("t"))).toBeUndefined();
  expect(checkInReportLine(checkIn("Overall: runs.", { kind: "message" }))).toBeUndefined();
  const unanswered = checkIn("Overall: runs.");
  expect(
    checkInReportLine({ ...unanswered, reply: { ...unanswered.reply, id: unanswered.thread_id } })
  ).toBeUndefined();
  const person = checkIn("Overall: runs.");
  expect(
    checkInReportLine({
      ...person,
      reply: { ...person.reply, author: { id: "alice", kind: "user" } },
    })
  ).toBeUndefined();
  expect(checkInReportLine(checkIn("**Overall:**"))).toBeUndefined();
});

test("a row that carries the agent's newest message shows its sentence, its writer and its time after a person's reply", () => {
  const person = checkIn("What failed?");
  const agent = { ...person.reply, first_line: "**Overall:** the proxy runs." };
  const answered = {
    ...person,
    agent_reply: agent,
    reply: {
      ...person.reply,
      author: { id: "alice", kind: "user" },
      created_at: "2027-01-01T09:00:00Z",
      id: "comment-9",
    },
  };
  expect(checkInReportLine(answered)).toEqual({
    at: agent.created_at,
    author: agent.author,
    line: "the proxy runs.",
  });
});

test("a check-in thread draws an approval only once someone asked for it, and any other thread draws its approval as it stands", () => {
  const gate = (state: string) => [
    { approval: { carries_version: null, latest_version: 1, state }, artifact_id: "a1" },
  ];
  expect(
    drawnThreadGate(checkIn("Overall: runs.", { approval_gate: gate("draft") }))
  ).toBeUndefined();
  expect(
    drawnThreadGate(
      checkIn("Overall: runs.", {
        approval_gate: [{ approval: null, artifact_id: "a1" }],
      })
    )
  ).toBeUndefined();
  expect(drawnThreadGate(checkIn("Overall: runs.", { approval_gate: gate("requested") }))).toEqual(
    gate("requested")
  );
  expect(drawnThreadGate(replyRow("t", { approval_gate: gate("draft") }))).toEqual(gate("draft"));
});
