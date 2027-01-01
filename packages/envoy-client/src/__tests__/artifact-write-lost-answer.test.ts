import { expect, test } from "bun:test";
import { bearerCredential } from "../bearer";
import { DISPATCH_WRITE_RETRY, DispatchClient } from "../dispatch-http";

const server = "http://dispatch.test";
const credential = bearerCredential("fixture-token");
const id = "45679a5e-8008-4fd4-b47a-3c4068255d29";
const actor = { kind: "session", id: "session-1" } as const;

function fetchStub(send: (...args: Parameters<typeof fetch>) => Promise<Response>): typeof fetch {
  return Object.assign(send, { preconnect: fetch.preconnect });
}

async function attemptsOf(sent: readonly Request[]) {
  return Promise.all(
    sent.map(async (request) => ({
      route: `${request.method} ${new URL(request.url).pathname}`,
      key: request.headers.get("Idempotency-Key"),
      body: await request.json(),
    }))
  );
}

test("DELETE with a lost answer replays the same keyed request", async () => {
  const sent: Request[] = [];
  const client = new DispatchClient(
    server,
    credential,
    fetchStub(async (input, init) => {
      sent.push(new Request(input, init));
      if (sent.length === 1) throw new TypeError("the connection closed before the answer");
      const originalKey = sent[0]?.headers.get("Idempotency-Key");
      return new Response(null, {
        status: 204,
        headers: { "Idempotency-Key": originalKey ?? "", "Idempotency-Replayed": "?1" },
      });
    }),
    { writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {} } }
  );

  const outcome = await client.deleteArtifact(id, actor).catch((error: unknown) => error);
  const attempts = await attemptsOf(sent);
  expect(attempts).toHaveLength(2);
  const key = attempts[0]?.key;
  expect(key).toMatch(/^[0-9a-f-]{36}$/u);
  expect(attempts).toEqual([
    { route: `DELETE /api/v2/artifacts/${id}`, key, body: { actor } },
    { route: `DELETE /api/v2/artifacts/${id}`, key, body: { actor } },
  ]);
  expect(outcome).not.toBeInstanceOf(Error);
});

test("restore with a lost answer replays the same keyed request", async () => {
  const sent: Request[] = [];
  const restored = { id, slug: "design-md", name: "Design.md" };
  const client = new DispatchClient(
    server,
    credential,
    fetchStub(async (input, init) => {
      const request = new Request(input, init);
      sent.push(request);
      if (sent.length === 1) throw new TypeError("the connection closed before the answer");
      const originalKey = sent[0]?.headers.get("Idempotency-Key");
      return Response.json(restored, {
        status: 201,
        headers: { "Idempotency-Key": originalKey ?? "", "Idempotency-Replayed": "?1" },
      });
    }),
    { writeRetry: { ...DISPATCH_WRITE_RETRY, pause: async () => {} } }
  );

  const outcome = await client.restoreArtifact(id, actor).catch((error: unknown) => error);
  const attempts = await attemptsOf(sent);
  expect(attempts).toHaveLength(2);
  const key = attempts[0]?.key;
  expect(key).toMatch(/^[0-9a-f-]{36}$/u);
  expect(attempts).toEqual([
    { route: `POST /api/v2/artifacts/${id}/restores`, key, body: { actor } },
    { route: `POST /api/v2/artifacts/${id}/restores`, key, body: { actor } },
  ]);
  expect(outcome).toMatchObject(restored);
});
