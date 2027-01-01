import type { Lease } from "../../../src/native/lease";
import type { Role, RoleEvent } from "../../../src/native/role";
import type { RoleActorOptions } from "../../../src/native/role-actor";
import type { Steady } from "./steady";
import type { OrderLibrary } from "./world";

type Breaks = (library: OrderLibrary) => OrderLibrary;
type Change = (after: Lease, before: Lease, now: number) => Lease;

interface BrokenSteadyClient {
  readonly breaks: Breaks;
  readonly steady: Steady;
  readonly fault: string;
}

const WAKES_EACH_MS = 500;
const SHORT_MS = 5_000;
const NEVER = Number.NEGATIVE_INFINITY;
const NO_ROW = { length: 0, at: NEVER };

const keeps =
  (change: Change): Breaks =>
  (library) => ({
    ...library,
    RoleActor: class extends library.RoleActor {
      protected override step(before: Role, event: RoleEvent, now: number) {
        const { state, ...rest } = super.step(before, event, now);
        const lease = change(state.lease, before.lease, now);
        const at = Math.min(rest.at ?? Number.POSITIVE_INFINITY, now + WAKES_EACH_MS);
        return { ...rest, state: { ...state, lease }, at };
      }
    },
  });

const handsOver =
  (change: (options: RoleActorOptions) => Partial<RoleActorOptions>): Breaks =>
  (library) => ({
    ...library,
    RoleActor: class extends library.RoleActor {
      constructor(options: RoleActorOptions) {
        super({ ...options, ...change(options) });
      }
    },
  });

const hearsBeatsLate: Breaks = (library) => ({
  ...library,
  RoleActor: class extends library.RoleActor {
    readonly #clock: RoleActorOptions["clock"];

    constructor(options: RoleActorOptions) {
      super(options);
      this.#clock = options.clock;
    }

    override on(event: RoleEvent): void {
      if (event.kind === "beat") this.#clock.setTimer(2 * SHORT_MS, () => super.on(event));
      else super.on(event);
    }
  },
});

const looksAgainAfter =
  (ms: number): Change =>
  (after, _, now) => {
    if (after.reads.length > 0 || now - after.lastRead.at < ms) return after;
    const looks = { ...after.looks, question: after.lastCall };
    return { ...after, looks, askedInVain: undefined };
  };

const USUAL = {
  start: "the host wants the role",
  questions: "no questions",
  delay: "at once",
  random: "shortest",
  word: "handled",
} as const;

const LET_GO = { ...USUAL, start: "the host has let the role go" } as const;

