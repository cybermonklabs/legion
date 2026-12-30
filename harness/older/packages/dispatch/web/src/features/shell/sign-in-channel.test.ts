import { expect, jest, test } from "bun:test";

import {
  OTHER_TABS_ANSWER_MS,
  SIGN_OUT_LEASE_MS,
  SIGN_OUT_RENEW_MS,
  SignInChannel,
  type SignInListener,
  type UnsentChange,
} from "./sign-in-channel";

function browser() {
  const channels = new Set<EventTarget>();
  return (): BroadcastChannel => {
    const channel = new EventTarget();
    Object.assign(channel, {
      postMessage: (data: unknown) => {
        for (const other of [...channels]) {
          if (other !== channel) other.dispatchEvent(new MessageEvent("message", { data }));
        }
      },
    });
    channels.add(channel);
    return channel as BroadcastChannel;
  };
}

function browserLocks(): { locks: LockManager; requested: string[] } {
  const queues = new Map<string, (() => void)[]>();
  const held = new Set<string>();
  const requested: string[] = [];
  const grant = (name: string) => {
    if (held.has(name)) return;
    const next = queues.get(name)?.shift();
    if (next === undefined) return;
    held.add(name);
    next();
  };
  const request = (name: string, first: unknown, second?: unknown) => {
    const options = (typeof first === "function" ? {} : (first ?? {})) as LockOptions;
    const granted = (typeof first === "function" ? first : second) as (lock: Lock) => unknown;
    const { promise, reject, resolve } = Promise.withResolvers<unknown>();
    const run = () => {
      const done = (end: () => void) => {
        held.delete(name);
        end();
        grant(name);
      };
      void Promise.resolve(granted({ mode: "exclusive", name })).then(
        (value) => done(() => resolve(value)),
        (error: unknown) =>
          done(() => reject(error instanceof Error ? error : new Error(String(error))))
      );
    };
    options.signal?.addEventListener("abort", () => {
      const queue = queues.get(name) ?? [];
      const at = queue.indexOf(run);
      if (at === -1) return;
      queue.splice(at, 1);
      reject(new Error("the lock request was called off"));
    });
    requested.push(name);
    queues.set(name, [...(queues.get(name) ?? []), run]);
    grant(name);
    return promise;
  };
  return {
    locks: {
      query: () => Promise.resolve({ held: [], pending: [] }),
      request,
    } as unknown as LockManager,
    requested,
  };
}

function tab(
  open: () => BroadcastChannel,
  unsent: readonly UnsentChange[] = [],
  locks?: LockManager
) {
  const page = new EventTarget();
  const channel = open();
  const signIns = new SignInChannel(channel, page, locks);
  const heard: [string, string][] = [];
  const listener: SignInListener = {
    changed: () => {},
    holderGone: (login) => heard.push(["holderGone", login]),
    signedOut: (login) => heard.push(["signedOut", login]),
    signingOut: (login) => heard.push(["signingOut", login]),
    stillSignedIn: (login) => heard.push(["stillSignedIn", login]),
    unsent: () => unsent,
  };
  signIns.listen(listener);
  return { channel, heard, leave: () => page.dispatchEvent(new Event("pagehide")), signIns };
}

async function onFakeClock(body: () => Promise<void> | void): Promise<void> {
  jest.useFakeTimers();
  try {
    await body();
  } finally {
    jest.useRealTimers();
  }
}

test("with no lock manager a sign-out's hold lapses 6 s after its tab last said so", async () => {
  await onFakeClock(() => {
    const open = browser();
    const signer = tab(open);
    const holder = tab(open);
    const said: unknown[] = [];
    open().addEventListener("message", (event) => said.push((event as MessageEvent).data));

    signer.signIns.signingOut("alice");
    expect(holder.heard).toEqual([["signingOut", "alice"]]);
    jest.advanceTimersByTime(SIGN_OUT_RENEW_MS * 9);
    expect(said.filter((data) => Reflect.get(Object(data), "signingOut") === "alice")).toHaveLength(
      10
    );
    expect(holder.heard).toEqual([["signingOut", "alice"]]);

    Object.assign(signer.channel, { postMessage: () => {} });
    jest.advanceTimersByTime(SIGN_OUT_LEASE_MS - 1);
    expect(holder.heard).toEqual([["signingOut", "alice"]]);
    jest.advanceTimersByTime(1);
    expect(holder.heard).toEqual([
      ["signingOut", "alice"],
      ["holderGone", "alice"],
    ]);
  });
});

test("with the browser's locks a hold outlives the lease, and ends when the lock is released", async () => {
  await onFakeClock(async () => {
    const open = browser();
    const { locks } = browserLocks();
    const signer = tab(open, [], locks);
    const holder = tab(open, [], locks);

    signer.signIns.signingOut("alice");
    await Promise.resolve();
    expect(holder.heard).toEqual([["signingOut", "alice"]]);

    Object.assign(signer.channel, { postMessage: () => {} });
    jest.advanceTimersByTime(SIGN_OUT_LEASE_MS * 20);
    await Promise.resolve();
    expect(holder.heard).toEqual([["signingOut", "alice"]]);

    signer.leave();
    await Promise.resolve();
    await Promise.resolve();
    expect(holder.heard).toEqual([
      ["signingOut", "alice"],
      ["holderGone", "alice"],
    ]);
  });
});

