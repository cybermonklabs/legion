import type { RoleReleaseMode } from "@legion/contracts/envoy-native";
import type {
  GivenUpSend,
  SendAnswer,
  SendRequest,
  SendTarget,
  SessionSends,
} from "../../src/host/session-mail";
import type {
  HostWord,
  RoleName,
  SessionMail,
  SessionMailOpening,
  SessionNews,
  TakeOrder,
  TopicChange,
} from "../../src/host/session-transport";

type Host = SessionMailOpening["host"];
type GivenMessage = Extract<Parameters<Host["give"]>[0], { readonly kind: "message" }>;
export type GivenItem = Partial<
  Pick<GivenMessage, "ciWithoutText" | "from" | "givenAgain" | "givenAt">
> & {
  readonly mail?: Partial<GivenMessage["mail"]>;
};
export type RoleAnswer = Parameters<Host["tell"]>[1];

export class StandInSends implements SessionSends {
  isAllowed = false;
  readonly asked: SendRequest[] = [];
  readonly closedWithin: (number | undefined)[] = [];
  readonly #closed = Promise.withResolvers<void>();
  #isKeeping = false;
  answer: (request: SendRequest) => SendAnswer | Promise<SendAnswer> = () => ({
    id: "send-1",
    outcome: "stored",
  });
  repeats: (key: string) => boolean = () => false;

  keepUntilClosed(id: string): void {
    this.#isKeeping = true;
    this.answer = ({ to }) => {
      const lost = { id, outcome: "given-up", to, reason: "unavailable" } as const;
      const later = this.#closed.promise.then(() => lost);
      return { id, outcome: "kept", reason: "unavailable", later };
    };
  }

  isRepeat(_to: SendTarget, key: string): boolean {
    return this.repeats(key);
  }

  async send(request: SendRequest): Promise<SendAnswer> {
    this.asked.push(request);
    return this.answer(request);
  }

  async close(withinMs?: number): Promise<readonly GivenUpSend[]> {
    this.closedWithin.push(withinMs);
    if (withinMs !== undefined) this.#closed.resolve();
    else if (this.#isKeeping) await this.#closed.promise;
    return [];
  }
}

const NOTHING_NEW: SessionNews = { answered: [], refused: [], takenOff: [], takenOn: [] };

export class StandInLibrary implements SessionMail {
  readonly sends = new StandInSends();
  readonly changes: TopicChange[] = [];
  readonly frames: string[] = [];
  readonly wanted: { readonly role: string; readonly previous: string | undefined }[] = [];
  readonly taken: string[] = [];
  readonly released: string[] = [];
  isClosed = false;
  hasEnded = false;
  endedFor: "replaced" | undefined;
  isConnected = true;
  endsAfter: Promise<void> | undefined;
  order: TakeOrder = () => undefined;
  #claimed: RoleName | undefined;
  readonly #stored = Promise.withResolvers<void>();
  readonly ready = this.#stored.promise;
  protected readonly life = new AbortController();
  protected readonly signedIn: Promise<void>;
  readonly #connections: { readonly close: () => Promise<void> }[] = [];
  readonly #handled = new Set<string>();

  constructor(
    readonly options: SessionMailOpening,
    readonly roleAnswer: () => RoleAnswer | undefined = () => undefined
  ) {
    this.signedIn = this.signIn();
  }

  async signIn(): Promise<void> {
    const signedIn = await this.options.signIn(this.life.signal).catch(() => undefined);
    if (signedIn === undefined) return;
    if (this.isClosed) await signedIn.connection.close();
    else this.#connections.push(signedIn.connection);
  }

  listStored(): void {
    this.#stored.resolve();
  }

  change(changes: readonly TopicChange[]): void {
    this.changes.push(...changes);
  }

  status() {
    return { nothingMissingAt: new Map<string, number>() };
  }

  sendFrame(frame: Uint8Array): boolean {
    if (this.isConnected) this.frames.push(new TextDecoder().decode(frame));
    return this.isConnected;
  }

  onOrder(take: TakeOrder): void {
    this.order = take;
  }

  answerClaim(answer: RoleAnswer): void {
    if (this.#claimed === undefined) throw new Error("the session has claimed no role");
    this.options.host.tell(this.#claimed, answer);
  }

  #claim(role: RoleName): void {
    this.#claimed = role;
    const answer = this.roleAnswer();
    if (answer !== undefined) this.answerClaim(answer);
  }

  want(role: RoleName, previous?: string): void {
    this.wanted.push({ role: role.role, previous });
    this.#claim(role);
  }

  take(role: RoleName, _seen?: bigint): void {
    this.taken.push(role.role);
    this.#claim(role);
  }

  async release({ role }: RoleName, _mode: RoleReleaseMode): Promise<"taken" | "going-on"> {
    this.released.push(role);
    return "taken";
  }

  async holder(_role: RoleName): ReturnType<SessionMail["holder"]> {
    return "not-known";
  }

  async close(): Promise<void> {
    this.isClosed = true;
    this.life.abort();
    await Promise.all(this.#connections.splice(0).map((connection) => connection.close()));
  }

  async end(_withinMs?: number, why?: "replaced"): ReturnType<SessionMail["end"]> {
    this.hasEnded = true;
    this.endedFor = why;
    await this.endsAfter;
    await this.close();
    return { handled: [...this.#handled] };
  }

  give(id: string, raw: string, { mail, ...item }: GivenItem = {}): Promise<HostWord> {
    const answered = Promise.withResolvers<HostWord>();
    const envelope = JSON.parse(raw);
    const handledId = item.givenAt === undefined ? id : `${id} ${item.givenAt}`;
    void this.options.host.give({
      ...item,
      kind: "message",
      mail: {
        session: this.options.session,
        seq: 1n,
        before: 0n,
        log_id: "log-a",
        log_seq: 1n,
        list_seq: 0n,
        message_id: id,
        kind: "message",
        first_at: Date.now(),
        publication_digest: `digest-${id}`,
        publisher: "publisher-a",
        mention_dedupe_keys: new Map(),
        origin_subject: envelope.topic,
        origin_project: "project-a",
        body: raw,
        ...mail,
      },
      envelope,
      answer: (word) => {
        if (word === "handled" || word === "handled-before") this.#handled.add(handledId);
        answered.resolve(word);
      },
    } satisfies GivenMessage);
    return answered.promise;
  }

  save(news: Partial<SessionNews>): Promise<void> {
    return this.options.host.save({ ...NOTHING_NEW, ...news });
  }
}
