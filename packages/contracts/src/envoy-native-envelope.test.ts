import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/envelope.json";
import { decodeEnvelope, UnsupportedEnvelopeFormatError } from "./envelope";
import { publicationDigest, sourcePublicationId, statedSender } from "./envoy-native-digest";
import { textBytes } from "./envoy-native-text";

function bodyWith(fields: object): string {
  const members = new Map<string, string>(Object.entries(fields));
  const body = vectors.sender_base.map(([key, value]) => {
    const member = `"${key}":${members.get(key) ?? value}`;
    members.delete(key);
    return member;
  });
  for (const key of [...members.keys()].sort()) body.push(`"${key}":${members.get(key)}`);
  return `{${body.join(",")}}`;
}

function senderBodies(row: (typeof vectors.senders)[number]): (string | Uint8Array)[] {
  let text = row.with ? bodyWith(row.with) : (row.body ?? "");
  if (row.nest) {
    text = text.replace(row.nest.at, "[".repeat(row.nest.depth) + "]".repeat(row.nest.depth));
  }
  if (!row.splice) return [text, textBytes(text)];
  const at = text.indexOf(row.splice.at);
  const before = text.slice(0, at);
  const after = text.slice(at + row.splice.at.length);
  const bytes = Uint8Array.from([...textBytes(before), ...row.splice.bytes, ...textBytes(after)]);
  const units = row.splice.units;
  return units ? [bytes, before + String.fromCharCode(...units) + after] : [bytes];
}

for (const row of vectors.formats) {
  test(`envelope format: ${row.name}`, () => {
    if (row.status !== "malformed" && row.format === undefined) {
      throw new Error("envelope format vector lacks its expected format");
    }
    if (row.status === "supported") {
      if (row.format === undefined) throw new Error("supported format vector lacks its format");
      expect(decodeEnvelope(row.body).format).toBe(row.format);
    } else if (row.status === "unsupported") {
      if (row.format === undefined) throw new Error("unsupported format vector lacks its format");
      try {
        decodeEnvelope(row.body);
        throw new Error("accepted unsupported envelope");
      } catch (error) {
        expect(error).toBeInstanceOf(UnsupportedEnvelopeFormatError);
        expect((error as UnsupportedEnvelopeFormatError).format).toBe(row.format);
      }
    } else {
      expect(() => decodeEnvelope(row.body)).toThrow();
      try {
        decodeEnvelope(row.body);
      } catch (error) {
        expect(error).not.toBeInstanceOf(UnsupportedEnvelopeFormatError);
      }
    }
  });
}
const senderOccurrences = new Map<string, number>();
for (const row of vectors.senders) {
  const occurrence = (senderOccurrences.get(row.name) ?? 0) + 1;
  senderOccurrences.set(row.name, occurrence);
  test(`stated sender: ${row.name}${occurrence > 1 ? ` (vector ${occurrence})` : ""}`, () => {
    for (const body of senderBodies(row)) expect(statedSender(body)).toBe(row.sender);
  });
}
for (const row of vectors.original_copies) {
  test(`original copy: ${row.name}`, () => {
    const body = bodyWith(row.with);
    if (row.status === "supported") {
      expect(JSON.parse(JSON.stringify(decodeEnvelope(body)))).toEqual({
        ...JSON.parse(bodyWith(row.carried ?? row.with)),
        format: 1,
      });
      expect(statedSender(body)).toBe("ses_a");
    } else {
      expect(() => decodeEnvelope(body)).toThrow();
      expect(statedSender(body)).toBe("");
    }
  });
}
for (const row of vectors.refused_ids) {
  test(`refused message id: ${row.name}`, () => {
    const bytes = Uint8Array.from(row.bytes);
    expect(() =>
      publicationDigest(row.sender, { kind: "msg_id", text: bytes }, row.destination_subject)
    ).toThrow();
    const selected = sourcePublicationId(bytes, row.source_stream_id, BigInt(row.source_seq));
    expect(selected.msgIdRefused).toBe(true);
    expect(selected.publicationId).toEqual({
      kind: "position",
      text: `${row.source_stream_id}:${row.source_seq}`,
    });
    expect(publicationDigest(row.sender, selected.publicationId, row.destination_subject)).toBe(
      row.digest
    );
  });
}
test("source publication id preserves valid ids and distinguishes absent ids", () => {
  expect(sourcePublicationId("id", "stream", 1n)).toEqual({
    publicationId: { kind: "msg_id", text: "id" },
    msgIdRefused: false,
  });
  expect(sourcePublicationId(undefined, "stream", 1n)).toEqual({
    publicationId: { kind: "position", text: "stream:1" },
    msgIdRefused: false,
  });
  expect(sourcePublicationId("\ud800", "stream", 1n).msgIdRefused).toBe(true);
  expect(sourcePublicationId(textBytes("id"), "stream", 1n)).toEqual({
    publicationId: { kind: "msg_id", text: "id" },
    msgIdRefused: false,
  });
  for (const empty of ["", new Uint8Array()]) {
    expect(sourcePublicationId(empty, "stream", 1n)).toEqual({
      publicationId: { kind: "position", text: "stream:1" },
      msgIdRefused: false,
    });
  }
  expect(publicationDigest("ses_a", { kind: "msg_id", text: textBytes("id") }, "subject")).toBe(
    publicationDigest("ses_a", { kind: "msg_id", text: "id" }, "subject")
  );
});

test("envelope forwarding preserves optional generation and every present read state", () => {
  const base = {
    event_id: "event-a",
    source: "agent",
    source_event_id: "source-a",
    topic: "notifications.agent._.ses_a",
    dedupe_key: "key-a",
    issued_at: 1,
    payload_summary: "message",
    trace_id: "trace-a",
  };
  const absent = decodeEnvelope(JSON.stringify(base));
  expect("holder_generation" in absent).toBe(false);
  expect("read_state" in absent).toBe(false);
  for (const generation of [0, 3]) {
    for (const readState of ["", "unknown", "future-state"]) {
      const carried = decodeEnvelope(
        JSON.stringify({
          ...base,
          holder_generation: generation,
          holder_epoch: 9,
          read_state: readState,
        })
      );
      expect(carried.holder_generation).toBe(generation);
      expect(carried.holder_epoch).toBe(9);
      expect(carried.read_state).toBe(readState);
      expect(JSON.parse(JSON.stringify(carried)).read_state).toBe(readState);
    }
  }
  for (const generation of [-1, 0.5, "3"]) {
    expect(() =>
      decodeEnvelope(JSON.stringify({ ...base, holder_generation: generation }))
    ).toThrow();
  }
  expect(() => decodeEnvelope(JSON.stringify({ ...base, read_state: 1 }))).toThrow();
});
