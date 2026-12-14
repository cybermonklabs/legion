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
import { SendStoppedError, stillShown } from "../writes/keyed-write";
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
import {
  useHeldStops,
  useWrites,
  type Write,
  type WriteOutcome,
  type Writes,
} from "../writes/write-store";

/** What every press a card makes of an ask carries - a hand-on, an answer, a decline, a reply, a
 *  question back: the ask it is of. `retry()` runs the newest render's `request` and callbacks
 *  with the press's own values (`useKeyedWrite`), and a host may draw one card for one ask after
 *  another, so the ask a write is sent to, what it changes in the Inbox's read and the ask the
 *  Inbox holds are the press's, whichever ask the card shows. */
export interface AskPress {
  readonly ask: Ask;
}

/** The ask a press of a card's ask write is of (`useAskWrites`'s `askIdOf`). */
export function pressAsk({ ask }: AskPress): string {
  return ask.id;
}

/** The newest press of one ask's write of one kind in an Inbox, and what became of it: `out`
 *  until Dispatch decides it, then `landed` where the kind keeps a landed press (`keepsLanded`),
 *  or `failed` with the error Dispatch refused it with or the reader's stop. `at` is when the
 *  press was made; `order` identifies that attempt across kinds, including a Retry of the same
 *  values. The next press of the ask takes its place. */
export type AskPressState<P> =
  | {
      readonly at: number;
      readonly order: number;
      readonly press: P;
      readonly state: "landed" | "out";
    }
  | {
      readonly at: number;
      readonly order: number;
      readonly failure: Error;
      readonly press: P;
      readonly state: "failed";
    };

/** One kind of an Inbox's ask writes - its snoozes, its hand-ons, its answers, its declines, its
 *  questions back or its replies - held by ask (`useAskWrites`). */
export interface AskWrites<P> {
  /** Lets go of the newest press of `askId` once Dispatch has decided it, its refusal with it.
   *  A press that is out stays: it is Dispatch's to decide. */
  readonly forget: (askId: string) => void;
  /** Lets go of the newest press of `askId` where it has landed. A press that is out or failed
   *  stays. The same function on every render. */
  readonly forgetLanded: (askId: string) => void;
  /** The asks whose newest press is out or failed. The Inbox marks each one as the reader's own
   *  write (`writtenHere`) while it is here: a write marks its ask while it is pending or failed,
   *  so a row whose write Dispatch refused, or the reader stopped, that then leaves the list is
   *  the reader's own move too, and the open row's reading column moves on rather than saying
   *  it left. */
  readonly live: ReadonlySet<string>;
  /** The newest press of each ask this kind has written, by ask. */
  readonly newest: ReadonlyMap<string, AskPressState<P>>;
  /** The asks whose write is out. The Inbox keeps each one's row where the reader saw it until
   *  the write lands (`heldRow`). A refused or stopped write is not out, so the next read of the
   *  Inbox places its row. */
  readonly out: ReadonlySet<string>;
  /** Whether the write pressed under `key` is a press of these writes: every surface drawn for
   *  its ask shows it through the press's state here, as the Inbox's own, and never as a write
   *  of the ask's subject it did not press (`useInboxSubject`). */
  readonly owns: (key: string) => boolean;
  /** Dispatch's refusals of the own Retries of kept writes that surfaces of this kind press,
   *  held by ask (`AskRetryRefusals`): the ask's next press, here, lets them go, as it lets go of
   *  a refused press's refusal. */
  readonly retries: AskRetryRefusals;
  /** Makes `press`. It is out from this call on, in the commit of the reader's own press, so the
   *  Inbox holds the row before the press's optimistic change reaches the cache. */
  readonly press: (press: P) => void;
  /** Makes the failed press of `askId` again: under its own key where the reader stopped it
   *  (`again`), else as a new press of the same values. Nothing where its newest press did not
   *  fail. */
  readonly retry: (askId: string) => void;
}

/** `entries` without the entry of `askId`. */
function without<V>(entries: ReadonlyMap<string, V>, askId: string): Map<string, V> {
  const next = new Map(entries);
  next.delete(askId);
  return next;
}

// Shared by kinds so an Inbox can distinguish a later Retry from the same press's earlier try,
// even where both presses happened under the same millisecond of a held clock.
let nextPressOrder = 0;

