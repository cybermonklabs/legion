import { describe, expect, test } from "bun:test";
import { StandInSends } from "../../test/native/stand-in-library";
import { taskSubagentAddress } from "../task-subagent-address";
import type { MessageRecipient } from "../transport";
import { lostSendText } from "./own-send-words";
import { publishFromSession, SendingSessions, sendFromSession } from "./own-sends";
import type { GivenUpSend, SendAnswer, SendEnd } from "./session-mail";

const RECIPIENT = "ses_recipient";
const HELPER = taskSubagentAddress("ses_parent", "Helper");
const WORDS = { session_id: RECIPIENT, message: "hello" };

const sending = (answer?: SendAnswer) => {
  const sends = new StandInSends();
  sends.isAllowed = true;
  if (answer !== undefined) sends.answer = () => answer;
  return sends;
};
const knows = (found: Partial<MessageRecipient>) => ({
  findRecipient: async (): Promise<MessageRecipient> => ({
    state: "live",
    isHandedOn: false,
    ...found,
  }),
});
const live = knows({});
const unasked = {
  findRecipient: async (): Promise<MessageRecipient> => {
    throw new Error("the recipient was asked for");
  },
};
const neverSent = { later: new Promise<SendEnd>(() => undefined) };

describe("a message to one session", () => {
  test("is stored by the session itself, and the agent reads what the listener knows of the recipient", async () => {
    const sends = sending();
    const sent = await sendFromSession({ sends, roles: ["_.reviewer"] }, live, {
      ...WORDS,
      in_reply_to: "message-0",
    });
    expect(sends.asked).toEqual([
      {
        to: { kind: "agent", session: RECIPIENT },
        said: { text: "hello", in_reply_to: "message-0" },
        roles: ["_.reviewer"],
      },
    ]);
    expect(sent?.details).toMatchObject({
      event_id: "send-1",
      recipient: RECIPIENT,
      recipient_state: "live",
      confirmed: true,
    });
  });

  test("to a stopped session is stored, and the agent reads that it waits", async () => {
    const stopped = knows({ state: "stopped", lastSeen: 1_700_000_000_000 });
    const sent = await sendFromSession({ sends: sending() }, stopped, WORDS);
    expect(sent?.text).toContain("the session is stopped");
    expect(sent?.details).toMatchObject({ state: "stopped", last_seen: 1_700_000_000_000 });
  });

  test("to nobody is not stored, and one that Legion takes on goes through the listener", async () => {
    const sends = sending();
    const to = (found: Partial<MessageRecipient>) =>
      sendFromSession({ sends }, knows(found), WORDS);
    await expect(to({ state: "unknown" })).rejects.toThrow(`Envoy knows no session ${RECIPIENT}`);
    for (const state of ["unknown", "stopped"] as const)
      expect(await to({ state, isHandedOn: true })).toBeUndefined();
    expect(sends.asked).toEqual([]);
  });

  test("under a key that the listener gave for a repeat goes back to the listener, unasked", async () => {
    const sends = sending();
    const again = { ...WORDS, idempotency_key: "0f6c1e3a-7d2b-4c8e-9a51-3b7e2d4f6a80" };
    expect(await sendFromSession({ sends }, unasked, again)).toBeUndefined();
    expect(sends.asked).toEqual([]);
  });

  test("to a session where nothing takes it into the conversation says so", async () => {
    const sent = await sendFromSession(
      { sends: sending() },
      knows({ state: "no_receiver" }),
      WORDS
    );
    expect(sent?.text).toContain("takes no message into its conversation now");
    expect(sent?.details).toEqual({
      event_id: "send-1",
      recipient: RECIPIENT,
      confirmed: true,
      state: "no_receiver",
    });
  });

  test("is stored although the listener does not answer, and the agent reads that nobody looked", async () => {
    const sends = sending();
    const silent = {
      findRecipient: async () => {
        throw new Error("the listener did not answer");
      },
    };
    const sent = await sendFromSession({ sends }, silent, WORDS);
    expect(sends.asked).toHaveLength(1);
    expect(sent?.text).toContain("was not read: the listener did not answer");
    expect(sent?.details).toMatchObject({ confirmed: false });
  });

  test("of a subagent names it, and one to a subagent looks for the session that runs it", async () => {
    const sends = sending();
    const looked: string[] = [];
    const client = {
      findRecipient: async (session: string): Promise<MessageRecipient> => {
        looked.push(session);
        return { state: "live", isHandedOn: false };
      },
    };
    const to = taskSubagentAddress(RECIPIENT, "Scout") ?? "";
    await sendFromSession({ sends, subagent: HELPER }, client, {
      ...WORDS,
      session_id: to,
    });
    expect(looked).toEqual([RECIPIENT]);
    expect(sends.asked).toMatchObject([{ to: { kind: "agent", session: to }, subagent: HELPER }]);
  });

  test("that waits is the session's to send, and one that Envoy refuses is an error", async () => {
    const waits = sending({
      id: "send-2",
      outcome: "kept",
      reason: "unavailable",
      ...neverSent,
    });
    const sent = await sendFromSession({ sends: waits }, live, WORDS);
    expect(sent?.text).toContain("not confirmed yet: Envoy cannot be reached");
    expect(sent?.text).toContain("so do not send it again");
    expect(sent?.details).toEqual({
      event_id: "send-2",
      kept_by_session: true,
      reason: "unavailable",
    });
    const refuses = sending({ id: "send-3", outcome: "refused", reason: "outside_grant" });
    await expect(sendFromSession({ sends: refuses }, live, WORDS)).rejects.toThrow(
      "Envoy stored nothing"
    );
  });
});

