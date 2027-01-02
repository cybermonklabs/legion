import { expect, test } from "bun:test";
import { agentInputSubject } from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import {
  ack,
  beat,
  comes,
  copy,
  currentReceipt,
  idle,
  known,
  messages,
  page,
  Rig,
  reconnect,
  session,
} from "../../test/native/session-bench";

const other = "01a2679b-d3f9-7552-956c-c99340dccb93";
const bare = { kind: "newer_format" } as const;

const subjects = [
  ["own", agentInputSubject("acme", session, "instruction"), undefined],
  ["other_session", agentInputSubject("acme", other, "instruction"), "other_session"],
  ["project_mismatch", agentInputSubject("else", session, "instruction"), "project_mismatch"],
  ["malformed", `notifications.legion.acme.input.v1.${session}`, "malformed"],
  [
    "unsupported_version",
    `notifications.legion.acme.input.v2.${session}.instruction`,
    "unsupported_version_or_kind",
  ],
  [
    "unsupported_kind",
    `notifications.legion.acme.input.v1.${session}.future`,
    "unsupported_version_or_kind",
  ],
] as const;

test("NF1: one unreadable copy among four is refused alone and the other three reach the host", () => {
  const bad = copy(2, { kind: "unreadable", word: "message", fault: "publisher" });
  const rig = new Rig().start().answer("mail", page([copy(1), bad, copy(3), copy(4)]));
  expect(messages(rig)).toEqual(["m1", "m3", "m4"]);
  const word = rig.given().find((act) => act.kind === "give" && act.item.kind === "unreadable");
  if (word?.kind !== "give") throw new Error("no word about the unreadable copy");
  expect(rig.calls("refuse")).toHaveLength(0);
  rig.event({ kind: "word", call: word.call, word: "handled" }).run();
  expect(rig.calls("refuse")).toHaveLength(1);
  expect(rig.last("refuse").request).toMatchObject({
    request: { seq: 2n, reason: { kind: "unreadable" } },
  });
});

