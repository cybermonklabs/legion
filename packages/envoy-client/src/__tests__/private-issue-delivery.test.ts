import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createConsumerDelivery } from "../consumer-delivery";
import { inboundInterestSubject, renderInbound } from "../delivery";
import { createDeliveryLedger } from "../delivery-ledger";
import { isFollowedMail } from "../host/follows";
import { privateEventSubjectParts } from "../private-dispatch";
import { interestSubject } from "../stream-topics";
import { SESSION } from "./consumer-session";

const example = JSON.parse(
  readFileSync(
    new URL(
      "../../../contracts/fixtures/dispatch-events/task-dependency-wake.json",
      import.meta.url
    ),
    "utf8"
  )
) as { topic: string; payload: string };
const subject = `private.TT.${example.topic}`;
const wakeEvent = JSON.parse(example.payload);
const wake = { ...example, topic: subject };
const stored = {
  source: "dispatch",
  event_id: "dispatch-71",
  source_event_id: "71",
  trace_id: "dispatch-71",
  dedupe_key: "dispatch-71",
  issued_at: 1,
};
const takes = (topic: string, frame: object) =>
  inboundInterestSubject(JSON.stringify(frame), topic) !== undefined;
const followsStored = (followed: string, topic: string) =>
  isFollowedMail([[followed, { since: 0 }]], {
    subject: interestSubject(topic),
    storedAtMs: 10_000,
  });

test("private dependency frames retain their target and canonical receipt", () => {
  expect(takes(subject, wake)).toBe(true);
  expect(takes(subject.replace("private.TT", "private.AA"), wake)).toBe(false);
  expect(takes(subject, { ...wake, event_id: "dispatch-72" })).toBe(false);
  expect(takes(subject, { ...wake, trace_id: "dispatch-72" })).toBe(false);
  for (const changed of [
    { source_issue: "AA-1" },
    { seq: 2 },
    { quiet: false },
    { notify: true },
    { actor: { kind: "user", id: "alice" } },
    { payload: { source: "AA-1" } },
    { actor: undefined },
  ]) {
    const payload = JSON.stringify({ ...wakeEvent, ...changed });
    expect(takes(subject, { ...wake, payload }), payload).toBe(false);
  }
  expect(
    renderInbound(JSON.stringify({ ...wake, event_id: "dispatch-72" }), "reader", subject).skip
  ).toBe(true);
});