describe("a message to a topic", () => {
  const publish = (topic: string, sends = sending()) =>
    publishFromSession({ sends }, { topic, message: "hello" });

  test("of a role goes to that role as the session itself, and the agent reads who holds it", async () => {
    const held = sending({
      id: "send-4",
      outcome: "stored",
      holder: { session: RECIPIENT, holder_state: "live" },
    });
    const sent = await publish("notifications.role.TEAM.reviewer", held);
    expect(held.asked).toEqual([
      { to: { kind: "role", project: "TEAM", role: "reviewer" }, said: { text: "hello" } },
    ]);
    expect(sent.details).toMatchObject({ holder: RECIPIENT, holder_state: "live" });
    const unheld = await publish("notifications.role.TEAM.reviewer");
    expect(unheld.text).toContain("did not say which session holds the role");
    expect(unheld.details).toEqual({
      event_id: "send-1",
      topic: "notifications.role.TEAM.reviewer",
    });
  });

  test("of a team goes to its followers, and any other topic is refused before it is sent", async () => {
    const sends = sending();
    const topic = "notifications.team.alpha.all";
    expect((await publish(topic, sends)).details).toEqual({ event_id: "send-1", topic });
    await expect(publish("notifications.agent.ses_b", sends)).rejects.toThrow("Use envoy_send");
    await expect(publish("notifications.ci.build", sends)).rejects.toThrow("is neither");
    expect(sends.asked).toEqual([{ to: { kind: "team", topic }, said: { text: "hello" } }]);
  });
});

