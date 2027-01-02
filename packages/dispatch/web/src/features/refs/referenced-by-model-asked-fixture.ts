import type { SentRead } from "./referenced-by-list-fixture";

const ROWS = 20;

interface Step {
  readonly kind: string;
  readonly seq?: number;
}

interface Seen {
  readonly observed: { readonly open: boolean; readonly window: number; readonly retry?: object };
  readonly pages:
    | {
        readonly rows: readonly number[];
        readonly follows: boolean;
        readonly seqs: readonly (number | undefined)[];
      }
    | undefined;
  readonly pending: readonly Pick<SentRead, "kind">[];
  readonly sent: readonly SentRead[];
}

interface Broken {
  readonly check: "asked" | "waits";
  readonly message: string;
}

export class Asked {
  #most = ROWS;
  #due = 0;
  #told = 0;
  #aboard = false;
  #opensOwn: number | undefined;
  #quiet = false;

  after(step: Step, before: Seen, after: Seen): Broken | undefined {
    this.#took(step, before, after);
    const { observed, pages } = after;
    if (!observed.open) return undefined;
    if (observed.window % ROWS !== 0 || observed.window > this.#most) {
      return {
        check: "asked",
        message: `the list's window is ${observed.window} rows, where no press asked for more than ${this.#most}`,
      };
    }
    const out = after.pending.some((read) => read.kind === "page");
    if (out || this.#quiet || observed.retry !== undefined) return undefined;
    const wanted = Math.max(observed.window, this.#due);
    const held = pages?.rows.length ?? 0;
    if (held >= wanted || pages?.follows === false) return undefined;
    return {
      check: "waits",
      message: `no page read is out, ${held} of the ${wanted} rows asked for are held, more follow, and no Retry stands`,
    };
  }

  key(): readonly unknown[] {
    return [
      this.#most,
      this.#due,
      this.#told,
      this.#aboard,
      this.#opensOwn !== undefined,
      this.#quiet,
    ];
  }

  #took(step: Step, before: Seen, after: Seen): void {
    if (step.kind === "sign-out") {
      this.#most = ROWS;
      this.#due = 0;
      this.#told = 0;
    }
    if (step.kind === "press") {
      const reach = before.observed.window + ROWS;
      this.#most = Math.max(this.#most, reach);
      this.#due = Math.max(this.#due, reach);
    }
    if (step.kind === "press" || step.kind === "retry" || step.kind === "open") {
      this.#aboard = true;
    }
    if (step.kind === "close" || step.kind === "unmount") {
      this.#aboard = false;
      if (before.observed.retry !== undefined) this.#due = this.#told;
    }
    if (step.kind === "open") {
      if (after.observed.retry === undefined) this.#due = 0;
      this.#told = this.#due;
    }
    const settled = step.seq === undefined ? undefined : after.sent[step.seq - 1];
    if (settled?.kind === "page") {
      const failed = step.kind === "fail";
      this.#quiet = failed && this.#opensOwn !== undefined && this.#due === 0;
      if (failed) {
        this.#aboard = false;
        if (after.observed.retry !== undefined) this.#told = Math.max(this.#told, this.#due);
      } else {
        this.#told = 0;
        if (!this.#aboard) this.#due = 0;
      }
    }
    const { pages } = after;
    if (pages !== undefined && (!pages.follows || pages.rows.length >= this.#due)) this.#due = 0;
    if (pages?.seqs[0] === this.#opensOwn) this.#opensOwn = undefined;
    for (const read of after.sent.slice(before.sent.length)) {
      if (read.kind !== "page" || read.offset !== 0) continue;
      this.#opensOwn = step.kind === "open" && before.pages !== undefined ? read.seq : undefined;
    }
  }
}
