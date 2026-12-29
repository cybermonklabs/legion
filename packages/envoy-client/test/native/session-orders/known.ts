import type { Session, SessionRequest } from "../../../src/native/session";
import type {
  Delivery,
  Entry as ServiceEntry,
  ServiceState,
  StoredList,
} from "../session-mail/types";
import { SESSION } from "./wire";
import type { World } from "./world";

const EPOCH_MS = 1_000_000_000_000;
const UNANSWERED_MS = 5_000;
const REQUEST_ID_BYTES = 50;
const LOG_NUMBERS = new Set(["log_seq", "list_seq", "listSeq", "above", "log_last"]);
const NAME = /^(?:[0-9a-f]{64}|[0-9a-f]{32}|c[0-9]+|list-[0-9]+)$/;

const text = new TextDecoder();

type Entry = Session["row"]["entries"][number];
type Pace = Session["lanes"]["list"];

interface Hole {
  readonly kind: string;
  readonly value: bigint | string;
}

/**
 * @internal The text by which the search knows a state again. It is `textOf` of the step's state and `text` of the
 * service, less what no later event can tell apart:
 *
 * - The running numbers of calls, connections, host calls, readings and the service's writes. They are only compared, so each call has its
 *   place among those of its kind, and each fence says whether it still holds.
 * - The distance between two numbers of the mailbox, between two of the log, and between two names. The library and the
 *   service ask which one is higher and count with none, so each number stands by its rank.
 * - The numbers of `status`, the copy that a heartbeat names and the presence that the service stores of it. They decide
 *   nothing.
 * - What only 72 hours can show: when the service wrote a record, a list or a copy.
 * - What stands there twice: the host's record in the service, the requests on their way, and a message's text, which
 *   its id gives.
 * - The time itself. Each time stands as its distance from now, and one that is over as now.
 * - The connections that are closed.
 *
 * With `isHealing` nothing is restored any more and nothing late arrives, so what lies below the place cannot come
 * again either.
 */
export function known(world: World, isHealing: boolean): string {
  const { state, host } = world;
  const service = world.own.plain;
  const place = placeOf(service);
  const calls = new Map<number, string>();
  const ranks = { list: 0, mail: 0, receipt: 0, refuse: 0, end: 0 };
  for (const { kind, call } of state.attempts) {
    ranks[kind] += 1;
    calls.set(call, `${kind} ${ranks[kind]}`);
  }
  const entries = (service.mailboxes.entries.get(SESSION) ?? []).filter(
    ({ seq }) => !isHealing || seq > place
  );
  const stands = new Set([
    ...entries.flatMap((entry) => (entry.type === "copy" ? [entry.copy.message_id] : [])),
    ...state.row.entries.map(({ key }) => key),
  ]);
  const matters = (id: string) => !isHealing || stands.has(id);
  const gaps = new Set(world.gapsAbout());
  const isGapOpen = (name: string) => !isHealing || gaps.has(name);
  return ranked(
    [
      sessionOf(world),
      state.attempts.map((attempt) => attemptOf(attempt, state)),
      waysOf(world, calls, isHealing),
      serviceOf(world, entries, isHealing),
      {
        topics: host.topics,
        at: host.at,
        open: host.open.map(({ name }) => name),
        changes: host.changes.map(({ id, topic, kind }) => ({ id, topic, kind })),
        handled: [...host.handled].filter(matters).sort(),
        refused: [...host.refused].filter(matters).sort(),
        gaps: [...host.gaps].filter(isGapOpen).sort(),
        wish: [...host.wish].sort(),
        isAsked: host.isAsked,
      },
      [world.late.next, world.late.save?.news, world.late.isAsked],
      [world.program, world.level, world.link !== undefined, world.beatBy, world.canJudgeTopics],
      [world.heardStore, world.leftStores],
      isHealing
        ? world.isOwedALoss()
        : [
            world.old?.level,
            world.restored,
            world.lostFromLog,
            world.copies.filter(({ store }) => store !== world.store),
          ],
      [...world.unanswered]
        .filter(([, { until }]) => until === undefined || until > world.now)
        .map(([name, { until }]) => ({ name, until }))
        .sort((a, b) => (a.name < b.name ? -1 : 1)),
      world.judge.text(world.now, calls, matters, isGapOpen),
    ],
    world.now
  );
}

/** @internal The place of the session, or 0 while the service has not looked at a restored mailbox yet: until then its
 * record still counts in the numbers of the mailbox before. */
function placeOf({ records, mailboxes }: ServiceState): bigint {
  const record = records.sessions.get(SESSION);
  return record?.mailbox_id === mailboxes.id ? record.place.seq : 0n;
}

/** @internal One walk writes the text and leaves a hole for each number and each name, whose rank only the end of it knows.
 * Numbers of the log and of the mailbox are ranked apart, and those under a key with `@` among those with the same
 * ending. */
