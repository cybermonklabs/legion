import { readSync, writeSync } from "node:fs";
import type { CanonicalScope } from "@legion/contracts/envoy-native";
import type {
  SessionItem,
  SessionMailNotice,
  SessionNews,
  TopicChange,
} from "../../../src/native/host";

/** What the host has saved, as the player names it. */
export interface SavedWords {
  readonly changes: readonly TopicChange[];
  readonly listConfirmedAt: number;
  readonly isNew: boolean;
  readonly listWasAsked: boolean;
  readonly projectRecord?: string;
  readonly pathChangeSaved?: string;
  readonly savedList?: {
    readonly topics: readonly string[];
    readonly at: { readonly logId: string; readonly listSeq: number; readonly write: string };
  };
}

/** What the player says, each at the time `now` of its clock in milliseconds. */
export type Order = { readonly now: number } & (
  | {
      readonly do: "start";
      readonly seed: number;
      readonly session: string;
      readonly process: string;
      readonly presence: string;
      readonly saved: SavedWords;
    }
  | {
      readonly do: "up";
      readonly conn: number;
      readonly rights: CanonicalScope;
      readonly context: string;
    }
  | { readonly do: "down" | "rights" | "time" | "status" | "crash" }
  | {
      readonly do: "live";
      readonly conn: number;
      readonly headers: Readonly<Record<string, readonly string[]>>;
      readonly body: string;
    }
  | { readonly do: "change"; readonly changes: readonly TopicChange[] }
  | { readonly do: "stop" | "end"; readonly within?: number }
  | { readonly do: "answer"; readonly call: number; readonly body: string }
  | { readonly do: "given"; readonly taken: boolean }
  | {
      readonly do: "word";
      readonly give: number;
      readonly word: "handled" | "not-now" | "never";
    }
  | { readonly do: "saved"; readonly save: number; readonly failed: boolean }
  | {
      readonly do: "whole";
      readonly whole: number;
      readonly changes: readonly TopicChange[];
      readonly known: boolean;
    }
);

type Without<T, Field extends string> = T extends unknown ? Omit<T, Field> : never;

/** What the library does. `done` ends what it does for one order, and `next` is when its next timer is due. */
export type Act =
  | {
      readonly do: "call";
      readonly call: number;
      readonly conn: number;
      readonly verb: string;
      readonly context: string;
      readonly body: string;
    }
  | {
      readonly do: "give";
      readonly give: number;
      readonly number: number;
      readonly item: Without<SessionItem, "envelope">;
    }
  | { readonly do: "save"; readonly save: number; readonly news: SessionNews }
  | { readonly do: "whole"; readonly whole: number }
  | { readonly do: "tell"; readonly notice: SessionMailNotice }
  | { readonly do: "broken"; readonly text: string }
  | {
      readonly do: "done";
      readonly next?: number;
      readonly number: number;
      readonly status?: unknown;
    };

/** The player as the library meets it. `give` is false where the giving itself fails. */
export interface Player {
  readonly say: (act: Act) => void;
  readonly give: (act: Extract<Act, { readonly do: "give" }>) => boolean;
}

const NEWLINE = 10;

const plain = (_: string, value: unknown): unknown => {
  if (typeof value === "bigint") return Number(value);
  return value instanceof Map ? Object.fromEntries(value) : value;
};

/** One line of JSON for each order on the standard input, and for each act on the standard output. */
export class Lines {
  readonly #chunk = new Uint8Array(1 << 16);
  readonly #decoder = new TextDecoder();
  #heard = new Uint8Array();
  #said = "";

  /** Waits for the next order. Undefined where the player has gone. */
  read(): Order | undefined {
    this.#send();
    for (;;) {
      const end = this.#heard.indexOf(NEWLINE);
      if (end >= 0) {
        const line = this.#decoder.decode(this.#heard.subarray(0, end));
        this.#heard = this.#heard.subarray(end + 1);
        return JSON.parse(line);
      }
      const count = readSync(0, this.#chunk);
      if (count === 0) return undefined;
      this.#heard = Buffer.concat([this.#heard, this.#chunk.subarray(0, count)]);
    }
  }

  write(act: Act): void {
    this.#said += `${JSON.stringify(act, plain)}\n`;
  }

  #send(): void {
    let left = new TextEncoder().encode(this.#said);
    this.#said = "";
    while (left.length > 0) left = left.subarray(writeSync(1, left));
  }
}
