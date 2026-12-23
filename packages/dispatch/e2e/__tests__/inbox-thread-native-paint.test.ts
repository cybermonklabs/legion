import { describe, expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { deflateSync } from "node:zlib";
import {
  browserReceiptFrame,
  decodePaintPNG,
  paintWitnessGreen,
  paintWitnessGreenPrefix,
  verifyPaintWitnessPNG,
} from "../acceptance/inbox-thread-parity-compare";
import {
  eventReceipt,
  type PairBrowserObservation,
  registryReceipt,
} from "../inbox-thread-pair-observations";

function chunk(type: string, data: Buffer): Buffer {
  const name = Buffer.from(type);
  const result = Buffer.alloc(data.length + 12);
  result.writeUInt32BE(data.length);
  name.copy(result, 4);
  data.copy(result, 8);
  let crc = 0xffffffff;
  for (const byte of Buffer.concat([name, data])) {
    crc ^= byte;
    for (let bit = 0; bit < 8; bit += 1) crc = (crc >>> 1) ^ ((crc & 1) === 0 ? 0 : 0xedb88320);
  }
  result.writeUInt32BE((crc ^ 0xffffffff) >>> 0, data.length + 8);
  return result;
}

function pngFixture(channels: 3 | 4, filters: readonly number[], green: boolean): Buffer {
  const width = 7;
  const height = filters.length;
  const stride = width * channels;
  const pixels = Buffer.from(
    Array.from({ length: stride * height }, (_, offset) => (offset * 41 + 17) & 255)
  );
  const at = (2 * width + 2) * channels;
  pixels[at] = green ? 0 : 1;
  pixels[at + 1] = 255;
  pixels[at + 2] = 0;
  const filtered = Buffer.alloc((stride + 1) * height);
  for (let row = 0; row < height; row += 1) {
    const filter = filters[row];
    filtered[row * (stride + 1)] = filter;
    for (let column = 0; column < stride; column += 1) {
      const index = row * stride + column;
      const left = column < channels ? 0 : pixels[index - channels];
      const above = row === 0 ? 0 : pixels[index - stride];
      const upperLeft = row === 0 || column < channels ? 0 : pixels[index - stride - channels];
      let prediction = 0;
      if (filter === 1) prediction = left;
      else if (filter === 2) prediction = above;
      else if (filter === 3) prediction = Math.floor((left + above) / 2);
      else if (filter === 4) {
        const estimate = left + above - upperLeft;
        const distances = [left, above, upperLeft].map((value) => Math.abs(estimate - value));
        prediction = [left, above, upperLeft][distances.indexOf(Math.min(...distances))];
      }
      filtered[row * (stride + 1) + 1 + column] = (pixels[index] - prediction) & 255;
    }
  }
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header[8] = 8;
  header[9] = channels === 3 ? 2 : 6;
  const compressed = deflateSync(filtered);
  const split = Math.floor(compressed.length / 2);
  return Buffer.concat([
    Buffer.from("89504e470d0a1a0a", "hex"),
    chunk("IHDR", header),
    chunk("IDAT", compressed.subarray(0, split)),
    chunk("IDAT", compressed.subarray(split)),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}

describe("the native PNG witness prefix", () => {
  for (const channels of [3, 4] as const)
    for (const filter of [0, 1, 2, 3, 4])
      for (const green of [false, true])
        test(`${channels} channels, filter ${filter}, green ${green}`, async () => {
          const png = pngFixture(channels, [filter, filter, filter, filter, filter], green);
          expect(paintWitnessGreen(decodePaintPNG(png))).toBe(green);
          const fast = await paintWitnessGreenPrefix(png);
          expect(fast).toBe(green);
          expect(paintWitnessGreen(verifyPaintWitnessPNG(png, fast))).toBe(green);
        });

  test("reconstructs dependencies across mixed preceding scanline filters", async () => {
    const png = pngFixture(4, [1, 4, 2, 3, 0], true);
    expect(await paintWitnessGreenPrefix(png)).toBe(true);
    expect(paintWitnessGreen(decodePaintPNG(png))).toBe(true);
  });

  test("invalidates either direction of fast/full disagreement without choosing another frame", () => {
    expect(() => verifyPaintWitnessPNG(pngFixture(3, [0, 1, 4], true), false)).toThrow(
      /comparative proof unavailable.*fast.*full/
    );
    expect(() => verifyPaintWitnessPNG(pngFixture(4, [4, 2, 3], false), true)).toThrow(
      /comparative proof unavailable.*fast.*full/
    );
  });

  test("full verification rejects an unsupported filter after the witness prefix", async () => {
    const png = pngFixture(3, [0, 0, 0, 0, 5], true);
    const fast = await paintWitnessGreenPrefix(png);
    expect(fast).toBe(true);
    expect(() => verifyPaintWitnessPNG(png, fast)).toThrow(/comparative proof unavailable.*filter/);
  });

  test("unsupported input is unavailable evidence", async () => {
    await expect(paintWitnessGreenPrefix(Buffer.from("not a PNG"))).rejects.toThrow(
      /comparative proof unavailable/
    );
    const png = pngFixture(4, [0, 0, 0], true);
    png[24] = 16;
    await expect(paintWitnessGreenPrefix(png)).rejects.toThrow(/comparative proof unavailable/);
  });
});

const observation = (): PairBrowserObservation => ({
  inputs: [{ at: 10, kind: "pointerdown", row: "reply:root" }],
  events: [
    { at: 104, id: "80", type: "comment.created" },
    { at: 109, id: "81", type: "comment.edited" },
  ],
  timers: [],
  fetches: [
    {
      calledAt: 20,
      path: "/api/v1/agents/states",
      event: null,
      timer: null,
      fetchFulfilledAt: 125,
      registryTitles: [{ session: "session", title: "Renamed" }],
    },
  ],
});

describe("actual paired-page receipts", () => {
  test("uses the browser event receipt, not the release or Node send return", () => {
    expect(eventReceipt(observation(), ["80"], 100)).toEqual({
      at: 104,
      kind: "websocket-message",
      ids: ["80"],
    });
    expect(eventReceipt(observation(), ["80", "81"], 100)?.at).toBe(109);
  });

  test("missing, stale or empty event receipt sets never become a fabricated common receipt", () => {
    expect(eventReceipt(observation(), ["missing"], 100)).toBeNull();
    expect(eventReceipt(observation(), ["80"], 105)).toBeNull();
    expect(eventReceipt(observation(), [], 100)).toBeNull();
  });

  test("labels registry receipt as the in-page fetch-promise callback, not responseStart", () => {
    expect(registryReceipt(observation(), "session", "Renamed", 100)).toEqual({
      at: 125,
      kind: "fetch-promise",
      ids: ["/api/v1/agents/states:20"],
    });
    expect(registryReceipt(observation(), "session", "Old title", 100)).toBeNull();
    expect(registryReceipt(observation(), "session", "Renamed", 126)).toBeNull();
  });

  test("locates receipt in the commanded frame schedule without moving the common release", () => {
    const frames = [116, 133].map((commandedAt, index) => ({
      index: index + 1,
      frameTimeTicks: commandedAt,
      commandedAt,
      completedAt: commandedAt + 10,
      chromiumPostCompletionTimestamp: commandedAt + 10,
      hasDamage: true,
      witness: false,
      pngSHA256: "a".repeat(64),
    }));
    const receipt = { at: 104, kind: "websocket-message" as const, ids: ["80"] };
    expect(browserReceiptFrame(receipt, frames)).toBe(0);
    expect(browserReceiptFrame({ ...receipt, at: 120 }, frames)).toBe(1);
    expect(browserReceiptFrame({ ...receipt, at: 140 }, frames)).toBe(2);
    expect(browserReceiptFrame(null, frames)).toBeNull();
  });

  test("uses registry fulfillment order, not request order, for the actual first receipt", () => {
    const seen = observation();
    seen.fetches.push({
      ...seen.fetches[0],
      calledAt: 30,
      fetchFulfilledAt: 110,
    });
    expect(registryReceipt(seen, "session", "Renamed", 100)?.at).toBe(110);
  });
});

test("the offline checker verifies both witness outcomes and rejects unsupported input", async () => {
  const scratch = process.env.TMPDIR;
  if (scratch === undefined) throw new Error("the checker fixture requires TMPDIR");
  const directory = await mkdtemp(join(scratch, "native-paint-check-"));
  try {
    const yes = join(directory, "green.png");
    const no = join(directory, "red.png");
    const bad = join(directory, "unsupported.png");
    const report = join(directory, "report.json");
    await writeFile(yes, pngFixture(4, [4, 3, 2, 1, 0], true));
    await writeFile(no, pngFixture(3, [1, 2, 3, 4, 0], false));
    await writeFile(bad, "not a PNG");
    const script = fileURLToPath(
      new URL("../acceptance/inbox-thread-native-paint-check.ts", import.meta.url)
    );
    const run = async (paths: string[]) => {
      const child = Bun.spawn([process.execPath, script, "--out", report, ...paths], {
        stdout: "pipe",
        stderr: "pipe",
      });
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      return { code, stdout, stderr };
    };
    const clean = await run([yes, no]);
    expect(clean.code, clean.stderr).toBe(0);
    expect(JSON.parse(await readFile(report, "utf8")).summary).toEqual({
      files: 2,
      distinctImages: 2,
      matched: 2,
      green: 1,
      notGreen: 1,
      failed: 0,
    });
    const rejected = await run([yes, bad]);
    expect(rejected.code).toBe(1);
    const saved = JSON.parse(await readFile(report, "utf8"));
    expect(saved.summary.failed).toBe(1);
    expect(saved.records.find((record: { path: string }) => record.path === bad).error).toContain(
      "comparative proof unavailable"
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
