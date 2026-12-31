/** Posts signed GitHub deliveries to the listener and checks which fields it stores on JetStream.
 *  With DISPATCH_E2E_GITHUB_BODIES=1 only pull requests, reviews, pushes, issues, issue comments,
 *  review comments and sub-issue changes carry a projection. A pull request's, review's or push's
 *  own envelopes carry the fields their readers take, its body copy the whole projection; each
 *  own envelope of the other four carries what ctx-memory reads of them, and they have no body
 *  copy, which would repeat it. A projection that does not
 *  fit, or a body that lacks a field ctx-memory reads, goes as an omission marker. With the setting
 *  off, these deliveries carry no github_* fields.
 *
 *  @stack real the real webhook listener verifies each signed delivery and publishes it on the
 *  stack's own JetStream, which the rows read back */
import { randomBytes } from "node:crypto";
import { githubSubject } from "@legion/contracts";
import type { NatsConnection } from "@nats-io/nats-core";

import {
  deliveryEnvelopes,
  type GithubEvent,
  githubDelivery,
  githubLaneMark,
  largePush,
  postSigned,
  repositoryOverrides,
  type SignedDelivery,
  type StoredDeliveryEnvelope,
  stackBusConnection,
  waitForListener,
} from "./github-events";
import { githubBodiesRun } from "./harness-github-events";
import { expect, test } from "./test";

const repositoryCacheSubject = "notifications.github.repository_cache";

/** The events whose envelopes carry a body projection when the run asks for bodies. */
const projectedEvents = [
  "pull_request",
  "pull_request_review",
  "push",
  "issues",
  "issue_comment",
  "pull_request_review_comment",
  "sub_issues",
];

/** What ctx-memory v0.4.32-15 reads of an issue, a comment and a sub-issue change: the fields CTX
 *  listed (Envoy e414ad63, 30 Dec 2026), and the repository's full_name, which ctx reads too. The
 *  test checks each of these fields for the value GitHub sent, and ctxUnread's literal fields for
 *  their absence. A name followed by [] stands for each item of an array; a path ending in {} for a
 *  field read only for being there. */
const identityFields = ["action", "repository.id", "repository.full_name", "installation.id"];

function issueFields(at: string): string[] {
  return [
    "number",
    "title",
    "body",
    "html_url",
    "state",
    "updated_at",
    "user.login",
    "user.id",
    "user.type",
    "assignees[].login",
    "pull_request{}",
  ].map((field) => `${at}.${field}`);
}

const commentFields = [
  "id",
  "body",
  "html_url",
  "created_at",
  "updated_at",
  "user.login",
  "user.id",
  "user.type",
].map((field) => `comment.${field}`);

/** ctxReads is what ctx-memory reads of the delivery, which each of its envelopes carries, or
 *  undefined for an event whose own envelopes carry a cut. Of a sub-issue change it reads the issue
 *  of the delivery's repository: the sub-issue for parent_issue_* actions, else the parent. */
function ctxReads(event: string, raw: Record<string, unknown>): string[] | undefined {
  switch (event) {
    case "issues":
      return [...identityFields, ...issueFields("issue")];
    case "issue_comment":
      return [...identityFields, "issue.number", ...commentFields];
    case "pull_request_review_comment":
      return [...identityFields, "pull_request.number", ...commentFields];
    case "sub_issues":
      return [
        ...identityFields,
        ...issueFields(
          String(raw.action).startsWith("parent_issue_") ? "sub_issue" : "parent_issue"
        ),
      ];
  }
  return undefined;
}

/** ctxUnread names literal fields of the delivery that ctx-memory does not read, so that no
 *  envelope of it carries them: the sender, the repository's name and owner, an issue's labels and
 *  reactions, a comment's reactions and node id, and of a sub-issue change the other side's issue
 *  and sub_issue_repo. */
function ctxUnread(event: string, raw: Record<string, unknown>): string[] {
  const unread = ["sender", "repository.name", "repository.owner"];
  switch (event) {
    case "issues":
      return [...unread, "issue.labels", "issue.reactions"];
    case "issue_comment":
      return [...unread, "issue.labels", "issue.reactions", "comment.reactions", "comment.node_id"];
    case "pull_request_review_comment":
      return [...unread, "comment.reactions", "comment.node_id"];
    case "sub_issues": {
      const [side, other] = String(raw.action).startsWith("parent_issue_")
        ? ["sub_issue", "parent_issue"]
        : ["parent_issue", "sub_issue"];
      return [
        ...unread,
        `${side}.labels`,
        `${side}.reactions`,
        other,
        `${other}_id`,
        "sub_issue_repo",
      ];
    }
  }
  return [];
}

