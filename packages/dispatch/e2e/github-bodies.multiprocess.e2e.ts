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
  waitForListener,
} from "./github-events";
import { githubBodiesRun } from "./harness-github-events";
import { stackBusConnection } from "./stack-bus";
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
    // ctx-memory v0.5.7 reads an issue's created_at, and of an edit which of the title and the
    // body it changed, without the old text: an issue's own envelope and a pull request's body copy
    // carry them.
    if (delivery.event === "issues") {
      expect(projected.issue.created_at, `${subject}'s issue.created_at`).toBe(
        raw.issue.created_at
      );
    }
    const readsChanges =
      delivery.event === "issues" ||
      (delivery.event === "pull_request" && subject.endsWith(".body"));
    if (raw.changes !== undefined && readsChanges) {
      const named = Object.keys(raw.changes).filter((key) => key === "title" || key === "body");
      expect(projected.changes, `${subject}'s changes`).toEqual(
        Object.fromEntries(named.map((key) => [key, {}]))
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

test("EB-C1 pull requests, reviews, pushes, issues and comments store a body projection when enabled", async () => {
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

test("EB-C3 a comment that mentions @legion keeps its three topics and dedupe key, each with its body projection when enabled", async () => {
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
