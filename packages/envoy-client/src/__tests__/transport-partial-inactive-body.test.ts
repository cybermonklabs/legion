import { expect, test } from "bun:test";
import { brokerCredential } from "../broker-credential";
import { createEnvoyClient, EnvoyApiError } from "../transport";
import { brokerStandIns } from "./broker-stand-ins";

const { podEnvironment, stubBroker } = brokerStandIns("transport-partial-inactive-");

const LISTENER = "http://listener.test";
const SESSION = "ses_sender";

function inactiveCodeThenBroken(): Response {
  const head = new TextEncoder().encode(
    '{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"the secrets broker does not hold this access token as live"}'
  );
  let sent = false;
  return new Response(
    new ReadableStream({
      pull(controller) {
        if (!sent) {
          sent = true;
          controller.enqueue(head);
          return;
        }
        controller.error(new TypeError("body lost"));
      },
    }),
    { status: 401, headers: { "Content-Type": "application/json" } }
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

test("a 401 whose body names the inactive-token code and then breaks invalidates no token, and the next request presents the same one with no new trade", async () => {
  const broker = stubBroker(600);
  const credential = brokerCredential(podEnvironment(broker.url, LISTENER), SESSION);
  const presented: string[] = [];
  const client = createEnvoyClient({
    baseUrl: LISTENER,
    credential,
    fetch: async (_input, init) => {
      presented.push(new Headers(init?.headers).get("Authorization") ?? "");
      return presented.length === 1 ? inactiveCodeThenBroken() : stored();
    },
  });
  const publish = () =>
    client.publish({
      sourceSessionID: SESSION,
      topic: "notifications.role.architect",
      message: "hello",
    });

  const refused: unknown = await publish().catch((thrown: unknown) => thrown);
  if (!(refused instanceof EnvoyApiError)) throw refused;
  expect({
    status: refused.details.status,
    bodyReadFailed: refused.bodyReadFailed,
    tokenInvalidated: refused.tokenInvalidated,
  }).toEqual({ status: 401, bodyReadFailed: true, tokenInvalidated: false });

  await publish();
  const [traded] = broker.trades.map((trade) => `DPoP ${trade.token}`);
  expect(presented).toEqual([traded, traded]);
  expect(broker.trades).toHaveLength(1);
});
