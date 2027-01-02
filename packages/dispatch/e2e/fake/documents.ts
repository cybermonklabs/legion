import { createHash } from "node:crypto";
import type { ProseMirrorNode as DocumentNode } from "@legion/proof-editor/display";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { BLOCK_ID_ATTR, blockIdOf, createHeadlessProof } from "@legion/proof-editor/headless";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import {
  createDecoder,
  type Decoder,
  readVarString,
  readVarUint,
  readVarUint8Array,
} from "lib0/decoding";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { UnmodelledRequest } from "./endpoint";
import { holdSpecDocuments } from "./spec-documents";
import { type IssueDocument, issuesOf, type World } from "./world";

interface Markdown {
  readonly type: string;
  readonly ordered?: boolean | null;
  readonly position?: {
    readonly start: { readonly offset?: number };
    readonly end: { readonly offset?: number };
  };
  readonly children?: readonly Markdown[];
}

export interface DocumentBlock {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
  readonly text: string;
  readonly tree: DocumentJSON;
  readonly token: string;
}

export interface DocumentRead {
  readonly markdown: string;
  readonly blocks: readonly DocumentBlock[];
}

export interface DocumentPeer {
  send(frame: Uint8Array): unknown;
}

interface HeldDocument {
  readonly doc: Y.Doc;
  readonly seed: string;
  readonly seedWords: string;
  readonly peers: Map<DocumentPeer, Uint8Array | undefined>;
}

const FRAGMENT = "prosemirror";
const SEED_CLIENT = 1;
const SYNC_STEP_1 = 0;
const SYNC_STEP_2 = 1;
const SYNC_UPDATE = 2;
const AUTH_TOKEN = 0;
const AUTH_AUTHENTICATED = 2;
const EMPTY_AWARENESS = Uint8Array.of(0);
const HASHED_MARK = /(.*)(--[a-zA-Z0-9+/=]{8})$/u;
const MARKDOWN_OF: Readonly<Record<string, (node: Markdown) => boolean>> = {
  blockquote: (node) => node.type === "blockquote",
  bullet_list: (node) => node.type === "list" && node.ordered !== true,
  code_block: (node) => node.type === "code",
  heading: (node) => node.type === "heading",
  list_item: (node) => node.type === "listItem",
  ordered_list: (node) => node.type === "list" && node.ordered === true,
  paragraph: (node) => node.type === "paragraph",
};

const headless = await createHeadlessProof();
const held = new WeakMap<World, Map<string, HeldDocument>>();

