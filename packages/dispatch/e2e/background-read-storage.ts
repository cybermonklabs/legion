import { admissionDatabase } from "./background-read-fixture";
import type { Page } from "./test";

export interface BucketRecord {
  readonly tokens: number;
  readonly updatedAt: number;
}

export interface BucketClaim {
  readonly read: BucketRecord;
  readonly written: BucketRecord;
}

/** Observe the real read-write transactions without replacing storage or its answers. Once
 *  committed, each claim records exactly the bucket it saw and the bucket it wrote. */
export async function recordBucketClaims(page: Page): Promise<void> {
  await page.addInitScript((name) => {
    const claims: { read: unknown; written: unknown }[] = [];
    Reflect.set(window, "budgetClaims", claims);
    const transactions = new WeakMap<IDBTransaction, { read: unknown; written: unknown }>();
    const get = IDBObjectStore.prototype.get;
    const put = IDBObjectStore.prototype.put;
    IDBObjectStore.prototype.get = function (key) {
      const request = get.call(this, key);
      if (
        this.transaction.db.name !== name ||
        this.name !== "budget" ||
        this.transaction.mode !== "readwrite"
      )
        return request;
      const transaction = this.transaction;
      const claim = { read: undefined as unknown, written: undefined as unknown };
      transactions.set(transaction, claim);
      request.addEventListener("success", () => {
        claim.read = request.result;
      });
      transaction.addEventListener("complete", () => {
        if (claim.written !== undefined) claims.push(claim);
      });
      return request;
    };
    IDBObjectStore.prototype.put = function (value, key) {
      const claim = transactions.get(this.transaction);
      if (claim !== undefined) claim.written = value;
      return put.call(this, value, key);
    };
  }, admissionDatabase);
}

/** Start from an empty bucket so two tabs racing for the next token cannot each spend their
 *  own idle burst. This writes only the documented budget fixture, never an app query. */
export async function emptyBucket(page: Page): Promise<BucketRecord> {
  return page.evaluate(async (name) => {
    const opening = indexedDB.open(name);
    opening.onupgradeneeded = () => opening.result.createObjectStore("budget");
    const opened = Promise.withResolvers<IDBDatabase>();
    opening.onsuccess = () => opened.resolve(opening.result);
    opening.onerror = () => opened.reject(opening.error);
    const database = await opened.promise;
    const record = { tokens: 0, updatedAt: Date.now() };
    try {
      const committed = Promise.withResolvers<void>();
      const transaction = database.transaction("budget", "readwrite");
      transaction.objectStore("budget").put(record, "bucket");
      transaction.oncomplete = () => committed.resolve();
      transaction.onabort = () => committed.reject(transaction.error);
      await committed.promise;
      return record;
    } finally {
      database.close();
    }
  }, admissionDatabase);
}

export function bucketClaims(page: Page): Promise<BucketClaim[]> {
  return page.evaluate(() => Reflect.get(window, "budgetClaims"));
}

export async function budgetKeys(page: Page): Promise<IDBValidKey[]> {
  return page.evaluate(async (name) => {
    const opening = indexedDB.open(name);
    const opened = Promise.withResolvers<IDBDatabase>();
    opening.onsuccess = () => opened.resolve(opening.result);
    opening.onerror = () => opened.reject(opening.error);
    const database = await opened.promise;
    try {
      const read = database.transaction("budget").objectStore("budget").getAllKeys();
      const keys = Promise.withResolvers<IDBValidKey[]>();
      read.onsuccess = () => keys.resolve(read.result);
      read.onerror = () => keys.reject(read.error);
      return await keys.promise;
    } finally {
      database.close();
    }
  }, admissionDatabase);
}
