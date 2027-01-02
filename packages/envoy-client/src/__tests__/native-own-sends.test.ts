import { expect, test } from "bun:test";
import { agentStreamControlSubject } from "@legion/contracts";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { PEER, SendsBench, toPeer, toReviewer, toTeam } from "../../test/native/own-sends-bench";
import type { GivenUpSend, SendAnswer, SendEnd, SendTarget } from "../native/own-sends";

async function started(): Promise<SendsBench> {
  const b = new SendsBench().start();
  await b.run(100);
  return b;
}

function lastWord(answer: SendAnswer): { end?: SendEnd } {
  if (answer.outcome !== "kept") throw new Error(`the message is ${answer.outcome}, and not kept`);
  const word: { end?: SendEnd } = {};
  void answer.later.then((end) => {
    word.end = end;
  });
  return word;
}

test("a message to an agent is stored once, and its sender hears so", async () => {
  const b = await started();
  const answer = await b.sent(toPeer());
  expect(answer).toMatchObject({ outcome: "stored", sequence: 1n });
  expect(b.tries.map(({ subject }) => subject)).toEqual([`notifications.agent.ACME.${PEER}`]);
  expect(JSON.parse(b.tries[0]?.body ?? "")).toMatchObject({
    event_id: answer.id,
    payload_summary: "hello",
    sender: { machine: "machine", title: "session" },
  });
  expect(b.logs).toEqual([]);
});

test("a message whose answer is lost goes out again with the same bytes, and is stored once", async () => {
  const b = await started();
  b.turns.push("stores in silence", "is silent", "is full", "nobody listens");
  const answer = await b.sent(toPeer(), 10_500);
  expect(answer).toMatchObject({ outcome: "kept", reason: "no_acknowledgement" });
  const word = lastWord(answer);
  await b.run(60_000);
  expect(word.end).toMatchObject({ id: answer.id, outcome: "stored", sequence: 1n, repeat: true });
  expect(b.seconds()).toEqual([0, 11, 23, 27, 35]);
  expect(new Set(b.tries.map(({ at: _at, ...bytes }) => JSON.stringify(bytes))).size).toBe(1);
  expect(b.stored).toHaveLength(1);
  expect(b.logs).toEqual([`Envoy send kept: ${answer.id}`, `Envoy send stored: ${answer.id}`]);
});

test("messages of an outage are kept, and go out in their order once the connection is back", async () => {
  const b = await started();
  b.connection?.break();
  await b.run(10);
  const words = [];
  for (const text of ["one", "two", "three"]) {
    const answer = await b.sent(toPeer(text));
    expect(answer).toMatchObject({ outcome: "kept", reason: "unavailable" });
    words.push(lastWord(answer));
  }
  await b.run(600_000);
  expect(b.tries).toEqual([]);
  b.connection?.comeBack();
  await b.run(50);
  expect(b.tries.map(({ body }) => JSON.parse(body).payload_summary)).toEqual([
    "one",
    "two",
    "three",
  ]);
  expect(words.map(({ end }) => end?.outcome)).toEqual(["stored", "stored", "stored"]);
});

test("an answer that comes late counts, and a second one changes nothing", async () => {
  const b = await started();
  b.turns.push({ answersAfter: [12_000, 12_500, 30_000] }, "is silent");
  const word = lastWord(await b.sent(toPeer(), 10_500));
  await b.run(60_000);
  expect(word.end).toMatchObject({ outcome: "stored", sequence: 1n });
  expect(b.seconds()).toEqual([0, 11]);
  expect(b.logs).toEqual([
    `Envoy send kept: ${word.end?.id}`,
    `Envoy send stored: ${word.end?.id}`,
  ]);
});

test("a message that was on its way when the connection broke goes out again", async () => {
  const b = await started();
  b.turns.push("is silent");
  const sending = b.links.sends.send(toPeer());
  await b.run(50);
  b.connection?.break();
  const answer = await sending;
  expect(answer).toMatchObject({ outcome: "kept", reason: "unavailable" });
  const word = lastWord(answer);
  b.connection?.comeBack();
  await b.run(50);
  expect(word.end?.outcome).toBe("stored");
  expect(b.tries).toHaveLength(2);
});

