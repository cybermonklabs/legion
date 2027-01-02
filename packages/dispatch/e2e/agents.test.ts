import { expect, test } from "bun:test";

import { listAgentsOnceEnvoyAnswers } from "./agents";

const unavailable = () =>
  Response.json({ code: "ENVOY_UNAVAILABLE", error: "no answer" }, { status: 503 });

function dispatchAnswering(answer: (asked: number) => Response) {
  let asked = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => {
      asked++;
      return answer(asked);
    },
  });
  return {
    asked: () => asked,
    list: () =>
      listAgentsOnceEnvoyAnswers({ as: "agent", baseUrl: server.url.origin }).finally(() =>
        server.stop(true)
      ),
  };
}

test("the agents are listed once the listener answers", async () => {
  const dispatch = dispatchAnswering((asked) => (asked < 3 ? unavailable() : Response.json([])));
  expect(await dispatch.list()).toEqual([]);
  expect(dispatch.asked()).toBe(3);
});

test("a listener that stays silent is refused", async () => {
  const dispatch = dispatchAnswering(unavailable);
  await expect(dispatch.list()).rejects.toThrow("ENVOY_UNAVAILABLE");
  expect(dispatch.asked()).toBe(5);
});

test("another refusal is not asked again", async () => {
  const dispatch = dispatchAnswering(() =>
    Response.json({ code: "UNAUTHORIZED", error: "no" }, { status: 401 })
  );
  await expect(dispatch.list()).rejects.toThrow("UNAUTHORIZED");
  expect(dispatch.asked()).toBe(1);
});
