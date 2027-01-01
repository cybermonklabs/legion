export function skipEchoedDefault(field: HTMLTextAreaElement): () => void {
  const native = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "defaultValue");
  const read = native?.get;
  const write = native?.set;
  if (read === undefined || write === undefined) return () => {};
  Object.defineProperty(field, "defaultValue", {
    configurable: true,
    get: () => read.call(field),
    set: (next: string) => {
      if (next !== field.value) write.call(field, next);
    },
  });
  return () => {
    Reflect.deleteProperty(field, "defaultValue");
  };
}
