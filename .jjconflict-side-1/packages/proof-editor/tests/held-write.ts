import { spyOn } from "bun:test";
import { IDBObjectStore } from "fake-indexeddb";

export interface HeldWrite {
  readonly running: Promise<void>;
  refuse(): void;
  restore(): void;
}

export function holdWrite(matches: (row: { update?: Uint8Array }) => boolean): HeldWrite {
  const running = Promise.withResolvers<void>();
  let refused = false;
  let held = false;
  const add = IDBObjectStore.prototype.add;
  const spy = spyOn(IDBObjectStore.prototype, "add").mockImplementation(function (
    this: IDBObjectStore,
    value: unknown,
    key?: IDBValidKey
  ) {
    const request = add.call(this, value, key);
    if (held || !matches(value as { update?: Uint8Array })) return request;
    held = true;
    const keepOpen = () => {
      running.resolve();
      if (refused) {
        this.transaction.abort();
        return;
      }
      this.count().addEventListener("success", keepOpen);
    };
    request.addEventListener("success", keepOpen);
    return request;
  });
  return {
    refuse() {
      refused = true;
    },
    restore() {
      refused = true;
      spy.mockRestore();
    },
    running: running.promise,
  };
}
