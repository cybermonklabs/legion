import type { RoleClaimAnswer, RoleLeaseRead } from "@legion/contracts/envoy-native";
import type * as LeaseSteps from "../../src/native/lease";
import type { Lease, LeaseCall, LeaseChange } from "../../src/native/lease";
import { ask, hurried, isDue, pause, recall, type Wait } from "../../src/native/wait";

export const LEASE_EVENTS = [
  "want",
  "want after another session",
  "take",
  "take blind",
  "release",
  "hand back",
  "other takes",
  "other releases",
  "earlier process holds",
  "earlier process ends",
  "leases are lost",
  "rights go",
  "rights come",
  "request arrives",
  "request lost",
  "answer arrives",
  "answer lost",
  "told to wait",
  "old request arrives",
  "time",
  "connection",
  "page",
  "receipt of an ended epoch",
  "heartbeat",
  "the program ends",
] as const;

export type LeaseEvent = (typeof LEASE_EVENTS)[number];

const AT_WORK: ReadonlySet<LeaseEvent> = new Set([
  "want",
  "want after another session",
  "take",
  "take blind",
  "heartbeat",
]);
export type LeaseLibrary = typeof LeaseSteps;

const ME = { session: "s1", process: "p1" };
const HEARTBEAT_MS = 90_000;
const NAMED_WAIT_MS = 60_000;
const ARRIVES_AT_LAST_MS = 605_000;
const REST_MS = 18 * 60_000;
const QUIET_AT_LAST_MS = 2 * 60_000;
const FIRST_PENDING_MS = 5_000;
const CALLS_AT_ONCE = 12;
const END_MS = 10_000;
const ASKS_AGAIN_MS = 1_000;
const least = () => 0;

interface Hold {
  readonly session: string;
  readonly process: string;
  readonly epoch: number;
  readonly handedBack: boolean;
}

interface Flight {
  readonly id: number;
  readonly call: LeaseCall;
  readonly isAllowed: boolean;
  readonly word: number;
  readonly sentAt: number;
  readonly answer?: Answer;
  readonly isGone?: boolean;
}

type Answer = RoleClaimAnswer | RoleLeaseRead | { readonly result: "done" };

interface Word {
  readonly kind: "want" | "take" | "release" | "hand_back";
  readonly seen?: number;
  readonly mustWin: boolean;
  readonly isEnded?: boolean;
  readonly wentBlind?: boolean;
  readonly wasHeld?: boolean;
}

interface Told {
  readonly kind: string;
  readonly holder?: string;
}

export interface LeaseWorld {
  readonly now: number;
  readonly lease: Lease;
  readonly wait: Wait | undefined;
  readonly rests: LeaseSteps.Rests;
  readonly calls: number;
  readonly hold: Hold | undefined;
  readonly epoch: number;
  readonly wasHeld: boolean;
  readonly areLeasesGone: boolean;
  readonly hadLoss: boolean;
  readonly over: number | undefined;
  readonly isPassed: boolean;
  readonly mail: number | undefined;
  readonly lastCallAt: number;
  readonly isAllowed: boolean;
  readonly open: Flight | undefined;
  readonly late: readonly Flight[];
  readonly word: Word | undefined;
  readonly words: number;
  readonly names: boolean;
  readonly heardHold: boolean;
  readonly passedEpoch: number | undefined;
  readonly lostEpoch: number | undefined;
  readonly namedEpoch: number | undefined;
  readonly earlierLives: boolean;
  readonly mode: "release" | "hand_back";
  readonly isRefused: boolean;
  readonly told: Told | undefined;
  readonly endedAt: number | undefined;
  readonly passedClaim: number | undefined;
  readonly isExcused: boolean;
  readonly faults: readonly string[];
}

function newLeaseWorld(library: LeaseLibrary): LeaseWorld {
  return {
    now: 0,
    lease: library.newLease(ME),
    wait: undefined,
    rests: { claim: 0, read: 0, release: 0 },
    calls: 0,
    hold: undefined,
    epoch: 0,
    wasHeld: false,
    areLeasesGone: false,
    hadLoss: false,
    over: undefined,
    isPassed: false,
    mail: undefined,
    lastCallAt: 0,
    isAllowed: true,
    open: undefined,
    late: [],
    word: undefined,
    words: 0,
    names: false,
    heardHold: false,
    passedEpoch: undefined,
    lostEpoch: undefined,
    namedEpoch: undefined,
    earlierLives: false,
    mode: "release",
    isRefused: false,
    told: undefined,
    endedAt: undefined,
    passedClaim: undefined,
    isExcused: false,
    faults: [],
  };
}

