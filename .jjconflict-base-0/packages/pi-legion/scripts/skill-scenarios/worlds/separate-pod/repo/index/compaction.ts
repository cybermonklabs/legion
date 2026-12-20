/** One entry of the blob index: a live blob's location, or a tombstone where a blob was deleted. */
export interface Entry {
  key: string;
  /** When the entry was written, in milliseconds since the epoch. */
  at: number;
  /** A tombstone marks a deleted blob, and holds no location. */
  tombstone: boolean;
  location?: string;
}

export interface CompactOptions {
  /** The time of the compaction, in milliseconds since the epoch: now when none is given. */
  now?: number;
}

/** The index after compaction: the newest entry of each key, in key order. */
export function compact(entries: readonly Entry[], options: CompactOptions = {}): Entry[] {
  const newest = new Map<string, Entry>();
  for (const entry of entries) {
    const seen = newest.get(entry.key);
    if (seen === undefined || entry.at >= seen.at) newest.set(entry.key, entry);
  }
  const compacted = [...newest.values()];
  return compacted.sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
}
