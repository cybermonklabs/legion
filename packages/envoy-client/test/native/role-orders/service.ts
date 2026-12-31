import type {
  RoleCatchupAnswer,
  RoleClaimAnswer,
  RoleClaimRequest,
  RoleEndAnswer,
  RoleLeaseHolder,
  RoleLeaseRead,
  RoleMailCopy,
  RoleReleaseRequest,
} from "@legion/contracts/envoy-native";
import type { RoleAnswer, RoleRequest } from "../../../src/native/role";
import { envelopeText } from "../envelope-text";

export const ROLE = { role: "reviewer", project: "ACME" };
export const ME = { session: "s1", process: "p1" };
export const HOLDS_IT: RoleLeaseHolder = {
  session: ME.session,
  client_instance_id: ME.process,
  holder_state: "live",
  last_seen: 0,
  handed_back: false,
};
export const FIRST_EPOCH = 1_800_000_000_000_000n;

const MESSAGE: RoleMailCopy = {
  copy: "m1",
  seq: 1n,
  first_at: 1,
  repeat: false,
  publication_digest: "d",
  origin_subject: "o",
  origin_project: ROLE.project,
  body: envelopeText("m1"),
};

export interface Hold {
  readonly session: string;
  readonly process: string;
  readonly epoch: bigint;
  readonly handedBack: boolean;
  readonly at: number;
  readonly isLate: boolean;
}

export const isMine = (holder: { readonly session: string; readonly process: string }): boolean =>
  holder.session === ME.session && holder.process === ME.process;

export class RoleService {
  hold: Hold | undefined;
  epoch = FIRST_EPOCH;
  isAllowed = true;
  isEarlierProcessLive = false;
  hasMessage = true;
  #wasHeld = false;
  #areLeasesGone = false;
  #lastRow = FIRST_EPOCH;
  #lastOfOurs: Hold | undefined;
  granted: readonly Hold[] = [];
  caller = ME;

  get past(): readonly boolean[] {
    return [this.#wasHeld, this.#areLeasesGone];
  }

  get lastOfOurs(): Hold | undefined {
    return this.#lastOfOurs;
  }

  get before(): Hold | undefined {
    return this.granted.filter(({ epoch }) => epoch < this.#lastRow).at(-1);
  }

  get ours(): Hold | undefined {
    const { hold, caller } = this;
    return hold?.session === caller.session && hold.process === caller.process ? hold : undefined;
  }

  get isFree(): boolean {
    const { hold } = this;
    return hold === undefined || this.ours !== undefined || !this.isLive(hold);
  }

  protected isLive(hold: Hold): boolean {
    return hold.session !== this.caller.session || this.isEarlierProcessLive;
  }

  protected holderOf({ session, process, handedBack }: Hold): RoleLeaseHolder {
    return {
      session,
      client_instance_id: process,
      holder_state: "live",
      last_seen: 0,
      handed_back: handedBack,
    };
  }

  grant(session: string, process: string, at: number, isLate = false): void {
    this.epoch += 1n;
    this.#lastRow = this.epoch;
    this.hold = { session, process, epoch: this.epoch, handedBack: false, at, isLate };
    if (this.ours !== undefined) this.#lastOfOurs = this.hold;
    this.granted = [...this.granted.slice(-2), this.hold];
    this.#wasHeld = true;
    this.#areLeasesGone = false;
  }

  loseLeases(): void {
    this.hold = undefined;
    this.#areLeasesGone = true;
  }

  restore(hold: Hold): void {
    this.hold = hold;
    this.#lastRow = hold.epoch;
    this.#wasHeld = true;
    this.#areLeasesGone = false;
  }

  answer(request: RoleRequest, isAllowed: boolean, now: number, isLate: boolean): RoleAnswer {
    switch (request.verb) {
      case "claim":
        return this.#claim(request.request, isAllowed, now, isLate);
      case "read":
        return this.#read(isAllowed);
      case "release":
        return this.#release(request.request);
      case "catchup":
        return this.#page(request.request.holder_epoch, isAllowed);
      default: {
        const refusal = this.#refusal(request.request.holder_epoch);
        if (refusal !== undefined) return { result: refusal };
        this.hasMessage = false;
        return { result: "done" };
      }
    }
  }

  #refusal(epoch: bigint): Exclude<RoleEndAnswer["result"], "done" | "unavailable"> | undefined {
    const { ours, hold } = this;
    if (ours !== undefined && !ours.handedBack && ours.epoch === epoch) return undefined;
    return hold === undefined && this.#areLeasesGone ? "claim_again" : "superseded";
  }

  #claim(
    { mode, if_epoch, previous_session_id }: RoleClaimRequest,
    isAllowed: boolean,
    now: number,
    isLate: boolean
  ): RoleClaimAnswer {
    const { hold, ours } = this;
    if (!isAllowed) return { result: "refused", reason: "not_allowed" };
    if (ours?.handedBack === false) return { result: "held", holder_epoch: ours.epoch };
    const isForced = mode === "hard" && (if_epoch === undefined || if_epoch === hold?.epoch);
    const isPrevious =
      hold?.session === previous_session_id && hold?.process === this.caller.process;
    if (hold !== undefined && !this.isFree && !isForced && !isPrevious) {
      return { result: "refused", reason: "held_by_other", holder: this.holderOf(hold) };
    }
    this.grant(this.caller.session, this.caller.process, now, isLate);
    return { result: "held", holder_epoch: this.epoch };
  }

  #read(isAllowed: boolean): RoleLeaseRead {
    const { hold } = this;
    if (!isAllowed && hold?.session !== this.caller.session) return { result: "not_allowed" };
    if (hold !== undefined) {
      return { result: "lease", holder: this.holderOf(hold), holder_epoch: hold.epoch };
    }
    if (!this.#wasHeld || this.#areLeasesGone) return { result: "no_lease" };
    return { result: "lease", holder: null, holder_epoch: this.#lastRow };
  }

  #release({ holder_epoch, mode }: RoleReleaseRequest): RoleEndAnswer {
    const refusal = this.#refusal(holder_epoch);
    if (refusal !== undefined) return { result: refusal };
    const { ours } = this;
    this.hold =
      mode === "hand_back" && ours !== undefined ? { ...ours, handedBack: true } : undefined;
    return { result: "done" };
  }

  #page(epoch: bigint, isAllowed: boolean): RoleCatchupAnswer {
    if (!isAllowed) return { result: "not_allowed" };
    const refusal = this.#refusal(epoch);
    if (refusal !== undefined) return { result: refusal };
    const copies = this.hasMessage ? [MESSAGE] : [];
    return { result: "page", next: 1n, more: false, gap_at: null, copies };
  }
}
