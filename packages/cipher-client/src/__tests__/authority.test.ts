import { afterAll, expect, test } from "bun:test";
import {
  roleSendSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { newDpopKey } from "../dpop";
import { BrokerTokenClient } from "../token-client";

interface SignInAnswer {
  readonly name: string;
  readonly answer: string;
  readonly decoded?: TokenAnswer;
  readonly sid?: string;
  readonly ctx?: string;
}

const { sign_in_answers: vectors } = (await Bun.file(
  new URL("../../../contracts/fixtures/envoy-native/token-answer.json", import.meta.url)
).json()) as { readonly sign_in_answers: readonly SignInAnswer[] };

const sound = vectors.filter((vector) => vector.ctx !== undefined);
const unsound = vectors.filter(
  (vector) => vector.ctx === undefined && vector.answer.startsWith("{")
);

const servers: { stop: (closeActive: boolean) => void }[] = [];
afterAll(() => {
  for (const server of servers) server.stop(true);
});

async function clientOf(answers: readonly string[], now?: () => number) {
  let trades = 0;
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () =>
      new Response(answers[trades++], { headers: { "Content-Type": "application/json" } }),
  });
  servers.push(server);
  return new BrokerTokenClient({
    brokerUrl: `http://127.0.0.1:${server.port}`,
    key: await newDpopKey(),
    subject: {
      read: async () => ({ token: "a.pod.token", tokenType: "urn:example:pod" }),
      describe: () => "a pod's token",
    },
    now,
    log: () => {},
  });
}

test("a session builds its send subject from its sign-in's answer alone", async () => {
  expect(sound.filter(({ answer }) => answer.includes("\\u0026"))).not.toBeEmpty();
  for (const { name, answer, decoded, sid, ctx } of sound) {
    const client = await clientOf([answer]);
    const { authority } = await client.token();
    client.close();
    expect(authority, name).toEqual(decoded as TokenAnswer);
    expect(
      roleSendSubject(
        "session",
        sid as string,
        tokenAnswerContextId(authority as TokenAnswer, sid as string)
      ),
      name
    ).toBe(`envoy.roles.v1.send.session.${sid}.${ctx}`);
  }
});

test("an answer without a sound authority still gives its token", async () => {
  expect(unsound.map(({ name }) => name)).toContain("no authority");
  for (const { name, answer } of unsound) {
    const client = await clientOf([answer]);
    const { accessToken, authority } = await client.token();
    client.close();
    expect({ accessToken, authority }, name).toEqual({ accessToken: "token-a", authority: null });
  }
});

test("a renewed token brings its own authority, and the earlier one keeps its own", async () => {
  const [first, second] = sound as [SignInAnswer, SignInAnswer];
  let now = Date.now();
  const client = await clientOf([first.answer, second.answer], () => now);
  const before = await client.token();
  now = before.expiresAt.getTime();
  const after = await client.token();
  client.close();
  expect([before.authority, after.authority]).toEqual([
    first.decoded as TokenAnswer,
    second.decoded as TokenAnswer,
  ]);
});
