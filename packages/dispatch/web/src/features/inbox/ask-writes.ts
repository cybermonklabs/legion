import {
  type Context,
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";

import type { Ask } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { SendStoppedError } from "../writes/keyed-write";
import {
  type HeldRetryRefusal,
  type KeptRetryHold,
  type KeptRetrySurface,
  type KeyedWriteOptions,
  type SubjectWriteOptions,
  type SubjectWrites,
  type SurfaceHold,
  useKeyedWrite,
  useSubjectWrites,
} from "../writes/useKeyedWrite";
import { useWrites, type Write, type WriteOutcome, type Writes } from "../writes/write-store";

export interface AskPress {
  readonly ask: Ask;
}

export function pressAsk({ ask }: AskPress): string {
  return ask.id;
}

/** The newest press of one ask's write of one kind in an Inbox, and what became of it: `out`
 *  until Dispatch decides it, then `landed` where the kind keeps a landed press (`keepsLanded`),
 *  or `failed` with the error Dispatch refused it with or the reader's stop. `at` is when the
 *  press was made; `order` identifies that attempt across kinds, including a Retry of the same
 *  values; `madeUnder` is the press the reader made that attempt under (`pressOfWrite`). The next
 *  press of the ask takes its place. */
export type AskPressState<P> =
  | {
      readonly at: number;
      readonly madeUnder: WritePress;
      readonly order: number;
      readonly press: P;
      readonly state: "landed" | "out";
    }
  | {
      readonly at: number;
      readonly failure: Error;
      readonly madeUnder: WritePress;
      readonly order: number;
      readonly press: P;
      readonly state: "failed";
    };

export interface AskWrites<P> {
  readonly forget: (askId: string) => void;
  readonly forgetLanded: (askId: string) => void;
  readonly live: ReadonlySet<string>;
  readonly newest: ReadonlyMap<string, AskPressState<P>>;
  readonly out: ReadonlySet<string>;
  readonly owns: (key: string) => boolean;
  readonly retries: AskRetryRefusals;
  readonly press: (press: P) => void;
  readonly retry: (askId: string) => void;
}

function without<V>(entries: ReadonlyMap<string, V>, askId: string): Map<string, V> {
  const next = new Map(entries);
  next.delete(askId);
  return next;
}

let nextPressOrder = 0;

export function useAskWrites<TData, P, TContext = unknown>(
  askIdOf: (press: P) => string,
  options: KeyedWriteOptions<TData, P, TContext>,
  keepsLanded?: (askId: string) => boolean
): AskWrites<P> {
  const [newest, setNewest] = useState<ReadonlyMap<string, AskPressState<P>>>(() => new Map());
  const retries = useAskRetryRefusals();
  const decide = (press: P, failure: Error | undefined) =>
    setNewest((current) => {
      const askId = askIdOf(press);
      const entry = current.get(askId);
      if (entry?.press !== press) return current;
      if (failure !== undefined) {
        return new Map(current).set(askId, { ...entry, failure, state: "failed" });
      }
      if (keepsLanded?.(askId) !== true) return without(current, askId);
      return new Map(current).set(askId, {
        at: entry.at,
        madeUnder: entry.madeUnder,
        order: entry.order,
        press,
        state: "landed",
      });
    });
  const { again, mutate, owns, stopped } = useKeyedWrite<TData, P, TContext>({
    ...options,
    onError: (error, press, result, context) => {
      options.onError?.(error, press, result, context);
      decide(press, error);
    },
    onSuccess: (data, press, result, context) => {
      options.onSuccess?.(data, press, result, context);
      decide(press, undefined);
    },
  });
  const forgetLanded = useCallback(
    (askId: string) =>
      setNewest((current) =>
        current.get(askId)?.state === "landed" ? without(current, askId) : current
      ),
    []
  );
  return useMemo(() => {
    const out = new Set<string>();
    const live = new Set<string>();
    for (const [askId, { state }] of newest) {
      if (state === "out") out.add(askId);
      if (state !== "landed") live.add(askId);
    }
    const holdOut = (press: P) => {
      const askId = askIdOf(press);
      retries.forget(askId);
      const entry: AskPressState<P> = {
        at: Date.now(),
        madeUnder: pressOfWrite(),
        order: ++nextPressOrder,
        press,
        state: "out",
      };
      setNewest((current) => new Map(current).set(askId, entry));
    };
    return {
      forget: (askId: string) => {
        retries.forget(askId);
        setNewest((current) => {
          const state = current.get(askId)?.state;
          return state === undefined || state === "out" ? current : without(current, askId);
        });
      },
      forgetLanded,
      live,
      newest,
      out,
      owns,
      press: (press: P) => {
        holdOut(press);
        mutate(press);
      },
      retries,
      retry: (askId: string) => {
        const entry = newest.get(askId);
        if (entry?.state !== "failed") return;
        const { press } = entry;
        holdOut(press);
        const kept = stopped((variables) => variables === press);
        if (kept === undefined || !again(kept)) mutate(press);
      },
    };
  }, [again, askIdOf, forgetLanded, mutate, newest, owns, retries, stopped]);
}

export const InAskRowContext = createContext(false);

interface AskHeldRefusal extends HeldRetryRefusal {
  readonly ask: string;
}

interface AskKeptRetry {
  readonly ask: string;
  readonly refusal: SendStoppedError;
  readonly subject: string;
  readonly surface: KeptRetrySurface;
}

export class AskRetryRefusals {
  readonly #writes: Writes;
  readonly #held = new Map<string, AskHeldRefusal>();
  readonly #retried = new Map<number, AskKeptRetry>();
  readonly #drawn = new Map<string, Set<KeptRetrySurface>>();
  readonly #listeners = new Set<() => void>();

  constructor(writes: Writes) {
    this.#writes = writes;
  }

  open(): () => void {
    const outcomes = this.#writes.onOutcome(this.#decided);
    const changes = this.#writes.subscribe(this.#changed);
    return () => {
      outcomes();
      changes();
    };
  }

  forAsk(ask: string): KeptRetryHold {
    return {
      draw: this.#draw,
      refusalOf: this.#refusalOf,
      retried: (id, subject, refusal, surface) => {
        this.#retried.set(id, { ask, refusal, subject, surface });
      },
      subscribe: this.subscribe,
    };
  }

  readonly refusalOfAsk = (ask: string): HeldRetryRefusal | undefined => {
    let newest: AskHeldRefusal | undefined;
    for (const held of this.#held.values()) {
      if (held.ask === ask) newest = held;
    }
    return newest;
  };

  readonly forget = (ask: string): void => {
    let forgot = false;
    for (const [subject, held] of this.#held) {
      if (held.ask !== ask) continue;
      this.#held.delete(subject);
      forgot = true;
    }
    if (forgot) this.#publish();
  };

  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  };

  readonly #refusalOf = (subject: string): HeldRetryRefusal | undefined => this.#held.get(subject);

  readonly #draw = (subject: string, surface: KeptRetrySurface): (() => void) => {
    const surfaces = this.#drawn.get(subject) ?? new Set<KeptRetrySurface>();
    surfaces.add(surface);
    this.#drawn.set(subject, surfaces);
    if (!surface.inRow) this.#said(subject, "row");
    return () => {
      surfaces.delete(surface);
      if (surfaces.size === 0 && this.#drawn.get(subject) === surfaces) {
        this.#drawn.delete(subject);
      }
      this.#said(subject, surface);
      if (surface.inRow) this.#said(subject, "row");
    };
  };

  #said(subject: string, place: KeptRetrySurface | "row"): void {
    const held = this.#held.get(subject);
    if (held?.alert !== place) return;
    this.#held.set(subject, { ...held, alert: undefined });
    this.#publish();
  }

  readonly #decided = (outcome: WriteOutcome): void => {
    const { write } = outcome;
    const retry = this.#retried.get(write.id);
    if (retry !== undefined) {
      this.#retried.delete(write.id);
      if (outcome.kind === "refused" && !(outcome.refusal instanceof SendStoppedError)) {
        this.#refused(retry, write, outcome.refusal);
      }
    }
    if (this.#retried.size === 0) return;
    const rows = this.#writes.rows();
    for (const id of this.#retried.keys()) {
      if (!rows.some((row) => row.id === id)) this.#retried.delete(id);
    }
  };

  #refused(retry: AskKeptRetry, write: Write, refused: Error): void {
    const sayer = this.#sayerOf(retry);
    const said = sayer?.onKeptError();
    if (said?.(refused, write) === true) {
      this.#writes.supersede(write.id);
      return;
    }
    const row = this.#writes.rows().find((each) => each.id === write.id);
    if (row?.status !== "refused" || row.refusal !== refused) return;
    this.#held.delete(retry.subject);
    this.#held.set(retry.subject, {
      alert: sayer === undefined ? "row" : said === undefined ? sayer : undefined,
      ask: retry.ask,
      id: write.id,
      refusal: retry.refusal,
      refused,
    });
    this.#publish();
  }

  #sayerOf(retry: AskKeptRetry): KeptRetrySurface | undefined {
    const drawn = this.#drawn.get(retry.subject);
    if (drawn === undefined) return undefined;
    if (drawn.has(retry.surface)) return retry.surface;
    for (const surface of drawn) {
      if (!surface.inRow) return surface;
    }
    return undefined;
  }

  readonly #changed = (): void => {
    if (this.#held.size === 0) return;
    const rows = this.#writes.rows();
    let gone = false;
    for (const [subject, held] of this.#held) {
      const row = rows.find((each) => each.id === held.id);
      if (row?.status === "refused" && row.refusal === held.refused) continue;
      this.#held.delete(subject);
      gone = true;
    }
    if (gone) this.#publish();
  };

  #publish(): void {
    for (const listener of this.#listeners) listener();
  }
}

