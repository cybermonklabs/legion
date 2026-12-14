import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/envelope.json";
import { decodeEnvelope, UnsupportedEnvelopeFormatError } from "./envelope";
import { publicationDigest, sourcePublicationId, statedSender } from "./envoy-native-digest";
import { textBytes } from "./envoy-native-text";

/**
 * A stated-sender vector's body as wire bytes and, where it has one, as a string. The body is the
 * row's own, or the shared base body with `with`'s members put in place of the base's or after
 * them, each a key as it stands between the quotes and a value's JSON text, so an escape reaches
 * the reader unread. `nest` then puts that many arrays opened and closed in place of its marker,
 * and `splice` raw bytes, which a string can hold only as the UTF-16 units it names, if any.
 */
function senderBodies(row: (typeof vectors.senders)[number]): (string | Uint8Array)[] {
  let text = row.body ?? "";
  if (row.with) {
    const members = new Map<string, string>(Object.entries(row.with));
    const body = vectors.sender_base.map(([key, value]) => {
      const member = `"${key}":${members.get(key) ?? value}`;
      members.delete(key);
      return member;
    });
    for (const key of [...members.keys()].sort()) body.push(`"${key}":${members.get(key)}`);
    text = `{${body.join(",")}}`;
  }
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
for (const row of vectors.senders) {
  test(`stated sender: ${row.name}`, () => {
    for (const body of senderBodies(row)) expect(statedSender(body)).toBe(row.sender);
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
test("a higher-format body nested past Go's depth waits for a newer reader", () => {
  const body = `{"format":2,"x":${"[".repeat(10000)}${"]".repeat(10000)}}`;
  expect(() => decodeEnvelope(body)).toThrow(UnsupportedEnvelopeFormatError);
});