test("a message from before the first connection is kept and stored", async () => {
  const b = new SendsBench();
  b.isHubAway = true;
  b.start();
  const word = lastWord(await b.sent(toPeer()));
  await b.run(60_000);
  expect(word.end).toBeUndefined();
  b.isHubAway = false;
  await b.run(60_000);
  expect(word.end?.outcome).toBe("stored");
});

test("the hub's refusal of a subject ends the message, and no other one", async () => {
  const b = new SendsBench();
  b.rights = { ...rightsTo("ACME"), member: "full" };
  b.start();
  await b.run(100);
  b.hub.refusesPublish = (subject) => subject.startsWith("notifications.");
  for (const request of [toPeer(), toTeam(), toTeam('notifications.team.ops."a\\b"')])
    expect(await b.sent(request)).toMatchObject({ outcome: "refused", reason: "outside_grant" });
  expect((await b.sent(toReviewer())).outcome).toBe("stored");
  await b.run(600_000);
  expect(b.tries).toHaveLength(1);
});

test("a message said while the session's rights change is formed under the new ones", async () => {
  const b = await started();
  b.isHubAway = true;
  b.change(rightsTo("ACME", "OPS"));
  const { said } = toPeer();
  const words = [
    lastWord(await b.sent(toPeer())),
    lastWord(await b.sent({ to: { kind: "agent", session: PEER, project: "OPS" }, said })),
  ];
  b.isHubAway = false;
  await b.run(60_000);
  expect(words.map(({ end }) => end?.outcome)).toEqual(["stored", "stored"]);
  expect(b.tries.map(({ subject }) => subject)).toEqual([
    `notifications.agent._.${PEER}`,
    `notifications.agent.OPS.${PEER}`,
  ]);
  for (const { body } of b.tries)
    expect(Object.keys(JSON.parse(body).sender)).toEqual(["session_id"]);
});

test.each([
  "the log is full",
  "the connection is gone",
  "there was no connection yet",
  "the connection knew one of them",
])(
  "a message said under two projects while %s carries the session's id alone once one is lost",
  async (why) => {
    const b = new SendsBench();
    const isGone = why === "the connection is gone";
    const isGained = why === "the connection knew one of them";
    b.rights = isGained ? rightsTo("ACME") : rightsTo("ACME", "OPS");
    b.isHubAway = why === "there was no connection yet";
    b.start();
    await b.run(100);
    if (isGone || isGained) {
      b.isHubAway = true;
      b.connection?.break();
      await b.run(10);
      b.change(rightsTo("ACME", "OPS"));
    }
    b.otherwise = "is full";
    const { said } = toPeer();
    const to = { kind: "agent", session: PEER, project: "ACME" } as const;
    const word = lastWord(await b.sent({ to, said, roles: ["reviewer"] }));
    b.isHubAway = false;
    if (!isGone) {
      await b.run(60_000);
      expect(b.tries.length).toBeGreaterThan(0);
    }
    b.otherwise = "stores";
    b.change(rightsTo("ACME"));
    await b.run(600_000);
    expect(word.end?.outcome).toBe("stored");
    for (const { body } of b.tries)
      expect(Object.keys(JSON.parse(body).sender)).toEqual(["session_id"]);
  }
);

test("a message stays as it was said, whatever its caller does with the request", async () => {
  const b = await started();
  b.connection?.break();
  await b.run(10);
  const to = { kind: "agent" as const, session: PEER };
  const word = lastWord(await b.sent({ to, said: { text: "hello" } }));
  to.session = SESSION;
  b.connection?.comeBack();
  await b.run(50);
  expect(word.end?.outcome).toBe("stored");
  expect(b.tries.map(({ subject }) => subject)).toEqual([`notifications.agent.ACME.${PEER}`]);
});

