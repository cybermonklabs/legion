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
import { type Letter, MESSAGE_KINDS, RIGHTS, type Rights, type Step } from "./data";
import {
  type Answer,
  type Client,
  type Env,
  type Outside,
  type StartClient,
  TOLD,
  type Told,
} from "./world";

const ROLE: Letter = "b";
const PATIENCE_MS = 1_000;

type Act = (client: Scripted, word: string) => void;

function oneOf<Word extends string>(known: readonly Word[], word: string): Word {
  const found = known.find((one) => one === word);
  if (found === undefined) throw new Error(`"${word}" is none of ${known.join(", ")}`);
  return found;
}

function seconds(word: string): number {
  if (!/^\d+(\.\d+)?$/.test(word)) throw new Error(`"${word}" is no number of seconds`);
  return Number(word);
}

const ACTS: Readonly<Record<string, Act>> = {
  beats: (c) => c.beats(false),
  claims: (c) => c.claims("soft"),
  "claims by force": (c) => c.claims("hard"),
  looks: (c) => c.looks(),
  "looks and confirms at the answer": (c) => c.looks(() => c.confirms()),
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
  says: (c, word) => c.says(oneOf(TOLD, word)),
  ends: (c) => c.beats(true),
};

const ARGUMENTS: Readonly<Record<string, (word: string) => Partial<Step>>> = {
  store: (kinds) => ({ messages: kinds.split(" ").map((kind) => oneOf(MESSAGE_KINDS, kind)) }),
  rights: (rights) => ({ rights: oneOf(RIGHTS, rights) }),
  own_name: (word) => ({ for: seconds(word) }),
  claims_wait: (word) => ({ for: seconds(word) }),
  stop: (word) => ({ within: seconds(word) }),
  host_claim: (word) => ({ by_force: oneOf(["by force"], word) === "by force" }),
};

const ACTS_WITH_A_WORD = ["reads after", "says"];

const OF_ALL = [
  "start",
  "break",
  "crash",
  "rights",
  "own_name",
  "claims_wait",
  "lose_leases",
  "other_ends",
  "stop",
];

interface Timed {
  readonly at: number;
  readonly name: string;
  readonly word: string;
}

function timed(list: string): Timed[] {
  return list.split(", ").flatMap((one) => {
    const space = one.indexOf(" ");
    const [name = "", word = ""] = one.slice(space + 1).split(": ");
    return one === "" ? [] : [{ at: seconds(one.slice(0, space)), name, word }];
  });
}

export function stepsOf(list: string): Step[] {
  return timed(list).map(({ at, name, word }) => {
    const argument = ARGUMENTS[name];
    if (word !== "" && argument === undefined) throw new Error(`${name} takes no "${word}"`);
    return {
      at,
      do: name,
      ...(!OF_ALL.includes(name) && { role: ROLE }),
      ...(word !== "" && argument?.(word)),
    };
  });
}

export function startScripted(acts: string | Readonly<Record<string, string>>): StartClient {
  return (outside, env) => {
    const client = new Scripted(outside, env);
    const own = typeof acts === "string" ? acts : (acts[env.process] ?? "");
    for (const { at, name, word } of timed(own)) {
      const act = ACTS[name];
      if (act === undefined) throw new Error(`no act is ${name}`);
      if (ACTS_WITH_A_WORD.includes(name) !== (word !== "")) {
        throw new Error(`${name} does not go with "${word}"`);
      }
      outside.clock.setTimer(at * 1_000, () => act(client, word));
    }
    return client;
  };
}

class Scripted implements Client {
  copies: readonly RoleMailCopy[] = [];
  gapAt = 0;
  olderGapAt = 0;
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

  looks(answered?: () => void): void {
    this.#calls("read", encodeRoleLeaseReadRequest(this.#name()), answered);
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

  beats(isLast: boolean): void {
    this.#outside.heartbeat(isLast, () => {});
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
