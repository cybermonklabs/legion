import { expect, test } from "bun:test";
import type { Artifact, DispatchEvent, EventType } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { eventRefreshTargets } from "./event-refresh";
import { referenceTargetsQuery } from "./queries";
import { refreshQueries } from "./query-refresh";

const KEY = "CORE-1";
const PLAN = "plan-md";
const TASK_REF = `dispatch://${KEY}/artifact/${PLAN}#b-t1`;

const plan: Artifact = {
  created_at: "2026-11-05T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-plan",
  issue_key: KEY,
  kind: "doc",
  name: "Plan",
  primary: false,
  project: "CORE",
  ref_key: "artifact:artifact-plan",
  role: "plan",
  session_id: null,
  slug: PLAN,
  versions: [],
};

function feedEvent(
  type: EventType,
  payload: Record<string, unknown>,
  owner: Record<string, unknown> = {}
): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-11-05T02:00:00Z",
    id: 2,
    issue_key: KEY,
    notify: true,
    payload,
    project: "CORE",
    seq: 2,
    type,
    ...owner,
  } as unknown as DispatchEvent;
}

function refreshedNames(event: DispatchEvent, held: readonly string[][]): string[][] {
  const client = new QueryClient();
  for (const refs of held) {
    client.setQueryData(referenceTargetsQuery(refs).queryKey, { targets: [] });
  }
  refreshQueries(client, eventRefreshTargets(event, "alice"));
  return held.filter(
    (refs) => client.getQueryState(referenceTargetsQuery(refs).queryKey)?.isInvalidated === true
  );
}

const NAMING_ISSUE = [[`dispatch://${KEY}/comment/comment-1`, "dispatch://ACME-2"], [TASK_REF]];

const NAMING_KEY = [[`dispatch://${KEY}`]];

const NAMING_ELSEWHERE = [
  ["dispatch://ACME-2", "dispatch://ACME-2/comment/comment-9"],
  ["dispatch://CORE/artifact/roadmap-md"],
];

test("an edit on an issue refreshes the names reads whose key names the issue and no other, a new comment none", () => {
  const editsWords = [
    feedEvent("comment.edited", { anchor: null, ask_id: null, id: "comment-1" }),
    feedEvent("comment.deleted", { anchor: null, ask_id: null, id: "comment-1" }),
    feedEvent("message.edited", { id: "message-1", in_reply_to: null }),
    feedEvent("message.deleted", { id: "message-1", in_reply_to: null }),
    feedEvent("ask.edited", { anchor: null, id: "ask-1" }),
    feedEvent("artifact.version", { artifact_id: plan.id, name: "Plan" }),
    feedEvent("artifact.renamed", { artifact: plan }),
    feedEvent("artifact.removed", { artifact: plan }),
  ];
  for (const event of editsWords) {
    expect(
      refreshedNames(event, [...NAMING_KEY, ...NAMING_ISSUE, ...NAMING_ELSEWHERE]),
      event.type
    ).toEqual(NAMING_ISSUE);
  }
  const renamesIssue = [
    ...[{ changed: ["title"] }, { changed: ["status"] }, { changed: ["closed_at"] }, {}].map(
      (payload) => feedEvent("issue.updated", payload)
    ),
    feedEvent("issue.closed", { changed: ["status", "closed_at"] }),
    feedEvent("issue.closed", {}),
  ];
  for (const event of renamesIssue) {
    expect(
      refreshedNames(event, [...NAMING_KEY, ...NAMING_ISSUE, ...NAMING_ELSEWHERE]),
      `${event.type} ${JSON.stringify(event.payload)}`
    ).toEqual(NAMING_KEY);
  }
  const editsNoWords = [
    feedEvent("comment.created", { anchor: null, ask_id: null, id: "comment-2" }),
    feedEvent("artifact.human_edited", { artifact_id: plan.id, from_version: 1, to_version: 2 }),
    feedEvent("issue.updated", { changed: ["priority"] }),
    feedEvent("ask.follower_added", { ask_id: "ask-1", session_id: "s1" }),
  ];
  for (const event of editsNoWords) {
    expect(refreshedNames(event, [...NAMING_KEY, ...NAMING_ISSUE]), event.type).toEqual([]);
  }
});

test("an event on CORE-1 leaves a names read naming only CORE-12 alone", () => {
  const other = [
    "dispatch://CORE-12",
    "dispatch://CORE-12/comment/comment-9",
    "dispatch://CORE-12/spec#b-s1",
  ];
  const own = [`dispatch://${KEY}`, `dispatch://${KEY}/spec#b-s1`];
  for (const event of [
    feedEvent("comment.edited", { anchor: null, ask_id: null, id: "comment-1" }),
    feedEvent("issue.updated", { changed: ["title"] }),
  ]) {
    expect(refreshedNames(event, [other, own]), event.type).toEqual([own]);
  }
});

