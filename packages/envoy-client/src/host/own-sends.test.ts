import { describe, expect, test } from "bun:test";
import { StandInSends } from "../../test/native/stand-in-library";
import { taskSubagentAddress } from "../task-subagent-address";
import type { FoundSession } from "../transport";
import { lostSendText, publishFromSession, SendingSessions, sendFromSession } from "./own-sends";
import type { GivenUpSend, SendAnswer } from "./session-mail";

const RECIPIENT = "ses_recipient";
const HELPER = taskSubagentAddress("ses_parent", "Helper");
const WORDS = { session_id: RECIPIENT, message: "hello" };

const sending = (answer?: SendAnswer) => {
  const sends = new StandInSends();
  sends.isAllowed = true;
  if (answer !== undefined) sends.answer = () => answer;
  return sends;
};
const knows = (found: FoundSession) => ({ findSession: async () => found });
const live = knows({ state: "live" });

describe("a message to one session", () => {
  test("is stored by the session itself, and the agent reads what the listener knows of the recipient", async () => {
    const sends = sending();
    const sent = await sendFromSession({ sends, roles: ["_.reviewer"] }, live, {
      ...WORDS,
      idempotency_key: "once",
      in_reply_to: "message-0",
    });
    expect(sends.asked).toEqual([
      {
        to: { kind: "agent", session: RECIPIENT },
        said: { text: "hello", in_reply_to: "message-0" },
        key: "once",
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
    const to = (isHandedOn: boolean) =>
      sendFromSession({ sends }, knows({ state: "unknown", isHandedOn }), WORDS);
    await expect(to(false)).rejects.toThrow(`Envoy knows no session ${RECIPIENT}`);
    expect(await to(true)).toBeUndefined();
    expect(sends.asked).toEqual([]);
  });

  test("is stored although the listener does not answer, and the agent reads that nobody looked", async () => {
    const sends = sending();
    const silent = {
      findSession: async () => {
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
      findSession: async (session: string): Promise<FoundSession> => {
        looked.push(session);
        return { state: "live" };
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
      later: new Promise(() => undefined),
    });
    const sent = await sendFromSession({ sends: waits }, live, WORDS);
    expect(sent?.text).toContain("so do not send it again");
    expect(sent?.details).toMatchObject({ event_id: "send-2", stored: false });
    const refuses = sending({ id: "send-3", outcome: "refused", reason: "outside_grant" });
    await expect(sendFromSession({ sends: refuses }, live, WORDS)).rejects.toThrow(
      "Envoy stored nothing"
    );
  });
});

describe("a message to a topic", () => {
  const publish = (topic: string, sends = sending()) =>
    publishFromSession({ sends, subagent: HELPER }, { topic, message: "hello" });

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
    expect(unheld.details).toMatchObject({ kept: true });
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

  test("answers a later call under its key with its end, and says where it may have arrived", async () => {
    for (const end of [lost, { id: "send-5", outcome: "refused", reason: "project" } as const]) {
      const again = (answer: SendAnswer) =>
        sendFromSession({ sends: sending(answer) }, live, WORDS);
      await expect(again(end)).rejects.not.toThrow("Ask the recipient");
      const inDoubt = expect(again({ ...end, may_be_stored: true })).rejects;
      await inDoubt.toThrow(/may or may not have been sent.*Ask the recipient/);
    }
  });

  test("of a session that the program left is named at the program's end, until it is stored", async () => {
    const sessions = new SendingSessions();
    const settled = Promise.withResolvers<readonly GivenUpSend[]>();
    const asked: (number | undefined)[] = [];
    const left = {
      sessionId: "ses_left",
      finishSends: (withinMs?: number) => {
        asked.push(withinMs);
        return withinMs === undefined ? settled.promise : Promise.resolve([lost]);
      },
    };
    sessions.add(left);
    sessions.left(left);
    const [line] = await sessions.finish(1_000);
    expect(line).toContain("the message send-5 from session ses_left");
    expect(asked).toEqual([undefined, 1_000]);
    settled.resolve([]);
    await settled.promise;
    await Promise.resolve();
    expect(await sessions.finish(1_000)).toEqual([]);
  });
});
