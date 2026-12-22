import { beforeAll, expect, test } from "bun:test";
import {
  CHECK_CI_CASES_ENDED,
  CHECK_CI_CASES_NOT_ENDED,
  DELETED_POST_DELIVERY_ERROR,
} from "@legion/contracts";
import { issue } from "../../__tests__/issue-picks";
import type { DispatchEvent } from "../../api/types";
import { activityDescription } from "../activity/activity-model";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { eventDescription } from "./event-description";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The record an ask event's question is: the ask itself, on its issue. */
const ASK_SOURCE = { id: "ask-1", issue: "CORE-1", kind: "ask" } as const;

function commentEvent(type: "comment.reopened" | "comment.edited"): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-11T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      anchor: null,
      artifact_name: "spec",
      ask_id: null,
      author: { id: "alice", kind: "user" },
      body: "Updated wording",
      created_at: "2026-09-11T00:00:00Z",
      edited_at: null,
      id: "comment-1",
      issue_key: "CORE-1",
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
    },
    seq: 1,
    type,
  } as DispatchEvent;
}

function editedAskEvent(): Extract<DispatchEvent, { type: "ask.edited" }> {
  return {
    actor: { id: "session-1", kind: "session" },
    created_at: "2026-09-11T00:00:00Z",
    id: 2,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      anchor: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      answer: null,
      author: { id: "session-1", kind: "session" },
      created_at: "2026-09-10T00:00:00Z",
      edited_at: "2026-09-11T00:00:00Z",
      edited_by: { id: "session-1", kind: "session" },
      id: "ask-1",
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      previous: { multiple: false, options: [], question: "Draft?", urgency: "med" },
      question: "Publish?",
      state: "open",
      urgency: "med",
    },
    seq: 2,
    type: "ask.edited",
  };
}

test("eventDescription labels a reopened comment", () => {
  expect(eventDescription(commentEvent("comment.reopened"))).toEqual(["Comment reopened"]);
});

test("eventDescription labels an edited comment", () => {
  expect(eventDescription(commentEvent("comment.edited"))).toEqual(["Comment edited"]);
});

test("a recorded deploy names its program and build without claiming a check passed", () => {
  const payload = {
    repo: "acme/widgets",
    program: "worker",
    commit: "c".repeat(40),
    deployed_at: "2026-10-25T00:00:00Z",
    source: "route" as const,
  };
  const recorded: DispatchEvent = {
    ...commentEvent("comment.edited"),
    type: "deploy.recorded",
    payload,
  };
  expect(eventDescription(recorded)).toEqual([
    `Recorded a deploy of worker in acme/widgets at ${payload.commit}, deployed ${payload.deployed_at}.`,
  ]);
  expect(activityDescription(recorded)).toEqual([
    `recorded a deploy of worker in acme/widgets at ${payload.commit}, deployed ${payload.deployed_at}.`,
  ]);
});

const closedPullRequest: Extract<DispatchEvent, { type: "issue.pull_request_closed" }> = {
  actor: { id: "pull-request-close", kind: "system" },
  created_at: "2026-09-19T00:00:00Z",
  id: 91,
  issue_key: "CORE-1",
  notify: false,
  payload: {
    repo: "acme/widgets",
    number: 42,
    url: "https://github.com/acme/widgets/pull/42",
    rule: "done",
    status: "done",
    since: "2026-09-10T12:00:00Z",
    comment_id: 123,
    comment_url: "https://github.com/acme/widgets/pull/42#issuecomment-123",
  },
  seq: 4,
  type: "issue.pull_request_closed",
};

test("both event views name the closed pull request and why Dispatch closed it", () => {
  const { since } = closedPullRequest.payload;
  const link = {
    prose: "[acme/widgets#42](https://github.com/acme/widgets/pull/42)",
    source: undefined,
    taskComments: WHOLE_TEXT,
    tree: undefined,
  };
  for (const [rule, status, reason] of [
    ["done", "done", `its issue had been done since ${since}`],
    ["backlog", "backlog", `its issue had been in backlog since ${since}`],
    ["idle", "in_progress", "nobody changed it for 7 days"],
  ] as const) {
    const closed = {
      ...closedPullRequest,
      payload: { ...closedPullRequest.payload, rule, status },
    };
    expect(eventDescription(closed)).toEqual(["Closed pull request ", link, `: ${reason}`]);
    expect(activityDescription(closed)).toEqual(["closed pull request ", link, `: ${reason}`]);
  }
});

