export interface WorkerJob {
  readonly key: string;
}

export type WorkerReply<Answered> = { ready: true } | ({ id: number } & Answered);

interface Waiter<Answer> {
  readonly answer: (answer: Answer) => void;
  kept: boolean;
}

interface Queued<Job extends WorkerJob, Answer> {
  readonly id: number;
  readonly job: Job;
  readonly waiters: Waiter<Answer>[];
}

function anyoneIsWaiting<Job extends WorkerJob, Answer>(entry: Queued<Job, Answer>): boolean {
  return entry.waiters.some((waiter) => !waiter.kept);
}

export interface WorkerQueuePolicy<Job extends WorkerJob, Answered, Answer> {
  readonly stopAnAbandonedJob: boolean;
  createWorker(first: Job): Worker;
  post(worker: Worker, id: number, job: Job): void;
  answerOf(job: Job, reply: { id: number } & Answered): Answer;
  observeReply?(job: Job, reply: { id: number } & Answered): void;
  withoutTheWorker(job: Job): Answer;
  withoutAWorker(job: Job): Answer;
  noWorkerFrom(error: unknown): void;
  limitMs(): number | undefined;
  settled?(): void;
}

export class WorkerQueue<Job extends WorkerJob, Answered, Answer> {
  private readonly policy: WorkerQueuePolicy<Job, Answered, Answer>;
  private queued: Queued<Job, Answer>[] = [];
  private inFlight: Queued<Job, Answer> | undefined;
  private worker: Worker | undefined;
  private ready = false;
  private timer: number | undefined;
  private noWorker = false;
  private dropQueued = false;
  private lastId = 0;

  constructor(policy: WorkerQueuePolicy<Job, Answered, Answer>) {
    this.policy = policy;
  }

  get waiting(): boolean {
    return this.inFlight !== undefined || this.queued.length > 0;
  }

  wait(
    key: string,
    make: () => Job,
    waiter: (answer: Answer) => void,
    { keepIfPosted = false }: { keepIfPosted?: boolean } = {}
  ): () => void {
    if (this.noWorker) {
      waiter(this.policy.withoutAWorker(make()));
      return () => undefined;
    }
    let entry = this.queued.find((queued) => queued.job.key === key);
    if (entry === undefined && this.inFlight?.job.key === key) {
      entry = this.inFlight;
    }
    const place: Waiter<Answer> = { answer: waiter, kept: false };
    if (entry === undefined) {
      this.lastId += 1;
      entry = { id: this.lastId, job: make(), waiters: [place] };
      this.queued.push(entry);
      this.postNext();
    } else {
      entry.waiters.push(place);
    }
    const waiting = entry;
    let cancelled = false;
    return () => {
      if (cancelled) {
        return;
      }
      cancelled = true;
      if (keepIfPosted && this.inFlight === waiting) {
        place.kept = true;
        return;
      }
      const at = waiting.waiters.indexOf(place);
      if (at !== -1) {
        waiting.waiters.splice(at, 1);
      }
      if (waiting.waiters.length > 0 || this.dropQueued) {
        return;
      }
      this.dropQueued = true;
      queueMicrotask(() => {
        this.dropAbandoned();
      });
    };
  }

  recover(): void {
    this.noWorker = false;
  }

  clear(settleWith?: (job: Job) => Answer): void {
    const held = this.stopWorker();
    this.queued = [];
    if (settleWith !== undefined) {
      for (const entry of held) {
        this.settle(entry, settleWith(entry.job));
      }
    }
    this.policy.settled?.();
  }

  private stopWorker(): Queued<Job, Answer>[] {
    window.clearTimeout(this.timer);
    this.timer = undefined;
    const held = this.inFlight;
    this.inFlight = undefined;
    this.worker?.terminate();
    this.worker = undefined;
    this.ready = false;
    return held === undefined ? [...this.queued] : [held, ...this.queued];
  }

  private postNext(): void {
    const next = this.queued[0];
    if (next === undefined || this.inFlight !== undefined || this.noWorker) {
      return;
    }
    if (this.worker === undefined) {
      this.startWorker(next.job);
      return;
    }
    if (!this.ready) {
      return;
    }
    this.queued.shift();
    this.inFlight = next;
    const limitMs = this.policy.limitMs();
    if (typeof limitMs === "number") {
      this.timer = window.setTimeout(() => {
        this.expire(next);
      }, limitMs);
    }
    this.policy.post(this.worker, next.id, next.job);
  }

  private startWorker(first: Job): void {
    let started: Worker;
    try {
      started = this.policy.createWorker(first);
    } catch (error) {
      this.giveUp(error);
      return;
    }
    this.worker = started;
    this.ready = false;
    started.addEventListener("message", (event: MessageEvent<WorkerReply<Answered>>) => {
      this.answered(started, event.data);
    });
    started.addEventListener("error", (event) => {
      if (started === this.worker) {
        this.giveUp(event);
      }
    });
  }

  private answered(from: Worker, reply: WorkerReply<Answered>): void {
    if (from !== this.worker) {
      return;
    }
    if ("ready" in reply) {
      this.ready = true;
      this.postNext();
      return;
    }
    const held = this.inFlight;
    if (held === undefined || reply.id !== held.id) {
      return;
    }
    window.clearTimeout(this.timer);
    this.timer = undefined;
    this.inFlight = undefined;
    this.policy.observeReply?.(held.job, reply);
    this.postNext();
    if (held.waiters.length > 0) {
      this.settle(held, this.policy.answerOf(held.job, reply));
    }
    this.policy.settled?.();
  }

  private expire(held: Queued<Job, Answer>): void {
    if (held !== this.inFlight) {
      return;
    }
    this.stopWorker();
    if (anyoneIsWaiting(held)) {
      this.settle(held, this.policy.withoutTheWorker(held.job));
    }
    this.postNext();
    this.policy.settled?.();
  }

  private giveUp(error: unknown): void {
    this.noWorker = true;
    const held = this.stopWorker();
    this.queued = [];
    this.policy.noWorkerFrom(error);
    for (const entry of held) {
      if (anyoneIsWaiting(entry)) {
        this.settle(entry, this.policy.withoutAWorker(entry.job));
      }
    }
    this.policy.settled?.();
  }

  private settle(entry: Queued<Job, Answer>, answer: Answer): void {
    for (const waiter of [...entry.waiters]) {
      waiter.answer(answer);
    }
  }

  private dropAbandoned(): void {
    this.dropQueued = false;
    this.queued = this.queued.filter((entry) => anyoneIsWaiting(entry));
    if (
      this.inFlight !== undefined &&
      !anyoneIsWaiting(this.inFlight) &&
      this.policy.stopAnAbandonedJob
    ) {
      this.stopWorker();
    }
    this.postNext();
    this.policy.settled?.();
  }
}

export function rememberUpTo<Value>(
  cache: Map<string, Value>,
  limit: number,
  key: string,
  value: Value
): void {
  if (cache.size >= limit) {
    const oldest = cache.keys().next();
    if (oldest.done !== true) cache.delete(oldest.value);
  }
  cache.set(key, value);
}
