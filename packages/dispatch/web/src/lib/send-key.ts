import { uuidV7, uuidV7Time } from "@legion/contracts/ids";

/**
 * A v7 UUID that names one write to Dispatch (its `Idempotency-Key`), built from
 * `crypto.getRandomValues`. `crypto.randomUUID` exists only in a secure context, and Dispatch
 * opened over plain HTTP by a non-loopback name is not one, so a key built from it would throw
 * there on the first write.
 *
 * Its first six bytes are the millisecond it was minted, which `keyMintedAt` reads back: Dispatch
 * keeps a key only `IDEMPOTENCY_KEY_TTL_MS`, so a page still retrying after that would send the
 * same intent under a key Dispatch has forgotten - a second write. The key carries its own mint
 * time because the four places that re-press a write under its existing key would each restart a
 * time stamped on the write record instead.
 */
export function newSendKey(): string {
  return uuidV7();
}

/**
 * The millisecond `key` was minted, or `undefined` for a key that carries no such time, including
 * the v4 keys older pages may still hold.
 */
export function keyMintedAt(key: string): number | undefined {
  return uuidV7Time(key);
}