test("both event views explain attribution moves and keep retained events readable", () => {
  for (const reason of [undefined, 'the body\'s trailer "Dispatch: CORE-2"']) {
    for (const endpoints of [
      { from: "CORE-1", to: "CORE-2" },
      { from: null, to: "CORE-2" },
      { from: "CORE-1", to: null },
    ]) {
      const moved: Extract<DispatchEvent, { type: "issue.pull_request_attribution_changed" }> = {
        ...closedPullRequest,
        actor: { kind: "system", id: "delivery-attribution" },
        type: "issue.pull_request_attribution_changed",
        payload: {
          repo: "acme/widgets",
          number: 42,
          url: "https://github.com/acme/widgets/pull/42",
          ...endpoints,
          source: "title_body",
          ...(reason === undefined ? {} : { reason }),
        },
      };
      const movement = `from ${endpoints.from ?? "no issue"} to ${endpoints.to ?? "no issue"}, decided by title_body${reason === undefined ? "" : `: ${reason}`}`;
      expect(eventDescription(moved)).toEqual([`Pull request acme/widgets#42 moved ${movement}`]);
      expect(activityDescription(moved)).toEqual([
        `moved pull request acme/widgets#42 ${movement}`,
      ]);
    }
  }
});

test("a close line escapes its link label and keeps an unsafe URL as plain text", () => {
  const closed = {
    ...closedPullRequest,
    payload: { ...closedPullRequest.payload, repo: "acme/[a](b)\\c" },
  };
  expect(activityDescription(closed)).toEqual([
    "closed pull request ",
    {
      prose: "[acme/\\[a\\]\\(b\\)\\\\c#42](https://github.com/acme/widgets/pull/42)",
      source: undefined,
      taskComments: WHOLE_TEXT,
      tree: undefined,
    },
    ": its issue had been done since 2026-09-10T12:00:00Z",
  ]);
  for (const url of [
    "https://github.com.example.com/acme/widgets/pull/42",
    "https://github.com/acme/widgets/pull/42) [other](https://example.com",
  ]) {
    expect(activityDescription({ ...closed, payload: { ...closed.payload, url } })).toEqual([
      "closed pull request acme/[a](b)\\c#42: its issue had been done since 2026-09-10T12:00:00Z",
    ]);
  }
});

// A result's role is the one the recording session holds on the issue it recorded on, and empty
// where it holds none there. The line names that issue in place of a role named "", and a
// person, who holds no role, reads as a person. The Activity tab's line: activity-model.test.ts.
test("eventDescription says a session or a person with no role recorded with no role of the issue", () => {
  const payload = {
    result_id: "res-1",
    issue: "CORE-9",
    check_issue: "CORE-1",
    check_artifact_id: "artifact-1",
    check_block_id: "k1",
    check_version: 1,
    when: "before_merge" as const,
    verdict: "pass" as const,
    role: "tester",
    commit_sha: "1".repeat(40),
  };
  const recorded = (role: string, actor: DispatchEvent["actor"]): DispatchEvent => ({
    ...commentEvent("comment.edited"),
    actor,
    type: "result.recorded",
    payload: { ...payload, role },
  });
  const session = { id: "ses-none", kind: "session" } as const;
  const person = { id: "alice", kind: "user" } as const;

  expect(eventDescription(recorded("tester", session))).toEqual([
    `Check k1 passed at ${payload.commit_sha}, recorded by tester on CORE-9`,
  ]);
  expect(eventDescription(recorded("", session))).toEqual([
    `Check k1 passed at ${payload.commit_sha}, recorded by a session with no role of CORE-9`,
  ]);
  expect(eventDescription(recorded("", person))).toEqual([
    `Check k1 passed at ${payload.commit_sha}, recorded by a person with no role of CORE-9`,
  ]);
});

