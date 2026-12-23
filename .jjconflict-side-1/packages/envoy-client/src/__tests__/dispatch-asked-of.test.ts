import { describe, expect, test } from "bun:test";
import { AskEventPayloadSchema, dispatchToolSpecs } from "@legion/contracts";
import { commandFlags } from "../dispatch-command";
import { useIssueUpdateCli } from "./issue-update-cli";

const { run, calls, patchBody, forget } = useIssueUpdateCli("dispatch-asked-of");

const ASSIGNEE = "bob@example.com";

function sentAssignee(): unknown {
  const body = patchBody();
  return "assignee" in body ? body.assignee : undefined;
}

describe("dispatch issue-update sets who the issue's asks wait on", () => {
  test("--assignee sends the person, and --clear-assignee sends null", async () => {
    const set = await run(["issue-update", "--issue", "DSP-1", "--assignee", ASSIGNEE]);

    expect(set.stderr).toBe("");
    expect(set.code).toBe(0);
    expect(calls()).toEqual(["GET /api/v1/issues/DSP-1", "PATCH /api/v1/issues/DSP-1"]);
    expect(sentAssignee()).toBe(ASSIGNEE);
    expect(set.stdout).toContain(`assignee -> ${ASSIGNEE}`);

    forget();
    const cleared = await run(["issue-update", "--issue", "DSP-1", "--clear-assignee"]);

    expect(cleared.stderr).toBe("");
    expect(cleared.code).toBe(0);
    expect(calls()).toEqual(["GET /api/v1/issues/DSP-1", "PATCH /api/v1/issues/DSP-1"]);
    expect(sentAssignee()).toBeNull();
    expect(cleared.stdout).toContain("assignee cleared");
  });

  test("--help names both flags", async () => {
    const { code, stdout, stderr } = await run(["issue-update", "--help"]);

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(stdout).toContain("--assignee");
    expect(stdout).toContain("--clear-assignee");
    expect(calls()).toEqual([]);
  });
});

const FORBIDDEN_FLAGS = ["asked-of", "asked_of", "ask-recipient", "addressee", "hand-on"];

test("no dispatch command has a flag that writes the person an ask waits on", () => {
  const offending: string[] = [];
  for (const spec of dispatchToolSpecs) {
    for (const flag of commandFlags(spec.name)) {
      const field = flag.replace(/^--(?:clear-|no-)?/, "");
      if (FORBIDDEN_FLAGS.includes(field)) offending.push(`${spec.name} ${flag}`);
    }
  }
  expect(offending).toEqual([]);
});

test("an ask.asked_of payload keeps its three hand-on fields", () => {
  const parsed = AskEventPayloadSchema.parse({
    opened_event_id: 12,
    question: "Which store do we keep?",
    asked_of: ASSIGNEE,
    asked_of_by: "alice@example.com",
    asked_of_at: "2026-11-02T09:00:00Z",
    thread_logins: ["alice@example.com", ASSIGNEE],
    waiting_on_person: ASSIGNEE,
  });

  expect(parsed).toMatchObject({
    asked_of: ASSIGNEE,
    asked_of_by: "alice@example.com",
    asked_of_at: "2026-11-02T09:00:00Z",
  });
  expect(parsed).not.toHaveProperty("waiting_on_person");

  expect(
    AskEventPayloadSchema.parse({
      opened_event_id: 13,
      asked_of: null,
      asked_of_by: "alice@example.com",
      asked_of_at: "2026-11-02T10:00:00Z",
    })
  ).toMatchObject({ asked_of: null, asked_of_by: "alice@example.com" });
});
