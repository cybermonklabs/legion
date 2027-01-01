import { expect, test } from "bun:test";
import {
  decodeSessionListRequest,
  type SessionListRequest,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { Program } from "../../test/native/session-mail/bench";

const lists = (bench: Bench) =>
  bench.calls("list").map(({ request }) => ({
    context: request.subject.split(".").at(-1),
    request: decodeSessionListRequest(request.body),
  }));

const withoutId = ({ request_id, ...rest }: SessionListRequest) => rest;

const contextOf = (...projects: readonly string[]) =>
  tokenAnswerContextId(rightsTo(...projects), SESSION);

test("FO15: a first list without an answer goes again whole on the next connection, with its presence", async () => {
  const bench = new Bench();
  bench.service.plan("list", { answer: "lost" });
  bench.start();
  await bench.run(100);
  bench.break();
  bench.comeBack();
  await bench.run(100);
  const [first, second] = lists(bench);
  expect(first?.request).toMatchObject({
    start: true,
    new_session: true,
    presence: { session_id: SESSION, client_instance_id: "p1" },
  });
  expect(second && withoutId(second.request)).toEqual(first && withoutId(first.request));
  expect(bench.ready()).toBe(true);
  bench.mail.crash();
});

test("FO15: a first list whose rights changed before its answer goes again under the new ones, with the present presence", async () => {
  const bench = new Bench();
  bench.service.plan("list", { answer: "lost" });
  bench.start();
  await bench.run(100);
  bench.presence = { title: "another title" };
  bench.break();
  bench.rights(["ACME", "OPS"]);
  await bench.run(100);
  const [first, second] = lists(bench);
  expect(first).toMatchObject({ context: contextOf("ACME"), request: { start: true } });
  expect(second).toMatchObject({
    context: contextOf("ACME", "OPS"),
    request: { start: true, new_session: true, presence: { title: "another title" } },
  });
  expect(bench.ready()).toBe(true);
  bench.mail.crash();
});

test("FO25: a program that starts again after it took a list of other rights signs in as at every start", async () => {
  const bench = new Bench();
  bench.start();
  await bench.run(100);
  const { log_id, list_seq, write } = bench.service.list(SESSION) ?? {};
  if (log_id === undefined || list_seq === undefined || write === undefined)
    throw new Error("no list stands");
  const other = new Program(bench.service, bench.clock, "p1", rightsTo("ACME", "OPS"));
  await other.stored({ start: false, base: { log_id, list_seq, write } });
  bench.refresh = () => new Promise(() => {});
  await bench.run(100_000);
  bench.mail.crash();
  const savedList = bench.news.flatMap(({ list }) => (list === undefined ? [] : [list])).at(-1);
  if (savedList === undefined) throw new Error("no list was saved");
  expect(savedList.at.listSeq).toBe(list_seq + 1n);
  let tokens = 0;
  bench.refresh = async () => {
    tokens += 1;
    return true;
  };
  bench.saved = { isNew: false, savedList };
  const from = lists(bench).length;
  bench.start();
  await bench.run(100);
  expect(lists(bench)[from]).toMatchObject({
    context: contextOf("ACME"),
    request: { start: true, new_session: false, base: { list_seq: list_seq + 1n } },
  });
  expect(tokens).toBe(0);
  bench.mail.crash();
});