export function ranked(value: unknown, now: number): string {
  const parts: (string | Hole)[] = [];
  const numbers = new Map<string, Set<bigint>>();
  const names = new Set<string>();
  const write = (value: unknown, kind: string): void => {
    switch (typeof value) {
      case "bigint": {
        const others = numbers.get(kind) ?? new Set([0n]);
        numbers.set(kind, others.add(value));
        parts.push({ kind, value });
        return;
      }
      case "string":
        if (!NAME.test(value)) parts.push(value, ";");
        else {
          names.add(value);
          parts.push({ kind: "name", value });
        }
        return;
      case "number":
        parts.push(value > EPOCH_MS ? `t${value - now};` : `${value};`);
        return;
      case "object":
        break;
      default:
        parts.push(`${value};`);
        return;
    }
    if (value === null) parts.push("null;");
    else if (Array.isArray(value) || value instanceof Map || value instanceof Set) {
      parts.push("[");
      for (const item of value) write(item, kind);
      parts.push("]");
    } else {
      parts.push("{");
      for (const [key, item] of Object.entries(value)) {
        if (item === undefined) continue;
        parts.push(key, ":");
        const outer = kind === "log" ? "mailbox" : kind;
        write(item, LOG_NUMBERS.has(key) ? "log" : (key.split("@")[1] ?? outer));
      }
      parts.push("}");
    }
  };
  write(value, "mailbox");
  const ranks = new Map<string, ReadonlyMap<bigint | string, number>>();
  for (const [kind, values] of numbers) {
    ranks.set(
      kind,
      new Map([...values].sort((a, b) => (a < b ? -1 : 1)).map((one, at) => [one, at]))
    );
  }
  const sorted = [...names].sort((a, b) => a.length - b.length || (a < b ? -1 : 1));
  ranks.set("name", new Map(sorted.map((one, at) => [one, at])));
  let text = "";
  for (const part of parts) {
    text += typeof part === "string" ? part : `#${ranks.get(part.kind)?.get(part.value)};`;
  }
  return text;
}

function attemptOf(attempt: Session["attempts"][number], state: Session): unknown {
  const { follows, mailbox } = state;
  switch (attempt.kind) {
    case "list": {
      const { call, version, changes, ...list } = attempt.list;
      return {
        ...list,
        changes: changes.map(({ id, before }) => [id, before]),
        relations: [
          version === follows.version,
          call > follows.answeredCall,
          call > (follows.otherList?.after ?? 0),
          call === follows.open?.call,
        ],
      };
    }
    case "mail": {
      const { version, ...read } = attempt.read;
      return {
        kind: "mail",
        ...read,
        holds: version === mailbox.version,
        isAfterGaps: attempt.call > (state.gapDemand ?? Number.POSITIVE_INFINITY),
      };
    }
    default: {
      const { call, ...rest } = attempt;
      return rest;
    }
  }
}

function paceOf({ wait, blockedAt }: Pace, now: number): unknown {
  return {
    wait: wait && {
      isOpen: wait.call !== undefined,
      since: wait.since,
      missingSince: wait.missingSince,
      tries: wait.tries,
      until: Math.max(wait.until, now),
    },
    blockedAt,
  };
}

function entryOf({ key, item, place, since, refused, failed }: Entry): unknown {
  return {
    key,
    about: "mail" in item ? { store: item.store, seq: item.mail.seq } : item.followsSlept,
    place: place.kind,
    isOld: place.kind === "open" && place.old,
    since,
    refused,
    failed,
  };
}

function sessionOf({ state, now }: World): unknown {
  const {
    name: _name,
    capabilities: _capabilities,
    version: _version,
    calls: _calls,
    attempts: _attempts,
    receipts: _receipts,
    atHost: _atHost,
    counters: _counters,
    movedAt: _movedAt,
    hostPause = 0,
    gapDemand,
    follows,
    mailbox,
    row,
    refusals,
    lanes,
    ...rest
  } = state;
  const {
    version: _listVersion,
    calls: _lists,
    listAnswers: _listAnswers,
    answeredCall: _answeredCall,
    newsCount: _newsCount,
    open,
    otherList,
    changes,
    ...topics
  } = follows;
  const { session: _session, version: _reading, done, ...reading } = mailbox;
  return [
    rest,
    hostPause > now && hostPause,
    gapDemand !== undefined,
    {
      ...topics,
      isOpen: open !== undefined,
      otherList: otherList?.list_seq,
      changes: [...changes.values()].map((change) => ({
        ...change,
        until: change.until !== undefined && change.until > now ? change.until : undefined,
      })),
    },
    { ...reading, done: [...done].sort(([a], [b]) => (a < b ? -1 : 1)) },
    { entries: row.entries.map(entryOf), pausedAt: row.paused && row.answeredAt },
    [...refusals.pending].map(([id, refusal]) => ({
      id,
      store: refusal.store,
      spot: refusal.spot,
      reason: refusal.reason,
      pace: paceOf(refusal, now),
    })),
    [...refusals.reasons].sort(([a], [b]) => (a < b ? -1 : 1)),
    Object.values(lanes).map((lane) => paceOf(lane, now)),
  ];
}