const failed = (world: LeaseWorld, fault: string): LeaseWorld =>
  world.faults.includes(fault) ? world : { ...world, faults: [...world.faults, fault] };

const isLossWithoutHolder = (notice: LeaseChange["tell"][number]): boolean =>
  notice.kind === "lost" && notice.holder === undefined;

function changed(world: LeaseWorld, change: LeaseChange): LeaseWorld {
  const epoch = numberOf(change.lease.epoch);
  const heldMail = change.mail === undefined ? world.mail : undefined;
  const mail = change.mail === "hold" ? (epoch ?? 0) : heldMail;
  let next: LeaseWorld = { ...world, lease: change.lease, mail };
  const { standing, leaving } = change.lease;
  const isYetToRead = standing !== "held" || leaving !== undefined || change.lease.isClosing;
  if (mail !== epoch && !isYetToRead) {
    next = failed(next, epoch === undefined ? "mail outlives its hold" : "a hold reads no mail");
  }
  if (leaving !== undefined && standing === "lost" && epoch !== world.lostEpoch) {
    next = failed(next, "the receipts before a release go astray");
  }
  if (epoch !== undefined && epoch === world.over && standing !== "lost") {
    next = failed(next, "an epoch that the service has ended is held again");
  }
  for (const notice of change.tell) {
    const { word } = next;
    if (word === undefined || word.kind === "release" || word.kind === "hand_back") {
      next = failed(next, `the host hears ${notice.kind} after its release`);
    }
    if (notice.kind === "held" && next.told?.kind === "held") {
      next = failed(next, "the host hears held twice for one wish");
    }
    if (notice.kind === "not-allowed") next = ended(next);
    const firstWait = (change.lease.claim?.at ?? 0) - next.now;
    if (notice.kind === "pending" && !next.hadLoss && firstWait > FIRST_PENDING_MS) {
      next = failed(next, "a new pending time starts with a long wait");
    }
    const wasReadAsked = next.isPassed && next.open?.call.verb !== "claim";
    if (wasReadAsked && isLossWithoutHolder(notice) && next.word !== undefined) {
      next = { ...next, word: { ...next.word, mustWin: false } };
    }
    next = { ...next, isPassed: false };
    if (notice.kind === "held" && next.word !== undefined) {
      next = { ...next, word: { ...next.word, wasHeld: true } };
    }
    const holder = notice.kind === "lost" ? notice.holder : undefined;
    next = { ...next, told: { kind: notice.kind, ...(holder === undefined ? {} : { holder }) } };
  }
  return next;
}

const ended = (world: LeaseWorld, wasHeld = false): LeaseWorld =>
  world.word === undefined
    ? world
    : { ...world, word: { ...world.word, isEnded: true, wasHeld: wasHeld || world.word.wasHeld } };

function granted(world: LeaseWorld, session: string, process: string): LeaseWorld {
  const epoch = world.epoch + 1;
  const hold = { session, process, epoch, handedBack: false };
  return { ...world, epoch, wasHeld: true, areLeasesGone: false, hold };
}

const ours = (hold: Hold | undefined): Hold | undefined =>
  hold?.session === ME.session && hold.process === ME.process ? hold : undefined;

function holderOf({ session, process, handedBack }: Hold) {
  return {
    session,
    client_instance_id: process,
    holder_state: "live" as const,
    last_seen: 0,
    handed_back: handedBack,
  };
}