test("an ordinary private issue subject names its wrapper's project before its key", () => {
  expect(
    privateEventSubjectParts("private.BB.notifications.dispatch.issue.BB.BB-1.comment.created")
  ).toEqual({ project: "BB", issue: "BB-1", document: undefined, type: "comment.created" });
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
  expect(
    privateEventSubjectParts("private.BB.notifications.dispatch.issue.BB.AA-7.comment.created")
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
  const item = { ...stored, topic, payload: JSON.stringify(event) };
  expect(takes(topic, item)).toBe(true);
  expect(
    takes(topic, {
      ...item,
      payload: JSON.stringify({ ...event, project: "AA" }),
    })
  ).toBe(false);
  expect(
    takes(topic, {
      ...item,
      payload: JSON.stringify({ ...event, issue_key: "BB-2" }),
    })
  ).toBe(false);
  const unscoped = topic.replace(".issue.BB.", ".issue.");
  const frame = { ...item, topic: unscoped };
  expect(takes(unscoped, frame)).toBe(false);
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
const recordTopic = "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded";
const recordEvent = {
  ...event,
  issue_key: "BB-1",
  type: "step.recorded",
  seq: 0,
  quiet: true,
  payload: { id: "node-1", issue: "BB-1", changed: ["result"] },
};
const frameOf = (topic: string, payload: object) => ({
  ...stored,
  topic,
  payload: JSON.stringify(payload),
});

test.each([
  ["project", projectTopic, projectEvent],
  ["document", documentTopic, documentEvent],
  ["issue", issueTopic, issueEvent],
])("a private %s event reaches a follower of its public topic", (_family, topic, payload) => {
  const frame = frameOf(topic, payload);
  expect(takes(topic, frame)).toBe(true);
  const { skip, envelope } = renderInbound(JSON.stringify(frame), "reader", topic);
  expect({ skip, event: envelope?.event_id }).toEqual({ skip: false, event: "dispatch-71" });
  const follows = (followed: string) => followsStored(followed, topic);
  const publicTopic = topic.slice("private.BB.".length);
  expect(follows(publicTopic)).toBe(true);
  expect(follows("notifications.dispatch.>")).toBe(true);
  expect(follows(publicTopic.replaceAll("BB", "AA"))).toBe(false);
});

test("a private record reaches a follower of its public topic, and only a controller shows it", () => {
  const follows = (followed: string) => followsStored(followed, recordTopic);
  for (const followed of [
    "notifications.dispatch.record.BB.BB-1.>",
    "notifications.dispatch.record.>",
    "notifications.dispatch.>",
  ]) {
    expect(follows(followed), followed).toBe(true);
  }
  for (const followed of [
    "notifications.dispatch.record.AA.>",
    "notifications.dispatch.record.BB.BB-2.>",
    "notifications.dispatch.issue.BB.BB-1.>",
  ]) {
    expect(follows(followed), followed).toBe(false);
  }
  const raw = JSON.stringify(frameOf(recordTopic, recordEvent));
  const shown = renderInbound(raw, "reader", recordTopic, undefined, { skipNothing: true });
  expect({ skip: shown.skip, event: shown.envelope?.event_id }).toEqual({
    skip: false,
    event: "dispatch-71",
  });
  expect(renderInbound(raw, "reader", recordTopic).skip).toBe(true);
});

test.each([
  ["public then private", [recordTopic.slice("private.BB.".length), recordTopic]],
  ["private then public", [recordTopic, recordTopic.slice("private.BB.".length)]],
])("a record stored on both lanes, %s, is handed over once", (_order, subjects) => {
  const handed: string[] = [];
  const settled: string[] = [];
  const ledger = createDeliveryLedger({
    host: {
      sessionID: () => SESSION,
      followedSubjects: () => [],
      showFailureNotice: async () => undefined,
      failureNoticeFailed: () => undefined,
      log: () => undefined,
      write: () => undefined,
    },
    now: () => 10_000,
  });
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    host: {
      deliver: (frame) => {
        handed.push(frame.subject);
        void ledger.recordDelivered(JSON.parse(frame.data));
        frame.done();
      },
      gap: () => undefined,
      log: () => undefined,
    },
    ledger,
    publish: (reply, body) => {
      if (body === "done" || body === "nak") settled.push(`${reply} ${body}`);
    },
    persist: () => true,
    now: () => 10_000,
    monotonic: () => 10_000,
    every: () => () => undefined,
  });
  delivery.setFollowed(["notifications.dispatch.record.BB.BB-1.>"]);
  for (const [index, subject] of subjects.entries()) {
    const headers: Record<string, string> = {
      "Envoy-Subject": subject,
      "Envoy-Stream-Seq": String(index + 1),
      "Envoy-Stream-Id": "stream-records",
      "Envoy-Delivered": "1",
      "Envoy-Stored-At": new Date(10_000).toISOString(),
    };
    delivery.receive({
      data: JSON.stringify(frameOf(subject, recordEvent)),
      reply: `_INBOX.records.${index + 1}`,
      headers: { get: (name) => headers[name] ?? "" },
    });
  }
  expect(handed).toEqual(subjects.slice(0, 1));
  expect(settled).toEqual(["_INBOX.records.1 done", "_INBOX.records.2 done"]);
});

test.each([
  ["another issue on a record's subject", recordTopic, { ...recordEvent, issue_key: "BB-2" }],
  ["another record on a record's subject", recordTopic, { ...recordEvent, type: "plan.recorded" }],
  ["another project", documentTopic, { ...documentEvent, project: "AA" }],
  ["another type", documentTopic, { ...documentEvent, type: "artifact.approved" }],
  ["no document", documentTopic, { ...documentEvent, artifact_id: null }],
  ["a document on the project's subject", projectTopic, { ...projectEvent, artifact_id: "a-1" }],
  ["an issue on the project's subject", projectTopic, { ...projectEvent, issue_key: "BB-1" }],
  [
    "an issue whose key names another project",
    issueTopic.replace("BB-1", "AA-7"),
    { ...issueEvent, issue_key: "AA-7" },
  ],
  [
    "a dependency wake on the project's subject",
    "private.BB.notifications.dispatch.project.BB.workflow.task.dependency_changed",
    { id: 71, issue_key: null, project: "BB", type: "workflow.task.dependency_changed" },
  ],
])("a private event frame of %s is refused", (_case, topic, payload) => {
  const frame = frameOf(topic, payload);
  expect(takes(topic, frame)).toBe(false);
  const shown = { skipNothing: true };
  expect(renderInbound(JSON.stringify(frame), "reader", topic, undefined, shown).skip).toBe(true);
});

const notices = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/relay-too-large-notice.json", import.meta.url),
    "utf8"
  )
) as { readonly cases: readonly { name: string; subject: string; notice: string }[] };
const tooLargeFrame = (topic: string, changed: object = {}, said: object = {}): object => {
  const written = notices.cases.find(({ name }) => name === "private full");
  if (written === undefined) throw new Error("the notice fixture holds no private full notice");
  const notice = JSON.parse(written.notice.replaceAll(written.subject, topic));
  const payload = JSON.stringify({ ...JSON.parse(notice.payload), ...said });
  return { ...notice, payload, ...changed };
};

