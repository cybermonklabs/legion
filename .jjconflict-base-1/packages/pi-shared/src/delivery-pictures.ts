import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { readPictures, shownPictureAddresses } from "@legion/envoy-client/dispatch-picture-tools";
import { imageBlocks, pictureAddresses } from "@legion/envoy-client/dispatch-pictures";
import type { ContentBlock } from "./pi-types";

export interface PictureDelivery {
  readonly content: string | ContentBlock[];
  readonly shown: readonly string[];
}

export async function withDeliveredPictures(
  text: string,
  addresses: readonly string[],
  client: () => Promise<DispatchClient | undefined>,
  named: boolean,
  shown: ReadonlySet<string>
): Promise<PictureDelivery> {
  const textAlone = { content: text, shown: [] };
  if (addresses.length === 0) return textAlone;
  let dispatch: DispatchClient | undefined;
  try {
    dispatch = await client();
  } catch {
    return textAlone;
  }
  if (dispatch === undefined) return textAlone;
  const unique = [...new Set(addresses)];
  const shownEarlier = unique.some((address) => shown.has(address));
  const pictures = await readPictures(dispatch, unique, shown);
  const content = named ? `${text}\n\n${pictures.lines.join("\n")}` : text;
  if (pictures.images.length === 0) return shownEarlier ? { content, shown: [] } : textAlone;
  return {
    content: [{ type: "text", text: content }, ...imageBlocks(pictures.images)],
    shown: pictures.shown,
  };
}

interface TranscriptMessage {
  readonly role: unknown;
  readonly content: unknown;
}

function entryMessage(entry: unknown): TranscriptMessage | undefined {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (entry.type === "custom_message") {
    return { role: "custom", content: "content" in entry ? entry.content : undefined };
  }
  if (entry.type !== "message" || !("message" in entry)) return undefined;
  const { message } = entry;
  if (typeof message !== "object" || message === null) return undefined;
  return {
    role: "role" in message ? message.role : undefined,
    content: "content" in message ? message.content : undefined,
  };
}

export function transcriptPictures(entries: readonly unknown[]): string[] {
  const shown = new Set<string>();
  for (const entry of entries) {
    const message = entryMessage(entry);
    if (message === undefined) continue;
    const { content } = message;
    const texts: string[] = [];
    let images = 0;
    if (typeof content === "string") texts.push(content);
    else if (Array.isArray(content)) {
      for (const block of content) {
        if (typeof block !== "object" || block === null || !("type" in block)) continue;
        if (block.type === "image") images++;
        if (block.type === "text" && "text" in block && typeof block.text === "string") {
          texts.push(block.text);
        }
      }
    }
    for (const address of shownPictureAddresses(texts)) shown.add(address);
    if (message.role !== "user" || images === 0) continue;
    const embedded = new Set(texts.flatMap(pictureAddresses));
    if (embedded.size === images) for (const address of embedded) shown.add(address);
  }
  return [...shown];
}

function entryField(entry: unknown, field: "type" | "id" | "firstKeptEntryId"): unknown {
  if (typeof entry !== "object" || entry === null || !(field in entry)) return undefined;
  return Reflect.get(entry, field);
}

export function liveContext(branch: readonly unknown[]): readonly unknown[] {
  for (let index = branch.length - 1; index >= 0; index--) {
    const type = entryField(branch[index], "type");
    if (type === "reset_boundary") return branch.slice(index + 1);
    if (type !== "compaction") continue;
    const firstKept = entryField(branch[index], "firstKeptEntryId");
    if (typeof firstKept === "string") {
      for (let kept = index - 1; kept >= 0; kept--) {
        if (entryField(branch[kept], "id") === firstKept) return branch.slice(kept);
      }
    }
    return branch.slice(index);
  }
  return branch;
}
