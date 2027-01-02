import { describe, expect, test } from "bun:test";
import { delivered } from "../../test/delivered";
import {
  createEnvoyClient,
  EnvoyApiError,
  type EnvoyClient,
  EnvoyStoppingError,
} from "../transport";

const SESSION = "ses_stopping";

const ENVELOPE = {
  event_id: "event-stop",
  source: "agent",
  source_session: SESSION,
  source_event_id: "agent.event-stop",
  topic: "notifications.agent.ses_peer",
  dedupe_key: "agent.ses_peer.event-stop",
  issued_at: 1,
  payload_summary: "hello",
  trace_id: "trace-stop",
};

const callOf = (input: string | URL | Request, init?: RequestInit): string =>
  `${init?.method ?? "GET"} ${new URL(input.toString()).pathname}`;

function listener() {
  const fetched: string[] = [];
  const fetch = async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
    const call = callOf(input, init);
    fetched.push(call);
    if (call === `GET /v1/registry/${SESSION}`) {
      return Response.json({
        session_id: SESSION,
        machine_id: "host-a",
        dir: "/work",
        topics: ["notifications.role.reviewer"],
      });
    }
    if (call === "GET /v1/roles/reviewer") {
      return Response.json({ role: "reviewer", holder: SESSION, last_seen: 1 });
    }
    if (call === "POST /v1/messages/send") {
      return Response.json({ ...ENVELOPE, recipient: "ses_peer" });
    }
    if (call === "POST /v1/messages/publish") return Response.json(ENVELOPE);
    throw new Error(`the listener has no ${call}`);
  };
  return { fetched, fetch };
}

function stoppedClient(): { readonly client: EnvoyClient; readonly fetched: string[] } {
  const { fetched, fetch } = listener();
  return {
    client: createEnvoyClient({ baseUrl: "http://listener", fetch, stopping: () => true }),
    fetched,
  };
}

async function refusal(call: Promise<unknown>): Promise<unknown> {
  return call.then(
    () => {
      throw new Error("the call was sent and answered once the stop had begun");
    },
    (error: unknown) => error
  );
}

describe("the stop gate", () => {
  test("once the stop has begun, a role get and an interest read each refuse before any fetch, naming the stop", async () => {
    const { client, fetched } = stoppedClient();

    const refused = [
      await refusal(client.getRole("reviewer")),
      await refusal(client.getInterest(SESSION)),
    ];

    expect(fetched).toEqual([]);
    for (const error of refused) expect(error).toBeInstanceOf(EnvoyStoppingError);
    expect(refused.map((error) => (error as EnvoyStoppingError).call)).toEqual([
      "getRole",
      "getInterest",
    ]);
    expect((refused[1] as Error).message).toBe(
      `this session is stopping, so it sends the listener nothing: GET http://listener/v1/registry/${SESSION} was not sent`
    );
  });

  test("once the stop has begun, a send and a publish are sent", async () => {
    const { client, fetched } = stoppedClient();

    const sent = await client.send({
      sourceSessionID: SESSION,
      targetSessionID: "ses_peer",
      message: "hello",
    });
    const published = await client.publish({
      sourceSessionID: SESSION,
      topic: "notifications.agent.ses_peer",
      message: "hello",
    });

    expect(fetched).toEqual(["POST /v1/messages/send", "POST /v1/messages/publish"]);
    expect(delivered(sent).envelope.event_id).toBe(ENVELOPE.event_id);
    expect(delivered(published).envelope.event_id).toBe(ENVELOPE.event_id);
  });

  // If this test fails because it is brittle, delete it.
  test("a call whose first attempt got a 5xx or no answer, and whose retry the gate refuses, rejects with that attempt's own error; one whose first attempt the gate refuses rejects with EnvoyStoppingError", async () => {
    let stopping = false;
    const fetched: string[] = [];
    const answering = (answer: () => Response) =>
      createEnvoyClient({
        baseUrl: "http://listener",
        fetch: async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
          fetched.push(callOf(input, init));
          stopping = true;
          return answer();
        },
        stopping: () => stopping,
      });

    const busy = answering(() => Response.json({ error: "the listener failed" }, { status: 503 }));
    const afterBusy = await refusal(busy.getInterest(SESSION));
    expect(afterBusy).toBeInstanceOf(EnvoyApiError);
    expect((afterBusy as EnvoyApiError).details.status).toBe(503);
    expect(fetched).toEqual([`GET /v1/registry/${SESSION}`]);

    stopping = false;
    fetched.splice(0);
    const silent = answering(() => {
      throw new Error("the connection reset before an answer");
    });
    const afterSilence = await refusal(silent.getRole("reviewer"));
    expect(afterSilence).not.toBeInstanceOf(EnvoyStoppingError);
    expect((afterSilence as Error).message).toStartWith(
      "GET http://listener/v1/roles/reviewer got no answer"
    );
    expect(fetched).toEqual(["GET /v1/roles/reviewer"]);

    fetched.splice(0);
    expect(await refusal(busy.getInterest(SESSION))).toBeInstanceOf(EnvoyStoppingError);
    expect(fetched).toEqual([]);
  });

  test("control: with no stop reading, every call is sent", async () => {
    const { fetched, fetch } = listener();
    const client = createEnvoyClient({ baseUrl: "http://listener", fetch });

    await client.getRole("reviewer");
    await client.getInterest(SESSION);

    expect(fetched).toEqual(["GET /v1/roles/reviewer", `GET /v1/registry/${SESSION}`]);
  });
});