// A could_not_run result is a run that did not finish, which the line says in words and never
// as a fail; one that names its request reads the same, since the request is no part of the line.
test("eventDescription says a check could not run, never that it failed", () => {
  const event: DispatchEvent = {
    ...commentEvent("comment.edited"),
    actor: { id: "ses-tester", kind: "session" },
    type: "result.recorded",
    payload: {
      result_id: "res-2",
      issue: "CORE-1",
      check_issue: "CORE-1",
      check_artifact_id: "artifact-1",
      check_block_id: "k1",
      check_version: 1,
      when: "before_merge",
      verdict: "could_not_run",
      role: "tester",
      commit_sha: "1".repeat(40),
      request_id: "step/0ff864dd-db8d-5414-a33b-b9edaf2d05bd",
    },
  };
  expect(eventDescription(event)).toEqual([
    `Check k1 could not run at ${"1".repeat(40)}, recorded by tester`,
  ]);
});

// The daemon's attestation is a line of the issue's log: which step of which task attested which
// task's work, its verdict and the head it read.
test("eventDescription names an attestation's step, task, verdict and head", () => {
  const event: DispatchEvent = {
    ...commentEvent("comment.edited"),
    actor: { id: "legion-daemon:CORE", kind: "session" },
    type: "attestation.recorded",
    payload: {
      generation: 1,
      task: "a",
      attester: "c",
      place: 2,
      step: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd",
      entry: 1,
      attempt: 1,
      source_head: "a".repeat(40),
      read_head: "c".repeat(40),
      verdict: "pass",
      report: null,
    },
  };
  expect(eventDescription(event)).toEqual([`Task c step 2 attested a: pass at ${"c".repeat(40)}`]);
});

test("eventDescription labels an edited ask with its new question", () => {
  // The question is a part of its own, which the one reader draws (`SentenceParts`): the line
  // never carries the question's source.
  expect(eventDescription(editedAskEvent())).toEqual([
    "Ask edited: ",
    { prose: "Publish?", source: ASK_SOURCE, taskComments: WHOLE_TEXT, tree: undefined },
  ]);
});

test("eventDescription hands an ask's question the tree its event carries", () => {
  const tree = { content: [], type: "doc" };
  expect(eventDescription({ ...editedAskEvent(), trees: { "payload.question": tree } })).toEqual([
    "Ask edited: ",
    { prose: "Publish?", source: ASK_SOURCE, taskComments: WHOLE_TEXT, tree },
  ]);
});

// The line of a deleted post's event says who deleted it, where its body would be. The read of
// the event takes the body out and stamps the marks in its place (`api/events.go`); this payload
// keeps its body beside the marks, so only the line's own reading of them keeps the words off.
// The delete's own event reads the same, and a payload that carries the time alone says the post
// is deleted and names nobody.
test("eventDescription reads a deleted post's events as who deleted it, with no part of its body", () => {
  const alice = { id: "alice", kind: "user" } as const;
  const post = (type: DispatchEvent["type"], marks: Record<string, unknown>): DispatchEvent =>
    ({
      actor: alice,
      created_at: "2026-09-11T00:00:00Z",
      id: 5,
      issue_key: "CORE-1",
      notify: false,
      payload: {
        author: alice,
        body: "Ship it on Friday.",
        id: "post-1",
        issue_key: "CORE-1",
        ...marks,
      },
      seq: 5,
      type,
    }) as DispatchEvent;
  const deleted = { deleted_at: "2026-09-11T01:00:00Z", deleted_by: alice };

  for (const [type, kind] of [
    ["comment.created", "Comment"],
    ["comment.answered", "Comment"],
    ["comment.deleted", "Comment"],
    ["message.created", "Message"],
    ["message.answered", "Message"],
    ["message.deleted", "Message"],
  ] as const) {
    expect({ type, line: eventDescription(post(type, deleted)) }).toEqual({
      type,
      line: [`${kind} deleted by `, { actor: alice }],
    });
  }
  expect(eventDescription(post("comment.created", { deleted_at: deleted.deleted_at }))).toEqual([
    "Comment deleted",
  ]);
  expect(eventDescription(post("message.deleted", { deleted_at: deleted.deleted_at }))).toEqual([
    "Message deleted",
  ]);
  // The same payload with no marks is a post that stands, and its line is its body, a part of its
  // own that the one reader draws (`SentenceParts`).
  expect(eventDescription(post("message.created", {}))).toEqual([
    {
      prose: "Ship it on Friday.",
      source: { id: "post-1", issue: "CORE-1", kind: "message" },
      taskComments: WHOLE_TEXT,
      tree: undefined,
    },
  ]);
});