test("a message kept for a project that the session loses is refused once it has other rights", async () => {
  const b = await started();
  b.turns.push("is silent");
  const word = lastWord(await b.sent(toPeer(), 10_500));
  b.hub.refusesPublish = (subject) => subject.includes(".ACME.");
  b.change(rightsTo("OPS"));
  await b.run(1_000);
  expect(word.end).toMatchObject({ outcome: "refused", reason: "outside_grant" });
  expect(word.end).toMatchObject({ may_be_stored: true });
  expect(b.logs).toContain(`Envoy send may be stored: ${word.end?.id} (outside_grant)`);
});

test("a message to a role goes out under the session's present rights with its own id", async () => {
  const b = await started();
  b.turns.push("stores in silence");
  const word = lastWord(await b.sent(toReviewer(), 10_500));
  b.change(rightsTo("ACME", "OPS"));
  await b.run(1_000);
  expect(word.end?.outcome).toBe("stored");
  const [first, second] = b.tries;
  expect(second?.subject).not.toBe(first?.subject);
  expect(second?.id).toBe(first?.id ?? "");
  expect(b.stored).toHaveLength(1);
});

test("a message to a team goes out again with the same bytes, also under other rights, and a program's topic takes none", async () => {
  const b = await started();
  expect(await b.sent(toTeam())).toMatchObject({ outcome: "refused", reason: "not_allowed" });
  b.change({ ...rightsTo("ACME"), member: "full" });
  await b.run(100);
  const ofPrograms = toTeam("notifications.team.program.deploy");
  expect(await b.sent(ofPrograms)).toMatchObject({ outcome: "refused", reason: "target" });
  expect(b.tries).toEqual([]);
  b.turns.push("stores in silence");
  const word = lastWord(await b.sent(toTeam(), 10_500));
  b.change({ ...rightsTo("ACME", "OPS"), member: "full" });
  await b.run(1_000);
  expect(word.end).toMatchObject({ outcome: "stored", repeat: true });
  const [first, second] = b.tries.map(({ at: _at, ...bytes }) => bytes);
  expect(first?.subject).toBe("notifications.team.ops.all");
  expect(second).toEqual(first);
});

test("a second call with the key of a message is that message, also while it waits", async () => {
  const b = await started();
  const named = { ...toPeer(), key: "once" };
  b.turns.push("is silent");
  const first = b.links.sends.send(named);
  const waiting = await b.sent(named, 10_500);
  expect(waiting).toEqual({ ...(await first), repeat: true });
  expect(waiting.outcome).toBe("kept");
  await b.run(2_000);
  expect(b.tries).toHaveLength(2);
  expect(await b.sent(named)).toMatchObject({ id: waiting.id, outcome: "stored", repeat: true });
  expect(b.tries).toHaveLength(2);
  const other = await b.sent({ ...toPeer(), key: "twice" });
  expect(other.id).not.toBe(waiting.id);
  expect(b.stored).toHaveLength(2);
});

test("the key and the receiver alone name a message, however the call is written", async () => {
  const b = await started();
  const { said } = toPeer();
  const sameReceiver: readonly (readonly [SendTarget, SendTarget])[] = [
    [
      { kind: "agent", session: PEER },
      { session: PEER, project: "ACME", kind: "agent" },
    ],
    [
      { kind: "role", project: "ACME", role: "reviewer" },
      { role: "reviewer", project: "ACME", kind: "role", delivery_mode: "connected_only" },
    ],
  ];
  for (const [one, other] of sameReceiver) {
    const first = await b.sent({ to: one, said, key: "once" });
    expect(await b.sent({ to: other, said, key: "once" })).toMatchObject({
      id: first.id,
      outcome: "stored",
    });
  }
  expect(b.stored).toHaveLength(2);
});

