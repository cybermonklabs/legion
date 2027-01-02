import { expect, test } from "bun:test";
import { deflateSync } from "node:zlib";

import { eachRow, oneColour } from "./png";

const COLOUR_TYPE: Readonly<Record<number, number>> = { 1: 0, 2: 4, 3: 2, 4: 6 };

function chunk(type: string, body: Uint8Array): Uint8Array {
  const typed = new Uint8Array([...type].map((letter) => letter.charCodeAt(0)));
  const out = new Uint8Array(12 + body.length);
  const view = new DataView(out.buffer);
  view.setUint32(0, body.length);
  out.set(typed, 4);
  out.set(body, 8);
  view.setUint32(8 + body.length, Bun.hash.crc32(new Uint8Array([...typed, ...body])));
  return out;
}

function predict(filter: number, left: number, up: number, upLeft: number): number {
  if (filter === 1) return left;
  if (filter === 2) return up;
  if (filter === 3) return (left + up) >> 1;
  if (filter === 4) {
    const estimate = left + up - upLeft;
    const [a, b, c] = [left, up, upLeft].map((value) => Math.abs(estimate - value));
    if (a !== undefined && b !== undefined && c !== undefined) {
      if (a <= b && a <= c) return left;
      return b <= c ? up : upLeft;
    }
  }
  return 0;
}

function encode(
  width: number,
  height: number,
  channels: number,
  pixel: (x: number, y: number) => readonly number[]
): Uint8Array {
  const stride = width * channels;
  const raw: number[] = [];
  let previous = new Uint8Array(stride);
  for (let y = 0; y < height; y += 1) {
    const row = new Uint8Array(stride);
    for (let x = 0; x < width; x += 1) row.set(pixel(x, y), x * channels);
    const filter = y % 5;
    raw.push(filter);
    for (let at = 0; at < stride; at += 1) {
      const left = at >= channels ? (row[at - channels] ?? 0) : 0;
      const upLeft = at >= channels ? (previous[at - channels] ?? 0) : 0;
      raw.push(((row[at] ?? 0) - predict(filter, left, previous[at] ?? 0, upLeft)) & 0xff);
    }
    previous = row;
  }
  const head = new Uint8Array(13);
  new DataView(head.buffer).setUint32(0, width);
  new DataView(head.buffer).setUint32(4, height);
  head.set([8, COLOUR_TYPE[channels] ?? 0, 0, 0, 0], 8);
  const parts = [
    new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]),
    chunk("IHDR", head),
    chunk("IDAT", deflateSync(new Uint8Array(raw))),
    chunk("IEND", new Uint8Array()),
  ];
  return new Uint8Array(parts.flatMap((part) => [...part]));
}

test("each row filter decodes to the pixels that were written", () => {
  const pixel = (x: number, y: number) => [
    (x * 37 + y * 11) & 0xff,
    (x * 5 + y * 71) & 0xff,
    (x * y * 13) & 0xff,
    (255 - x * 3 - y) & 0xff,
  ];
  const rows: number[][] = [];
  eachRow(encode(9, 10, 4, pixel), (row) => {
    rows.push([...row]);
    return true;
  });

  expect(rows).toEqual(
    Array.from({ length: 10 }, (_, y) => Array.from({ length: 9 }, (_, x) => pixel(x, y)).flat())
  );
});
test("a PNG of one colour is named by that colour, through every row filter", () => {
  expect(oneColour(encode(7, 11, 4, () => [255, 255, 255, 255]))).toBe("rgba(255, 255, 255, 255)");
  expect(oneColour(encode(7, 11, 3, () => [12, 34, 56]))).toBe("rgb(12, 34, 56)");
  expect(oneColour(encode(3, 6, 1, () => [200]))).toBe("grey 200");
  expect(oneColour(encode(3, 6, 2, () => [200, 128]))).toBe("grey 200 at alpha 128");
});

test("one pixel of another colour, anywhere, makes a PNG more than one colour", () => {
  for (const [odd, oddY] of [
    [0, 0],
    [6, 0],
    [3, 4],
    [6, 10],
  ]) {
    const png = encode(7, 11, 4, (x, y) =>
      x === odd && y === oddY ? [255, 255, 254, 255] : [255, 255, 255, 255]
    );
    expect(oneColour(png)).toBeUndefined();
  }
  expect(oneColour(encode(7, 11, 3, (x) => [x * 30, 0, 0]))).toBeUndefined();
});

test("a file that is not a PNG, or a PNG this check cannot read, is an error", () => {
  expect(() => oneColour(new TextEncoder().encode("not a png at all"))).toThrow("not a PNG");
  const png = encode(2, 2, 4, () => [0, 0, 0, 255]);
  png[24] = 16;
  expect(() => oneColour(png)).toThrow(/bit depth 16/u);
});
