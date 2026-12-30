import type { SavedList } from "./client";
import { BEGIN_MS, latest, ms } from "./clock";
import type { RunTopic, Step } from "./data";
import { copyMessage, storeMessage } from "./fanout";
import { wish } from "./host";
import { hashOf } from "./messages";
import type { Player } from "./player";
import { canSee } from "./service";
import { changeByOther, takeOff } from "./service-list";
import { type Moment, noteGap, placeAt, remember, restore } from "./stores";
import { sendLive } from "./wire";

type Doing = (player: Player, step: Step, now: number) => void;

const NO_TIME = 0;

function need<T>(value: T | undefined, what: string): T {
  if (value === undefined) throw new Error(`a step has no ${what}`);
  return value;
}

function topicOf(player: Player, name: string): RunTopic {
  return need(player.runs.world.topics[name], `topic ${name}`);
}

function textsOf(player: Player, names: readonly string[] | undefined): string[] {
  return (names ?? []).map((name) => topicOf(player, name).topic);
}

function untilOf(step: Step, now: number): number {
  return now + ms(need(step.for, "time"));
}

function store(player: Player, step: Step, index: number): void {
  const now = player.clock.now();
  const kinds = need(step.kinds, "kinds");
  const kind = need(kinds[index % kinds.length], "kind");
  const topic = step.topic === undefined ? undefined : topicOf(player, step.topic);
  const { projects } = step;
  const given = {
    name: `m${player.messages.size + 1}`,
    kind,
    project:
      topic?.project ?? projects?.[index % projects.length] ?? (isOrder(kind) ? orderIn(kind) : ""),
    topic: topic?.topic,
    hostTakes: step.host_takes ?? NO_TIME,
  };
  const { service } = player;
  const sees = (context: string, project: string) => canSee(service, context, project);
  const { message, copy, live } = storeMessage(service.stores, given, step, sees, now);
  player.messages.set(message.messageId, message);
  player.tell({ kind: "stored", message, copy });
  if (live !== undefined) sendLive(player, live);
}

function isOrder(kind: string): boolean {
  return kind.includes("order");
}

function orderIn(kind: string): string {
  return kind === "order_of_another_project" ? "OPS" : "ACME";
}

function changeTopics(player: Player, step: Step, kind: "follow" | "unfollow"): void {
  const names = step.topics ?? [need(step.topic, "topic")];
  const changes = textsOf(player, names).map((topic) => wish(player.host, topic, kind));
  player.handOn(changes);
}

function hostHas(player: Player, step: Step): void {
  const { host, service } = player;
  const before = textsOf(player, step.followed_before);
  if (step.no_list) host.savedList = undefined;
  if (step.mark) host.listWasAsked = true;
  if (step.not_known) host.knowsTopics = false;
  for (const topic of before) {
    host.follows.add(topic);
    wish(host, topic, "follow", true);
  }
  if (step.list_seq !== undefined) {
    const saved: SavedList | undefined = host.savedList;
    host.savedList = {
      at: { logId: saved?.at.logId ?? service.stores.log.id, listSeq: BigInt(step.list_seq) },
      topics: saved?.topics ?? [...host.follows],
    };
  }
}