for (const source of ["page", "live"] as const) {
  test(`NF1: ${source} unreadable words precede refusals and a lost refusal answer never retells them`, () => {
    const newer = copy(5, {
      body: JSON.stringify({ ...JSON.parse(envelopeText("new")), format: 3 }),
    });
    const unreadable = copy(6, { body: "{" });
    const good = copy(7);
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page([newer, unreadable, good]));
    else {
      rig.answer("mail", page([], 4n));
      ack(rig);
      for (const mail of [newer, unreadable, good])
        rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
    }
    expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
      "unreadable",
      "unreadable",
      "message",
    ]);
    expect(rig.calls("refuse")).toHaveLength(0);
    const words = rig
      .given()
      .filter((act) => act.kind === "give" && act.item.kind === "unreadable");
    expect(words[0]).toMatchObject({
      item: { messageId: "m5", reason: { kind: "newer_format", format: 3 } },
    });
    for (const act of words)
      if (act.kind === "give") rig.event({ kind: "word", call: act.call, word: "handled" }).run();
    expect(
      rig
        .calls("refuse")
        .map((act) =>
          act.kind === "call" && act.request.verb === "refuse" ? act.request.request.reason : null
        )
    ).toEqual([{ kind: "newer_format", format: 3 }, { kind: "unreadable" }]);
    expect(messages(rig)).toEqual(["m7"]);
    reconnect(rig).answer("mail", page([newer, unreadable, good]));
    expect(
      rig.given().filter((act) => act.kind === "give" && act.item.kind === "unreadable")
    ).toHaveLength(2);
    expect(rig.calls("refuse")).toHaveLength(4);
    const first = rig.calls("refuse").at(-2);
    const second = rig.calls("refuse").at(-1);
    if (first === undefined || second === undefined) throw new Error("no refusals");
    rig.word("m7", "handled");
    const before = currentReceipt(rig).places.get(session)?.seq ?? 0n;
    expect(before).toBeLessThan(5n);
    ack(rig);
    rig
      .event({
        kind: "answer",
        call: first.call,
        answer: { request_id: "five", result: { status: "refused" } },
      })
      .run();
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(5n);
    ack(rig);
    rig
      .event({
        kind: "answer",
        call: second.call,
        answer: { request_id: "six", result: { status: "refused" } },
      })
      .run();
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(7n);
  });
  test(`NF1: ${source} newer formats that a refusal cannot carry are told with their exact numbers, and each holds the place until its refusal is answered`, () => {
    const formats = [2 ** 53 - 1, 2 ** 53, 1e30];
    const copies = [
      ...formats.map((format, at) =>
        copy(at + 1, { body: JSON.stringify({ ...JSON.parse(envelopeText("new")), format }) })
      ),
      copy(4),
    ];
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page(copies));
    else {
      ack(rig.answer("mail", page()));
      for (const mail of copies)
        rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
    }
    expect(
      rig.given().map(({ item }) => (item.kind === "unreadable" ? item.reason : item.kind))
    ).toEqual([...formats.map((format) => ({ kind: "newer_format", format }) as const), "message"]);
    for (const { call, item } of rig.given())
      if (item.kind === "unreadable") rig.event({ kind: "word", call, word: "handled" }).run();
    const refusals = rig.calls("refuse");
    expect(
      refusals.map(({ request }) => request.verb === "refuse" && request.request.reason)
    ).toEqual([{ kind: "newer_format", format: 2 ** 53 - 1 }, bare, bare]);
    ack(rig.word("m4", "handled"));
    rig.advance(60_000);
    expect(currentReceipt(rig).places.get(session)?.seq ?? 0n).toBe(0n);
    for (const [at, place] of [1n, 2n, 4n].entries()) {
      const answer = { request_id: `${at}`, result: { status: "refused" } };
      rig.event({ kind: "answer", call: refusals[at]?.call ?? 0, answer }).run();
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(place);
      ack(rig);
    }
  });
  test(`NF1: a ${source} copy whose format is no whole number is refused as unreadable`, () => {
    const mail = copy(1, {
      body: JSON.stringify({ ...JSON.parse(envelopeText("new")), format: 1.5 }),
    });
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page([mail]));
    else {
      rig.answer("mail", page([], 0n));
      ack(rig);
      rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
    }
    const [act] = rig.given();
    if (act?.kind !== "give") throw new Error("the host has no word of the copy");
    expect(act.item).toMatchObject({ kind: "unreadable", reason: { kind: "unreadable" } });
    rig.event({ kind: "word", call: act.call, word: "handled" }).run();
    expect(rig.last("refuse").request).toMatchObject({
      request: { seq: 1n, reason: { kind: "unreadable" } },
    });
  });

  test(`NF2: ${source} a crash before saving a newer-format word leaves its copy unread`, () => {
    const mail = copy(1, { kind: "newer_format", word: "future" });
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page([mail]));
    else
      rig
        .answer("mail", page())
        .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } })
        .run();
    expect(rig.given()).toHaveLength(1);
    expect(rig.given()[0]).toMatchObject({
      item: { kind: "unreadable", messageId: "m1", reason: { kind: "newer_format" } },
    });
    expect(rig.calls("refuse")).toHaveLength(0);
    const restart = new Rig().start().answer("mail", page([mail]));
    expect(restart.given()[0]).toMatchObject({ item: { kind: "unreadable", messageId: "m1" } });
    const notice = restart.given()[0];
    if (notice === undefined) throw new Error("no restarted notice");
    expect(restart.calls("refuse")).toHaveLength(0);
    restart.event({ kind: "word", call: notice.call, word: "handled" }).run();
    expect(restart.last("refuse").request).toMatchObject({
      request: { seq: 1n, reason: { kind: "newer_format" } },
    });
  });
  test(`NF5: ${source} too_large is a normal host message and is receipted`, () => {
    const mail = copy(1, { kind: "too_large" });
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page([mail, copy(2)]));
    else {
      rig.answer("mail", page());
      ack(rig);
      for (const value of [mail, copy(2)])
        rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: value } }).run();
    }
    expect(messages(rig)).toEqual(["m1", "m2"]);
    rig.word("m1", "handled");
    expect(currentReceipt(rig).handled?.message_id).toBe("m1");
    expect(rig.calls("refuse")).toHaveLength(0);
  });
  test(`NF8 and NF6: ${source} messages in a mode that the host does not take ${source === "page" ? "go to it, and end by its answer" : "are refused without a call"}`, () => {
    const body = JSON.parse(envelopeText("mode"));
    const copies = [
      copy(1, {
        body: JSON.stringify({ ...body, payload: JSON.stringify({ delivery: { mode: "btw" } }) }),
      }),
      copy(2, {
        body: JSON.stringify({ ...body, payload: JSON.stringify({ delivery: { mode: 42 } }) }),
      }),
      copy(3),
    ];
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page(copies));
    else {
      rig.answer("mail", page());
      ack(rig);
      for (const mail of copies)
        rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
    }
    const isPage = source === "page";
    expect(messages(rig)).toEqual(isPage ? ["m1", "m2", "m3"] : ["m3"]);
    if (isPage) {
      expect(rig.calls("refuse")).toEqual([]);
      rig.word("m1", "never").word("m2", "never");
    }
    expect(rig.calls("refuse")).toHaveLength(2);
    for (const act of rig.calls("refuse"))
      expect(act).toMatchObject({ request: { request: { reason: { kind: "host_refused" } } } });
    expect(rig.acts.flatMap((act) => (act.kind === "line" ? [act.what] : []))).toEqual(
      isPage ? [] : ["host_refused", "host_refused"]
    );
    const first = rig.calls("refuse")[0];
    const second = rig.calls("refuse")[1];
    if (first === undefined || second === undefined) throw new Error("no refusals");
    rig.word("m3", "handled");
    expect(currentReceipt(rig).places.get(session)?.seq ?? 0n).toBe(0n);
    ack(rig);
    rig
      .event({
        kind: "answer",
        call: first.call,
        answer: { request_id: "first", result: { status: "refused" } },
      })
      .run();
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    ack(rig);
    rig
      .event({
        kind: "answer",
        call: second.call,
        answer: { request_id: "second", result: { status: "refused" } },
      })
      .run();
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
  });
}