test("two tabs signing the same person out hold a third tab's writes until both are gone", async () => {
  await onFakeClock(async () => {
    const open = browser();
    const { locks, requested } = browserLocks();
    const first = tab(open, [], locks);
    const second = tab(open, [], locks);
    const holder = tab(open, [], locks);

    first.signIns.signingOut("alice");
    second.signIns.signingOut("alice");
    await Promise.resolve();
    expect(holder.heard).toEqual([["signingOut", "alice"]]);
    expect(new Set(requested).size).toBe(2);
    for (const name of requested) expect(name.startsWith("dispatch-sign-out:alice:")).toBe(true);

    Object.assign(first.channel, { postMessage: () => {} });
    first.leave();
    jest.advanceTimersByTime(SIGN_OUT_LEASE_MS * 4);
    await Promise.resolve();
    await Promise.resolve();
    expect(holder.heard).toEqual([["signingOut", "alice"]]);

    Object.assign(second.channel, { postMessage: () => {} });
    second.leave();
    await Promise.resolve();
    await Promise.resolve();
    expect(holder.heard).toEqual([
      ["signingOut", "alice"],
      ["holderGone", "alice"],
    ]);
  });
});

test("a listener attaching while a sign-out is out is told to hold at once", async () => {
  await onFakeClock(() => {
    const open = browser();
    const signer = tab(open);
    const page = new EventTarget();
    const late = new SignInChannel(open(), page);

    signer.signIns.signingOut("alice");
    const heard: [string, string][] = [];
    late.listen({
      changed: () => {},
      holderGone: (login) => heard.push(["holderGone", login]),
      signedOut: (login) => heard.push(["signedOut", login]),
      signingOut: (login) => heard.push(["signingOut", login]),
      stillSignedIn: (login) => heard.push(["stillSignedIn", login]),
      unsent: () => [],
    });
    expect(heard).toEqual([["signingOut", "alice"]]);

    jest.advanceTimersByTime(SIGN_OUT_RENEW_MS * 2);
    signer.signIns.stillSignedIn("alice");
    expect(heard).toEqual([
      ["signingOut", "alice"],
      ["stillSignedIn", "alice"],
    ]);
  });
});

test("a hold lifts at once when its tab goes, or says how its sign-out ended", async () => {
  await onFakeClock(() => {
    const open = browser();
    const holder = tab(open);

    const gone = tab(open);
    gone.signIns.signingOut("alice");
    gone.leave();
    expect(holder.heard).toEqual([
      ["signingOut", "alice"],
      ["holderGone", "alice"],
    ]);

    const refused = tab(open);
    refused.signIns.signingOut("alice");
    refused.signIns.stillSignedIn("alice");
    const landed = tab(open);
    landed.signIns.signingOut("alice");
    landed.signIns.signedOut("alice");
    expect(holder.heard.slice(2)).toEqual([
      ["signingOut", "alice"],
      ["stillSignedIn", "alice"],
      ["signingOut", "alice"],
      ["signedOut", "alice"],
    ]);
    jest.advanceTimersByTime(SIGN_OUT_LEASE_MS * 2);
    expect(holder.heard).toHaveLength(6);
  });
});

test("a hold is its tab's: the person's writes go on once no tab's holds them", async () => {
  await onFakeClock(() => {
    const open = browser();
    const holder = tab(open);
    const first = tab(open);
    const second = tab(open);

    first.signIns.signingOut("alice");
    second.signIns.signingOut("alice");
    first.signIns.stillSignedIn("alice");
    expect(holder.heard).toEqual([["signingOut", "alice"]]);
    second.leave();
    expect(holder.heard).toEqual([
      ["signingOut", "alice"],
      ["holderGone", "alice"],
    ]);
  });
});

test("a tab that misses a question is dropped until it next speaks", async () => {
  await onFakeClock(async () => {
    const open = browser();
    const asker = tab(open);
    const page = new EventTarget();
    new SignInChannel(open(), page);
    const slow = open();
    const asked: string[] = [];
    slow.addEventListener("message", (event) => {
      const ask: unknown = Reflect.get(Object((event as MessageEvent).data), "ask");
      if (typeof ask === "string") asked.push(ask);
    });
    slow.postMessage({ hello: true, tab: "slow" });

    const first = asker.signIns.unsentElsewhere("alice");
    jest.advanceTimersByTime(OTHER_TABS_ANSWER_MS);
    expect(await first).toEqual({ unanswered: true, unsent: [] });
    expect(await asker.signIns.unsentElsewhere("alice")).toEqual({
      unanswered: false,
      unsent: [],
    });

    slow.postMessage({ answer: asked[0], tab: "slow", unsent: [] });
    const second = asker.signIns.unsentElsewhere("alice");
    jest.advanceTimersByTime(OTHER_TABS_ANSWER_MS);
    expect(await second).toEqual({ unanswered: true, unsent: [] });
    page.dispatchEvent(Object.assign(new Event("pageshow"), { persisted: true }));
    const third = asker.signIns.unsentElsewhere("alice");
    jest.advanceTimersByTime(OTHER_TABS_ANSWER_MS);
    expect(await third).toEqual({ unanswered: true, unsent: [] });
    expect(await asker.signIns.unsentElsewhere("alice")).toEqual({
      unanswered: false,
      unsent: [],
    });
  });
});

test("every tab answers with the key and name of each write it would discard", async () => {
  await onFakeClock(async () => {
    const open = browser();
    const asker = tab(open);
    tab(open, [{ key: "k-1", label: "CORE-1 set to done" }]);
    tab(open, [{ key: "k-1", label: "CORE-1 set to done" }]);
    const elsewhere = await asker.signIns.unsentElsewhere("alice");
    expect(elsewhere).toEqual({
      unanswered: false,
      unsent: [
        { key: "k-1", label: "CORE-1 set to done" },
        { key: "k-1", label: "CORE-1 set to done" },
      ],
    });
  });
});
