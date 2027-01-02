import { expect, test } from "bun:test";
import { LISTENER_CALL_RETRY_DELAY_MS } from "@legion/contracts";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import { onEnvoyRoleRegained } from "@legion/pi-shared/role-claim-bridge";
import { settled, until } from "@legion/test-fixtures/wait";
import { SHUTDOWN_DEADLINE_MS } from "../src/session-shutdown";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
  plainIntervals,
  rowLogSink,
  rowProbe,
  sessionContext,
  settle,
  useExtensionHarness,
  withEnvoyTimings,
} from "../test/extension-harness";
import { claimGranted, inRow, response, responseWithRegistration } from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

const ROLE = "legion-controller";

function noHolder(): Response {
  return Response.json({ error: `no holder for role ${ROLE}` }, { status: 404 });
}

function handsBackRole(path: string, init: RequestInit | undefined): boolean {
  if (path !== "/v1/interests/unsubscribe") return false;
  const body = JSON.parse(init?.body?.toString() ?? "{}") as { readonly topics?: unknown };
  return Array.isArray(body.topics) && body.topics.includes(`notifications.role.${ROLE}`);
}

function deregisters(session: string, path: string, init: RequestInit | undefined): boolean {
  return init?.method === "DELETE" && path === `/v1/sessions/${session}`;
}

async function heldOn(held: (() => void)[]): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  held.push(resolve);
  await promise;
}

function stoppingHost(sessionID: string) {
  const fixture = createPi();
  const intervals: (() => void)[] = [];
  const notifications: string[] = [];
  const base = sessionContext(sessionID);
  const context: SessionContext = {
    ...base,
    setInterval: (callback) => intervals.push(callback),
    ui: { ...base.ui, notify: (message) => notifications.push(message) },
  };
  return { fixture, intervals, notifications, context };
}

const REFUSED_ROOT = "notifications.github.acme.priv";

async function projectRefusedSession(query: string, session: string) {
  let holding = false;
  const held: (() => void)[] = [];
  const registrations: string[][] = [];
  globalThis.fetch = async (input, init) => {
    const url = new URL(input.toString());
    const body = init?.body === undefined ? undefined : JSON.parse(init.body.toString());
    if (url.pathname === "/v1/interests/subscribe") {
      const topics: string[] = Array.isArray(body?.topics) ? body.topics : [];
      registrations.push(topics);
      const refused = topics.filter((topic) => topic.startsWith(REFUSED_ROOT));
      if (holding && refused.length > 0) {
        await heldOn(held);
        return Response.json(projectRefusal(refused), { status: 403 });
      }
    }
    return responseWithRegistration(input, init, {});
  };
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
  const { fixture, intervals, notifications, context } = stoppingHost(session);
  await envoyExtension(fixture.pi);
  await fixture.handlers.get("session_start")?.({}, context);
  const subscribeTool = fixture.tools.find((tool) => tool.name === "envoy_subscribe");
  if (subscribeTool === undefined) throw new Error("envoy_subscribe was not registered");
  const subscribed = await subscribeTool.execute("", {
    topics: [`${REFUSED_ROOT}.>`, "notifications.dispatch.issue.PRIV-1.>"],
  });
  expect(subscribed.isError).toBeFalsy();
  return {
    fixture,
    context,
    intervals,
    notifications,
    registrations,
    held,
    hold: () => {
      holding = true;
    },
    toldInTranscript: () =>
      fixture.entries
        .map((entry) => ("data" in entry ? entry.data : undefined))
        .map((data) =>
          typeof data === "object" &&
          data !== null &&
          "content" in data &&
          typeof data.content === "string"
            ? data.content
            : ""
        )
        .filter((content) => content.includes(REFUSED_ROOT)),
  };
}

