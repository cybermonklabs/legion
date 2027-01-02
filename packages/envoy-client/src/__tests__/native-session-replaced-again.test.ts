import { describe, expect, test } from "bun:test";
import { shown } from "../../test/native/replaced-bench";
import { LibraryProgram } from "../../test/native/session-library";
import {
  bench,
  digest,
  Program,
  SESSION,
  sessionNo,
  A as T,
  B as U,
} from "../../test/native/session-mail/bench";

const C = sessionNo(1);
const D = sessionNo(2);
const MINUTE = 60_000;

/** The session follows T and has two messages open. Then it has no network for six minutes, and C takes its mail. */
async function replaced() {
  const all = bench();
  const library = new LibraryProgram(all.program, {
    changes: [{ id: "t", topic: T, kind: "follow" }],
    isNew: true,
  });
  await library.settles();
  library.isHeld = true;
  all.store(1);
  all.store(2);
  await library.beats();
  expect(shown(library.rig)).toHaveLength(2);
  await all.program.leave();
  await all.pass(6 * MINUTE);
  library.rig.advance(all.clock.now());
  const since = all.clock.now();
  const next = all.another(C);
  await next.replaces([SESSION]);
  all.store(3);
  return { ...all, library, next, since };
}
const gaps = ({ rig }: LibraryProgram) =>
  rig.given().flatMap(({ item }) => (item.kind === "gap" ? [item.gap] : []));

describe("rule 20: a replaced session that runs again", () => {
  test("SU10: signs in once with its own list, reads on from its place, and hears where its mail went", async () => {
    const { library, since, store } = await replaced();
    const before = library.lists().length;
    await library.beats();
    await library.beats();
    expect(library.lists().slice(before)).toMatchObject([
      { request: { start: true, whole: false, add: [], base: { list_seq: 1n }, replaces: [] } },
    ]);
    store(4);
    await library.beats();
    expect(gaps(library)).toMatchObject([{ kind: "went_to", session: SESSION, to: C, since }]);
    expect(shown(library.rig)).toEqual([1, 2, 4].map(digest));
  });

  test("SU10: a topic that was answered try again goes out after the sign-in", async () => {
    const { library } = await replaced();
    library.record.change(library.rig, [{ id: "u", topic: U, kind: "follow" }]);
    await library.settles();
    expect(library.lists().at(-1)?.answer).toMatchObject({ refusal: { code: "unavailable" } });
    const before = library.lists().length;
    await library.beats();
    await library.passes(MINUTE);
    expect(library.lists().slice(before)).toMatchObject([
      { request: { start: true, add: [] } },
      { request: { start: false, add: [U] }, answer: { result: { status: "stored" } } },
    ]);
  });

  test("SU19: what its host has not saved of it comes again after a crash, each time that it was replaced", async () => {
    const all = await replaced();
    const { library, service, clock, another, pass, since } = all;
    await library.beats();
    const starts = async (name: string) => {
      const next = new LibraryProgram(new Program(service, clock, name), library.record.options);
      next.isHeld = true;
      return next.settles();
    };
    const again = await starts("program-2");
    expect(gaps(again)).toMatchObject([{ kind: "went_to", to: C, since }]);
    await again.program.leave();
    await pass(6 * MINUTE);
    const later = clock.now();
    await another(D).replaces([SESSION]);
    all.store(4);
    await pass(MINUTE);
    const last = await starts("program-3");
    expect(gaps(last)).toMatchObject([
      { kind: "went_to", to: C, since },
      { kind: "went_to", to: D, since: later },
    ]);
  });
});
