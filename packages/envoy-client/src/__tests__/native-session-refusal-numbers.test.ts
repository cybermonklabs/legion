import { describe, expect, test } from "bun:test";
import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  messages,
  page,
  type Rig,
  reconnect,
  saveAll,
  session,
  under,
} from "../../test/native/session-bench";
import { setBackFaults } from "../../test/native/set-back-orders";

type Numbered = readonly [seq: number, id: string];

const numbered = ([seq, message_id]: Numbered): SessionMailCopy => ({ ...copy(seq), message_id });
const shown = (through: number, copies: readonly Numbered[], mailbox_id = "m1", more = false) =>
  page(copies.map(numbered), BigInt(through), { mailbox_id, more });

const refused = (rig: Rig) =>
  rig.calls("refuse").map(({ request }) => {
    if (request.verb !== "refuse") throw new Error("no refusal");
    return `${request.request.mailbox_id}#${request.request.seq}`;
  });
const goesTo = (rig: Rig, mailbox_id: string) =>
  answerTo(reconnect(rig), rig.last("mail"), { refusal: { code: "other_mailbox", mailbox_id } });

function opened(): Rig {
  const rig = idle();
  saveAll(rig);
  comes(rig, numbered([1, "W"])).word("W", "handled");
  return comes(rig, numbered([2, "X"]));
}

