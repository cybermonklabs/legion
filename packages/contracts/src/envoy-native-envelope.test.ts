import { expect, test } from "bun:test";
import blankFields from "../fixtures/envelope-blank-fields.json";
import vectors from "../fixtures/envoy-native/envelope.json";
import { decodeEnvelope, UnsupportedEnvelopeFormatError } from "./envelope";
import { publicationDigest, sourcePublicationId, statedSender } from "./envoy-native-digest";
import { textBytes } from "./envoy-native-text";

type BodyRow = {
  readonly body?: string | undefined;
  readonly with?: Readonly<Record<string, string | undefined>> | undefined;
  readonly nest?: { readonly at: string; readonly depth: number } | undefined;
  readonly zeros?: { readonly at: string; readonly count: number } | undefined;
  readonly splice?:
    | {
        readonly at: string;
        readonly bytes: readonly number[];
        readonly units?: readonly number[] | undefined;
      }
    | undefined;
};

function bodies(row: BodyRow): (string | Uint8Array)[] {
  let text = row.body ?? "";
  if (row.with) {
    const members = new Map(Object.entries(row.with));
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
  if (row.zeros) text = text.replace(row.zeros.at, "0".repeat(row.zeros.count));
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
    let sender = "";
    for (const body of bodies(row)) {
      if (typeof body !== "string") continue;
      if (row.status === "supported") {
        const envelope = decodeEnvelope(body);
        expect(envelope.format).toBe(row.format as number);
        for (const [key, value] of Object.entries(row.reads ?? {})) {
          expect(envelope[key as keyof typeof envelope]).toStrictEqual(value);
        }
        for (const key of row.omits ?? []) expect(key in envelope).toBe(false);
        sender = envelope.sender?.session_id ?? "";
        continue;
      }
      let refusal: unknown;
      try {
        decodeEnvelope(body);
      } catch (error) {
        refusal = error;
      }
      expect(refusal).toBeInstanceOf(Error);
      expect(refusal instanceof UnsupportedEnvelopeFormatError).toBe(row.status === "unsupported");
      if (refusal instanceof UnsupportedEnvelopeFormatError) {
        expect(refusal.format).toBe(row.format as number);
      }
    }
    for (const body of bodies(row)) expect(statedSender(body)).toBe(sender);
  });
}
for (const row of blankFields.cases) {
  test(`envelope text field: ${row.name}`, () => {
    const body = JSON.stringify({ ...blankFields.base, ...row.set });
    if (row.valid) expect(decodeEnvelope(body)).toMatchObject(row.set);
    else expect(() => decodeEnvelope(body)).toThrow();
    expect(statedSender(body)).toBe(row.valid ? blankFields.base.sender.session_id : "");
  });
}
const senderOccurrences = new Map<string, number>();
for (const row of vectors.senders) {
  const occurrence = (senderOccurrences.get(row.name) ?? 0) + 1;
  senderOccurrences.set(row.name, occurrence);
  test(`stated sender: ${row.name}${occurrence > 1 ? ` (vector ${occurrence})` : ""}`, () => {
    for (const body of bodies(row)) expect(statedSender(body)).toBe(row.sender);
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
