import type { RoleAnswer, RoleRequest } from "../../../src/native/role";

export type Verb = RoleRequest["verb"];

export interface Flight {
  readonly id: number;
  readonly request: RoleRequest;
  readonly answer: (answer: RoleAnswer) => void;
  readonly sentAt: number;
  readonly isAllowed: boolean;
  readonly connection: number;
  readonly word: number;
  isOpen: boolean;
  isLost: boolean;
  isServed: boolean;
  isSettled: boolean;
  isPutOff: boolean;
  putOffAfter?: number;
  isSlowLook: boolean;
  served: RoleAnswer | undefined;
  servedAt?: number;
  turn?: number;
}

const HOLDING: readonly Verb[] = ["claim", "read", "release"];
const OPEN_MS = 5_000;
const SETTLES_MS = 5_000;
const SETTLES_AT_END_MS = 10_000;

export const asksWho = ({ request }: Flight): boolean => HOLDING.includes(request.verb);

export const epochOf = ({ request }: Flight): bigint | undefined =>
  "holder_epoch" in request.request ? request.request.holder_epoch : undefined;

export class Calls {
  readonly all: Flight[] = [];
  connection = 0;
  turns = 0;

  sent(
    request: RoleRequest,
    answer: Flight["answer"],
    facts: Pick<Flight, "sentAt" | "isAllowed" | "word" | "isLost">
  ): Flight {
    const flight: Flight = {
      ...facts,
      id: this.all.length + 1,
      request,
      answer,
      connection: this.connection,
      isOpen: true,
      isServed: false,
      isSettled: false,
      isPutOff: false,
      isSlowLook: false,
      served: undefined,
    };
    this.all.push(flight);
    return flight;
  }

  isHere(flight: Flight): boolean {
    return flight.isOpen && flight.connection === this.connection;
  }

  of(verb: Verb): Flight[] {
    return this.all.filter(({ request }) => request.verb === verb);
  }

  first(verb: Verb): Flight | undefined {
    return this.of(verb).find((flight) => this.isHere(flight) && !flight.isLost);
  }

  newest(verb: Verb): Flight | undefined {
    return this.of(verb)
      .filter((flight) => this.isHere(flight) && !flight.isLost)
      .at(-1);
  }

  isNewest(flight: Flight): boolean {
    return !this.of(flight.request.verb).some(
      ({ id, connection }) => id > flight.id && connection === flight.connection
    );
  }

  hasGone(verb: Verb, epoch: bigint): boolean {
    return this.of(verb).some((flight) => epochOf(flight) === epoch);
  }

  isOnItsWay({ isServed, isSettled }: Flight): boolean {
    return !isServed && !isSettled;
  }

  isAskedAfter({ sentAt: claimedAt }: Flight, margin = SETTLES_MS): boolean {
    return this.#isAsked(({ sentAt }) => sentAt - claimedAt >= margin);
  }

  isWaiting(claim: Flight): boolean {
    const { isPutOff, putOffAfter = Number.POSITIVE_INFINITY } = claim;
    const isAsked = this.isAskedAfter(claim) || this.#isAsked(({ id }) => id > putOffAfter);
    return (this.isHere(claim) || isPutOff) && !isAsked;
  }

  #isAsked(isLater: (read: Flight) => boolean): boolean {
    return this.of("read").some((read) => {
      const isAnswered = read.served !== undefined && read.isSettled && !read.isPutOff;
      return isAnswered && isLater(read);
    });
  }

  areClaimsSettled(): boolean {
    return this.of("claim").every((claim) => claim.isSettled || this.isAskedAfter(claim));
  }

  canStillWin(): boolean {
    const isOver = (claim: Flight) =>
      (claim.isSettled && !claim.isPutOff) || this.isAskedAfter(claim, SETTLES_AT_END_MS);
    return !this.of("claim").every(isOver);
  }

  oldClaim(): Flight | undefined {
    return this.of("claim").find((flight) => this.isOnItsWay(flight) && !this.isHere(flight));
  }

  busyUntil(): number {
    const open = this.all.filter((flight) => asksWho(flight) && this.isHere(flight));
    return Math.max(0, ...open.map(({ sentAt }) => sentAt + OPEN_MS));
  }
}
