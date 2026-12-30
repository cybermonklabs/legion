import type {
  ClientStart,
  MailStatus,
  RunLiveCopy,
  RunRights,
  SessionRunClient,
  SessionRunOutside,
  TopicChange,
} from "../client";
import { close, closeOn } from "./closing";
import type { Flaw } from "./flaws";
import { giveOn, keepReach } from "./give";
import { beatOn } from "./heartbeat";
import { hasCome, nowOf } from "./lanes";
import { listOn } from "./list";
import { hearLive } from "./live";
import { newClient, waiting } from "./new-client";
import { readOn } from "./page";
import { confirm, refuseOn } from "./receipt";
import { endMark } from "./recovery";
import { saveOn } from "./saves";
import type { Client } from "./state";

const SILENT_MS = 120_000;

function letGo(client: Client): void {
  const { mail, list, lanes, flaw } = client;
  keepReach(client);
  client.connection = undefined;
  client.hasBeat = false;
  mail.reading += 1;
  mail.hasPage = false;
  mail.isReset = false;
  mail.isCut = false;
  mail.more = false;
  const keeps = flaw === "gives the rest of the old page";
  const keepsPutOff = flaw === "gives it again from memory on a new connection";
  mail.queue = mail.queue.filter(({ key }) => keeps || (keepsPutOff && mail.notNows.has(key)));
  if (flaw !== "asks from its old number after not now") mail.number = undefined;
  if (flaw === "forgets the receipt that waits for a new connection") {
    mail.gapsOwed.clear();
    if (mail.newest !== undefined) mail.newest.isConfirmed = true;
  }
  mail.gapsHeardAt = undefined;
  mail.owesReadAt = undefined;
  mail.throughs = [];
  mail.gapHolds = [];
  mail.rows = mail.rows.filter(({ messageId }) => mail.open.has(messageId));
  mail.repairUntil = 0;
  list.isCallOpen = false;
  list.adding = new Set();
  list.starts.clear();
  const refusals = [...mail.refusals.values()].map(({ lane }) => lane);
  for (const lane of [...Object.values(lanes), ...refusals]) {
    lane.open = undefined;
    lane.pausedUntil = 0;
    lane.waitsForBeat = false;
  }
  if (flaw === "counts anew on each connection") client.troubles.clear();
}

function tellSilence(client: Client): void {
  const { troubles, outside } = client;
  if (client.hasToldSilence || troubles.size === 0) return;
  const since = Math.min(...troubles.values());
  const isHasty = client.flaw === "tells of a standstill after a minute";
  if (!hasCome(client, since + (isHasty ? SILENT_MS / 2 : SILENT_MS))) return;
  client.hasToldSilence = true;
  outside.tell({ kind: "mail-silent", since });
}

function tellChanges(client: Client): void {
  const { list, outside } = client;
  const waits = list.changes.filter((one) => !one.isSettled);
  const silent = waits.filter((one) => !one.isTold && hasCome(client, one.since + SILENT_MS));
  if (silent.length > 0) {
    for (const one of silent) one.isTold = true;
    const topics = [...new Set(silent.map(({ change }) => change.topic))];
    for (const topic of topics) client.silentTopics.add(topic);
    outside.tell({
      kind: "changes-silent",
      since: Math.min(...silent.map(({ since }) => since)),
      topics,
    });
  }
  if (client.silentTopics.size === 0 || waits.some(({ isTold }) => isTold)) return;
  outside.tell({ kind: "changes-answered", topics: [...client.silentTopics] });
  client.silentTopics.clear();
}

function statusOf(client: Client): MailStatus {
  const { mail } = client;
  const opened = [...mail.open.values()].map(({ at }) => at);
  const answered = mail.answered?.seq ?? mail.throughs[0]?.seq ?? mail.number ?? 0;
  return {
    ...(client.confirmedAt === undefined ? {} : { listConfirmedAt: client.confirmedAt }),
    ...(client.nothingMissingAt === undefined ? {} : { nothingMissingAt: client.nothingMissingAt }),
    number: mail.number ?? 0,
    answered,
    handledAbove: mail.rows.filter((row) => row.seq > answered && mail.handled.has(row.messageId))
      .length,
    ...(opened.length === 0 ? {} : { oldestOpenSince: Math.min(...opened) }),
    cameLive: mail.cameLive,
    cameByPage: mail.cameByPage,
    droppedLive: mail.droppedLive,
    reads: { ...mail.reads },
    reach: mail.reach,
    ...(mail.placeMovedAt === undefined ? {} : { placeMovedAt: mail.placeMovedAt }),
  };
}

/** A library for the runs alone: it goes by each rule in the plainest way, or breaks the one that `flaw` names. */
export function startRightClient(
  outside: SessionRunOutside,
  start: ClientStart,
  flaw?: Flaw
): SessionRunClient {
  const client = newClient(
    {
      ...outside,
      wholeList: (done) =>
        outside.wholeList((topics) => {
          done(topics);
          pump();
        }),
    },
    start,
    flaw
  );
  let isPumping = false;
  let isDue = false;
  let cancel = (): void => undefined;
  let armedFor = Number.POSITIVE_INFINITY;
  const pump = (): void => {
    if (client.isGone) return;
    isDue = true;
    if (isPumping) return;
    isPumping = true;
    while (isDue) {
      isDue = false;
      client.wakeAt = Number.POSITIVE_INFINITY;
      endMark(client);
      saveOn(client, pump);
      closeOn(client, pump);
      beatOn(client, pump);
      listOn(client, pump);
      giveOn(client, pump);
      if (client.closing?.hasGoneOut !== true) {
        refuseOn(client, pump);
        confirm(client, pump);
        readOn(client, pump);
        tellSilence(client);
        tellChanges(client);
      }
    }
    isPumping = false;
    if (client.wakeAt === armedFor) return;
    cancel();
    armedFor = client.wakeAt;
    if (armedFor === Number.POSITIVE_INFINITY) return;
    cancel = outside.clock.setTimer(armedFor - nowOf(client), () => {
      armedFor = Number.POSITIVE_INFINITY;
      pump();
    });
  };
  return {
    rights(rights: RunRights): void {
      const isOther = rights.context !== client.rights.context;
      const { queue } = client.mail;
      letGo(client);
      if (flaw === "gives the rest of the old page") client.mail.queue = queue;
      client.rights = rights;
      if (isOther) {
        client.list.owesRights = true;
        client.list.threshold = undefined;
      }
      pump();
    },
    up(connection: number): void {
      letGo(client);
      client.connection = connection;
      pump();
    },
    down(connection: number): void {
      if (client.connection !== connection) return;
      letGo(client);
      pump();
    },
    live(copy: RunLiveCopy): void {
      hearLive(client, copy, pump);
      pump();
    },
    change(changes: readonly TopicChange[]): void {
      client.list.changes.push(...changes.map((change) => waiting(change, nowOf(client))));
      pump();
    },
    status: () => statusOf(client),
    stop(within?: number): void {
      close(client, "stop", within);
      pump();
    },
    end(within?: number): void {
      close(client, "end", within);
      pump();
    },
    crash(): void {
      client.isGone = true;
      cancel();
    },
  };
}
