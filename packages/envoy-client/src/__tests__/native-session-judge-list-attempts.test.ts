import { expect, test } from "bun:test";
import { Bench, list, start } from "../../test/native/session-judge/cases";

for (const status of ["stored", "changed", "no_list"] as const) {
  test(`the first ${status} to any list try ends the outstanding call`, () => {
    const b = new Bench();
    b.judge.connects();
    const first = b.send(start);
    b.now += 10_000;
    const retry = b.send(start);
    b.answer(
      first,
      status === "no_list"
        ? { status }
        : status === "changed"
          ? { status, list }
          : { status, list, added: [], refused: [] }
    );
    const before = b.judge.text(
      b.now,
      new Map(),
      () => true,
      () => true
    );
    b.answer(retry, { status: "changed", list: { ...list, list_seq: 90n } });
    expect(
      b.judge.text(
        b.now,
        new Map(),
        () => true,
        () => true
      )
    ).toEqual(before);
    b.send(start);
    expect(b.judge.faults.some((fault) => fault.includes("one_at_a_time"))).toBe(false);
  });
}

test("a list that goes again before its 10 seconds are over is a fault", () => {
  for (const [ms, faults] of [
    [9_999, ["calls: one_at_a_time (list)"]],
    [10_000, []],
  ] as const) {
    const b = new Bench();
    b.judge.connects();
    b.send(start);
    b.now += ms;
    b.send(start);
    expect(b.judge.faults).toEqual([...faults]);
  }
});

test("list_too_large ends every outstanding try of that list", () => {
  const b = new Bench();
  b.judge.connects();
  const first = b.send(start);
  b.now += 10_000;
  const retry = b.send(start);
  b.refuse(first, "list_too_large");
  const before = b.judge.text(
    b.now,
    new Map(),
    () => true,
    () => true
  );
  b.answer(retry, { status: "changed", list });
  expect(
    b.judge.text(
      b.now,
      new Map(),
      () => true,
      () => true
    )
  ).toEqual(before);
  b.send(start);
  expect(b.judge.faults.some((fault) => fault.includes("one_at_a_time"))).toBe(false);
});

for (const code of ["unavailable", "bad_request"] as const) {
  test(`${code} ends its own list try, not a definite answer to an older try`, () => {
    const b = new Bench();
    b.judge.connects();
    const first = b.send(start);
    b.now += 10_000;
    const retry = b.send(start);
    b.refuse(retry, code, code === "unavailable" ? 30_000 : undefined);
    b.answer(first, { status: "stored", list, added: [], refused: [] });
    if (start.verb !== "list" || "end" in start.request) throw new Error("wrong fixture");
    b.send({ verb: "list", request: { ...start.request, start: false, base: list } });
    expect(b.judge.faults.some((fault) => fault.includes("no_start"))).toBe(false);
    expect(
      b.judge.faults.some((fault) =>
        fault.includes(code === "unavailable" ? "before_wait" : "after_bad_request")
      )
    ).toBe(true);
  });
}