export const STEPS: Readonly<Record<string, Doing>> = {
  start: (player) => player.startProgram(),
  store: (player, step) => {
    const kinds = need(step.kinds, "kinds").length;
    const every = ms(step.every ?? NO_TIME);
    for (let i = 0; i < kinds * (step.count ?? 1); i += 1) {
      if (i === 0 || every === 0) store(player, step, i);
      else {
        player.after(i * every, () => {
          store(player, step, i);
          player.settle();
        });
      }
    }
  },
  live: ({ service }, { works }) => {
    service.hindrances.isLiveUp = need(works, "works");
  },
  rights: (player, { rights }) => player.setRights(player.rightsNamed(need(rights, "rights"))),
  break: (player) => player.breakConnection(),
  moment: (player, { name }, now) => {
    player.moments.set(need(name, "name"), remember(player.service.stores, now));
  },
  restore: (player, step, now) => {
    const moment: Moment | undefined = player.moments.get(need(step.to, "to"));
    const store = need(step.store, "store");
    player.identities += 1;
    const isNew = step.identity === "new";
    const id = isNew ? `${store}-again-${player.identities}` : undefined;
    restore(player.service.stores, store, moment, id, now);
  },
  crash: (player) => player.crash(),
  stop: (player, { within }) => player.close("stop", within === undefined ? within : ms(within)),
  end: (player, { within }) => player.close("end", within === undefined ? within : ms(within)),
  follow: (player, step) => changeTopics(player, step, "follow"),
  unfollow: (player, step) => changeTopics(player, step, "unfollow"),
  other_program: (player, step, now) => {
    const name = step.others ? "limited" : step.rights;
    const { context } = name === undefined ? player.rights : player.rightsNamed(name);
    const { stores } = player.service;
    const [follow, unfollow] = [textsOf(player, step.follow), textsOf(player, step.unfollow)];
    changeByOther(stores, follow, unfollow, context, now);
  },
  host_has: hostHas,
  host_forgets: (player, step) => {
    player.host.savedList = undefined;
    for (const topic of textsOf(player, step.topics)) player.host.follows.add(topic);
  },
  lose: ({ service }, { message }) => {
    service.hindrances.unreadable.add(hashOf(need(message, "message")));
  },
  find: ({ service }, { message }) => {
    service.hindrances.unreadable.delete(hashOf(need(message, "message")));
  },
  lag: ({ service }, step, now) => {
    const copies = need(step.copies, "copies");
    service.hindrances.lag = { copies, until: untilOf(step, now) };
  },
  copy_again: (player, { copies }, now) => {
    const { service } = player;
    const sees = (context: string, project: string) => canSee(service, context, project);
    const again = service.stores.log.messages.slice(-need(copies, "copies"));
    for (const message of again) {
      const { copy, live } = copyMessage(service.stores, message, {}, sees, now);
      player.tell({ kind: "stored", message, copy });
      if (live !== undefined) sendLive(player, live);
    }
  },
  later: ({ service }, step, now) => {
    service.hindrances.laterUntil = untilOf(step, now);
  },
  other_receipt: ({ service }, { message }) => {
    const { stores } = service;
    const id = hashOf(need(message, "message"));
    const copy = latest(stores.mailboxes.copies, (one) => one.message?.messageId === id);
    if (copy !== undefined && copy.seq > stores.records.place.seq) {
      stores.records.place = placeAt(stores, copy.seq);
    }
  },
  taken_off: (player, { topic }, now) => {
    takeOff(player.service.stores, topicOf(player, need(topic, "topic")).topic, now);
  },
  wait_before: ({ service }, step, now) => {
    const messageId = hashOf(need(step.message, "message"));
    service.hindrances.heldBefore = { messageId, until: untilOf(step, now) };
  },
  away: ({ service }, step, now) => {
    service.hindrances.awayUntil = untilOf(step, now);
  },
  unknown: ({ service }, step, now) => {
    service.hindrances.unknownUntil = untilOf(step, now);
  },
  mail_no_list: ({ service }, step, now) => {
    service.hindrances.noListUntil = untilOf(step, now);
  },
  mail_waits: ({ service }, step, now) => {
    service.hindrances.waitsUntil.mail = untilOf(step, now);
  },
  list_waits: ({ service }, step, now) => {
    service.hindrances.waitsUntil.list = untilOf(step, now);
  },
  ask: (player, { says }) => {
    if (player.play.fault === undefined) player.tell({ kind: "said", says: need(says, "says") });
  },
  long_wait: ({ service }) => {
    service.hindrances.longWait = true;
  },
  slow: ({ service }, step, now) => {
    const answerAfter = ms(need(step.within, "within"));
    service.hindrances.slow = { answerAfter, until: untilOf(step, now) };
  },
  note_gap: ({ service }, { name }, now) => {
    const { stores } = service;
    const gap = { kind: need(name, "name"), mailboxId: stores.mailboxes.id, since: now };
    noteGap(stores.records, { ...gap, isOpenStart: false });
  },
};

/** Puts every step of the script on the clock of the player. */
export function schedule(player: Player): void {
  const begin = player.clock.now();
  for (const step of player.play.script.steps) {
    const run = need(STEPS[step.do], `way to ${step.do}`);
    const at = BEGIN_MS + ms(step.at);
    player.after(at - begin, () => {
      run(player, step, at);
      player.settle();
    });
  }
}
