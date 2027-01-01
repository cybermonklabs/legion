import { useQueryClient } from "@tanstack/react-query";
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
  keptRefusedRow,
  type SubjectWriteOptions,
  type SubjectWrites,
  type SurfaceHold,
  useKeyedWrite,
  useSubjectWrites,
} from "../writes/useKeyedWrite";
import {
  useWriteSelection,
  useWrites,
  type WriteOutcome,
  type Writes,
} from "../writes/write-store";
import { askReadHeld } from "./ask-read-copy";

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
  const queryClient = useQueryClient();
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
        if (askReadHeld(queryClient, askIdOf(press))) return;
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
  }, [askIdOf, forgetLanded, mutate, newest, owns, queryClient, retries, retryOf]);
}

export const InAskRowContext = createContext(false);

interface AskHeldRetry extends HeldRetry {
  readonly ask: string;
}

export class AskRetryRefusals {
  readonly #writes: Writes;
  readonly #held = new Map<string, AskHeldRetry>();
  readonly #retried = new Map<
    number,
    { readonly ask: string; readonly surface: KeptRetrySurface }
  >();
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
      heldOf: this.heldOf,
      retried: (id, surface) => {
        this.#retried.set(id, { ask, surface });
      },
      subscribe: this.subscribe,
    };
  }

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

  readonly heldOf = (subject: string): HeldRetry | undefined => this.#held.get(subject);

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
    if (this.#held.get(subject)?.alert !== place) return;
    this.#held.delete(subject);
    this.#publish();
  }

  readonly #decided = ({ kind, write }: WriteOutcome): void => {
    const { id, subject } = write;
    const pressed = this.#retried.get(id);
    this.#retried.delete(id);
    if (subject === undefined) return;
    if (pressed !== undefined && kind === "refused") {
      const alert = this.#sayerOf(subject, pressed.surface) ?? "row";
      this.#held.set(subject, { alert, ask: pressed.ask, id });
    } else if (this.#held.get(subject)?.id === id) this.#held.delete(subject);
    else return;
    this.#publish();
  };

  #sayerOf(subject: string, pressed: KeptRetrySurface): KeptRetrySurface | undefined {
    const drawn = this.#drawn.get(subject);
    if (drawn === undefined) return undefined;
    if (drawn.has(pressed)) return pressed;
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
  readonly about: string | undefined;
  readonly alert: boolean;
  readonly subject: string | undefined;
}

export function useHeldRefusalOf(
  {
    owns,
    retries,
  }: { readonly owns: (key: string) => boolean; readonly retries: AskRetryRefusals },
  ...subjects: readonly string[]
): HeldRefusal | undefined {
  const writes = useWrites();
  const row = useWriteSelection(
    "held",
    subjects.map((subject) => ({ subject })),
    (rows) => keptRefusedRow(writes, rows, owns)
  );
  const read = () => (row?.subject === undefined ? undefined : retries.heldOf(row.subject));
  const held = useSyncExternalStore(retries.subscribe, read, read);
  const request = row === undefined ? undefined : writes.requestOf(row.id);
  if (row === undefined || request === undefined) return undefined;
  return {
    about: row.about,
    alert: held?.id === row.id && held.alert === "row",
    method: request.method,
    refusal: row.refusal,
    repeatActsAgain: request.repeatActsAgain,
    subject: row.subject,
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
