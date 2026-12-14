/** A preparation still running: the input it is for, and its steps not yet run. */
interface Preparing<Input, Value> {
  readonly input: Input;
  readonly steps: Generator<undefined, Value, undefined>;
}

/** A value published, with the input it was prepared from. */
export interface Published<Input, Value> {
  readonly input: Input;
  readonly value: Value;
}

/** The value `steps` give, each of them run in this task. */
export function finished<Value>(steps: Generator<undefined, Value, undefined>): Value {
  let step = steps.next();
  while (!step.done) step = steps.next();
  return step.value;
}

/**
 * A value prepared from its input outside the render that asks for it, and handed to that render's
 * readers only once it is whole (`useSyncExternalStore`).
 *
 * `prepare` yields between its steps, and each step runs in a task of its own, after the task that
 * asked: so the task in which a query tells its observers of an answer builds nothing, and no step
 * shares a task with another. The value is published in a task after its last step, so the work
 * React does to draw it shares no task with the work that prepared it. Every reader is told at once
 * and reads the one value published, so readers drawn in one commit draw the same value.
 *
 * Only the input asked for last is prepared: a new input stops the older one's preparation, so
 * none of its steps or its publication runs after that. An input asked for again while its value
 * stands published prepares nothing. So the value of an older input never stands over a newer one.
 * A preparation also stops once its last reader has left, so no timer of it outlives the page
 * that asked; the next reader's ask starts it again.
 */
export class PreparedSnapshot<Input, Value> {
  readonly #listeners = new Set<() => void>();
  readonly #prepare: (input: Input) => Generator<undefined, Value, undefined>;
  #preparing: Preparing<Input, Value> | undefined = undefined;
  #published: Published<Input, Value> | undefined = undefined;
  readonly #same: (one: Input, other: Input) => boolean;
  #timer: number | undefined = undefined;

  constructor(
    same: (one: Input, other: Input) => boolean,
    prepare: (input: Input) => Generator<undefined, Value, undefined>
  ) {
    this.#same = same;
    this.#prepare = prepare;
  }

  /** Asks for the value of `input`, which is published once it is prepared. */
  request(input: Input): void {
    if (this.#preparing !== undefined && this.#same(this.#preparing.input, input)) return;
    this.#stop();
    if (this.#published !== undefined && this.#same(this.#published.input, input)) return;
    const preparing = { input, steps: this.#prepare(input) };
    this.#preparing = preparing;
    this.#step(preparing);
  }

  /** Calls `listener` at each publication, until the function it returns is called. */
  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
      if (this.#listeners.size === 0) this.#stop();
    };
  };

  /** The value published last, with its input, or undefined while none is. */
  readonly published = (): Published<Input, Value> | undefined => this.#published;

  /** Stops the preparation still running, if any: none of its steps or its publication runs. */
  #stop(): void {
    window.clearTimeout(this.#timer);
    this.#timer = undefined;
    this.#preparing = undefined;
  }

  /** Runs the next step of `preparing` in a task of its own, and after its last step publishes
   *  its value in another. */
  #step(preparing: Preparing<Input, Value>): void {
    this.#timer = window.setTimeout(() => {
      const step = preparing.steps.next();
      if (!step.done) {
        this.#step(preparing);
        return;
      }
      this.#timer = window.setTimeout(() => {
        this.#timer = undefined;
        this.#preparing = undefined;
        this.#published = { input: preparing.input, value: step.value };
        for (const listener of [...this.#listeners]) listener();
      }, 0);
    }, 0);
  }
}
