import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  copyId,
  decodePublicationDigestHeader,
  isPublicationDigestHeader,
  msgIdPublicationId,
  type PublicationId,
  type PublicationIdKind,
  positionPublicationId,
  publicationDigest,
  SEQUENCE_MAX,
} from "./envoy-native-digest";
import {
  buildFanoutCopyHeader,
  buildRoleCopyHeader,
  copyHeaderFits,
  FANOUT_COPY_HEADER_BASE_BYTES,
  FANOUT_COPY_TTL,
  fanoutCopyHeaderMaxBytes,
  formatMailboxPredecessor,
  headerBlockBytes,
  MAILBOX_PREDECESSOR_HEADER,
  MAILBOX_PREDECESSOR_TIME_MAX_MS,
  NATS_TTL_HEADER,
  type NativeHeaders,
  parseSessionContextsHeader,
  ROLE_COPY_HEADER_MAX_BYTES,
  SESSION_CONTEXTS_HEADER,
  sessionContextsHeaderValue,
} from "./envoy-native-frames";

// fixtures/envoy-native/digest.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/digest_vectors_test.go and budgets_vectors_test.go), so the
// two implementations of each digest, of the copy header and of Envoy-Session-Contexts cannot
// drift apart.
type PublicationIdVector = {
  readonly kind: PublicationIdKind;
  readonly text: string;
  readonly source_stream_id?: string;
  readonly source_seq?: string;
};

type CopyHeaderVectorInput = {
  readonly source_subject?: string;
  readonly source_stream_id?: string;
  readonly source_seq?: string;
  readonly source_headers?: [string, string][];
  readonly origin_subject?: string;
  readonly sender: string;
  readonly publication_id: PublicationIdVector;
  readonly origin_project: string;
  readonly mailbox_subject: string;
  readonly mailbox_stream_id: string;
  readonly session_contexts?: string[];
  readonly context_cap?: number;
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
    publication_id: PublicationIdVector;
    destination_subject: string;
    digest: string;
  }[];
  equal_concatenations: string[][];
  kind_pairs: string[][];
  publication_digest_headers: { name: string; value: string; ok: boolean }[];
  copy_ids: { name: string; digest: string; mailbox_subject: string; copy_id: string }[];
  copy_headers: {
    name: string;
    writer: "fanout" | "role";
    at_bound?: true;
    input: CopyHeaderVectorInput;
    headers: [string, string][];
    bytes: number;
  }[];
  session_contexts_values: {
    name: string;
    contexts: string[];
    context_cap: number;
    value?: string;
    refused?: true;
  }[];
  session_contexts_headers: {
    name: string;
    value: string;
    context_cap: number;
    contexts?: string[];
    refused?: true;
  }[];
};

// Each section held at least this many rows when this was written: a read that finds a handful,
// or none, passes while covering nothing.
const least = {
  publication_digests: 14,
  equal_concatenations: 2,
  kind_pairs: 1,
  publication_digest_headers: 8,
  copy_ids: 4,
  copy_headers: 7,
  session_contexts_values: 10,
  session_contexts_headers: 14,
} as const;

for (const [section, count] of Object.entries(least)) {
  test(`the shared digest fixture's ${section} section holds its rows`, () => {
    expect(fixture[section as keyof typeof least].length).toBeGreaterThanOrEqual(count);
  });
}

/** A vector's publication id, the position form built from its stream identity and sequence. */
function publicationIdOf(vector: PublicationIdVector): PublicationId {
  if (vector.kind === "msg_id") return msgIdPublicationId(vector.text);
  const id = positionPublicationId(vector.source_stream_id ?? "", BigInt(vector.source_seq ?? ""));
  expect(id.text).toBe(vector.text);
  return id;
}

function digestOf(name: string): string {
  const vector = fixture.publication_digests.find((candidate) => candidate.name === name);
  if (vector === undefined) throw new Error(`no vector ${name}`);
  return publicationDigest(
    vector.sender,
    publicationIdOf(vector.publication_id),
    vector.destination_subject
  );
}

function buildCopyHeader(vector: (typeof fixture.copy_headers)[number]): NativeHeaders {
  const input = vector.input;
  const publicationId: PublicationId = {
    kind: input.publication_id.kind,
    text: input.publication_id.text,
  };
  if (vector.writer === "fanout") {
    return buildFanoutCopyHeader({
      sourceSubject: input.source_subject as string,
      sourceStreamId: input.source_stream_id as string,
      sourceSeq: BigInt(input.source_seq as string),
      sender: input.sender,
      publicationId,
      originProject: input.origin_project,
      mailboxSubject: input.mailbox_subject,
      mailboxStreamId: input.mailbox_stream_id,
      sessionContexts: input.session_contexts ?? [],
      contextCap: input.context_cap as number,
      fencePartition: BigInt(input.fence_partition as string),
      fenceSeq: BigInt(input.fence_seq as string),
      ...(input.nonce === undefined ? {} : { nonce: input.nonce }),
    });
  }
  return buildRoleCopyHeader({
    originSubject: input.origin_subject as string,
    sender: input.sender,
    publicationId,
    originProject: input.origin_project,
    mailboxSubject: input.mailbox_subject,
    mailboxStreamId: input.mailbox_stream_id,
    predecessor: BigInt(input.predecessor as string),
  });
}

/** Whether `read` refuses: it throws, or answers undefined. */
function refuses(read: () => unknown): boolean {
  try {
    return read() === undefined;
  } catch {
    return true;
  }
}

