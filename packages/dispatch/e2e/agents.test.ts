import { expect, test } from "bun:test";

import { listAgentsOnceEnvoyAnswers } from "./agents";

const dispatchKeepsARefusalMs = 5_000;

const refusal = (code: string, status: number) =>
  Response.json({ code, error: "no answer" }, { status });

function dispatchWhoseListener(answers: (asked: number) => boolean) {
  let now = 0;
  let refusedUntil = 0;
  let listenerAsked = 0;
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => {
      requests++;
      if (now < refusedUntil) return refusal("ENVOY_UNAVAILABLE", 503);
      listenerAsked++;
      if (answers(listenerAsked)) return Response.json([]);
      refusedUntil = now + dispatchKeepsARefusalMs;
      return refusal("ENVOY_UNAVAILABLE", 503);
    },
  });
  return {
    asked: () => ({ listenerAsked, requests }),
    list: () =>
      listAgentsOnceEnvoyAnswers({ as: "agent", baseUrl: server.url.origin }, async (ms) => {
        now += ms;
      }).finally(() => server.stop(true)),
  };
}

test("the listener is asked again once Dispatch has let go of its refusal", async () => {
  const dispatch = dispatchWhoseListener((asked) => asked > 1);
  expect(await dispatch.list()).toEqual([]);
  expect(dispatch.asked()).toEqual({ listenerAsked: 2, requests: 2 });
});

test("a listener that stays silent is refused", async () => {
  const dispatch = dispatchWhoseListener(() => false);
  await expect(dispatch.list()).rejects.toThrow("ENVOY_UNAVAILABLE");
  expect(dispatch.asked()).toEqual({ listenerAsked: 3, requests: 3 });
});

test("another refusal is not asked again", async () => {
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => {
      requests++;
      return refusal("UNAUTHORIZED", 401);
    },
  });
  const listed = listAgentsOnceEnvoyAnswers({ as: "agent", baseUrl: server.url.origin });
  await expect(listed.finally(() => server.stop(true))).rejects.toThrow("UNAUTHORIZED");
  expect(requests).toBe(1);
});