function uuidOf(seed: string): string {
  const hex = createHash("sha256").update(seed).digest("hex");
  const variant = (8 | (Number.parseInt(hex.charAt(16), 16) & 3)).toString(16);
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-4${hex.slice(13, 16)}-${variant}${hex.slice(17, 20)}-${hex.slice(20, 32)}`;
}

function stamped(json: DocumentJSON, mint: () => string): DocumentJSON {
  const id = json.attrs?.[BLOCK_ID_ATTR];
  return {
    ...json,
    ...(typeof id === "string" ? { attrs: { ...json.attrs, [BLOCK_ID_ATTR]: mint() } } : {}),
    ...(json.content === undefined
      ? {}
      : { content: json.content.map((child) => stamped(child, mint)) }),
  };
}

function marksOf(text: DocumentJSON): Record<string, unknown> | undefined {
  if (text.marks === undefined || text.marks.length === 0) return undefined;
  return Object.fromEntries(text.marks.map((mark) => [mark.type, mark.attrs ?? {}]));
}

function shared(children: readonly DocumentJSON[]): (Y.XmlElement | Y.XmlText)[] {
  const written: (Y.XmlElement | Y.XmlText)[] = [];
  let run: DocumentJSON[] = [];
  const flush = () => {
    if (run.length === 0) return;
    const text = new Y.XmlText();
    text.applyDelta(run.map((node) => ({ attributes: marksOf(node), insert: node.text ?? "" })));
    written.push(text);
    run = [];
  };
  for (const child of children) {
    if (child.type === "text") {
      run.push(child);
      continue;
    }
    flush();
    const element = new Y.XmlElement(child.type);
    for (const [name, value] of Object.entries(child.attrs ?? {})) {
      if (value !== null) element.setAttribute(name, value as string);
    }
    element.insert(0, shared(child.content ?? []));
    written.push(element);
  }
  flush();
  return written;
}

function nodesOf(child: unknown): DocumentJSON[] {
  if (child instanceof Y.XmlText) {
    const runs: { insert: unknown; attributes?: Record<string, unknown> }[] = child.toDelta();
    return runs.map((run) => {
      const marks = Object.entries(run.attributes ?? {}).map(([name, attrs]) => ({
        attrs: (attrs ?? {}) as Record<string, unknown>,
        type: HASHED_MARK.exec(name)?.[1] ?? name,
      }));
      return { text: String(run.insert), type: "text", ...(marks.length === 0 ? {} : { marks }) };
    });
  }
  if (!(child instanceof Y.XmlElement)) {
    throw new UnmodelledRequest(`the ${FRAGMENT} fragment holds neither an element nor a text`);
  }
  const attrs = child.getAttributes();
  const content = child.toArray().flatMap(nodesOf);
  return [
    {
      type: child.nodeName,
      ...(Object.keys(attrs).length === 0 ? {} : { attrs }),
      ...(content.length === 0 ? {} : { content }),
    },
  ];
}

function documentNode(doc: Y.Doc): DocumentNode {
  const content = doc.getXmlFragment(FRAGMENT).toArray().flatMap(nodesOf);
  return documentFromJSON(headless.schema, { content, type: "doc" });
}

function parsedMarkdown(text: string, source: string): DocumentNode {
  try {
    return headless.parseMarkdown(text);
  } catch (error) {
    throw new UnmodelledRequest(`the editor reads no document from ${source}: ${String(error)}`);
  }
}

function heldOf(world: World, spec: IssueDocument): HeldDocument {
  const documents = held.get(world) ?? new Map<string, HeldDocument>();
  held.set(world, documents);
  const found = documents.get(spec.id);
  if (found !== undefined) return found;
  let minted = 0;
  const parsed = parsedMarkdown(spec.text, spec.id);
  const json = stamped(parsed.toJSON() as DocumentJSON, () => {
    minted += 1;
    return uuidOf(`${spec.id}#${minted}`);
  });
  const doc = new Y.Doc();
  doc.clientID = SEED_CLIENT;
  doc.getXmlFragment(FRAGMENT).insert(0, shared(json.content ?? []));
  const made: HeldDocument = {
    doc,
    peers: new Map(),
    seed: spec.text,
    seedWords: headless.serializeMarkdown(parsed),
  };
  documents.set(spec.id, made);
  return made;
}

export function documentOf(world: World, id: string): IssueDocument | undefined {
  return issuesOf(world).find((issue) => issue.spec?.id === id)?.spec;
}

function wordsOf(document: HeldDocument, node: DocumentNode): string {
  const words = headless.serializeMarkdown(node);
  return words === document.seedWords ? document.seed : words;
}

function documentText(world: World, spec: IssueDocument): string {
  const document = heldOf(world, spec);
  return wordsOf(document, documentNode(document.doc));
}

function withoutBlockIds(json: DocumentJSON): DocumentJSON {
  const { [BLOCK_ID_ATTR]: _, ...attrs } = json.attrs ?? {};
  return {
    ...json,
    ...(json.attrs === undefined ? {} : { attrs }),
    ...(json.content === undefined ? {} : { content: json.content.map(withoutBlockIds) }),
  };
}

export function markdownTree(text: string): DocumentJSON {
  return withoutBlockIds(parsedMarkdown(text, "a text").toJSON() as DocumentJSON);
}

function placed(node: DocumentNode, markdown: string, mark: Markdown, into: DocumentBlock[]): void {
  const id = blockIdOf(node);
  const start = mark.position?.start.offset;
  const end = mark.position?.end.offset;
  if (start === undefined || end === undefined) {
    throw new UnmodelledRequest(`the fake finds no place of a ${node.type.name} in the text`);
  }
  if (id !== null && node.type.name !== "list_item") {
    const tree = withoutBlockIds(node.toJSON() as DocumentJSON);
    into.push({
      from: Buffer.byteLength(markdown.slice(0, start)),
      id,
      text: markdown.slice(start, end),
      to: Buffer.byteLength(markdown.slice(0, end)),
      token: `sha256:${createHash("sha256").update(JSON.stringify(tree)).digest("hex")}`,
      tree,
      type: node.type.name,
    });
  }
  if (!node.inlineContent) paired(node, markdown, mark, into);
}

