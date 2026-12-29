import { describe, expect, test } from "bun:test";
import {
  frame,
  opens,
  registerOnce,
  relaySocketFixtures,
  until,
} from "../../test/relay-socket-fixtures";
import { startRelaySocketStandIn } from "../../test/relay-socket-stand-in";
import { consumerDelivery, projectRefusal } from "../../test/subscribe-answer";
import { brokerCredential } from "../broker-credential";
import { createConsumerDelivery } from "../consumer-delivery";
import {
  type InboundUnavailable,
  inboundRestoredNoticeText,
  inboundUnavailable,
} from "../inbound-outage";
import {
  NoRelaySubjectError,
  type RegisteringRelay,
  RegistrationStoppingError,
  registerWithRelay,
} from "../relay-registration";
import { createEnvoyClient, EnvoyApiError, expandSubscriptionTopics } from "../transport";

const { started, standIn, podEnvironment, opened } = relaySocketFixtures("relay-registration");

const encoder = new TextEncoder();

const AGENT = "notifications.agent.ses_a";
const ISSUE_TOPIC = "notifications.dispatch.issue.DSP-1.>";

describe("one registration", () => {
  const UNCAPTURED = "notifications.team";
  const TEAM = "notifications.team.deploys";

  function fakeRelay() {
    const followed: string[][] = [];
    const unfollowed: string[][] = [];
    return {
      followed,
      unfollowed,
      setFollowed: (topics: Iterable<string>) => followed.push([...topics]),
      unfollow: (topics: Iterable<string>) => unfollowed.push([...topics]),
      registration: () => ({ consumer: true, epoch: "epoch-1" }) as const,
    };
  }

  const quiet = { drop: () => undefined, log: () => undefined } as const;

  function refusal(status: number, body: Readonly<Record<string, unknown>>): EnvoyApiError {
    return new EnvoyApiError({
      method: "POST",
      url: "http://listener.example/v1/interests/subscribe",
      status,
      responseBody: JSON.stringify(body),
    });
  }

  async function overlappingRefusals(
    relay: RegisteringRelay,
    followed: Set<string>,
    denied: string,
    meanwhile: () => void
  ): Promise<(readonly string[])[]> {
    const sent: (readonly string[])[] = [];
    const refusedNow = () => refusal(403, projectRefusal([denied]));
    const registration = (answer: (topics: readonly string[]) => Promise<string>) =>
      registerWithRelay({
        counts: () => true,
        relay,
        ownAgentSubject: AGENT,
        followed: () => followed,
        outage: inboundUnavailable(() => undefined),
        send: (topics) => {
          sent.push(topics);
          return answer(topics);
        },
        answered: () => undefined,
        drop: (topics) => {
          for (const topic of topics) followed.delete(topic);
        },
        log: () => undefined,
      });
    const firstAnswer = Promise.withResolvers<string>();
    let firstSent = false;
    const first = registration(() => {
      if (firstSent) return Promise.resolve("registered again");
      firstSent = true;
      return firstAnswer.promise;
    });
    meanwhile();
    await registration((topics) =>
      topics.includes(denied) ? Promise.reject(refusedNow()) : Promise.resolve("registered")
    );
    firstAnswer.reject(refusedNow());
    await first;
    return sent;
  }

  function deliveryToHost() {
    const handed: string[] = [];
    const receipts: string[] = [];
    const delivery = createConsumerDelivery({
      sessionID: "ses_a",
      host: {
        deliver: (frame) => {
          handed.push(frame.subject);
          frame.done();
        },
        gap: () => undefined,
        log: () => undefined,
      },
      publish: (_reply, body) => {
        receipts.push(body);
      },
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
    });
    const handedAfter = async (subject: string): Promise<readonly string[]> => {
      const headers: Record<string, string> = {
        "Envoy-Subject": subject,
        "Envoy-Stream-Seq": "1",
        "Envoy-Stream-Id": "stream-1",
        "Envoy-Delivered": "1",
        "Envoy-Stored-At": new Date().toISOString(),
      };
      delivery.receive({
        reply: "notifications.envoy.relayreply.one",
        headers: { get: (name) => headers[name] ?? "" },
        data: new TextEncoder().encode(JSON.stringify({ event_id: "evt-1", source: "agent" })),
      });
      await until(
        () => receipts.includes("done"),
        () => `the frame was never answered done; receipts ${JSON.stringify(receipts)}`
      );
      return handed;
    };
    return { delivery, handedAfter };
  }

  test("carries every followed topic but another session's private one, and takes the answer", async () => {
    const relay = fakeRelay();
    const told: string[] = [];
    const answers: string[] = [];
    const sent: { topics: readonly string[]; epoch: string }[] = [];

    const result = await registerWithRelay({
      counts: () => true,
      relay,
      ownAgentSubject: AGENT,
      followed: () => [TEAM, UNCAPTURED, "notifications.agent.ses_b"],
      outage: inboundUnavailable(({ why }) => told.push(why), {
        restored: () => told.push("restored"),
      }),
      send: (topics, delivery) => {
        sent.push({ topics, epoch: delivery.epoch });
        return Promise.resolve("registered");
      },
      answered: (answer) => answers.push(answer),
      ...quiet,
    });

    expect(sent).toEqual([{ topics: [AGENT, TEAM, UNCAPTURED], epoch: "epoch-1" }]);
    expect(relay.followed).toEqual([[AGENT, TEAM, UNCAPTURED]]);
    expect([result, answers, told]).toEqual(["registered", ["registered"], []]);
  });

  // If this test fails because it is brittle, delete it.
  test("a session whose relay could not be opened says why in the refusal and in the one outage notice", async () => {
    const told: string[] = [];
    const refusal = await registerWithRelay({
      counts: () => true,
      relay: undefined,
      relayMissing: "Authentication Timeout",
      ownAgentSubject: AGENT,
      followed: () => [TEAM],
      outage: inboundUnavailable(({ why }) => told.push(why), {
        firstOpenBoundMs: 0,
        restored: () => told.push("restored"),
      }),
      send: () => Promise.resolve("registered"),
      answered: () => undefined,
      ...quiet,
    }).catch((error: unknown) => error);

    const expected =
      "this session holds no relay subject, so the listener can give it no consumer and it can receive nothing, because its relay subject could not be opened: Authentication Timeout";
    if (!(refusal instanceof NoRelaySubjectError))
      throw new Error(`no refusal: ${String(refusal)}`);
    expect(refusal.message).toBe(expected);
    expect(told).toEqual([expected]);
  });

  test("a refused registration tells the session once and takes no answer", async () => {
    const relay = fakeRelay();
    const told: string[] = [];
    const answers: string[] = [];

    await expect(
      registerWithRelay({
        counts: () => true,
        relay,
        ownAgentSubject: AGENT,
        followed: () => [TEAM],
        outage: inboundUnavailable(({ why }) => told.push(why), {
          restored: () => told.push("restored"),
        }),
        send: () => Promise.reject(new Error("no_grant")),
        answered: (answer: string) => answers.push(answer),
        ...quiet,
      })
    ).rejects.toThrow("no_grant");

    expect(relay.followed).toEqual([[AGENT, TEAM]]);
    expect([answers, told]).toEqual([[], ["no_grant"]]);
  });

  test("a registration accepted after an outage tells the session once that it receives again", async () => {
    const told: string[] = [];
    const outage = inboundUnavailable(({ why }) => told.push(why), {
      restored: () => told.push("restored"),
    });
    let refuse = true;
    const register = () =>
      registerWithRelay({
        counts: () => true,
        relay: fakeRelay(),
        ownAgentSubject: AGENT,
        followed: () => [TEAM],
        outage,
        send: () =>
          refuse ? Promise.reject(new Error("no_grant")) : Promise.resolve("registered"),
        answered: () => undefined,
        ...quiet,
      }).catch(() => undefined);

    await register();
    await register();
    refuse = false;
    await register();
    await register();
    expect(told).toEqual(["no_grant", "restored"]);
    refuse = true;
    await register();
    refuse = false;
    await register();
    expect(told).toEqual(["no_grant", "restored", "no_grant", "restored"]);
    expect(inboundRestoredNoticeText("refused")).toContain("Envoy inbound restored");
  });

  test("any other refusal is a refusal as before: nothing dropped, nothing sent again", async () => {
    for (const [status, body] of [
      [
        503,
        { error: "the project's repositories could not be read", reason: "repositories_unknown" },
      ],
      [403, { error: "the token is not admitted here", reason: "token_not_admitted" }],
      [403, { error: "bound to another session", reason: "session_not_bound", refused: [TEAM] }],
      [403, { error: "no project", reason: "topic_not_in_project" }],
    ] as const) {
      const told: string[] = [];
      const dropped: (readonly string[])[] = [];
      const sent: (readonly string[])[] = [];
      const refused = refusal(status, body);

      const outcome = await registerWithRelay({
        counts: () => true,
        relay: fakeRelay(),
        ownAgentSubject: AGENT,
        followed: () => [TEAM],
        outage: inboundUnavailable(({ why }) => told.push(why), {
          restored: () => told.push("restored"),
        }),
        send: (topics) => {
          sent.push(topics);
          return Promise.reject(refused);
        },
        answered: () => undefined,
        drop: (topics) => dropped.push(topics),
        log: () => undefined,
      }).catch((error: unknown) => error);

      const answer = `${status} ${body.reason}`;
      expect(outcome).toBe(refused);
      expect({ answer, sent, dropped, told }).toEqual({
        answer,
        sent: [[AGENT, TEAM]],
        dropped: [],
        told: [refused.message],
      });
    }
  });

  test("a project refusal that names only the session's own subject drops nothing and is told", async () => {
    const told: string[] = [];
    const dropped: (readonly string[])[] = [];
    const sent: (readonly string[])[] = [];
    const refused = refusal(
      403,
      projectRefusal([AGENT, "notifications.slack.alerts"], "topic_not_in_project")
    );

    const outcome = await registerWithRelay({
      counts: () => true,
      relay: fakeRelay(),
      ownAgentSubject: AGENT,
      followed: () => [TEAM],
      outage: inboundUnavailable(({ why }) => told.push(why), {
        restored: () => told.push("restored"),
      }),
      send: (topics) => {
        sent.push(topics);
        return Promise.reject(refused);
      },
      answered: () => undefined,
      drop: (topics) => dropped.push(topics),
      log: () => undefined,
    }).catch((error: unknown) => error);

    expect(outcome).toBe(refused);
    expect([sent, dropped, told]).toEqual([[[AGENT, TEAM]], [], [refused.message]]);
  });

  test("a topic_not_in_project refusal naming a followed topic drops exactly it and registers the rest", async () => {
    const SLACK = "notifications.slack.alerts";
    const told: string[] = [];
    const dropped: (readonly string[])[] = [];
    const logs: string[] = [];
    const sent: (readonly string[])[] = [];
    const relay = fakeRelay();

    const result = await registerWithRelay({
      counts: () => true,
      relay,
      ownAgentSubject: AGENT,
      followed: () => [ISSUE_TOPIC, SLACK],
      outage: inboundUnavailable(({ why }) => told.push(why), {
        restored: () => told.push("restored"),
      }),
      send: (topics) => {
        sent.push(topics);
        return topics.includes(SLACK)
          ? Promise.reject(refusal(403, projectRefusal([SLACK], "topic_not_in_project")))
          : Promise.resolve("registered");
      },
      answered: () => undefined,
      drop: (topics) => dropped.push(topics),
      log: (line) => logs.push(line),
    });

    expect({ result, sent, dropped, told, unfollowed: relay.unfollowed }).toEqual({
      result: "registered",
      sent: [
        [AGENT, ISSUE_TOPIC, SLACK],
        [AGENT, ISSUE_TOPIC],
      ],
      dropped: [[SLACK]],
      told: [],
      unfollowed: [[SLACK]],
    });
    expect(logs).toEqual([
      `the listener refused ${SLACK} for this session's projects (topic_not_in_project); the session no longer follows them and registers the rest`,
    ]);
  });

  test("a refusal answered after another registration added a topic keeps that topic, and its frame reaches the host", async () => {
    const kept = "notifications.dispatch.issue.DSP-2.>";
    const added = "notifications.dispatch.issue.DSP-3.>";
    const denied = "notifications.github.acme.priv.>";
    const followed = new Set([kept, denied]);
    const host = deliveryToHost();
    await overlappingRefusals(host.delivery, followed, denied, () => followed.add(added));

    expect(Object.keys(host.delivery.snapshot().follows).sort()).toEqual([kept, added].sort());
    expect(await host.handedAfter("notifications.dispatch.issue.DSP-3.comment")).toEqual([
      "notifications.dispatch.issue.DSP-3.comment",
    ]);
    host.delivery.close();
  });

  test("a refusal answered after the session unsubscribed a topic resends without that topic", async () => {
    const kept = "notifications.dispatch.issue.DSP-4.>";
    const gone = "notifications.dispatch.issue.DSP-5.>";
    const denied = "notifications.github.acme.priv.>";
    const followed = new Set([kept, gone, denied]);
    const sent = await overlappingRefusals(fakeRelay(), followed, denied, () =>
      followed.delete(gone)
    );

    expect(sent).toEqual([
      [AGENT, kept, gone, denied],
      [AGENT, kept, denied],
      [AGENT, kept],
      [AGENT, kept],
    ]);
  });

  test("a project refusal answered after the session followed another topic resends with it, without any topic refused so far, and its frame reaches the host", async () => {
    const kept = "notifications.dispatch.issue.DSP-6.>";
    const added = "notifications.dispatch.issue.DSP-7.>";
    const deniedFirst = "notifications.github.acme.priv.>";
    const deniedSecond = "notifications.github.acme.secret.>";
    const followed = new Set([kept, deniedFirst, deniedSecond]);
    const host = deliveryToHost();
    const sent: (readonly string[])[] = [];
    const firstAnswer = Promise.withResolvers<string>();
    const registering = registerWithRelay({
      counts: () => true,
      relay: host.delivery,
      ownAgentSubject: AGENT,
      followed: () => followed,
      outage: inboundUnavailable(() => undefined),
      send: (topics) => {
        sent.push(topics);
        if (sent.length === 1) return firstAnswer.promise;
        return topics.includes(deniedSecond)
          ? Promise.reject(refusal(403, projectRefusal([deniedSecond])))
          : Promise.resolve("registered");
      },
      answered: () => undefined,
      ...quiet,
    });
    followed.add(added);
    firstAnswer.reject(refusal(403, projectRefusal([deniedFirst])));

    expect(await registering).toBe("registered");
    expect(sent).toEqual([
      [AGENT, kept, deniedFirst, deniedSecond],
      [AGENT, kept, deniedSecond, added],
      [AGENT, kept, added],
    ]);
    expect(await host.handedAfter("notifications.dispatch.issue.DSP-7.comment")).toEqual([
      "notifications.dispatch.issue.DSP-7.comment",
    ]);
    host.delivery.close();
  });

  test.each([false, true])(
    "a project refusal retry carries a previously refused topic only when its version advanced after the refusal: advanced %p",
    async (advanced) => {
      const kept = "notifications.dispatch.issue.DSP-6.>";
      const deniedFirst = "notifications.github.acme.priv.>";
      const deniedSecond = "notifications.github.acme.secret.>";
      const followed = new Set([kept, deniedFirst, deniedSecond]);
      const versions = new Map<string, number>();
      const host = deliveryToHost();
      const sent: (readonly string[])[] = [];
      const firstAnswer = Promise.withResolvers<string>();
      const secondSent = Promise.withResolvers<void>();
      const secondAnswer = Promise.withResolvers<string>();
      const registering = registerWithRelay({
        counts: () => true,
        relay: host.delivery,
        ownAgentSubject: AGENT,
        followed: () => followed,
        topicVersion: (topic: string) => versions.get(topic) ?? 0,
        outage: inboundUnavailable(() => undefined),
        send: (topics) => {
          sent.push(topics);
          if (sent.length === 1) return firstAnswer.promise;
          if (sent.length === 2) {
            secondSent.resolve();
            return secondAnswer.promise;
          }
          return Promise.resolve("registered");
        },
        answered: () => undefined,
        drop: (topics) => {
          for (const topic of topics) followed.delete(topic);
        },
        log: () => undefined,
      });
      firstAnswer.reject(refusal(403, projectRefusal([deniedFirst])));
      await secondSent.promise;
      followed.add(deniedFirst);
      if (advanced) versions.set(deniedFirst, 1);
      secondAnswer.reject(refusal(403, projectRefusal([deniedSecond])));

      expect(await registering).toBe("registered");
      expect(sent).toEqual([
        [AGENT, kept, deniedFirst, deniedSecond],
        [AGENT, kept, deniedSecond],
        advanced ? [AGENT, kept, deniedFirst] : [AGENT, kept],
      ]);
      expect(await host.handedAfter("notifications.github.acme.priv.comment")).toEqual(
        advanced ? ["notifications.github.acme.priv.comment"] : []
      );
      host.delivery.close();
    }
  );

  test("a previously refused topic whose version advanced and is refused again is not retried without another advance", async () => {
    const kept = "notifications.dispatch.issue.DSP-6.>";
    const deniedFirst = "notifications.github.acme.priv.>";
    const deniedSecond = "notifications.github.acme.secret.>";
    const followed = new Set([kept, deniedFirst, deniedSecond]);
    const versions = new Map<string, number>();
    const sent: (readonly string[])[] = [];
    const firstAnswer = Promise.withResolvers<string>();
    const secondSent = Promise.withResolvers<void>();
    const secondAnswer = Promise.withResolvers<string>();
    const registering = registerWithRelay({
      counts: () => true,
      relay: fakeRelay(),
      ownAgentSubject: AGENT,
      followed: () => followed,
      topicVersion: (topic: string) => versions.get(topic) ?? 0,
      outage: inboundUnavailable(() => undefined),
      send: (topics) => {
        sent.push(topics);
        if (sent.length === 1) return firstAnswer.promise;
        if (sent.length === 2) {
          secondSent.resolve();
          return secondAnswer.promise;
        }
        if (sent.length === 3)
          return Promise.reject(refusal(403, projectRefusal([deniedFirst])));
        return Promise.resolve("registered");
      },
      answered: () => undefined,
      ...quiet,
    });
    firstAnswer.reject(refusal(403, projectRefusal([deniedFirst])));
    await secondSent.promise;
    versions.set(deniedFirst, 1);
    secondAnswer.reject(refusal(403, projectRefusal([deniedSecond])));

    expect(await registering).toBe("registered");
    expect(sent).toEqual([
      [AGENT, kept, deniedFirst, deniedSecond],
      [AGENT, kept, deniedSecond],
      [AGENT, kept, deniedFirst],
      [AGENT, kept],
    ]);
  });

  async function refusedWhileStopping(stopsMeanwhile: boolean) {
    const SLACK = "notifications.slack.alerts";
    let stopping = false;
    const told: string[] = [];
    const sent: (readonly string[])[] = [];
    const dropped: (readonly string[])[] = [];
    const logs: string[] = [];
    const relay = fakeRelay();
    const refused = refusal(403, projectRefusal([SLACK], "topic_not_in_project"));
    const firstAnswer = Promise.withResolvers<string>();
    const registering = registerWithRelay({
      counts: () => true,
      relay,
      ownAgentSubject: AGENT,
      followed: () => [ISSUE_TOPIC, SLACK],
      outage: inboundUnavailable(({ why }) => told.push(why), {
        restored: () => told.push("restored"),
        stopping: () => stopping,
      }),
      send: (topics) => {
        sent.push(topics);
        return sent.length === 1 ? firstAnswer.promise : Promise.resolve("registered");
      },
      answered: () => undefined,
      drop: (topics) => dropped.push(topics),
      log: (line) => logs.push(line),
      stopping: () => stopping,
    }).catch((error: unknown) => error);
    stopping = stopsMeanwhile;
    firstAnswer.reject(refused);
    const outcome = await registering;
    return { SLACK, refused, outcome, sent, dropped, logs, told, unfollowed: relay.unfollowed };
  }

  test("a project refusal answered once the host began stopping drops nothing, sends nothing again and tells nothing", async () => {
    const { SLACK, refused, outcome, sent, dropped, logs, told, unfollowed } =
      await refusedWhileStopping(true);

    expect({ sent, dropped, logs, told, unfollowed }).toEqual({
      sent: [[AGENT, ISSUE_TOPIC, SLACK]],
      dropped: [],
      logs: [],
      told: [],
      unfollowed: [],
    });
    expect(outcome).toBe(refused);
  });

  test("the same project refusal answered while the host is not stopping drops the topic and registers the rest", async () => {
    const { SLACK, outcome, sent, dropped, logs, told, unfollowed } =
      await refusedWhileStopping(false);

    expect({ outcome, sent, dropped, logs: logs.length, told, unfollowed }).toEqual({
      outcome: "registered",
      sent: [
        [AGENT, ISSUE_TOPIC, SLACK],
        [AGENT, ISSUE_TOPIC],
      ],
      dropped: [[SLACK]],
      logs: 1,
      told: [],
      unfollowed: [[SLACK]],
    });
  });

  test("a registration whose host began stopping before it was sent sends nothing and tells nothing", async () => {
    const relay = fakeRelay();
    const told: string[] = [];
    const sent: (readonly string[])[] = [];
    const dropped: (readonly string[])[] = [];
    const logs: string[] = [];

    const outcome = await registerWithRelay({
      counts: () => true,
      relay,
      ownAgentSubject: AGENT,
      followed: () => [TEAM],
      outage: inboundUnavailable(({ why }) => told.push(why), {
        restored: () => told.push("restored"),
      }),
      send: (topics) => {
        sent.push(topics);
        return Promise.resolve("registered");
      },
      answered: () => undefined,
      drop: (topics) => dropped.push(topics),
      log: (line) => logs.push(line),
      stopping: () => true,
    }).catch((error: unknown) => error);

    expect({ sent, dropped, logs, told, followed: relay.followed }).toEqual({
      sent: [],
      dropped: [],
      logs: [],
      told: [],
      followed: [],
    });
    if (!(outcome instanceof Error)) throw new Error(`no refusal: ${String(outcome)}`);
    expect(outcome.message).toBe("this session is stopping, so it registers nothing");
  });

  async function withoutRelayWhile(stopping: boolean) {
    const reported: unknown[][] = [];
    const sent: (readonly string[])[] = [];
    const outcome = await registerWithRelay({
      counts: () => true,
      relay: undefined,
      relayMissing: "Authentication Timeout",
      ownAgentSubject: AGENT,
      followed: () => [TEAM],
      outage: {
        noRelay: (_error, relayMissing) => reported.push(["noRelay", relayMissing]),
        refused: () => reported.push(["refused"]),
        accepted: () => reported.push(["accepted"]),
      },
      send: (topics) => {
        sent.push(topics);
        return Promise.resolve("registered");
      },
      answered: () => undefined,
      ...quiet,
      stopping: () => stopping,
    }).catch((error: unknown) => error);
    return { outcome, reported, sent };
  }

  test("a session with no relay subject whose host began stopping is refused for the stop, and its outage report is handed nothing", async () => {
    const { outcome, reported, sent } = await withoutRelayWhile(true);

    expect(outcome).toBeInstanceOf(RegistrationStoppingError);
    expect({ reported, sent }).toEqual({ reported: [], sent: [] });
  });

  test("control: a session with no relay subject and no stop begun is refused for the missing relay subject, and its outage report is handed why", async () => {
    const { outcome, reported, sent } = await withoutRelayWhile(false);

    expect(outcome).toBeInstanceOf(NoRelaySubjectError);
    expect({ reported, sent }).toEqual({
      reported: [["noRelay", "Authentication Timeout"]],
      sent: [],
    });
  });
});

