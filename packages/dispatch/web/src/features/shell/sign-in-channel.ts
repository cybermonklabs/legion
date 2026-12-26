import { newSendKey } from "../../lib/send-key";

export const OTHER_TABS_ANSWER_MS = 300;

export const SIGN_OUT_RENEW_MS = 2_000;

export const SIGN_OUT_LEASE_MS = 6_000;

export const SIGN_OUT_SETTLE_MS = 2_000;

export function signOutLockName(login: string, tab: string): string {
  return `dispatch-sign-out:${login}:${tab}`;
}

export interface UnsentChange {
  readonly key: string;
  readonly label: string;
}

export interface SignInListener {
  /** The reader another tab announced: a login, or null where nobody is signed in there. */
  readonly changed: (announced: string | null | undefined) => void;
  readonly signingOut: (login: string) => void;
  readonly signedOut: (login: string) => void;
  readonly stillSignedIn: (login: string) => void;
  readonly holderGone: (login: string) => void;
  readonly unsent: (login: string) => readonly UnsentChange[];
}

export interface UnsentElsewhere {
  readonly unsent: readonly UnsentChange[];
  readonly unanswered: boolean;
}

function stringField(data: unknown, field: string): string | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const value: unknown = Reflect.get(data, field);
  return typeof value === "string" ? value : undefined;
}

function unsentIn(data: object): UnsentChange[] {
  const unsent: unknown = Reflect.get(data, "unsent");
  if (!Array.isArray(unsent)) return [];
  return unsent.flatMap((change: unknown) => {
    const key = stringField(change, "key");
    const label = stringField(change, "label");
    return key === undefined || label === undefined ? [] : [{ key, label }];
  });
}

interface Hold {
  readonly login: string;
  readonly lapse: ReturnType<typeof setTimeout> | undefined;
  readonly waiting: AbortController | undefined;
}

export class SignInChannel {
  readonly #channel: BroadcastChannel | undefined;
  readonly #tab = newSendKey();
  readonly #others = new Set<string>();
  #listener: SignInListener | undefined;
  readonly #asks = new Map<string, (tab: string, unsent: readonly UnsentChange[]) => void>();
  readonly #holds = new Map<string, Hold>();
  #renewal: ReturnType<typeof setInterval> | undefined;
  readonly #locks: LockManager | undefined;
  #releaseLock: (() => void) | undefined;