test("a message that waits keeps its key, however many other ones are refused", async () => {
  const b = await started();
  b.turns.push("is silent");
  const named = { ...toPeer(), key: "once" };
  expect(b.links.sends.isRepeat(named.to, "once")).toBe(false);
  const waiting = await b.sent(named, 10_500);
  expect(b.links.sends.isRepeat(named.to, "once")).toBe(true);
  for (let number = 0; number < 1_001; number += 1)
    await b.links.sends.send({ ...toPeer(" "), key: `refused ${number}` });
  expect(await b.sent(named)).toEqual({ ...waiting, repeat: true });
  await b.run(2_000);
  expect(b.stored).toHaveLength(1);
});

test("a message that was stored under its key is not said again under other rights or without a hub", async () => {
  const b = await started();
  const named = { ...toPeer(), key: "once" };
  const first = await b.sent(named);
  b.change(rightsTo("OPS"));
  await b.run(1_000);
  expect(await b.sent(named)).toMatchObject({ id: first.id, outcome: "stored" });
  b.connection?.break();
  await b.run(10);
  expect(await b.sent(named)).toMatchObject({ id: first.id, outcome: "stored" });
  expect(await b.links.sends.close()).toEqual([]);
  expect(b.tries).toHaveLength(1);
  expect(b.logs).toEqual([]);
});

test("a message that may be stored keeps that answer under its key, and a refused one can be sent anew", async () => {
  const b = await started();
  const named = { ...toReviewer(), key: "once" };
  b.turns.push({ fails: 403 }, "is silent", { fails: 403 });
  expect((await b.sent(named)).outcome).toBe("refused");
  const word = lastWord(await b.sent(named, 10_500));
  await b.run(2_000);
  expect(word.end).toMatchObject({ outcome: "refused", may_be_stored: true });
  expect(await b.sent(named)).toEqual({ ...(word.end as SendEnd), repeat: true });
  expect(b.tries).toHaveLength(3);
});

test("a refused message says that it may be stored only where an earlier try had no answer", async () => {
  const b = await started();
  const refusedAfter = async (...turns: typeof b.turns) => {
    b.turns.push(...turns, { fails: 403 });
    const word = lastWord(await b.sent(toReviewer(), 10_500));
    await b.run(20_000);
    return word.end;
  };
  expect(await refusedAfter("is silent")).toMatchObject({
    outcome: "refused",
    may_be_stored: true,
  });
  b.turns.push({ fails: 403 });
  expect(await b.sent(toReviewer())).not.toHaveProperty("may_be_stored");
  b.connection?.break();
  await b.run(10);
  const unsent = lastWord(await b.sent(toPeer()));
  const closing = b.links.sends.close(1_000);
  await b.run(1_500);
  await closing;
  expect(unsent.end).toMatchObject({ outcome: "given-up" });
  expect(unsent.end).not.toHaveProperty("may_be_stored");
});

test("a fault of the role service is waited for, and its refusal is not", async () => {
  const b = await started();
  b.turns.push({ fails: 500 }, "stores", { fails: 403 });
  const answer = await b.sent(toReviewer());
  expect(answer).toMatchObject({ outcome: "kept", reason: "service_error" });
  const word = lastWord(answer);
  await b.run(2_000);
  expect(word.end?.outcome).toBe("stored");
  expect(await b.sent(toReviewer())).toMatchObject({ outcome: "refused", reason: "role_service" });
});

test("what the form refuses never goes out, and says why", async () => {
  const b = await started();
  const refusals = [
    { request: { ...toPeer(), to: { kind: "agent", session: "*" } }, reason: "target" },
    { request: toPeer("x".repeat(1_000_001)), reason: "too_large" },
    { request: toPeer(" "), reason: "message" },
  ] as const;
  for (const { request, reason } of refusals) {
    const answer = await b.sent(request);
    expect(answer).toMatchObject({ outcome: "refused", reason });
    expect("detail" in answer && answer.detail).toContain(reason);
  }
  b.hub.mostBytes = 100;
  expect(await b.sent(toPeer())).toMatchObject({ outcome: "refused", reason: "too_large" });
  expect(b.tries).toEqual([]);
});

