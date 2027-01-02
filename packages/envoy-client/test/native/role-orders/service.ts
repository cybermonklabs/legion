import type {
  RoleCatchupAnswer,
  RoleClaimAnswer,
  RoleClaimRequest,
  RoleEndAnswer,
  RoleHolderState,
  RoleLeaseHolder,
  RoleLeaseRead,
  RoleMailCopy,
  RoleReleaseRequest,
} from "@legion/contracts/envoy-native";
import type { RoleAnswer, RoleRequest } from "../../../src/native/role";
import { envelopeText } from "../envelope-text";

export const ROLE = { role: "reviewer", project: "ACME" };
export const ME = { session: "s1", process: "p1" };
export const HAND_BACK_FREES_MS = 300_000;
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
  #hold: Hold | undefined;
  #changes = 0;
  #lastOfOthers = 0;
  epoch = FIRST_EPOCH;
  isAllowed = true;
  isEarlierProcessLive = false;
  otherState: RoleHolderState = "live";
  hasMessage = true;
  #wasHeld = false;
  #areLeasesGone = false;
  #lastRow = FIRST_EPOCH;
  #lastOfOurs: Hold | undefined;
  granted: readonly Hold[] = [];
  caller = ME;
  readonly hidden = new Set<string>();

  get hold(): Hold | undefined {
    return this.#hold;
  }

  set hold(hold: Hold | undefined) {
    this.#changes += 1;
    if (this.#hold !== undefined && this.ours === undefined) this.#lastOfOthers = this.#changes;
    this.#hold = hold;
  }

  get changes(): number {
    return this.#changes;
  }

  hasHadOther(since: number): boolean {
    return (this.#hold !== undefined && this.ours === undefined) || this.#lastOfOthers > since;
  }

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

  holdAt(now: number): Hold | undefined {
    const { hold } = this;
    return hold?.handedBack && now - hold.at >= HAND_BACK_FREES_MS ? undefined : hold;
  }

  isFree(now: number, previous?: string): boolean {
    const hold = this.holdAt(now);
    if (hold === undefined || this.ours !== undefined) return true;
    const goesOn = hold.session === previous && hold.process === this.caller.process;
    return goesOn || this.stateOf(hold) !== "live";
  }

  stateOf({ session, process }: Hold): RoleHolderState {
    if (session !== this.caller.session) return this.otherState;
    return process === this.caller.process || this.isEarlierProcessLive ? "live" : "gone";
  }

  #holderOf(hold: Hold): RoleLeaseHolder {
    return {
      session: hold.session,
      client_instance_id: hold.process,
      holder_state: this.stateOf(hold),
      last_seen: 0,
      handed_back: hold.handedBack,
    };
  }

  grant(session: string, process: string, at: number, isLate = false): void {
    this.epoch += 1n;
    this.#lastRow = this.epoch;
    this.hold = { session, process, epoch: this.epoch, handedBack: false, at, isLate };
    if (session !== this.caller.session) this.otherState = "live";
    if (this.ours !== undefined) this.#lastOfOurs = this.hold;
    this.granted = [...this.granted.slice(-2), this.hold];
    this.#wasHeld = true;
    this.#areLeasesGone = false;
  }

  handBack(at: number): void {
    if (this.hold !== undefined) this.hold = { ...this.hold, handedBack: true, at };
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
        return this.#read(isAllowed, now);
      case "release":
        return this.#release(request.request, now);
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

  refuses(claim: RoleClaimRequest, now: number): Hold | undefined {
    const hold = this.holdAt(now);
    if (hold === undefined || this.ours !== undefined) return undefined;
    const { mode, if_epoch, previous_session_id } = claim;
    const wins =
      mode === "hard"
        ? if_epoch === undefined || if_epoch === hold.epoch
        : this.isFree(now, previous_session_id);
    return wins ? undefined : hold;
  }

  #claim(
    claim: RoleClaimRequest,
    isAllowed: boolean,
    now: number,
    isLate: boolean
  ): RoleClaimAnswer {
    if (!isAllowed) return { result: "refused", reason: "not_allowed" };
    const { ours } = this;
    if (ours?.handedBack === false) return { result: "held", holder_epoch: ours.epoch };
    const other = this.refuses(claim, now);
    if (other !== undefined) {
      const holder = this.hidden.has(other.session) ? {} : { holder: this.#holderOf(other) };
      return { result: "refused", reason: "held_by_other", ...holder };
    }
    this.grant(this.caller.session, this.caller.process, now, isLate);
    return { result: "held", holder_epoch: this.epoch };
  }

  #read(isAllowed: boolean, now: number): RoleLeaseRead {
    const hold = this.holdAt(now);
    if (!isAllowed && hold?.session !== this.caller.session) return { result: "not_allowed" };
    if (hold !== undefined) {
      if (this.hidden.has(hold.session)) return { result: "no_lease" };
      return { result: "lease", holder: this.#holderOf(hold), holder_epoch: hold.epoch };
    }
    if (!this.#wasHeld || this.#areLeasesGone) return { result: "no_lease" };
    return { result: "lease", holder: null, holder_epoch: this.#lastRow };
  }

  #release({ holder_epoch, mode }: RoleReleaseRequest, now: number): RoleEndAnswer {
    const refusal = this.#refusal(holder_epoch);
    if (refusal !== undefined) return { result: refusal };
    if (mode === "hand_back") this.handBack(now);
    else this.hold = undefined;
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