function waysOf(world: World, calls: ReadonlyMap<number, string>, isHealing: boolean): unknown {
  const { state, link, own, ways } = world;
  const { pending, connections } = own.plain;
  const about = (way: World["ways"][number]): unknown => {
    if (way.kind === "live") return "live";
    if (way.verb !== "heartbeat") return calls.get(way.call) ?? requestOf(way.request);
    const { connection, lists, receipts } = way.fence;
    return [
      connection === state.version,
      lists === state.follows.listAnswers,
      receipts === state.receipts,
    ];
  };
  const sentOf = (way: Exclude<World["ways"][number], { readonly kind: "live" }>) =>
    connections[way.link.name]?.outstanding[way.verb]?.[way.asked];
  const agesOf = (way: World["ways"][number]) => {
    const connection = connections[way.link.name];
    if (way.kind === "live" || way.verb !== "mail" || connection === undefined) return undefined;
    const { openAtSignIn, overtaken } = connection;
    return [openAtSignIn.includes(way.asked), overtaken.includes(way.asked)];
  };
  const known: { readonly verb: string; readonly rest: unknown }[] = [];
  ways.forEach((way, at) => {
    const isPresent = way.link.name === link?.name;
    const sentAt = way.kind === "live" || way.verb === "heartbeat" ? undefined : sentOf(way);
    const isOut = isPresent && sentAt !== undefined && world.now - sentAt < UNANSWERED_MS;
    if (isHealing && (way.kind !== "request" || !isPresent)) {
      if (isOut && way.kind !== "live") known.push({ verb: way.verb, rest: sentAt });
      return;
    }
    const item = pending[at];
    const frame = item?.kind === "delivery" ? item.frame : undefined;
    known.push({
      verb: way.kind === "live" ? "live" : way.verb,
      rest: [
        isPresent,
        isOut && sentAt,
        agesOf(way),
        about(way),
        way.kind === "live"
          ? headersOf(frame)
          : frame && text.decode(frame.body.subarray(REQUEST_ID_BYTES)),
      ],
    });
  });
  return known.sort((a, b) => (a.verb < b.verb ? -1 : a.verb > b.verb ? 1 : 0));
}

function headersOf(frame: Delivery | undefined): unknown {
  const headers = new Map(frame?.headers);
  const number = (name: string) => BigInt(headers.get(name) ?? 0);
  return {
    id: headers.get("Envoy-Message-Id"),
    seq: number("Nats-Sequence"),
    before: number("Envoy-Mailbox-Before"),
    log_seq: number("Envoy-Log-Seq"),
    list_seq: number("Envoy-List-Seq"),
    stores: [headers.get("Envoy-Mailbox-Id"), headers.get("Envoy-Log-Id")],
  };
}

function requestOf({ verb, request }: SessionRequest): unknown {
  return verb === "mail" ? { ...request, after: request.after.get(SESSION) } : request;
}

function serviceOf(
  { now, link, own, program: own_program }: World,
  entries: readonly ServiceEntry[],
  isHealing: boolean
): unknown {
  const {
    asked: _asked,
    broken: _broken,
    output: _output,
    notices: _notices,
    presences: _presences,
    hosts: _hosts,
    pending: _pending,
    serial: _serial,
    connectionSerial: _connectionSerial,
    noticeSerial: _noticeSerial,
    writeSerial: _writeSerial,
    order: _order,
    log: { messages: _messages, last: log_last, lists, ...log },
    records: { sessions, lists: saved, ...records },
    mailboxes: { entries: _entries, ...mailboxes },
    connections,
    programs,
    ...others
  } = own.plain;
  const record = sessions.get(SESSION);
  const place = placeOf(own.plain);
  const matters = (seq: bigint) => !isHealing || seq > place;
  return [
    others,
    { ...log, log_last, list: listOf(lists.get(SESSION)) },
    { ...records, list: listOf(saved.get(SESSION)) },
    record && { ...record, writtenAt: undefined, told: record.told.filter(matters) },
    mailboxes,
    entries.map(entryInMailbox),
    link && connectionOf(connections[link.name]),
    [...programs]
      .filter(([name]) => name.endsWith(`/${own_program}`))
      .map(([, program]) => ({
        ...program,
        waits: Object.entries(program.waits)
          .filter(([, until]) => until > now)
          .sort(([a], [b]) => (a < b ? -1 : 1)),
        pageWait: (program.pageWait?.until ?? 0) > now ? program.pageWait : undefined,
      })),
  ];
}

function listOf(stored: StoredList | undefined): unknown {
  return stored && { ...stored, count: `${stored.count}`, writtenAt: undefined, scope: undefined };
}

function connectionOf(connection: ServiceState["connections"][string] | undefined): unknown {
  if (connection === undefined) return undefined;
  const {
    session: _session,
    program: _program,
    rights: _rights,
    liveAt: _liveAt,
    openAtSignIn: _openAtSignIn,
    overtaken: _overtaken,
    outstanding: _outstanding,
    ...rest
  } = connection;
  return rest;
}

function entryInMailbox(entry: ServiceEntry): unknown {
  if (entry.type === "gap") return { ...entry, first_at: undefined };
  const { copy, message, ...rest } = entry;
  const { message_id, before, list_seq, kind } = copy;
  const { project, isDamaged } = message;
  return { ...rest, message_id, before, list_seq, kind, project, isDamaged };
}