/** holds tells whether value holds the field at path, a dotted path of object keys. */
function holds(value: unknown, path: string): boolean {
  let at = value;
  for (const name of path.split(".")) {
    if (typeof at !== "object" || at === null || Array.isArray(at)) return false;
    if (!Object.hasOwn(at, name)) return false;
    at = (at as Record<string, unknown>)[name];
  }
  return true;
}

/** CTX's two rules for a body copy. ctx takes a body without pull_request.html_url, review.html_url
 *  or a push's compare for a cut one and builds no record from it; from v0.4.32-17 it reads a pull
 *  request from GitHub where its body lacks assignees (GitHub's [] for none) or an author's type.
 *  The ids are those ctx reads beside them. */
const ctxCopyFields: Record<string, string[]> = {
  pull_request: [
    "pull_request.html_url",
    "pull_request.url",
    "pull_request.assignees[].login",
    "pull_request.user.id",
    "pull_request.user.type",
    "repository.id",
    "installation.id",
  ],
  pull_request_review: [
    "review.html_url",
    "review.user.id",
    "review.user.type",
    "repository.id",
    "installation.id",
  ],
  push: ["compare", "repository.id", "installation.id"],
};

/** kept is what a projection of raw that keeps paths holds: each field as raw sends it, an array's
 *  items each with the fields kept of it, and {} for a field read for being there where raw sends
 *  an object. */
function kept(raw: unknown, paths: readonly string[]): unknown {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return raw;
  const below = new Map<string, string[]>();
  for (const path of paths) {
    const [name = "", ...rest] = path.split(".");
    below.set(name, [...(below.get(name) ?? []), rest.join(".")]);
  }
  const object = raw as Record<string, unknown>;
  const out: Record<string, unknown> = {};
  for (const [name, rests] of below) {
    const key = name.replace(/(\{\}|\[\])$/, "");
    if (!(key in object)) continue;
    const value = object[key];
    if (name.endsWith("{}")) {
      out[key] = typeof value === "object" && value !== null && !Array.isArray(value) ? {} : value;
    } else if (name.endsWith("[]") && Array.isArray(value)) {
      out[key] = value.map((item) => kept(item, rests));
    } else {
      out[key] = rests.includes("") ? value : kept(value, rests);
    }
  }
  return out;
}

function ownRepository(label: string): string {
  return `ebc-${randomBytes(4).toString("hex")}/${label}`;
}

async function postAndRead(
  nc: NatsConnection,
  delivery: SignedDelivery
): Promise<StoredDeliveryEnvelope[]> {
  const mark = await githubLaneMark(nc);
  const posted = await postSigned(delivery);
  expect(posted.status, `the listener's answer to the ${delivery.event} delivery`).toBe(200);
  const stored = await deliveryEnvelopes(nc, mark, delivery.delivery);
  expect(
    stored.length,
    `the envelopes stored for the ${delivery.event} delivery ${delivery.delivery}`
  ).toBeGreaterThan(0);
  return stored;
}

function githubFields(envelope: Record<string, unknown>): string[] {
  return Object.keys(envelope).filter((key) => key.startsWith("github_"));
}

/** The body subject of raw's repository, where the body copy goes. An own subject can end in
 *  ".body" too: a push of the tag "body" goes on push.tag.body. */
function bodySubjectOf(raw: { repository: { full_name: string } }): string {
  const [owner = "", name = ""] = raw.repository.full_name.split("/");
  return githubSubject(owner, name, "body");
}

