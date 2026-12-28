import { describe, expect, test } from "bun:test";
import { BUS_UNANSWERED_PREFIX } from "@legion/contracts";
import { envoyNoticeText } from "../delivery-ledger";
import {
  type InboundOutage,
  type InboundOutageKind,
  type InboundUnavailable,
  inboundRestoredNoticeText,
  inboundUnavailable,
  inboundUnavailableNoticeText,
} from "../inbound-outage";
import { registerWithRelay } from "../relay-registration";
import { EnvoyApiError, EnvoyUnreachedError } from "../transport";
import { AGENT, SESSION } from "./consumer-session";

describe("one registration", () => {
  const TEAM = "notifications.team.deploys";

  function fakeRelay() {
    return {
      setFollowed: () => undefined,
      unfollow: () => undefined,
      registration: () => ({ consumer: true, epoch: "epoch-1" }) as const,
    };
  }

  const quiet = { drop: () => undefined, log: () => undefined } as const;

  const BOUND = 60_000;
  const NO_RELAY =
    "this session holds no relay subject, so the listener can give it no consumer and it can receive nothing";

  function reportOnClock() {
    let clock = 0;
    let stopping = false;
    const told: string[] = [];
    const outages: InboundOutage[] = [];
    const restored: number[] = [];
    const held: (string | undefined)[] = [];
    const sent: unknown[] = [];
    const outage = inboundUnavailable(
      (toldOutage) => {
        told.push(toldOutage.why);
        outages.push(toldOutage);
      },
      {
        now: () => clock,
        firstOpenBoundMs: BOUND,
        restored: () => restored.push(clock),
        held: (relayMissing) => held.push(relayMissing),
        stopping: () => stopping,
      }
    );
    return {
      told,
      outages,
      restored,
      held,
      sent,
      at: (ms: number) => {
        clock = ms;
      },
      stop: () => {
        stopping = true;
      },
      withoutRelay: (relayMissing?: string) =>
        registerWithRelay({
          counts: () => true,
          relay: undefined,
          relayMissing,
          ownAgentSubject: AGENT,
          followed: () => [TEAM],
          outage,
          send: (topics) => {
            sent.push(topics);
            return Promise.resolve("registered");
          },
          answered: () => undefined,
          ...quiet,
        }),
      withRelay: (answer: Promise<string>) =>
        registerWithRelay({
          counts: () => true,
          relay: fakeRelay(),
          ownAgentSubject: AGENT,
          followed: () => [TEAM],
          outage,
          send: (topics) => {
            sent.push(topics);
            return answer;
          },
          answered: () => undefined,
          ...quiet,
        }),
    };
  }

  test("a session holding no relay subject at its start registers nothing, and is told once only when the bound has passed", async () => {
    const report = reportOnClock();

    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    report.at(BOUND - 1);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect(report.told).toEqual([]);

    report.at(BOUND);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    report.at(BOUND + 15_000);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect(report.sent).toEqual([]);
    expect(report.told).toEqual([NO_RELAY]);
  });

  test("the start race's first registration with no relay subject goes to `held` at once, naming why, and no later one does, while the session is told only past the bound", async () => {
    const report = reportOnClock();
    const why = `${NO_RELAY}, because its relay subject could not be opened: Authentication Timeout`;

    await expect(report.withoutRelay("Authentication Timeout")).rejects.toThrow(why);
    expect([report.held, report.told]).toEqual([["Authentication Timeout"], []]);

    report.at(BOUND - 1);
    await expect(report.withoutRelay("Authentication Timeout")).rejects.toThrow(why);
    expect([report.held, report.told]).toEqual([["Authentication Timeout"], []]);

    report.at(BOUND);
    await expect(report.withoutRelay("Authentication Timeout")).rejects.toThrow(why);
    report.at(BOUND + 15_000);
    await expect(report.withoutRelay("Authentication Timeout")).rejects.toThrow(why);
    expect([report.held, report.told]).toEqual([["Authentication Timeout"], [why]]);

    const unnamed = reportOnClock();
    await expect(unnamed.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect([unnamed.held, unnamed.told]).toEqual([[undefined], []]);
  });

  // If this test fails because it is brittle, delete it.
  test("`held` is not called for a lost relay subject after the first accepted registration, which is told at once, nor for a refusal, nor for a call the bound does not hold, nor once the stop began", async () => {
    const lost = reportOnClock();
    await lost.withRelay(Promise.resolve("registered"));
    expect(lost.sent).toEqual([[AGENT, TEAM]]);
    await expect(lost.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect([lost.held, lost.told]).toEqual([[], [NO_RELAY]]);

    const refused = reportOnClock();
    await expect(refused.withRelay(Promise.reject(new Error("no_grant")))).rejects.toThrow(
      "no_grant"
    );
    expect([refused.held, refused.told]).toEqual([[], ["no_grant"]]);

    const held: (string | undefined)[] = [];
    const told: string[] = [];
    await expect(
      registerWithRelay({
        counts: () => true,
        relay: undefined,
        ownAgentSubject: AGENT,
        followed: () => [TEAM],
        outage: inboundUnavailable(({ why }) => told.push(why), {
          firstOpenBoundMs: 0,
          held: (relayMissing) => held.push(relayMissing),
        }),
        send: () => Promise.resolve("registered"),
        answered: () => undefined,
        ...quiet,
      })
    ).rejects.toThrow("holds no relay subject");
    expect([held, told]).toEqual([[], [NO_RELAY]]);

    const stopping = reportOnClock();
    stopping.stop();
    await expect(stopping.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect([stopping.held, stopping.told]).toEqual([[], []]);
  });

  test("a session whose relay opens inside the bound and whose registration is accepted is told nothing at all", async () => {
    const report = reportOnClock();

    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    report.at(BOUND - 1);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect(await report.withRelay(Promise.resolve("registered"))).toBe("registered");

    expect([report.told, report.restored]).toEqual([[], []]);
  });

  test("a session holding no relay subject past the bound is told once, then once that it receives again, and a second accepted registration tells nothing", async () => {
    const report = reportOnClock();

    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    report.at(BOUND);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect(report.told).toEqual([NO_RELAY]);

    report.at(BOUND + 15_000);
    await report.withRelay(Promise.resolve("registered"));
    expect(report.restored).toEqual([BOUND + 15_000]);
    report.at(BOUND + 105_000);
    await report.withRelay(Promise.resolve("registered"));
    expect([report.told, report.restored]).toEqual([[NO_RELAY], [BOUND + 15_000]]);
  });

  test("a registration refused while the start race is held is told at once", async () => {
    const report = reportOnClock();

    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    report.at(1_000);
    await expect(report.withRelay(Promise.reject(new Error("no_grant")))).rejects.toThrow(
      "no_grant"
    );

    expect(report.told).toEqual(["no_grant"]);
  });

  test("a session that loses its relay subject after its first accepted registration is told at once, and once that it receives again", async () => {
    const report = reportOnClock();

    await report.withRelay(Promise.resolve("registered"));
    report.at(1_000);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect([report.told, report.restored]).toEqual([[NO_RELAY], []]);

    report.at(16_000);
    await report.withRelay(Promise.resolve("registered"));
    expect([report.told, report.restored]).toEqual([[NO_RELAY], [16_000]]);
  });

  test("a session that has begun to stop is told nothing of a registration with no relay subject or a refused one, though it was told of both before", async () => {
    const report = reportOnClock();

    await report.withRelay(Promise.resolve("registered"));
    report.at(1_000);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    await report.withRelay(Promise.resolve("registered"));
    report.at(2_000);
    await expect(report.withRelay(Promise.reject(new Error("no_grant")))).rejects.toThrow(
      "no_grant"
    );
    await report.withRelay(Promise.resolve("registered"));
    expect([report.told, report.restored]).toEqual([
      [NO_RELAY, "no_grant"],
      [1_000, 2_000],
    ]);

    report.stop();
    report.at(3_000);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    await expect(report.withRelay(Promise.reject(new Error("no_grant")))).rejects.toThrow(
      "no_grant"
    );
    expect([report.told, report.restored]).toEqual([
      [NO_RELAY, "no_grant"],
      [1_000, 2_000],
    ]);
  });

  test("a session told of an outage that then begins to stop is not told that it receives again", async () => {
    const report = reportOnClock();

    await report.withRelay(Promise.resolve("registered"));
    report.at(1_000);
    await expect(report.withoutRelay()).rejects.toThrow("holds no relay subject");
    expect(report.told).toEqual([NO_RELAY]);

    report.stop();
    report.at(2_000);
    await report.withRelay(Promise.resolve("registered"));
    expect([report.told, report.restored]).toEqual([[NO_RELAY], []]);
  });

  const UNRECORDED = `${BUS_UNANSWERED_PREFIX}: write the known-session record of ${SESSION}: context deadline exceeded`;
  const unrecorded = () =>
    new EnvoyApiError({
      method: "POST",
      url: "http://listener/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({ error: UNRECORDED }),
    });

  test("(e) a registration answered with the bus-outage 503 at the session's start is held for the bound, and one accepted inside it clears it with no notice", async () => {
    const report = reportOnClock();

    await expect(report.withRelay(Promise.reject(unrecorded()))).rejects.toThrow(UNRECORDED);
    report.at(BOUND - 1);
    await expect(report.withRelay(Promise.reject(unrecorded()))).rejects.toThrow(UNRECORDED);
    expect(report.told).toEqual([]);

    await report.withRelay(Promise.resolve("registered"));
    expect([report.told, report.restored]).toEqual([[], []]);
  });

  test("(e) a registered session whose later registration meets the bus-outage 503 is held the same way, from that refusal", async () => {
    const report = reportOnClock();

    await report.withRelay(Promise.resolve("registered"));
    report.at(1_000);
    await expect(report.withRelay(Promise.reject(unrecorded()))).rejects.toThrow(UNRECORDED);
    report.at(1_000 + BOUND - 1);
    await expect(report.withRelay(Promise.reject(unrecorded()))).rejects.toThrow(UNRECORDED);
    expect(report.told).toEqual([]);

    await report.withRelay(Promise.resolve("registered"));
    expect([report.told, report.restored]).toEqual([[], []]);
  });

  test("(e) past the bound a bus-outage 503 is told once, as a registration not recorded for certain and not as a session with no consumer", async () => {
    const report = reportOnClock();

    await expect(report.withRelay(Promise.reject(unrecorded()))).rejects.toThrow(UNRECORDED);
    report.at(BOUND);
    await expect(report.withRelay(Promise.reject(unrecorded()))).rejects.toThrow(UNRECORDED);
    report.at(BOUND + 15_000);
    await expect(report.withRelay(Promise.reject(unrecorded()))).rejects.toThrow(UNRECORDED);
    expect(report.told).toEqual([UNRECORDED]);

    expect(report.outages).toEqual([{ kind: "unrecorded", why: UNRECORDED }]);
    const notice = inboundUnavailableNoticeText({ kind: "unrecorded", why: UNRECORDED });
    expect(notice).toMatch(/not record/i);
    expect(notice).not.toContain("no durable consumer");
    expect(notice).not.toContain("receives none");

    report.at(BOUND + 30_000);
    await report.withRelay(Promise.resolve("registered"));
    expect(report.restored).toEqual([BOUND + 30_000]);
  });

  function reportRestoring() {
    let clock = 0;
    const told: string[] = [];
    const restored: string[] = [];
    const notices: string[] = [];
    const outage = inboundUnavailable(({ why }) => told.push(why), {
      now: () => clock,
      firstOpenBoundMs: BOUND,
      restored: ({ kind, why }) => {
        restored.push(why);
        notices.push(inboundRestoredNoticeText(kind));
      },
    });
    return {
      outage,
      told,
      restored,
      notices,
      at: (ms: number) => {
        clock = ms;
      },
    };
  }

  // If this test fails because it is brittle, delete it.
  test("(e) the accepted registration after a told bus-outage 503 says the listener recorded a registration, and never that the session received nothing", () => {
    const report = reportRestoring();

    report.outage.refused(unrecorded());
    report.at(BOUND);
    report.outage.refused(unrecorded());
    expect(report.told).toEqual([UNRECORDED]);
    report.at(BOUND + 15_000);
    report.outage.accepted();

    expect(report.notices).toHaveLength(1);
    const notice = report.notices[0] ?? "";
    expect(notice).toContain("Envoy inbound restored");
    expect(notice).toContain("The listener recorded a registration of this session");
    expect(notice).toContain("arrives now");
    expect(notice).not.toMatch(/receive[sd]? nothing/i);
    expect(notice).not.toContain("receives Envoy messages again");
  });

  // If this test fails because it is brittle, delete it.
  test("the accepted registration after a told refusal keeps its notice: the session receives again, and what was stored while it received nothing arrives now", () => {
    const report = reportRestoring();

    report.outage.refused(new Error("no_grant"));
    report.at(1_000);
    report.outage.accepted();

    expect(report.notices).toHaveLength(1);
    expect(report.notices[0]).toContain(
      "The listener accepted a registration of this session, so the session receives Envoy messages again. What the stream stored while it received nothing arrives now."
    );
  });

  test("`restored` is handed the why its episode told: a refusal's, then a bus-outage 503's", () => {
    const report = reportRestoring();

    report.outage.refused(new Error("no_grant"));
    report.at(1_000);
    report.outage.accepted();
    report.at(2_000);
    report.outage.refused(unrecorded());
    report.at(2_000 + BOUND);
    report.outage.refused(unrecorded());
    report.at(2_000 + BOUND + 15_000);
    report.outage.accepted();

    expect([report.told, report.restored]).toEqual([
      ["no_grant", UNRECORDED],
      ["no_grant", UNRECORDED],
    ]);
  });

  test("a refusal after a told bus-outage 503 is told once more, and the restore after it says the session receives again", () => {
    const report = reportRestoring();

    report.outage.accepted();
    report.at(1_000);
    report.outage.refused(unrecorded());
    report.at(1_000 + BOUND);
    report.outage.refused(unrecorded());
    expect(report.told).toEqual([UNRECORDED]);

    report.at(1_000 + BOUND + 15_000);
    report.outage.refused(new Error("no_grant"));
    report.at(1_000 + BOUND + 30_000);
    report.outage.refused(new Error("no_grant"));
    report.outage.refused(unrecorded());
    expect(report.told).toEqual([UNRECORDED, "no_grant"]);

    report.at(1_000 + BOUND + 45_000);
    report.outage.accepted();
    expect(report.restored).toEqual(["no_grant"]);
    expect(report.notices).toHaveLength(1);
    expect(report.notices[0]).toContain(
      "The listener accepted a registration of this session, so the session receives Envoy messages again."
    );
  });

  test("a lost relay subject after a told bus-outage 503 is told once more, and the restore after it says the session receives again", () => {
    const report = reportRestoring();

    report.outage.accepted();
    report.at(1_000);
    report.outage.refused(unrecorded());
    report.at(1_000 + BOUND);
    report.outage.refused(unrecorded());
    report.at(1_000 + BOUND + 15_000);
    report.outage.noRelay(new Error(NO_RELAY));
    report.outage.noRelay(new Error(NO_RELAY));
    expect(report.told).toEqual([UNRECORDED, NO_RELAY]);

    report.at(1_000 + BOUND + 30_000);
    report.outage.accepted();
    expect(report.restored).toEqual([NO_RELAY]);
    expect(report.notices[0]).toContain("so the session receives Envoy messages again");
  });

  const WITHHELD_ERROR =
    "the repositories of PRIV's issues could not be read, so no GitHub topic is followed now; register again shortly";
  const WITHHELD = `${WITHHELD_ERROR} (reason: repositories_unknown)`;
  const repositoriesUnknown = () =>
    new EnvoyApiError({
      method: "POST",
      url: "http://listener/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({ error: WITHHELD_ERROR, reason: "repositories_unknown" }),
    });
  const NO_GRANT_ERROR =
    "this listener may not manage session consumers, so it can give ses_a none";
  const NO_GRANT = `${NO_GRANT_ERROR} (reason: no_grant)`;
  const noGrant = () =>
    new EnvoyApiError({
      method: "POST",
      url: "http://listener/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({ error: NO_GRANT_ERROR, reason: "no_grant" }),
    });

  const noticeName = (text: string) => /notice: (.*)/.exec(text)?.[1];

  function reportWording() {
    let clock = 0;
    const notices: string[] = [];
    const kinds: InboundOutageKind[] = [];
    const outage = inboundUnavailable(
      (told) => {
        kinds.push(told.kind);
        notices.push(inboundUnavailableNoticeText(told));
      },
      {
        now: () => clock,
        firstOpenBoundMs: BOUND,
        restored: ({ kind }) => {
          kinds.push(kind);
          notices.push(inboundRestoredNoticeText(kind));
        },
      }
    );
    return {
      outage,
      notices,
      kinds,
      at: (ms: number) => {
        clock = ms;
      },
      register: (answer: () => Promise<string>, counts?: () => boolean) =>
        registerWithRelay({
          counts: counts ?? (() => true),
          relay: fakeRelay(),
          ownAgentSubject: AGENT,
          followed: () => [TEAM],
          outage,
          send: () => answer(),
          answered: () => undefined,
          ...quiet,
        }).catch(() => undefined),
    };
  }

  test("an edge listener's 503 repositories_unknown is told at once and once, as GitHub topics withheld with what the session receives where the listener held its registration and where it held none, and never as a session with no durable consumer", async () => {
    const report = reportWording();

    await report.register(() => Promise.resolve("registered"));
    report.at(1_000);
    await report.register(() => Promise.reject(repositoriesUnknown()));
    report.at(16_000);
    await report.register(() => Promise.reject(repositoriesUnknown()));

    expect(report.notices).toHaveLength(1);
    const notice = report.notices[0] ?? "";
    expect(noticeName(notice)).toBe("Envoy GitHub topics withheld");
    expect(notice).toContain(WITHHELD);
    expect(notice).toContain(
      "The listener could not read the repositories of this session's projects. So it follows none of this session's GitHub topics now, and it withholds their messages. It refused this registration. If the listener already held a registration of this session, it kept that registration and the session's consumer, so the session receives the messages of every other topic the listener follows for it; a topic the session began to follow after its last accepted registration is followed only once a registration is accepted. If the listener held no registration of this session, the session receives nothing until a registration is accepted. The session registers again at every heartbeat."
    );
    expect(notice).not.toContain("Envoy inbound unavailable");
    expect(notice).not.toContain("no durable consumer");
    expect(notice).not.toContain("receives none");
    expect(report.kinds).toEqual(["github_withheld"]);
  });

  function cardsOnClock() {
    let clock = 0;
    const told: string[] = [];
    const cards: string[] = [];
    const written: string[] = [];
    const outage = inboundUnavailable(
      (unavailable, telling) => {
        told.push(`unavailable at ${clock}`);
        if (!telling.writes) return;
        cards.push(inboundUnavailableNoticeText(unavailable, undefined, telling));
        written.push(`unavailable ${unavailable.kind}`);
      },
      {
        now: () => clock,
        restored: ({ kind }, telling) => {
          told.push(`restored at ${clock}`);
          if (!telling.writes) return;
          cards.push(inboundRestoredNoticeText(kind));
          written.push(`restored ${kind}`);
        },
      }
    );
    const at = (minute: number) => {
      clock = minute * 60_000;
    };
    const flap = (minute: number, error: Error = new Error("no_grant")) => {
      at(minute);
      outage.refused(error);
      clock += 30_000;
      outage.accepted();
    };
    return { outage, told, cards, written, at, flap };
  }

  test("of a flapping listener's outages the first unavailable and restored pair is written for the model, the rest of the hour's are told but not written, and the next card after the hour counts every outage since the first", () => {
    const report = cardsOnClock();

    for (const minute of [0, 10, 30, 59, 60]) report.flap(minute);

    expect(report.told).toHaveLength(10);
    expect(report.cards.map(noticeName)).toEqual([
      "Envoy inbound unavailable",
      "Envoy inbound restored",
      "Envoy inbound unavailable",
      "Envoy inbound restored",
    ]);
    expect(report.cards[0]).not.toContain("times since");
    expect(report.cards[2]).toContain("Inbound was unavailable 5 times since 1970-01-01T00:00Z");
  });

  test("an outage that begins inside the hour and outlasts it is written for the model once the hour is out, and its restore with it", () => {
    const report = cardsOnClock();
    report.flap(0);

    for (let minute = 30; minute <= 210; minute += 1.5) {
      report.at(minute);
      report.outage.refused(new Error("no_grant"));
    }
    report.outage.accepted();

    expect(report.cards.map(noticeName)).toEqual([
      "Envoy inbound unavailable",
      "Envoy inbound restored",
      "Envoy inbound unavailable",
      "Envoy inbound restored",
    ]);
    expect(report.cards[2]).toContain("Inbound was unavailable 2 times since 1970-01-01T00:00Z");
    expect(report.told).toEqual([
      "unavailable at 0",
      "restored at 30000",
      "unavailable at 1800000",
      "unavailable at 3600000",
      "restored at 12600000",
    ]);
  });

  test("an outage whose card was written and that worsens has its worse state written at once, counted as the same outage, and the restore names the worse state", () => {
    const report = cardsOnClock();
    report.at(0);
    report.outage.refused(unrecorded());
    report.at(3);
    report.outage.refused(unrecorded());
    report.at(5);
    report.outage.refused(noGrant());
    report.at(6);
    report.outage.accepted();

    expect(report.written).toEqual([
      "unavailable unrecorded",
      "unavailable refused",
      "restored refused",
    ]);
    expect(report.cards[1]).not.toContain("times since");
  });

  test("one outage that passes through GitHub topics withheld on its way to a refusal is counted once in each family", () => {
    const report = cardsOnClock();
    report.at(0);
    report.outage.refused(unrecorded());
    report.at(3);
    report.outage.refused(unrecorded());
    report.at(4);
    report.outage.refused(repositoriesUnknown());
    report.at(5);
    report.outage.refused(noGrant());

    expect(report.written).toEqual([
      "unavailable unrecorded",
      "unavailable github_withheld",
      "unavailable refused",
    ]);
    for (const card of report.cards) expect(card).not.toContain("times since");
  });

  test("GitHub topics withheld inside the hour of an inbound card get a card of their own, and a count of their own", () => {
    const report = cardsOnClock();
    report.flap(0);
    report.flap(15, repositoriesUnknown());
    report.flap(20, repositoriesUnknown());
    report.flap(80, repositoriesUnknown());

    expect(report.cards.map(noticeName)).toEqual([
      "Envoy inbound unavailable",
      "Envoy inbound restored",
      "Envoy GitHub topics withheld",
      "Envoy GitHub topics followed again",
      "Envoy GitHub topics withheld",
      "Envoy GitHub topics followed again",
    ]);
    expect(report.cards[2]).not.toContain("times since");
    expect(report.cards[4]).toContain(
      "The listener withheld this session's GitHub topics 3 times since 1970-01-01T00:15Z"
    );
  });

  test("a new session is written its first outage whatever the session before was written, and an outage that goes on into it is written at its next refusal", () => {
    const report = cardsOnClock();
    report.flap(0);
    report.flap(5);
    report.at(6);
    report.outage.newSession();
    report.flap(10);
    expect(report.cards.map(noticeName)).toEqual([
      "Envoy inbound unavailable",
      "Envoy inbound restored",
      "Envoy inbound unavailable",
      "Envoy inbound restored",
    ]);
    expect(report.cards[2]).not.toContain("times since");

    report.at(20);
    report.outage.refused(new Error("no_grant"));
    report.at(21);
    report.outage.newSession();
    expect(report.cards).toHaveLength(4);
    report.at(22);
    report.outage.refused(new Error("no_grant"));
    report.at(23);
    report.outage.accepted();
    expect(report.cards.map(noticeName).slice(4)).toEqual([
      "Envoy inbound unavailable",
      "Envoy inbound restored",
    ]);
    expect(report.cards[4]).not.toContain("times since");
  });

  // If this test fails because it is brittle, delete it.
  test("the accepted registration after a told 503 repositories_unknown says that the listener follows the session's GitHub topics again, and never that the session receives again", async () => {
    const report = reportWording();

    await report.register(() => Promise.reject(repositoriesUnknown()));
    report.at(15_000);
    await report.register(() => Promise.resolve("registered"));
    report.at(30_000);
    await report.register(() => Promise.resolve("registered"));

    expect(report.notices).toHaveLength(2);
    const restored = report.notices[1] ?? "";
    expect(noticeName(restored)).toBe("Envoy GitHub topics followed again");
    expect(restored).toContain(
      "The listener accepted a registration of this session, so it follows this session's GitHub topics again, and their messages reach the session again. A GitHub message the listener withheld meanwhile may be missing."
    );
    expect(restored).not.toContain("Envoy inbound restored");
    expect(restored).not.toContain("receives Envoy messages again");
    expect(restored).not.toMatch(/received? nothing/);
    expect(report.kinds).toEqual(["github_withheld", "github_withheld"]);
  });

  // If this test fails because it is brittle, delete it.
  test("a bus-outage 503 and a 503 no_grant are handed to the host with the kind each is, and keep their texts", async () => {
    const report = reportWording();

    await report.register(() => Promise.reject(unrecorded()));
    report.at(BOUND);
    await report.register(() => Promise.reject(unrecorded()));
    report.at(BOUND + 15_000);
    await report.register(() => Promise.resolve("registered"));
    report.at(BOUND + 30_000);
    await report.register(() => Promise.reject(noGrant()));
    report.at(BOUND + 45_000);
    await report.register(() => Promise.resolve("registered"));

    expect(report.kinds).toEqual(["unrecorded", "unrecorded", "refused", "refused"]);
    expect(report.notices).toEqual([
      envoyNoticeText({
        notice: "Envoy inbound unavailable",
        error: UNRECORDED,
        detail:
          "This session's registration is not recorded for certain: the listener's message bus did not answer in time, so the listener may or may not have recorded it. Envoy messages may still reach the session, but nothing confirms it until a registration is accepted. Everything else works, and the session registers again at every heartbeat.",
      }),
      envoyNoticeText({
        notice: "Envoy inbound restored",
        detail:
          "The listener recorded a registration of this session. A message the stream stored that has not reached the session arrives now.",
      }),
      envoyNoticeText({
        notice: "Envoy inbound unavailable",
        error: NO_GRANT,
        detail:
          "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works, and the session registers again at every heartbeat; what the stream stored meanwhile arrives once a registration is accepted.",
      }),
      envoyNoticeText({
        notice: "Envoy inbound restored",
        detail:
          "The listener accepted a registration of this session, so the session receives Envoy messages again. What the stream stored while it received nothing arrives now.",
      }),
    ]);
  });

  test("unreached registrations are reported once until acceptance restores inbound", async () => {
    const UNREACHED =
      "POST http://listener/v1/interests/subscribe got no answer: getaddrinfo ENOTFOUND";
    const report = reportWording();

    await report.register(() => Promise.reject(new EnvoyUnreachedError(UNREACHED)));
    report.at(1_000);
    await report.register(() => Promise.reject(new EnvoyUnreachedError(UNREACHED)));
    report.at(37_000);
    await report.register(() => Promise.resolve("registered"));

    expect(report.kinds).toEqual(["unreached", "unreached"]);
    expect(report.notices.map(noticeName)).toEqual([
      "Envoy inbound unavailable",
      "Envoy inbound restored",
    ]);
  });

  test("a registration whose outcome no longer counts, being of a session the host has left or older than one sent since, tells the host's report nothing", async () => {
    const report = reportWording();

    await report.register(
      () => Promise.reject(noGrant()),
      () => false
    );
    report.at(15_000);
    await report.register(
      () => Promise.resolve("registered"),
      () => false
    );
    expect([report.kinds, report.notices]).toEqual([[], []]);

    report.at(30_000);
    await report.register(
      () => Promise.reject(noGrant()),
      () => true
    );
    report.at(45_000);
    await report.register(
      () => Promise.resolve("registered"),
      () => false
    );
    expect(report.kinds).toEqual(["refused"]);
    expect(report.notices.map(noticeName)).toEqual(["Envoy inbound unavailable"]);
  });

  test("a 503 no_grant or a lost relay subject after a told 503 repositories_unknown is told once more, as a session that receives nothing, and the restore after it says the session receives again", () => {
    for (const [failure, kind] of [
      [(outage: InboundUnavailable) => outage.refused(noGrant()), "refused"],
      [(outage: InboundUnavailable) => outage.noRelay(new Error(NO_RELAY)), "no_relay"],
    ] as const) {
      const report = reportWording();

      report.outage.accepted();
      report.at(1_000);
      report.outage.refused(repositoriesUnknown());
      report.at(16_000);
      failure(report.outage);
      report.at(31_000);
      failure(report.outage);
      report.outage.refused(repositoriesUnknown());
      report.at(46_000);
      report.outage.accepted();

      expect(report.notices.map(noticeName)).toEqual([
        "Envoy GitHub topics withheld",
        "Envoy inbound unavailable",
        "Envoy inbound restored",
      ]);
      expect(report.notices[1]).toContain(kind === "no_relay" ? NO_RELAY : NO_GRANT);
      expect(report.notices[1]).toContain("so it receives none");
      expect(report.notices[2]).toContain("so the session receives Envoy messages again");
      expect(report.kinds).toEqual(["github_withheld", kind, kind]);
    }
  });

  test("a 503 repositories_unknown after a told bus-outage 503 is told once more, and a bus-outage 503 after a told 503 repositories_unknown is not", () => {
    const afterUnrecorded = reportWording();
    afterUnrecorded.outage.refused(unrecorded());
    afterUnrecorded.at(BOUND);
    afterUnrecorded.outage.refused(unrecorded());
    afterUnrecorded.at(BOUND + 15_000);
    afterUnrecorded.outage.refused(repositoriesUnknown());
    afterUnrecorded.at(BOUND + 30_000);
    afterUnrecorded.outage.accepted();

    expect(afterUnrecorded.notices.map(noticeName)).toEqual([
      "Envoy inbound unavailable",
      "Envoy GitHub topics withheld",
      "Envoy GitHub topics followed again",
    ]);
    expect(afterUnrecorded.kinds).toEqual(["unrecorded", "github_withheld", "github_withheld"]);

    const afterWithheld = reportWording();
    afterWithheld.outage.refused(repositoriesUnknown());
    afterWithheld.at(15_000);
    afterWithheld.outage.refused(unrecorded());
    afterWithheld.at(15_000 + BOUND);
    afterWithheld.outage.refused(unrecorded());
    afterWithheld.at(30_000 + BOUND);
    afterWithheld.outage.accepted();

    expect(afterWithheld.notices.map(noticeName)).toEqual([
      "Envoy GitHub topics withheld",
      "Envoy GitHub topics followed again",
    ]);
    expect(afterWithheld.kinds).toEqual(["github_withheld", "github_withheld"]);
  });

  test("each refusal is sorted into its kind by its error, and a registration with no relay subject into its own", () => {
    const answer = (status: number, body: Record<string, string>) =>
      new EnvoyApiError({
        method: "POST",
        url: "http://listener/v1/interests/subscribe",
        status,
        responseBody: JSON.stringify(body),
      });
    const rows: [unknown, InboundOutageKind][] = [
      [unrecorded(), "unrecorded"],
      [repositoriesUnknown(), "github_withheld"],
      [answer(403, { error: WITHHELD_ERROR, reason: "repositories_unknown" }), "github_withheld"],
      [noGrant(), "refused"],
      [answer(503, { error: "the consumer failed", reason: "consumer_error" }), "refused"],
      [answer(403, { error: "not admitted", reason: "token_not_admitted" }), "refused"],
      [answer(503, { error: `listener: ${BUS_UNANSWERED_PREFIX}` }), "refused"],
      [new Error("no_grant"), "refused"],
    ];
    for (const [error, kind] of rows) {
      const report = reportWording();
      report.outage.refused(error);
      report.at(BOUND);
      report.outage.refused(error);
      expect({ error: String(error), kinds: report.kinds }).toEqual({
        error: String(error),
        kinds: [kind],
      });
    }

    const lost = reportWording();
    lost.outage.accepted();
    lost.outage.noRelay(new Error(NO_RELAY));
    expect(lost.kinds).toEqual(["no_relay"]);
  });

  test("an error whose message begins with the bus-outage prefix but is no 503 is a refusal, told at once", () => {
    for (const error of [
      new EnvoyApiError({
        method: "POST",
        url: "http://listener/v1/interests/subscribe",
        status: 500,
        responseBody: JSON.stringify({ error: UNRECORDED }),
      }),
      new Error(UNRECORDED),
    ]) {
      const report = reportWording();
      report.outage.refused(error);

      expect({ error: String(error), kinds: report.kinds }).toEqual({
        error: String(error),
        kinds: ["refused"],
      });
      expect(report.notices[0]).toContain("so it receives none");
    }
  });
});

describe("display failure re-arm", () => {
  function repositoriesUnknown(): EnvoyApiError {
    return new EnvoyApiError({
      method: "POST",
      url: "/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({
        error: "repositories unknown",
        reason: "repositories_unknown",
      }),
    });
  }

  test("a consumer that calls rearm after a failed display receives tell again on the next same-depth refusal", () => {
    let clock = 0;
    const told: { kind: InboundOutageKind; writes: boolean }[] = [];
    let lastRearm: (() => void) | undefined;
    const outage = inboundUnavailable(
      (o, telling) => {
        told.push({ kind: o.kind, writes: telling.writes });
        lastRearm = telling.rearm;
      },
      { now: () => clock, firstOpenBoundMs: 0 },
    );

    // First refusal: tell is called with writes: true.
    outage.refused(repositoriesUnknown());
    expect(told).toHaveLength(1);
    expect(told[0]!.writes).toBe(true);
    const rearm = lastRearm!;
    expect(rearm).toBeFunction();

    // The consumer's display failed asynchronously; it calls rearm.
    rearm();

    // Second refusal at same depth: tell must be called again (the re-arm
    // cleared the written flag).
    clock += 1;
    outage.refused(repositoriesUnknown());
    expect(told).toHaveLength(2);
    expect(told[1]!.writes).toBe(true);
  });

  test("rearm after recovery has no effect: the outage was already cleared", () => {
    let clock = 0;
    const told: { kind: InboundOutageKind; writes: boolean }[] = [];
    let lastRearm: (() => void) | undefined;
    const restored: InboundOutageKind[] = [];
    const outage = inboundUnavailable(
      (o, telling) => {
        told.push({ kind: o.kind, writes: telling.writes });
        lastRearm = telling.rearm;
      },
      {
        now: () => clock,
        firstOpenBoundMs: 0,
        restored: (o) => restored.push(o.kind),
      },
    );

    outage.refused(repositoriesUnknown());
    expect(told).toHaveLength(1);
    const rearm = lastRearm!;

    // Recovery clears current.
    outage.accepted();
    expect(restored).toEqual(["github_withheld"]);

    // Late rearm after recovery must not break anything.
    rearm();

    // A fresh refusal starts a new episode.  Advance clock past the hourly
    // dedup so the new episode gets writes: true.
    clock += 60 * 60_000 + 1;
    outage.refused(repositoriesUnknown());
    expect(told).toHaveLength(2);
    expect(told[1]!.writes).toBe(true);
  });

  test("red control: without rearm, repeated same-depth refusal does not call tell again", () => {
    let clock = 0;
    const told: InboundOutageKind[] = [];
    const outage = inboundUnavailable(
      (o) => told.push(o.kind),
      { now: () => clock, firstOpenBoundMs: 0 },
    );

    outage.refused(repositoriesUnknown());
    expect(told).toEqual(["github_withheld"]);

    // Same-depth refusal without rearm: tell is NOT called again
    // (this is the existing behavior and the red control).
    clock += 1;
    outage.refused(repositoriesUnknown());
    expect(told).toEqual(["github_withheld"]);
  });

  test("recovery is silent: restored callback fires but writes is the written state, no display notice", () => {
    let clock = 0;
    const told: { kind: InboundOutageKind; writes: boolean }[] = [];
    const restored: { kind: InboundOutageKind; written: boolean }[] = [];
    const outage = inboundUnavailable(
      (o, telling) => told.push({ kind: o.kind, writes: telling.writes }),
      {
        now: () => clock,
        firstOpenBoundMs: 0,
        restored: (o, telling) => restored.push({ kind: o.kind, written: telling.writes }),
      },
    );

    outage.refused(repositoriesUnknown());
    expect(told).toHaveLength(1);
    outage.accepted();
    // The restored callback should fire with the written status.
    expect(restored).toHaveLength(1);
    expect(restored[0]!.kind).toBe("github_withheld");
    // The consumer decides whether to show a notice; the tracker does not.
  });

  test("stale rearm from pre-escalation telling does not corrupt the escalated episode", () => {
    // Scenario: a github_withheld refusal fires tell with writes: true.
    // The consumer's display fails asynchronously, so it holds rearm.
    // Before rearm runs, a deeper "refused" refusal escalates current.told.
    // current.told.kind is now "refused" (depth 2), and current.told is a
    // new object.  But `current` is the SAME object (line 223: current ??=),
    // so `current === outage` in the stale rearm is TRUE.  The stale rearm
    // must NOT clear the escalated episode's families entry because
    // outage.told was mutated to the new told (line 224: current.told = told).
    let clock = 0;
    const told: { kind: InboundOutageKind; writes: boolean }[] = [];
    const rearms: (() => void)[] = [];
    const outage = inboundUnavailable(
      (o, telling) => {
        told.push({ kind: o.kind, writes: telling.writes });
        rearms.push(telling.rearm);
      },
      { now: () => clock, firstOpenBoundMs: 0 },
    );

    // Step 1: github_withheld refusal → tell(github_withheld, writes: true).
    outage.refused(repositoriesUnknown());
    expect(told).toHaveLength(1);
    expect(told[0]!.kind).toBe("github_withheld");
    expect(told[0]!.writes).toBe(true);
    const preEscalationRearm = rearms[0]!;

    // Step 2: Escalate to "refused" (depth 2 > depth 1).
    clock += 1;
    outage.refused(
      new EnvoyApiError({
        method: "POST",
        url: "/v1/interests/subscribe",
        status: 503,
        responseBody: JSON.stringify({
          error: "consumer_error",
          reason: "consumer_error",
        }),
      }),
    );
    expect(told).toHaveLength(2);
    expect(told[1]!.kind).toBe("refused");
    expect(told[1]!.writes).toBe(true);

    // Step 3: Run the stale rearm from step 1.
    // This must NOT corrupt the escalated episode.
    preEscalationRearm();

    // Step 4: Another same-depth refusal at the escalated level.
    // If the stale rearm corrupted things, this would call tell again
    // (because current.written was cleared).  It should NOT call tell
    // because the escalated episode was already written.
    clock += 2;
    outage.refused(
      new EnvoyApiError({
        method: "POST",
        url: "/v1/interests/subscribe",
        status: 503,
        responseBody: JSON.stringify({
          error: "consumer_error",
          reason: "consumer_error",
        }),
      }),
    );
    // If stale rearm is safe, told should still be length 2 — no re-tell.
    // If stale rearm corrupts, told would be length 3 (spurious re-tell).
    expect(told).toHaveLength(2);
  });

  test("failed display during continued idle outage is retried on next same-depth refusal without unrelated message", () => {
    // This test verifies the product fix: when showNotice fails, rearm
    // clears the written flag so the next refusal at the same depth
    // triggers tell again (with writes: true).  No other message
    // (delivery, unrelated refusal) is needed to trigger the retry.
    let clock = 0;
    const toldHistory: { kind: InboundOutageKind; writes: boolean }[] = [];
    let currentRearm: (() => void) | undefined;
    const outage = inboundUnavailable(
      (o, telling) => {
        toldHistory.push({ kind: o.kind, writes: telling.writes });
        currentRearm = telling.rearm;
      },
      { now: () => clock, firstOpenBoundMs: 0 },
    );

    // First refusal: display attempted.
    outage.refused(repositoriesUnknown());
    expect(toldHistory).toHaveLength(1);
    expect(toldHistory[0]!.writes).toBe(true);

    // Display fails asynchronously → consumer calls rearm.
    currentRearm!();

    // Second refusal at same depth, no other events in between.
    // This must trigger tell again (the re-arm cleared written).
    clock += 1;
    outage.refused(repositoriesUnknown());
    expect(toldHistory).toHaveLength(2);
    expect(toldHistory[1]!.writes).toBe(true);

    // Now the display succeeds (consumer does NOT call rearm).
    // Third refusal at same depth: tell should NOT be called
    // because current.written is true and same-depth refusals
    // only retry when !current.written.
    clock += 2;
    outage.refused(repositoriesUnknown());
    expect(toldHistory).toHaveLength(2);

    // The outage persists.  Simulate another display failure:
    // consumer calls rearm from the second tell.
    currentRearm!();

    // Fourth refusal: re-arm cleared written, so tell fires again.
    clock += 3;
    outage.refused(repositoriesUnknown());
    expect(toldHistory).toHaveLength(3);
    expect(toldHistory[2]!.writes).toBe(true);
  });
});
