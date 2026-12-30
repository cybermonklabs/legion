import { expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import { routeAnswer } from "../../test/route-answers";
import { brokerCredential } from "../broker-credential";
import { DispatchClient, DispatchWriteUnsettledError } from "../dispatch-http";
import { brokerStandIns } from "./broker-stand-ins";

const { podEnvironment, servers, stubBroker } = brokerStandIns("dispatch-dead-token");

const DEAD = {
  code: "BROKER_TOKEN_NOT_ACTIVE",
  error: "the secrets broker does not hold this access token as live",
};

function deadFirst(moveTo: () => void, answer: (key: string) => Response) {
  const presented: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      const token = (request.headers.get("Authorization") ?? "").replace(/^DPoP /, "");
      presented.push(token);
      if (presented.length === 1) {
        moveTo();
        return Response.json(DEAD, { status: 401 });
      }
      if (token === presented[0]) return Response.json(DEAD, { status: 401 });
      return answer(request.headers.get("Idempotency-Key") ?? "");
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, presented };
}

test.each([
  [
    "a read",
    (client: DispatchClient) => client.whoami(),
    () => Response.json({ login: "ses-one", kind: "session" }),
  ],
  [
    "a write",
    (client: DispatchClient) =>
      client.comment("DSP-1", { body: "Shipped.", actor: { kind: "session", id: "ses-one" } }),
    (key: string) =>
      Response.json(routeAnswer("POST /api/v1/issues/{key}/comments", { id: "c-1" }), {
        status: 201,
        headers: key === "" ? {} : { "Idempotency-Key": key },
      }),
  ],
] as const)(
  "%s whose token is dead while the host moves to a warm session drops the dead token alone",
  async (kind, call, answer) => {
    const broker = stubBroker(900);
    let session = "ses-two";
    const dispatch = deadFirst(() => {
      session = "ses-two";
    }, answer);
    const credential = brokerCredential(podEnvironment(broker.url, dispatch.url), () => session);
    const url = `${dispatch.url}/api/v1/whoami`;
    const warm = (await credential.headers("GET", url)).Authorization;
    session = "ses-one";

    const client = new DispatchClient(dispatch.url, credential, fetch);
    if (kind === "a read") {
      await settled<unknown>("the read whose first token is dead", call(client));
      expect(dispatch.presented).toEqual([broker.trades[1]?.token, broker.trades[0]?.token]);
    } else {
      const error = await settled<unknown>(
        "the write whose first token is dead",
        call(client).catch((caught: unknown) => caught)
      );
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ status: 401, code: "BROKER_TOKEN_NOT_ACTIVE", attempts: 1 });
      expect(dispatch.presented).toEqual([broker.trades[1]?.token]);
    }

    expect(broker.trades.map((trade) => trade.form.get("session"))).toEqual(["ses-two", "ses-one"]);
    expect((await credential.headers("GET", url)).Authorization).toBe(warm);
    expect(broker.trades).toHaveLength(2);
    session = "ses-one";
    expect((await credential.headers("GET", url)).Authorization).toBe(
      `DPoP ${broker.trades[2]?.token}`
    );
    expect(broker.trades.map((trade) => trade.form.get("session"))).toEqual([
      "ses-two",
      "ses-one",
      "ses-one",
    ]);
  }
);