function answeredAskEvent(
  previousAnswer?: Extract<DispatchEvent, { type: "ask.answered" }>["payload"]["previous_answer"]
): Extract<DispatchEvent, { type: "ask.answered" }> {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-11T00:00:00Z",
    id: 3,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      anchor: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      answer: { at: "2026-09-11T00:00:00Z", selected: ["Hold"], text: null, user: "alice" },
      author: { id: "session-1", kind: "session" },
      created_at: "2026-09-10T00:00:00Z",
      edited_at: null,
      id: "ask-1",
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Publish?",
      state: "answered",
      urgency: "med",
      ...(previousAnswer === undefined ? {} : { previous_answer: previousAnswer }),
    },
    seq: 3,
    type: "ask.answered",
  };
}

test("eventDescription says an answer changed when it replaced an earlier one", () => {
  const question = {
    prose: "Publish?",
    source: ASK_SOURCE,
    taskComments: WHOLE_TEXT,
    tree: undefined,
  };
  expect(eventDescription(answeredAskEvent())).toEqual(["Ask answered: ", question]);
  expect(
    eventDescription(
      answeredAskEvent({
        at: "2026-09-10T12:00:00Z",
        selected: ["Ship"],
        text: null,
        user: "alice",
      })
    )
  ).toEqual(["Answer changed: ", question]);
});

test("eventDescription labels a malformed decision", () => {
  const event: Extract<DispatchEvent, { type: "block.invalid" }> = {
    actor: { id: "session-1", kind: "session" },
    created_at: "2026-09-13T17:00:00Z",
    id: 3,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      block_id: "ask-block",
      version: 3,
      reason: 'ask block "ask-block" has an option without a label',
      disturbed_by: { id: "session-1", kind: "session" },
    },
    seq: 3,
    type: "block.invalid",
  };

  expect(eventDescription(event)).toEqual([
    'marked decision ask-block malformed: ask block "ask-block" has an option without a label',
  ]);
});

test("eventDescription reads a refused ci_check as the check's refusal", () => {
  const event: Extract<DispatchEvent, { type: "block.invalid" }> = {
    actor: { id: "session-1", kind: "session" },
    created_at: "2026-09-13T17:01:00Z",
    id: 4,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      block_id: "k1",
      version: 4,
      reason: "a check proved by CI carries no run",
      disturbed_by: { id: "session-1", kind: "session" },
      block_type: "check",
    },
    seq: 4,
    type: "block.invalid",
  };

  expect(eventDescription(event)).toEqual([
    "refused check k1: a check proved by CI carries no run",
  ]);
});

test("eventDescription names an added artifact", () => {
  const event: Extract<DispatchEvent, { type: "artifact.created" }> = {
    actor: { id: "session-1", kind: "session" },
    created_at: "2026-09-15T00:00:00Z",
    id: 4,
    issue_key: "OPS-52",
    notify: false,
    payload: {
      artifact: {
        created_at: "2026-09-15T00:00:00Z",
        created_by: { id: "session-1", kind: "session" },
        id: "artifact-1",
        issue_key: "OPS-52",
        kind: "doc",
        name: "cu-update-2026-09-15.md",
        primary: false,
        project: "OPS",
        ref_key: "OPS-52/cu-update-2026-09-15-md",
        session_id: null,
        slug: "cu-update-2026-09-15-md",
        versions: [],
      },
    },
    seq: 4,
    type: "artifact.created",
  };

  expect(eventDescription(event)).toEqual(["Added cu-update-2026-09-15.md"]);
});

test("eventDescription names a saved artifact version", () => {
  const event: Extract<DispatchEvent, { type: "artifact.version" }> = {
    actor: { id: "session-1", kind: "session" },
    created_at: "2026-09-15T00:00:00Z",
    id: 5,
    issue_key: "OPS-52",
    notify: false,
    payload: {
      artifact_id: "artifact-1",
      name: "cu-update-2026-09-15.md",
      version: {
        authors: [{ id: "session-1", kind: "session" }],
        created_at: "2026-09-15T00:00:00Z",
        named: false,
        number: 2,
        summary: null,
      },
    },
    seq: 5,
    type: "artifact.version",
  };

  expect(eventDescription(event)).toEqual(["Saved cu-update-2026-09-15.md v2"]);
});