describe("rule 8: a refusal goes only under the number at which the present reading last showed its message", () => {
  test("the page after a connection shows the message higher, and another one under its old number", () => {
    const rig = reconnect(opened()).answer(
      "mail",
      shown(3, [
        [2, "Y"],
        [3, "X"],
      ])
    );
    expect(refused(rig.word("X", "never"))).toEqual(["m1#3"]);
  });

  test("the same where a late copy has shown the message once more under a lower number", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, numbered([1, "X"]));
    reconnect(rig).answer(
      "mail",
      shown(2, [
        [1, "Y"],
        [2, "X"],
      ])
    );
    expect(refused(rig.word("X", "never"))).toEqual(["m1#2"]);
  });

  test("the page after a connection shows the message lower, and its old number is gone over", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, numbered([1, "W"])).word("W", "handled");
    comes(rig, numbered([2, "V"])).word("V", "handled");
    comes(rig, numbered([3, "X"]));
    reconnect(rig).answer(
      "mail",
      shown(4, [
        [2, "X"],
        [4, "Y"],
      ])
    );
    expect(refused(rig.word("X", "never"))).toEqual(["m1#2"]);
  });

  test("a refusal that was out goes again under the new number", () => {
    const rig = opened().word("X", "never");
    expect(refused(rig)).toEqual(["m1#2"]);
    reconnect(rig).answer(
      "mail",
      shown(3, [
        [2, "Y"],
        [3, "X"],
      ])
    );
    expect(refused(rig)).toEqual(["m1#2", "m1#3"]);
  });

  for (const isFirst of [true, false])
    test(`none goes where the page shows only another message at that number, never ${isFirst ? "before" : "after"} it`, () => {
      const rig = opened();
      if (isFirst) rig.word("X", "never");
      const before = refused(rig).length;
      reconnect(rig).answer("mail", shown(2, [[2, "Y"]]));
      if (!isFirst) rig.word("X", "never");
      rig.word("Y", "handled");
      for (let half = 0; half < 10; half += 1) {
        const isOut = (what: string) => rig.state.attempts.some(({ kind }) => kind === what);
        if (isOut("mail")) rig.answer("mail", shown(2, [[2, "Y"]]));
        if (isOut("receipt")) ack(rig);
        rig.advance(rig.now + 30_000);
      }
      expect(refused(rig)).toHaveLength(before);
      const told = rig.acts.filter(
        (act) => act.kind === "tell" && act.notice.kind === "mail-silent"
      );
      expect([...told, ...rig.acts.filter(({ kind }) => kind === "line")]).toEqual([]);
    });

  test("a message that the page only hides stays in the reading at its number", () => {
    const rig = reconnect(opened()).answer("mail", shown(3, [[3, "Y"]]));
    expect(refused(rig.word("X", "never").word("Y", "handled"))).toEqual(["m1#2"]);
    rig.answer("refuse", { status: "not_here" });
    ack(rig).advance(rig.now + 1_000);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
  });

  test("a message that a page shows again at the number of a copy out of line holds the place until its refusal is answered", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, numbered([1, "W"])).word("W", "handled");
    ack(rig);
    comes(rig, numbered([2, "X"])).word("X", "never");
    comes(rig, { ...numbered([2, "X"]), before: 0n });
    const shows = shown(3, [
      [2, "X"],
      [3, "Y"],
    ]);
    reconnect(rig).answer("mail", shows).word("Y", "handled");
    const places = () =>
      rig
        .calls("receipt")
        .map(({ request }) =>
          request.verb === "receipt" ? request.request.places.get(session)?.seq : undefined
        );
    expect(places().filter((seq) => seq !== undefined && seq > 1n)).toEqual([]);
    rig.answer("refuse", { status: "refused" });
    while (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
    rig.advance(rig.now + 1_000);
    expect(places().at(-1)).toBe(3n);
  });

  for (const isBefore of [true, false])
    test(`LO18: a late number that a page has since given to another message holds no place, never ${isBefore ? "before" : "after"} the page`, () => {
      const rig = idle();
      saveAll(rig);
      comes(rig, { ...numbered([2, "X"]), before: 0n });
      comes(rig, numbered([1, "X"]));
      if (isBefore) rig.word("X", "never");
      const before = refused(rig).length;
      const shows = shown(1, [[1, "Y"]]);
      reconnect(rig).answer("mail", shows);
      if (!isBefore) rig.word("X", "never");
      rig.word("Y", "handled");
      if (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
      rig.advance(rig.now + 1_000);
      expect(refused(rig)).toHaveLength(before);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    });

  for (const isBefore of [true, false])
    test(`a number that a page gave to another message in a mailbox that came back holds no place, never ${isBefore ? "before" : "after"} the page`, () => {
      const rig = opened();
      goesTo(rig, "m3").answer("mail", shown(5, [[5, "X"]], "m3"));
      if (isBefore) rig.word("X", "never");
      const before = refused(rig).length;
      const shows = shown(2, [[2, "Y"]]);
      goesTo(rig, "m1").answer("mail", shows);
      if (!isBefore) rig.word("X", "never");
      rig.word("Y", "handled");
      for (const until = rig.now + 3_600_000; rig.now < until; rig.advance(rig.now + 30_000)) {
        const isOut = (what: string) => rig.state.attempts.some(({ kind }) => kind === what);
        if (isOut("mail")) rig.answer("mail", shows);
        if (isOut("receipt")) ack(rig);
      }
      expect(refused(rig)).toHaveLength(before);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
      expect(rig.acts.filter(({ kind }) => kind === "line" || kind === "tell")).toEqual([]);
    });

  test("while the pages have not reached the message in another mailbox, nothing goes", () => {
    const rig = goesTo(opened(), "m3").answer("mail", shown(1, [[1, "Y"]], "m3", true));
    rig.word("X", "never").advance(rig.now + 20_000);
    expect(refused(rig)).toEqual([]);
    rig.answer("mail", shown(2, [[2, "X"]], "m3"));
    expect(refused(rig)).toEqual(["m3#2"]);
  });

  test("nor under the old number of a mailbox that is the present one again", () => {
    const rig = goesTo(opened(), "m3").answer("mail", shown(5, [[5, "X"]], "m3"));
    goesTo(rig, "m1").answer("mail", shown(1, [[1, "Y"]], "m1", true));
    rig.word("X", "never").advance(rig.now + 20_000);
    expect(refused(rig)).toEqual([]);
    rig.answer(
      "mail",
      shown(3, [
        [2, "Z"],
        [3, "X"],
      ])
    );
    expect(refused(rig)).toEqual(["m1#3"]);
  });

  test("never before the first page of a connection goes once that page shows the message", () => {
    const rig = reconnect(opened()).word("X", "never");
    expect(refused(rig)).toEqual([]);
    rig.answer("mail", shown(2, [[2, "X"]]));
    expect(refused(rig)).toEqual(["m1#2"]);
  });

  test("a session that ends does not wait for a refusal without a number", () => {
    const rig = reconnect(opened()).answer("mail", shown(2, [[2, "Y"]]));
    rig.word("X", "never").word("Y", "handled");
    ack(rig).event({ kind: "close", withinMs: 20_000 }).run();
    ack(rig);
    expect(rig.acts.at(-1)).toMatchObject({ kind: "end-presence" });
  });
});

