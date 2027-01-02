import { expect, test } from "bun:test";

import { sendTakes } from "./send-takes";

const SESSION = "s1";
const LOGIN = "sami";

test("a take outlives a reload as the session row's `at` and row id, and nothing else", () => {
  const tie = `${"a".repeat(42)}A`;
  sendTakes(SESSION, LOGIN).remember(
    new Map([["m1", { at: 1_000, historyTie: tie, id: "u1" }]]),
    new Map()
  );

  expect(sendTakes(SESSION, LOGIN).positions).toEqual(new Map([["m1", { at: 1_000, id: "u1" }]]));
  expect(window.sessionStorage.getItem(`dispatch.agents.takes:${LOGIN}:${SESSION}`)).not.toContain(
    tie
  );
});

test("a take goes, also after a reload, once the message stands as unread", () => {
  const take = { at: 1_000, id: "u1" };
  sendTakes(SESSION, LOGIN).remember(new Map([["m1", take]]), new Map());
  sendTakes(SESSION, LOGIN).remember(new Map([["m1", take]]), new Map([["m1", "dropped"]]));

  expect(sendTakes(SESSION, LOGIN).positions.size).toBe(0);
});

test("a take kept in an earlier build's shape is not read", () => {
  const earlier = {
    login: LOGIN,
    sessionId: SESSION,
    takes: [{ messageId: "m1", position: { at: 1_000, id: "u1", order: 3, sequence: 7 } }],
    version: 1,
  };
  window.sessionStorage.setItem(
    `dispatch.agents.takes:${LOGIN}:${SESSION}`,
    JSON.stringify(earlier)
  );

  expect(sendTakes(SESSION, LOGIN).positions.size).toBe(0);
});