function expectBodyAsTheRunAsks(stored: StoredDeliveryEnvelope, delivery: SignedDelivery) {
  const { envelope, subject } = stored;
  if (githubBodiesRun && projectedEvents.includes(delivery.event)) {
    expect(typeof envelope.github_body, `${subject}'s github_body`).toBe("string");
    const projected = JSON.parse(envelope.github_body as string);
    const raw = JSON.parse(delivery.body.toString("utf8"));
    expect(projected).toMatchObject({
      repository: { full_name: raw.repository.full_name },
      ...(raw.action === undefined ? {} : { action: raw.action }),
    });
    expect(projected.repository).not.toHaveProperty("url");
    const reads = ctxReads(delivery.event, raw);
    if (reads !== undefined) {
      expect(
        kept(projected, reads),
        `${subject}'s github_body, the fields ctx-memory reads`
      ).toEqual(kept(raw, reads));
      expect(holds(raw, "sender"), `the ${delivery.event} delivery's sender`).toBe(true);
      for (const path of ctxUnread(delivery.event, raw).filter((path) => holds(raw, path))) {
        expect(
          holds(projected, path),
          `${subject}'s github_body holds the delivery's ${path}, which ctx-memory does not read`
        ).toBe(false);
      }
    } else if (subject === bodySubjectOf(raw)) {
      const copied = ctxCopyFields[delivery.event] ?? [];
      expect(kept(projected, copied), `${subject}'s github_body, what ctx-memory reads`).toEqual(
        kept(raw, copied)
      );
    }
    expect(envelope.github_event, `${subject}'s github_event`).toBe(delivery.event);
    expect(envelope.github_body_omitted, `${subject}'s marker`).toBeUndefined();
  } else {
    expect(githubFields(envelope), `${subject}'s github_* fields`).toEqual([]);
  }
  expect(typeof envelope.payload, `${subject}'s capped payload`).toBe("string");
  const payload = JSON.parse(envelope.payload as string) as Record<string, unknown>;
  expect(typeof payload.kind, `${subject}'s payload kind`).toBe("string");
}

function pushedBranch(delivery: SignedDelivery): string | undefined {
  if (delivery.event !== "push") return undefined;
  const { ref } = JSON.parse(delivery.body.toString("utf8")) as { ref: string };
  return ref.startsWith("refs/heads/") ? ref.slice("refs/heads/".length) : undefined;
}

function expectRepositoryCacheNotification(
  { envelope, subject }: StoredDeliveryEnvelope,
  fullName: string,
  branch: string
) {
  expect(githubFields(envelope), `${subject}'s github_* fields`).toEqual([]);
  expect(JSON.parse(envelope.payload as string), `${subject}'s payload`).toEqual({
    repository: fullName,
    branch,
  });
}

function nonCIDeliveries(
  fullName: string
): { delivery: SignedDelivery; ownSubject: string; repository: boolean }[] {
  const [owner = "", name = ""] = fullName.split("/");
  const over = repositoryOverrides(fullName);
  const rows: [GithubEvent, string, string, boolean, Record<string, unknown>?][] = [
    ["pull_request", "recorded/pull_request-opened.json", "pr.2", true],
    ["pull_request", "recorded/pull_request-synchronize.json", "pr.2", true],
    ["pull_request", "pull_request.edited.mutated.json", "pr.2", true],
    ["pull_request", "recorded/pull_request-closed.json", "pr.2", true],
    ["pull_request", "pull_request.dequeued.mutated.json", "pr.2", true],
    ["pull_request_review", "recorded/pull_request_review-submitted.json", "pr.2.review", true],
    [
      "pull_request_review",
      "pull_request_review.submitted.head-moved.mutated.json",
      "pr.2.review",
      true,
    ],
    [
      "pull_request_review_comment",
      "recorded/pull_request_review_comment-created.json",
      "pr.2.comment",
      true,
    ],
    ["issue_comment", "recorded/issue_comment-created.json", "issue.1.comment", true],
    ["issue_comment", "issue_comment.created.session-id.mutated.json", "issue.1.comment", true],
    [
      "issue_comment",
      "issue_comment.created.session-after-lt.mutated.json",
      "issue.1.comment",
      true,
    ],
    [
      "issue_comment",
      "issue_comment.created.session-past-cut.mutated.json",
      "issue.1.comment",
      true,
    ],
    ["issue_comment", "issue_comment.created.emoji.mutated.json", "issue.1.comment", true],
    ["issues", "recorded/issues-opened.json", "issue.1", true],
    [
      "issues",
      "recorded/issues-opened.json",
      "issue.1",
      true,
      { issue: { assignees: [], body: null } },
    ],
    [
      "pull_request",
      "recorded/pull_request-opened.json",
      "pr.2",
      true,
      { pull_request: { assignees: [] } },
    ],
    ["sub_issues", "sub_issues.sub_issue_added.mutated.json", "issue.1.sub_issue", true],
    [
      "sub_issues",
      "sub_issues.sub_issue_added.mutated.json",
      "issue.2.sub_issue",
      true,
      { action: "parent_issue_added" },
    ],
    ["push", "recorded/push.json", "push.tag.simple-tag", true],
    ["push", "push.commits.mutated.json", "push.branch.main", true],
    ["push", "recorded/push.json", "push.tag.body", true, { ref: "refs/tags/body" }],
    ["merge_group", "recorded/merge_group-checks_requested.json", "merge_group", true],
    ["repository", "repository.privatized.provider-example.json", "repository", true],
    [
      "installation_repositories",
      "installation_repositories.removed.provider-example.json",
      "installation_repositories",
      false,
    ],
    ["installation", "installation.deleted.provider-example.json", "installation", false],
    [
      "github_app_authorization",
      "github_app_authorization.revoked.provider-example.json",
      "github_app_authorization",
      false,
    ],
  ];
  return rows.map(([event, example, kind, repository, more = {}]) => ({
    delivery: githubDelivery(event, example, { ...(repository ? over : {}), ...more }),
    ownSubject: repository
      ? githubSubject(owner, name, kind)
      : githubSubject("unknown", "unknown", kind),
    repository,
  }));
}