export const BROKEN_STEADY_CLIENTS: Readonly<Record<string, BrokenSteadyClient>> = {
  "looks with each heartbeat at a role that the host has given up": {
    breaks: keeps((after) => ({ ...after, looked: { ...after.looked, at: NEVER } })),
    steady: { ...LET_GO, answers: { release: ["done"], read: ["nobody, newest"] } },
    fault: "a slow look goes before its time",
  },
  "looks no more after the 12 minutes at a role that the host has given up": {
    breaks: keeps((after) => ({ ...after, slowLookAfter: undefined })),
    steady: { ...LET_GO, answers: { release: ["done"], read: ["nobody, newest", "nothing"] } },
    fault: "not one slow look goes with a heartbeat that owes it",
  },
  "tells the host each holder of a role that it has given up": {
    breaks: handsOver(({ name, host, send }) => ({
      send: (request, answer) =>
        send(request, (given) => {
          answer(given);
          if (given.result !== "lease" || given.holder === null) return;
          host.tell(name, { kind: "lost", holder: given.holder.session });
        }),
    })),
    steady: { ...LET_GO, answers: { release: ["done"], read: ["another session, higher"] } },
    fault: "the host hears something of a role that it has given up",
  },
  "takes a minute in which it repeated a claim for a quiet one": {
    breaks: keeps((after, before) => {
      const isSameRow = after.streak.length === before.streak.length;
      return isSameRow ? { ...after, streak: before.streak } : after;
    }),
    steady: {
      ...USUAL,
      delay: "a claim after 61 seconds",
      answers: { claim: ["held with an old epoch"], read: ["no lease"], release: ["done"] },
    },
    fault: "claims go on without a pause that grows",
  },
  "claims at once for each hold in doubt": {
    breaks: keeps((after, before, now) => {
      const { claim, known } = after;
      if (known.kind !== "ours" || claim === undefined || claim === before.claim) return after;
      return claim.isAfterLoss ? { ...after, claim: { ...claim, at: now } } : after;
    }),
    steady: {
      ...USUAL,
      questions: "a question each second",
      answers: { claim: ["held anew"], read: ["this process, old"], catchup: ["a page"] },
    },
    fault: "claims go on without a pause that grows",
  },
  "begins the pauses of a pending role anew after each held": {
    breaks: keeps((after) =>
      after.said?.notice.kind === "pending" ? after : { ...after, pendings: NO_ROW }
    ),
    steady: {
      ...USUAL,
      answers: {
        claim: ["held anew"],
        read: ["the process before, old"],
        catchup: ["superseded"],
      },
    },
    fault: "claims go on without a pause that grows",
  },
  "looks again as soon as a look has its answer": {
    breaks: keeps(looksAgainAfter(0)),
    steady: { ...USUAL, answers: { claim: ["held anew"], read: ["this process, newest"] } },
    fault: "read calls go round without a pause",
  },
  "looks each three seconds though nothing asks for it": {
    breaks: keeps(looksAgainAfter(3_000)),
    steady: { ...USUAL, answers: { claim: ["held anew"], read: ["this process, newest"] } },
    fault: "more read calls go than anything has asked for",
  },
  "repeats a release each five seconds": {
    breaks: keeps((after, before, now) => {
      const { release } = after.waits;
      if (release === undefined || release === before.waits.release) return after;
      const wait = { ...release, until: now + SHORT_MS };
      return { ...after, waits: { ...after.waits, release: wait } };
    }),
    steady: { ...USUAL, start: "the host has let the role go", answers: { release: ["nothing"] } },
    fault: "a release without an answer goes again before its pause is over",
  },
  "waits five seconds where the service has named a minute": {
    breaks: keeps((after, before, now) => {
      const { claim } = after.waits;
      if (claim === undefined || claim.tries > 0 || claim === before.waits.claim) return after;
      const wait = { ...claim, until: now + SHORT_MS };
      const rests = { ...after.rests, claim: now + SHORT_MS };
      return { ...after, rests, waits: { ...after.waits, claim: wait } };
    }),
    steady: { ...USUAL, answers: { claim: ["wait a minute"] } },
    fault: "a claim goes in a pause that is named for it",
  },
  "sends the claim of a heartbeat ten seconds later, though no call is out": {
    breaks: hearsBeatsLate,
    steady: {
      ...USUAL,
      start: "the session holds the role, and the rights are new",
      answers: { claim: ["held with an old epoch"], release: ["superseded"] },
    },
    fault: "claims go on without a pause that grows",
  },
  "takes each answer for a step forward, also where none brings the role": {
    breaks: keeps((after, _, now) =>
      after.stillSince === undefined ? after : { ...after, stillSince: now }
    ),
    steady: { ...USUAL, answers: { claim: ["refused in its own name"], read: ["no lease"] } },
    fault: "the host does not hear once, and only once, that the role stands still",
  },
  "gives a message again each time that the host has answered": {
    breaks: handsOver(({ host }) => ({
      host: {
        ...host,
        give: (given) => {
          const again = (): void | Promise<void> => host.give({ ...given, answer: again });
          return again();
        },
      },
    })),
    steady: { ...USUAL, answers: { claim: ["held anew"], catchup: ["a page with a message"] } },
    fault: "the library does not come to rest",
  },
};