test.each([issueTopic, projectTopic, documentTopic, recordTopic])(
  "the listener's notice of a message too large on %s is shown",
  (topic) => {
    for (const named of [topic, topic.slice("private.BB.".length)]) {
      const raw = JSON.stringify(tooLargeFrame(named));
      const { skip, content } = renderInbound(raw, "reader", topic);
      expect(skip, named).toBe(false);
      expect(content, named).toContain("a message too large to deliver:");
      expect(inboundInterestSubject(raw, topic), named).toBe(topic.slice("private.BB.".length));
    }
  }
);

const otherItem = issueTopic.replaceAll("BB-1", "BB-2");
const otherProject = issueTopic.replaceAll("BB", "AA");
test.each([
  [
    "another item's topic",
    issueTopic,
    tooLargeFrame(issueTopic, {}, { original_topic: otherItem }),
  ],
  [
    "another project's topic",
    issueTopic,
    tooLargeFrame(issueTopic, {}, { original_topic: otherProject }),
  ],
  ["an envelope of another item", issueTopic, tooLargeFrame(otherItem)],
  ["an envelope of another project", issueTopic, tooLargeFrame(otherProject)],
  ["no topic", issueTopic, tooLargeFrame(issueTopic, {}, { original_topic: undefined })],
  ["another reason", issueTopic, tooLargeFrame(issueTopic, {}, { reason: "expired" })],
  ["another key", issueTopic, tooLargeFrame(issueTopic, { dedupe_key: "envoy.too_large.71" })],
  ["another source", issueTopic, tooLargeFrame(issueTopic, { source: "agent" })],
  ["an event as its payload", issueTopic, { ...frameOf(issueTopic, issueEvent), source: "envoy" }],
  [
    "a subject whose wrapper names another project",
    "private.AA.notifications.dispatch.issue.BB.BB-1.issue.updated",
    tooLargeFrame("private.AA.notifications.dispatch.issue.BB.BB-1.issue.updated"),
  ],
])("a notice that names %s is refused on a private subject", (_case, topic, frame) => {
  expect(takes(topic, frame)).toBe(false);
  const shown = { skipNothing: true };
  expect(renderInbound(JSON.stringify(frame), "reader", topic, undefined, shown).skip).toBe(true);
});

const publicIssueTopic = issueTopic.slice("private.BB.".length);
const otherForms: [string, object, object][] = [
  ["no id of its event", {}, { event_id: undefined }],
  [
    "its own id as its source and no word that the event's id was cut",
    { source_event_id: "670403851897b35ab10cd46ca9457196" },
    { event_id: undefined },
  ],
  ["no source of its event", {}, { source: undefined }],
  ["a source that is not Dispatch", {}, { source: "github" }],
  ["no summary of its event", {}, { payload_summary: undefined }],
  ["no stream sequence", {}, { stream_seq: undefined }],
  ["a stream sequence as text", {}, { stream_seq: "4242" }],
  ["no size", {}, { size: undefined }],
  ["no frame size", {}, { frame_size: undefined }],
  ["no limit", {}, { max_payload: undefined }],
  ["an empty list of cut fields", {}, { cut: [] }],
  ["its public topic in its payload alone", {}, { original_topic: publicIssueTopic }],
  ["an id of another form", { event_id: "71", dedupe_key: "envoy.too_large.71" }, {}],
  ["another event as its source", { source_event_id: "dispatch-72" }, {}],
  ["no trace id", { trace_id: undefined }, {}],
  ["no time", { issued_at: undefined }, {}],
];
test.each(otherForms)("a notice with %s is not the listener's", (_what, changed, said) => {
  const frame = tooLargeFrame(issueTopic, changed, said);
  expect(takes(issueTopic, frame)).toBe(false);
  const shown = { skipNothing: true };
  const raw = JSON.stringify(frame);
  expect(renderInbound(raw, "reader", issueTopic, undefined, shown).skip).toBe(true);
});

const laterForms: [string, object, object][] = [
  ["a field that this client does not know", {}, { later_field: 1 }],
  ["another wording of its summary line", { payload_summary: "an event did not fit" }, {}],
];
test.each(laterForms)("a later listener's notice with %s is taken", (_what, changed, said) => {
  expect(takes(issueTopic, tooLargeFrame(issueTopic, changed, said))).toBe(true);
});

test.each([
  "private.AA.notifications.dispatch.project.BB.project.updated",
  "private.BB.notifications.dispatch.document.BB.artifact",
  "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
])("%s is no private event subject", (topic) => {
  expect(privateEventSubjectParts(topic)).toBeUndefined();
});