test("EB-C1 only pull requests, reviews, pushes, issues, comments and sub-issue changes store a body projection when enabled", async () => {
  await waitForListener();
  const fullName = ownRepository("bodies");
  const [owner = "", name = ""] = fullName.split("/");
  const bodySubject = githubSubject(owner, name, "body");
  const nc = await stackBusConnection();
  try {
    for (const { delivery, ownSubject, repository } of nonCIDeliveries(fullName)) {
      await test.step(`${delivery.event} ${delivery.delivery}`, async () => {
        const stored = await postAndRead(nc, delivery);
        const branch = pushedBranch(delivery);
        const carries =
          githubBodiesRun &&
          ["pull_request", "pull_request_review", "push"].includes(delivery.event);
        expect(
          stored.map((copy) => copy.subject),
          `the subjects of the ${delivery.event} delivery`
        ).toEqual([
          ownSubject,
          ...(branch === undefined ? [] : [repositoryCacheSubject]),
          ...(carries ? [bodySubject] : []),
        ]);
        for (const copy of stored) {
          if (branch !== undefined && copy.subject === repositoryCacheSubject) {
            expectRepositoryCacheNotification(copy, fullName, branch);
            continue;
          }
          expectBodyAsTheRunAsks(copy, delivery);
          if (repository) {
            const payload = JSON.parse(copy.envelope.payload as string) as Record<string, unknown>;
            expect(payload.repo, `${copy.subject}'s payload repo`).toBe(fullName);
          }
        }
      });
    }
  } finally {
    await nc.close();
  }
});

test("EB-C2 a push past the hub's max payload keeps its cut body and stores its body copy as the marker, answered 200", async () => {
  await waitForListener();
  const fullName = ownRepository("large-push");
  const delivery = largePush(fullName, 1.2 * 1024 * 1024);
  expect(delivery.body.length, "the push's body is past the hub's 1 MiB").toBeGreaterThan(
    1024 * 1024
  );
  const raw = JSON.parse(delivery.body.toString("utf8")) as { commits: unknown[] };
  const nc = await stackBusConnection();
  try {
    const stored = await postAndRead(nc, delivery);
    const repository = `notifications.github.${fullName.replace("/", ".")}`;
    expect(stored.map((copy) => copy.subject)).toEqual([
      `${repository}.push.branch.main`,
      repositoryCacheSubject,
      ...(githubBodiesRun ? [`${repository}.body`] : []),
    ]);
    const [own, cache, copy] = stored;
    expectRepositoryCacheNotification(cache, fullName, "main");
    for (const { envelope } of githubBodiesRun ? [own, copy] : [own]) {
      const payload = JSON.parse(envelope.payload as string) as Record<string, unknown>;
      expect(payload).toMatchObject({
        head_subject: "Third change, the head",
        kind: "push",
        repo: fullName,
      });
    }
    if (!githubBodiesRun) {
      expect(githubFields(own.envelope)).toEqual([]);
      return;
    }
    expect(own.envelope.github_event).toBe("push");
    expect(own.envelope.github_body_omitted, "the push's own marker").toBeUndefined();
    expect(typeof own.envelope.github_body, "the push's cut body").toBe("string");
    const cut = JSON.parse(own.envelope.github_body as string) as Record<string, unknown>;
    expect(cut).toMatchObject({ ref: "refs/heads/main", repository: { full_name: fullName } });
    expect(cut, "the cut body leaves out what only the body copy carries").not.toHaveProperty(
      "compare"
    );
    const commits = cut.commits as Record<string, unknown>[];
    expect(commits.length, "the cut body's commits").toBe(raw.commits.length);
    expect(Object.keys(commits[0] ?? {}).sort(), "a commit of the cut body").toEqual([
      "added",
      "modified",
      "removed",
    ]);
    expect(copy.envelope.github_event).toBe("push");
    expect(copy.envelope.github_body, "a projection the hub cannot take").toBeUndefined();
    expect(copy.envelope.github_body_omitted).toMatchObject({
      body_bytes: delivery.body.length,
      delivery: delivery.delivery,
      event: "push",
      repository: fullName,
      object_name: "refs/heads/main",
      head_sha: "5555555555555555555555555555555555555555",
      before: "6113728f27ae82c7b1a177c8d03f9e96e0adf246",
      pusher: "scrubbed-login-1",
      sender: "scrubbed-login-1",
      head_subject: "Third change, the head",
    });
    expect((copy.envelope.github_body_omitted as Record<string, unknown>).body_omitted).toEqual(
      expect.any(String)
    );
    const { github_body: _cut, ...ownIdentity } = own.envelope;
    const { github_body_omitted: _marker, ...copyIdentity } = copy.envelope;
    expect(
      { ...copyIdentity, topic: own.envelope.topic },
      "the body copy's marker envelope beside its push's, past their subjects and bodies"
    ).toEqual(ownIdentity);
  } finally {
    await nc.close();
  }
});