/**
 * One kind of an Inbox's ask writes, held by ask in the Inbox's own state rather than by the
 * control that pressed. A control can go while its write is out: the reading column's head and
 * card go whenever the reader moves the selection. So the write, its row's hold and its refusal
 * outlive the control, and every control drawn for the ask shows that ask's one write of this
 * kind, whichever control pressed it. So does Dispatch's refusal of a control's own Retry of a
 * kept write of this kind (`retries`, `AskRetryRefusals`).
 *
 * One write hook makes the presses of every ask (`useKeyedWrite`, over `options`), so more than
 * one can be out at once. Each press carries the ask it is of (`askIdOf`), and a Retry runs the
 * newest render's `write` with the press's own values, so every byte a Retry sends rides in the
 * press. A refusal stays with its ask until the ask's next press, or until a control lets it go
 * (`forget`), and so does a refused Retry of a kept write the hold holds for the ask. Pending
 * changes retrying or discarding a stopped write also ends its note here.
 * `options.onError` runs before the press is decided failed, so a rollback is in the cache
 * before the Inbox lets go of the row, and the render that lets go of it draws the row as the
 * rollback left it.
 *
 * A press that lands is let go of as it lands, unless `keepsLanded` answers true for its ask:
 * then it stays, `landed`, until `forgetLanded` or the ask's next press. A kind whose surfaces
 * read nothing of a landed press keeps none, so its entries do not grow with each ask written
 * while the Inbox stays.
 *
 * `askIdOf` names the ask of a press; a module's own function, so it is the same on every render.
 */
