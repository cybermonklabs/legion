import { expect, test } from "bun:test";
import { answered, arrival, type FieldStand, NOTHING_KEPT, type SentText } from "./field-arrival";

const SETTLED: FieldStand = { base: "Old", kept: NOTHING_KEPT, made: "Old", sent: [] };

function out(...texts: string[]): readonly SentText[] {
  return texts.map((text) => ({ state: "out", text }));
}

test("the text the field holds is no change: nothing is left to write, and nothing is taken in", () => {
  expect(
    arrival("One", "One", { base: "Old", kept: NOTHING_KEPT, made: "Old", sent: out("One") })
  ).toEqual({ base: "One", kept: [], made: "One", sent: [], take: false });
  expect(arrival("One", "One", SETTLED)).toEqual({
    base: "One",
    kept: [],
    made: "One",
    sent: [],
    take: false,
  });
});

test("the answer to a write with a later one still out answers that write alone", () => {
  expect(
    arrival("One", "Two", { base: "Two", kept: NOTHING_KEPT, made: "Two", sent: out("One", "Two") })
  ).toEqual({
    base: "Two",
    kept: [],
    made: "Two",
    sent: out("Two"),
    take: false,
  });
});

test("the answer to an earlier write the reader typed back to leaves the later one out, and the text to write again", () => {
  const next = arrival("Old A", "Old A", {
    base: "Old AB",
    kept: NOTHING_KEPT,
    made: "Old AB",
    sent: out("Old A", "Old AB"),
  });
  expect(next).toEqual({
    base: "Old AB",
    kept: [],
    made: "Old AB",
    sent: out("Old AB"),
    take: false,
  });
  expect(arrival("Old AB", "Old A", next).take).toBe(false);
});

test("the answer to a write after the later one ended without landing leaves the reader's stopped text unwritten", () => {
  const [a, ab] = out("A", "AB") as [SentText, SentText];
  const sent = answered(answered([a, ab], ab, "refused"), a, "landed");
  expect(arrival("A", "AB", { base: "AB", kept: NOTHING_KEPT, made: "AB", sent })).toEqual({
    base: "AB",
    kept: [],
    made: "AB",
    sent: [],
    take: false,
  });
  expect(arrival("A", "ABC", { base: "AB", kept: NOTHING_KEPT, made: "AB", sent })).toMatchObject({
    base: "A",
    made: "AB",
  });
});

test("the text the field compares with, with no write over it out, takes nothing of the reader's typing", () => {
  expect(arrival("Old", "Old, mine", SETTLED)).toEqual({ ...SETTLED, take: false });
});

test("another person's text over a field holding nothing of the reader's is taken in, and nothing kept", () => {
  expect(arrival("Written elsewhere", "Old", SETTLED)).toEqual({
    base: "Written elsewhere",
    kept: [],
    made: "Written elsewhere",
    sent: [],
    take: true,
  });
});

test("another person's text over the reader's typing is taken in, and their text kept beside it", () => {
  expect(arrival("Written elsewhere", "Old, mine", SETTLED)).toEqual({
    base: "Written elsewhere",
    kept: ["Old, mine"],
    made: "Written elsewhere",
    sent: [],
    take: true,
  });
});

test("another person's text over a write still out is taken in, and the text written kept beside it", () => {
  expect(
    arrival("Written elsewhere", "One", {
      base: "One",
      kept: NOTHING_KEPT,
      made: "One",
      sent: out("One"),
    })
  ).toEqual({
    base: "Written elsewhere",
    kept: ["One"],
    made: "Written elsewhere",
    sent: [],
    take: true,
  });
});

test("another person's text over a write that landed, unseen, is taken in, and nothing kept", () => {
  const one = out("One");
  const sent = answered(one, one[0] as SentText, "landed");
  expect(
    arrival("Written elsewhere", "One", { base: "One", kept: NOTHING_KEPT, made: "One", sent })
  ).toEqual({
    base: "Written elsewhere",
    kept: [],
    made: "Written elsewhere",
    sent: [],
    take: true,
  });
});

test("a second change while a notice shows keeps both of the reader's texts, newest first", () => {
  const first = arrival("Bob's", "Old, mine", SETTLED);
  const second = arrival("Carol's", "Bob's, mine", first);
  expect(second).toEqual({
    base: "Carol's",
    kept: ["Bob's, mine", "Old, mine"],
    made: "Carol's",
    sent: [],
    take: true,
  });
  expect(arrival("Carol's", "Bob's", first).kept).toEqual(["Old, mine"]);
  expect(arrival("Dan's", "Old, mine", second).kept).toEqual(["Old, mine", "Bob's, mine"]);
  expect(arrival("Old, mine", "Carol's", second).kept).toEqual(["Bob's, mine"]);
});

test("the page's answer marks a write that landed, and takes out one that did not", () => {
  const [one, two] = out("One", "Two") as [SentText, SentText];
  expect(answered([one, two], one, "refused")).toEqual([two]);
  expect(answered([one, two], one, "landed")).toEqual([{ state: "landed", text: "One" }, two]);
  const again: SentText = { state: "out", text: "One" };
  expect(answered([one, two, again], again, "refused")).toEqual([one, two]);
  const landed = answered([one, two, again], one, "landed");
  expect(landed).toEqual([{ state: "landed", text: "One" }, two, again]);
  expect(answered(landed, again, "landed")).toEqual([
    { state: "landed", text: "One" },
    two,
    { state: "landed", text: "One" },
  ]);
  const none = [two];
  expect(answered(none, one, "refused")).toBe(none);
});

test("a write of unknown end stays the reader's own: its text arriving late comes back, and nothing is kept", () => {
  const [a] = out("Old A") as [SentText];
  const stopped = answered([a], a, "unknown");
  expect(stopped).toEqual([{ state: "unknown", text: "Old A" }]);
  const ab: SentText = { state: "out", text: "Old AB" };
  const stand: FieldStand = {
    base: "Old AB",
    kept: NOTHING_KEPT,
    made: "Old AB",
    sent: [...stopped, ab],
  };
  expect(arrival("Old A", "Old AB", stand)).toEqual({
    base: "Old AB",
    kept: [],
    made: "Old AB",
    sent: [ab],
    take: false,
  });
  const landed = answered(stand.sent, ab, "landed");
  expect(arrival("Old AB", "Old AB", { ...stand, sent: landed })).toEqual({
    base: "Old AB",
    kept: [],
    made: "Old AB",
    sent: [],
    take: false,
  });
  expect(
    arrival("Bob's", "Old A", { ...SETTLED, base: "Old A", made: "Old A", sent: stopped })
  ).toEqual({ base: "Bob's", kept: [], made: "Bob's", sent: [], take: true });
});
