import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { committed, settled } from "@legion/proof-editor/indexed-db";

const DATABASE = "dispatch-kept-files";
const STORE = "files";

interface KeptFileRow {
  readonly key: string;
  readonly login: string;
  readonly at: number;
  readonly bytes: ArrayBuffer;
  readonly name: string;
  readonly type: string;
  readonly lastModified: number;
}

interface KeptFileRowBefore {
  readonly key: string;
  readonly login: string;
  readonly at: number;
  readonly file: File;
}

type EitherKeptFileRow = Partial<KeptFileRow & KeptFileRowBefore>;

function fileFrom(row: unknown): File | undefined {
  if (typeof row !== "object" || row === null) return undefined;
  const { bytes, file, lastModified, name, type } = row as EitherKeptFileRow;
  if (file instanceof File) return file;
  if (!(bytes instanceof ArrayBuffer) || typeof name !== "string" || typeof type !== "string") {
    return undefined;
  }
  return new File([bytes], name, {
    lastModified: typeof lastModified === "number" ? lastModified : undefined,
    type,
  });
}

export interface KeptFiles {
  put(key: string, login: string, file: File): Promise<boolean>;
  get(key: string): Promise<File | undefined>;
  delete(key: string): Promise<void>;
  keepOnly(login: string | undefined, now?: number): Promise<void>;
}

function openDatabase(): Promise<IDBDatabase | undefined> {
  const factory: IDBFactory | undefined = globalThis.indexedDB;
  if (factory === undefined) return Promise.resolve(undefined);
  let request: IDBOpenDBRequest;
  try {
    request = factory.open(DATABASE, 1);
  } catch {
    return Promise.resolve(undefined);
  }
  const { promise, resolve } = Promise.withResolvers<IDBDatabase | undefined>();
  request.onupgradeneeded = () => {
    request.result.createObjectStore(STORE, { keyPath: "key" });
  };
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => resolve(undefined);
  return promise;
}

export function indexedDbFiles(): KeptFiles {
  const run = async <T>(
    mode: IDBTransactionMode,
    work: (store: IDBObjectStore) => Promise<T>
  ): Promise<T | undefined> => {
    const database = await openDatabase();
    if (database === undefined) return undefined;
    try {
      const transaction = database.transaction(STORE, mode);
      const [result] = await Promise.all([
        work(transaction.objectStore(STORE)),
        committed(transaction),
      ]);
      return result;
    } catch {
      return undefined;
    } finally {
      database.close();
    }
  };
  const putting = new Set<{
    readonly at: number;
    readonly key: string;
    readonly login: string;
    discarded: boolean;
  }>();
  return {
    delete: async (key) => {
      for (const pending of putting) {
        if (pending.key === key) pending.discarded = true;
      }
      await run("readwrite", (store) => settled(store.delete(key)));
    },
    get: async (key) => fileFrom(await run("readonly", (store) => settled(store.get(key)))),
    keepOnly: async (login, now = Date.now()) => {
      const sweeps = (file: { readonly at: number; readonly login: string }): boolean =>
        file.login !== login || now - file.at > IDEMPOTENCY_KEY_TTL_MS;
      await run("readwrite", async (store) => {
        const rows = (await settled(store.getAll())) as Pick<KeptFileRow, "at" | "key" | "login">[];
        const swept = rows.filter(sweeps);
        for (const pending of putting) {
          if (sweeps(pending)) pending.discarded = true;
        }
        await Promise.all(swept.map((row) => settled(store.delete(row.key))));
      });
    },
    put: async (key, login, file) => {
      if (globalThis.indexedDB === undefined) return false;
      const at = Date.now();
      const pending = { at, discarded: false, key, login };
      putting.add(pending);
      try {
        let bytes: ArrayBuffer;
        try {
          bytes = await file.arrayBuffer();
        } catch {
          return false;
        }
        const row: KeptFileRow = {
          at,
          bytes,
          key,
          lastModified: file.lastModified,
          login,
          name: file.name,
          type: file.type,
        };
        const kept = await run("readwrite", async (store) => {
          if (pending.discarded) return false;
          await settled(store.put(row));
          return true;
        });
        return kept ?? false;
      } finally {
        putting.delete(pending);
      }
    },
  };
}