// If this test fails because it is brittle, delete it.
test(
  "a project refusal answered after the stop began registers nothing again and tells nothing",
  inRow(async () => {
    const run = await projectRefusedSession("refused-while-stopping", "ses_refused_while_stopping");
    try {
      run.hold();
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's registration on the wire",
        rowProbe(() => run.held.length === 1)
      );
      const heldAt = run.registrations.length;

      const stopping = run.fixture.handlers.get("session_shutdown")?.({}, run.context);
      for (const answer of run.held.splice(0)) answer();
      await settled("the session's stop to end", Promise.resolve(stopping));
      await settle();

      expect(run.registrations.slice(heldAt)).toEqual([]);
      expect(run.toldInTranscript()).toEqual([]);
      expect(run.notifications.filter((message) => message.includes(REFUSED_ROOT))).toEqual([]);
    } finally {
      for (const answer of run.held.splice(0)) answer();
      await run.fixture.handlers.get("session_shutdown")?.({}, run.context);
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "control: a project refusal answered with no stop begun registers the rest again and tells the session",
  inRow(async () => {
    const run = await projectRefusedSession("refused-no-stop", "ses_refused_no_stop");
    try {
      run.hold();
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's registration on the wire",
        rowProbe(() => run.held.length === 1)
      );
      const heldAt = run.registrations.length;

      for (const answer of run.held.splice(0)) answer();
      await until(
        "the registration of the rest",
        rowProbe(() => run.registrations.length > heldAt)
      );
      await settle();

      expect(
        run.registrations
          .slice(heldAt)
          .map((topics) => topics.filter((topic) => topic.startsWith(REFUSED_ROOT)))
      ).toEqual(run.registrations.slice(heldAt).map(() => []));
      expect(run.toldInTranscript()).not.toEqual([]);
      expect(run.notifications.filter((message) => message.includes(REFUSED_ROOT))).not.toEqual([]);
    } finally {
      for (const answer of run.held.splice(0)) answer();
      await run.fixture.handlers.get("session_shutdown")?.({}, run.context);
    }
  })
);

async function roleSession(query: string, session: string) {
  let holds = true;
  let handedBack = false;
  let failing = false;
  let refusingFor: string | undefined;
  let holdingRegistration = false;
  let holdingClaim = false;
  let holdingDeletes = false;
  let registrations = 0;
  const requests: string[] = [];
  const claims: string[] = [];
  const held = {
    registrations: [] as (() => void)[],
    claims: [] as (() => void)[],
    deletes: [] as (() => void)[],
  };
  globalThis.fetch = async (input, init) => {
    const path = new URL(input.toString()).pathname;
    requests.push(`${init?.method ?? "GET"} ${path}`);
    if (path === `/v1/roles/${ROLE}`) {
      return holds ? response({ role: ROLE, holder: session, last_seen: 1 }) : noHolder();
    }
    if (path === "/v1/roles/set") {
      claims.push(String(init?.body));
      if (holdingClaim) {
        holdingClaim = false;
        await heldOn(held.claims);
      }
      if (refusingFor !== undefined) {
        return Response.json(
          { error: `role ${ROLE} is held`, role: ROLE, holder: refusingFor },
          { status: 409 }
        );
      }
      return failing
        ? Response.json({ error: "the listener failed" }, { status: 500 })
        : claimGranted(session, ROLE);
    }
    if (handsBackRole(path, init)) {
      holds = false;
      handedBack = true;
    }
    if (deregisters(session, path, init) && holdingDeletes) await heldOn(held.deletes);
    if (path === "/v1/interests/subscribe") {
      registrations += 1;
      if (holdingRegistration) {
        holdingRegistration = false;
        await heldOn(held.registrations);
      }
    }
    return responseWithRegistration(input, init, {});
  };
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
  const regained: string[] = [];
  onEnvoyRoleRegained(async (role, reason) => {
    regained.push(`${role}:${reason}`);
  });
  const { fixture, intervals, notifications, context } = stoppingHost(session);
  await envoyExtension(fixture.pi);
  await fixture.handlers.get("session_start")?.({}, context);
  const roleTool = fixture.tools.find((tool) => tool.name === "envoy_role_set");
  if (roleTool === undefined) throw new Error("envoy_role_set was not registered");
  return {
    fixture,
    context,
    intervals,
    notifications,
    requests,
    claims,
    regained,
    held,
    registrations: () => registrations,
    handedBack: () => handedBack,
    claimRole: () => roleTool.execute("", { role: ROLE }),
    loseClaim: () => {
      holds = false;
    },
    failClaims: () => {
      failing = true;
    },
    refuseClaims: (holder: string) => {
      refusingFor = holder;
    },
    holdRegistration: () => {
      holdingRegistration = true;
    },
    holdClaim: () => {
      holdingClaim = true;
    },
    holdDeletes: () => {
      holdingDeletes = true;
    },
    stop: () => fixture.handlers.get("session_shutdown")?.({}, context),
    end: async () => {
      holdingDeletes = false;
      for (const answer of Object.values(held).flatMap((calls) => calls.splice(0))) answer();
      await fixture.handlers.get("session_shutdown")?.({}, context);
    },
  };
}

// If this test fails because it is brittle, delete it.
test(
  "a heartbeat's registration accepted after the stop began makes no role move and tells nothing",
  inRow(async () => {
    const run = await roleSession("accepted-while-stopping", "ses_accepted_while_stopping");
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.holdRegistration();
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's registration on the wire",
        rowProbe(() => run.held.registrations.length === 1)
      );
      const notified = run.notifications.length;

      const beforeStop = run.requests.length;
      const stopping = run.stop();
      await until("the stop's hand-back of the role", rowProbe(run.handedBack));
      for (const answer of run.held.registrations.splice(0)) answer();
      await settled("the session's stop to end", Promise.resolve(stopping));
      await settle();

      expect(
        run.requests.slice(beforeStop).filter((request) => request.includes("/v1/roles/"))
      ).toEqual([]);
      expect(run.regained).toEqual([]);
      expect(run.notifications.slice(notified)).toEqual([]);
    } finally {
      await run.end();
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "control: a heartbeat's registration accepted with no stop begun after the listener lost the claim claims the role back and fires the regain hook",
  inRow(async () => {
    const run = await roleSession("accepted-no-stop", "ses_accepted_no_stop");
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.holdRegistration();
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's registration on the wire",
        rowProbe(() => run.held.registrations.length === 1)
      );

      const before = run.requests.length;
      run.loseClaim();
      for (const answer of run.held.registrations.splice(0)) answer();
      await until(
        "the regain hook",
        rowProbe(() => run.regained.length > 0)
      );
      await settle();

      expect(
        run.requests.slice(before).filter((request) => request.includes("/v1/roles/"))
      ).toEqual([`GET /v1/roles/${ROLE}`, "POST /v1/roles/set"]);
      expect(run.regained).toEqual([`${ROLE}:reclaimed`]);
    } finally {
      await run.end();
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "control: a heartbeat's role move with no stop begun whose claim the listener refuses naming another holder tells the pane",
  inRow(async () => {
    const run = await roleSession("move-refused-no-stop", "ses_move_refused_no_stop");
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.loseClaim();
      run.refuseClaims("ses_other_holder");
      const notified = run.notifications.length;

      plainIntervals()[0]?.();
      await until(
        "the pane's note of the role move",
        rowProbe(() => run.notifications.length > notified)
      );
      await settle();

      expect(run.notifications.slice(notified)).toEqual([
        expect.stringContaining(`role ${ROLE} is now held by session ses_other_holder`),
      ]);
    } finally {
      await run.end();
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "a heartbeat's role claim that fails after the stop began tells the pane nothing",
  inRow(async () => {
    const run = await roleSession("claim-failed-while-stopping", "ses_claim_failed_while_stopping");
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.loseClaim();
      run.failClaims();
      run.holdClaim();
      const claimed = run.claims.length;
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's role claim on the wire",
        rowProbe(() => run.held.claims.length === 1)
      );
      const notified = run.notifications.length;

      await run.stop();
      await onPassClock(async (clock) => {
        for (const answer of run.held.claims.splice(0)) answer();
        await clock.steps(LISTENER_CALL_RETRY_DELAY_MS * 4);
      });
      await settle();

      expect(run.claims.length - claimed).toBe(1);
      expect(run.notifications.slice(notified)).toEqual([]);
    } finally {
      await run.end();
    }
  })
);

test(
  "control: a heartbeat's role claim that fails with no stop begun is retried and logged",
  inRow(async () => {
    const run = await roleSession("claim-failed-no-stop", "ses_claim_failed_no_stop");
    const warnings: string[] = [];
    const stopSink = rowLogSink((entry) => {
      if (entry.level === "warn") warnings.push(entry.message);
    });
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.loseClaim();
      run.failClaims();
      run.holdClaim();
      const claimed = run.claims.length;
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's role claim on the wire",
        rowProbe(() => run.held.claims.length === 1)
      );
      const notified = run.notifications.length;

      await onPassClock(async (clock) => {
        for (const answer of run.held.claims.splice(0)) answer();
        await clock.steps(LISTENER_CALL_RETRY_DELAY_MS * 4);
      });
      await settle();

      expect(run.claims.length - claimed).toBeGreaterThan(1);
      expect(run.notifications.slice(notified)).toEqual([]);
      expect(warnings.filter((m) => m.includes("registry heartbeat failed"))).not.toEqual([]);
    } finally {
      stopSink();
      await run.end();
    }
  })
);

async function heldRegistrationSession(query: string, session: string) {
  let holding = false;
  const held: (() => void)[] = [];
  globalThis.fetch = async (input, init) => {
    if (new URL(input.toString()).pathname === "/v1/interests/subscribe" && holding) {
      holding = false;
      await heldOn(held);
    }
    return responseWithRegistration(input, init, {});
  };
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?${query}`);
  const { fixture, intervals, notifications, context } = stoppingHost(session);
  await envoyExtension(fixture.pi);
  await fixture.handlers.get("session_start")?.({}, context);
  return {
    fixture,
    context,
    intervals,
    notifications,
    held,
    hold: () => {
      holding = true;
    },
  };
}

test(
  "a heartbeat's pass abandoned at its deadline after the stop began tells the pane nothing",
  inRow(async () => {
    const passDeadlineMs = 1_000;
    await withEnvoyTimings({ heartbeatMs: 25, passDeadlineMs }, async () => {
      const run = await heldRegistrationSession(
        "abandoned-while-stopping",
        "ses_abandoned_while_stopping"
      );
      try {
        run.hold();
        const notified = run.notifications.length;
        await onPassClock(async (clock) => {
          plainIntervals()[0]?.();
          await clock.hold("the heartbeat's registration on the wire", () => run.held.length === 1);
          expect(run.notifications.slice(notified)).toEqual([]);

          await clock.stepping(
            "the stop",
            run.fixture.handlers.get("session_shutdown")?.({}, run.context),
            SHUTDOWN_DEADLINE_MS
          );
          await clock.steps(passDeadlineMs * 2);
        });
        await settle();

        expect(run.notifications.slice(notified)).toEqual([]);
      } finally {
        for (const answer of run.held.splice(0)) answer();
        await run.fixture.handlers.get("session_shutdown")?.({}, run.context);
      }
    });
  })
);

test(
  "control: a heartbeat's pass abandoned at its deadline with no stop begun logs the stall",
  inRow(async () => {
    const passDeadlineMs = 1_000;
    await withEnvoyTimings({ heartbeatMs: 25, passDeadlineMs }, async () => {
      const run = await heldRegistrationSession("abandoned-no-stop", "ses_abandoned_no_stop");
      const warnings: string[] = [];
      const stopSink = rowLogSink((entry) => {
        if (entry.level === "warn") warnings.push(entry.message);
      });
      try {
        run.hold();
        const notified = run.notifications.length;
        await onPassClock(async (clock) => {
          plainIntervals()[0]?.();
          await clock.hold("the heartbeat's registration on the wire", () => run.held.length === 1);
          await clock.steps(passDeadlineMs);
        });
        await settle();

        expect(run.notifications.slice(notified)).toHaveLength(0);
        expect(
          warnings.filter((message) => message === "envoy: reconcile pass stalled")
        ).toHaveLength(1);
      } finally {
        for (const answer of run.held.splice(0)) answer();
        await run.fixture.handlers.get("session_shutdown")?.({}, run.context);
        stopSink();
      }
    });
  })
);

// If this test fails because it is brittle, delete it.
test(
  "a heartbeat's role claim granted after the stop began fires no regain hook and tells nothing",
  inRow(async () => {
    const run = await roleSession("reclaimed-while-stopping", "ses_reclaimed_while_stopping");
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.loseClaim();
      run.holdClaim();
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's role claim on the wire",
        rowProbe(() => run.held.claims.length === 1)
      );
      const notified = run.notifications.length;

      run.holdDeletes();
      const stopping = run.stop();
      await until(
        "the stop's deregistration on the wire",
        rowProbe(() => run.held.deletes.length === 1)
      );
      for (const answer of run.held.claims.splice(0)) answer();
      await settle();

      expect(run.regained).toEqual([]);
      expect(run.notifications.slice(notified)).toEqual([]);
      for (const answer of run.held.deletes.splice(0)) answer();
      await settled("the session's stop to end", Promise.resolve(stopping));
    } finally {
      await run.end();
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "control: a heartbeat's role claim granted with no stop begun fires the regain hook",
  inRow(async () => {
    const run = await roleSession("reclaimed-no-stop", "ses_reclaimed_no_stop");
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.loseClaim();
      run.holdClaim();
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's role claim on the wire",
        rowProbe(() => run.held.claims.length === 1)
      );

      for (const answer of run.held.claims.splice(0)) answer();
      await until(
        "the regain hook",
        rowProbe(() => run.regained.length > 0)
      );
      await settle();

      expect(run.regained).toEqual([`${ROLE}:reclaimed`]);
    } finally {
      await run.end();
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "a role move that waits its turn when the stop begins claims nothing and tells nothing",
  inRow(async () => {
    const run = await roleSession("queued-while-stopping", "ses_queued_while_stopping");
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.holdClaim();
      const claiming = run.claimRole();
      await until(
        "the tool's claim on the wire",
        rowProbe(() => run.held.claims.length === 1)
      );
      const registered = run.registrations();
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's registration",
        rowProbe(() => run.registrations() > registered)
      );
      await settle();
      const notified = run.notifications.length;

      const claimsBeforeStop = run.claims.length;
      run.holdDeletes();
      const stopping = run.stop();
      await until("the stop's hand-back of the role", rowProbe(run.handedBack));
      await until(
        "the stop's deregistration on the wire",
        rowProbe(() => run.held.deletes.length === 1)
      );
      for (const answer of run.held.claims.splice(0)) answer();
      const claimed = await settled("the tool's claim to end", claiming);
      await settle();

      expect(run.claims.slice(claimsBeforeStop)).toEqual([]);
      expect(run.regained).toEqual([]);
      expect(run.notifications.slice(notified)).toEqual([]);
      expect(claimed).toMatchObject({
        isError: true,
        content: [
          {
            type: "text",
            text: `this session is stopping, so it claims no role: role ${ROLE} is not held here`,
          },
        ],
      });
      for (const answer of run.held.deletes.splice(0)) answer();
      await settled("the session's stop to end", Promise.resolve(stopping));
    } finally {
      await run.end();
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "control: a role move that waits its turn with no stop begun claims the role back and fires the regain hook",
  inRow(async () => {
    const run = await roleSession("queued-no-stop", "ses_queued_no_stop");
    try {
      expect((await run.claimRole()).isError).toBeFalsy();
      run.holdClaim();
      const claiming = run.claimRole();
      await until(
        "the tool's claim on the wire",
        rowProbe(() => run.held.claims.length === 1)
      );
      const registered = run.registrations();
      plainIntervals()[0]?.();
      await until(
        "the heartbeat's registration",
        rowProbe(() => run.registrations() > registered)
      );
      await settle();

      const claimsBefore = run.claims.length;
      run.loseClaim();
      for (const answer of run.held.claims.splice(0)) answer();
      const claimed = await settled("the tool's claim to end", claiming);
      await until(
        "the regain hook",
        rowProbe(() => run.regained.length > 0)
      );
      await settle();

      expect(run.claims.slice(claimsBefore)).not.toEqual([]);
      expect(run.regained).toEqual([`${ROLE}:reclaimed`]);
      expect(claimed.isError).toBeFalsy();
    } finally {
      await run.end();
    }
  })
);

// If this test fails because it is brittle, delete it.
test(
  "envoy_role_set called once the stop has begun is refused naming the stop and sends nothing",
  inRow(async () => {
    const session = "ses_role_set_while_stopping";
    let stopBegan = false;
    const heldDeletes: (() => void)[] = [];
    const roleCallsAfterStop: string[] = [];
    globalThis.fetch = async (input, init) => {
      const path = new URL(input.toString()).pathname;
      if (stopBegan && path.startsWith("/v1/roles/")) roleCallsAfterStop.push(path);
      if (path === "/v1/roles/set") return claimGranted(session, ROLE);
      if (deregisters(session, path, init)) await heldOn(heldDeletes);
      return responseWithRegistration(input, init, {});
    };
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?role-set-while-stopping"
    );
    const { fixture, context } = stoppingHost(session);
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    const roleTool = fixture.tools.find((tool) => tool.name === "envoy_role_set");
    if (roleTool === undefined) throw new Error("envoy_role_set was not registered");

    try {
      stopBegan = true;
      const stopping = fixture.handlers.get("session_shutdown")?.({}, context);
      await until(
        "the stop's deregistration on the wire",
        rowProbe(() => heldDeletes.length === 1)
      );

      const refused = await roleTool.execute("", { role: ROLE });
      await settle();

      expect(roleCallsAfterStop).toEqual([]);
      expect(refused).toMatchObject({
        isError: true,
        content: [
          {
            type: "text",
            text: `this session is stopping, so it claims no role: role ${ROLE} is not held here`,
          },
        ],
      });
      for (const answer of heldDeletes.splice(0)) answer();
      await settled("the session's stop to end", Promise.resolve(stopping));
    } finally {
      for (const answer of heldDeletes.splice(0)) answer();
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  })
);