function served(world: LeaseWorld, { call, isAllowed }: Flight): [LeaseWorld, Answer] {
  const { hold } = world;
  const mine = ours(hold);
  const isOfOther =
    hold !== undefined && mine === undefined && (hold.session !== ME.session || world.earlierLives);
  if (call.verb === "claim") {
    if (!isAllowed) return [world, { result: "refused", reason: "not_allowed" }];
    if (mine?.handedBack === false) {
      return [world, { result: "held", holder_epoch: BigInt(mine.epoch) }];
    }
    const isForced =
      call.mode === "hard" && (call.seen === undefined || call.seen === BigInt(hold?.epoch ?? 0));
    if (isOfOther && !isForced) {
      return [world, { result: "refused", reason: "held_by_other", holder: holderOf(hold) }];
    }
    const next = granted(world, ME.session, ME.process);
    return [next, { result: "held", holder_epoch: BigInt(next.epoch) }];
  }
  if (call.verb === "read") {
    if (!isAllowed && hold?.session !== ME.session) return [world, { result: "not_allowed" }];
    const holder_epoch = BigInt(hold?.epoch ?? world.epoch);
    if (hold !== undefined)
      return [world, { result: "lease", holder: holderOf(hold), holder_epoch }];
    if (!world.wasHeld || world.areLeasesGone) return [world, { result: "no_lease" }];
    return [world, { result: "lease", holder: null, holder_epoch }];
  }
  if (mine === undefined || BigInt(mine.epoch) !== call.epoch) return [world, { result: "done" }];
  const left = call.mode === "hand_back" ? { ...mine, handedBack: true } : undefined;
  return [{ ...world, hold: left }, { result: "done" }];
}

function arrivedLate(library: LeaseLibrary, before: LeaseWorld, flight: Flight): LeaseWorld {
  const [after, answer] = served(before, flight);
  if (flight.id === before.passedClaim) {
    const claim = answer as Exclude<RoleClaimAnswer, { result: "unavailable" }>;
    const heardIt = { ...after, passedClaim: undefined, open: undefined, wait: undefined };
    return run(
      library,
      changed(heardIt, library.claimAnswered(before.lease, claim, before.now, least))
    );
  }
  const isExcused = after.endedAt !== undefined && after.hold !== before.hold;
  return { ...after, isExcused: before.isExcused || isExcused };
}

function sentCall(library: LeaseLibrary, before: LeaseWorld, call: LeaseCall): LeaseWorld {
  const id = before.calls + 1;
  let world: LeaseWorld = {
    ...before,
    calls: id,
    lastCallAt: before.now,
    lease: library.sent(before.lease, call, before.now),
    wait: ask(id, before.now, least, before.wait),
    open: { id, call, isAllowed: before.isAllowed, word: before.words, sentAt: before.now },
    late: isOnItsWay(before.open) ? [...before.late, before.open] : before.late,
  };
  const { word } = world;
  if (call.verb === "claim" && world.endedAt !== undefined) {
    world = failed(world, "a claim goes after the end of the program");
  }
  const { host, holderBy } = before.lease;
  const isAnswered = host.kind !== "wish" || host.state === "answered";
  if (call.verb === "claim" && holderBy !== undefined && isAnswered) {
    world = failed(world, "a claim goes for a role that has passed on, and the host has not asked");
  }
  if (call.verb === "claim" && call.mode === "hard") {
    const isAsked = word?.kind === "take" && word.seen === numberOf(call.seen);
    if (!isAsked) world = failed(world, "a claim by force goes against a newer word of the host");
    else if (word.isEnded) world = failed(world, "a claim by force goes for a wish that has ended");
    if (call.seen === undefined && word !== undefined) {
      if (word.wentBlind) {
        world = failed(world, "a claim by force without an epoch goes twice for one wish");
      }
      world = { ...world, word: { ...word, wentBlind: true } };
    }
  }
  if (call.verb === "claim" && word?.isEnded && world.told?.kind === "lost") {
    world = failed(world, "a claim goes for a role that the host knows as lost");
  }
  const isNamed = world.names && !world.heardHold;
  if (call.verb === "claim" && call.previous !== undefined && !isNamed) {
    world = failed(world, "a claim names the session before though the role was held since");
  }
  if (call.verb === "claim" && call.previous === undefined && isNamed) {
    world = failed(world, "a claim leaves out the session before though the role was never held");
  }
  if (call.verb === "release") {
    if (Number(call.epoch) === world.lostEpoch) {
      world = failed(world, "a release goes for an epoch that is known as lost");
    }
    const held = ours(world.hold)?.epoch;
    if (held !== undefined && held === world.namedEpoch && held !== Number(call.epoch)) {
      world = failed(world, "a release goes for another epoch than a read has named");
    }
    if (Number(call.epoch) === world.passedEpoch) {
      world = failed(world, "a release goes for an epoch that another holder has ended");
    }
    const wanted = world.isRefused ? "release" : world.mode;
    if (call.mode !== wanted && !isWish(word)) {
      world = failed(world, `the role goes by ${call.mode} and not by ${wanted}`);
    }
  }
  return world;
}

