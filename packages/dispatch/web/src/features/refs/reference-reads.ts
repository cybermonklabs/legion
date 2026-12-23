const REFERENCE_READERS = ["trimmedMention", "readAddress", "referenceRouteFromHref"] as const;

export type ReferenceReader = (typeof REFERENCE_READERS)[number];

export interface ReaderReads {
  readonly calls: number;
  readonly characters: number;
}

function noReads(): Record<ReferenceReader, { calls: number; characters: number }> {
  return {
    readAddress: { calls: 0, characters: 0 },
    referenceRouteFromHref: { calls: 0, characters: 0 },
    trimmedMention: { calls: 0, characters: 0 },
  };
}

const reads = noReads();

export function countReferenceRead(reader: ReferenceReader, characters: number): void {
  reads[reader].calls += 1;
  reads[reader].characters += characters;
}

export function referenceReads(): Readonly<Record<ReferenceReader, ReaderReads>> {
  return referenceReadsSince(noReads());
}

export function referenceReadsSince(
  before: Readonly<Record<ReferenceReader, ReaderReads>>
): Readonly<Record<ReferenceReader, ReaderReads>> {
  const since = noReads();
  for (const reader of REFERENCE_READERS) {
    since[reader].calls = reads[reader].calls - before[reader].calls;
    since[reader].characters = reads[reader].characters - before[reader].characters;
  }
  return since;
}