for (const source of ["page", "live"] as const) {
  test(`a message of a private project keeps the name that it has in the log, in a ${source} copy`, () => {
    const stored = { origin_subject: "private.ACME.notifications.topic", origin_project: "ACME" };
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page([copy(1, stored)]));
    else {
      rig.answer("mail", page());
      ack(rig);
      rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1, stored) } });
      rig.run();
    }
    expect(rig.given().map(({ item }) => item)).toEqual([
      expect.objectContaining({ kind: "message", mail: expect.objectContaining(stored) }),
    ]);
  });

  for (const [name, origin_subject, reason] of subjects) {
    test(`NF3: ${source} ${name} instruction is judged alone between ordinary messages`, () => {
      const copies = [copy(1), copy(2, { origin_subject }), copy(3)];
      const rig = new Rig().start();
      if (source === "page") rig.answer("mail", page(copies));
      else {
        rig.answer("mail", page());
        ack(rig);
        for (const mail of copies)
          rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
      }
      if (reason === undefined) {
        expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
        expect(rig.calls("refuse")).toHaveLength(0);
        return;
      }
      expect(messages(rig)).toEqual(["m1", "m3"]);
      expect(rig.last("refuse").request).toEqual({
        verb: "refuse",
        request: {
          mailbox_id: "m1",
          session,
          seq: 2n,
          reason: { kind: "agent_input_refused", case: reason },
        },
      });
      const lines = rig.acts.filter((act) => act.kind === "line" && act.messageId === "m2");
      expect(lines).toMatchObject([{ what: `agent_input_refused:${reason}` }]);
      expect(JSON.stringify(lines)).not.toContain("body");
      rig.word("m1", "handled").word("m3", "handled");
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
      ack(rig);
      rig.answer("refuse", { status: "refused" });
      ack(rig);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
    });
  }
}

const withMode = (seq: number, mode: string) =>
  copy(seq, {
    body: JSON.stringify({
      ...JSON.parse(envelopeText("mode")),
      payload: JSON.stringify({ delivery: { mode } }),
    }),
  });

test("NF6: a delivery mode counts by the capabilities of the last presence that was written", () => {
  const rig = new Rig().start().answer("mail", page());
  ack(rig);
  rig.event({ kind: "capabilities", capabilities: ["btw"] });
  for (const mail of [withMode(1, "btw"), withMode(2, "steer")])
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.calls("refuse")).toHaveLength(1);
});

test("NF6: once its mode is no longer taken, a put-off message is refused where it only came live, and goes to the host where a page has brought it too", () => {
  for (const isPaged of [false, true]) {
    const rig = comes(idle(), withMode(1, "steer"));
    if (isPaged) beat(rig, known(2n)).answer("mail", page([withMode(1, "steer")], 2n));
    rig
      .word("m1", "not-now")
      .event({ kind: "capabilities", capabilities: ["btw"] })
      .run();
    const reason = { kind: "host_refused" };
    expect(rig.calls("refuse")).toMatchObject(
      isPaged ? [] : [{ request: { request: { seq: 1n, reason } } }]
    );
    rig.advance(5_000);
    expect(messages(rig)).toEqual(isPaged ? ["m1", "m1"] : ["m1"]);
  }
});

test("NF8 and NF6: a message that a page has brought goes to the host again after its 'not now', so what its record has is receipted", () => {
  const rig = new Rig().start().answer("mail", page([withMode(1, "btw")]));
  rig.word("m1", "not-now").advance(5_000);
  expect(messages(rig)).toEqual(["m1", "m1"]);
  rig.word("m1", "handled-before");
  expect(rig.calls("refuse")).toEqual([]);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});