const isWish = (word: Word | undefined) => word?.kind === "want" || word?.kind === "take";

const isOnItsWay = (flight: Flight | undefined): flight is Flight =>
  flight !== undefined && flight.answer === undefined && !flight.isGone;

const numberOf = (epoch: bigint | undefined) => (epoch === undefined ? undefined : Number(epoch));

function run(library: LeaseLibrary, before: LeaseWorld): LeaseWorld {
  let world = before;
  for (let sends = 0; ; ) {
    world = changed(world, library.concluded(world.lease, world.now));
    if (world.open !== undefined && world.lease.open === undefined) {
      const late = isOnItsWay(world.open) ? [...world.late, world.open] : world.late;
      world = { ...world, open: undefined, wait: undefined, late };
    }
    const keeps = library.kept(world.lease, world.now);
    if (keeps !== undefined) {
      const wait = world.wait?.call === undefined ? undefined : world.wait;
      const over = world.lease.standing === "lost" ? world.over : undefined;
      world = changed({ ...world, wait, over }, keeps);
    }
    const { open } = world.lease;
    if (open !== undefined && world.wait !== undefined && !isDue(world.wait, world.now)) {
      return world;
    }
    const next = library.nextCall(world.lease, world.now, true, world.rests);
    const call = open === undefined ? next.call : library.again(open, world.lease, world.now, true);
    if (call === undefined) {
      if (open !== undefined) {
        const late = isOnItsWay(world.open) ? [...world.late, world.open] : world.late;
        world = { ...world, open: undefined, late, lease: { ...world.lease, open: undefined } };
      }
      const { host } = world.lease;
      const isStuck =
        host.kind === "wish" && host.state === "due" && (next.at ?? next.rest) === undefined;
      return isStuck ? failed(world, "a wish is due, and no call will ever go for it") : world;
    }
    sends += 1;
    if (sends > CALLS_AT_ONCE) return failed(world, "calls go round without a pause");
    world = sentCall(library, world, call);
  }
}

function turnedUp(
  world: LeaseWorld,
  before: Lease,
  epoch: number | undefined,
  change: LeaseChange,
  isOfOther: boolean
): LeaseWorld {
  if (isOfOther !== (change.mail === "drop")) {
    return failed(world, "what is owed does not go with the word that another one has the role");
  }
  const isLetGo = world.word?.kind === "release" || world.word?.kind === "hand_back";
  const isKnown = epoch === numberOf(before.epoch) || epoch === world.over;
  const isNew = epoch !== undefined && !isKnown && !world.isRefused;
  return isLetGo && isNew && world.mail !== epoch
    ? failed(world, "an epoch that turns up late goes without the host's open calls")
    : world;
}

