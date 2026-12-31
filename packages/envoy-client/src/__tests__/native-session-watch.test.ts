import { expect, test } from "bun:test";
import { observe, type SessionWatch } from "../native/session-watch";

const empty: SessionWatch = { mail: undefined, changes: new Map() };

test("HB2: unknown mail stands after two minutes then reports movement once", () => {
  let result = observe(empty, [{ what: "unknown", since: 0 }], [], 119_999);
  expect(result.notices).toEqual([]);
  expect(result.at).toBe(120_000);
  result = observe(result.state, [{ what: "unknown", since: 0 }], [], 120_000);
  expect(result.notices).toEqual([{ kind: "mail-silent", since: 0 }]);
  result = observe(result.state, [{ what: "unknown", since: 0 }], [], 130_000);
  expect(result.notices).toEqual([]);
  result = observe(result.state, [], [], 130_001);
  expect(result.notices).toEqual([{ kind: "mail-answers" }]);
  expect(observe(result.state, [], [], 130_002).notices).toEqual([]);
});

test("FO17: topic waits keep their own times and each answered topic is reported", () => {
  let result = observe(
    empty,
    [],
    [
      { topic: "T1", since: 0 },
      { topic: "T2", since: 30_000 },
    ],
    120_000
  );
  expect(result.notices).toEqual([{ kind: "changes-silent", since: 0, topics: ["T1"] }]);
  expect(result.at).toBe(150_000);
  result = observe(
    result.state,
    [],
    [
      { topic: "T1", since: 0 },
      { topic: "T2", since: 30_000 },
    ],
    150_000
  );
  expect(result.notices).toEqual([{ kind: "changes-silent", since: 30_000, topics: ["T2"] }]);
  result = observe(result.state, [], [{ topic: "T2", since: 30_000 }], 150_001);
  expect(result.notices).toEqual([{ kind: "changes-answered", topics: ["T1"] }]);
});
