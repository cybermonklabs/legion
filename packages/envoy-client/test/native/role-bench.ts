import type { CanonicalScope } from "@legion/contracts/envoy-native";
import type { HostWord, MailHost, RoleGiven, RoleName } from "../../src/native/host";
import { NativeMail } from "../../src/native/native-mail";
import { Timeline } from "./role-mail-runs/timeline";
import { CaseService, type Verb } from "./role-service";

const SESSIONS = "01a2a80a-e8ad-7241-9081-1218b905fe";
export const SESSION = `${SESSIONS}00`;
export const NEXT_SESSION = `${SESSIONS}01`;
export const OTHER_SESSION = `${SESSIONS}99`;
export const REVIEWER = { role: "reviewer", project: "ACME" };
export const TESTER = { role: "tester", project: "ACME" };
export const PLANNER = { role: "planner", project: "ACME" };
export const MINUTE = 60;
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
  readonly mail: NativeMail;
  readonly crash: () => void;
  readonly break: () => void;
  readonly comeBack: () => void;
  readonly loseConnection: () => void;
  readonly signInAgain: (rights: CanonicalScope | undefined) => void;
}

export class Bench {
  readonly clock = new Timeline(START_MS, 12);
  readonly service = new CaseService(this.clock);
  readonly said: string[] = [];
  readonly logged: string[] = [];
  readonly given: RoleGiven[] = [];
  readonly notices: { readonly role: RoleName; readonly notice: unknown }[] = [];
  readonly record = new Map<string, HostWord>();
  readonly open = new Map<string, (word: HostWord) => void>();
  host: (what: string) => HostWord | "open" | "throws" | Promise<never> = () => "handled";
  whenTold: (word: string) => void = () => {};
  capabilities: readonly string[] = [];
  random = 0;
  program!: Program;
  #mark = 0;
  #saidMark = 0;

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
      readonly roles?: readonly RoleName[];
      readonly previous?: string;
      readonly random?: () => number;
    } = {}
  ): Program {
    const { session = SESSION, process = "process-1", roles = [REVIEWER], previous } = options;
    let rights = options.rights === "none" ? undefined : (options.rights ?? rightsTo("ACME"));
    let connected = true;
    const current = () => {
      if (rights === undefined) throw new Error("a call without rights");
      return { session, process, rights, connected: () => connected };
    };
    const mail = new NativeMail({
      session,
      process,
      host: this.#host(),
      clock: this.clock,
      random: options.random ?? (() => this.random),
      capabilities: () => this.capabilities,
      log: (level, text) => this.logged.push(`${level}: ${text}`),
      wire: {
        send: (request, answer) => this.service.send(current(), request, answer),
        beat: (end, answer) => this.service.heartbeat(current(), end, answer),
        close: () => {
          connected = false;
        },
      },
    });
    this.service.listen({
      session,
      process,
      rights: () => rights,
      push: (role, epoch) => {
        if (connected) mail.push(role, epoch);
      },
    });
    for (const role of roles) mail.want(role, previous);
    if (rights === undefined) mail.noRights();
    else mail.up();
    const down = () => {
      connected = false;
      mail.down();
    };
    const up = () => {
      connected = true;
      mail.up();
    };
    this.program = {
      mail,
      crash: () => {
        connected = false;
        this.open.clear();
        mail.crash();
      },
      break: down,
      comeBack: up,
      loseConnection: () => {
        down();
        this.clock.setTimer(10, up);
      },
      signInAgain: (next) => {
        mail.rightsEnd();
        rights = next;
        this.clock.setTimer(0, () => {
          if (next === undefined) mail.noRights();
          else mail.rights();
        });
      },
    };
    return this.program;
  }

  answer(what: string, word: HostWord): void {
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

  #host(): MailHost {
    return {
      give: (given): void | Promise<void> => {
        this.given.push(given);
        const what = nameOf(given);
        const answer = given.answer as (word: HostWord) => void;
        const isRepeat = given.kind === "copy" && given.mail.repeat;
        this.said.push(isRepeat ? `${what}, maybe again` : what);
        const known = this.record.get(what);
        const word =
          known === undefined ? this.host(what) : known === "handled" ? "handled-before" : known;
        if (word === "throws") throw new Error(`the host fails at ${what} of ${given.role.role}`);
        if (word === "open") {
          this.open.set(what, answer);
          return;
        }
        if (word instanceof Promise) return word;
        if (word !== "not-now" && known === undefined) this.record.set(what, word);
        answer(word);
      },
      tell: (role, notice) => {
        this.notices.push({ role, notice });
        let of = "";
        if (notice.kind === "lost") of = ` to ${notice.holder ?? "nobody known"}`;
        if (notice.kind === "pending" && notice.holder !== undefined) of = ` with ${notice.holder}`;
        if (notice.kind === "newer") of = ` ${notice.format}`;
        const word = `${role.role} ${notice.kind}${of}`;
        this.said.push(word);
        this.whenTold(word);
      },
      tellSession: (notice) => this.said.push(notice.kind),
    };
  }
}

function nameOf(given: RoleGiven): string {
  switch (given.kind) {
    case "gap":
      return `gap ${given.at}`;
    case "unreadable":
      return `unreadable ${Number.parseInt(given.copy, 16)}`;
    case "copy":
      return given.envelope.payload_summary;
  }
}

export const names = (from: number, to: number): string[] =>
  Array.from({ length: to - from + 1 }, (_, i) => `m${from + i}`);
