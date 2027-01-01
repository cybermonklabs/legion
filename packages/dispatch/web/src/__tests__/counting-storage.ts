export interface CountingStorage {
  readonly writes: readonly (readonly [string, string])[];
  readonly restore: () => void;
}

export function installCountingStorage(
  items: Readonly<Record<string, string>> = {}
): CountingStorage {
  const stored = new Map(Object.entries(items));
  const writes: [string, string][] = [];
  const storage = {
    getItem: (key: string) => stored.get(key) ?? null,
    removeItem: (key: string) => {
      stored.delete(key);
    },
    setItem: (key: string, value: string) => {
      writes.push([key, value]);
      stored.set(key, value);
    },
  };
  const own = Object.getOwnPropertyDescriptor(window, "localStorage");
  Object.defineProperty(window, "localStorage", { configurable: true, value: storage });
  return {
    restore: () => {
      if (own !== undefined) Object.defineProperty(window, "localStorage", own);
      else Reflect.deleteProperty(window, "localStorage");
    },
    writes,
  };
}

export function refuseToStore(): { mockRestore: () => void } {
  const storage = installCountingStorage();
  window.localStorage.setItem = () => {
    throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
  };
  return { mockRestore: storage.restore };
}
