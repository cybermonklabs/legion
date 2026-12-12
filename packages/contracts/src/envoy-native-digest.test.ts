import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  copyId,
  decodePublicationDigestHeader,
  isPublicationDigestHeader,
  publicationDigest,
} from "./envoy-native-digest";
import {
  buildFanoutCopyHeader,
  buildRoleCopyHeader,
  COPY_HEADER_MAX_BYTES,
  copyHeaderFits,
  FANOUT_COPY_TTL,
  headerBlockBytes,
  NATS_TTL_HEADER,
  type NativeHeaders,
} from "./envoy-native-frames";

// fixtures/envoy-native/digest.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/digest_vectors_test.go and budgets_vectors_test.go), so the
// two implementations of each digest and of the copy header cannot drift apart.
type CopyHeaderVectorInput = {
  readonly source_subject?: string;
  readonly source_stream_id?: string;
  readonly source_seq?: string;
  readonly source_headers?: [string, string][];
  readonly origin_subject?: string;
  readonly sender: string;
  readonly publication_id: string;
  readonly origin_project: string;
  readonly mailbox_subject: string;
  readonly mailbox_stream_id: string;
  readonly fence_partition?: string;
  readonly fence_seq?: string;
  readonly nonce?: string;
  readonly predecessor?: string;
};

const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/digest.json"), "utf8")
) as {
  publication_digests: {
    name: string;
    sender: string;
    publication_id: string;
    destination_subject: string;
    digest: string;
  }[];
  equal_concatenations: string[][];
  publication_digest_headers: { name: string; value: string; ok: boolean }[];
  copy_ids: { name: string; digest: string; mailbox_subject: string; copy_id: string }[];
  copy_headers: {
    name: string;
    writer: "fanout" | "role";
    input: CopyHeaderVectorInput;
    headers: [string, string][];
    bytes: number;
  }[];
  copy_header_max_bytes: number;
};

// Each section held at least this many rows when this was written: a read that finds a handful,
// or none, passes while covering nothing.
const least = {
  publication_digests: 10,
  equal_concatenations: 2,
  publication_digest_headers: 8,
  copy_ids: 4,
  copy_headers: 4,
} as const;

for (const [section, count] of Object.entries(least)) {
  test(`the shared digest fixture's ${section} section holds its rows`, () => {
    expect(fixture[section as keyof typeof least].length).toBeGreaterThanOrEqual(count);
  });
}

function buildCopyHeader(vector: (typeof fixture.copy_headers)[number]): NativeHeaders {
  const input = vector.input;
  if (vector.writer === "fanout") {
    return buildFanoutCopyHeader({
      sourceSubject: input.source_subject as string,
      sourceStreamId: input.source_stream_id as string,
      sourceSeq: BigInt(input.source_seq as string),
      sourceHeaders: input.source_headers ?? [],
      sender: input.sender as string,
      publicationId: input.publication_id as string,
      originProject: input.origin_project as string,
      mailboxSubject: input.mailbox_subject as string,
      mailboxStreamId: input.mailbox_stream_id as string,
      fencePartition: BigInt(input.fence_partition as string),
      fenceSeq: BigInt(input.fence_seq as string),
      ...(input.nonce === undefined ? {} : { nonce: input.nonce }),
    });
  }
  return buildRoleCopyHeader({
    originSubject: input.origin_subject as string,
    sender: input.sender as string,
    publicationId: input.publication_id as string,
    originProject: input.origin_project as string,
    mailboxSubject: input.mailbox_subject as string,
    mailboxStreamId: input.mailbox_stream_id as string,
    predecessor: BigInt(input.predecessor as string),
  });
}

describe("publicationDigest", () => {
  for (const vector of fixture.publication_digests) {
    test(`${vector.name} has its committed digest`, () => {
      expect(
        publicationDigest(vector.sender, vector.publication_id, vector.destination_subject)
      ).toBe(vector.digest);
    });
  }

  // Each group's tuples concatenate to one string; the length prefixes keep their digests apart.
  for (const group of fixture.equal_concatenations) {
    test(`tuples whose concatenations are equal get different digests: ${group.join(", ")}`, () => {
      const digests = group.map((name) => {
        const vector = fixture.publication_digests.find((candidate) => candidate.name === name);
        if (vector === undefined) throw new Error(`no vector ${name}`);
        return publicationDigest(vector.sender, vector.publication_id, vector.destination_subject);
      });
      expect(new Set(digests).size).toBe(group.length);
    });
  }

  test("a text with a lone surrogate, which has no UTF-8 encoding, is refused", () => {
    expect(() => publicationDigest("\uD800", "", "")).toThrow(TypeError);
  });
});

describe("Envoy-Publication-Digest", () => {
  for (const vector of fixture.publication_digest_headers) {
    test(`${vector.name} is ${vector.ok ? "taken" : "refused"}`, () => {
      expect(isPublicationDigestHeader(vector.value)).toBe(vector.ok);
      if (vector.ok) {
        expect(decodePublicationDigestHeader(vector.value)).toBe(vector.value);
      } else {
        expect(() => decodePublicationDigestHeader(vector.value)).toThrow(TypeError);
      }
    });
  }
});

describe("copyId", () => {
  for (const vector of fixture.copy_ids) {
    test(`${vector.name} has its committed copy id`, () => {
      expect(copyId(vector.digest, vector.mailbox_subject)).toBe(vector.copy_id);
    });
  }
});

describe("the copy header", () => {
  for (const vector of fixture.copy_headers) {
    test(`${vector.name} is built byte for byte and keeps the bound`, () => {
      const headers = buildCopyHeader(vector);
      expect(headers).toEqual(vector.headers);
      expect(headerBlockBytes(headers)).toBe(vector.bytes);
      expect(copyHeaderFits(vector.bytes)).toBe(true);
      // No header of the source's own block reaches the copy, whatever it held.
      for (const header of vector.input.source_headers ?? []) {
        expect(headers).not.toContainEqual(header);
      }
    });
  }

  test("the largest copy header block, Nats-TTL: 72h included, is exactly the stated bound", () => {
    const largest = fixture.copy_headers[0];
    if (largest === undefined) throw new Error("no copy header vector");
    const headers = buildCopyHeader(largest);
    expect(headers).toContainEqual([NATS_TTL_HEADER, FANOUT_COPY_TTL]);
    expect(headerBlockBytes(headers)).toBe(COPY_HEADER_MAX_BYTES);
    expect(COPY_HEADER_MAX_BYTES).toBe(fixture.copy_header_max_bytes);
    expect(copyHeaderFits(COPY_HEADER_MAX_BYTES + 1)).toBe(false);
  });

  test("a source header block of any size leaves the copy header unchanged", () => {
    const largest = fixture.copy_headers[0];
    if (largest === undefined) throw new Error("no copy header vector");
    const bulky = {
      ...largest,
      input: {
        ...largest.input,
        source_headers: [["X-Source-Bulk", "b".repeat(60000)]] as [string, string][],
      },
    };
    expect(buildCopyHeader(bulky)).toEqual(largest.headers);
  });
});