test("eventDescription names the document and version of a review", () => {
  const approved: Extract<DispatchEvent, { type: "artifact.approved" }> = {
    actor: { id: "person@example.com", kind: "user" },
    created_at: "2026-09-15T00:00:00Z",
    id: 6,
    issue_key: "OPS-52",
    notify: true,
    payload: {
      actor: { id: "person@example.com", kind: "user" },
      artifact_id: "artifact-1",
      ask_id: null,
      name: "spec.md",
      reason: null,
      version: 4,
    },
    seq: 6,
    type: "artifact.approved",
  };
  const changesRequested: Extract<DispatchEvent, { type: "artifact.changes_requested" }> = {
    actor: { id: "person@example.com", kind: "user" },
    created_at: "2026-09-16T00:00:00Z",
    id: 7,
    issue_key: "OPS-52",
    notify: true,
    payload: {
      actor: { id: "person@example.com", kind: "user" },
      artifact_id: "artifact-1",
      ask_id: null,
      name: "spec.md",
      reason: "Name the rollback step.",
      version: 5,
    },
    seq: 7,
    type: "artifact.changes_requested",
  };

  expect(eventDescription(approved)).toEqual(["Approved spec.md v4"]);
  expect(eventDescription(changesRequested)).toEqual(["Changes requested on spec.md v5"]);
});

test("eventDescription names the phase and version of a recorded handoff", () => {
  const event: Extract<DispatchEvent, { type: "handoff.recorded" }> = {
    actor: { id: "session-1", kind: "session" },
    created_at: "2026-10-26T00:00:00Z",
    id: 6,
    issue_key: "OPS-52",
    notify: true,
    payload: { handoff_id: "handoff-1", phase: "implement", version: 2 },
    seq: 6,
    type: "handoff.recorded",
  };

  expect(eventDescription(event)).toEqual(["Recorded the implement handoff, version 2"]);
});

test("eventDescription and the activity line name a person's spec edit by its versions", () => {
  const event: Extract<DispatchEvent, { type: "artifact.human_edited" }> = {
    actor: { id: "person@example.com", kind: "user" },
    created_at: "2026-10-24T00:00:00Z",
    id: 6,
    issue_key: "OPS-52",
    notify: true,
    payload: {
      artifact_id: "artifact-1",
      name: "spec.md",
      from_version: 4,
      to_version: 7,
      editors: ["person@example.com"],
      diff: "--- previous\n+++ current\n",
      diff_truncated: false,
    },
    seq: 6,
    type: "artifact.human_edited",
  };

  expect(eventDescription(event)).toEqual(["Edited spec.md v4 to v7"]);
  expect(activityDescription(event)).toEqual(["edited spec.md v4 to v7"]);
});

test("eventDescription names the child a reparent adds or removes", () => {
  const base = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-16T00:00:00Z",
    id: 2,
    issue_key: "CORE-1",
    notify: true,
    payload: { child_key: "CORE-12" },
    seq: 2,
  };
  expect(eventDescription({ ...base, type: "child.added" } as DispatchEvent)).toEqual([
    "Added child CORE-12",
  ]);
  expect(eventDescription({ ...base, type: "child.removed" } as DispatchEvent)).toEqual([
    "Removed child CORE-12",
  ]);
});

test("eventDescription names the repository an architecture import came from; a retained event without one reads as before", () => {
  const base = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-10-25T00:00:00Z",
    id: 3,
    issue_key: null,
    notify: false,
    project: "CORE",
    seq: 3,
  } as const;
  const commit = "3be61df5be90aa11bb22";
  const synced = (payload: Extract<DispatchEvent, { type: "architecture.synced" }>["payload"]) =>
    eventDescription({ ...base, payload, type: "architecture.synced" });
  const failed = (
    payload: Extract<DispatchEvent, { type: "architecture.sync_failed" }>["payload"]
  ) => eventDescription({ ...base, payload, type: "architecture.sync_failed" });

  expect(synced({ branch: "main", commit, components: 1, repo: "acme/infra" })).toEqual([
    "Architecture synced from acme/infra: 1 component at 3be61df5be90",
  ]);
  expect(
    failed({ branch: "main", error: "duplicate component id api", repo: "acme/infra" })
  ).toEqual(["Architecture sync from acme/infra failed: duplicate component id api"]);
  expect(synced({ commit, components: 3 })).toEqual([
    "Architecture synced: 3 components at 3be61df5be90",
  ]);
  expect(failed({ error: "duplicate component id api" })).toEqual([
    "Architecture sync failed: duplicate component id api",
  ]);
});

