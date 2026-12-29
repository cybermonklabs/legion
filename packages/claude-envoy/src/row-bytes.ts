import { createHash } from "node:crypto"
import type { RowReference } from "@legion/envoy-client/host/records"

const NEWLINE = 10
const PIECE_BYTES = 4 * 1024 * 1024

export type ByteLocation = Extract<RowReference["location"], { readonly kind: "bytes" }>

interface Piece {
  readonly start: number
  end: number
  readonly rows: ByteLocation[]
}

/**
 * The rows of one confirmation can stand at both ends of a transcript of hundreds of megabytes, so
 * what lies between them must not come into memory with them.
 */
export async function holdsRows(
  read: (start: number, length: number) => Promise<Buffer>,
  rows: readonly ByteLocation[],
): Promise<boolean> {
  const pieces: Piece[] = []
  for (const row of rows.toSorted((left, right) => left.startByte - right.startByte)) {
    const piece = pieces.at(-1)
    if (piece !== undefined && row.endByteExclusive - piece.start <= PIECE_BYTES) {
      piece.end = Math.max(piece.end, row.endByteExclusive)
      piece.rows.push(row)
    } else {
      const start = Math.max(0, row.startByte - 1)
      pieces.push({ start, end: row.endByteExclusive, rows: [row] })
    }
  }
  for (const { start, end, rows: held } of pieces) {
    const bytes = await read(start, end - start)
    for (const { startByte, endByteExclusive, digest } of held) {
      const line = bytes.subarray(startByte - start, endByteExclusive - start)
      if (
        line.at(-1) !== NEWLINE ||
        (startByte !== 0 && bytes[startByte - start - 1] !== NEWLINE) ||
        createHash("sha256").update(line).digest("hex") !== digest
      )
        return false
    }
  }
  return true
}
