import { expect, test } from "bun:test";
import { brokerCredential } from "../broker-credential";
import { DispatchClient, DispatchWriteUnsettledError } from "../dispatch-http";
import { brokerStandIns } from "./broker-stand-ins";

const { podEnvironment, servers, stubBroker } = brokerStandIns("dispatch-write-identity");

test("a write whose session switches after an attempt that may have landed ends unsettled and presents no other session's token", async () => {
  let session = "implementer-g1";
  const asked: { readonly authorization: string; readonly key: string }[] = [];
  const dispatch = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      const key = request.headers.get("Idempotency-Key") ?? "";
      asked.push({ authorization: request.headers.get("Authorization") ?? "", key });
      if (asked.length === 1) {
        session = "implementer-g2";
        return Response.json(
          { code: "UNAVAILABLE", error: "the database is restarting" },
          { status: 503, headers: { "Idempotency-Key": key } }
        );
      }
      return Response.json(
        { comment: { id: "c-1" } },
        { status: 201, headers: { "Idempotency-Key": key } }
      );
    },
  });
  servers.push(dispatch);
  const broker = stubBroker(3_600);
  const dispatchUrl = `http://127.0.0.1:${dispatch.port}`;
  const credential = brokerCredential(podEnvironment(broker.url, dispatchUrl), () => session);
  const client = new DispatchClient(dispatchUrl, credential, fetch, {
    writeRetry: {
      pausesMs: [10, 10],
      withinMs: 5_000,
      queueFullWithinMs: 5_000,
      silenceMs: 5_000,
      largeUploadSilenceMs: 5_000,
      inFlightPauseMs: 10,
      inFlightWithinMs: 5_000,
      runPauseMs: 10,
      runWithinMs: 0,
    },
  });

  const error = await client
    .comment("DSP-1", { body: "Shipped.", actor: { kind: "session", id: "session-1" } })
    .then(
      () => undefined,
      (caught: unknown) => caught
    );

  expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
  expect((error as DispatchWriteUnsettledError).key).toBe(asked[0]?.key as string);
  expect(asked).toHaveLength(1);
  expect(broker.trades).toHaveLength(2);
});
