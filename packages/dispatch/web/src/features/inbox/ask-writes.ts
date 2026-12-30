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
import {
  type HeldRetry,
  type KeptEnding,
  type KeptRetryHold,
  type KeptRetrySurface,
  type KeyedWriteOptions,
  type SubjectWriteOptions,
  type SubjectWrites,
  type SurfaceHold,
  takesKeptRefusal,
  useKeyedWrite,
  useSubjectWrites,
} from "../writes/useKeyedWrite";
import {
  useWriteSelection,
  useWrites,
  type WriteOutcome,
  type Writes,
} from "../writes/write-store";

export interface AskPress {
  readonly ask: Ask;
}

export function pressAsk({ ask }: AskPress): string {
  return ask.id;
}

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
  const { mutate, owns, retryOf } = useKeyedWrite<TData, P, TContext>({
    ...options,
    onEndedElsewhere: (press, refusal) => {
      if (refusal !== undefined) return decide(press, refusal);
      setNewest((current) => {
        const askId = askIdOf(press);
        return current.get(askId)?.press === press ? without(current, askId) : current;
      });
    },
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
        const { failure, press } = entry;
        holdOut(press);
        retryOf(press, failure);
      },
    };
  }, [askIdOf, forgetLanded, mutate, newest, owns, retries, retryOf]);
}

export const InAskRowContext = createContext(false);

interface AskRetry {
  readonly ask: string;
  readonly subject: string;
}

interface AskHeldRetry extends AskRetry, HeldRetry {}

export class AskRetryRefusals {
  readonly #writes: Writes;
  readonly #held = new Map<string, AskHeldRetry>();
  readonly #retried = new Map<number, AskRetry & { readonly surface: KeptRetrySurface }>();
  readonly #drawn = new Map<string, Set<KeptRetrySurface>>();
  readonly #listeners = new Set<() => void>();

  constructor(writes: Writes) {
    this.#writes = writes;
  }

  open(): () => void {
    return this.#writes.onOutcome(this.#decided);
  }

  forAsk(ask: string): KeptRetryHold {
    return {
      draw: this.#draw,
      heldOf: this.#heldOf,
      retried: (id, subject, surface) => {
        this.#retried.set(id, { ask, subject, surface });
      },
      subscribe: this.subscribe,
    };
  }

  readonly heldOfAsk = (ask: string): AskHeldRetry | undefined => {
    let newest: AskHeldRetry | undefined;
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

  readonly #heldOf = (subject: string): HeldRetry | undefined => this.#held.get(subject);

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
    const pressed = this.#retried.get(write.id);
    this.#retried.delete(write.id);
    const retry = pressed ?? [...this.#held.values()].find(({ id }) => id === write.id);
    if (retry === undefined) return;
    const { ask, subject } = retry;
    const surface = this.#sayerOf(subject, pressed?.surface);
    this.#held.delete(subject);
    if (outcome.kind === "refused") {
      if (takesKeptRefusal(surface?.onKeptError(), outcome.refusal, write)) {
        this.#writes.supersede(write.id);
      } else {
        const alert = pressed === undefined ? undefined : (surface ?? "row");
        this.#held.set(subject, { alert, ask, id: write.id, subject });
      }
    }
    this.#publish();
  };

  #sayerOf(subject: string, pressed: KeptRetrySurface | undefined): KeptRetrySurface | undefined {
    const drawn = this.#drawn.get(subject);
    if (drawn === undefined) return undefined;
    if (pressed !== undefined && drawn.has(pressed)) return pressed;
    return [...drawn].find((surface) => !surface.inRow);
  }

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

export interface HeldRefusal extends KeptEnding {
  readonly alert: HeldRetry["alert"];
  readonly subject: string;
}

export function useHeldRefusalOf(
  refusals: AskRetryRefusals,
  askId: string
): HeldRefusal | undefined {
  const writes = useWrites();
  const read = () => refusals.heldOfAsk(askId);
  const held = useSyncExternalStore(refusals.subscribe, read, read);
  const id = held?.id;
  const row = useWriteSelection(`held:${id ?? ""}`, id === undefined ? [] : [{ id }], (rows) =>
    rows.find((each) => each.id === id)
  );
  if (held === undefined || row?.status !== "refused") return undefined;
  const request = writes.requestOf(row.id);
  if (request === undefined) return undefined;
  const { method, repeatActsAgain } = request;
  return {
    alert: held.alert,
    method,
    refusal: row.refusal,
    repeatActsAgain,
    subject: held.subject,
  };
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
