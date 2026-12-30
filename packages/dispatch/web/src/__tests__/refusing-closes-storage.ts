export function installRefusingCloses(): () => void {
  const items = new Map<string, string>();
  const storage: Storage = {
    clear: () => items.clear(),
    getItem: (name) => items.get(name) ?? null,
    key: (index) => [...items.keys()][index] ?? null,
    get length() {
      return items.size;
    },
    removeItem: (name) => {
      items.delete(name);
    },
    setItem: (name, value) => {
      if (name.startsWith("dispatch.write-closed:")) {
        throw new DOMException("refused", "QuotaExceededError");
      }
      items.set(name, value);
    },
  };
  const own = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: storage });
  return () => {
    if (own !== undefined) Object.defineProperty(globalThis, "localStorage", own);
    else Reflect.deleteProperty(globalThis, "localStorage");
  };
}