test("eventDescription names the person a project's default moved to; a retained clear reads as cleared", () => {
  const base = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-10-25T00:00:00Z",
    id: 4,
    issue_key: null,
    notify: false,
    project: "CORE",
    seq: 4,
    type: "settings.project_default_assignee.updated",
  } as const;

  expect(
    eventDescription({
      ...base,
      payload: { assignee: "bob", project: "CORE", thread_logins: ["alice", "bob"] },
    })
  ).toEqual(["Default assignee updated: CORE → bob"]);
  // Written before every project named a default: the stored row of a clear, and no
  // `thread_logins`.
  expect(eventDescription({ ...base, payload: { assignee: null, project: "CORE" } })).toEqual([
    "Default assignee cleared: CORE",
  ]);
});

// The issue log names the same five movements, in its own voice: it has no actor column beside
// the line, so a release says what happened and a takeover names who lost the claim.
type ClaimLogEvent = Extract<DispatchEvent, { type: "issue.claimed" | "issue.released" }>;

const claimLogEvent = (
  type: ClaimLogEvent["type"],
  payload: Partial<ClaimLogEvent["payload"]>
): ClaimLogEvent =>
  ({
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-24T07:00:00Z",
    id: 9,
    issue_key: "CORE-1",
    notify: false,
    payload: { key: "CORE-1", status: "in_progress", claim: null, ...payload },
    project: "CORE",
    seq: 9,
    type,
  }) as ClaimLogEvent;

const held = {
  actor: { id: "session-one", kind: "session" as const, origin: { session_title: "Implementer" } },
  at: "2026-09-24T06:00:00Z",
};

test.each([
  [
    "a first claim",
    claimLogEvent("issue.claimed", { claim: held, reason: "claimed" }),
    ["Issue claimed"],
  ],
  [
    "a takeover",
    claimLogEvent("issue.claimed", { claim: held, previous_claim: held, reason: "takeover" }),
    ["Claim taken from ", { actor: held.actor }],
  ],
  [
    "a release",
    claimLogEvent("issue.released", { previous_claim: held, reason: "released" }),
    ["Claim released"],
  ],
  [
    "a close",
    claimLogEvent("issue.released", { previous_claim: held, reason: "closed" }),
    ["Claim released on close"],
  ],
])("the issue log line for %s", (_name, event, expected) => {
  expect(eventDescription(event)).toEqual(expected);
});

// A session the log names by id (an unsubscribe, a follower) stays that session, for `AgentName`
// to name by its current title and link, rather than the raw id it printed before.
test("the issue log keeps the session an unsubscribe or a follower names", () => {
  const sessionEvent = (type: string) =>
    ({
      actor: { id: "alice", kind: "user" },
      created_at: "2026-09-24T07:00:00Z",
      id: 10,
      issue_key: "CORE-1",
      notify: false,
      payload: { ask_id: "ask-1", by: { id: "alice", kind: "user" }, session_id: "session-two" },
      seq: 10,
      type,
    }) as DispatchEvent;
  const agent = { sessionId: "session-two", storedTitle: undefined };

  expect(eventDescription(sessionEvent("subscription.removed"))).toEqual(["Unsubscribed ", agent]);
  expect(eventDescription(sessionEvent("ask.follower_added"))).toEqual([agent, " follows an ask"]);
  expect(eventDescription(sessionEvent("thread.follower_added"))).toEqual([
    agent,
    " follows a thread",
  ]);
  expect(eventDescription(sessionEvent("thread.follower_removed"))).toEqual([
    agent,
    " left a thread",
  ]);
});

const receipt = (
  type: "message.delivery" | "comment.delivery",
  state: "sent" | "queued" | "failed",
  duplicate: boolean,
  error?: string
) =>
  ({
    actor: { id: "system", kind: "system" },
    created_at: "2026-11-02T09:15:00Z",
    id: 11,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      delivery: "aside",
      duplicate,
      state,
      target: "session:planner",
      ...(error === undefined ? {} : { error }),
    },
    seq: 11,
    type,
  }) as DispatchEvent;

