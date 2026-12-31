import { decodeEnvelope } from "@legion/contracts";
import {
  encodeRoleCatchupRequest,
  encodeRoleClaimRequest,
  encodeRoleLeaseReadRequest,
  encodeRoleReceiptRequest,
  encodeRoleReleaseRequest,
  type RoleClaimMode,
  type RoleMailCopy,
} from "@legion/contracts/envoy-native";
import { decodeAnswer, type Verb } from "./calls";
import type { Letter, Rights } from "./data";
import type { Answer, Client, Env, Outside, StartClient, Told } from "./world";

const ROLE: Letter = "b";
const PATIENCE_MS = 1_000;

type Act = (client: Scripted, word: string) => void;

const ACTS: Readonly<Record<string, Act>> = {
  claims: (c) => c.claims("soft"),
  "claims by force": (c) => c.claims("hard"),
  looks: (c) => c.looks(),
  releases: (c) => c.releases(),
  "reads on": (c) => c.reads(c.copies.at(-1)?.seq ?? 0n),
  "reads anew": (c) => c.reads(0n),
  "reads after": (c, seq) => c.reads(BigInt(seq)),
  "reads anew at a not now": (c) => c.atNotNow(() => c.reads(0n)),
  "reads anew at new rights": (c) => c.atNewRights(() => c.reads(0n)),
  "has patience": (c) => c.hasPatience(),
  gives: (c) => c.gives(c.copies.slice(0, 1)),
  "gives all": (c) => c.gives(c.copies),
  "tells the gap": (c) => c.tells(c.gapAt),
  "tells the older gap": (c) => c.tells(c.olderGapAt),
  confirms: (c) => c.confirms(),
  says: (c, word) => c.says(word as Told),
  ends: (c) => c.ends(),
};

export function startScripted(acts: string | Readonly<Record<string, string>>): StartClient {
  return (outside, env) => {
    const client = new Scripted(outside, env);
    const own = typeof acts === "string" ? acts : (acts[env.process] ?? "");
    for (const one of own.split(", ").filter((text) => text !== "")) {
      const [at = "", ...words] = one.split(" ");
      const text = words.join(" ");
      const known = Object.keys(ACTS).filter((name) => `${text} `.startsWith(`${name} `));
      const name = known.sort((a, b) => b.length - a.length)[0] ?? "";
      const act = ACTS[name];
      if (act === undefined) throw new Error(`no act is ${text}`);
      const word = text.slice(name.length + 1);
      outside.clock.setTimer(Number(at) * 1_000, () => act(client, word));
    }
    return client;
  };
}

class Scripted implements Client {
  copies: readonly RoleMailCopy[] = [];
  gapAt: number = 0;
  olderGapAt: number = 0;
  readonly #outside: Outside;
  readonly #process: string;
  #rights: Rights;
  #epoch = 0n;
  #putOffs = 0;
  #patience = PATIENCE_MS;
  #atNotNow: (() => void) | undefined;
  #atNewRights: (() => void) | undefined;

  constructor(outside: Outside, { process, rights }: Env) {
    this.#outside = outside;
    this.#process = process;
    this.#rights = rights;
  }

  claim(): void {}
  release(): void {}
  handBack(): void {}
  down(): void {}
  up(): void {}
  push(): void {}
  stop(): void {}
  crash(): void {}

  rights(rights: Rights): void {
    this.#rights = rights;
    const act = this.#atNewRights;
    this.#atNewRights = undefined;
    act?.();
  }

  atNewRights(act: () => void): void {
    this.#atNewRights = act;
  }

  atNotNow(act: () => void): void {
    this.#atNotNow = act;
  }

  hasPatience(): void {
    this.#patience = 60 * PATIENCE_MS;
  }

  claims(mode: RoleClaimMode): void {
    const request = { ...this.#name(), client_instance_id: this.#process, mode };
    this.#calls("claim", encodeRoleClaimRequest(request), (raw) => {
      const answer = decodeAnswer("claim", raw);
      this.#epoch = answer?.result === "held" ? answer.holder_epoch : 0n;
    });
  }

  looks(): void {
    this.#calls("read", encodeRoleLeaseReadRequest(this.#name()));
  }

  releases(): void {
    this.#calls("release", encodeRoleReleaseRequest({ ...this.#held(), mode: "release" }));
  }

  confirms(): void {
    const [first] = this.copies;
    if (first === undefined) throw new Error("no page has brought a message");
    const request = { ...this.#held(), copy: first.copy, seq: first.seq };
    this.#calls("receipt", encodeRoleReceiptRequest(request));
  }

  reads(after: bigint): void {
    const { clock } = this.#outside;
    const sentAt = clock.now();
    this.#calls("catchup", encodeRoleCatchupRequest({ ...this.#held(), after }), (raw) => {
      const page = decodeAnswer("catchup", raw);
      if (page?.result !== "page" || clock.now() - sentAt >= this.#patience) return;
      const at = page.gap_at ?? 0;
      if (at > this.gapAt) {
        this.olderGapAt = this.gapAt;
        this.gapAt = at;
      } else if (at > 0 && at < this.gapAt) this.olderGapAt = at;
      this.copies = page.copies;
    });
  }

  gives(copies: readonly RoleMailCopy[]): void {
    for (const copy of copies) {
      const envelope = decodeEnvelope(copy.body);
      this.#outside.handle(ROLE, copy, envelope, this.#putOffs, (word) => this.#counts(word));
    }
  }

  tells(gapAt: number): void {
    this.#outside.gap(ROLE, gapAt, this.#putOffs, (word) => this.#counts(word));
  }

  says(told: Told): void {
    this.#outside.tell(ROLE, told);
  }

  ends(): void {
    this.#outside.heartbeat(true, () => {});
  }

  #counts(word: Answer): number {
    if (word !== "not now") return this.#putOffs;
    this.#putOffs += 1;
    const act = this.#atNotNow;
    this.#atNotNow = undefined;
    act?.();
    return this.#putOffs;
  }

  #name() {
    return this.#outside.names[ROLE];
  }

  #held() {
    return { ...this.#name(), holder_epoch: this.#epoch };
  }

  #calls(verb: Verb, body: string, answered: (raw: string) => void = () => {}): void {
    this.#outside.call(verb, this.#rights, body, answered);
  }
}
