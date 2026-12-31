import { Actor, type Step } from "./actor";
import type { NativeClock } from "./clock";
import type { SessionMailOptions } from "./follows";
import type { HostWord, SessionGiven, SessionMailHost } from "./host";
import {
  newSession,
  openCalls,
  type Session,
  type SessionAct,
  type SessionAnswer,
  type SessionEvent,
  type SessionItem,
  type SessionRequest,
  step,
} from "./session";

export interface SessionActorOptions {
  readonly session: string;
  readonly options: SessionMailOptions;
  readonly clock: NativeClock;
  readonly random: () => number;
  readonly host: SessionMailHost;
  readonly send: (
    request: SessionRequest,
    answer: (answer: SessionAnswer) => void,
    malformed: () => void
  ) => () => void;
  readonly moved: () => void;
  readonly signInAgain: (done: () => void) => void;
  readonly beatBy: (at: number) => void;
  readonly ready: () => void;
  readonly endPresence: () => void;
  readonly line: (line: Extract<SessionAct, { kind: "line" }>) => void;
  readonly failed: (what: string, error: unknown) => void;
}

function givenOf(item: SessionItem, answer: (word: HostWord) => void): SessionGiven {
  if (item.kind !== "gap") return { ...item, answer };
  const { followsSlept, gap } = item;
  return { kind: "gap", gap: { ...gap, ...(followsSlept ? { followsSlept } : {}) }, answer };
}

/** Carries out the session step's acts without making mail decisions. */
export class SessionActor extends Actor<Session, SessionEvent, SessionAct> {
  readonly #options: SessionActorOptions;

  constructor(options: SessionActorOptions) {
    super(options.clock, newSession({ session: options.session, options: options.options }));
    this.#options = options;
    this.#takeHandled(options.options.handledBefore);
  }

  get session(): Session {
    return this.known;
  }

  protected step(state: Session, event: SessionEvent, now: number): Step<Session, SessionAct> {
    return step(state, event, now, this.#options.random);
  }

  protected openCalls(state: Session): ReadonlySet<number> {
    return openCalls(state);
  }

  protected moved(): void {
    this.#options.moved();
  }

  protected carryOut(act: SessionAct): void {
    const { host } = this.#options;
    switch (act.kind) {
      case "call":
        this.#attempt(act.request.verb, () =>
          this.request(act.call, () =>
            this.#options.send(
              act.request,
              (answer) => this.on({ kind: "answer", call: act.call, answer }),
              () => this.on({ kind: "malformed", call: act.call })
            )
          )
        );
        return;
      case "give": {
        let failed = false;
        const failure = (error: unknown) => {
          if (failed) return;
          failed = true;
          this.on({ kind: "failure", call: act.call, error });
        };
        try {
          const going = host.give(
            givenOf(act.item, (word) => this.on({ kind: "word", call: act.call, word }))
          );
          if (going !== undefined) {
            going.catch(failure);
            this.awaitStart();
          }
        } catch (error) {
          failure(error);
        }
        return;
      }
      case "save":
        this.#durable(
          "save",
          () => host.save(act.news),
          () => this.on({ kind: "saved", id: act.id }),
          () => this.on({ kind: "save-failed", id: act.id })
        );
        return;
      case "whole":
        this.#durable(
          "whole",
          () => host.wholeList(),
          (words) => this.on({ kind: "whole", words }),
          () => this.on({ kind: "whole-failed" })
        );
        return;
      case "tell":
        this.#attempt("tellSession", () => host.tellSession(act.notice));
        return;
      case "beat-by":
        this.#options.beatBy(act.at);
        return;
      case "ready":
        this.#options.ready();
        return;
      case "sign-in-again":
        this.#options.signInAgain(() => this.on({ kind: "signed-in-again" }));
        return;
      case "end-presence":
        this.#options.endPresence();
        return;
      case "project-removed":
        this.#options.line({
          kind: "line",
          what: `project-removed:${act.project}`,
          messageId: act.messageId,
          since: this.#options.clock.now(),
        });
        return;
      case "failed":
        this.#options.failed("give", act.error);
        return;
      case "line":
        this.#options.line(act);
        return;
    }
  }

  #takeHandled(handled: SessionMailOptions["handledBefore"]): void {
    if (!(handled instanceof Promise)) return;
    handled.then(
      (ids) => this.on({ kind: "handled-before", ids }),
      (error) => {
        this.#options.failed("handledBefore", error);
        this.on({ kind: "handled-before", ids: [] });
      }
    );
  }

  #durable<T>(
    what: string,
    run: () => Promise<T>,
    done: (value: T) => void,
    failed: () => void
  ): void {
    let settled = false;
    const failure = (error: unknown) => {
      if (settled) return;
      settled = true;
      failed();
      this.#options.failed(what, error);
    };
    try {
      run().then((value) => {
        if (settled) return;
        settled = true;
        done(value);
      }, failure);
    } catch (error) {
      failure(error);
    }
  }

  #attempt(what: string, run: () => void): void {
    try {
      run();
    } catch (error) {
      this.#options.failed(what, error);
    }
  }
}