// A queued attempt waits for a session that is not running, so the line says queued even when the
// stream already held the message: "already delivered" would say the session has it.
test("the issue log reads a queued delivery receipt as queued, a queued repeat included", () => {
  expect(eventDescription(receipt("message.delivery", "queued", true))).toEqual([
    "Message queued: Aside",
  ]);
  expect(eventDescription(receipt("message.delivery", "sent", true))).toEqual([
    "Message already delivered: Aside",
  ]);
  expect(eventDescription(receipt("comment.delivery", "queued", true))).toEqual([
    "Comment queued: Aside",
  ]);
  expect(eventDescription(receipt("comment.delivery", "sent", true))).toEqual([
    "Comment already delivered: Aside",
  ]);
});

type CheckStateEvent = Extract<DispatchEvent, { type: "check.state_changed" }>;

const checkStateHead = "a".repeat(40);

/** A `check.state_changed` as Dispatch's system actor appends it: k1 reads no at the head of
 *  acme/widgets#70 because a fail counts there, unless `payload` says otherwise. */
function checkStateEvent(payload: Partial<CheckStateEvent["payload"]> = {}): CheckStateEvent {
  return {
    actor: { id: "dispatch-check-states", kind: "system" },
    created_at: "2026-11-20T00:00:00Z",
    id: 12,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      issue: "CORE-1",
      check_artifact_id: "artifact-3",
      repo: "acme/widgets",
      head: checkStateHead,
      pull_requests: [70],
      checks: ["k1", "k2"],
      check: "k1",
      check_version: 1,
      state: "no",
      reason: "fail",
      roles: [],
      results: ["result-1"],
      ci_case: "",
      serial: 1,
      ...payload,
    },
    seq: 12,
    type: "check.state_changed",
  };
}

// The log names the check, its state and the reason for it, the head and the pull requests whose
// head it is, each with its repository; the set form, which names no check, says which checks the
// head has.
test("the issue log line for a check's state at a head, and for a head's set of checks", () => {
  expect(eventDescription(checkStateEvent())).toEqual([
    `Check k1 reads no (a fail counts) at ${checkStateHead} of acme/widgets#70`,
  ]);
  expect(
    eventDescription(
      checkStateEvent({ check: "k1", pull_requests: [70, 71], reason: "", state: "yes" })
    )
  ).toEqual([`Check k1 reads yes at ${checkStateHead} of acme/widgets#70, acme/widgets#71`]);
  expect(eventDescription(checkStateEvent({ pull_requests: [] }))).toEqual([
    `Check k1 reads no (a fail counts) at ${checkStateHead}`,
  ]);
  expect(
    eventDescription(checkStateEvent({ check: null, check_version: null, reason: "", state: null }))
  ).toEqual([`Head ${checkStateHead} of acme/widgets#70 has the checks k1, k2`]);
  expect(
    eventDescription(
      checkStateEvent({
        check: null,
        check_artifact_id: null,
        check_version: null,
        checks: [],
        reason: "",
        state: null,
      })
    )
  ).toEqual([`Head ${checkStateHead} of acme/widgets#70 has no check`]);
});

// A check CI proves names where its job stands: a run still going reads as still going, not as a
// result, and a run that ended names how.
test("the issue log line names the CI case of a check CI proves", () => {
  expect(
    eventDescription(checkStateEvent({ ci_case: "not_completed", reason: "no_result" }))
  ).toEqual([
    `Check k1 reads no (no result counts; its CI run has not completed) at ${checkStateHead} of acme/widgets#70`,
  ]);
  expect(
    eventDescription(checkStateEvent({ ci_case: "success", reason: "", state: "yes" }))
  ).toEqual([`Check k1 reads yes (its CI run passed) at ${checkStateHead} of acme/widgets#70`]);
  expect(eventDescription(checkStateEvent({ ci_case: "timed_out" }))).toEqual([
    `Check k1 reads no (a fail counts; its CI run timed out) at ${checkStateHead} of acme/widgets#70`,
  ]);
});