export function useAskWrites<TData, P, TContext = unknown>(
  askIdOf: (press: P) => string,
  options: KeyedWriteOptions<TData, P, TContext>,
  keepsLanded?: (askId: string) => boolean
): AskWrites<P> {
  const [newest, setNewest] = useState<ReadonlyMap<string, AskPressState<P>>>(() => new Map());
  const held = useHeldStops();
  const retries = useAskRetryRefusals();
  // Dispatch's decision on `press`: a landing (`failure` undefined) or a refusal or a stop. Where
  // a newer press of the same ask has taken this press's place, the decision changes nothing.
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
  const result = useMemo(() => {
    // Hide a stop even if Pending changes removed it before this hook received the failure.
    let filtered: Map<string, AskPressState<P>> | undefined;
    const out = new Set<string>();
    const live = new Set<string>();
    for (const [askId, entry] of newest) {
      const { state } = entry;
      if (state === "failed" && !stillShown(held, entry.failure)) {
        filtered ??= new Map(newest);
        filtered.delete(askId);
        continue;
      }
      if (state === "out") out.add(askId);
      if (state !== "landed") live.add(askId);
    }
    const shown = filtered ?? newest;
    // The ask's next press takes the place of its last one, and of a refused Retry the hold
    // holds for the ask.
    const holdOut = (press: P) => {
      const askId = askIdOf(press);
      retries.forget(askId);
      const entry: AskPressState<P> = {
        at: Date.now(),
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
      newest: shown,
      out,
      owns,
      press: (press: P) => {
        holdOut(press);
        mutate(press);
      },
      retries,
      retry: (askId: string) => {
        const entry = shown.get(askId);
        if (entry?.state !== "failed") return;
        const { press } = entry;
        holdOut(press);
        const kept = stopped((variables) => variables === press);
        if (kept === undefined || !again(kept)) mutate(press);
      },
    };
  }, [again, askIdOf, forgetLanded, held, mutate, newest, owns, retries, stopped]);
  // Drop stopped presses the store no longer holds, rather than keeping their drafts in this map.
  if (result.newest !== newest) setNewest(result.newest);
  return result;
}

/** Whether the surfaces drawn under it are drawn in a question's short row beside the reading
 *  column (`AskShortRow`) rather than in the column or in a card of the list: the row of an ask
 *  says a refusal the Inbox holds for it as an `alert` where the hold announces it there
 *  (`AskRetryRefusals`). */
export const InAskRowContext = createContext(false);

/** A refusal one kind of the Inbox's ask writes holds (`AskRetryRefusals`), with its ask. */
interface AskHeldRefusal extends HeldRetryRefusal {
  readonly ask: string;
}

/** A surface's own Retry of a kept write of `subject`, an ask's, that the hold follows until
 *  Dispatch decides it: the `SendStoppedError` the write was kept under, and the surface. */
interface AskKeptRetry {
  readonly ask: string;
  readonly refusal: SendStoppedError;
  readonly subject: string;
  readonly surface: KeptRetrySurface;
}

/**
 * Dispatch's refusals of the own Retries of kept writes that surfaces of one kind of the Inbox's
 * ask writes press (`kept.retry()`), held with their ask in the Inbox's own state, as a refused
 * press of that kind is held (`useAskWrites`): the reading column's head and card go whenever the
 * reader moves the selection, and the refusal outlives them.
 *
 * The hold, not the surface, hears the refusal (`KeptRetryHold`), whether or not the surface that
 * pressed the Retry is still drawn for its subject (`draw`), and announces it once, as it
 * arrives, on one surface drawn for the subject: the one that pressed the Retry, where it is
 * still drawn; else, of the surfaces drawn for the subject outside the ask's row
 * (`KeptRetrySurface.inRow`), the one drawn for it longest. This includes the ask's head or card
 * drawn again once the reader selected the ask again while the Retry was out. That surface says
 * it as the one that pressed would: it is told through its `onKeptError`, which says it as its own
 * `alert`, or, where it names none, its kept note is the `alert` (`HeldRetryRefusal.alert`, the
 * surface). Where no such surface is drawn, the ask's row says it as its `alert` (`"row"`), as it
 * says a refused press of the same kind. From then on every display of the refusal is plain
 * text: the surface's alert ends as that surface goes, and the row's as the row's own surface
 * for the subject goes, or as a surface drawn outside the row is drawn for the subject again,
 * which is the ask's head or card drawn for it once the reader selects it again.
 *
 * The store keeps the refused write, so a surface drawn for the subject later shows it with its
 * Retry and Discard, and Pending changes names it with no `alert` role; the hold does not let it
 * go (`Writes.supersede`), but for a refusal the surface keeps in a store of its own that
 * outlives it, which its `onKeptError` says by answering `true` (a form refusal,
 * `setFormRefusal`): that one the hold does not hold a second time, and the store lets the write
 * go as it does outside the Inbox.
 *
 * A refusal is held while the store holds its write refused with that very error: a Retry, the
 * surface's own or Pending changes', makes the write again, and a Discard drops it, and either
 * lets the refusal go. So does the ask's next press of this kind (`forget`). A Retry the store
 * let go of with no outcome (a sign-out) is followed no longer from the next outcome on, so
 * nothing here grows while the Inbox stays.
 */
export class AskRetryRefusals {
  readonly #writes: Writes;
  /** Each refusal held, by the subject it is of, the newest last. */
  readonly #held = new Map<string, AskHeldRefusal>();
  /** Each own Retry out, by the id of its write. */
  readonly #retried = new Map<number, AskKeptRetry>();
  /** The surfaces drawn for each subject, in the order they were drawn. */
  readonly #drawn = new Map<string, Set<KeptRetrySurface>>();
  readonly #listeners = new Set<() => void>();

  constructor(writes: Writes) {
    this.#writes = writes;
  }

  /** Follows the store's outcomes and changes until the returned function is called: while the
   *  Inbox is drawn. */
  open(): () => void {
    const outcomes = this.#writes.onOutcome(this.#decided);
    const changes = this.#writes.subscribe(this.#changed);
    return () => {
      outcomes();
      changes();
    };
  }

  /** The hold as a surface drawn for `ask` reads it: each of its Retries is the ask's. */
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

  /** The newest refusal held of `ask`, whatever its subject: what the ask's row says. */
  readonly refusalOfAsk = (ask: string): HeldRetryRefusal | undefined => {
    let newest: AskHeldRefusal | undefined;
    for (const held of this.#held.values()) {
      if (held.ask === ask) newest = held;
    }
    return newest;
  };

  /** Lets go of every refusal held of `ask`: its next press of this kind. */
  readonly forget = (ask: string): void => {
    let forgot = false;
    for (const [subject, held] of this.#held) {
      if (held.ask !== ask) continue;
      this.#held.delete(subject);
      forgot = true;
    }
    if (forgot) this.#publish();
  };

  /** Tells `listener` each time a refusal is held, let go of, or said. */
  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  };

  readonly #refusalOf = (subject: string): HeldRetryRefusal | undefined => this.#held.get(subject);

  readonly #draw = (subject: string, surface: KeptRetrySurface): (() => void) => {
    const surfaces = this.#drawn.get(subject) ?? new Set<KeptRetrySurface>();
    surfaces.add(surface);
    this.#drawn.set(subject, surfaces);
    // The ask's head or card drawn for the subject again: a refusal its row said is said, and is
    // plain text wherever it is drawn from here on.
    if (!surface.inRow) this.#said(subject, "row");
    return () => {
      surfaces.delete(surface);
      if (surfaces.size === 0 && this.#drawn.get(subject) === surfaces) {
        this.#drawn.delete(subject);
      }
      // A surface's alert ends as it goes. So does the row's, as the row's own surface for the
      // subject goes: that display was its one announcement, though no head or card is drawn for
      // the subject after it (a card that draws its ask's settled record is drawn for none).
      this.#said(subject, surface);
      if (surface.inRow) this.#said(subject, "row");
    };
  };

  /** The refusal of `subject` is no `alert` from now on where `place` was the one saying it. */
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

  /** Dispatch refused `retry` with `refused`, which is no stop: the surface drawn for its subject
   *  that `#sayerOf` names says it as the surface that pressed it would, through its
   *  `onKeptError` or, where it names none, as the `alert` of its kept note; where none is drawn,
   *  the ask's row says it. The hold keeps it for every surface drawn for the subject after that
   *  one, and for the ask's row. */
  #refused(retry: AskKeptRetry, write: Write, refused: Error): void {
    const sayer = this.#sayerOf(retry);
    const said = sayer?.onKeptError();
    if (said?.(refused, write) === true) {
      // The surface keeps the refusal in a store of its own that outlives it, and says it from
      // there: Pending changes never says it a second time.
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

  /** The surface that says Dispatch's refusal of `retry`: the one that pressed it, where that one
   *  is still drawn for its subject; else, of the surfaces drawn for the subject outside the ask's
   *  row (`KeptRetrySurface.inRow`), the one drawn for it longest, which is the first of them in
   *  the subject's set in `#drawn`; else none. */
  #sayerOf(retry: AskKeptRetry): KeptRetrySurface | undefined {
    const drawn = this.#drawn.get(retry.subject);
    if (drawn === undefined) return undefined;
    if (drawn.has(retry.surface)) return retry.surface;
    for (const surface of drawn) {
      if (!surface.inRow) return surface;
    }
    return undefined;
  }

  /** Lets go of each refusal whose write the store holds refused with it no longer: made again,
   *  or dropped. */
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

