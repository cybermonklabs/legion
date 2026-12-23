/**
 * RFC 9562 UUIDs minted from `crypto.getRandomValues`: v7 for the keys that name one write
 * (Dispatch's `Idempotency-Key`), v4 for the editor's block ids. A browser defines
 * `crypto.randomUUID` only in a secure context, and Dispatch opened over plain HTTP by a
 * non-loopback name is not one, so nothing here calls it.
 *
 * The `uuid` package builds them. Each call hands it options, even empty ones: with options it
 * always draws its bytes from `crypto.getRandomValues`, where without them its v4 calls
 * `crypto.randomUUID` whenever that exists, so an id would be made one way in a secure context
 * and another way outside one.
 *
 * Imported as `@legion/contracts/ids`, never from the package's root: the root brings its
 * schemas and zod with it.
 */

import { v4, v7 } from "uuid";

const V7_SHAPE = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/**
 * A v7 UUID whose first 48 bits are the millisecond it was minted (`uuidV7Time`). Options keep
 * `uuid`'s own v7 state out of the mint: that state keeps the latest millisecond it has seen when
 * the clock steps back, and a key must carry the millisecond it was minted, which the page reads
 * back to tell whether Dispatch still keeps the key. The options name the clock, so the line
 * says where that millisecond comes from.
 */
export function uuidV7(): string {
  return v7({ msecs: Date.now() });
}

/** A v4 UUID: 122 random bits and the version and variant bits. */
export function uuidV4(): string {
  return v4({});
}

/** The millisecond a v7 UUID was minted, from its first 48 bits; undefined for any other text,
 *  a v4 UUID included. */
export function uuidV7Time(id: string): number | undefined {
  if (!V7_SHAPE.test(id)) return undefined;
  return Number.parseInt(`${id.slice(0, 8)}${id.slice(9, 13)}`, 16);
}
