import { expect, test } from "bun:test";
import { clock, dispatchEvidence, issuesEvidence, leadText, sessionsEvidence } from "./evidence";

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
    "https://dispatch.example.test",
    window
  );
  expect(evidence.links?.[0]?.label).toBe("DEMO-16: needs_review for legion#98153, see the run");
  expect(evidence.text).toContain("needs_review for legion#98153, see the run");
});

// Fails if a status change, which has no Dispatch item of its own, is left without a link, or if
// two changes of one issue give two links to the same page.
test("status changes link the issue's Dispatch page once, labelled with the new status in words", () => {
  const evidence = dispatchEvidence(
    statement("dispatch"),
    {
      rows: [
        marker(2, "DEMO-16", "issue.updated", "needs_review", "5T09:30:00.000"),
        marker(1, "DEMO-16", "issue.updated", "in_progress", "3T08:00:00.000"),
      ],
      truncated: false,
    },
    "https://dispatch.example.test",
    window
  );
  expect(evidence.links).toEqual([
    {
      kind: "dispatch",
      href: "https://dispatch.example.test/issues/DEMO-16",
      label: "DEMO-16 changed to needs review",
    },
  ]);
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
    "DEMO-16, “Ship the export”, is in progress. 2 of 4 issues are not done: DEMO-17 “Write the guide” (needs review). 1 is done. 1 has no recorded status."
  );
  expect(evidence.text).not.toContain("\n");
  expect(evidence.links).toEqual([
    { kind: "issue", issue: "DEMO-16", label: "DEMO-16 Ship the export" },
    { kind: "issue", issue: "DEMO-17", label: "DEMO-17 Write the guide" },
    { kind: "issue", issue: "DEMO-18", label: "DEMO-18" },
    { kind: "issue", issue: "DEMO-19", label: "DEMO-19 Old work" },
  ]);
  const led = issuesEvidence(statement("issues"), { rows, truncated: false }, true);
  expect(led.text).toBe("");
  expect(led.links).toHaveLength(4);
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
  expect(evidence.text).toBe(
    "Sessions: worker on DEMO-16 (Export work); and worker on DEMO-16 (session-2)."
  );
  expect(evidence.links).toHaveLength(2);
  const link = evidence.links?.[0];
  expect(link).toMatchObject({ kind: "transcript", label: "Worker, DEMO-16: Export work" });
  expect(evidence.links?.[1]).toMatchObject({ label: "Worker, DEMO-16: session-2" });
  const href = new URL(link && "href" in link ? link.href : "", "http://localhost");
  expect(href.pathname).toBe("/api/ask/transcript");
  expect(href.searchParams.get("session")).toBe("session-1");
  expect(href.searchParams.get("host")).toBe("host-a");
  expect(href.searchParams.getAll("root")).toEqual(["DEMO-16"]);
});

// Fails if the Dispatch part counts or explains its read instead of quoting events, or quotes
// them as raw kinds and ISO times instead of sentences with the tool's times.
test("the Dispatch part quotes events as sentences without counting its read", () => {
  const rows = Array.from({ length: 20 }, (_, index) => ({
    ...marker(index, "DEMO-3", "comment.created", `Comment ${index}`, "2T10:00:00.000"),
    total: 35,
  }));
  rows[0] = {
    ...marker(99, "DEMO-3", "issue.claimed", "issue.claimed", "2T11:00:00.000"),
    total: 35,
  };
  rows[2] = {
    ...marker(98, "DEMO-3", "issue.updated", "needs_review", "7T09:00:00.000"),
    total: 35,
  };
  const evidence = dispatchEvidence(statement("dispatch"), { rows, truncated: true }, "", window);
  expect(evidence.text).toBe(
    "A claim on DEMO-3 on 2 Jan at 11:00. A comment on DEMO-3 on 2 Jan at 10:00: “Comment 1”. DEMO-3 changed to needs review at 09:00. Dispatch links: not configured."
  );
  const skipped = dispatchEvidence(statement("dispatch"), { rows, truncated: true }, "", window, {
    quote: 1,
    skip: ["dispatch-99"],
  });
  expect(skipped.text).toStartWith("A comment on DEMO-3 on 2 Jan at 10:00");
});

// Fails if times are not written as the rest of the tool writes them.
test("times are a clock time on the window's last day and a date before it", () => {
  expect(clock(at("7T19:04:00.000"), window)).toBe("19:04");
  expect(clock(at("1T19:04:00.000"), window)).toBe("1 Jan, 19:04");
  expect(clock(Date.parse("2024-12-31T19:04:00.000Z"), window)).toBe("31 Dec 2024, 19:04");
});

// Fails if the first sentence does not answer with the issue's state, claims an open ask that a
// newer ask event answered, dates a status the issue no longer has, or claims a change is missing
// when the read could not see it.
test("the first sentence states each named issue with its open ask or its newest status change", () => {
  const issue = (issueKey: string, status: string | null) => ({
    issueKey,
    title: null,
    status,
    total: 2,
    doneTotal: 0,
    unknownTotal: 0,
    named: 1,
  });
  const issues = {
    rows: [issue("DEMO-16", "needs_review"), issue("DEMO-4", "blocked")],
    truncated: false,
  };
  const dispatch = (rows: Record<string, unknown>[]) => ({ rows, truncated: false });
  const asked = leadText(
    issues,
    dispatch([
      marker(3, "DEMO-16", "issue.updated", "needs_review", "5T09:30:00.000"),
      marker(2, "DEMO-16", "issue.updated", "in_progress", "3T08:00:00.000"),
      marker(1, "DEMO-4", "ask.opened", "Which queue drains first?", "7T19:04:00.000"),
    ]),
    ["DEMO-4", "DEMO-16"],
    window,
    true
  );
  expect(asked.text).toBe(
    "DEMO-4 is blocked: it has waited since 19:04 for an answer to “Which queue drains first?”. DEMO-16: needs review since 5 Jan, 09:30."
  );
  expect(asked.used).toEqual(["dispatch-1", "dispatch-3"]);
  const answered = leadText(
    issues,
    dispatch([
      marker(5, "DEMO-4", "ask.answered", "Queue A", "7T20:00:00.000"),
      marker(1, "DEMO-4", "ask.opened", "Which queue drains first?", "7T19:04:00.000"),
    ]),
    ["DEMO-4"],
    window,
    true
  );
  expect(answered.text).toBe("DEMO-4: blocked, since a time not recorded.");
  // A read that may miss a newer answer (cut short, or a window that ends before the data's end)
  // never calls the ask open.
  const partial = leadText(
    issues,
    dispatch([marker(1, "DEMO-4", "ask.opened", "Which queue drains first?", "7T19:04:00.000")]),
    ["DEMO-4"],
    window,
    false
  );
  expect(partial.text).toBe("DEMO-4: blocked, since a time not recorded.");
  expect(partial.used).toEqual([]);
  const moved = leadText(
    issues,
    dispatch([marker(6, "DEMO-16", "issue.updated", "in_progress", "5T09:30:00.000")]),
    ["DEMO-16", "DEMO-9"],
    window,
    true
  );
  expect(moved.text).toBe(
    "DEMO-16: needs review, since a time not recorded. DEMO-9 is not recorded in this selection."
  );
});
