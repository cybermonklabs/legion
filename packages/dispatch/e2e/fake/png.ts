import { inflateSync } from "node:zlib";

const SIGNATURE = [137, 80, 78, 71, 13, 10, 26, 10];
const CHANNELS: Readonly<Record<number, number>> = { 0: 1, 2: 3, 4: 2, 6: 4 };

function paeth(left: number, up: number, upLeft: number): number {
  const estimate = left + up - upLeft;
  const toLeft = Math.abs(estimate - left);
  const toUp = Math.abs(estimate - up);
  const toUpLeft = Math.abs(estimate - upLeft);
  if (toLeft <= toUp && toLeft <= toUpLeft) return left;
  return toUp <= toUpLeft ? up : upLeft;
}

interface Header {
  readonly channels: number;
  readonly height: number;
  readonly width: number;
}

function header(png: Uint8Array): { readonly data: Uint8Array; readonly header: Header } {
  if (png.length < SIGNATURE.length || SIGNATURE.some((byte, at) => png[at] !== byte)) {
    throw new Error("not a PNG");
  }
  const view = new DataView(png.buffer, png.byteOffset, png.byteLength);
  let found: Header | undefined;
  const data: Uint8Array[] = [];
  for (let at = SIGNATURE.length; at + 8 <= png.length; ) {
    const length = view.getUint32(at);
    const type = String.fromCharCode(...png.subarray(at + 4, at + 8));
    const body = png.subarray(at + 8, at + 8 + length);
    if (type === "IHDR") {
      const [depth, colour, , , interlace] = body.subarray(8, 13);
      const channels = colour === undefined ? undefined : CHANNELS[colour];
      if (depth !== 8 || channels === undefined || interlace !== 0) {
        throw new Error(
          `a PNG of bit depth ${depth}, colour type ${colour} and interlace ${interlace}, which this check does not read`
        );
      }
      found = { channels, height: view.getUint32(at + 12), width: view.getUint32(at + 8) };
    } else if (type === "IDAT") {
      data.push(body);
    } else if (type === "IEND") {
      break;
    }
    at += 12 + length;
  }
  if (found === undefined) throw new Error("a PNG without its header");
  return { data: inflateSync(Buffer.concat(data)), header: found };
}

function colourOf(pixel: Uint8Array): string {
  const [first = 0, second = 0, third = 0, fourth = 0] = pixel;
  switch (pixel.length) {
    case 1:
      return `grey ${first}`;
    case 2:
      return `grey ${first} at alpha ${second}`;
    case 3:
      return `rgb(${first}, ${second}, ${third})`;
    default:
      return `rgba(${first}, ${second}, ${third}, ${fourth})`;
  }
}

export function eachRow(
  png: Uint8Array,
  visit: (row: Uint8Array, channels: number) => boolean
): void {
  const { data, header: shape } = header(png);
  const { channels, height, width } = shape;
  const stride = width * channels;
  if (data.length < height * (stride + 1)) throw new Error("a PNG whose pixel data is cut short");
  let previous = new Uint8Array(stride);
  let row = new Uint8Array(stride);
  for (let y = 0; y < height; y += 1) {
    const start = y * (stride + 1);
    const filter = data[start];
    const line = data.subarray(start + 1, start + 1 + stride);
    for (let x = 0; x < stride; x += 1) {
      const left = x >= channels ? (row[x - channels] ?? 0) : 0;
      const up = previous[x] ?? 0;
      const upLeft = x >= channels ? (previous[x - channels] ?? 0) : 0;
      const raw = line[x] ?? 0;
      let value: number;
      switch (filter) {
        case 0:
          value = raw;
          break;
        case 1:
          value = raw + left;
          break;
        case 2:
          value = raw + up;
          break;
        case 3:
          value = raw + ((left + up) >> 1);
          break;
        case 4:
          value = raw + paeth(left, up, upLeft);
          break;
        default:
          throw new Error(`a PNG row with filter ${filter}, which PNG does not define`);
      }
      row[x] = value & 0xff;
    }
    if (!visit(row, channels)) return;
    [previous, row] = [row, previous];
  }
}

export function oneColour(png: Uint8Array): string | undefined {
  let first: Uint8Array | undefined;
  let one = true;
  eachRow(png, (row, channels) => {
    first ??= row.slice(0, channels);
    const colour = first;
    one = row.every((value, at) => value === colour[at % channels]);
    return one;
  });
  return one && first !== undefined ? colourOf(first) : undefined;
}
