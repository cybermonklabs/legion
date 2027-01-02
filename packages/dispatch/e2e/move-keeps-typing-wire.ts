import type { DocumentFrame } from "./document-frames";
import type { DocumentTransport } from "./editor";
import { expect } from "./test";

const MOVE_RECORD = "dispatch-move/1:";

export function hasDocumentEdit(frame: DocumentFrame): boolean {
  return frame.clocks.length > 0 || frame.deletes.length > 0;
}

export async function releaseEdits(
  transport: DocumentTransport,
  author: string
): Promise<readonly DocumentFrame[]> {
  const { sent, dropped } = await transport.releaseClientFrames();
  const edits = sent.filter(hasDocumentEdit);
  expect(dropped, `${author}'s socket remains open for release`).toEqual([]);
  expect(edits.length, `${author}'s document edit was forwarded`).toBeGreaterThan(0);
  return edits;
}

export function isMoveRecord(frame: DocumentFrame): boolean {
  return frame.from === "page" && frame.stateless?.startsWith(`${MOVE_RECORD}{`) === true;
}

export async function expectMarkedMove(
  wire: DocumentTransport,
  artifactId: string,
  what: string,
  after = -1
): Promise<DocumentFrame> {
  const records = () =>
    wire
      .clientFrames()
      .filter(
        (frame) => frame.index > after && frame.document === artifactId && isMoveRecord(frame)
      );
  await expect.poll(() => records().length, { message: `${what} sends one move record` }).toBe(1);
  const [record] = records();
  if (record === undefined) throw new Error(`${what} sent no move record`);
  const body = JSON.parse((record.stateless ?? "").slice(MOVE_RECORD.length)) as {
    readonly item?: Record<string, unknown>;
    readonly move?: unknown;
  };
  const named = Object.fromEntries(
    Object.entries(body.item ?? {}).map(([key, value]) => [key.toLowerCase(), value])
  );
  const { client, clock } = named;
  if (typeof client !== "number" || typeof clock !== "number") {
    throw new Error(`${what}: the move record names no item: ${record.stateless}`);
  }
  expect(
    typeof body.move === "object" && body.move !== null && !Array.isArray(body.move),
    `${what}: the record carries its move as an object`
  ).toBe(true);
  const carriers = () =>
    wire
      .clientFrames()
      .filter(
        (frame) =>
          frame.socket === record.socket &&
          frame.document === artifactId &&
          (frame.sync === "update" || frame.sync === "step2") &&
          frame.clocks.some(
            (range) => range.client === client && range.from <= clock && clock < range.to
          )
      );
  await expect
    .poll(() => carriers().filter((frame) => frame.index > record.index).length, {
      message: `${what}: the record's socket sends the item ${client}:${clock} after the record`,
    })
    .toBeGreaterThan(0);
  expect(
    carriers().filter((frame) => frame.index < record.index),
    `${what}: no frame on the record's socket carries its item before the record`
  ).toEqual([]);
  const [paired] = carriers();
  expect(
    paired?.sync,
    `${what}: the first frame after the record that holds its item is a raw Update`
  ).toBe("update");
  expect(
    carriers().filter((frame) => frame.sync === "update"),
    `${what}: exactly one raw Update on the record's socket holds the item`
  ).toHaveLength(1);
  await expect
    .poll(() => (paired === undefined ? undefined : wire.receipt(paired)?.status), {
      message: `${what}: Dispatch answers the paired Update positively`,
    })
    .toBe(1);
  return record;
}