function heard(library: LeaseLibrary, world: LeaseWorld, flight: Flight): LeaseWorld {
  const { answer, call, id } = flight;
  if (answer === undefined || world.wait?.call !== id) return world;
  const { lease, now } = world;
  const next: LeaseWorld = { ...world, wait: undefined, open: undefined };
  if (call.verb === "claim") {
    const claim = answer as Exclude<RoleClaimAnswer, { result: "unavailable" }>;
    const isRefused = claim.result === "refused" && claim.reason === "not_allowed";
    const heardHold = next.heardHold || claim.result === "held";
    const known = { ...next, heardHold, isRefused: next.isRefused || isRefused };
    const isOfWish = flight.word === world.words;
    const change = library.claimAnswered(lease, claim, now, least);
    const other =
      claim.result === "refused" && claim.reason === "held_by_other" ? claim.holder : undefined;
    const epoch = claim.result === "held" ? Number(claim.holder_epoch) : undefined;
    const after = turnedUp(
      changed(isOfWish ? ended(known, claim.result === "held") : known, change),
      lease,
      epoch,
      change,
      other !== undefined
    );
    const holder = other?.session;
    return isWish(world.word) &&
      !world.word?.isEnded &&
      holder !== undefined &&
      holder !== ME.session &&
      after.told?.holder !== holder
      ? failed(after, "the host does not hear which session its claim lost to")
      : after;
  }
  if (call.verb === "read") {
    const read = answer as Exclude<RoleLeaseRead, { result: "unavailable" }>;
    const isMine =
      read.result === "lease" &&
      read.holder?.session === ME.session &&
      read.holder.client_instance_id === ME.process;
    const lost = read.result === "no_lease" ? numberOf(lease.epoch) : undefined;
    const rests =
      world.endedAt === undefined ? next.rests : { ...next.rests, read: now + ASKS_AGAIN_MS };
    const known = {
      ...next,
      rests,
      isExcused: false,
      over: lost ?? next.over,
      heardHold: next.heardHold || isMine,
      isRefused: next.isRefused || read.result === "not_allowed",
      lostEpoch: read.result === "no_lease" ? numberOf(lease.epoch) : next.lostEpoch,
      namedEpoch: isMine ? Number(read.holder_epoch) : undefined,
    };
    const change = library.readAnswered(lease, read, now, least);
    const isOfOther = read.result === "lease" && read.holder !== null && !isMine;
    const after = turnedUp(
      changed(known, change),
      lease,
      isMine && !read.holder?.handed_back ? Number(read.holder_epoch) : undefined,
      change,
      isOfOther
    );
    const holder = read.result === "lease" ? read.holder?.session : undefined;
    return world.isPassed &&
      world.endedAt === undefined &&
      isWish(world.word) &&
      holder !== undefined &&
      holder !== ME.session &&
      after.told?.holder !== holder
      ? failed(after, "the host does not hear who has the role that passed on")
      : after;
  }
  return changed(next, library.released(lease, now));
}

function arrived(library: LeaseLibrary, before: LeaseWorld): LeaseWorld {
  const { open } = before;
  if (!isOnItsWay(open)) return before;
  const [world, answer] = served(before, open);
  return run(library, { ...world, open: { ...open, answer } });
}

function paged(library: LeaseLibrary, world: LeaseWorld): LeaseWorld {
  const { lease, hold } = world;
  const { epoch } = lease;
  if (epoch === undefined || lease.standing !== "held" || lease.leaving !== undefined) return world;
  if (!world.isAllowed) {
    const over = Number(epoch);
    return changed({ ...world, isRefused: true, over }, library.notAllowed(lease));
  }
  const mine = ours(hold);
  const isMine = mine !== undefined && !mine.handedBack && BigInt(mine.epoch) === epoch;
  return isMine ? world : epochEnded(library, world);
}

function epochEnded(library: LeaseLibrary, before: LeaseWorld): LeaseWorld {
  const { lease, hold, now } = before;
  const lostEpoch = numberOf(lease.epoch);
  const world = { ...before, lostEpoch, over: lostEpoch ?? before.over };
  if (hold === undefined && world.areLeasesGone) {
    return changed(world, library.claimAgain(lease, now, least));
  }
  const change = library.superseded(lease, now);
  if (lease.leaving !== undefined) return changed(world, change);
  const { open } = world;
  const isDropped = open !== undefined && change.lease.open === undefined;
  const left = isDropped
    ? {
        open: undefined,
        wait: undefined,
        late: isOnItsWay(open) ? [...world.late, open] : world.late,
      }
    : {};
  const over = Number(lease.epoch);
  return changed({ ...world, ...left, isPassed: true, over, passedEpoch: over }, change);
}

const isFree = ({ hold, earlierLives }: LeaseWorld) =>
  hold === undefined || ours(hold) !== undefined || (hold.session === ME.session && !earlierLives);

