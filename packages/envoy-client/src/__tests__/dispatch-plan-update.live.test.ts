import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import { EXCHANGE_CLIENT_ID, FORM_SESSION, TOKEN_PATH } from "@legion/cipher-client/wire";
import { dispatchIssueSubject, legacyAgentSubject } from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { connect, type NatsConnection } from "nats";
import {
  type DispatchRun,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";
import { type EnvoyStack, startEnvoyStack, useEnvoyStackDirectory } from "../../test/envoy-stack";
import type { IssueItems, PlanUpdateHistory, PlanUpdateResponse } from "../dispatch-http";

const PROJECT = "CHECKIN";
const PERSON = "ada@example.com";
const SESSION = "session-plan-check-in";
const FOLLOWER = "session-plan-follower";
const KEY = "check-in-once";
const NOTE = "📝".repeat(500);
const ROW_GUARD_MS = 120_000;
const PLAN = `# Plan

:::plan_task{#review}
Review the draft.
:::

:::plan_task{#ship}
Ship the draft.
:::

:::plan_task{#cancel}
Cancel the old job.
:::
`;

const directories = useDispatchCliDirectories();
const envoyDirectory = useEnvoyStackDirectory();

interface NotifyingComment {
  id: string;
  author: { id: string; kind: string; proven?: boolean };
  advice: { session_writes_since_human: number };
}

function printed<T>(run: DispatchRun): T {
  expect(run.code, JSON.stringify(run)).toBe(0);
  return JSON.parse(run.stdout) as T;
}

function ownerItems(read: IssueItems) {
  if (!Array.isArray(read.items)) throw new Error("The items response did not return an array.");
  return new Map(
    read.items.map(({ kind, ...item }) => {
      expect(kind).toBe("owner");
      return [item.block_id, item] as const;
    })
  );
}

function startSessionBroker(projectedToken: string, accountToken: string) {
  const tokens = new Map<string, { jkt: string; session: string }>();
  return Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      if (request.method !== "POST") return new Response(null, { status: 405 });
      const path = new URL(request.url).pathname;
      const form = new URLSearchParams(await request.text());
      if (path === TOKEN_PATH) {
        const session = form.get(FORM_SESSION);
        const header = request.headers.get("DPoP")?.split(".")[0];
        if (
          form.get("subject_token") !== projectedToken ||
          (session !== SESSION && session !== FOLLOWER) ||
          !header
        ) {
          return new Response(null, { status: 400 });
        }
        const { jwk } = JSON.parse(Buffer.from(header, "base64url").toString("utf8"));
        const token = fixtureSecret("broker");
        tokens.set(token, { session, jkt: await thumbprintOf(jwk) });
        return Response.json({
          access_token: token,
          token_type: "DPoP",
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          expires_in: 300,
        });
      }
      if (path === "/v1/oauth/introspect") {
        if (request.headers.get("Authorization") !== `Bearer ${accountToken}`) {
          return new Response(null, { status: 401 });
        }
        const token = tokens.get(form.get("token") ?? "");
        if (token === undefined) return Response.json({ active: false });
        return Response.json({
          ...token,
          active: true,
          person: PERSON,
          project_scope: "named",
          projects: [PROJECT],
          scope: "dispatch.write",
          client_id: EXCHANGE_CLIENT_ID,
          exp: Math.floor(Date.now() / 1000) + 300,
        });
      }
      return new Response(null, { status: 404 });
    },
  });
}

