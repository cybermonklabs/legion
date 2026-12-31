import { expect, test } from "bun:test";
import { encodeHeartbeatAnswer } from "@legion/contracts/envoy-native";
import { bench, SESSION, START } from "../../test/native/session-mail/bench";
import type { ServiceOrderEvent } from "../../test/native/session-mail/service-order-events";
import {
  askService,
  type ServiceCaller,
} from "../../test/native/session-mail/service-order-events";
import { gapsIn } from "../../test/native/session-mail/service-order-reader";
import { replayServiceOrder } from "../../test/native/session-mail/service-order-search";

test("a new fan-out bucket cannot copy by a returned row whose list the log lacks", async () => {
  const events: ServiceOrderEvent[] = [
    { kind: "list", program: 0 },
    { kind: "list", program: 0 },
    { kind: "checkpoint", id: 1 },
    { kind: "second-program" },
    {
      kind: "restore",
      checkpoint: 0,
      stores: ["log", "records", "fanout"],
      fresh: ["records"],
      id: 30,
    },
    {
      kind: "restore",
      checkpoint: 1,
      stores: ["records", "mailboxes", "fanout"],
      fresh: ["records", "mailboxes", "fanout"],
      id: 35,
    },
    { kind: "mail", program: 1 },
    { kind: "stored-message", id: 43 },
    { kind: "stored-message", id: 50 },
    { kind: "mail", program: 0 },
  ];
  expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
    findings: [],
    invalid: false,
  });
});

test("a heartbeat with another write at the saved number confirms no list", async () => {
  const { service, program } = bench();
  const saved = await program.signIn();
  const known = await program.known();
  service.plan("heartbeat", {
    answer: {
      raw: encodeHeartbeatAnswer({
        request_id: "e".repeat(32),
        result: { presence: "stands", mail: { ...known, list_write: "f".repeat(32) } },
      }).replace("e".repeat(32), "$request_id"),
    },
  });
  const caller: ServiceCaller = {
    program,
    saved,
    whole: false,
    start: false,
    fresh: false,
    nullBase: false,
  };
  expect((await askService(caller, { kind: "heartbeat", program: 0 })).confirmed).toBeUndefined();
});

test("equal gap descriptions keep two independent search identities", async () => {
  const { service, program } = bench();
  await program.signIn();
  const first = service.noteGap(SESSION);
  const second = service.noteGap(SESSION);
  expect(first.since).toBe(second.since);
  expect([...gapsIn(service.moment(), START).keys()]).toEqual([first.gap_id, second.gap_id]);
});