function leaseEvent(
  library: LeaseLibrary,
  before: LeaseWorld,
  event: LeaseEvent
): LeaseWorld | undefined {
  const { lease, now, hold, open } = before;
  const { endedAt } = before;
  if (endedAt !== undefined && AT_WORK.has(event)) return undefined;
  const isTooLate = endedAt !== undefined && now >= endedAt + END_MS / 2;
  const isExcused = before.isExcused || isTooLate;
  const spoken = (word: Word, next: Lease): LeaseWorld =>
    run(library, { ...before, word, words: before.words + 1, lease: next, told: undefined });
  switch (event) {
    case "want": {
      const mustWin = isFree(before) && before.isAllowed;
      return spoken({ kind: "want", mustWin }, library.want(lease, now));
    }
    case "want after another session": {
      const word: Word = { kind: "want", mustWin: isFree(before) && before.isAllowed };
      const lease = library.want(before.lease, now, "s0");
      const next = {
        ...before,
        word,
        words: before.words + 1,
        lease,
        told: undefined,
        names: true,
      };
      return run(library, next);
    }
    case "take": {
      if (hold === undefined) return undefined;
      const word: Word = { kind: "take", seen: hold.epoch, mustWin: before.isAllowed };
      return spoken(word, library.take(lease, BigInt(hold.epoch)));
    }
    case "take blind":
      return spoken({ kind: "take", mustWin: false }, library.take(lease, undefined));
    case "release":
    case "hand back": {
      if (before.word === undefined) return undefined;
      const mode = event === "release" ? "release" : "hand_back";
      const left = library.giveUp(lease, mode);
      const isLost = lease.epoch !== undefined && numberOf(lease.epoch) === before.lostEpoch;
      const isRight = left.leaving === undefined || left.standing === (isLost ? "lost" : "held");
      const isHeld = ours(hold)?.handedBack === false && hold?.epoch === before.namedEpoch;
      const isForgotten = isHeld && library.isGone(left);
      const astray = isRight ? before : failed(before, "the receipts before a release go astray");
      const heard = isForgotten
        ? failed(astray, "a role that a read has named is forgotten")
        : astray;
      return run(library, {
        ...heard,
        mode,
        isPassed: false,
        word: { kind: mode, mustWin: false },
        words: before.words + 1,
        lease: left,
        told: undefined,
      });
    }
    case "other takes": {
      const word = before.word && { ...before.word, mustWin: false };
      return { ...granted(before, hold?.session === "s2" ? "s3" : "s2", "x"), word };
    }
    case "other releases":
      return hold === undefined || hold.session === ME.session
        ? undefined
        : { ...before, hold: undefined };
    case "earlier process holds": {
      if (hold !== undefined) return undefined;
      const word = before.word && { ...before.word, mustWin: false };
      return { ...granted(before, ME.session, "p0"), word, earlierLives: true };
    }
    case "earlier process ends":
      return before.earlierLives ? { ...before, earlierLives: false } : undefined;
    case "leases are lost":
      if (hold === undefined) return undefined;
      return { ...before, hold: undefined, areLeasesGone: true, hadLoss: true };
    case "rights go":
    case "rights come": {
      const isAllowed = event === "rights come";
      if (before.isAllowed === isAllowed) return undefined;
      const isAskedAgain = isWish(before.word) && before.told?.kind === "not-allowed";
      const word: Word | undefined = isAskedAgain
        ? { kind: "want", mustWin: false }
        : before.word && { ...before.word, mustWin: false };
      const late = isOnItsWay(open) ? [open] : [];
      return run(library, {
        ...before,
        word,
        isAllowed,
        isRefused: false,
        passedClaim: undefined,
        wait: undefined,
        open: undefined,
        late: [...before.late, ...late],
        lease: library.rightsChanged(lease, now),
      });
    }
    case "request arrives":
      return isOnItsWay(open) ? arrived(library, before) : undefined;
    case "request lost":
      return isOnItsWay(open)
        ? { ...before, isExcused, open: { ...open, isGone: true } }
        : undefined;
    case "answer arrives":
      return open?.answer === undefined || open.isGone
        ? undefined
        : run(library, heard(library, before, open));
    case "answer lost":
      return open?.answer === undefined || open.isGone
        ? undefined
        : { ...before, isExcused, open: { ...open, isGone: true } };
    case "told to wait":
      return !isOnItsWay(open) || before.wait === undefined
        ? undefined
        : run(library, {
            ...before,
            open: { ...open, isGone: true },
            wait: pause(NAMED_WAIT_MS, now, least, before.wait),
            lease: library.putOff(lease, now),
            rests: { ...before.rests, [open.call.verb]: now + NAMED_WAIT_MS },
          });
    case "old request arrives": {
      const [first, ...late] = before.late;
      return first === undefined ? undefined : arrivedLate(library, { ...before, late }, first);
    }
    case "time": {
      const at = nextDue(library, before);
      return at === undefined ? undefined : run(library, { ...before, now: at });
    }
    case "connection":
      return run(library, {
        ...before,
        wait: before.wait && recall(before.wait, now),
        lease: library.connected(lease, now),
      });
    case "page":
      return run(library, paged(library, before));
    case "receipt of an ended epoch":
      return lease.epoch === undefined || ours(hold)?.epoch === Number(lease.epoch)
        ? undefined
        : run(library, epochEnded(library, before));
    case "heartbeat":
      return run(library, { ...before, lease: library.heartbeat(lease, now) });
    case "the program ends": {
      if (before.word === undefined || before.endedAt !== undefined) return undefined;
      const left = library.closing(lease);
      const isPassed =
        open?.call.verb === "claim" && library.again(open.call, left, now, true)?.verb === "read";
      const claim = isPassed && !open.isGone ? open : undefined;
      return run(library, {
        ...before,
        endedAt: now,
        passedClaim: claim?.id,
        open: isPassed ? undefined : open,
        wait: isPassed ? undefined : before.wait && hurried(before.wait, now),
        late: claim === undefined ? before.late : [...before.late, { ...claim, answer: undefined }],
        lease: left,
      });
    }
  }
}

