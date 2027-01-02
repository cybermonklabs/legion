import { expect, test } from "bun:test";
import { A, bench } from "../../test/native/session-mail/bench";

const long = (name: string, length: number) => `notifications.dispatch.${name}`.padEnd(length, "x");

test.each([
  ["session-2", true],
  ["ACME.session-2", true],
  ["_.session-2", true],
  ["*.session-2", true],
  ["*", false],
  [">", false],
  ["*.*", false],
  ["*.>", false],
  ["ACME.*", false],
  ["ACME.>", false],
  ["*.session-2.>", false],
  ["*.session-2.*", false],
  ["*.*.session-2", false],
  ["ACME.session-2.>", false],
])(
  "only an exact name is the one of another session, and no other is taken: notifications.agent.%s",
  async (name, isName) => {
    const { program } = bench();
    await program.list();
    const topic = `notifications.agent.${name}`;
    const { list, refused } = await program.stored({ whole: true, add: [topic] });
    const reason = isName ? "name_of_another_session" : "private_lane";
    expect(refused).toEqual([{ topic, reason }]);
    expect(list.topics).toEqual([]);
  }
);

test("the topics that wait count towards the 64,000 bytes, and one without room to wait is refused", async () => {
  const { service, program } = bench();
  const [waits, second] = [long("w", 32_000), long("v", 32_000)];
  for (const topic of [waits, second]) service.topic(topic, { later: 30_000 });
  await program.list();
  const answer = await program.stored({ whole: true, add: [A, waits, second] });
  expect(answer).toMatchObject({
    later: { topics: [waits], retry_after_ms: 30_000 },
    refused: [{ topic: second, reason: "list_full" }],
  });
  const free = 64_000 - JSON.stringify([A, waits, ""]).length;
  const change = { start: false, base: answer.list };
  expect(await program.list({ ...change, add: [long("n", free + 1)] })).toEqual({
    code: "list_too_large",
  });
  const { list } = await program.stored({ ...change, add: [long("n", free)] });
  service.topic(waits);
  const taken = await program.stored({ start: false, base: list, add: [waits] });
  expect(taken.list.topics).toEqual([A, long("n", free), waits]);
});
