import type { SessionRequest } from "../../../src/native/session";
import { SESSION } from "../session-judge/context";
import { gapName } from "../session-judge/host";
import type {
  Delivery,
  Entry as ServiceEntry,
  ServiceState,
  StoredList,
} from "../session-mail/types";
import { ranked } from "./ranked";
import { attemptOf, isAfterWaits, pastOf, sessionOf, toldSince } from "./step-known";
import type { World } from "./world";

const UNANSWERED_MS = 5_000;
const REQUEST_ID_BYTES = 50;

const text = new TextDecoder();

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
 * - What only 72 hours can show: when the service wrote a record, a list or a copy, and when the log took one in.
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
  const gaps = new Set(gapsAbout(world));
  const isGapOpen = (name: string) => !isHealing || gaps.has(name);
  return ranked(
    [
      sessionOf(world),
      state.attempts.map((attempt) => attemptOf(attempt, state, world.now)),
      waysOf(world, calls, isHealing),
      serviceOf(world, entries, isHealing),
      {
        topics: host.topics,
        at: host.at,
        open: host.open.map(({ name }) => name),
        changes: host.changes,
        handled: [...host.handled].filter(matters).sort(),
        refused: [...host.refused].filter(matters).sort(),
        gaps: [...host.gaps].filter(isGapOpen).sort(),
        gapStores: [...host.gapStores].sort(),
        hasProjects: host.projectRecord !== undefined,
        pathChangeSaved: host.pathChangeSaved,
        wish: [...host.wish].sort(),
        isAsked: host.isAsked,
        knowsNoList: host.knowsNoList,
        isGone: host.isGone,
      },
      [world.late.next, world.late.save?.news, world.late.save?.asked, world.late.isAsked],
      host.changes.map(({ id }) => world.askedAt.get(id)),
      heardRefusal(world, calls),
      [host.modes, world.copies.flatMap(({ id, mode }) => (mode && matters(id) ? [id] : []))],
      world.state.saving?.id === world.late.failed?.id && world.late.failed?.asked,
      [world.program, world.level, world.link !== undefined, world.beatBy, world.canJudgeTopics],
      world.ended,
      [world.heardStore, world.leftStores],
      isHealing
        ? world.isOwedALoss()
        : [
            world.old?.level,
            world.restored,
            world.lostFromLog,
            [...world.heldModes.keys()],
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

/** @internal The refusal that can have a second answer, as the library knows it. */
function heardRefusal(
  { heardRefusal: way, now, state }: World,
  calls: ReadonlyMap<number, string>
): unknown {
  if (way === undefined || way.kind === "live" || way.verb === "heartbeat") return undefined;
  return calls.get(way.call) ?? [requestOf(way.request), pastOf(way.call, state, now)];
}

function gapsAbout(world: World): readonly string[] {
  const gaps = world.own.plain.records.sessions.get(SESSION)?.gaps ?? [];
  const { state } = world;
  const { row, mailbox, attempts } = state;
  return [
    ...gaps,
    ...mailbox.savedGaps,
    ...mailbox.confirmedGaps,
    ...attempts.flatMap((one) => (one.kind === "receipt" ? one.request.gaps : [])),
    ...row.entries.flatMap(({ item }) => ("gap" in item ? [item.gap] : [])),
    ...state.follows.news.flatMap(({ news }) => news.gap ?? []),
  ].map(gapName);
}

/** @internal The place of the session, or 0 while the service has not looked at a restored mailbox yet: until then its
 * record still counts in the numbers of the mailbox before. */
function placeOf({ records, mailboxes }: ServiceState): bigint {
  const record = records.sessions.get(SESSION);
  return record?.mailbox_id === mailboxes.id ? record.place.seq : 0n;
}

function waysOf(world: World, calls: ReadonlyMap<number, string>, isHealing: boolean): unknown {
  const { state, link, own, ways, judge } = world;
  const { pending, asked } = own.plain;
  const about = (way: World["ways"][number]): unknown => {
    if (way.kind === "live") return "live";
    if (way.verb !== "heartbeat")
      return calls.get(way.call) ?? [requestOf(way.request), pastOf(way.call, state, world.now)];
    const { connection, list, pages, receipts } = way.fence;
    return [
      connection === state.version,
      list.answeredCall === state.follows.answeredCall,
      toldSince(state.follows, list.savedNews),
      receipts === state.receipts,
      isAfterWaits(state, pages, world.now),
      judge.beatText(way.call),
    ];
  };
  const sentOf = (way: Exclude<World["ways"][number], { readonly kind: "live" }>) =>
    asked[way.asked]?.at;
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
  { link, own }: World,
  entries: readonly ServiceEntry[],
  isHealing: boolean
): unknown {
  const {
    asked: _asked,
    output: _output,
    notices: _notices,
    presences: _presences,
    pending: _pending,
    serial: _serial,
    connectionSerial: _connectionSerial,
    noticeSerial: _noticeSerial,
    writeSerial: _writeSerial,
    gapSerial: _gapSerial,
    order: _order,
    log: { last: log_last, lists, entries: logEntries, ...log },
    records: { sessions, lists: saved, ...records },
    mailboxes: { entries: _entries, ...mailboxes },
    fanout,
    connections,
    ...others
  } = own.plain;
  const record = sessions.get(SESSION);
  const place = placeOf(own.plain);
  const matters = (seq: bigint) => !isHealing || seq > place;
  return [
    others,
    {
      ...log,
      log_last,
      list: listOf(lists.get(SESSION)),
      entries: logEntries.map((entry) =>
        entry.kind === "list"
          ? { ...entry, entry: listOf(entry.entry), storedAt: undefined }
          : {
              ...entry,
              message: {
                ...entry.message,
                body: undefined,
                first_at: undefined,
                ...writtenIn(entry.message),
              },
            }
      ),
    },
    { ...records, list: listOf(saved.get(SESSION)) },
    { ...fanout, rows: [...fanout.rows].map(([session, row]) => [session, listOf(row)]) },
    record && { ...record, writtenAt: undefined, told: record.told.filter(matters) },
    mailboxes,
    entries.map(entryInMailbox),
    link && connectionOf(connections[link.name]),
  ];
}

function listOf(stored: StoredList | undefined): unknown {
  return (
    stored && {
      ...stored,
      count: `${stored.count}`,
      writtenAt: undefined,
      scope: undefined,
      ...writtenIn(stored),
    }
  );
}

/** @internal The place among all writes, which are only compared with each other. */
function writtenIn({ since }: { readonly since: number }) {
  return { since: undefined, "since@writes": BigInt(since) };
}

function connectionOf(connection: ServiceState["connections"][string] | undefined): unknown {
  if (connection === undefined) return undefined;
  const {
    session: _session,
    program: _program,
    rights: _rights,
    liveAt: _liveAt,
    ...rest
  } = connection;
  return rest;
}

function entryInMailbox(entry: ServiceEntry): unknown {
  if (entry.type === "gap") return entry;
  const { copy, message, ...rest } = entry;
  const { message_id, before, list_seq, kind } = copy;
  const { project, isDamaged } = message;
  return { ...rest, message_id, before, list_seq, kind, project, isDamaged };
}
