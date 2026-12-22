/** GitHub's body on the envelopes the real webhook listener of a `DISPATCH_E2E_GITHUB_EVENTS=1`
 *  run publishes for each non-CI kind: each row posts signed deliveries of octokit's examples (the
 *  events README lists them) and reads what the stack's own JetStream stored for each. With
 *  `DISPATCH_E2E_GITHUB_BODIES=1` the listener carries the body (`ENVOY_GITHUB_BODIES=on`), and
 *  each envelope must hold it byte for byte, or its marker for a body the hub cannot take; without
 *  it no envelope may hold any `github_*` field. Run against a listener built before the bodies,
 *  with the variable set, the first row fails at its `github_body`: that run is the rows' control.
 *
 *  @stack real the real webhook listener verifies each signed delivery and publishes it on the
 *  stack's own JetStream, which the rows read back */
import { randomBytes } from "node:crypto";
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

/** A repository of the row's own, so no other row's delivery is stored on its subjects. */
function ownRepository(label: string): string {
  return `ebc-${randomBytes(4).toString("hex")}/${label}`;
}

/** Posts `delivery`, which the listener must answer 200, and reads back every envelope the
 *  listener stored for it. The listener answers 2xx only once the stream acknowledged each copy it
 *  publishes of the delivery, so one read after the answer finds them all. */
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

/** The `github_*` fields of `envelope`, by name. */
function githubFields(envelope: Record<string, unknown>): string[] {
  return Object.keys(envelope).filter((key) => key.startsWith("github_"));
}

/** Holds `envelope`, one copy of `delivery`, to what the run's switch asks: the event and the
 *  body byte for byte with bodies on, and no `github_*` field with them off. Its capped payload
 *  stays either way: a JSON object of the listener's fields. */
function expectBodyAsTheRunAsks(stored: StoredDeliveryEnvelope, delivery: SignedDelivery) {
  const { envelope, subject } = stored;
  if (githubBodiesRun) {
    expect(typeof envelope.github_body, `${subject}'s github_body`).toBe("string");
    expect(
      Buffer.from(envelope.github_body as string, "utf8").equals(delivery.body),
      `${subject}'s github_body is the ${delivery.body.length} bytes posted`
    ).toBe(true);
    expect(envelope.github_event, `${subject}'s github_event`).toBe(delivery.event);
    expect(envelope.github_body_omitted, `${subject}'s marker`).toBeUndefined();
  } else {
    expect(githubFields(envelope), `${subject}'s github_* fields with the bodies off`).toEqual([]);
  }
  expect(typeof envelope.payload, `${subject}'s capped payload`).toBe("string");
  const payload = JSON.parse(envelope.payload as string) as Record<string, unknown>;
  expect(typeof payload.kind, `${subject}'s payload kind`).toBe("string");
}

/** The deliveries of the first row: one of each non-CI kind, each example as the events README
 *  lists it, with the row's repository written over it where the event names one. */
function nonCIDeliveries(fullName: string): { delivery: SignedDelivery; repository: boolean }[] {
  const over = repositoryOverrides(fullName);
  const rows: [GithubEvent, string, boolean][] = [
    ["pull_request", "recorded/pull_request-opened.json", true],
    ["pull_request", "recorded/pull_request-synchronize.json", true],
    ["pull_request", "pull_request.edited.mutated.json", true],
    ["pull_request", "recorded/pull_request-closed.json", true],
    ["pull_request", "pull_request.dequeued.mutated.json", true],
    ["pull_request_review", "recorded/pull_request_review-submitted.json", true],
    ["pull_request_review", "pull_request_review.submitted.head-moved.mutated.json", true],
    ["pull_request_review_comment", "recorded/pull_request_review_comment-created.json", true],
    ["issue_comment", "recorded/issue_comment-created.json", true],
    ["issue_comment", "issue_comment.created.session-id.mutated.json", true],
    ["issue_comment", "issue_comment.created.session-after-lt.mutated.json", true],
    ["issue_comment", "issue_comment.created.session-past-cut.mutated.json", true],
    ["issue_comment", "issue_comment.created.emoji.mutated.json", true],
    ["issues", "recorded/issues-opened.json", true],
    ["push", "recorded/push.json", true],
    ["push", "push.commits.mutated.json", true],
    ["merge_group", "recorded/merge_group-checks_requested.json", true],
    ["repository", "repository.privatized.provider-example.json", true],
    ["installation_repositories", "installation_repositories.removed.provider-example.json", false],
    ["installation", "installation.deleted.provider-example.json", false],
    ["github_app_authorization", "github_app_authorization.revoked.provider-example.json", false],
  ];
  return rows.map(([event, example, repository]) => ({
    delivery: githubDelivery(event, example, repository ? over : {}),
    repository,
  }));
}

test("EB-C1 each non-CI delivery is stored with GitHub's body byte for byte, or none with the bodies off", async () => {
  await waitForListener();
  const fullName = ownRepository("bodies");
  const nc = await stackBusConnection();
  try {
    for (const { delivery, repository } of nonCIDeliveries(fullName)) {
      await test.step(`${delivery.event} ${delivery.delivery}`, async () => {
        const stored = await postAndRead(nc, delivery);
        for (const copy of stored) {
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

test("EB-C2 a push past the hub's max payload is stored as its marker with the capped payload, answered 200", async () => {
  await waitForListener();
  const fullName = ownRepository("large-push");
  const delivery = largePush(fullName, 1.2 * 1024 * 1024);
  expect(delivery.body.length, "the push's body is past the hub's 1 MiB").toBeGreaterThan(
    1024 * 1024
  );
  const nc = await stackBusConnection();
  try {
    const stored = await postAndRead(nc, delivery);
    expect(stored.map((copy) => copy.subject)).toEqual([
      `notifications.github.${fullName.replace("/", ".")}.push.branch.main`,
    ]);
    const [{ envelope }] = stored as [StoredDeliveryEnvelope];
    if (githubBodiesRun) {
      expect(envelope.github_event).toBe("push");
      expect(envelope.github_body, "a body the hub cannot take whole").toBeUndefined();
      expect(envelope.github_body_omitted).toMatchObject({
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
      expect((envelope.github_body_omitted as Record<string, unknown>).body_omitted).toEqual(
        expect.any(String)
      );
    } else {
      expect(githubFields(envelope)).toEqual([]);
    }
    const payload = JSON.parse(envelope.payload as string) as Record<string, unknown>;
    expect(payload).toMatchObject({
      head_subject: "Third change, the head",
      kind: "push",
      repo: fullName,
    });
  } finally {
    await nc.close();
  }
});

test("EB-C3 a comment that mentions @legion is stored on its three topics with one body and one dedupe key", async () => {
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
      "the mention's three copies, most specific first"
    ).toEqual([`${prefix}.issue.1.mention`, `${prefix}.mention`, `${prefix}.issue.1.comment`]);
    expect(new Set(copies.map((copy) => copy.envelope.dedupe_key))).toEqual(
      new Set([`github.${delivery.delivery}`])
    );
    expect(
      new Set(copies.map((copy) => copy.envelope.github_body)).size,
      "one body across the copies"
    ).toBe(1);
    for (const copy of copies) expectBodyAsTheRunAsks(copy, delivery);
  } finally {
    await nc.close();
  }
});