describe("a relay socket", () => {
  const sharedOutage = () => {
    const told: string[] = [];
    const outage = inboundUnavailable(({ why }) => told.push(why), {
      restored: () => told.push("restored"),
    });
    return { told, outage };
  };

  const restoredOnlyOnceAccepted = async (
    outage: InboundUnavailable,
    told: readonly string[]
  ): Promise<void> => {
    await registerOnce(outage, () => true);
    if (told.includes("restored")) {
      throw new Error(
        `the session was told its inbound was restored while every registration was refused: ${JSON.stringify(told)}`
      );
    }
    await registerOnce(outage, () => false);
    expect(told.slice(1)).toEqual(["restored"]);
  };

  test("a refused registration and then a 4401 whose fresh trade fails once tell the session no restored until a registration is accepted", async () => {
    const server = standIn();
    const { told, outage } = sharedOutage();
    const tradeFails = { count: 0 };
    const relay = await opened(server, "ses_a", { outage, tradeFails });
    await registerOnce(outage, () => true);
    expect(told).toEqual([expect.stringContaining("consumer_error")]);

    tradeFails.count = 1;
    server.close(4401, "credential_expired");
    await until(
      () => opens(server).length === 2,
      () => `no reopen after the 4401 close; upgrades ${JSON.stringify(server.upgrades)}`
    );
    expect(tradeFails.count).toBe(0);
    await relay.flush();
    await restoredOnlyOnceAccepted(outage, told);
  });

  test("a 4401 whose fresh trade fails once and then a refused registration tell the session no restored until a registration is accepted", async () => {
    const server = standIn();
    const { told, outage } = sharedOutage();
    const tradeFails = { count: 0 };
    const relay = await opened(server, "ses_a", { outage, tradeFails });

    tradeFails.count = 1;
    server.close(4401, "credential_expired");
    await until(
      () => told.length > 0,
      () => `the failed trade was never told; upgrades ${JSON.stringify(server.upgrades)}`
    );
    expect(told).toEqual([expect.stringContaining("the secrets broker refused the trade")]);
    await registerOnce(outage, () => true);
    await until(
      () => opens(server).length === 2,
      () => `no reopen after the failed trade; upgrades ${JSON.stringify(server.upgrades)}`
    );
    await relay.flush();
    await restoredOnlyOnceAccepted(outage, told);
  });

  test("a topic the edge refuses for the session's projects is dropped, and the rest go on being delivered", async () => {
    const kept = "notifications.dispatch.issue.PRIV-1.>";
    const refusedRoot = "notifications.github.acme.priv";
    const registered: (readonly string[])[] = [];
    const server = startRelaySocketStandIn({
      routes: async (request) => {
        if (new URL(request.url).pathname !== "/v1/interests/subscribe") return undefined;
        const body = (await request.json()) as {
          readonly session_id: string;
          readonly dir: string;
          readonly topics: readonly string[];
        };
        registered.push(body.topics);
        const refused = body.topics.filter((topic) => topic.startsWith(refusedRoot));
        if (refused.length > 0) {
          return Response.json(projectRefusal(refused), { status: 403 });
        }
        return Response.json({
          session_id: body.session_id,
          machine_id: "test",
          dir: body.dir,
          topics: body.topics,
          delivery: consumerDelivery(body.session_id),
        });
      },
    });
    started.push(() => server.stop());
    const relay = await opened(server, "ses_a");
    const handed: string[] = [];
    const delivery = createConsumerDelivery({
      sessionID: "ses_a",
      host: {
        deliver: (frame) => {
          handed.push(frame.subject);
          frame.done();
        },
        gap: () => undefined,
        log: () => undefined,
      },
      publish: (reply, body) => relay.publish(reply, encoder.encode(body)),
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
    });
    const subscription = relay.subscribe(delivery.subject);
    void (async () => {
      for await (const message of subscription) delivery.receive(message);
    })();
    await relay.flush();
    const client = createEnvoyClient({
      baseUrl: server.url,
      fetch,
      credential: brokerCredential(podEnvironment(server), "ses_a"),
    });
    const followed = new Set(expandSubscriptionTopics([kept, `${refusedRoot}.>`]));
    const logs: string[] = [];
    const told: string[] = [];
    const outage = inboundUnavailable(({ why }) => told.push(why), {
      restored: () => told.push("restored"),
    });
    const heartbeat = () =>
      registerWithRelay({
        counts: () => true,
        relay: delivery,
        ownAgentSubject: "notifications.agent.ses_a",
        followed: () => followed,
        outage,
        send: (topics, request) =>
          client.subscribe({
            sessionID: "ses_a",
            directory: "/work",
            topics,
            port: 0,
            title: "",
            driving: false,
            selfSubscribed: true,
            plugin: { name: "test", version: "0.0.0" },
            delivery: request,
          }),
        answered: () => undefined,
        drop: (topics) => {
          for (const topic of topics) followed.delete(topic);
        },
        log: (line) => logs.push(line),
      });

    await heartbeat();
    await heartbeat();

    const carriedRefused = registered
      .slice(1)
      .filter((topics) => topics.some((topic) => topic.startsWith(refusedRoot)));
    if (carriedRefused.length > 0) {
      throw new Error(
        `the stand-in saw a refused topic again after it refused it: ${JSON.stringify(carriedRefused)}`
      );
    }
    const keptTopics = [...expandSubscriptionTopics([kept])];
    expect(registered).toEqual([
      [
        "notifications.agent.ses_a",
        ...keptTopics,
        ...expandSubscriptionTopics([`${refusedRoot}.>`]),
      ],
      ["notifications.agent.ses_a", ...keptTopics],
      ["notifications.agent.ses_a", ...keptTopics],
    ]);
    expect([...followed]).toEqual(keptTopics);
    expect(logs).toEqual([
      `the listener refused ${expandSubscriptionTopics([`${refusedRoot}.>`]).join(", ")} for this session's projects (repository_not_in_project); the session no longer follows them and registers the rest`,
    ]);
    expect(told).toEqual([]);

    const reply = server.deliver(
      "ses_a",
      frame("ses_a", 3, { "Envoy-Subject": ["notifications.dispatch.issue.PRIV-1.comment"] })
    );
    if (reply === undefined) throw new Error("the stand-in holds no relay subscription of ses_a");
    await until(
      () => server.receipts.some((receipt) => receipt.reply === reply && receipt.body === "done"),
      () =>
        `the frame on the kept topic was never answered done; the host was handed ${JSON.stringify(handed)}`
    );
    expect(handed).toEqual(["notifications.dispatch.issue.PRIV-1.comment"]);
  });
});