describe.skipIf(!dispatchStackEnabled)("a plan check-in through the real Dispatch CLI", () => {
  let envoy: EnvoyStack | undefined;
  let stack: DispatchStack | undefined;
  let broker: Bun.Server<undefined> | undefined;
  let nats: NatsConnection | undefined;
  const projectedTokenFile = join(directories.state, "projected-token");
  const { asPerson, createIssue, runAs, upload } = dispatchCliLive({
    stack: () => stack,
    session: SESSION,
    person: PERSON,
    spec: "# Design\n\nCheck-in fixture.\n",
    directories,
    broker: () => {
      if (!broker) throw new Error("The test broker is not running.");
      return { url: broker.url.origin, projectedTokenFile };
    },
  });

  beforeAll(async () => {
    useRowGuard(600_000);
    const projectedToken = fixtureSecret("pod");
    const accountToken = fixtureSecret("account");
    const accountTokenFile = join(directories.state, "dispatch-account-token");
    await Promise.all([
      Bun.write(projectedTokenFile, `${projectedToken}\n`),
      Bun.write(accountTokenFile, `${accountToken}\n`),
    ]);
    // Dispatch, not the broker stand-in, must verify the CLI's signed proof against its key.
    broker = startSessionBroker(projectedToken, accountToken);
    envoy = await startEnvoyStack({ work: envoyDirectory });
    stack = await startDispatchStack({
      work: directories.stack,
      envoy,
      env: {
        DISPATCH_AGENT_SECRETS_URL: broker.url.origin,
        DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: accountTokenFile,
      },
    });
    nats = await connect({ servers: [envoy.natsUrl] });
  }, 600_000);

  afterAll(async () => {
    try {
      await nats?.close();
      await stack?.stop();
    } finally {
      try {
        await envoy?.stop();
      } finally {
        broker?.stop(true);
      }
    }
  }, 60_000);

  test(
    "a keyed batch changes three items once without changing the plan or notifying",
    async () => {
      useRowGuard(ROW_GUARD_MS);
      if (!stack || !envoy || !nats) throw new Error("The live stack did not start.");
      const running = stack;
      const connection = nats;
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: "Check-in fixture" });
      const issue = (await createIssue(PROJECT, "Run the three owner items")).key;
      const issueRoute = `/api/v1/issues/${issue}`;
      const plan = await upload(issue, "plan.md", PLAN);
      const inboxRoute = `/api/v1/me/replies?issue=${issue}&kind=reply,agent&state=inbox`;
      const inbox = () => asPerson<{ rows: unknown[]; total: number }>("GET", inboxRoute);
      const versions = async () => {
        const { versions } = await asPerson<{ versions: { number: number }[] }>(
          "GET",
          `/api/v1/artifacts/${plan.artifact.id}`
        );
        return versions.map(({ number }) => number);
      };
      const readItems = async () =>
        printed<IssueItems>(await runAs(SESSION, "items", ["--issue", issue]));
      const eventRows = () =>
        running.readDatabase(
          (db) => db<{ id: string; notify: boolean; settled: boolean; destinations: string[] }[]>`
          select id::text, notify, published_at is not null as settled,
                 coalesce(published_destinations, '{}'::text[]) as destinations
          from events where issue_key = ${issue} and type = 'plan.updated' order by id
        `
        );

      const registration = await fetch(`${envoy.envoyUrl}/v1/interests/subscribe`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          session_id: FOLLOWER,
          topics: [dispatchIssueSubject(PROJECT, issue, ">")],
          self_subscribed: true,
          delivery: { consumer: true, epoch: "check-in" },
        }),
      });
      const registered = await registration.text();
      expect(registration.status, registered).toBe(200);
      expect(JSON.parse(registered)).toMatchObject({ delivery: { mode: "consumer" } });
      const captured: { sourceEvent: string; subject: string }[] = [];
      const captureErrors: Error[] = [];
      const subscription = connection.subscribe("notifications.>", {
        callback: (error, message) => {
          if (error) {
            captureErrors.push(error);
            return;
          }
          const envelope = message.json<{ source_event_id: string }>();
          captured.push({ sourceEvent: envelope.source_event_id, subject: message.subject });
        },
      });
      await connection.flush();
      try {
        const asComment = async (root: string) =>
          printed<NotifyingComment>(
            await runAs(SESSION, "api", [
              "--path",
              `${issueRoute}/comments`,
              "--method",
              "POST",
              "--body",
              JSON.stringify({ ask_id: root, body: NOTE }),
            ])
          );
        // Unlike an ordinary comment thread, an ask delivers agent replies to its followers.
        const followedAsk = async (question: string) => {
          const { id } = await asPerson<{ id: string }>("POST", `${issueRoute}/asks`, { question });
          const run = await runAs(FOLLOWER, "follow", ["--ask", id]);
          expect(run.code, JSON.stringify(run)).toBe(0);
          await asPerson("POST", `/api/v1/asks/${id}/resolve`, {
            kind: "resolved",
            reason: "The decision is known. Keep this thread for the reply.",
          });
          return id;
        };
        const assertNotifying = async (comment: NotifyingComment) => {
          expect(comment.author).toMatchObject({ kind: "session", id: SESSION, proven: true });
          expect(comment.advice.session_writes_since_human).toBe(1);
          const [event] = await running.readDatabase(
            (db) => db<{ id: string }[]>`
          select id::text from events where issue_key = ${issue}
            and type = 'comment.created' and payload->>'id' = ${comment.id}
        `
          );
          if (!event) throw new Error(`Missing comment.created event for ${comment.id}`);
          for (const destination of [
            dispatchIssueSubject(PROJECT, issue, "comment.created"),
            legacyAgentSubject(FOLLOWER),
          ]) {
            await until(`the notifying comment on ${destination}`, () =>
              captured.some(
                ({ sourceEvent, subject }) => sourceEvent === event.id && subject === destination
              )
            );
          }
          expect(captureErrors).toEqual([]);
          expect(JSON.stringify((await inbox()).rows)).toContain(comment.id);
        };

        const control = await followedAsk("Which changes did you make?");
        expect((await inbox()).total).toBe(0);
        await assertNotifying(await asComment(control));
        const finalThread = await followedAsk("What is the check-in for this issue?");
        const root = await asPerson<{ id: string }>("POST", `${issueRoute}/comments`, {
          body: "Retire the old job.",
        });
        // The decision comment is a human event, so posting advice counts only later writes.
        const decision = `dispatch://${issue}/comment/${root.id}`;
        const baseline = await inbox();
        expect(baseline.total).toBe(1);
        const beforeVersions = await versions();
        expect(beforeVersions).toEqual([plan.version.number]);
        expect(await eventRows()).toEqual([]);
        const initial = await readItems();
        expect(initial).toMatchObject({
          goal: null,
          closed: { done: 0, dropped: 0 },
          legion_managed: false,
          latest_check_in: null,
        });
        const before = ownerItems(initial);
        expect([...before.keys()].sort()).toEqual(["cancel", "review", "ship"]);
        const selectors = (block: string) => {
          const item = before.get(block);
          if (!item?.item_id || item.state !== "open" || !item.revision) {
            throw new Error(`Expected an open owner item for ${block}: ${JSON.stringify(item)}`);
          }
          return { item_id: item.item_id, revision: item.revision };
        };
        const changes = [
          {
            ...selectors("review"),
            state: "waiting",
            holder_session: SESSION,
            waits_on: { kind: "time" },
            check_at: new Date(Date.now() + 3_600_000).toISOString(),
          },
          { ...selectors("ship"), state: "done", evidence_url: "https://example.com/result" },
          {
            ...selectors("cancel"),
            state: "dropped",
            reason: "The old job is no longer needed.",
            requested_by: { person: PERSON, link: decision },
            decided_by: { person: PERSON, link: decision },
          },
        ];
        const checkIn = (key: string, note: string) =>
          runAs(SESSION, "plan-update", [
            "--issue",
            issue,
            "--note",
            note,
            "--idempotency-key",
            key,
            ...changes.flatMap((change) => ["--change", JSON.stringify(change)]),
          ]);
        const first = printed<PlanUpdateResponse>(await checkIn(KEY, NOTE));
        expect(first.write_recipients).toMatchObject({ known: true, items: [] });
        expect(first.event).toMatchObject({
          type: "plan.updated",
          actor: { kind: "session", id: SESSION, proven: true },
        });
        const after = await readItems();
        const byBlock = ownerItems(after);
        expect(byBlock.get("review")).toMatchObject({
          state: "waiting",
          holder_session: SESSION,
          waits_on: { kind: "time" },
        });
        expect(byBlock.get("ship")).toMatchObject({
          state: "done",
          evidence_url: "https://example.com/result",
        });
        expect(byBlock.get("cancel")).toMatchObject({
          state: "dropped",
          decided_by: { person: PERSON, link: decision, confirmed: true },
        });
        expect(after.closed).toEqual({ done: 1, dropped: 1 });
        const snapshots = ["review", "ship", "cancel"].map((block) => {
          const from = before.get(block);
          const to = byBlock.get(block);
          if (!from || !to) throw new Error(`Missing a snapshot for ${block}.`);
          const { item_id, revision } = selectors(block);
          return { item_id, revision: revision + 1, from, to };
        });
        expect(first.event.payload).toEqual({ note: NOTE, changes: snapshots });
        const latest = after.latest_check_in;
        if (!latest) throw new Error("The items response did not include its latest check-in.");
        expect(latest).toMatchObject({ note: NOTE, changes: snapshots });
        expect(
          await asPerson<PlanUpdateHistory>("GET", `/api/v2/issues/${issue}/plan-updates?limit=1`)
        ).toEqual({ items: [latest], next_before: null, total: 1, limit: 1, offset: 0 });

        const assertQuiet = async () => {
          expect(await eventRows()).toEqual([
            { id: String(first.event.id), notify: false, settled: true, destinations: [] },
          ]);
          await connection.flush();
          expect(captureErrors).toEqual([]);
          expect(
            captured.filter(({ sourceEvent }) => sourceEvent === String(first.event.id))
          ).toEqual([]);
          expect((await inbox()).rows).toEqual(baseline.rows);
          expect(await versions()).toEqual(beforeVersions);
        };
        await assertQuiet();
        expect(printed<PlanUpdateResponse>(await checkIn(KEY, NOTE))).toEqual(first);
        await assertQuiet();
        const refused = await checkIn("too-long", `${NOTE}📝`);
        expect(refused.code, JSON.stringify(refused)).toBe(1);
        expect(refused.stdout + refused.stderr).toContain("500 characters");
        expect(await readItems()).toEqual(after);
        await assertQuiet();
        await assertNotifying(await asComment(finalThread));
        expect((await inbox()).total).toBe(2);
        expect(
          captured.filter(({ sourceEvent }) => sourceEvent === String(first.event.id))
        ).toEqual([]);
      } finally {
        subscription.unsubscribe();
      }
    },
    ROW_GUARD_MS
  );
});
