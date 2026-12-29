import type { CanonicalScope, EnvoyPresence } from "@legion/contracts/envoy-native";
import type { MailHost } from "../../src/native/host";
import { openNativeMail, type SignedIn } from "../../src/native/mail-links";
import { StandInRoleService, type Verb } from "./hub-service";
import { type MemoryConnection, MemoryHub } from "./memory-nats";
import { Timeline } from "./role-mail-runs/timeline";

export const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
export const REVIEWER = { role: "reviewer", project: "ACME" };
export const TESTER = { role: "tester", project: "ACME" };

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

export class Bench {
  readonly clock = new Timeline(START_MS, 12);
  readonly service: StandInRoleService;
  readonly said: string[] = [];
  readonly logged: string[] = [];
  onLog: () => void = () => {};
  presence: Partial<EnvoyPresence> = {};
  readonly hub = new MemoryHub(this.clock);
  #mark = 0;

  constructor() {
    const hub = this.hub.connect();
    this.service = new StandInRoleService({ calls: hub, pushes: hub, heartbeats: hub }, this.clock);
  }

  async run(seconds: number): Promise<void> {
    await this.clock.runUntil(this.clock.now() + seconds * 1_000);
  }

  start(
    options: {
      readonly roles?: readonly (typeof REVIEWER)[];
      readonly rights?: CanonicalScope | "none";
      readonly signIn?: () => Promise<SignedIn>;
      readonly random?: () => number;
    } = {}
  ) {
    const { roles = [REVIEWER] } = options;
    let rights = options.rights === "none" ? undefined : (options.rights ?? rightsTo("ACME"));
    let changed = () => {};
    let connection: MemoryConnection | undefined;
    const host: MailHost = {
      give: (item) => {
        const text = item.kind === "copy" ? item.envelope.payload_summary : "gap";
        this.said.push(item.kind === "copy" && item.mail.repeat ? `${text}, maybe again` : text);
        item.answer("handled");
      },
      tell: ({ role }, { kind }) => this.said.push(`${role} ${kind}`),
      tellSession: ({ kind }) => this.said.push(kind),
    };
    const mail = openNativeMail({
      session: SESSION,
      process: "process-1",
      host,
      clock: this.clock,
      random: options.random ?? (() => 0),
      log: (level, text) => {
        this.logged.push(`${level}: ${text}`);
        this.onLog();
      },
      presence: () => ({
        protocol: 1,
        session_id: SESSION,
        client_instance_id: "process-1",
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
              return () => {
                if (changed === tell) changed = () => {};
              };
            },
          };
        }),
    });
    for (const role of roles) mail.want(role);
    return {
      mail,
      crash: () => mail.crash(),
      break: () => connection?.break(),
      comeBack: () => connection?.comeBack(),
      signInAgain: (next: CanonicalScope | undefined) => {
        rights = next;
        changed();
      },
    };
  }

  asked(...verbs: readonly Verb[]): string[] {
    return this.service.asked
      .slice(this.#mark)
      .filter(({ verb }) => verbs.length === 0 || verbs.includes(verb))
      .map(({ verb }) => verb);
  }

  askedAt(verb: Verb): number[] {
    return this.service.asked
      .slice(this.#mark)
      .filter((call) => call.verb === verb)
      .map(({ at }) => (at - START_MS) / 1_000);
  }

  forgetAsked(): void {
    this.#mark = this.service.asked.length;
  }
}
