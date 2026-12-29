import { expect } from "bun:test";
import { agentStreamControlSubject } from "@legion/contracts";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { createInbox, type NatsConnection } from "@nats-io/nats-core";
import { type NatsServer, sessionReplySubject } from "./nats-server";

const REPLAY_ASK = new TextEncoder().encode(JSON.stringify({ v: 1, type: "replay" }));

const ASK_AGAIN_MS = 500;

function throwIfClosed(requester: NatsConnection, what: string): void {
  if (requester.isClosed()) {
    throw new Error(`stopped waiting for ${what}: the requester's connection has closed`);
  }
}

async function askUntilAnswered(
  requester: NatsConnection,
  sessionID: string,
  reply: string
): Promise<string> {
  const what = `a replay answer on ${reply}`;
  const answers = requester.subscribe(reply);
  const ask = (): void => {
    if (requester.isClosed()) return;
    requester.publish(agentStreamControlSubject(sessionID), REPLAY_ASK, { reply });
  };
  try {
    await requester.flush();
    const answered = (async () => {
      for await (const answer of answers) {
        if (answer.headers?.code !== 503) return answer.string();
      }
      return undefined;
    })();
    throwIfClosed(requester, what);
    ask();
    const askAgain = setInterval(ask, ASK_AGAIN_MS);
    let answer: string | undefined;
    try {
      answer = await settled(what, answered);
    } finally {
      clearInterval(askAgain);
    }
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
  const answer = await askUntilAnswered(requester, sessionID, own());
  expect(JSON.parse(answer)).toMatchObject({ v: 1, session_id: sessionID });

  const before = `${createInbox()}.1`;
  const arrived: string[] = [];
  const answers = requester.subscribe(before, {
    callback: (_error, message) => {
      arrived.push(message.string());
    },
  });
  await requester.flush();
  const refused = (log: string) =>
    log
      .split("\n")
      .some((line) => line.includes("Publish Violation") && line.includes(`"${before}"`));
  const what = `the server's log of a refused publish to ${before}`;
  try {
    await until(what, async () => {
      throwIfClosed(requester, what);
      if (arrived.length > 0) {
        throw new Error(
          `a replay asked on ${before} was answered there: ${JSON.stringify(arrived)}`
        );
      }
      requester.publish(agentStreamControlSubject(sessionID), REPLAY_ASK, { reply: before });
      return refused(await server.log(performance.now() + timeLeft()));
    });
    await requester.flush();
    expect(arrived).toEqual([]);
  } finally {
    answers.unsubscribe();
  }

  const again = await askUntilAnswered(requester, sessionID, own());
  expect(JSON.parse(again)).toMatchObject({ session_id: sessionID });
}
