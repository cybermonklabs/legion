import type {
  HostWord,
  RoleGiven,
  SessionGiven,
  SessionMailHost,
  SessionMailNotice,
  SessionNews,
  SessionNotice,
  TopicChange,
} from "../../../src/native/host";
import type { Player } from "./lines";

type Topics = readonly TopicChange[] | "not-known";

/** The host of a run: each word of the library goes to the player, and each of the player's answers comes back here. */
export class RunHost implements SessionMailHost {
  readonly #player: Player;
  readonly #gives: ((word: "handled" | "not-now" | "never") => void)[] = [];
  readonly #saves: ReturnType<typeof Promise.withResolvers<void>>[] = [];
  readonly #wholes: ReturnType<typeof Promise.withResolvers<Topics>>[] = [];
  /** How many times the library has heard "not now". A give that failed counts too. */
  notNows = 0;

  constructor(player: Player) {
    this.#player = player;
  }

  give(given: RoleGiven | SessionGiven): void {
    if ("role" in given) {
      this.tell();
      return;
    }
    const { answer, ...item } = given;
    const give = this.#gives.push(answer as (word: HostWord) => void) - 1;
    const plain = item.kind === "message" ? { kind: item.kind, mail: item.mail } : item;
    if (this.#player.give({ do: "give", give, number: this.notNows, item: plain })) return;
    this.notNows += 1;
    throw new Error("the host cannot take it");
  }

  save(news: SessionNews): Promise<void> {
    const write = Promise.withResolvers<void>();
    this.#player.say({ do: "save", save: this.#saves.push(write) - 1, news });
    return write.promise;
  }

  wholeList(): Promise<Topics> {
    const asked = Promise.withResolvers<Topics>();
    this.#player.say({ do: "whole", whole: this.#wholes.push(asked) - 1 });
    return asked.promise;
  }

  tell(): void {
    this.#player.say({ do: "broken", text: "the host hears of a role" });
  }

  tellSession(notice: SessionNotice | SessionMailNotice): void {
    this.#player.say({ do: "tell", notice });
  }

  word(give: number, word: "handled" | "not-now" | "never"): void {
    if (word === "not-now") this.notNows += 1;
    this.#gives[give]?.(word);
  }

  saved(save: number, hasFailed: boolean): void {
    if (hasFailed) this.#saves[save]?.reject(new Error("the host cannot write"));
    else this.#saves[save]?.resolve();
  }

  named(whole: number, topics: Topics): void {
    this.#wholes[whole]?.resolve(topics);
  }
}
