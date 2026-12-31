import type { Duty, Question } from "./mailbox-order-statements";

export class ReadTurns {
  isRecovering = false;
  #turn = 0;
  #ids = 0;
  readonly #out = new Map<number, Question>();

  get calls(): readonly number[] {
    return [...this.#out.values()].map(({ call }) => call);
  }

  get asked(): number {
    return this.#ids;
  }

  get isOut(): boolean {
    return this.calls.includes(this.#turn);
  }

  asks(asked: Omit<Question, "id" | "call">): Question {
    this.#ids += 1;
    const question: Question = { ...asked, id: this.#ids, call: this.#turn };
    this.#out.set(question.id, question);
    return question;
  }

  givesUp({ id }: Question): void {
    this.#out.delete(id);
  }

  begins(): void {
    this.#turn += 1;
  }

  ends(): void {
    this.isRecovering = false;
    this.#turn += 1;
  }

  recovers(): void {
    this.isRecovering = true;
    this.#turn += 1;
  }

  cuts(): void {
    this.#out.clear();
    this.#turn += 1;
  }

  pageDuty(
    { store, call, after, reach }: Question,
    named: string,
    present: string | undefined,
    isDoubtful: boolean
  ): Duty {
    if (call !== this.#turn) return "must not";
    if (store === undefined) return present === undefined ? "must" : "may";
    const isBare = after === undefined && reach === 0n;
    if (named !== store && !isBare) return "must not";
    return isDoubtful ? "may" : "must";
  }
}