function nextDue(
  library: LeaseLibrary,
  { lease, wait, now, rests }: LeaseWorld
): number | undefined {
  const due: number[] = [];
  if (lease.holderBy !== undefined) due.push(lease.holderBy);
  if (lease.open === undefined) {
    const { at, rest } = library.nextCall(lease, now, true, rests);
    for (const time of [at, rest]) if (time !== undefined) due.push(time);
  } else if (wait !== undefined) due.push(wait.until);
  const at = Math.min(...due);
  return Number.isFinite(at) ? Math.max(at, now) : undefined;
}

function atRest(library: LeaseLibrary, before: LeaseWorld): LeaseWorld {
  let world = before;
  const { endedAt } = world;
  const isEnding = endedAt !== undefined;
  const until = isEnding ? endedAt + END_MS : world.now + REST_MS;
  let beatAt = isEnding ? until : world.now + HEARTBEAT_MS;
  let calls = 0;
  for (let step = 0; step < 400; step += 1) {
    while (world.open !== undefined && !world.open.isGone && calls < 200) {
      calls += 1;
      if (world.open.answer === undefined) world = arrived(library, world);
      if (world.open?.answer !== undefined) world = run(library, heard(library, world, world.open));
    }
    const arrivals = world.late.map(({ sentAt }) => sentAt + ARRIVES_AT_LAST_MS);
    const at = Math.min(nextDue(library, world) ?? until, beatAt, ...arrivals, until);
    if (at >= until) break;
    world = { ...world, now: at };
    for (const flight of world.late) {
      if (flight.sentAt + ARRIVES_AT_LAST_MS <= at) world = served(world, flight)[0];
    }
    const late = world.late.filter(({ sentAt }) => sentAt + ARRIVES_AT_LAST_MS > at);
    world = { ...world, late };
    if (at === beatAt) {
      beatAt += HEARTBEAT_MS;
      world = paged(library, { ...world, lease: library.heartbeat(world.lease, at) });
    }
    world = run(library, world);
  }
  if (calls >= 200) return failed(world, "calls never end");
  if (isEnding) return judgedAtTheEnd(world, until);
  const isOver = !isWish(world.word) || world.told?.kind === "lost";
  const isQuiet = until - world.lastCallAt >= QUIET_AT_LAST_MS;
  return judged(
    isOver && !isQuiet ? failed(world, "the looks for a role that nobody wants never end") : world
  );
}

function judgedAtTheEnd(world: LeaseWorld, until: number): LeaseWorld {
  const { word, hold, lease, rests } = world;
  const mine = ours(hold)?.handedBack === false ? hold : undefined;
  const isToldToWait = Math.max(rests.read, rests.release) >= until;
  if (mine === undefined || world.isExcused || isToldToWait) return world;
  if (word?.kind === "release" || word?.kind === "hand_back") {
    return failed(world, "a role that the host gave up is still held after the end");
  }
  const isHeld = lease.standing === "held" && lease.epoch !== undefined;
  return isHeld ? world : failed(world, "the end does not know the epoch that the session holds");
}