// Every reason and every CI case reads as words, never as the payload's token.
test("the issue log line reads each reason and each CI case as words", () => {
  expect(eventDescription(checkStateEvent({ reason: "pass_and_fail" }))).toEqual([
    `Check k1 reads no (a pass and a fail count at one commit) at ${checkStateHead} of acme/widgets#70`,
  ]);
  expect(eventDescription(checkStateEvent({ reason: "read_failed", state: "unknown" }))).toEqual([
    `Check k1 reads unknown (a read did not answer) at ${checkStateHead} of acme/widgets#70`,
  ]);
  expect(eventDescription(checkStateEvent({ reason: "no_result" }))).toEqual([
    `Check k1 reads no (no result counts) at ${checkStateHead} of acme/widgets#70`,
  ]);
  const reasons = ["fail", "no_result", "pass_and_fail", "read_failed"] as const;
  for (const reason of reasons) {
    for (const ciCase of ["", ...CHECK_CI_CASES_ENDED, ...CHECK_CI_CASES_NOT_ENDED] as const) {
      const [line] = eventDescription(checkStateEvent({ ci_case: ciCase, reason }));
      const words = String(line).replace(checkStateHead, "");
      expect(words, `${reason} with ${ciCase}`).not.toContain("_");
      if (ciCase !== "") expect(words, `${reason} with ${ciCase}`).toContain("; ");
    }
  }
});

// The schema lets `check` be set while `state` is null; that line names the check with no state
// rather than printing null.
test("the issue log line of a check with no state prints no null", () => {
  expect(eventDescription(checkStateEvent({ reason: "", state: null }))).toEqual([
    `Check k1 has no state at ${checkStateHead} of acme/widgets#70`,
  ]);
});

// A delete appends one failed receipt per send of its post it ended, with its own words. That
// receipt is no failed send: the line says the post's delete ended the send, as the Activity
// tab's does, while any other failure still reads as failed.
test("the issue log reads a receipt the post's delete appended as the delete ending the send", () => {
  expect(
    eventDescription(receipt("comment.delivery", "failed", false, DELETED_POST_DELIVERY_ERROR))
  ).toEqual(["Comment send ended by the post's delete: Aside"]);
  expect(
    eventDescription(receipt("comment.delivery", "failed", false, "no live session planner"))
  ).toEqual(["Comment failed: Aside"]);
  expect(
    eventDescription(receipt("message.delivery", "failed", false, DELETED_POST_DELIVERY_ERROR))
  ).toEqual(["Message send ended by the post's delete: Aside"]);
  expect(
    eventDescription(receipt("message.delivery", "failed", false, "no live session planner"))
  ).toEqual(["Message failed: Aside"]);
});

test.each([
  {
    changed: ["resolved_priority"],
    resolved_priority: 0,
    priority_from: "ACME-1",
    line: "Priority now P0, from ACME-1",
  },
  {
    changed: ["resolved_priority", "priority_from"],
    resolved_priority: null,
    priority_from: null,
    line: "Priority now none",
  },
  {
    changed: ["priority_from"],
    resolved_priority: 0,
    priority_from: "ACME-3",
    line: "Priority now P0, from ACME-3",
  },
])("the issue activity line says $line", ({ line, ...change }) => {
  const payload = {
    ...issue,
    ...change,
    key: "ACME-2",
    number: 2,
    priority: null,
    parent: change.priority_from,
    project: "ACME",
    labels: [],
    blocked_by: [],
    needs: [],
    external_links: [],
    claim: null,
    components: {
      mode: "inherit" as const,
      ids: [],
      unknown: [],
      reason: null,
      inherited_from: null,
    },
    created_by: { id: "alice", kind: "user" as const },
    changed: [...change.changed],
  };
  const event: DispatchEvent = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-11-02T09:15:00Z",
    id: 11,
    issue_key: payload.key,
    notify: false,
    payload,
    project: payload.project,
    seq: 11,
    type: "issue.updated",
  };
  expect(eventDescription(event), "issue activity line for the inherited-priority change").toEqual([
    line,
  ]);
});

// The issue's history reads its events with no check of the type, so an event a later build of
// Dispatch added reaches its line too. It reads as its type, as the server wrote it, in parts a
// pinned event spreads after its actor (`IssuePins`).
test("an event of a type this build does not know reads as its type", () => {
  const event = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-11-02T09:15:00Z",
    id: 12,
    issue_key: "CORE-1",
    notify: false,
    payload: { artifact: { id: "artifact-3", name: "Launch notes" } },
    project: "CORE",
    seq: 12,
    type: "artifact.archived",
  } as unknown as DispatchEvent;
  expect([{ actor: event.actor }, " ", ...eventDescription(event)]).toEqual([
    { actor: event.actor },
    " ",
    "Event recorded: artifact.archived",
  ]);
});