/** The hold of one kind of an Inbox's ask writes (`AskRetryRefusals`), which follows the store
 *  while the Inbox is drawn. */
function useAskRetryRefusals(): AskRetryRefusals {
  const writes = useWrites();
  const [refusals] = useState(() => new AskRetryRefusals(writes));
  useEffect(() => refusals.open(), [refusals]);
  return refusals;
}

/** The newest refusal `refusals` holds of `askId`, which the ask's short row says while the
 *  reading column shows another row: as its one `alert` where the hold announces it there
 *  (`HeldRetryRefusal.alert`), else as plain text. */
export function useHeldRefusalOf(
  refusals: AskRetryRefusals,
  askId: string
): HeldRetryRefusal | undefined {
  const read = () => refusals.refusalOfAsk(askId);
  return useSyncExternalStore(refusals.subscribe, read, read);
}

/** What a surface drawn under an Inbox for one ask, `askId`, reads of its subject's writes
 *  (`drawnFor`, `useSubjectWrites`) beside the Inbox's writes of its kind (`writes`): every press
 *  of those, whichever surface made it, is the surface's own, which it shows through the press's
 *  state in the Inbox and never as a write of the subject it did not press. More than one surface
 *  of one ask can be drawn at once - the reading column's card and an ask block of the document
 *  open in it - so the late state of the Inbox's press is live (`LateWrite.live`) only where
 *  `pressedHere`: on the surface whose own press, or own Retry, that press is. Every other surface
 *  drawn for the ask shows that late state too, but not as its own to announce. Where `writes`
 *  are an Inbox's, the surface is drawn for its subject in their hold (`retries`), which hears
 *  Dispatch's refusal of the surface's own Retry of a kept write and holds it with the ask
 *  (`AskRetryRefusals`); the surface is in the ask's row where `InAskRowContext` says so. */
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

/** The writes `useInboxSubject` takes for a surface drawn outside an Inbox, which owns no press
 *  of one. Its caller passes no `drawnFor` with it: such a surface reads its subject through its
 *  own write (`useKeyedWrite`), so it is drawn for no subject here. */
export const NO_INBOX = { owns: () => false } as const;

/** The writes of one kind of the Inbox around the caller, which provides every kind of its ask
 *  writes (`Inbox`). A list or a row that reads them outside an Inbox is a mistake in the code,
 *  so this throws for one. */
export function useInboxWrites<W>(context: Context<W | undefined>): W {
  const writes = useContext(context);
  if (writes === undefined) {
    throw new Error("An Inbox's ask writes are read outside an Inbox");
  }
  return writes;
}
