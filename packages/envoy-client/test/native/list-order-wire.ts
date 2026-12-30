import type { ListMoment } from "../../src/native/follows";
import type { Sent } from "./list-order-facts";
import type { Answer, KnownMail } from "./list-order-service";

export interface Try {
  readonly sent: Sent;
  readonly connection: number;
  answer?: Answer;
  isLate: boolean;
  isReplaced: boolean;
}
export interface Beat {
  readonly at: number;
  readonly answers: number;
  readonly tooLongCalls: number;
  readonly fence: ListMoment;
  readonly connection: number;
  mail?: KnownMail;
}

/** Requests keep their own connection and their answer, apart from the order in which either reaches the service. */
export class ListWire {
  connection = 0;
  tries: Try[] = [];
  beats: Beat[] = [];
  lastBeat?: Beat;

  leaves(isRestart = false): void {
    this.connection += 1;
    if (isRestart) {
      this.tries = [];
      this.beats = [];
      this.lastBeat = undefined;
    }
  }
  takesTry(which: "oldest" | "second" | "late"): Try | undefined {
    const eligible = this.tries.filter(
      ({ answer, isLate }) => answer !== undefined && isLate === (which === "late")
    );
    const one = eligible[which === "second" ? 1 : 0];
    this.tries = this.tries.filter((other) => other !== one);
    return one;
  }
  takesBeat(newest = false): Beat | undefined {
    const ready = this.beats.filter(({ mail }) => mail !== undefined);
    const beat = ready.at(newest ? -1 : 0);
    this.beats = this.beats.filter((other) => other !== beat);
    this.lastBeat = beat ?? this.lastBeat;
    return beat;
  }
  losesBeat(): boolean {
    return this.beats.shift() !== undefined;
  }
}