describe("rules 2, 4 and 8: a mailbox that has gone back under its old id, and a live copy in line under the number of another message", () => {
  const places = (rig: Rig) =>
    rig
      .calls("receipt")
      .flatMap(({ request }) =>
        request.verb === "receipt" ? (request.request.places.get(session)?.seq ?? []) : []
      )
      .filter((seq) => seq > 0n);
  const showsNothing = (rig: Rig) => reconnect(rig).answer("mail", shown(0, []));
  function goneBack(word?: "handled" | "never" | "not-now", seq = 1): Rig {
    const rig = idle();
    saveAll(rig);
    comes(rig, { ...numbered([seq, "X"]), before: 0n });
    return showsNothing(word === undefined ? rig : rig.word("X", word));
  }
  const shownLower = () => {
    const rig = reconnect(idle()).answer("mail", shown(3, [[3, "X"]]));
    return showsNothing(reconnect(rig).answer("mail", shown(1, [[1, "X"]])));
  };

  const cases: readonly (readonly [string, () => Rig, number])[] = [
    ["is open at the host", () => goneBack(), 1],
    ["has been handled, and no receipt has been answered", () => goneBack("handled"), 1],
    ["has been refused", () => goneBack("never"), 1],
    ["has been put off", () => goneBack("not-now"), 1],
    ["has been put off under a lower number", () => goneBack("not-now", 3), 5],
    ["is open and was known under a higher number before", shownLower, 1],
  ];
  for (const [name, start, seq] of cases)
    test(`LV17: the host gets it at once and its receipt waits for the page where the other one ${name}`, () => {
      const rig = start();
      const sent = places(rig).length;
      const older = rig.last("mail");
      comes(rig, { ...numbered([seq, "Y"]), before: 0n });
      expect(messages(rig).at(-1)).toBe("Y");
      const showsY = { result: shown(seq, [[seq, "Y"]]) };
      answerTo(rig.word("Y", "handled"), older, showsY);
      ack(rig).advance(rig.now + 5_000);
      expect(places(rig)).toHaveLength(sent);
      expect(rig.last("mail").call).toBeGreaterThan(older.call);
      answerTo(rig, rig.last("mail"), showsY);
      expect(places(rig).slice(sent)).toEqual([BigInt(seq)]);
    });

  for (const shows of ["X", "Y"])
    test(`a page whose read went out before that live copy does not count, and the next one shows ${shows} there`, () => {
      const rig = reconnect(idle());
      comes(rig, numbered([1, "X"]));
      rig.answer("mail", shown(0, []));
      const older = rig.last("mail");
      expect(older.request).toMatchObject({ request: { reach: 1n } });
      comes(rig, { ...numbered([1, "Y"]), before: 0n });
      answerTo(rig, older, { result: shown(1, [[1, "X"]]) });
      expect(messages(rig)).toEqual(["Y", "X"]);
      rig.word("Y", "handled");
      ack(rig).advance(rig.now + 5_000);
      expect(places(rig)).toEqual([]);
      expect(rig.last("mail").call).toBeGreaterThan(older.call);
      expect(rig.last("mail").request).toMatchObject({ request: { after: new Map(), reach: 1n } });
      rig.answer("mail", shown(1, [[1, shows]]));
      expect(messages(rig)).toEqual(["Y", "X"]);
      expect(places(rig)).toEqual(shows === "X" ? [] : [1n]);
      if (shows === "X") ack(rig.word("X", "handled"));
      expect(places(rig)).toEqual([1n]);
    });

  test("a page that names a later entry of the log under its number leaves the message its own", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, numbered([1, "X"])).word("X", "handled");
    beat(rig, { ...known(1n), gaps: true });
    const through = new Map([[session, { seq: 1n, log_seq: 20n, log_id: "l1" }]]);
    rig.answer("mail", { ...page(), through, gaps: [gap()] });
    giveGap(rig, "handled").advance(rig.now + 10_000);
    expect(currentReceipt(rig).gaps).toHaveLength(1);
    expect(currentReceipt(rig).handled).toMatchObject({ message_id: "X", log_seq: 10n });
  });

  test("such a page takes no number from a message that the host has put off, and the receipt for its gap goes at once", () => {
    const rig = idle();
    saveAll(rig);
    beat(rig, known(1n));
    comes(rig, numbered([1, "X"])).word("X", "not-now");
    const through = new Map([[session, { seq: 1n, log_seq: 20n, log_id: "l1" }]]);
    rig.answer("mail", { ...page(), through, gaps: [gap()] });
    giveGap(rig, "handled");
    expect(currentReceipt(rig).gaps).toHaveLength(1);
    expect(places(rig)).toEqual([]);
    ack(rig)
      .advance(rig.now + 5_000)
      .word("X", "handled");
    expect(currentReceipt(rig).places).toEqual(through);
    expect(currentReceipt(rig).handled).toMatchObject({ message_id: "X", log_seq: 10n });
  });

  test("a message that the host puts off comes again, though another one has been handled under its number and a gap is confirmed after it", () => {
    const rig = idle();
    saveAll(rig);
    comes(comes(rig, numbered([1, "X"])), numbered([1, "Z"]));
    rig.answer("mail", { ...shown(1, [[1, "Z"]]), gaps: [gap()] });
    ack(rig.word("X", "not-now").word("Z", "handled"));
    giveGap(rig, "handled").advance(rig.now + 5_000);
    expect(messages(rig)).toEqual(["X", "Z", "X"]);
  });

  test("two refused messages that have changed numbers are refused once a page has gone over both", () => {
    const rig = idle();
    saveAll(rig);
    comes(comes(rig, numbered([1, "X"])), numbered([2, "Y"]));
    comes(comes(rig, numbered([1, "Y"])), numbered([2, "X"]));
    rig.word("X", "never").word("Y", "never");
    expect(refused(rig)).toEqual([]);
    const changed = shown(2, [
      [1, "Y"],
      [2, "X"],
    ]);
    rig.answer("mail", changed);
    expect(refused(rig).sort()).toEqual(["m1#1", "m1#2"]);
  });

  test("no refusal goes under a number that a page has given to a hidden entry of the log, and the place goes over it", () => {
    const rig = opened();
    const through = new Map([[session, { seq: 2n, log_seq: 30n, log_id: "l1" }]]);
    reconnect(rig).answer("mail", { ...page(), through });
    ack(rig.word("X", "never"));
    expect([refused(rig), places(rig).at(-1)]).toEqual([[], 2n]);
  });

  test("a late page of a mailbox that was left gives the host nothing, also where numbers of the present one are in doubt", () => {
    const rig = idle();
    saveAll(rig);
    beat(rig, { ...known(), mailbox_id: "m2" }).answer("mail", shown(0, [], "m2"));
    comes(rig, numbered([1, "Z"]), "m1");
    const older = rig.last("mail");
    rig
      .event({ kind: "live-unreadable", own: true, mailbox: { id: "m2", seq: 2n } })
      .run();
    comes(rig, { ...numbered([2, "X"]), before: 0n }, "m2");
    answerTo(rig, older, { result: shown(1, [[1, "Z"]], "m1") });
    expect(messages(rig)).toEqual(["X"]);
  });

  test("a message that has lost its number is named in a receipt once the host has handled it", () => {
    const rig = goneBack();
    comes(rig, { ...numbered([1, "Y"]), before: 0n });
    rig.answer("mail", shown(1, [[1, "X"]])).answer("mail", shown(1, [[1, "X"]]));
    rig.word("Y", "handled");
    expect(currentReceipt(rig)).toMatchObject({ handled: { message_id: "Y" } });
    expect(places(rig)).toEqual([]);
  });

  for (const [what, before] of [
    ["that message", ["X"]],
    ["nothing", []],
  ] as const)
    test(`a live copy under the number of one that could not be read counts like one under that of another message, where a page from before shows ${what}`, () => {
      const rig = idle();
      saveAll(rig);
      rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 1n } }).run();
      const older = rig.last("mail");
      comes(rig, { ...numbered([1, "Y"]), before: 0n }).word("Y", "handled");
      answerTo(ack(rig), older, {
        result: shown(
          1,
          before.map((id) => [1, id])
        ),
      });
      expect([messages(rig), places(rig)]).toEqual([["Y", ...before], []]);
      rig.answer("mail", shown(1, [[1, "X"]]));
      expect([messages(rig), places(rig)]).toEqual([["Y", "X"], []]);
    });

  test("one page is enough where the message that came live is still open and has lost its number", () => {
    const rig = goneBack();
    comes(rig, { ...numbered([1, "Y"]), before: 0n });
    const reads = rig.calls("mail").length;
    answerTo(rig, rig.last("mail"), { result: shown(1, [[1, "X"]]) });
    rig.answer("mail", shown(1, [[1, "X"]])).advance(rig.now + 5_000);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
  });

  test("LO18: the refusal of the other one goes once the page has shown it there, and the receipt after it", () => {
    const rig = goneBack("never");
    comes(rig, numbered([1, "Y"])).word("Y", "handled");
    ack(rig).advance(rig.now + 5_000);
    expect([refused(rig), places(rig)]).toEqual([["m1#1"], []]);
    rig.answer("mail", shown(1, [[1, "X"]]));
    expect([refused(rig), places(rig)]).toEqual([["m1#1", "m1#1"], []]);
    ack(rig).answer("refuse", { status: "refused" });
    expect(places(rig)).toEqual([1n]);
  });

  for (const shows of ["X", "Y"])
    test(`a message that the host refuses while another copy has come under its number is refused only after the page, which shows ${shows} there`, () => {
      const rig = idle();
      saveAll(rig);
      comes(rig, numbered([1, "X"]));
      comes(rig, { ...numbered([1, "Y"]), before: 0n }).word("X", "never");
      expect(refused(rig)).toEqual([]);
      rig.answer("mail", shown(1, [[1, shows]]));
      expect(refused(rig)).toEqual(shows === "X" ? ["m1#1"] : []);
      expect(messages(rig)).toEqual(shows === "X" ? ["X"] : ["X", "Y"]);
    });

  test("an end waits for the page that says whose number it is, and for the refusal that then goes", () => {
    const rig = goneBack("never");
    ack(comes(rig, { ...numbered([1, "Y"]), before: 0n }).word("Y", "handled"));
    rig.event({ kind: "close", withinMs: 10_000 }).run();
    const ends = () => rig.acts.filter(({ kind }) => kind === "end-presence").length;
    rig.answer("mail", shown(1, [[1, "X"]]));
    expect([refused(rig), ends()]).toEqual([["m1#1"], 0]);
    rig.answer("mail", shown(1, [[1, "X"]]));
    expect([refused(rig), ends()]).toEqual([["m1#1", "m1#1"], 0]);
  });

  test("a page whose read went out before a live copy in line does not say that the copy's number is another message's", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, { ...numbered([2, "Y"]), before: 1n });
    const reads = rig.calls("mail").length;
    const sent = places(rig).length;
    comes(rig, { ...numbered([1, "X"]), before: 0n });
    rig.answer("mail", shown(1, [[1, "Y"]]));
    rig.word("Y", "handled");
    expect([messages(rig), places(rig).slice(sent)]).toEqual([["X", "Y"], []]);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    ack(rig).answer("mail", shown(1, [[1, "Y"]]));
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  });

  /** The page of the read that is out shows three messages, and another one than the live copy under its number. */
  function bringsLate(limit = 16): {
    readonly rig: Rig;
    readonly older: { readonly call: number };
  } {
    const rig = idle(limit);
    saveAll(rig);
    rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 2n } }).run();
    const older = rig.last("mail");
    comes(rig, { ...numbered([2, "X"]), before: 0n });
    return { rig, older };
  }
  const late = {
    result: shown(3, [
      [1, "Z"],
      [2, "Y"],
      [3, "V"],
    ]),
  };
  const isOut = (rig: Rig, what: string) => rig.state.attempts.some(({ kind }) => kind === what);

  for (const limit of [16, 1])
    for (const next of [[[2, "X"]], []] as const)
      test(`what such a page has brought goes to a host that takes ${limit} at once where the next page shows ${next.length === 0 ? "nothing" : "only the live one"}`, () => {
        const { rig, older } = bringsLate(limit);
        answerTo(rig, older, late);
        const all = ["X", "Z", "Y", "V"];
        expect(messages(rig)).toEqual(limit === 1 ? ["X"] : all);
        for (const id of all) {
          if (isOut(rig, "mail")) rig.answer("mail", shown(3, next));
          if (isOut(rig, "receipt")) ack(rig);
          expect(messages(rig)).toContain(id);
          rig.word(id, "handled").advance(rig.now + 10_000);
        }
        expect(messages(rig)).toEqual(all);
        expect(places(rig).at(-1)).toBe(3n);
        expect(rig.acts.filter((act) => act.kind === "line")).toEqual([]);
      });

  test("such a page settles no number, and the next one gives no message twice", () => {
    const { rig, older } = bringsLate();
    answerTo(rig, older, late);
    for (const id of ["X", "Y", "V"]) rig.word(id, "handled");
    rig.word("Z", "never");
    expect([places(rig), refused(rig)]).toEqual([[], []]);
    rig.answer(
      "mail",
      shown(3, [
        [1, "Z"],
        [2, "X"],
        [3, "V"],
      ])
    );
    expect([messages(rig), refused(rig)]).toEqual([["X", "Z", "Y", "V"], ["m1#1"]]);
    ack(rig.answer("refuse", { status: "refused" }));
    expect(places(rig)).toEqual([3n]);
  });

  test("a second number in doubt takes nothing from that page", () => {
    const { rig, older } = bringsLate();
    rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 3n } }).run();
    comes(rig, { ...numbered([3, "W"]), before: 2n });
    answerTo(rig, older, late);
    expect(messages(rig)).toEqual(["X", "W", "Z", "Y", "V"]);
  });

  for (const [why, ends, next] of [
    ["new rights", (rig) => rig.event({ kind: "rights", under: { ...under, context_id: "d" } })],
    ["a not now to a message from before the connection", (rig) => rig.word("X", "not-now")],
    [
      "a live copy of another mailbox",
      (rig) => comes(rig, numbered([1, "V"]), "m2"),
      shown(0, [], "m2"),
    ],
    [
      "no_list to a newer read",
      (rig) => {
        rig.advance(rig.now + 60_000);
        return answerTo(rig, rig.last("mail"), { refusal: { code: "no_list" } });
      },
    ],
  ] as readonly (readonly [string, (rig: Rig) => Rig, ReturnType<typeof shown>?])[])
    test(`such a page brings the host nothing after ${why}`, () => {
      const rig = goneBack();
      const older = rig.last("mail");
      comes(rig, { ...numbered([1, "Y"]), before: 0n });
      answerTo(ends(rig).run(), older, late).advance(rig.now + 5_000);
      if (isOut(rig, "mail")) rig.answer("mail", next ?? shown(3, []));
      expect(messages(rig)).toEqual(["X", "Y"]);
    });

  test("a page of a newer read in between takes nothing of it from the host", () => {
    const { rig, older } = bringsLate();
    rig.advance(rig.now + 60_000).answer("mail", shown(2, [[2, "X"]]));
    expect(rig.last("mail").call).toBeGreaterThan(older.call);
    answerTo(rig, older, late);
    expect(messages(rig)).toEqual(["X", "Z", "Y", "V"]);
  });

  test("two messages that have both been handled hold their one number until the page", () => {
    const rig = idle();
    saveAll(rig);
    comes(comes(rig, numbered([1, "X"])), numbered([2, "Y"]));
    comes(rig, { ...numbered([1, "Y"]), before: 0n });
    const sent = places(rig).length;
    ack(rig.word("X", "handled")).word("Y", "handled");
    expect(places(rig).slice(sent)).toEqual([]);
    ack(rig).answer("mail", shown(1, [[1, "Y"]]));
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  });

  for (const when of ["before", "after"] as const)
    test(`a refusal waits for the page also where the host has handled the other copy ${when} it came under that number`, () => {
      const rig = idle();
      saveAll(rig);
      comes(rig, numbered([1, "X"]));
      comes(rig, numbered([2, "Y"]));
      if (when === "before") rig.word("Y", "handled");
      comes(rig, { ...numbered([1, "Y"]), before: 0n }).word("X", "never");
      if (when === "after") rig.word("Y", "handled");
      expect(refused(rig)).toEqual([]);
      rig.answer("mail", shown(2, [[2, "X"]]));
      expect(refused(rig)).toEqual(["m1#2"]);
    });

  test("the next read goes for the number that the page has not reached", () => {
    const rig = goneBack();
    rig.advance(rig.now + 5_000);
    expect(rig.last("mail").request).toMatchObject({
      request: { after: new Map([[session, 0n]]), reach: 1n },
    });
  });
});

describe("rules 2, 4 and 8: every short order of two messages in a mailbox that goes back once", () => {
  for (const [first, most] of [
    [["store X"], 5],
    [["store X", "back", "break", "live X as 1"], 5],
  ] as const)
    test(`no receipt passes an open message, no refusal names another one's number, and no good live copy is lost: ${most} steps after ${first.join(", ")}`, () => {
      const { scenes, faults } = setBackFaults(first, most);
      expect(faults).toEqual([]);
      expect(scenes).toBeGreaterThan(500);
    });

  test("the search keeps the number of a message that is open at the host again after its receipt", () => {
    const again = [
      "store X",
      "break",
      "page 7",
      "handled X",
      "5 seconds",
      "receipt 10 is answered",
      "live X as 1",
      "page 14",
      "receipt 11 is answered",
    ];
    expect(setBackFaults(again, 1).faults).toEqual([]);
  });
});
