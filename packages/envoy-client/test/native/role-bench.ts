import type { CanonicalScope, EnvoyPresence } from "@legion/contracts/envoy-native";
import type { RoleHost, RoleWord } from "../../src/native/host";
import { openRoleMail, type SignedIn } from "../../src/native/role-links";
import type { RoleMail } from "../../src/native/role-mail";
import { type MemoryConnection, MemoryHub } from "./memory-nats";
import { Timeline } from "./role-mail-runs/timeline";
import { StandInRoleService, type Verb } from "./role-service";

const SESSIONS = "01a2a80a-e8ad-7241-9081-1218b905fe";
export const SESSION = `${SESSIONS}00`;
export const NEXT_SESSION = `${SESSIONS}01`;
export const OTHER_SESSION = `${SESSIONS}99`;
export const REVIEWER = { role: "reviewer", project: "ACME" };
export const TESTER = { role: "tester", project: "ACME" };
export const PLANNER = { role: "planner", project: "ACME" };
export const MINUTE = 60;

const SETTLE_TURNS = 12;
const START_MS = 1_800_000_000_000;

export function rightsTo(...projects: readonly string[]): CanonicalScope {
  return {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects,
    binding_generation: 0,
    on_behalf_of: "person:someone",
  };
}

export interface Program {
  readonly mail: RoleMail;
  readonly crash: () => void;
  readonly break: () => void;
  readonly comeBack: () => void;
  readonly loseConnection: () => void;
  readonly signInAgain: (rights: CanonicalScope | undefined) => void;
}

export class Bench {
  readonly clock = new Timeline(START_MS, SETTLE_TURNS);
  readonly service: StandInRoleService;
  readonly said: string[] = [];
  readonly logged: string[] = [];
  readonly record = new Map<string, RoleWord>();
  readonly open = new Map<string, (word: RoleWord) => void>();
  host: (what: string) => RoleWord | "open" | "throws" = () => "handled";
  random = 0;
  presence: Partial<EnvoyPresence> = {};
  program!: Program;
  readonly hub = new MemoryHub(this.clock);
  #mark = 0;
  #saidMark = 0;

  constructor() {
    const hub = this.hub.connect();
    this.service = new StandInRoleService({ calls: hub, pushes: hub, heartbeats: hub }, this.clock);
  }

  get now(): number {
    return (this.clock.now() - START_MS) / 1_000;
  }

  async run(seconds: number): Promise<this> {
    await this.clock.runUntil(this.clock.now() + seconds * 1_000);
    return this;
  }

  start(
    options: {
      readonly session?: string;
      readonly process?: string;
      readonly rights?: CanonicalScope | "none";
      readonly roles?: readonly (typeof REVIEWER)[];
      readonly previous?: string;
      readonly signIn?: () => Promise<SignedIn>;
      readonly random?: () => number;
    } = {}
  ): Program {
    const { session = SESSION, process = "process-1", roles = [REVIEWER], previous } = options;
    let rights = options.rights === "none" ? undefined : (options.rights ?? rightsTo("ACME"));
    let changed = () => {};
    let connection: MemoryConnection | undefined;
    const mail = openRoleMail({
      session,
      process,
      host: this.#host(),
      clock: this.clock,
      random: options.random ?? (() => this.random),
      log: (level, text) => this.logged.push(`${level}: ${text}`),
      presence: () => ({
        protocol: 1,
        session_id: session,
        client_instance_id: process,
        instance_missing: false,
        plugin: "test",
        plugin_version: "1.0.0",
        machine_id: "machine",
        host: "host",
        dir: "/",
        title: "a session",
        capabilities: [],
        ...this.presence,
      }),
      signIn:
        options.signIn ??
        (async () => {
          const made = this.hub.connect();
          connection = made;
          const stated = rights;
          return {
            connection: made,
            rights: stated,
            current: () => stated === rights,
            follow: (tell) => {
              changed = tell;
              return () => {};
            },
          };
        }),
    });
    for (const role of roles) mail.want(role, previous);
    this.program = {
      mail,
      crash: () => {
        void connection?.close();
        this.open.clear();
        mail.crash();
      },
      break: () => connection?.break(),
      comeBack: () => connection?.comeBack(),
      loseConnection: () => void connection?.close(),
      signInAgain: (next) => {
        rights = next;
        changed();
      },
    };
    return this.program;
  }

  answer(what: string, word: RoleWord): void {
    const say = this.open.get(what);
    if (say === undefined) throw new Error(`the host has no open call for ${what}`);
    this.open.delete(what);
    if (word !== "not-now") this.record.set(what, word);
    say(word);
  }

  hears(): string[] {
    const heard = this.said.slice(this.#saidMark);
    this.#saidMark = this.said.length;
    return heard;
  }

  asked(...verbs: readonly Verb[]): string[] {
    return this.#askedSince(verbs).map(({ text }) => text);
  }

  askedAt(verb: Verb): number[] {
    return this.#askedSince([verb]).map(({ at }) => (at - START_MS) / 1_000);
  }

  forgetAsked(): this {
    this.#mark = this.service.asked.length;
    return this;
  }

  #askedSince(verbs: readonly Verb[]) {
    return this.service.asked
      .slice(this.#mark)
      .filter(({ verb }) => verbs.length === 0 || verbs.includes(verb));
  }

  #host(): RoleHost {
    return {
      give: (given) => {
        const isGap = given.kind === "gap";
        const what = isGap ? `gap ${given.at}` : given.envelope.payload_summary;
        const answer = given.answer as (word: RoleWord) => void;
        this.said.push(!isGap && given.mail.repeat ? `${what}, maybe again` : what);
        const known = this.record.get(what);
        const word =
          known === undefined ? this.host(what) : known === "handled" ? "handled-before" : known;
        if (word === "throws") throw new Error(`the host fails at ${what} of ${given.role.role}`);
        if (word === "open") {
          this.open.set(what, answer);
          return;
        }
        if (word !== "not-now" && known === undefined) this.record.set(what, word);
        answer(word);
      },
      tell: ({ role }, notice) => {
        let of = "";
        if (notice.kind === "lost") of = ` to ${notice.holder ?? "nobody known"}`;
        if (notice.kind === "newer") of = ` ${notice.format}`;
        this.said.push(`${role} ${notice.kind}${of}`);
      },
      tellSession: (notice) =>
        this.said.push(
          notice.kind === "presence-unfit" ? `${notice.kind} ${notice.field}` : notice.kind
        ),
    };
  }
}

export const names = (from: number, to: number): string[] =>
  Array.from({ length: to - from + 1 }, (_, i) => `m${from + i}`);