test("the host hears from the present token whether the session stores its own messages", async () => {
  const b = new SendsBench();
  expect(b.links.sends.isAllowed).toBe(false);
  b.isAllowed = true;
  expect(b.links.sends.isAllowed).toBe(false);
  b.start();
  await b.run(100);
  expect(b.links.sends.isAllowed).toBe(true);
  b.connection?.break();
  await b.run(10);
  expect(b.links.sends.isAllowed).toBe(true);
  b.isAllowed = false;
  expect(b.links.sends.isAllowed).toBe(false);
});

test("a token without rights sends nothing", async () => {
  const b = new SendsBench();
  b.isAllowed = true;
  b.rights = undefined;
  b.start();
  await b.run(100);
  expect(await b.sent(toPeer())).toMatchObject({ outcome: "refused", reason: "not_allowed" });
  expect(b.links.sends.isAllowed).toBe(false);
});

test("a full store refuses the new message and loses none that it keeps", async () => {
  const b = await started();
  b.connection?.break();
  await b.run(10);
  const kept = await Promise.all(Array.from({ length: 1_000 }, () => b.links.sends.send(toPeer())));
  expect(new Set(kept.map(({ outcome }) => outcome))).toEqual(new Set(["kept"]));
  expect(await b.sent(toPeer())).toMatchObject({ outcome: "refused", reason: "full" });
  b.connection?.comeBack();
  await b.run(1_000);
  expect(b.stored).toHaveLength(1_000);
  expect((await b.sent(toPeer())).outcome).toBe("stored");
});

test.each([
  { name: "to a team in a break", to: toTeam().to, before: [], after: [], breaks: true },
  {
    name: "to an agent in a break",
    to: toPeer().to,
    before: ["ACME"],
    after: ["ACME"],
    breaks: true,
  },
  {
    name: "to an agent while the log is full, and the session then loses a project",
    to: toPeer().to,
    before: ["ACME", "OPS"],
    after: ["ACME"],
    breaks: false,
  },
])("each of a thousand long messages that are kept is stored: $name", async (row) => {
  const b = new SendsBench();
  b.rights = { ...rightsTo(...row.before), member: "full" };
  b.start();
  await b.run(100);
  if (row.breaks) {
    b.isHubAway = true;
    b.connection?.break();
    await b.run(10);
  } else b.otherwise = "is full";
  const said = { text: "x".repeat(16_200) };
  const sending = Array.from({ length: 1_000 }, () => b.links.sends.send({ to: row.to, said }));
  await b.run(20);
  const answers = await Promise.all(sending);
  const words = answers.filter(({ outcome }) => outcome === "kept").map(lastWord);
  expect(words.length).toBeGreaterThan(900);
  expect(words.length).toBeLessThan(1_000);
  b.otherwise = "stores";
  b.isHubAway = false;
  b.change({ ...rightsTo(...row.after), member: "full" });
  await b.run(60_000);
  expect(new Set(words.map(({ end }) => end?.outcome))).toEqual(new Set(["stored"]));
});

test("messages from before the first connection are kept only while their bodies fit", async () => {
  const b = new SendsBench();
  b.isHubAway = true;
  b.start();
  const text = '"'.repeat(240_000);
  const answers = await Promise.all(
    Array.from({ length: 50 }, () => b.links.sends.send(toPeer(text)))
  );
  const kept = answers.filter(({ outcome }) => outcome === "kept").map(lastWord);
  expect(answers.filter(({ outcome }) => outcome !== "kept")).toEqual(
    Array.from({ length: 50 - kept.length }, () =>
      expect.objectContaining({ outcome: "refused", reason: "full" })
    )
  );
  b.isHubAway = false;
  await b.run(60_000);
  expect(new Set(kept.map(({ end }) => end?.outcome))).toEqual(new Set(["stored"]));
  const bytes = b.tries.reduce((sum, { body }) => sum + body.length, 0);
  expect(bytes).toBeLessThanOrEqual(16_777_216);
  expect(bytes).toBeGreaterThan(16_000_000);
});

