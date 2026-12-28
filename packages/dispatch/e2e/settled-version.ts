import { expect } from "@playwright/test";

import { getArtifact, getArtifactTextBlocks, getArtifactVersion, markdownRoundTrip } from "./api";

export async function newestVersion(artifactId: string): Promise<number | undefined> {
  const numbers = ((await getArtifact(artifactId)).versions ?? []).map(({ number }) => number);
  return numbers.length === 0 ? undefined : Math.max(...numbers);
}

export async function newestMarkdown(artifactId: string): Promise<string | undefined> {
  const version = await newestVersion(artifactId);
  return version === undefined
    ? undefined
    : (await getArtifactVersion(artifactId, version)).markdown;
}

export async function roundTrip(markdown: string): Promise<string> {
  return (await markdownRoundTrip({ markdown })).markdown;
}

export interface RoomBlock {
  readonly id: string;
  readonly markdown: string;
}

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

export async function startingBlocks(artifactId: string): Promise<readonly RoomBlock[]> {
  const { blocks } = await roomText(artifactId);
  if (blocks.length === 0) throw new Error(`the room of ${artifactId} holds no block`);
  return blocks;
}

export interface Settled {
  readonly version: number;
  readonly markdown: string;
  readonly blocks: readonly RoomBlock[];
}

export async function settledVersion(artifactId: string, markdown: string): Promise<Settled> {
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
  if (room === undefined) throw new Error(`the room of ${artifactId} was never read`);
  return { blocks: room.blocks, markdown, version };
}

function expectBlocksKept(before: readonly RoomBlock[], after: readonly RoomBlock[]): void {
  const settled = new Map(after.map(({ id, markdown }) => [id, markdown]));
  expect(
    before.map(({ id }) => ({ id, markdown: settled.get(id) })),
    "a block of the room before the row's edit, in the settled room"
  ).toEqual(before.map(({ id, markdown }) => ({ id, markdown })));
}

export async function expectSettledReadsBack(
  settled: Settled,
  before: readonly RoomBlock[]
): Promise<void> {
  expect(await roundTrip(settled.markdown), "the settled version, read back by Dispatch").toBe(
    settled.markdown
  );
  expectBlocksKept(before, settled.blocks);
}
