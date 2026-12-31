import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import { decodeSessionListAnswer, decodeSessionMailAnswer } from "@legion/contracts/envoy-native";
import { rightsAt, SESSION, sees } from "../session-judge/context";
import type { Frame } from "../session-mail/types";
import { noList } from "../session-mail/view";
import { observesLists } from "./list-stores";
import { heartbeatOf, requestOf } from "./wire";
import type { World } from "./world";

const PROGRAM = "another-program";

/** @internal One call of another process of the session, which leaves nothing on the way. */
function another(world: World, frame: Frame, hear: (body: Uint8Array) => void = () => {}): void {
  const { service, own } = world;
  const first = world.ways.length;
  const connection = service.connect(
    { session: SESSION, program: PROGRAM, rights: rightsAt(world.level).scope },
    ({ body }) => hear(body)
  );
  service.send(connection, frame);
  const asked = service.asked.length - 1;
  own.runs(first);
  observesLists(world);
  own.runs(first, asked);
  service.disconnect(connection);
}

/** @internal Another process changes the list in force, or stores it as it is. Where no list stands it stores the host's
 * saved topics. It makes no new wish for this host. */
export function anotherProgramStores(
  world: World,
  change?: { readonly add: readonly string[]; readonly remove: readonly string[] }
): boolean {
  const list = world.service.list(SESSION);
  const { last_write, came_by = null } = noList(world.own.plain, SESSION, world.now);
  let isStored = false;
  another(
    world,
    requestOf(PROGRAM, world.level, 1, {
      verb: "list",
      request: {
        start: true,
        ...(list === undefined
          ? { whole: true, base: null, last_write, came_by }
          : {
              whole: false,
              base: { log_id: list.log_id, list_seq: list.list_seq, write: list.write },
            }),
        add: change?.add ?? list?.topics ?? world.host.topics,
        remove: change?.remove ?? [],
        saved: [],
        new_session: false,
      },
    }),
    (body) => {
      const answer = decodeSessionListAnswer(body);
      isStored = "result" in answer && answer.result.status === "stored";
    }
  );
  return isStored;
}

export function anotherProgramBeats(world: World): void {
  another(world, heartbeatOf(PROGRAM, world.level, 1, {}));
}

export function anotherProgramHandles(world: World): boolean {
  const item = world.host.open.find(
    ({ item, name }) => item.kind === "message" && !world.host.handled.has(name)
  )?.item;
  if (item?.kind !== "message") return false;
  handles(world, item.mail);
  return true;
}

/** @internal Another process reads the mailbox from its start and handles the first copy, which this host may never have had. */
export function anotherProgramReads(world: World): void {
  const shown: SessionMailCopy[] = [];
  another(
    world,
    requestOf(PROGRAM, world.level, 1, { verb: "mail", request: { after: new Map() } }),
    (body) => {
      const answer = decodeSessionMailAnswer(body);
      if ("result" in answer && "copies" in answer.result) shown.push(...answer.result.copies);
    }
  );
  const [first] = shown;
  if (first === undefined) throw new Error("another program has no copy to handle");
  handles(world, first);
}

function handles(
  world: World,
  mail: Pick<SessionMailCopy, "message_id" | "seq" | "log_id" | "log_seq">
): void {
  another(
    world,
    requestOf(PROGRAM, world.level, 1, {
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
  const passed = world.copies.filter(
    ({ store, seq, project }) =>
      store === world.store && seq <= mail.seq && sees(world.level, project)
  );
  world.host = {
    ...world.host,
    handled: new Set([...world.host.handled, mail.message_id, ...passed.map(({ id }) => id)]),
  };
  world.judge.placed(world.service.place(SESSION).seq, world.level, world);
}