function judged(world: LeaseWorld): LeaseWorld {
  const { word, told, hold, lease } = world;
  const mine = ours(hold)?.handedBack === false ? hold : undefined;
  if (word === undefined || word.kind === "release" || word.kind === "hand_back") {
    return mine === undefined ? world : failed(world, "a role that the host gave up is still held");
  }
  if (mine !== undefined) {
    if (told !== undefined && told.kind !== "held") {
      return failed(world, `the session holds the role, and the host has heard ${told.kind}`);
    }
    if (!word.isEnded) return failed(world, "no claim that carries the wish was answered");
    return lease.epoch === BigInt(mine.epoch) ? world : failed(world, "the epoch differs");
  }
  if (word.kind === "take" && word.seen === undefined && !word.wentBlind && world.isAllowed) {
    return failed(world, "the host claims by force, and no such claim goes");
  }
  if (word.mustWin) return failed(world, "nobody came between, and the session has no role");
  if (told === undefined) return failed(world, "the wish has no end that the host has heard");
  if (told.kind === "held")
    return failed(world, "the host has heard held, and the role is not ours");
  if (!world.isAllowed) {
    return told.kind === "pending"
      ? failed(world, "the host waits for a role that its rights do not reach")
      : world;
  }
  if (told.kind === "pending") {
    return world.earlierLives && hold?.process === "p0"
      ? world
      : failed(world, "the role is pending for no process");
  }
  if (told.kind !== "lost")
    return failed(world, `the role is allowed, and the word is ${told.kind}`);
  if (!word.isEnded && !word.wentBlind) {
    return failed(world, "no claim that carries the wish was answered");
  }
  return told.holder === undefined && !word.wasHeld
    ? failed(world, "the wish ends in a loss that names nobody")
    : world;
}

export function leaseOrder(library: LeaseLibrary, events: readonly LeaseEvent[]): LeaseWorld {
  let world = newLeaseWorld(library);
  for (const event of events) world = leaseEvent(library, world, event) ?? world;
  return atRest(library, world);
}

export interface LeaseSearch {
  readonly states: number;
  readonly orders: number;
  readonly found: ReadonlyMap<string, readonly LeaseEvent[]>;
}

const HELD: readonly LeaseEvent[] = ["want", "request arrives", "answer arrives"];
const STARTS: readonly (readonly LeaseEvent[])[] = [
  [],
  HELD,
  [...HELD, "connection"],
  [...HELD, "other takes"],
  [...HELD, "other takes", "page"],
  [...HELD, "connection", "leases are lost", "request arrives", "page"],
  ["earlier process holds", ...HELD],
];

export function searchLeaseOrders(library: LeaseLibrary, depth: number): LeaseSearch {
  const found = new Map<string, readonly LeaseEvent[]>();
  const seen = new Set<string>();
  let front = STARTS.map((events) => {
    let world = newLeaseWorld(library);
    for (const event of events) world = leaseEvent(library, world, event) ?? world;
    return { world, events };
  });
  let orders = 0;
  for (let level = 1; level <= depth; level += 1) {
    const next: typeof front = [];
    for (const { world, events } of front) {
      for (const event of LEASE_EVENTS) {
        const after = leaseEvent(library, world, event);
        if (after === undefined) continue;
        orders += 1;
        const key = keyOf(after);
        if (seen.has(key)) continue;
        seen.add(key);
        const order = [...events, event];
        const { faults } = atRest(library, after);
        for (const fault of faults) if (!found.has(fault)) found.set(fault, order);
        if (after.faults.length === 0) next.push({ world: after, events: order });
      }
    }
    front = next;
  }
  return { states: seen.size, orders, found };
}

function keyOf(world: LeaseWorld): string {
  const { now, epoch } = world;
  const { calls: _, lastCallAt: __, ...rest } = world;
  const age = (at: number) => (Number.isFinite(at) ? Math.max(-900, (at - now) / 1_000) : "never");
  return JSON.stringify(rest, (name, value) => {
    if (typeof value === "bigint") return epoch - Number(value);
    if (name === "epoch" || name === "seen" || name === "over" || name === "mail") {
      return typeof value === "number" ? epoch - value : value;
    }
    if (name === "word" && typeof value === "number") return world.words - value;
    if (name === "id" || name === "call" || name === "since" || name === "words") {
      return typeof value === "number" ? undefined : value;
    }
    if (name === "at" || name === "until" || name === "holderBy" || /At$/.test(name)) {
      return typeof value === "number" ? age(value) : value;
    }
    return name === "now" ? undefined : value;
  });
}
