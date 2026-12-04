/** A browser edit's settled version, read back as a row in a browser reads one. The Go rows hold
 *  the room's tree before and after the settlement and judge it with `pmdoc.NewMisread`; a row in
 *  a browser holds no tree, since the page gives none, so it judges through the API. The
 *  settlement versions the room as it holds it, so the room's text is the newest version's
 *  markdown, at that version, and no update of the room waits; that markdown round-trips unchanged
 *  (`POST /api/v1/markdown/round-trip`); and a row that starts from a stored version finds each
 *  block the room held before the row's edit in the settled room under the same id with the same
 *  markdown, so the settlement changed no block the row did not write. A row that types every
 *  block has no version before it, and the round trip of the whole settled version stands for
 *  every block.
 *
 *  A block's id is the room's: a stored version's text holds none, so the blocks are read from
 *  the room (`GET /api/v1/artifacts/{id}/text?blocks=true`), which reads its markdown and its
 *  blocks from one tree, while it holds the version the row started from and once it holds the
 *  settled one. */
import { expect } from "@playwright/test";

import { getArtifact, getArtifactTextBlocks, getArtifactVersion, markdownRoundTrip } from "./api";

/** The number of the artifact's newest version, which the server assigns, or undefined while it
 *  has none. */
export async function newestVersion(artifactId: string): Promise<number | undefined> {
  const numbers = ((await getArtifact(artifactId)).versions ?? []).map(({ number }) => number);
  return numbers.length === 0 ? undefined : Math.max(...numbers);
}

/** The newest version's markdown, or undefined while the artifact has no version. */
export async function newestMarkdown(artifactId: string): Promise<string | undefined> {
  const version = await newestVersion(artifactId);
  return version === undefined
    ? undefined
    : (await getArtifactVersion(artifactId, version)).markdown;
}

/** What Dispatch would store for `markdown`: the round-trip route's answer, which writes nothing. */
export async function roundTrip(markdown: string): Promise<string> {
  return (await markdownRoundTrip({ markdown })).markdown;
}

/** One block of the room: its id and the markdown of its span. */
export interface RoomBlock {
  readonly id: string;
  readonly markdown: string;
}

/** The room's text as one tree gives it: its markdown, the version it holds, whether an update
 *  of it waits for a settlement, and its blocks in document order. */
interface RoomText {
  readonly markdown: string;
  readonly version: number | null;
  readonly unsettled: boolean;
  readonly blocks: readonly RoomBlock[];
}

async function roomText(artifactId: string): Promise<RoomText> {
  const { blocks, markdown, unsettled, version } = await getArtifactTextBlocks(artifactId);
  if (blocks === undefined) throw new Error(`the text of ${artifactId} named no blocks`);
  return {
    blocks: blocks.map(({ from, id, to }) => ({ id, markdown: markdown.slice(from, to) })),
    markdown,
    unsettled,
    version,
  };
}

/** The blocks of the room before the row edits it, while it holds the version the row seeded. A
 *  room of no block fails here rather than leaving the row's check of the blocks it kept nothing
 *  to compare. */
export async function startingBlocks(artifactId: string): Promise<readonly RoomBlock[]> {
  const { blocks } = await roomText(artifactId);
  if (blocks.length === 0) throw new Error(`the room of ${artifactId} holds no block`);
  return blocks;
}

/** A settled version: its number, its markdown, and the blocks of the room that holds it. */
export interface Settled {
  readonly version: number;
  readonly markdown: string;
  readonly blocks: readonly RoomBlock[];
}

/** Waits until the newest version of `artifactId` stores `markdown`, then until the room holds
 *  that version settled: the room's text is the version's markdown, at that version, and no
 *  update of the room waits for a settlement. */
export async function settledVersion(artifactId: string, markdown: string): Promise<Settled> {
  // The newest version the poll read, the one that stores `markdown` once the poll passes.
  let version: number | undefined;
  await expect
    .poll(
      async () => {
        version = await newestVersion(artifactId);
        return version === undefined
          ? undefined
          : (await getArtifactVersion(artifactId, version)).markdown;
      },
      { message: "the settlement never versioned the room's text as the row expects" }
    )
    .toBe(markdown);
  if (version === undefined) throw new Error(`${artifactId} has no version`);
  let room: RoomText | undefined;
  await expect
    .poll(
      async () => {
        room = await roomText(artifactId);
        return { markdown: room.markdown, unsettled: room.unsettled, version: room.version };
      },
      { message: "the room does not hold the settled version" }
    )
    .toEqual({ markdown, unsettled: false, version });
  // A poll whose row has already ended passes without reading, and leaves no room behind.
  if (room === undefined) throw new Error(`the room of ${artifactId} was never read`);
  return { blocks: room.blocks, markdown, version };
}

/** Fails unless every block of `before` is in `after` under its id, with its markdown. */
function expectBlocksKept(before: readonly RoomBlock[], after: readonly RoomBlock[]): void {
  const settled = new Map(after.map(({ id, markdown }) => [id, markdown]));
  expect(
    before.map(({ id }) => ({ id, markdown: settled.get(id) })),
    "a block of the room before the row's edit, in the settled room"
  ).toEqual(before.map(({ id, markdown }) => ({ id, markdown })));
}

/** Fails unless the settled version reads back: its markdown round-trips unchanged, and every
 *  block of `before`, the room's blocks before the row's edit, is in the settled room under the
 *  same id with the same markdown. */
export async function expectSettledReadsBack(
  settled: Settled,
  before: readonly RoomBlock[]
): Promise<void> {
  expect(await roundTrip(settled.markdown), "the settled version, read back by Dispatch").toBe(
    settled.markdown
  );
  expectBlocksKept(before, settled.blocks);
}
