import { expect, test } from "bun:test";
import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { Bench, list, read, start } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";

const nullList: Extract<HeartbeatMail, { readonly state: "known" }> = {
  state: "known",
  mailbox_id: "mailbox-1",
  log_id: "log-1",
  list_seq: null,
  list_write: null,
  list_read: false,
  newest: new Map([[SESSION, 0n]]),
  taken_off: new Map(),
  gaps: false,
  given_again: false,
  replaces_wanted: false,
};

test("a null list heartbeat permits a query, not another unowed start", () => {
  const b = new Bench();
  b.signed();
  b.judge.beaten(nullList);
  if (start.verb !== "list" || "end" in start.request) throw Error("wrong fixture");
  b.send({ verb: "list", request: { ...start.request, base: list } });
  expect(b.judge.faults).toContain("calls: unowed_start (list)");
});

test("null followed by no_list owes a whole-list start on the saved base", () => {
  const b = new Bench();
  b.signed();
  b.judge.beaten(nullList);
  if (start.verb !== "list" || "end" in start.request) throw Error("wrong fixture");
  const request = { ...start.request, base: list };
  b.answer(b.send({ verb: "list", request: { ...request, start: false } }), {
    status: "no_list",
    last_write: null,
  });
  b.host = { ...b.host, isAsked: true };
  b.send({ verb: "list", request: { ...request, whole: true, last_write: null } });
  expect(b.judge.faults).toEqual([]);
});

test("replaced-session demand and new rights each owe a start", () => {
  const b = new Bench();
  b.signed();
  b.judge.beaten({ ...nullList, replaces_wanted: true });
  if (start.verb !== "list" || "end" in start.request) throw Error("wrong fixture");
  b.answer(b.send({ verb: "list", request: { ...start.request, base: list } }), {
    status: "stored",
    list,
    added: [],
    refused: [],
  });
  b.judge.newRights();
  b.send({ verb: "list", request: { ...start.request, base: list } });
  expect(b.judge.faults).toEqual([]);
});

test("a mail no-list refusal permits one fresh sign-in", () => {
  const b = new Bench();
  b.signed();
  b.refuse(b.send({ verb: "mail", request: { after: new Map() } }), "no_list");
  if (start.verb !== "list" || "end" in start.request) throw Error("wrong fixture");
  const request = { ...start.request, base: list };
  b.answer(b.send({ verb: "list", request }), {
    status: "stored",
    list,
    added: [],
    refused: [],
  });
  expect(b.judge.faults).toEqual([]);
  b.send({ verb: "list", request });
  expect(b.judge.faults).toContain("calls: unowed_start (list)");
});

test("a mail no-list refusal does not authorize a whole list", () => {
  const b = new Bench();
  b.signed();
  b.refuse(b.send({ verb: "mail", request: { after: new Map() } }), "no_list");
  b.host = { ...b.host, isAsked: true };
  if (start.verb !== "list" || "end" in start.request) throw Error("wrong fixture");
  b.send({
    verb: "list",
    request: { ...start.request, base: list, whole: true, last_write: null },
  });
  expect(b.judge.faults).toContain("calls: whole (list)");
});

test("a heartbeat that names another log before the first list is answered does not undo that answer", () => {
  const b = new Bench();
  b.host = { ...b.host, at: { logId: "log-1", listSeq: 1n, write: list.write } };
  b.judge.startsAnew(b.host, b.now);
  b.judge.connects();
  const call = b.send(start);
  b.judge.beats(1, b.now);
  b.judge.beaten(
    { ...nullList, log_id: "log-2", list_seq: 1n, list_write: list.write, list_read: true },
    1,
    b.now
  );
  b.answer(call, { status: "stored", list, added: [], refused: [] });
  b.send(read);
  expect(b.judge.faults).not.toContain(
    "calls: a read goes before the list is stored under the present rights"
  );
});