function paired(node: DocumentNode, markdown: string, mark: Markdown, into: DocumentBlock[]): void {
  const marks = mark.children ?? [];
  if (marks.length !== node.childCount) {
    throw new UnmodelledRequest(`the fake reads the ${node.type.name} apart from its text`);
  }
  node.forEach((child, _offset, index) => {
    const found = marks[index];
    const matches = MARKDOWN_OF[child.type.name];
    if (found === undefined || matches === undefined || !matches(found)) {
      throw new UnmodelledRequest(`the fake places no ${child.type.name} block in the text`);
    }
    placed(child, markdown, found, into);
  });
}

function documentRead(world: World, spec: IssueDocument): DocumentRead {
  const document = heldOf(world, spec);
  const node = documentNode(document.doc);
  const markdown = wordsOf(document, node);
  const root: Markdown = fromMarkdown(markdown, {
    extensions: [gfmTaskListItem()],
    mdastExtensions: [gfmTaskListItemFromMarkdown()],
  });
  const blocks: DocumentBlock[] = [];
  paired(node, markdown, root, blocks);
  return { blocks, markdown };
}

holdSpecDocuments({ read: documentRead, text: documentText });

function frame(name: string, type: number, write: (encoder: Encoder) => void): Uint8Array {
  const encoder = createEncoder();
  writeVarString(encoder, name);
  writeVarUint(encoder, type);
  write(encoder);
  return toUint8Array(encoder);
}

function syncFrame(name: string, step: number, payload: Uint8Array): Uint8Array {
  return frame(name, MessageType.Sync, (encoder) => {
    writeVarUint(encoder, step);
    writeVarUint8Array(encoder, payload);
  });
}

function others(document: HeldDocument, peer: DocumentPeer): DocumentPeer[] {
  return [...document.peers.keys()].filter((other) => other !== peer);
}

export function joinDocument(world: World, spec: IssueDocument, peer: DocumentPeer): void {
  heldOf(world, spec).peers.set(peer, undefined);
}

export function leaveDocument(world: World, spec: IssueDocument, peer: DocumentPeer): void {
  heldOf(world, spec).peers.delete(peer);
}

function synced(document: HeldDocument, peer: DocumentPeer, name: string, decoder: Decoder): void {
  const step = readVarUint(decoder);
  const payload = readVarUint8Array(decoder);
  if (step === SYNC_STEP_1) {
    peer.send(syncFrame(name, SYNC_STEP_2, Y.encodeStateAsUpdate(document.doc, payload)));
    peer.send(syncFrame(name, SYNC_STEP_1, Y.encodeStateVector(document.doc)));
    return;
  }
  if (step !== SYNC_STEP_2 && step !== SYNC_UPDATE) return;
  Y.applyUpdate(document.doc, payload, peer);
  peer.send(frame(name, MessageType.SyncStatus, (encoder) => writeVarUint(encoder, 1)));
  for (const other of others(document, peer)) other.send(syncFrame(name, SYNC_UPDATE, payload));
}

export function receiveFrame(
  world: World,
  spec: IssueDocument,
  peer: DocumentPeer,
  sent: Uint8Array
): void {
  const document = heldOf(world, spec);
  const decoder = createDecoder(sent);
  const name = readVarString(decoder);
  switch (readVarUint(decoder)) {
    case MessageType.Auth:
      if (readVarUint(decoder) !== AUTH_TOKEN) return;
      peer.send(
        frame(name, MessageType.Auth, (encoder) => {
          writeVarUint(encoder, AUTH_AUTHENTICATED);
          writeVarString(encoder, "read-write");
        })
      );
      return;
    case MessageType.Sync:
      synced(document, peer, name, decoder);
      return;
    case MessageType.Awareness: {
      const update = readVarUint8Array(decoder);
      document.peers.set(peer, update);
      for (const other of others(document, peer)) {
        other.send(
          frame(name, MessageType.Awareness, (encoder) => writeVarUint8Array(encoder, update))
        );
      }
      return;
    }
    case MessageType.QueryAwareness: {
      const known = others(document, peer).flatMap((other) => document.peers.get(other) ?? []);
      for (const update of known.length === 0 ? [EMPTY_AWARENESS] : known) {
        peer.send(
          frame(name, MessageType.Awareness, (encoder) => writeVarUint8Array(encoder, update))
        );
      }
      return;
    }
  }
}
