import { baseUrl, userHeaders } from "./api";
import { expect } from "./test";

/** Where a document read came from once its room had left the process. */
export interface DurableSource {
  readonly artifactId: string;
  readonly source: "stored updates";
  readonly residentRooms: readonly string[];
  readonly waitedMs: number;
}

async function residentRooms(): Promise<string[]> {
  const response = await fetch(new URL("/api/v1/artifacts/_test/rooms", baseUrl), {
    headers: await userHeaders(),
  });
  if (!response.ok) throw new Error(`resident rooms ${response.status}: ${await response.text()}`);
  return ((await response.json()) as { rooms: string[] }).rooms;
}

/** Waits until no room of `artifactId` is resident, so the next server read rebuilds it from its
 *  stored updates rather than answering from a room a client could have repaired. A room stays a
 *  minute after its last peer and the sweep runs every 30 s (`cmd/dispatch/README.md`), so the
 *  wait allows two sweeps past that. Every browser client of the document must be closed first. */
export async function durableSource(artifactId: string): Promise<DurableSource> {
  const started = Date.now();
  let rooms: string[] = [];
  await expect
    .poll(
      async () => {
        rooms = await residentRooms();
        return rooms.includes(artifactId);
      },
      {
        intervals: [1_000],
        message: `the room of ${artifactId} leaves the process`,
        timeout: 150_000,
      }
    )
    .toBe(false);
  return {
    artifactId,
    residentRooms: rooms,
    source: "stored updates",
    waitedMs: Date.now() - started,
  };
}
