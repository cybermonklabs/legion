import { expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import { brokerCredential } from "../broker-credential";
import { createEnvoyClient, EnvoyApiError } from "../transport";
import { brokerStandIns } from "./broker-stand-ins";

const { podEnvironment, stubBroker } = brokerStandIns("transport-older-inactive-");

const LISTENER = "http://listener.test";
const SESSION = "ses_sender";

function inactiveToken(): Response {
  return Response.json(
    {
      code: "BROKER_TOKEN_NOT_ACTIVE",
      error: "the secrets broker does not hold this access token as live",
    },
    { status: 401 }
  );
}

function stored(): Response {
  return Response.json({
    event_id: "evt-stored",
    source: "agent",
    source_event_id: `agent.${SESSION}.evt-stored`,
    source_session: SESSION,
    topic: "notifications.role.architect",
    dedupe_key: "publish.evt-stored",
    issued_at: 1,
    payload_summary: "hello",
    trace_id: "trace-stored",
    holder: "ses_architect",
  });
}

const INACTIVE_REFUSAL = {
  status: 401,
  code: "BROKER_TOKEN_NOT_ACTIVE",
  bodyReadFailed: false,
  tokenInvalidated: true,
};

function refusalOf(thrown: unknown) {
  if (!(thrown instanceof EnvoyApiError)) throw thrown;
  return {
    status: thrown.details.status,
    code: thrown.code,
    bodyReadFailed: thrown.bodyReadFailed,
    tokenInvalidated: thrown.tokenInvalidated,
  };
}

test("an inactive-token answer to a request made with an older token keeps the newer token its session traded since, and the next request presents it", async () => {
  const broker = stubBroker(600);
  const credential = brokerCredential(podEnvironment(broker.url, LISTENER), SESSION);
  const presented: string[] = [];
  const olderSent = Promise.withResolvers<void>();
  const olderAnswer = Promise.withResolvers<Response>();
  const client = createEnvoyClient({
    baseUrl: LISTENER,
    credential,
    fetch: async (_input, init) => {
      presented.push(new Headers(init?.headers).get("Authorization") ?? "");
      if (presented.length === 1) {
        olderSent.resolve();
        return olderAnswer.promise;
      }
      if (presented.length === 2) return inactiveToken();
      return stored();
    },
  });
  const publish = () =>
    client.publish({
      sourceSessionID: SESSION,
      topic: "notifications.role.architect",
      message: "hello",
    });

  const older = publish().catch((thrown: unknown) => thrown);
  await settled("the request made with the first token to reach the listener", olderSent.promise);
  expect(refusalOf(await publish().catch((thrown: unknown) => thrown))).toEqual(INACTIVE_REFUSAL);
  await publish();
  expect(broker.trades.map((trade) => trade.form.get("session"))).toEqual([SESSION, SESSION]);
  const [first, newer] = broker.trades.map((trade) => `DPoP ${trade.token}`);
  expect(newer).not.toBe(first);

  olderAnswer.resolve(inactiveToken());
  expect(refusalOf(await settled("the older request's refusal", older))).toEqual(INACTIVE_REFUSAL);

  await publish();
  expect(presented).toEqual([first, first, newer, newer]);
  expect(broker.trades).toHaveLength(2);
});
