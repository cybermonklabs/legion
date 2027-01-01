import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { brotliDecompressSync } from "node:zlib";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "../../../checks";

import { dispatchInterUnicodeRange } from "./subset-script";

function fontFaces(css: string): Map<string, string>[] {
  return topLevelBlocks(withoutComments(css))
    .filter(({ prelude }) => prelude === "@font-face")
    .map(
      ({ body }) =>
        new Map(ruleDeclarations(body).map(({ property, value }) => [property, value] as const))
    );
}

function unicodeRanges(list: string): [number, number][] {
  return list.split(",").map((entry) => {
    const found = /^U\+([0-9A-F]{1,6})(?:-([0-9A-F]{1,6}))?$/i.exec(entry.trim());
    if (found?.[1] === undefined) throw new Error(`${entry} is not a U+ code point or range`);
    return [Number.parseInt(found[1], 16), Number.parseInt(found[2] ?? found[1], 16)];
  });
}

const WOFF2_GLYF = 10;
const WOFF2_LOCA = 11;
const WOFF2_CMAP = 0;

function mappedCodePoints(file: Uint8Array): number[] {
  const header = new DataView(file.buffer, file.byteOffset, file.byteLength);
  if (header.getUint32(0) !== 0x774f4632) throw new Error("the font is not WOFF2");
  if (header.getUint32(4) === 0x74746366) throw new Error("the font is a collection");
  const tableCount = header.getUint16(12);
  const compressedLength = header.getUint32(20);
  let at = 48;
  const base128 = (): number => {
    let value = 0;
    for (let byte = 0; byte < 5; byte += 1) {
      const next = file[at];
      if (next === undefined) throw new Error("the table directory ends early");
      at += 1;
      value = value * 128 + (next & 0x7f);
      if ((next & 0x80) === 0) return value;
    }
    throw new Error("a UIntBase128 runs past 5 bytes");
  };
  let offset = 0;
  let cmap: [number, number] | undefined;
  for (let table = 0; table < tableCount; table += 1) {
    const flags = header.getUint8(at);
    at += 1;
    const known = flags & 0x3f;
    let tag = "";
    if (known === 0x3f) {
      tag = String.fromCharCode(...file.subarray(at, at + 4));
      at += 4;
    }
    const glyphData =
      known === WOFF2_GLYF || known === WOFF2_LOCA || tag === "glyf" || tag === "loca";
    const version = flags >> 6;
    const originalLength = base128();
    const length = (glyphData ? version === 0 : version !== 0) ? base128() : originalLength;
    if (known === WOFF2_CMAP || tag === "cmap") cmap = [offset, length];
    offset += length;
  }
  if (cmap === undefined) throw new Error("the font has no cmap table");
  const tables = brotliDecompressSync(file.subarray(at, at + compressedLength));
  const table = new DataView(tables.buffer, tables.byteOffset + cmap[0], cmap[1]);
  const mapped = new Set<number>();
  for (let record = 0; record < table.getUint16(2); record += 1) {
    const platform = table.getUint16(4 + record * 8);
    const encoding = table.getUint16(6 + record * 8);
    if (!(platform === 0 || (platform === 3 && (encoding === 1 || encoding === 10)))) continue;
    const start = table.getUint32(8 + record * 8);
    const format = table.getUint16(start);
    if (format === 4) {
      const segments = table.getUint16(start + 6) / 2;
      const ends = start + 14;
      const starts = ends + segments * 2 + 2;
      const deltas = starts + segments * 2;
      const rangeOffsets = deltas + segments * 2;
      for (let segment = 0; segment < segments; segment += 1) {
        const first = table.getUint16(starts + segment * 2);
        const last = table.getUint16(ends + segment * 2);
        const delta = table.getInt16(deltas + segment * 2);
        const rangeAt = rangeOffsets + segment * 2;
        const rangeOffset = table.getUint16(rangeAt);
        for (let code = first; code <= last && code !== 0xffff; code += 1) {
          let glyph =
            rangeOffset === 0 ? code : table.getUint16(rangeAt + rangeOffset + (code - first) * 2);
          if (rangeOffset !== 0 && glyph === 0) continue;
          glyph = (glyph + delta) & 0xffff;
          if (glyph !== 0) mapped.add(code);
        }
      }
    } else if (format === 12) {
      for (let group = 0; group < table.getUint32(start + 12); group += 1) {
        const first = table.getUint32(start + 16 + group * 12);
        const last = table.getUint32(start + 20 + group * 12);
        const glyph = table.getUint32(start + 24 + group * 12);
        for (let code = first; code <= last; code += 1) {
          if (glyph + code - first !== 0) mapped.add(code);
        }
      }
    }
  }
  return [...mapped].sort((a, b) => a - b);
}

test("the shipped Dispatch Inter face is used for every character its font file draws", () => {
  const face = dispatchInterUnicodeRange(
    readFileSync(join(import.meta.dir, "..", "..", "theme.css"), "utf8")
  );
  const ranges = unicodeRanges(face);
  const drawn = mappedCodePoints(readFileSync(join(import.meta.dir, "InterVariable-subset.woff2")));
  expect(drawn).toContain(0x41);
  expect(drawn).toContain(0x2192);
  const outside = drawn.filter(
    (code) => !ranges.some(([first, last]) => code >= first && code <= last)
  );
  expect(outside.map((code) => `U+${code.toString(16).toUpperCase().padStart(4, "0")}`)).toEqual(
    []
  );
});

test("the subsetter gets the Dispatch Inter face's ranges, not its fallback's", () => {
  const css = `
    @font-face { font-family: "Inter fallback"; unicode-range: U+0041; }
    /* @font-face { font-family: "Dispatch Inter"; unicode-range: U+0042; } */
    @font-face {
      font-family: "Dispatch Inter";
      src: url("embedded;face.woff2");
      unicode-range:
        U+0000-00FF, U+20AC,
        U+2190-21FF;
    }
  `;
  expect(dispatchInterUnicodeRange(css)).toBe("U+0000-00FF,U+20AC,U+2190-21FF");
});

test("refuses to regenerate a font without a Dispatch Inter unicode-range", () => {
  expect(() => dispatchInterUnicodeRange('@font-face { font-family: "Inter fallback"; }')).toThrow(
    "The stylesheet has no Dispatch Inter face"
  );
  expect(() => dispatchInterUnicodeRange("@font-face { font-family: 'Dispatch Inter'; }")).toThrow(
    "The Dispatch Inter face has no unicode-range"
  );
});

test("a face is read past a ; or a } inside a string or a url", () => {
  const faces = fontFaces(
    '/* { */ @font-face { font-family: "Odd;}"; src: url(data:font/woff2;base64,AAAA) format("woff2"), url("a;b.woff2"); unicode-range: U+0000-00FF; } @font-face { font-family: "Plain"; unicode-range: U+0100 }'
  );
  expect(faces.map((face) => face.get("font-family"))).toEqual(['"Odd;}"', '"Plain"']);
  expect(faces[0]?.get("src")).toBe(
    'url(data:font/woff2;base64,AAAA) format("woff2"), url("a;b.woff2")'
  );
  expect(faces[0]?.get("unicode-range")).toBe("U+0000-00FF");
  expect(faces[1]?.get("unicode-range")).toBe("U+0100");
});
