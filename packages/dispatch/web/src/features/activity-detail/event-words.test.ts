import { expect, test } from "bun:test";
import type { TimelineMark } from "@legion/contracts/dispatch-api-v2";
import type { DispatchEvent } from "../../api/types";
import { dispatchEventWords, markWords } from "./event-words";

const KEY = "OSSV-472";

function event(type: string, payload: object, issueKey: string | null = KEY): DispatchEvent {
  return {
    actor: { id: "sami", kind: "user" },
    created_at: "2026-12-30T05:37:00Z",
    id: 1,
    issue_key: issueKey,
    notify: false,
    payload,
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

function words(type: string, payload: object = {}, issueKey: string | null = KEY) {
  return dispatchEventWords(event(type, payload, issueKey), KEY);
}

function mark(kind: string, label: string): TimelineMark {
  return {
    at: "2026-12-30T05:37:00Z",
    author: "architect",
    author_kind: "agent",
    bucket: 0,
    href: null,
    id: `${kind}-1`,
    kind,
    label,
    truncated: false,
  };
}

test("a comment reads as its body in plain text, without links, emphasis, code, headings or quotes", () => {
  const body =
    "## Plan\n> **Keep** the [old queue](https://example.test/q) for `one`  __day__.\n> > Then\n\nstatus -> testing";
  expect(words("comment.created", { body })).toEqual({
    text: "Plan Keep the old queue for one day. Then status → testing",
    tone: "plain",
  });
  expect(words("comment.created", { body: "" })).toEqual({ text: "commented", tone: "plain" });
});

test("a status change reads as the move in Dispatch's status words, green when it reaches done", () => {
  const update = (status: string, changed: readonly string[], issueKey = KEY) =>
    words("issue.updated", { ...issueFields(), changed, status }, issueKey);
  expect(update("needs_review", ["status"])).toEqual({
    text: "moved to needs review",
    tone: "plain",
  });
  expect(update("done", ["status", "closed_at"])).toEqual({ text: "moved to done", tone: "done" });
  expect(update("testing", ["status"], "OSSV-1002")).toEqual({
    text: "moved OSSV-1002 to testing",
    tone: "plain",
  });
});

test("other changes of the issue read as what changed, and a change with no news is hidden", () => {
  const update = (changed: readonly string[] | undefined, fields: object = {}) =>
    words("issue.updated", { ...issueFields(), changed, ...fields });
  expect(update(["title"], { title: "Faster reads" })?.text).toBe(
    "renamed the issue: Faster reads"
  );
  expect(update(["status", "title"], { status: "testing", title: "Faster reads" })?.text).toBe(
    "moved to testing · renamed the issue: Faster reads"
  );
  expect(update(["assignee"], { assignee: "tewaro" })?.text).toBe("assigned to tewaro");
  expect(update(["priority"], { priority: 1 })?.text).toBe("priority P1");
  expect(update(["blocked_by"], { blocked_by: ["OSSV-1012"] })?.text).toBe("blocked by OSSV-1012");
  expect(update(["blocked_by"])?.text).toBe("no longer blocked");
  expect(update(["parent"], { parent: "OSSV-400" })?.text).toBe("moved under OSSV-400");
  expect(update(["rank"])).toBeNull();
  expect(update(["components", "route"])).toBeNull();
  expect(update(undefined)).toBeNull();
});

test("a child's move names the child and both statuses, green when it ends in done", () => {
  expect(
    words("child.status", { child_key: "OSSV-1002", from: "in_progress", to: "testing" })
  ).toEqual({
    text: "child OSSV-1002 in progress → testing",
    tone: "plain",
  });
  expect(words("child.status", { child_key: "OSSV-1002", from: "testing", to: "done" })).toEqual({
    text: "child OSSV-1002 testing → done",
    tone: "done",
  });
});

test("a result names its role, check and verdict, red when it failed and green when it passed", () => {
  const result = (fields: object) =>
    words("result.recorded", { check_block_id: "b-successor", ...fields });
  expect(result({ role: "tester", verdict: "fail" })).toEqual({
    text: "result: tester successor fail",
    tone: "bad",
  });
  expect(result({ role: "tester", verdict: "pass" })).toEqual({
    text: "result: tester successor pass",
    tone: "done",
  });
  expect(result({})).toEqual({ text: "result: successor", tone: "plain" });
});

test("questions read as asked, answered and closed, and an open question is red", () => {
  const question = "Which **queue** stays? See [the plan](dispatch://OSSV-472/plan)";
  expect(words("ask.opened", { answer: null, question })).toEqual({
    text: "asked: Which queue stays? See the plan",
    tone: "bad",
  });
  expect(
    words("ask.answered", {
      answer: { selected: ["Keep the old queue"], text: "For **one** day" },
      question,
    })
  ).toEqual({ text: "answered: Keep the old queue · For one day", tone: "plain" });
  expect(words("ask.answered", { answer: null, question })?.text).toBe(
    "answered: Which queue stays? See the plan"
  );
  expect(words("ask.resolved", { question })).toEqual({ text: "question closed", tone: "plain" });
});

test("the issue's own lifecycle reads in plain words, and a close is green", () => {
  expect(words("issue.closed")).toEqual({ text: "closed the issue", tone: "done" });
  expect(words("issue.created")).toEqual({ text: "created the issue", tone: "plain" });
  expect(words("issue.claimed", { reason: "claimed" })).toEqual({
    text: "claimed the issue",
    tone: "plain",
  });
  expect(words("issue.released", { reason: "released" })).toEqual({
    text: "released the issue",
    tone: "plain",
  });
  expect(words("issue.released", { reason: "closed" })).toBeNull();
  expect(words("issue.closed", {}, "OSSV-1002")).toEqual({
    text: "closed OSSV-1002",
    tone: "done",
  });
});

test("documents read as written, changed, approved or sent back, and an approval is green", () => {
  expect(words("artifact.approved", { name: "plan.md" })).toEqual({
    text: "approved a document: plan.md",
    tone: "done",
  });
  expect(words("artifact.changes_requested", { name: "spec.md" })).toEqual({
    text: "asked for changes to a document: spec.md",
    tone: "plain",
  });
  expect(words("artifact.created", { artifact: { name: "notes.md" } })?.text).toBe(
    "wrote a document: notes.md"
  );
  expect(words("artifact.version", { name: "notes.md" })?.text).toBe(
    "changed a document: notes.md"
  );
});

test("a message, the agents on the issue and any other kind read as their words", () => {
  expect(words("message.created", { body: "Boot the **images** -> return serial" })?.text).toBe(
    "message: Boot the images → return serial"
  );
  const holders = (roles: readonly string[]) =>
    words("issue.role_holders_changed", {
      holders: roles.map((role) => ({ recorded_at: "", role, session: "s" })),
      previous_holders: [],
    });
  expect(holders(["architect", "implementer", "architect"])?.text).toBe(
    "agents on it now: architect, implementer"
  );
  expect(holders([])?.text).toBe("agents on it now: none");
  expect(words("issue.label_pinned")).toEqual({ text: "issue label pinned", tone: "plain" });
  expect(words("pull_request.finalized", { number: 11516, state: "merged" })).toEqual({
    text: "merged #11516",
    tone: "done",
  });
});

const HIDDEN = [
  "comment.edited",
  "ask.edited",
  "message.edited",
  "artifact.human_edited",
  "block.repaired",
  "block.invalid",
  "handoff.recorded",
  "comment.anchor_refreshed",
  "ask.anchor_refreshed",
  "comment.delivery",
  "message.delivery",
  "role.undelivered",
  "thread.follower_added",
  "thread.follower_removed",
  "ask.follower_added",
  "ask.follower_removed",
  "subscription.remove_requested",
  "subscription.removed",
  "issue.pull_request_attribution_changed",
  "step.recorded",
  "plan.recorded",
  "milestone.recorded",
  "references.published",
  "decision.kept",
  "node.changed",
  "result.superseded",
  "ask.rewriting",
  "ask.rewrite_failed",
  "comment.answered",
  "message.answered",
  "message.accepted",
  "message.withdrawn",
  "check_in.changed",
  "check_in.reminded",
  "workflow.report.accepted",
  "workflow.task.changed",
  "workflow.task.github_readiness.changed",
  "workflow.wait.declared",
  "workflow.wait.acknowledged",
  "deploy.written",
  "merge_bot.group_recorded",
  "merge_window.stack_lending_changed",
  "user_state.updated",
  "user_agent_state.updated",
  "user_thread_state.updated",
  "controller.feed",
  "github_repository.invalidated",
  "project.created",
  "project.updated",
  "project.access_changed",
  "project.controller_changed",
  "access_group.changed",
  "priority.updated",
  "settings.repo_project.updated",
  "settings.project_default_assignee.updated",
  "settings.architecture_source.updated",
  "settings.spec_source.updated",
  "architecture.synced",
  "architecture.sync_failed",
  "event.withheld",
];

test("edits, block repairs, handoffs, anchors, deliveries, followers, attribution changes and bookkeeping are hidden", () => {
  for (const kind of HIDDEN) {
    expect([kind, words(kind, { body: "text", question: "text" })]).toEqual([kind, null]);
    expect([kind, markWords(mark(kind, "text"))]).toEqual([kind, null]);
  }
  expect(words("check.state_changed", checkState({ quiet: true, state: "yes" }))).toBeNull();
  expect(words("check.state_changed", checkState({ reason: "no_result", state: "no" }))).toBeNull();
  expect(words("check.state_changed", checkState({ reason: "fail", state: "no" }))).toEqual({
    text: "check successor fails",
    tone: "bad",
  });
});

test("a session's event reads with the same words and hiding as the issue's, from its label", () => {
  expect(
    markWords(mark("comment.created", "**Done** with [the fix](https://example.test)"))
  ).toEqual({
    text: "Done with the fix",
    tone: "plain",
  });
  expect(markWords(mark("issue.updated", "status -> in_progress"))).toEqual({
    text: "moved to in progress",
    tone: "plain",
  });
  expect(markWords(mark("issue.updated", "moved it to Needs review"))?.text).toBe(
    "moved it to Needs review"
  );
  expect(markWords(mark("child.status", "INFRA-9410 testing -> done"))).toEqual({
    text: "child INFRA-9410 testing → done",
    tone: "done",
  });
  expect(markWords(mark("result.recorded", "tester successor fail"))).toEqual({
    text: "result: tester successor fail",
    tone: "bad",
  });
  expect(markWords(mark("issue.role_holders_changed", "holders architect -> -"))?.text).toBe(
    "agents on it now: none"
  );
  expect(markWords(mark("issue.role_holders_changed", "holders - -> architect,tester"))?.text).toBe(
    "agents on it now: architect, tester"
  );
  expect(markWords(mark("ask.opened", "Is the quota per team?"))).toEqual({
    text: "asked: Is the quota per team?",
    tone: "bad",
  });
  expect(markWords(mark("issue.claimed", "claimed OSSV-472"))?.text).toBe("claimed the issue");
  expect(markWords(mark("artifact.approved", "plan.md"))?.tone).toBe("done");
  expect(markWords(mark("pull.opened", "opened #12"))?.text).toBe("pull opened: opened #12");
});

function issueFields() {
  return {
    assignee: null,
    blocked_by: [],
    key: KEY,
    labels: [],
    parent: null,
    priority: null,
    status: "in_progress",
    title: "Reads",
  };
}

function checkState(fields: object) {
  return {
    check: "b-successor",
    checks: [],
    reason: "",
    state: null,
    ...fields,
  };
}
