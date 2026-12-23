import { expect } from "bun:test";
import { agentStreamControlSubject } from "@legion/contracts";
import { settled } from "@legion/test-fixtures/wait";
import { createInbox, type NatsConnection } from "nats";
import { type NatsServer, sessionReplySubject } from "./nats-server";

const REPLAY_ASK = new TextEncoder().encode(JSON.stringify({ v: 1, type: "replay" }));

function throwIfClosed(requester: NatsConnection, what: string): void {
  if (requester.isClosed()) {
    throw new Error(`stopped waiting for ${what}: the requester's connection has closed`);
  }
}

async function askReplay(
  requester: NatsConnection,
  sessionID: string,
  reply: string
): Promise<string> {
  const what = `a replay answer on ${reply}`;
  const answers = requester.subscribe(reply);
  try {
    await requester.flush();
    const answered = (async () => {
      for await (const answer of answers) {
        if (answer.headers?.code === 503) {
          throw new Error(`NATS found no stream control subscriber for ${sessionID}`);
        }
        return answer.string();
      }
      return undefined;
    })();
    throwIfClosed(requester, what);
    requester.publish(agentStreamControlSubject(sessionID), REPLAY_ASK, { reply });
    const answer = await settled(what, answered);
    if (answer === undefined) {
      throwIfClosed(requester, what);
      throw new Error(`stopped waiting for ${what}: its subscription closed with no answer`);
    }
    return answer;
  } finally {
    answers.unsubscribe();
  }
}

export interface ReplayGrantScenario {
  readonly server: NatsServer;
  readonly requester: NatsConnection;
  readonly sessionID: string;
}

export async function runReplayGrantScenario(scenario: ReplayGrantScenario): Promise<void> {
  const { server, requester, sessionID } = scenario;
  const own = () => sessionReplySubject(createInbox(), sessionID);
  const answer = await askReplay(requester, sessionID, own());
  expect(JSON.parse(answer)).toMatchObject({ v: 1, session_id: sessionID });

  const before = `${createInbox()}.1`;
  const arrived: string[] = [];
  const unexpected = Promise.withResolvers<never>();
  unexpected.promise.catch(() => undefined);
  const answers = requester.subscribe(before, {
    callback: (error, message) => {
      if (error !== null && error !== undefined) {
        unexpected.reject(error);
        return;
      }
      arrived.push(message.string());
      unexpected.reject(
        new Error(`a replay asked on ${before} was answered there: ${JSON.stringify(arrived)}`)
      );
    },
  });
  const what = `the server's log of a refused publish to ${before}`;
  const stopLog = new AbortController();
  try {
    await requester.flush();
    throwIfClosed(requester, what);
    const refused = server.waitForLog(
      what,
      (line) => line.includes("Publish Violation") && line.includes(`"${before}"`),
      stopLog.signal
    );
    const answered = Promise.race([refused, unexpected.promise]);
    answered.catch(() => undefined);
    requester.publish(agentStreamControlSubject(sessionID), REPLAY_ASK, { reply: before });
    await settled(what, answered);
    await requester.flush();
    expect(arrived).toEqual([]);
  } finally {
    stopLog.abort();
    answers.unsubscribe();
  }

  const again = await askReplay(requester, sessionID, own());
  expect(JSON.parse(again)).toMatchObject({ session_id: sessionID });
}
