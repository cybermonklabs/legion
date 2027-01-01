import { describe, expect, test } from "bun:test";
import blankFields from "../../../contracts/fixtures/envelope-blank-fields.json";
import envelopes from "../../../contracts/fixtures/envoy-native/envelope.json";

export type EnvelopeReading =
  | { readonly known: object }
  | { readonly newer: number | undefined }
  | "unreadable";

interface PageCodec {
  readonly encode: (body: string) => string;
  readonly decode: (page: Uint8Array) => unknown;
}

type Row = (typeof envelopes.formats)[number];

function bodyOf(row: Row): string {
  let body = row.body ?? "";
  if (row.with !== undefined) {
    const members = new Map<string, string>(envelopes.sender_base as [string, string][]);
    for (const [key, value] of Object.entries(row.with)) members.set(key, value);
    body = `{${[...members].map(([key, value]) => `"${key}":${value}`).join(",")}}`;
  }
  const { nest, zeros, splice } = row;
  if (nest) body = body.replace(nest.at, "[".repeat(nest.depth) + "]".repeat(nest.depth));
  if (zeros) body = body.replace(zeros.at, "0".repeat(zeros.count));
  const units = splice?.units;
  return units ? body.replace(splice.at, String.fromCharCode(...units)) : body;
}

const isBytes = ({ splice }: Row) => splice !== undefined && splice.units === undefined;

export function playSharedEnvelopes(
  read: (body: string) => EnvelopeReading,
  { encode, decode }: PageCodec
): void {
  describe("each shared row is read as the Go library reads it", () => {
    for (const row of envelopes.formats.filter((row) => !isBytes(row))) {
      test(row.name, () => {
        const reading = read(bodyOf(row));
        if (row.status === "unsupported") expect(reading).toEqual({ newer: row.format as number });
        else if (row.status === "malformed") expect(reading).toBe("unreadable");
        else {
          const { known } = reading as { known: Record<string, unknown> };
          for (const [key, value] of Object.entries({ format: row.format, ...row.reads })) {
            expect(known[key]).toStrictEqual(value);
          }
          for (const key of row.omits ?? []) expect(known).not.toHaveProperty(key);
        }
      });
    }

    for (const { name, set, valid } of blankFields.cases) {
      test(name, () => {
        const envelope = { ...blankFields.base, ...set };
        expect<unknown>(read(JSON.stringify(envelope))).toEqual(
          valid ? { known: { ...envelope, format: 1 } } : "unreadable"
        );
      });
    }

    for (const row of envelopes.formats.filter(isBytes)) {
      test(`${row.name}: the page that carries it is not read`, () => {
        const { at = "", bytes = [] } = row.splice ?? {};
        const [before = "", after = ""] = encode(bodyOf(row)).split(at);
        const text = new TextEncoder();
        const whole = Uint8Array.from([...text.encode(before), ...bytes, ...text.encode(after)]);
        expect(() => decode(whole)).toThrow("UTF-8");
      });
    }
  });
}
