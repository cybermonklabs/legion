import { decodeSessionListAnswer } from "@legion/contracts/envoy-native";
import { rightsAt, SESSION } from "../session-judge/context";
import { requestOf } from "./wire";
import type { World } from "./world";
import { observesLists } from "./list-stores";

/** @internal Another process stores the list already in force, or the host's saved topics where no list stands. It makes
 * no new wish for this host and leaves no call on the way. */
export function anotherProgramStores(world: World): boolean {
  const { service, own } = world;
  const list = service.list(SESSION);
  const first = world.ways.length;
  let isStored = false;
  const connection = service.connect(
    { session: SESSION, program: "another-program", rights: rightsAt(world.level).scope },
    ({ body }) => {
      const answer = decodeSessionListAnswer(body);
      isStored = "result" in answer && answer.result.status === "stored";
    }
  );
  service.send(
    connection,
    requestOf("another-program", world.level, 1, {
      verb: "list",
      request: {
        start: true,
        whole: list === undefined,
        base: list === undefined ? null : { log_id: list.log_id, list_seq: list.list_seq },
        add: list?.topics ?? world.host.topics,
        remove: [],
        saved: [],
        new_session: false,
      },
    })
  );
  const asked = service.asked.length - 1;
  own.runs(first);
  observesLists(world);
  own.runs(first, asked);
  service.disconnect(connection);
  return isStored;
}

export function anotherProgramHandles(world: World): boolean {
  const item = world.host.open.find(
    ({ item, name }) => item.kind === "message" && !world.host.handled.has(name)
  )?.item;
  if (item?.kind !== "message") return false;
  const { mail } = item;
  const first = world.ways.length;
  const { service, own } = world;
  const connection = service.connect(
    { session: SESSION, program: "another-program", rights: rightsAt(world.level).scope },
    () => {}
  );
  service.send(
    connection,
    requestOf("another-program", world.level, 1, {
      verb: "receipt",
      request: {
        mailbox_id: world.store,
        log_id: mail.log_id,
        places: new Map([[SESSION, { seq: mail.seq, log_id: mail.log_id, log_seq: mail.log_seq }]]),
        handled: { message_id: mail.message_id, log_id: mail.log_id, log_seq: mail.log_seq },
        gaps: [],
        given_again: [],
      },
    })
  );
  const asked = service.asked.length - 1;
  own.runs(first);
  own.runs(first, asked);
  service.disconnect(connection);
  world.host = { ...world.host, handled: new Set([...world.host.handled, mail.message_id]) };
  world.judge.restored(world.store, service.place(SESSION).seq);
  return true;
}