describe("publicationDigest", () => {
  for (const vector of fixture.publication_digests) {
    test(`${vector.name} has its committed digest`, () => {
      expect(digestOf(vector.name)).toBe(vector.digest);
    });
  }

  // Each group's tuples concatenate to one string; the length prefixes keep their digests apart.
  for (const group of fixture.equal_concatenations) {
    test(`tuples whose concatenations are equal get different digests: ${group.join(", ")}`, () => {
      expect(new Set(group.map(digestOf)).size).toBe(group.length);
    });
  }

  // Each pair is one sender, one subject and one publication id text under the two kinds; the
  // kind byte keeps their digests apart.
  for (const pair of fixture.kind_pairs) {
    test(`a message id and a position of one text get different digests: ${pair.join(", ")}`, () => {
      const vectors = pair.map((name) =>
        fixture.publication_digests.find((candidate) => candidate.name === name)
      );
      expect(new Set(vectors.map((vector) => vector?.publication_id.kind)).size).toBe(2);
      expect(new Set(vectors.map((vector) => vector?.publication_id.text)).size).toBe(1);
      expect(new Set(pair.map(digestOf)).size).toBe(2);
    });
  }

  test("a text with a lone surrogate, which has no UTF-8 encoding, is refused", () => {
    expect(() => publicationDigest("\uD800", msgIdPublicationId(""), "")).toThrow(TypeError);
  });

  test("a publication id of no kind is refused", () => {
    expect(() =>
      publicationDigest("", { kind: "other" as PublicationIdKind, text: "" }, "")
    ).toThrow(TypeError);
  });

  // Each is a property every object inherits, so a lookup that is not of an own property finds it.
  for (const kind of ["__proto__", "constructor", "toString"]) {
    test(`a publication id of the kind ${kind} is refused`, () => {
      expect(() =>
        publicationDigest("", { kind: kind as PublicationIdKind, text: "" }, "")
      ).toThrow(TypeError);
    });
  }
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

describe("Envoy-Session-Contexts", () => {
  for (const vector of fixture.session_contexts_values) {
    test(`the value of ${vector.name} is ${vector.refused ? "refused" : "written in bytewise order"}`, () => {
      const write = () => sessionContextsHeaderValue(vector.contexts, vector.context_cap);
      if (vector.refused) {
        expect(write).toThrow();
      } else {
        expect(write()).toBe(vector.value as string);
      }
    });
  }

  for (const vector of fixture.session_contexts_headers) {
    test(`${vector.name} is ${vector.refused ? "refused" : "read"}`, () => {
      const read = () => parseSessionContextsHeader(vector.value, vector.context_cap);
      if (vector.refused) {
        expect(refuses(read)).toBe(true);
        return;
      }
      expect(read()).toEqual(vector.contexts as string[]);
      // What is read is what the builder writes back.
      expect(sessionContextsHeaderValue(vector.contexts as string[], vector.context_cap)).toBe(
        vector.value
      );
    });
  }
});

describe("the copy header", () => {
  for (const vector of fixture.copy_headers) {
    test(`${vector.name} is built byte for byte and keeps the bound`, () => {
      const headers = buildCopyHeader(vector);
      expect(headers).toEqual(vector.headers);
      expect(headerBlockBytes(headers)).toBe(vector.bytes);
      expect(copyHeaderFits(vector.bytes, vector.input.context_cap ?? 1)).toBe(true);
      // No header of the source's own block reaches the copy, whatever it held.
      for (const header of vector.input.source_headers ?? []) {
        expect(headers).not.toContainEqual(header);
      }
    });
  }

  // The largest copy header at each context cap is exactly its bound: every line but
  // Envoy-Session-Contexts at its longest, and that line's name, `: `, 64 hex characters for each
  // id with a comma between two, and `\r\n`, with the Envoy-Mailbox-Predecessor line at its longest
  // that fan-out writes beside the builder's lines. One byte over fails.
  for (const vector of fixture.copy_headers.filter((candidate) => candidate.at_bound)) {
    test(`${vector.name} is exactly its writer's stated bound`, () => {
      const headers = buildCopyHeader(vector);
      if (vector.writer === "role") {
        expect(headerBlockBytes(headers)).toBe(ROLE_COPY_HEADER_MAX_BYTES);
        return;
      }
      const size = headerBlockBytes([
        ...headers,
        [
          MAILBOX_PREDECESSOR_HEADER,
          formatMailboxPredecessor({
            seq: SEQUENCE_MAX,
            unixMs: BigInt(MAILBOX_PREDECESSOR_TIME_MAX_MS),
          }),
        ],
      ]);
      const cap = vector.input.context_cap as number;
      expect(headers).toContainEqual([NATS_TTL_HEADER, FANOUT_COPY_TTL]);
      expect(vector.input.session_contexts?.length).toBe(cap);
      const formula =
        FANOUT_COPY_HEADER_BASE_BYTES + SESSION_CONTEXTS_HEADER.length + 2 + (65 * cap - 1) + 2;
      expect(size).toBe(formula);
      expect(fanoutCopyHeaderMaxBytes(cap)).toBe(formula);
      expect(copyHeaderFits(size, cap)).toBe(true);
      expect(copyHeaderFits(size + 1, cap)).toBe(false);
    });
  }

  test("the largest copy headers are at context caps of 1, 8 and 64", () => {
    const caps = fixture.copy_headers.flatMap((vector) =>
      vector.at_bound && vector.writer === "fanout" ? [vector.input.context_cap] : []
    );
    expect(caps).toEqual([1, 8, 64]);
  });
});
