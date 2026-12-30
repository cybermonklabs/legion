import { expect, test } from "bun:test";
import { renderInbound } from "../delivery";
import { isFollowedMail } from "../host/follows";
import { privateDispatchMatches, privateEventSubjectParts } from "../private-dispatch";

const subject = "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed";
const wake = {
  source: "dispatch",
  event_id: "dispatch-71",
  source_event_id: "71",
  trace_id: "dispatch-71",
  topic: subject,
  dedupe_key: "dispatch-71:dependency:BB-1",
  issued_at: 1,
  payload: JSON.stringify({
    id: 71,
    issue_key: "BB-1",
    project: "BB",
    type: "workflow.task.dependency_changed",
  }),
};

test("private dependency frames retain their target and canonical receipt", () => {
  expect(privateDispatchMatches(subject, wake)).toBe(true);
  expect(privateDispatchMatches(subject.replace("private.BB", "private.AA"), wake)).toBe(false);
  expect(privateDispatchMatches(subject, { ...wake, event_id: "dispatch-72" })).toBe(false);
  expect(privateDispatchMatches(subject, { ...wake, trace_id: "dispatch-72" })).toBe(false);
  expect(
    privateDispatchMatches(subject, {
      ...wake,
      payload: JSON.stringify({
        id: 71,
        issue_key: "BB-1",
        project: "BB",
        type: "workflow.task.dependency_changed",
        source_issue: "AA-1",
      }),
    })
  ).toBe(false);
  expect(
    renderInbound(JSON.stringify({ ...wake, event_id: "dispatch-72" }), "reader", subject).skip
  ).toBe(true);
});

test("an ordinary private issue subject names its wrapper's project before its key", () => {
  expect(
    privateEventSubjectParts("private.BB.notifications.dispatch.issue.BB.BB-1.comment.created")
  ).toEqual({ project: "BB", issue: "BB-1", type: "comment.created" });
  expect(
    privateEventSubjectParts("private.BB.notifications.dispatch.issue.BB-1.comment.created")
  ).toBeUndefined();
  expect(
    privateEventSubjectParts("private.AA.notifications.dispatch.issue.BB.BB-1.comment.created")
  ).toBeUndefined();
  expect(
    privateEventSubjectParts("private.*.notifications.dispatch.issue.BB.BB-1.comment.created")
  ).toBeUndefined();
  expect(
    privateEventSubjectParts("private.B.notifications.dispatch.issue.B.B-1.comment.created")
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

const event = {
  id: 71,
  issue_key: null,
  artifact_id: null,
  project: "BB",
  seq: 4,
  actor: { kind: "user", id: "alice" },
  notify: true,
  created_at: "2026-11-02T10:00:00Z",
  sent_visibility: "private",
  sent_revision: 3,
};
const projectTopic = "private.BB.notifications.dispatch.project.BB.project.updated";
const projectEvent = { ...event, type: "project.updated", payload: { key: "BB" } };
const documentTopic = "private.BB.notifications.dispatch.document.BB.design.artifact.version";
const documentEvent = {
  ...event,
  artifact_id: "a-1",
  type: "artifact.version",
  payload: { artifact_id: "a-1", version: { number: 2 } },
};
const issueTopic = "private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated";
const issueEvent = {
  ...event,
  issue_key: "BB-1",
  type: "issue.updated",
  payload: { key: "BB-1", title: "Private", status: "todo" },
};
const frameOf = (topic: string, payload: object) => ({
  ...wake,
  topic,
  dedupe_key: "dispatch-71",
  payload: JSON.stringify(payload),
});

test.each([
  ["project", projectTopic, projectEvent],
  ["document", documentTopic, documentEvent],
  ["issue", issueTopic, issueEvent],
])("a private %s event reaches a follower of its public topic", (_family, topic, payload) => {
  const { sent_visibility: _visibility, sent_revision: _revision, ...unstamped } = payload;
  for (const body of [payload, unstamped]) {
    const frame = frameOf(topic, body);
    expect(privateDispatchMatches(topic, frame)).toBe(true);
    const { skip, envelope } = renderInbound(JSON.stringify(frame), "reader", topic);
    expect({ skip, event: envelope?.event_id }).toEqual({ skip: false, event: "dispatch-71" });
  }
  const follows = (followed: string) =>
    isFollowedMail([[followed, { since: 0 }]], { subject: topic, storedAtMs: 10_000 });
  const publicTopic = topic.slice("private.BB.".length);
  expect(follows(publicTopic)).toBe(true);
  expect(follows("notifications.dispatch.>")).toBe(true);
  expect(follows(publicTopic.replaceAll("BB", "AA"))).toBe(false);
});

test.each([
  ["another project", documentTopic, { ...documentEvent, project: "AA" }],
  ["another type", documentTopic, { ...documentEvent, type: "artifact.approved" }],
  ["no document", documentTopic, { ...documentEvent, artifact_id: null }],
  ["a document on the project's subject", projectTopic, { ...projectEvent, artifact_id: "a-1" }],
  ["an issue on the project's subject", projectTopic, { ...projectEvent, issue_key: "BB-1" }],
  [
    "a dependency wake on the project's subject",
    "private.BB.notifications.dispatch.project.BB.workflow.task.dependency_changed",
    { id: 71, issue_key: null, project: "BB", type: "workflow.task.dependency_changed" },
  ],
])("a private event frame of %s is refused", (_case, topic, payload) => {
  const frame = frameOf(topic, payload);
  expect(privateDispatchMatches(topic, frame)).toBe(false);
  expect(renderInbound(JSON.stringify(frame), "reader", topic).skip).toBe(true);
});

test.each([
  "private.AA.notifications.dispatch.project.BB.project.updated",
  "private.BB.notifications.dispatch.document.BB.artifact",
  "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
])("%s is no private event subject", (topic) => {
  expect(privateEventSubjectParts(topic)).toBeUndefined();
});
