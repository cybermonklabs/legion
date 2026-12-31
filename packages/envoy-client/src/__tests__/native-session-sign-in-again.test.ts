import { expect, test } from "bun:test";
import {
  decodeSessionListRequest,
  decodeSessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { Program, rightsTo } from "../../test/native/session-mail/bench";

const TOPIC = "notifications.dispatch.ACME-2.>";
const FOLLOW = { id: "x", topic: TOPIC, kind: "follow" } as const;
const MINUTE = 60_000;

/** The session runs with its list stored, and each new token waits until the test answers it. */
async function running() {
  const bench = new Bench();
  const mail = bench.session();
  await bench.run(100);
  const tokens: ((hasSameRights: boolean) => void)[] = [];
  bench.refresh = () => new Promise((resolve) => tokens.push(resolve));
  const others = new Set<string>();
  /** A connection of this program with other rights writes a list over the newest one. */
  const elsewhere = async (...projects: readonly string[]) => {
    const other = new Program(bench.service, bench.clock, "p1", rightsTo(...projects));
    others.add(other.connection);
    const list = bench.service.list(SESSION);
    if (list === undefined) throw new Error("no list stands");
    const { log_id, list_seq, write } = list;
    await other.stored({ start: false, base: { log_id, list_seq, write } });
  };
  const lists = (from: number) =>
    bench
      .calls("list")
      .filter(({ at, connection }) => at >= from && !others.has(connection))
      .map(({ at, request }) => ({ at, request: decodeSessionListRequest(request.body) }));
  return { bench, mail, tokens, elsewhere, lists };
}

const stated = { start: false, whole: false, add: [], remove: [] };

test("a list under other rights: the agent's change waits for the new token, and mail, reads and receipts go on", async () => {
  const { bench, mail, tokens, elsewhere, lists } = await running();
  await elsewhere("ACME", "OPS");
  const from = bench.clock.now();
  mail.change([FOLLOW]);
  await bench.run(100);
  expect(tokens).toHaveLength(1);
  expect(lists(from)).toHaveLength(1);
  bench.break();
  for (const id of [1, 2]) bench.store(id);
  bench.comeBack();
  await bench.run(5 * MINUTE);
  expect(bench.seen).toEqual(["m1", "m2"]);
  const receipt = bench.calls("receipt").at(-1)?.request.body ?? "";
  expect(decodeSessionReceiptRequest(receipt).places.get(SESSION)?.seq).toBe(2n);
  expect(lists(from)).toHaveLength(1);
  const signedInAt = bench.clock.now();
  tokens[0]?.(true);
  await bench.run(MINUTE);
  expect(tokens).toHaveLength(1);
  expect(lists(signedInAt).map(({ request }) => request)).toMatchObject([
    stated,
    { ...stated, add: [TOPIC] },
  ]);
  expect(bench.service.list(SESSION)?.topics).toEqual([TOPIC]);
  expect(bench.service.place(SESSION).seq).toBe(2n);
  await mail.close(0);
});

test("a list that states nothing but our rights goes ten minutes after the last one, and is not dropped", async () => {
  const { bench, mail, tokens, elsewhere, lists } = await running();
  await elsewhere("ACME", "OPS");
  await bench.run(2 * MINUTE);
  tokens[0]?.(true);
  await bench.run(100);
  const last = lists(0).at(-1);
  if (last === undefined) throw new Error("no list of ours went out");
  expect(last.request).toMatchObject(stated);
  await elsewhere("ACME", "OPS");
  await bench.run(last.at + 10 * MINUTE - 100 - bench.clock.now());
  expect(lists(last.at + 1)).toHaveLength(1);
  expect(tokens).toHaveLength(1);
  await bench.run(200);
  expect(tokens).toHaveLength(2);
  tokens[1]?.(true);
  await bench.run(100);
  expect(lists(last.at + 1).map(({ request }) => request)).toMatchObject([stated, stated]);
  await mail.close(0);
});

test("a change that comes while such a list waits asks for a new token at once, and goes after the rights", async () => {
  const { bench, mail, tokens, elsewhere, lists } = await running();
  await elsewhere("ACME", "OPS");
  await bench.run(2 * MINUTE);
  tokens[0]?.(true);
  await bench.run(100);
  await elsewhere("ACME", "OPS");
  await bench.run(2 * MINUTE);
  expect(tokens).toHaveLength(1);
  const from = bench.clock.now();
  mail.change([FOLLOW]);
  await bench.run(100);
  expect(tokens).toHaveLength(2);
  expect(lists(from)).toEqual([]);
  tokens[1]?.(true);
  await bench.run(100);
  expect(lists(from).map(({ request }) => request)).toMatchObject([
    stated,
    { ...stated, add: [TOPIC] },
  ]);
  await mail.close(0);
});

test("a project that a list under other rights left out is saved with that list, and as back with ours", async () => {
  const { bench, mail, tokens, elsewhere, lists } = await running();
  await elsewhere("OPS");
  const from = bench.news.length;
  await bench.run(2 * MINUTE);
  const [left, ...rest] = bench.news.slice(from);
  expect(rest).toEqual([]);
  expect(left).toMatchObject({ list: { at: { listSeq: 2n } } });
  const losses = [{ project: "ACME", since: bench.startedAt }];
  expect(JSON.parse(left?.projectRecord ?? "")).toEqual({ losses });
  expect(left?.notices).toBeUndefined();
  tokens[0]?.(true);
  await bench.run(100);
  expect(bench.news.slice(from + 1)).toMatchObject([
    {
      list: { at: { listSeq: 3n } },
      notices: [{ kind: "project-back", project: "ACME", since: bench.startedAt }],
    },
  ]);
  const [back] = bench.news.at(-1)?.notices ?? [];
  const until = back?.kind === "project-back" ? back.until : 0;
  const sentAt = lists(0).at(-1)?.at ?? 0;
  expect(until).toBeGreaterThanOrEqual(sentAt);
  expect(until - sentAt).toBeLessThanOrEqual(20);
  await mail.close(0);
});