describe("a message that the session keeps", () => {
  const to = { kind: "agent", session: RECIPIENT } as const;
  const lost: GivenUpSend = { id: "send-5", outcome: "given-up", to, reason: "unavailable" };

  test("is a line for the agent only where it is not stored", () => {
    expect(lostSendText({ id: "send-5", outcome: "stored" }, to, undefined)).toBeUndefined();
    const refused = { id: "send-5", outcome: "refused", reason: "project" } as const;
    expect(lostSendText(refused, to, "Scout")).toContain("your subagent Scout");
    for (const end of [lost, refused]) {
      expect(lostSendText(end, to, undefined)).toContain("was not sent");
      const inDoubt = lostSendText({ ...end, may_be_stored: true }, to, undefined);
      expect(inDoubt).toContain("may or may not have been sent");
      expect(inDoubt).toContain("Ask the recipient");
    }
  });

  test("is an error where the call's own answer says so, which names one that may have arrived", async () => {
    for (const end of [lost, { id: "send-5", outcome: "refused", reason: "project" } as const]) {
      const answered = (answer: SendAnswer) =>
        sendFromSession({ sends: sending(answer) }, live, WORDS);
      await expect(answered(end)).rejects.not.toThrow("Ask the recipient");
      const inDoubt = expect(answered({ ...end, may_be_stored: true })).rejects;
      await inDoubt.toThrow(/may or may not have been sent.*Ask the recipient/);
    }
  });

  const kept = (later: Promise<SendEnd>): SendAnswer => ({
    id: "send-5",
    outcome: "kept",
    reason: "unavailable",
    later,
  });
  const program = (
    answer: SendAnswer | Promise<SendAnswer>,
    isNoted: () => boolean = () => true
  ) => {
    const logged: string[] = [];
    const noted: string[] = [];
    const told = Promise.withResolvers<void>();
    const sends = new StandInSends();
    sends.answer = () => answer;
    const sessions = new SendingSessions((_level, text) => logged.push(text));
    const open = sessions.open("ses_left", sends, async (text) => {
      noted.push(text);
      told.resolve();
      return isNoted();
    });
    return { sessions, sends, open, logged, noted, told: told.promise };
  };
  const request = { to, said: { text: "hello" } };

  test("is told to its agent once", async () => {
    const later = Promise.withResolvers<SendEnd>();
    const { sessions, open, logged, noted, told } = program(kept(later.promise));
    await open.send(request);
    later.resolve(lost);
    await told;
    expect(await sessions.finish(1_000)).toEqual([]);
    expect(noted).toEqual([expect.stringContaining("Your message send-5")]);
    expect(logged).toEqual([]);
  });

  const unwritten: readonly (readonly [how: string, isNoted: () => boolean, why: string[]])[] = [
    ["was not", () => false, []],
    [
      "failed to be",
      () => {
        throw new Error("the note was not written");
      },
      ["session ses_left: cannot note a lost send: the note was not written"],
    ],
  ];
  test.each(unwritten)(
    "is named in the log where the line to its agent %s written",
    async (_, isNoted, why) => {
      const { sessions, open, logged } = program(kept(Promise.resolve(lost)), isNoted);
      await open.send(request);
      const lines = await sessions.finish(1_000);
      expect(lines).toEqual([expect.stringMatching(/^session ses_left: Your message send-5 /)]);
      expect(logged).toEqual([...why, ...lines]);
    }
  );

  test("of a session that opens at the program's end gets no longer than the others", async () => {
    const { sessions } = program(lost);
    const late = new StandInSends();
    late.keepUntilClosed("send-5");
    const end = sessions.finish(1_000);
    await sessions.open("ses_late", late, async () => true).send(request);
    expect(await end).toEqual([expect.stringContaining("session ses_late: Your message send-5")]);
    expect(late.closedWithin).toEqual([1_000]);
  });

  test("of a session that the program left is named at the program's end", async () => {
    const { sessions, sends, open, noted } = program(kept(Promise.resolve(lost)));
    sends.keepUntilClosed("send-5");
    await open.send(request);
    open.left();
    expect(await sessions.finish(1_000)).toEqual([
      expect.stringContaining("session ses_left: Your message send-5"),
    ]);
    expect(sends.closedWithin).toEqual([undefined, 1_000]);
    expect(noted).toEqual([]);
  });

  test("is named too where its call had no answer yet at the program's end", async () => {
    const answer = Promise.withResolvers<SendAnswer>();
    const { sessions, open } = program(answer.promise);
    const call = open.send(request);
    const end = sessions.finish(1_000);
    answer.resolve(lost);
    await call;
    expect(await end).toHaveLength(1);
  });
});
