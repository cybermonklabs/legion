export function browserLocks(
  within: () => (run: () => unknown) => unknown = () => (run) => run()
): { locks: LockManager; requested: string[] } {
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
    const inPlace = within();
    const run = () => {
      const done = (end: () => void) => {
        held.delete(name);
        end();
        grant(name);
      };
      void Promise.resolve()
        .then(() => inPlace(() => granted({ mode: "exclusive", name })))
        .then(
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

export async function onBrowserLocks<Made>(
  body: () => Promise<Made>,
  locks: LockManager | null = browserLocks().locks
): Promise<Made> {
  Object.defineProperty(window.navigator, "locks", { configurable: true, value: locks });
  try {
    return await body();
  } finally {
    Reflect.deleteProperty(window.navigator, "locks");
  }
}