test("the end comes after eleven minutes at most, and at once where nothing is kept", async () => {
  for (const withinMs of [Number.POSITIVE_INFINITY, Number.NaN, 1_200_000]) {
    expect(await (await started()).links.sends.close(withinMs)).toEqual([]);
    const b = await started();
    b.otherwise = "is silent";
    await b.sent(toPeer(), 10_500);
    let givenUp: number | undefined;
    void b.links.sends.close(withinMs).then(({ length }) => {
      givenUp = length;
    });
    await b.run(650_000);
    expect(givenUp).toBeUndefined();
    await b.run(10_100);
    expect(givenUp).toBe(1);
  }
});

test("the end waits for what is kept, and gives up by name what has no answer in time", async () => {
  const b = await started();
  b.otherwise = "is silent";
  const answers = [await b.sent(toPeer("one"), 10_500), await b.sent(toPeer("two"), 10_500)];
  const words = answers.map(lastWord);
  const closing = b.links.sends.close(30_000);
  expect(await b.sent(toPeer())).toMatchObject({ outcome: "refused", reason: "closing" });
  await b.run(5_000);
  b.turns.push("stores");
  await b.run(25_000);
  const givenUp = await closing;
  expect(words.map(({ end }) => end?.outcome).sort()).toEqual(["given-up", "stored"]);
  expect(givenUp).toMatchObject([{ outcome: "given-up", to: { session: PEER } }]);
  expect(b.logs.at(-1)).toBe(`Envoy send may be stored: ${givenUp[0]?.id} (no_acknowledgement)`);
  const made = b.tries.length;
  await b.run(600_000);
  expect(b.tries).toHaveLength(made);
});

test("a session that goes back to the old path names what it could not store", async () => {
  const b = await started();
  b.turns.push("is silent");
  const word = lastWord(await b.sent(toPeer(), 10_500));
  b.isOnOldPath = true;
  b.change(rightsTo("OPS"));
  await b.run(1_000);
  expect(word.end).toMatchObject({ outcome: "given-up", may_be_stored: true });
  expect(await b.links.sends.close()).toEqual([word.end as GivenUpSend]);
  expect(b.hub.connected).toBe(1);
});

test("the live view ends with the mail, also where the connection stays for a message", async () => {
  const b = await started();
  const control = agentStreamControlSubject(SESSION);
  const orders: string[] = [];
  b.links.onOrder((order) => {
    orders.push(new TextDecoder().decode(order));
  });
  const order = async (words: string) => {
    b.hub.connect().publish(control, words);
    await b.run(50);
  };
  await order("before");
  b.turns.push("is silent", "is silent");
  const word = lastWord(await b.sent(toPeer(), 10_500));
  b.links.close();
  const isSilent = async () => {
    await order("after");
    expect(orders).toEqual(["before"]);
    expect(b.links.sendFrame(new Uint8Array())).toBe(false);
    expect(b.connection?.listens(control)).toBe(false);
  };
  await isSilent();
  b.change(rightsTo("ACME", "OPS"));
  await b.run(100);
  expect(word.end).toBeUndefined();
  await isSilent();
  await b.run(20_000);
  expect(word.end?.outcome).toBe("stored");
});

test("the connection outlives the session's mail while a message is kept, also through a break", async () => {
  const b = new Bench();
  const mail = b.session();
  await b.run(250);
  const answer = mail.sends.send(toPeer());
  await b.run(10_500);
  const word = lastWord(await answer);
  const closed = mail.close(1_000);
  await b.run(40_000);
  await closed;
  const before = b.sent.filter(({ subject }) => subject.endsWith(PEER)).length;
  b.break();
  await b.run(1_000);
  b.comeBack();
  await b.run(50);
  const sent = b.sent.filter(({ subject }) => subject.endsWith(PEER));
  expect(sent.length).toBe(before + 1);
  expect(word.end).toBeUndefined();
  await b.run(660_000);
  expect(word.end?.outcome).toBe("given-up");
  expect(b.hub.connected).toBe(1);
});