const roadmap: Artifact = {
  ...plan,
  id: "artifact-roadmap",
  issue_key: null,
  name: "Roadmap",
  ref_key: "artifact:artifact-roadmap",
  role: undefined,
  slug: "roadmap-md",
};

test("a project document's event refreshes the names reads naming that document, and none naming another", () => {
  const onDocument = { artifact_id: roadmap.id, issue_key: null };
  const naming = [
    ["dispatch://CORE/artifact/roadmap-md"],
    ["dispatch://CORE/artifact/roadmap-md@v2"],
    ["dispatch://CORE/artifact/roadmap-md#b-r1"],
    ["dispatch://ACME-2", "dispatch://CORE/artifact/roadmap-md/comment/comment-1"],
  ];
  const otherOwners = [["dispatch://ACME/artifact/roadmap-md"], [`dispatch://${KEY}`, TASK_REF]];
  const sameProject = [
    ["dispatch://CORE/artifact/roadmap-md-2"],
    ["dispatch://CORE/artifact/notes-md#b-n1"],
  ];
  const namingSlug = [
    feedEvent("artifact.renamed", { artifact: roadmap, previous_name: "Plans" }, onDocument),
    feedEvent("artifact.removed", { artifact: roadmap }, onDocument),
    feedEvent(
      "comment.edited",
      {
        anchor: null,
        artifact_slug: roadmap.slug,
        ask_id: null,
        id: "comment-1",
        project_key: "CORE",
      },
      onDocument
    ),
    feedEvent(
      "comment.deleted",
      {
        anchor: null,
        artifact_slug: roadmap.slug,
        ask_id: null,
        deleted_at: "2026-11-05T03:00:00Z",
        deleted_by: { id: "alice", kind: "user" },
        id: "comment-1",
        project_key: "CORE",
      },
      onDocument
    ),
    feedEvent(
      "ask.edited",
      {
        anchor: { artifact_id: roadmap.id, mark_id: "ask-2", quote: "Ship it." },
        anchor_artifact: {
          name: roadmap.name,
          primary: false,
          project: "CORE",
          slug: roadmap.slug,
        },
        artifact_id: roadmap.id,
        id: "ask-2",
      },
      onDocument
    ),
    feedEvent(
      "ask.edited",
      {
        anchor: null,
        artifact_id: roadmap.id,
        block_artifact: { id: roadmap.id, primary: false, slug: roadmap.slug },
        block_id: "q1",
        id: "ask-3",
      },
      onDocument
    ),
    feedEvent(
      "ask.edited",
      {
        anchor: null,
        approval: {
          artifact_id: roadmap.id,
          documents: [
            { artifact_id: roadmap.id, name: roadmap.name, requested_version: 1, version: 2 },
          ],
          name: roadmap.name,
          requested_version: 1,
          version: 2,
        },
        approval_artifact: {
          name: roadmap.name,
          primary: false,
          project: "CORE",
          slug: roadmap.slug,
        },
        artifact_id: roadmap.id,
        id: "ask-4",
        kind: "approval",
      },
      onDocument
    ),
  ];
  for (const event of namingSlug) {
    expect(refreshedNames(event, [...naming, ...otherOwners, ...sameProject]), event.type).toEqual(
      naming
    );
  }
  const namingId = [
    feedEvent("artifact.version", { artifact_id: roadmap.id, name: roadmap.name }, onDocument),
    feedEvent("ask.edited", { anchor: null, artifact_id: roadmap.id, id: "ask-1" }, onDocument),
  ];
  for (const event of namingId) {
    expect(refreshedNames(event, [...naming, ...otherOwners]), event.type).toEqual(naming);
  }
});

test("an artifact.created event refreshes the names read that cites that document", () => {
  const citesPlan = [[`dispatch://${KEY}/artifact/${PLAN}`]];
  expect(
    refreshedNames(feedEvent("artifact.created", { artifact: plan }), [
      ...citesPlan,
      ...NAMING_ELSEWHERE,
    ])
  ).toEqual(citesPlan);
  const citesRoadmap = [["dispatch://CORE/artifact/roadmap-md"]];
  expect(
    refreshedNames(
      feedEvent(
        "artifact.created",
        { artifact: roadmap },
        { artifact_id: roadmap.id, issue_key: null }
      ),
      [
        ...citesRoadmap,
        ["dispatch://ACME/artifact/roadmap-md"],
        ["dispatch://CORE/artifact/roadmap-md-2"],
        [`dispatch://${KEY}`],
      ]
    )
  ).toEqual(citesRoadmap);
});