function useAskRetryRefusals(): AskRetryRefusals {
  const writes = useWrites();
  const [refusals] = useState(() => new AskRetryRefusals(writes));
  useEffect(() => refusals.open(), [refusals]);
  return refusals;
}

export function useHeldRefusalOf(
  refusals: AskRetryRefusals,
  askId: string
): HeldRetryRefusal | undefined {
  const read = () => refusals.refusalOfAsk(askId);
  return useSyncExternalStore(refusals.subscribe, read, read);
}

export function useInboxSubject<TData>(
  writes: { readonly owns: (key: string) => boolean; readonly retries?: AskRetryRefusals },
  askId: string,
  options: SubjectWriteOptions<TData>,
  pressedHere: boolean
): SubjectWrites {
  const inRow = useContext(InAskRowContext);
  const { retries } = writes;
  const hold = useMemo<SurfaceHold | undefined>(
    () => (retries === undefined ? undefined : { inRow, retries: retries.forAsk(askId) }),
    [askId, inRow, retries]
  );
  return useSubjectWrites<TData>({
    ...options,
    hold,
    own: {
      lateName: pressedHere ? "pressed-here" : "",
      lateOf: () => pressedHere,
      owns: writes.owns,
    },
  });
}

export const NO_INBOX = { owns: () => false } as const;

export function useInboxWrites<W>(context: Context<W | undefined>): W {
  const writes = useContext(context);
  if (writes === undefined) {
    throw new Error("An Inbox's ask writes are read outside an Inbox");
  }
  return writes;
}