test("EB-C3 a comment that mentions @legion keeps its three topics and dedupe key, each with what ctx-memory reads when enabled", async () => {
  await waitForListener();
  const fullName = ownRepository("mention");
  const delivery = githubDelivery("issue_comment", "recorded/issue_comment-created.json", {
    ...repositoryOverrides(fullName),
    comment: { body: "@legion please look at the failing check" },
  });
  const nc = await stackBusConnection();
  try {
    const copies = await postAndRead(nc, delivery);
    const prefix = `notifications.github.${fullName.replace("/", ".")}`;
    expect(
      copies.map((copy) => copy.subject),
      "the mention's three copies, most specific first, and no body copy"
    ).toEqual([`${prefix}.issue.1.mention`, `${prefix}.mention`, `${prefix}.issue.1.comment`]);
    expect(new Set(copies.map((copy) => copy.envelope.dedupe_key))).toEqual(
      new Set([`github.${delivery.delivery}`])
    );
    for (const copy of copies) expectBodyAsTheRunAsks(copy, delivery);
  } finally {
    await nc.close();
  }
});

test("EB-C4 a comment without a field ctx-memory reads stores the marker on each envelope when enabled", async () => {
  await waitForListener();
  const fullName = ownRepository("incomplete");
  const delivery = githubDelivery("issue_comment", "recorded/issue_comment-created.json", {
    ...repositoryOverrides(fullName),
    comment: { html_url: undefined },
  });
  expect(
    JSON.parse(delivery.body.toString("utf8")).comment,
    "the comment posted"
  ).not.toHaveProperty("html_url");
  const nc = await stackBusConnection();
  try {
    const stored = await postAndRead(nc, delivery);
    const prefix = `notifications.github.${fullName.replace("/", ".")}`;
    expect(stored.map((copy) => copy.subject)).toEqual([`${prefix}.issue.1.comment`]);
    for (const { envelope, subject } of stored) {
      if (!githubBodiesRun) {
        expect(githubFields(envelope), `${subject}'s github_* fields`).toEqual([]);
        continue;
      }
      expect(envelope.github_event, `${subject}'s github_event`).toBe("issue_comment");
      expect(envelope.github_body, `${subject}'s github_body`).toBeUndefined();
      expect(envelope.github_body_omitted, `${subject}'s marker`).toMatchObject({
        body_bytes: delivery.body.length,
        delivery: delivery.delivery,
        event: "issue_comment",
        repository: fullName,
        object_id: "1000005",
        number: "1",
      });
      expect(
        (envelope.github_body_omitted as Record<string, unknown>).body_omitted,
        `${subject}'s marker names the missing field`
      ).toContain("comment.html_url");
    }
  } finally {
    await nc.close();
  }
});
