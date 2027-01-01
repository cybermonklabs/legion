import { expect, test } from "bun:test";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { NatsListHeldError } from "../nats-connection";

const MINUTE = 60_000;

/** The host's disk: what each save brought, for the next start of the program. */
function keep(bench: Bench): void {
  bench.save = async ({ list, projectRecord }) => {
    bench.saved = {
      ...bench.saved,
      ...(list === undefined ? {} : { savedList: list }),
      ...(projectRecord === undefined ? {} : { projectRecord }),
    };
  };
}

const lines = (bench: Bench) => bench.news.flatMap(({ notices = [] }) => notices);
const gone = (bench: Bench) =>
  bench.notices.filter(({ kind }) => kind === "project-gone" || kind === "sign-in-refused");

test("a project is taken away while 16 are open, the program starts anew, and the project comes back", async () => {
  const bench = new Bench();
  bench.saved = { isNew: false, projectRecord: "none" };
  keep(bench);
  bench.rights(["ACME", "OPS"]);
  bench.hold = "session";
  const first = bench.session();
  await bench.run(100);
  const isOfAcme = (id: number) => id <= 2 || (id >= 17 && id <= 19);
  for (let id = 1; id <= 20; id++) bench.store(id, isOfAcme(id) ? "ACME" : "OPS");
  await bench.run(MINUTE);
  expect(bench.seen).toHaveLength(16);

  bench.refresh = async () => {
    bench.refresh = async () => true;
    bench.rights(["OPS"]);
    return false;
  };
  const takenAt = bench.clock.now();
  bench.service.store(SESSION, {
    id: "f".repeat(64),
    body: "",
    project: "ACME",
    kind: "project_removed",
  });
  await bench.run(100);
  expect(gone(bench)).toEqual([{ kind: "project-gone", project: "ACME" }]);
  bench.answer("m2", "not-now");
  bench.answer("m1", "handled");
  for (let id = 3; id <= 16; id++) bench.answer(`m${id}`, "handled");
  await bench.run(MINUTE);
  expect(bench.seen.slice(16)).toEqual(["m20"]);
  bench.answer("m20", "handled");
  await bench.run(MINUTE);
  expect(bench.service.place(SESSION).seq).toBe(21n);
  expect(lines(bench)).toEqual([
    { kind: "project-lost", project: "ACME", since: expect.any(Number) },
  ]);
  await first.close(0);

  bench.hold = undefined;
  const second = bench.session();
  await bench.run(MINUTE);
  bench.store(22, "OPS");
  bench.store(23, "ACME");
  await bench.run(MINUTE);
  expect(bench.seen.slice(17)).toEqual(["m22"]);
  expect([gone(bench).length, lines(bench).length]).toEqual([1, 1]);

  bench.rights(["ACME", "OPS"]);
  const backAt = bench.clock.now();
  await bench.run(MINUTE);
  bench.store(24, "ACME");
  await bench.run(MINUTE);
  expect(bench.seen.at(-1)).toBe("m24");
  const [lost, back, ...more] = lines(bench);
  expect(more).toEqual([]);
  expect(back).toMatchObject({ kind: "project-back", project: "ACME", since: lost?.since });
  expect(lost?.since).toBeGreaterThanOrEqual(takenAt);
  expect(back?.kind === "project-back" && back.until).toBeGreaterThanOrEqual(backAt);
  expect(gone(bench)).toHaveLength(1);
  await second.close(0);
});

test("RI14: a sign-in that another connection's list holds up is told once, tried with growing pauses, and let in", async () => {
  const bench = new Bench();
  const before = bench.session();
  await bench.run(100);
  await before.close(0);
  const tries: number[] = [];
  const from = bench.clock.now();
  bench.beforeSignIn = async () => {
    const at = bench.clock.now() - from;
    tries.push(at);
    if (at < 4 * MINUTE) throw new NatsListHeldError("projects identity");
  };
  bench.store(1);
  const mail = bench.session();
  await bench.run(4 * MINUTE);
  expect(bench.seen).toEqual([]);
  expect(gone(bench)).toEqual([{ kind: "sign-in-refused", differs: "projects" }]);
  expect(tries.slice(0, 6).map((at) => at / 1_000)).toEqual([0, 5, 15, 35, 65, 95]);
  await bench.run(MINUTE);
  expect(bench.seen).toEqual(["m1"]);
  expect(gone(bench)).toHaveLength(1);
  expect(bench.notices.at(-1)).toEqual({ kind: "mail-answers" });
  await mail.close(0);
});
