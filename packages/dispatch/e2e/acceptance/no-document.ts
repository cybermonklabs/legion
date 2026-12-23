export async function withNoDocument<T>(body: () => Promise<T>): Promise<T> {
  const hadDocument = "document" in globalThis;
  if (!hadDocument)
    Object.defineProperty(globalThis, "document", {
      configurable: true,
      value: { head: { querySelectorAll: () => [] }, querySelectorAll: () => [] },
    });
  try {
    return await body();
  } finally {
    if (!hadDocument) Reflect.deleteProperty(globalThis, "document");
  }
}
