import { expect, test } from "bun:test";
import { renderInbound } from "../delivery";
import { privateDispatchMatches, privateIssueSubjectParts } from "../private-dispatch";

const subject = "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed";
const wakeEvent = {
  id: 71,
  issue_key: "BB-1",
  project: "BB",
  seq: 1,
  type: "workflow.task.dependency_changed",
  actor: { kind: "system", id: "dispatch-task-dependency" },
  notify: false,
  quiet: true,
  payload: {},
};
const wake = {
  source: "dispatch",
  event_id: "dispatch-71",
  source_event_id: "71",
  trace_id: "dispatch-71",
  topic: subject,
  dedupe_key: "dispatch-71:dependency:BB-1",
  issued_at: 1,
  payload: JSON.stringify(wakeEvent),
};

test("private dependency frames retain their target and canonical receipt", () => {
  expect(privateDispatchMatches(subject, wake)).toBe(true);
  expect(privateDispatchMatches(subject.replace("private.BB", "private.AA"), wake)).toBe(false);
  expect(privateDispatchMatches(subject, { ...wake, event_id: "dispatch-72" })).toBe(false);
  expect(privateDispatchMatches(subject, { ...wake, trace_id: "dispatch-72" })).toBe(false);
  for (const more of [
    { source_issue: "AA-1" },
    { actor: { kind: "user", id: "alice" } },
    { payload: { source_issue: "AA-1" } },
  ]) {
    expect(
      privateDispatchMatches(subject, {
        ...wake,
        payload: JSON.stringify({ ...wakeEvent, ...more }),
      })
    ).toBe(false);
  }
  expect(
    renderInbound(JSON.stringify({ ...wake, event_id: "dispatch-72" }), "reader", subject).skip
  ).toBe(true);
});

test("an ordinary private issue subject names its wrapper's project before its key", () => {
  expect(
    privateIssueSubjectParts("private.BB.notifications.dispatch.issue.BB.BB-1.comment.created")
  ).toEqual({ project: "BB", issue: "BB-1", type: "comment.created" });
  expect(
    privateIssueSubjectParts("private.BB.notifications.dispatch.issue.BB-1.comment.created")
  ).toBeUndefined();
  expect(
    privateIssueSubjectParts("private.AA.notifications.dispatch.issue.BB.BB-1.comment.created")
  ).toBeUndefined();
  expect(
    privateIssueSubjectParts("private.*.notifications.dispatch.issue.BB.BB-1.comment.created")
  ).toBeUndefined();
  expect(
    privateIssueSubjectParts("private.B.notifications.dispatch.issue.B.B-1.comment.created")
  ).toBeUndefined();
});

test("ordinary private issue frames reject a subject without the project and a different payload owner", () => {
  const topic = "private.BB.notifications.dispatch.issue.BB.BB-1.comment.created";
  const event = {
    id: 71,
    issue_key: "BB-1",
    project: "BB",
    type: "comment.created",
    actor: { kind: "user", id: "alice" },
    payload: { id: "c-1" },
  };
  const item = { ...wake, topic, dedupe_key: "dispatch-71", payload: JSON.stringify(event) };
  expect(privateDispatchMatches(topic, item)).toBe(true);
  expect(
    privateDispatchMatches(topic, {
      ...item,
      payload: JSON.stringify({ ...event, project: "AA" }),
    })
  ).toBe(false);
  expect(
    privateDispatchMatches(topic, {
      ...item,
      payload: JSON.stringify({ ...event, issue_key: "BB-2" }),
    })
  ).toBe(false);
  const unscoped = topic.replace(".issue.BB.", ".issue.");
  const frame = { ...item, topic: unscoped };
  expect(privateDispatchMatches(unscoped, frame)).toBe(false);
  expect(renderInbound(JSON.stringify(frame), "reader", unscoped).skip).toBe(true);
});
