import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { dispatchIssueSubject, legacyAgentSubject, roleToken, roleTopic } from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { connect, type NatsConnection } from "nats";
import {
  type DispatchRun,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import { startDispatchSessionBroker } from "../../test/dispatch-session-broker";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";
import { type EnvoyStack, startEnvoyStack, useEnvoyStackDirectory } from "../../test/envoy-stack";
import { brokerCredential, forgetBrokerSession } from "../broker-credential";
import { DELIVER_SUBJECT_PREFIX, deliverSubject } from "../consumer-delivery";
import {
  DispatchClient,
  type GoalLocalEndInput,
  type IssueGoal,
  type IssueItems,
} from "../dispatch-http";

const PROJECT = "GOALLIVE";
const PERSON = "ada@example.com";
const ACTING = "session-goal-acting";
const HOLDER = "session-goal-holder";
const NEXT = "session-goal-next";
const FOLLOWER = "session-goal-follower";
const ARCHITECT = "session-goal-architect";
const DAEMON = `legion-daemon:${PROJECT}`;
const DAEMON_ACTOR = { kind: "session", id: DAEMON };
const PLAN = `# Plan

:::plan_task{#review}
Review the draft.
:::

:::plan_task{#ship}
Ship the draft.
:::
`;
const directories = useDispatchCliDirectories();
const envoyDirectory = useEnvoyStackDirectory();

function printed<T>(run: DispatchRun): T {
  expect(run.code, run.stderr + run.stdout).toBe(0);
  return JSON.parse(run.stdout) as T;
}

function refused(run: DispatchRun, reason: string | RegExp) {
  expect(run.code, run.stderr + run.stdout).toBe(1);
  expect(run.stdout + run.stderr).toMatch(reason);
}

describe.skipIf(!dispatchStackEnabled)("a goal through the real Dispatch CLI and Envoy", () => {
  let envoy: EnvoyStack | undefined;
  let stack: DispatchStack | undefined;
  let broker: Bun.Server<undefined> | undefined;
  let nats: NatsConnection | undefined;
  let personToken: string;
  const projectedTokenFile = join(directories.state, "goal-projected-token");
  const { asPerson, createIssue, runAs, upload } = dispatchCliLive({
    stack: () => stack,
    session: ACTING,
    person: PERSON,
    spec: "# Design\n\nGoal fixture.\n",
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
    const accountTokenFile = join(directories.state, "goal-account-token");
    await Promise.all([
      Bun.write(projectedTokenFile, `${projectedToken}\n`),
      Bun.write(accountTokenFile, `${accountToken}\n`),
    ]);
    const named = {
      person: PERSON,
      project_scope: "named",
      projects: [PROJECT],
      scope: "dispatch.write",
    };
    broker = startDispatchSessionBroker(projectedToken, accountToken, {
      [ACTING]: { person: PERSON, project_scope: "person", scope: "dispatch.write" },
      [HOLDER]: named,
      [NEXT]: named,
      [FOLLOWER]: named,
      [ARCHITECT]: named,
      [DAEMON]: { ...named, scope: "dispatch.write legion-status" },
    });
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
    await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: "Goal fixture" });
    ({ token: personToken } = await asPerson<{ token: string }>("POST", "/api/v1/me/agent-tokens", {
      name: "goal-fixture-person",
      scopes: ["person"],
    }));
  }, 600_000);

  afterAll(async () => {
    for (const session of [HOLDER, NEXT, ARCHITECT, DAEMON]) forgetBrokerSession(session);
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

  test("a goal moves, delivers only to its holders, and ends at the last item", async () => {
    useRowGuard(120_000);
    if (!stack || !envoy || !nats || !broker) throw new Error("The live stack did not start.");
    const connection = nats;
    const database = stack;
    const listenerURL = envoy.envoyUrl;
    const issue = (await createIssue(PROJECT, "Ship the draft")).key;
    const other = (await createIssue(PROJECT, "A second goal")).key;
    const delivered: { event: string; subject: string }[] = [];
    const captureErrors: Error[] = [];
    const subscription = connection.subscribe("notifications.>", {
      callback(error, message) {
        if (error) {
          captureErrors.push(error);
          return;
        }
        if (message.data.length === 0) return;
        const envelope = message.json<{ source_event_id?: string }>();
        if (envelope.source_event_id) {
          delivered.push({ event: envelope.source_event_id, subject: message.subject });
        }
        if (message.subject.startsWith(DELIVER_SUBJECT_PREFIX)) {
          message.respond(new TextEncoder().encode("done"));
        }
      },
    });
    const register = async (session_id: string, topics: string[]) => {
      const response = await fetch(`${listenerURL}/v1/interests/subscribe`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          session_id,
          topics,
          self_subscribed: true,
          delivery: { consumer: true, epoch: "goal-live" },
        }),
      });
      const body = await response.text();
      expect(response.status, body).toBe(200);
      expect(JSON.parse(body)).toMatchObject({
        delivery: { mode: "consumer", subject: deliverSubject(session_id) },
      });
    };
    const start = (target: string, holder: string, actor = ACTING, token?: string) =>
      runAs(actor, "goal", ["start", "--issue", target, "--session", holder], token);
    const read = async () =>
      printed<IssueItems>(await runAs(NEXT, "goal", ["read", "--issue", issue]));
    const brokerEnv = {
      AGENT_SECRETS_URL: broker.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: projectedTokenFile,
    };
    const holderClient = new DispatchClient(database.url, brokerCredential(brokerEnv, HOLDER));
    const nextClient = new DispatchClient(database.url, brokerCredential(brokerEnv, NEXT));
    const architectClient = new DispatchClient(
      database.url,
      brokerCredential(brokerEnv, ARCHITECT)
    );
    const daemonClient = new DispatchClient(database.url, brokerCredential(brokerEnv, DAEMON));
    const checkIn = (target: string, session: string, change: Record<string, unknown>) =>
      runAs(session, "plan-update", [
        "--issue",
        target,
        "--note",
        "Advance the plan.",
        "--change",
        JSON.stringify(change),
      ]);
    const eventRows = (target: string, type: string) =>
      database.readDatabase(
        (db) => db<
          {
            id: string;
            settled: boolean;
            notify: boolean;
            destinations: string[];
            payload: Record<string, unknown>;
          }[]
        >`
        select id::text, published_at is not null as settled, notify,
               coalesce(published_destinations, '{}'::text[]) as destinations, payload
        from events where issue_key = ${target} and type = ${type} order by id
      `
      );
    const checkDelivery = async (
      target: string,
      type: string,
      to: string[],
      payload: Record<string, unknown>,
      inboxes = to
    ) => {
      await until(`${type} settles on ${target}`, async () =>
        (await eventRows(target, type)).some(({ settled }) => settled)
      );
      const rows = await eventRows(target, type);
      expect(rows).toHaveLength(1);
      const [row] = rows;
      if (!row) throw new Error(`Missing ${type} on ${target}`);
      expect(row.notify).toBe(false);
      expect(row.payload).toMatchObject(payload);
      expect([...row.destinations].sort()).toEqual([...to].sort());
      // The outbox records the role as a destination but forwards straight to its holder.
      const expectedTopics = new Set([
        ...inboxes,
        ...inboxes.map((subject) => deliverSubject(subject.slice(legacyAgentSubject("").length))),
      ]);
      if (expectedTopics.size > 0) {
        try {
          await until(`${type} reaches all intended sessions`, () =>
            [...expectedTopics].every((subject) =>
              delivered.some((message) => message.event === row.id && message.subject === subject)
            )
          );
        } catch (error) {
          const observed = delivered
            .filter(({ event }) => event === row.id)
            .map(({ subject }) => subject);
          throw new Error(`${type}: expected ${[...expectedTopics]}, observed ${observed}`, {
            cause: error,
          });
        }
      }
      await connection.flush();
      expect(
        [
          ...new Set(
            delivered.filter(({ event }) => event === row.id).map(({ subject }) => subject)
          ),
        ].sort()
      ).toEqual([...expectedTopics].sort());
      expect(captureErrors).toEqual([]);
    };
    try {
      await connection.flush();
      await register(HOLDER, []);
      await register(NEXT, []);
      await register(FOLLOWER, [dispatchIssueSubject(PROJECT, issue, ">")]);
      await register(ARCHITECT, []);

      refused(await start(issue, HOLDER, HOLDER), "OAUTH_SCOPE_REQUIRED");
      const initial = printed<IssueGoal>(await start(issue, HOLDER, ACTING, personToken)).goal;
      if (!initial) throw new Error("The person's start did not return its goal.");
      expect(initial).toMatchObject({
        issue,
        holder: { kind: "session", session_id: HOLDER },
        objective: { title: "Ship the draft" },
      });
      await checkDelivery(issue, "goal.started", [legacyAgentSubject(HOLDER)], {
        goal_id: initial.goal_id,
        issue,
        objective: initial.objective,
      });
      expect(await read()).toMatchObject({ goal: { goal_id: initial.goal_id }, items: [] });
      expect(
        await asPerson("GET", `/api/v1/me/replies?issue=${issue}&kind=reply,agent&state=inbox`)
      ).toMatchObject({ total: 0 });
      refused(
        await runAs(HOLDER, "goal", ["stop", "--issue", issue, "--goal-id", initial.goal_id]),
        "OAUTH_SCOPE_REQUIRED"
      );
      refused(await start(other, HOLDER), "GOAL_SESSION_BUSY");

      const moved = printed<IssueGoal>(await start(issue, NEXT)).goal;
      if (!moved) throw new Error("The move did not return the goal.");
      expect(moved).toMatchObject({ goal_id: initial.goal_id, holder: { session_id: NEXT } });
      await checkDelivery(
        issue,
        "goal.moved",
        [legacyAgentSubject(HOLDER), legacyAgentSubject(NEXT)],
        {
          goal_id: initial.goal_id,
          from: { session_id: HOLDER },
          to: { session_id: NEXT },
        }
      );
      expect((await nextClient.getSessionGoals(NEXT)).goals).toEqual([
        { goal: moved, relation: "holder", item_ids: [] },
      ]);
      const acting = printed<IssueGoal>(await start(other, HOLDER)).goal;
      if (!acting) throw new Error("The acting session's start did not return its goal.");
      expect(acting.started_by).toMatchObject({
        id: PERSON,
        act: { session: ACTING, session_proven: true },
      });

      const body: GoalLocalEndInput = {
        session_id: NEXT,
        kind: "drop",
        host_goal_id: "host-goal-live",
      };
      await expect(
        holderClient.recordGoalLocalEnd(initial.goal_id, { ...body, session_id: HOLDER })
      ).rejects.toMatchObject({ status: 403 });
      const localEnd = await nextClient.recordGoalLocalEnd(initial.goal_id, body);
      expect(localEnd).toMatchObject({
        goal_id: initial.goal_id,
        recorded_at: expect.any(String),
        ...body,
      });
      expect(await nextClient.recordGoalLocalEnd(initial.goal_id, body)).toEqual(localEnd);

      const note = await asPerson<{ id: string }>("POST", `/api/v1/issues/${issue}/comments`, {
        body: "Please check the draft.",
      });
      const commentFor = async () => {
        const rows = await eventRows(issue, "comment.created");
        return rows.find(({ payload }) => payload.id === note.id);
      };
      await until(
        "the human comment reaches the unfollowing holder and the issue follower",
        async () => {
          const row = await commentFor();
          return (
            row !== undefined &&
            [deliverSubject(NEXT), deliverSubject(FOLLOWER)].every((destination) =>
              delivered.some(({ event, subject }) => event === row.id && subject === destination)
            )
          );
        }
      );

      await upload(issue, "plan.md", PLAN);
      printed(
        await checkIn(issue, NEXT, { block_id: "review", revision: 1, holder_session: NEXT })
      );
      const review = {
        block_id: "review",
        revision: 2,
        state: "done",
        evidence_url: `dispatch://${issue}/comment/${note.id}`,
      };
      refused(await checkIn(issue, HOLDER, review), "PLAN_ITEM_WRITER");
      printed(await checkIn(issue, NEXT, review));
      const partial = await read();
      expect(partial).toMatchObject({
        goal: { goal_id: initial.goal_id },
        closed: { done: 1, dropped: 0 },
      });
      expect(partial.goal?.ended_at ?? null).toBeNull();
      printed(
        await checkIn(issue, NEXT, {
          block_id: "ship",
          revision: 1,
          state: "dropped",
          reason: "The draft will not ship.",
          decided_by: { person: PERSON, link: `dispatch://${issue}/comment/${note.id}` },
        })
      );
      expect(await read()).toMatchObject({ closed: { done: 1, dropped: 1 } });
      await checkDelivery(issue, "goal.ended", [legacyAgentSubject(NEXT)], {
        goal_id: initial.goal_id,
        open_item_ids: [],
      });

      const target = (await createIssue(PROJECT, "Legion goal")).key;
      await asPerson("PATCH", `/api/v1/issues/${target}`, { labels: ["legion"] });
      const role = roleToken(PROJECT.toLowerCase(), target, "architect");
      const claim = await fetch(`${envoy.envoyUrl}/v1/roles/set`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ role, session_id: ARCHITECT }),
      });
      expect(claim.status, await claim.text()).toBe(200);
      const roleSet = await daemonClient.sendRoute(
        "PUT",
        `/api/v2/issues/${target}/role-holder-set`,
        JSON.stringify({
          actor: DAEMON_ACTOR,
          holders: [{ role: "architect", session: ARCHITECT }],
        })
      );
      expect(roleSet).toMatchObject({ payload: { holders: expect.any(Array) } });
      const legionGoal = (await architectClient.getIssueGoal(target)).goal;
      if (!legionGoal) throw new Error("The role publication did not start a goal.");
      expect(legionGoal).toMatchObject({
        holder: { kind: "architect_role", session_id: ARCHITECT },
      });
      await checkDelivery(target, "goal.started", [], { goal_id: legionGoal.goal_id });
      refused(await start(target, NEXT), "GOAL_HOLDER_FORBIDDEN");
      expect(printed<IssueGoal>(await start(target, ARCHITECT)).goal).toMatchObject({
        goal_id: legionGoal.goal_id,
      });
      const stopArgs = [
        "stop",
        "--issue",
        target,
        "--goal-id",
        legionGoal.goal_id,
        "--idempotency-key",
        "stop-legion-goal",
      ];
      const stopped = printed<IssueGoal>(await runAs(ACTING, "goal", stopArgs));
      expect(stopped.goal).toMatchObject({
        goal_id: legionGoal.goal_id,
        ended_at: expect.any(String),
      });
      await checkDelivery(
        target,
        "goal.stopped",
        [roleTopic(role)],
        { goal_id: legionGoal.goal_id },
        [legacyAgentSubject(ARCHITECT)]
      );
      const reopened = printed<IssueGoal>(
        await runAs(ACTING, "goal", ["start", "--issue", target])
      ).goal;
      if (!reopened) throw new Error("The bodyless start did not reopen the goal.");
      expect(reopened).toMatchObject({ holder: { kind: "architect_role", session_id: ARCHITECT } });
      expect(reopened.goal_id).not.toBe(legionGoal.goal_id);
      expect(printed<IssueGoal>(await runAs(ACTING, "goal", stopArgs))).toEqual(stopped);
      refused(
        await runAs(ACTING, "goal", ["stop", "--issue", target, "--goal-id", legionGoal.goal_id]),
        /GOAL_CHANGED/
      );
      expect(await architectClient.getIssueGoal(target)).toEqual({ goal: reopened });

      const transfer = await fetch(`${envoy.envoyUrl}/v1/roles/set`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ role, session_id: HOLDER, previous_session_id: ARCHITECT }),
      });
      expect(transfer.status, await transfer.text()).toBe(200);
      const transferred = await daemonClient.sendRoute(
        "PUT",
        `/api/v2/issues/${target}/role-holder-set`,
        JSON.stringify({ actor: DAEMON_ACTOR, holders: [{ role: "architect", session: HOLDER }] })
      );
      expect(transferred).toMatchObject({ payload: { holders: expect.any(Array) } });
      expect((await holderClient.getIssueGoal(target)).goal).toMatchObject({
        goal_id: reopened.goal_id,
        holder: { kind: "architect_role", session_id: HOLDER },
      });
      expect(await eventRows(target, "goal.moved")).toEqual([]);
      expect(await eventRows(target, "goal.started")).toHaveLength(2);
      const heldGoals = (await holderClient.getSessionGoals(HOLDER)).goals;
      expect(heldGoals).toHaveLength(2);
      expect(heldGoals.map(({ goal }) => goal.goal_id).sort()).toEqual(
        [acting.goal_id, reopened.goal_id].sort()
      );

      await upload(target, "plan.md", PLAN);
      printed(
        await checkIn(target, HOLDER, {
          block_id: "review",
          revision: 1,
          state: "done",
          evidence_url: `dispatch://${target}/spec`,
        })
      );
      const { items } = await architectClient.getIssueItems(target);
      if (!Array.isArray(items)) throw new Error("The Legion issue did not return an items array.");
      const ownerItems = items.filter(({ kind }) => kind === "owner");
      expect(ownerItems.map(({ block_id }) => block_id).sort()).toEqual(["review", "ship"]);
      const openOwnerItems = ownerItems.filter(({ state }) => state === "open");
      expect(openOwnerItems.map(({ block_id }) => block_id)).toEqual(["ship"]);
      const current = await asPerson<{ last_seq: number }>("GET", `/api/v1/issues/${target}`);
      const closed = await daemonClient.sendRoute(
        "PATCH",
        `/api/v1/issues/${target}`,
        JSON.stringify({ status: "done", expected_sequence: current.last_seq, actor: DAEMON_ACTOR })
      );
      expect(closed).toMatchObject({ payload: { status: "done" } });
      await checkDelivery(
        target,
        "goal.ended",
        [roleTopic(role)],
        {
          goal_id: reopened.goal_id,
          end_reason: "issue_done",
          open_item_ids: openOwnerItems.map(({ item_id }) => item_id),
        },
        [legacyAgentSubject(HOLDER)]
      );
      const cleared = await daemonClient.sendRoute(
        "PUT",
        `/api/v2/issues/${target}/role-holder-set`,
        JSON.stringify({ actor: DAEMON_ACTOR, holders: [] })
      );
      expect(cleared).toMatchObject({ payload: { holders: [] } });
      await asPerson("PATCH", `/api/v1/issues/${target}`, { status: "in_progress" });
      const grantedAgain = (await holderClient.getIssueGoal(target)).goal;
      if (!grantedAgain)
        throw new Error("Reopening without a published architect did not grant a goal.");
      expect(grantedAgain).toMatchObject({ holder: { kind: "architect_role", session_id: null } });
      expect(grantedAgain.goal_id).not.toBe(reopened.goal_id);
      const publishedAgain = await daemonClient.sendRoute(
        "PUT",
        `/api/v2/issues/${target}/role-holder-set`,
        JSON.stringify({ actor: DAEMON_ACTOR, holders: [{ role: "architect", session: HOLDER }] })
      );
      expect(publishedAgain).toMatchObject({ payload: { holders: expect.any(Array) } });
      expect((await holderClient.getIssueGoal(target)).goal).toMatchObject({
        goal_id: grantedAgain.goal_id,
        holder: { kind: "architect_role", session_id: HOLDER },
      });
      await until("the reopened goal is recorded without delivery", async () =>
        (await eventRows(target, "goal.started")).some(
          ({ payload, settled }) => payload.goal_id === grantedAgain.goal_id && settled
        )
      );
      const starts = await eventRows(target, "goal.started");
      expect(starts).toHaveLength(3);
      const regrant = starts.find(({ payload }) => payload.goal_id === grantedAgain.goal_id);
      expect(regrant).toMatchObject({ notify: false, destinations: [] });
      expect(delivered.filter(({ event }) => event === regrant?.id)).toEqual([]);
      await upload(other, "plan.md", PLAN);
      printed(
        await checkIn(other, HOLDER, {
          block_id: "review",
          revision: 1,
          state: "done",
          evidence_url: `dispatch://${other}/spec`,
        })
      );
      const otherItems = (await holderClient.getIssueItems(other)).items;
      if (!Array.isArray(otherItems))
        throw new Error("The second issue did not return an items array.");
      expect(otherItems).toHaveLength(2);
      const openOtherItems = otherItems.filter(({ state }) => state === "open");
      expect(openOtherItems.map(({ block_id }) => block_id)).toEqual(["ship"]);
      await asPerson("PATCH", `/api/v1/issues/${other}`, { status: "done" });
      await checkDelivery(other, "goal.stopped", [legacyAgentSubject(HOLDER)], {
        goal_id: acting.goal_id,
        open_item_ids: openOtherItems.map(({ item_id }) => item_id),
      });

      // A real reply to the person's ask proves the same Inbox read can see an issue notification.
      const inboxPath = `/api/v1/me/replies?issue=${issue}&kind=reply,agent&state=inbox`;
      expect(await asPerson("GET", inboxPath)).toMatchObject({ total: 0 });
      const ask = await asPerson<{ id: string }>("POST", `/api/v1/issues/${issue}/asks`, {
        question: "What did the goal verification find?",
      });
      await asPerson("POST", `/api/v1/asks/${ask.id}/resolve`, {
        kind: "resolved",
        reason: "The goal verification result is known.",
      });
      const inboxControl = printed<{ id: string }>(
        await runAs(NEXT, "api", [
          "--path",
          `/api/v1/issues/${issue}/comments`,
          "--method",
          "POST",
          "--body",
          JSON.stringify({ ask_id: ask.id, body: "The Dispatch goal verification passed." }),
        ])
      );
      await until("the person's Inbox contains the control reply", async () =>
        JSON.stringify(await asPerson("GET", inboxPath)).includes(inboxControl.id)
      );

      const promoted = (await createIssue(PROJECT, "Legion takes over an issue with a goal")).key;
      const previous = printed<IssueGoal>(await start(promoted, NEXT)).goal;
      if (!previous) throw new Error("The person's start did not return the direct goal.");
      expect(previous.holder).toEqual({ kind: "session", session_id: NEXT });
      await asPerson("PATCH", `/api/v1/issues/${promoted}`, { labels: ["legion"] });
      const promotedRole = roleToken(PROJECT.toLowerCase(), promoted, "architect");
      const promotedClaim = await fetch(`${listenerURL}/v1/roles/set`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ role: promotedRole, session_id: ARCHITECT }),
      });
      expect(promotedClaim.status, await promotedClaim.text()).toBe(200);
      const holder = {
        role: "architect",
        session: ARCHITECT,
        claim: promotedRole,
        works_step: true,
      };
      const roleSetPath = `/api/v2/issues/${promoted}/role-holder-session-set`;
      const roleSetBody = JSON.stringify({ actor: DAEMON_ACTOR, holders: [holder] });
      const firstRoleSet = await daemonClient.sendRoute("PUT", roleSetPath, roleSetBody);
      expect(firstRoleSet).toMatchObject({ payload: { issue: promoted, holders: [holder] } });
      const architectGoal = {
        ...previous,
        holder: { kind: "architect_role", session_id: ARCHITECT },
      } satisfies NonNullable<IssueGoal["goal"]>;
      expect(await architectClient.getIssueGoal(promoted)).toEqual({ goal: architectGoal });
      expect((await nextClient.getSessionGoals(NEXT)).goals).toEqual([]);
      await expect(
        nextClient.recordGoalLocalEnd(previous.goal_id, {
          session_id: NEXT,
          kind: "drop",
          host_goal_id: "host-goal-before-promotion",
        })
      ).rejects.toMatchObject({ status: 403 });

      const repeatedRoleSet = await daemonClient.sendRoute("PUT", roleSetPath, roleSetBody);
      expect(repeatedRoleSet).toMatchObject({
        payload: {
          issue: promoted,
          holders: [holder],
          write_recipients: { known: true, event_ids: [], items: [] },
        },
      });
      expect(await architectClient.getIssueGoal(promoted)).toEqual({ goal: architectGoal });
      await checkDelivery(promoted, "goal.started", [legacyAgentSubject(NEXT)], {
        goal_id: previous.goal_id,
        holder: previous.holder,
      });
      await checkDelivery(promoted, "goal.moved", [legacyAgentSubject(NEXT)], {
        goal_id: previous.goal_id,
        issue: promoted,
        from: previous.holder,
        to: architectGoal.holder,
      });
      expect(await eventRows(promoted, "goal.ended")).toEqual([]);
      expect(await eventRows(promoted, "goal.stopped")).toEqual([]);

      await asPerson("PATCH", `/api/v1/issues/${promoted}`, { labels: [] });
      expect(await nextClient.getIssueItems(promoted)).toMatchObject({ legion_managed: false });
      expect(printed<IssueGoal>(await start(promoted, NEXT)).goal).toEqual(previous);
      await until(
        "the move back to a direct session settles",
        async () => (await eventRows(promoted, "goal.moved")).at(1)?.settled === true
      );
      const moves = await eventRows(promoted, "goal.moved");
      expect(moves).toHaveLength(2);
      const returned = moves[1];
      if (!returned) throw new Error("The move back did not record an event.");
      expect(returned.payload).toMatchObject({
        goal_id: previous.goal_id,
        from: architectGoal.holder,
        to: previous.holder,
      });
      expect(returned.destinations).toEqual([legacyAgentSubject(NEXT)]);
      await until("the move back reaches the named session", () =>
        delivered.some(
          ({ event, subject }) => event === returned.id && subject === deliverSubject(NEXT)
        )
      );
      expect(
        [
          ...new Set(
            delivered.filter(({ event }) => event === returned.id).map(({ subject }) => subject)
          ),
        ].sort()
      ).toEqual([legacyAgentSubject(NEXT), deliverSubject(NEXT)].sort());
    } finally {
      subscription.unsubscribe();
    }
  }, 120_000);
});