  constructor(
    channel: BroadcastChannel | undefined,
    page: EventTarget | undefined,
    locks?: LockManager
  ) {
    this.#channel = channel;
    this.#locks = locks;
    if (channel === undefined) return;
    channel.addEventListener("message", (event: MessageEvent) => this.#heard(event.data));
    page?.addEventListener("pagehide", () => {
      clearInterval(this.#renewal);
      this.#post({ gone: true, tab: this.#tab });
      this.#letGoOfLock();
    });
    page?.addEventListener("pageshow", (event) => {
      if ((event as PageTransitionEvent).persisted) this.#post({ hello: true, tab: this.#tab });
    });
    this.#post({ hello: true, tab: this.#tab });
  }

  signedIn(login: string | null): void {
    this.#post(login);
  }

  signingOut(login: string): void {
    clearInterval(this.#renewal);
    this.#takeLock(login);
    const say = () => this.#post({ signingOut: login, tab: this.#tab });
    say();
    this.#renewal = setInterval(say, SIGN_OUT_RENEW_MS);
  }

  signedOut(login: string): void {
    clearInterval(this.#renewal);
    this.#post({ signedOut: login, tab: this.#tab });
    this.#letGoOfLock();
  }

  stillSignedIn(login: string): void {
    clearInterval(this.#renewal);
    this.#post({ stillSignedIn: login, tab: this.#tab });
    this.#letGoOfLock();
  }

  #takeLock(login: string): void {
    this.#letGoOfLock();
    const locks = this.#locks;
    if (locks === undefined) return;
    const { promise, resolve } = Promise.withResolvers<void>();
    this.#releaseLock = resolve;
    void locks.request(signOutLockName(login, this.#tab), () => promise).catch(() => {});
  }

  #letGoOfLock(): void {
    this.#releaseLock?.();
    this.#releaseLock = undefined;
  }

  unsentElsewhere(login: string, waitMs = OTHER_TABS_ANSWER_MS): Promise<UnsentElsewhere> {
    const waiting = new Set(this.#others);
    if (waiting.size === 0) return Promise.resolve({ unanswered: false, unsent: [] });
    const ask = newSendKey();
    const unsent: UnsentChange[] = [];
    const { promise, resolve } = Promise.withResolvers<UnsentElsewhere>();
    const done = () => {
      clearTimeout(timer);
      this.#asks.delete(ask);
      for (const silent of waiting) this.#others.delete(silent);
      resolve({ unanswered: waiting.size > 0, unsent });
    };
    const timer = setTimeout(done, waitMs);
    this.#asks.set(ask, (tab, changes) => {
      waiting.delete(tab);
      unsent.push(...changes);
      if (waiting.size === 0) done();
    });
    this.#post({ ask, tab: this.#tab, unsentOf: login });
    return promise;
  }

  listen(listener: SignInListener): () => void {
    this.#listener = listener;
    for (const login of new Set([...this.#holds.values()].map((hold) => hold.login))) {
      listener.signingOut(login);
    }
    return () => {
      if (this.#listener === listener) this.#listener = undefined;
    };
  }

  #post(message: unknown): void {
    this.#channel?.postMessage(message);
  }

  #hold(tab: string, login: string): void {
    const before = this.#holds.get(tab);
    const locks = tab === "" ? undefined : this.#locks;
    const lease =
      locks !== undefined
        ? undefined
        : setTimeout(() => this.#lift(tab, "vanished"), SIGN_OUT_LEASE_MS);
    if (before?.login === login) {
      if (before.lapse === undefined) return;
      clearTimeout(before.lapse);
      this.#holds.set(tab, { ...before, lapse: lease });
      return;
    }
    if (before !== undefined) this.#endWait(before);
    const held = this.#holding(login);
    const waiting = locks === undefined ? undefined : new AbortController();
    this.#holds.set(tab, { lapse: lease, login, waiting });
    if (locks !== undefined && waiting !== undefined) {
      void locks
        .request(signOutLockName(login, tab), { signal: waiting.signal }, () => {
          this.#lift(tab, "vanished");
        })
        .catch(() => {});
    }
    if (before !== undefined && before.login !== login && !this.#holding(before.login)) {
      this.#listener?.holderGone(before.login);
    }
    if (!held) this.#listener?.signingOut(login);
  }

  #endWait(hold: Hold): void {
    clearTimeout(hold.lapse);
    hold.waiting?.abort();
  }

  #lift(tab: string, ended: "said" | "vanished"): void {
    const hold = this.#holds.get(tab);
    if (hold === undefined) return;
    this.#endWait(hold);
    this.#holds.delete(tab);
    if (this.#holding(hold.login)) return;
    const listener = this.#listener;
    if (ended === "said") listener?.stillSignedIn(hold.login);
    else listener?.holderGone(hold.login);
  }

  #holding(login: string): boolean {
    for (const hold of this.#holds.values()) if (hold.login === login) return true;
    return false;
  }

  #heard(data: unknown): void {
    const listener = this.#listener;
    if (typeof data === "string" || data === null) {
      listener?.changed(data);
      return;
    }
    if (typeof data !== "object") return;
    const tab = stringField(data, "tab");
    if (tab !== undefined) {
      if (Reflect.get(data, "gone") === true) {
        this.#others.delete(tab);
        this.#lift(tab, "vanished");
        return;
      }
      this.#others.add(tab);
      if (Reflect.get(data, "hello") === true) this.#post({ here: true, tab: this.#tab });
    }
    const answer = stringField(data, "answer");
    if (answer !== undefined) {
      if (tab !== undefined) this.#asks.get(answer)?.(tab, unsentIn(data));
      return;
    }
    const ask = stringField(data, "ask");
    const unsentOf = stringField(data, "unsentOf");
    if (ask !== undefined && unsentOf !== undefined) {
      if (listener !== undefined) {
        this.#post({ answer: ask, tab: this.#tab, unsent: [...listener.unsent(unsentOf)] });
      }
      return;
    }
    const from = tab ?? "";
    const signingOut = stringField(data, "signingOut");
    if (signingOut !== undefined) this.#hold(from, signingOut);
    const signedOut = stringField(data, "signedOut");
    if (signedOut !== undefined) {
      for (const [holder, hold] of this.#holds) {
        if (hold.login !== signedOut) continue;
        this.#endWait(hold);
        this.#holds.delete(holder);
      }
      listener?.signedOut(signedOut);
      listener?.changed(null);
    }
    const stillSignedIn = stringField(data, "stillSignedIn");
    if (stillSignedIn !== undefined && this.#holds.get(from)?.login === stillSignedIn) {
      this.#lift(from, "said");
    }
  }
}
