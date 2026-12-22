/** What a rollback reads once a has stopped and b, the previous release, serves the document
 *  alone, and each way that read fails what a rollback must hold (`rollbackFindings`): no close of
 *  the room observer on b, an unchanged stored state vector, every block of the stored tree read
 *  back from b's blocks, every list item's own block ID read back from b's block paths, and no
 *  line of b's log that reports a refusal, a deletion, a repair or a failed room of a document. */
import type { ArtifactBlock, BlockPath } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";

import { DOCUMENT_CLOSE_CODES, type WireClose } from "./doc-wire";
import { CELLS, ROWS } from "./placement";
import { textOf } from "./step-edits";

/** b's answer to `GET /api/v1/artifacts/{id}/blocks`: its blocks, or the refusal it answered. */
export type BlocksRead =
  | { readonly blocks: readonly ArtifactBlock[] }
  | { readonly refused: string };

/** b's path (`GET /api/v1/artifacts/{id}/blocks/{block_id}`) of `block`, the first block of the
 *  stored list item `item`, or the refusal it answered: b's blocks list no list item, so the
 *  item's own block ID reads back only as the node holding that block. */
export type ItemPathRead = { readonly item: string; readonly block: string } & (
  | { readonly path: BlockPath }
  | { readonly refused: string }
);

/** b's log over the rollback: its length in bytes before b started, and each line b wrote since
 *  then that reports a refusal, a deletion, a repair or a failed room (`reportedLines`). */
export interface ServerLogRead {
  readonly offset: number;
  readonly lines: readonly string[];
}

export interface RollbackEvidence {
  /** The stored state as one base64 Yjs update, read before b started and after b's reads. */
  readonly before: string;
  readonly after: string;
  /** The stored tree read before b started. */
  readonly tree: DocumentJSON;
  /** Each close of the room observer on b. */
  readonly closes: readonly WireClose[];
  readonly blocks: BlocksRead;
  readonly paths: readonly ItemPathRead[];
  /** b's live Markdown, whose bytes the blocks' `from` and `to` count, where b answered it. */
  readonly markdown: string | undefined;
  /** Every line b wrote to its log since it started. */
  readonly log: readonly string[];
}

/** The stored state vector, not the update bytes or the stored head: re-encoding an unchanged
 *  state can change update bytes. A change that only deletes need not advance it; the blocks read
 *  and the judgement of the surfaces read what such a change removed. */
export function storedVector(state: string): string {
  const vector = Y.encodeStateVectorFromUpdate(new Uint8Array(Buffer.from(state, "base64")));
  return JSON.stringify([...Y.decodeStateVector(vector)].sort(([a], [b]) => a - b));
}

/** The messages b logs where it refuses a document's socket, update or settlement for the schema
 *  or for its admission, or where another of its readers (the block index, the refs forms index,
 *  the reference excerpts, an approval's carry, an issue's ask states) skips, defers or leaves a
 *  document holding an element b's build cannot read or outside the Proof schema; refuses or
 *  closes a socket, a write or a room's update for a document's delete, removal or retirement;
 *  finds, rebuilds or replaces a document's stored history; or fails a document's room. Each is
 *  the start of the `msg` the server's text log writes for it: from
 *  packages/envoy/internal/dispatch/docs of this tree and of legion-envoy-v42.1.0, the release
 *  `--previous-release` builds for this tree's merge base, socket_admission.go,
 *  schema_admission.go, websocket.go, replica.go, settlement.go and page_update_check.go (schema
 *  and admission), block_index.go, closed_version_blocks.go, refs_forms.go,
 *  reference_excerpts.go, approval_carry.go and ask_lifecycle.go (another reader's skip; the
 *  block index's two lines that cannot read and the reference excerpts' line that cannot read
 *  the document also name a history that cannot load or a version that does not render),
 *  deleted_socket.go, service.go, settlement.go, settlement_version.go and retire.go (deletion),
 *  upload_rebuild.go, decision_step_restore.go, room_catch_up.go, service.go and livewrite.go
 *  (stored history), and service.go's failRoomLocked (a failed room, which its eviction closes
 *  with every socket in it) and websocket.go's logLoadFailure (a room's failed load, which ygo
 *  answers each waiting socket with a 500). */
const REPORTED: readonly (readonly [kind: string, messages: readonly string[]])[] = [
  [
    "a schema or admission refusal",
    [
      "dispatch: refuse a document socket outside Proof schema",
      "dispatch: refuse a document socket holding an element this build cannot read",
      "dispatch: close a document socket whose admission a schema switch overtook",
      "dispatch: closed the document sockets of a schema this process no longer serves",
      "dispatch: close a writable document socket the live server processes no longer admit",
      "dispatch: refuse a document socket: read the live server processes",
      "dispatch: loaded document outside Proof schema",
      "dispatch: loaded document holding an element this build cannot read",
      "dispatch: settle document outside Proof schema",
      "dispatch: settle document holding an element this build cannot read",
      "dispatch: updated document outside Proof schema",
      "dispatch: updated document holds an element this build cannot read",
      "dispatch: refuse a page's document update that inserts what the Proof schema never admits",
      "dispatch: refuse a parked part of a page's document update that inserts what the Proof schema never admits",
      "dispatch: store the refusal of a parked part of a page's document update",
      "dispatch: block index skipped a document holding an element this build cannot read",
      "dispatch: block index cannot read the document",
      "dispatch: block index cannot read back a document version",
      "dispatch: refs forms index skipped a document holding an element this build cannot read",
      "dispatch: reference excerpt reconciliation deferred a document holding an element this build cannot read",
      "dispatch: reference excerpt reconciliation cannot read the document",
      "dispatch: skip carrying an approval over a document version outside the Proof schema",
      "dispatch: leave the ask blocks of a document outside Proof schema",
    ],
  ],
  [
    "a deletion",
    [
      "dispatch: refuse a document socket whose page read the document before a delete",
      "dispatch: refuse a document socket whose room is behind the document's deletes",
      "dispatch: close the editor room of a removed document",
      "dispatch: close the editor room of a deleted document",
      "dispatch: document settlement ended on a room update the store will never hold",
      "dispatch: refuse a write into a retired document",
      "dispatch: settlement stores the updates of a retired document and writes no version of it",
    ],
  ],
  [
    "a repair of the stored history",
    [
      "dispatch: refused a browser's update carrying the history its document's rebuild replaced",
      "dispatch: close a document room whose stored history was replaced",
      "dispatch: closed a document room whose stored history was replaced",
      "dispatch: close a document room its settlement found on a replaced stored history",
      "dispatch: closed a document room its settlement found on a replaced stored history",
      "dispatch: left open a document room its settlement found on a replaced stored history",
      "dispatch: skip shutdown document settlement from a room whose stored history was replaced",
      "dispatch: document settlement wrote nothing into a replaced room",
      "dispatch: closed a document room whose browser's update was stored on a history replaced under it",
      "dispatch: refuse a write on a document room closing on a replaced stored history",
      "dispatch: an upload past the decode cap rebuilt its document's history",
      "dispatch: an edit past the decode cap rebuilt its document's history",
      "dispatch: decisions step rebuilt a document's history past the decode cap",
      "dispatch: a committed write's catch-up found the stored history replaced under its room",
    ],
  ],
  [
    "a failed document room",
    ["dispatch: a document room failed", "dispatch: a document room's load failed"],
  ],
];

/** What `line` of b's log reports (`REPORTED`), or undefined where it reports none of it. */
function reportOf(line: string): string | undefined {
  for (const [kind, messages] of REPORTED) {
    if (messages.some((message) => line.includes(`msg="${message}`))) return kind;
  }
  return undefined;
}

/** Each of `lines` that reports a refusal, a deletion, a repair or a failed room of a document. */
export function reportedLines(lines: readonly string[]): string[] {
  return lines.filter((line) => reportOf(line) !== undefined);
}

/** The types whose children are a text block's inline content even where it holds no text. */
const TEXT_BLOCKS: Readonly<Partial<Record<string, true>>> = {
  code_block: true,
  heading: true,
  paragraph: true,
};

function isTextBlock(node: DocumentJSON): boolean {
  return (
    Object.hasOwn(TEXT_BLOCKS, node.type) ||
    (node.content ?? []).some(({ type }) => type === "text")
  );
}

function blockIdOf(node: DocumentJSON): string | undefined {
  const id = node.attrs?.blockId;
  return typeof id === "string" && id !== "" ? id : undefined;
}

const NAMED_REFERENCES: Readonly<Record<string, string>> = {
  amp: "&",
  gt: ">",
  lt: "<",
  quot: '"',
};

/** `markdown` with each character reference read as the character it stands for. */
function decodedReferences(markdown: string): string {
  return markdown.replace(
    /&(?:#([0-9]{1,7})|#[xX]([0-9a-fA-F]{1,6})|(amp|gt|lt|quot));/gu,
    (reference, decimal?: string, hex?: string, named?: string) => {
      if (named !== undefined) return NAMED_REFERENCES[named] ?? reference;
      const code = decimal === undefined ? Number.parseInt(hex ?? "", 16) : Number(decimal);
      return code <= 0x10ffff ? String.fromCodePoint(code) : reference;
    }
  );
}

/** The letters and digits of `text`, in order: what a block's text and its Markdown share, the
 *  Markdown's markers, marks and escapes holding none. */
function lettersOf(text: string): string {
  return text.replace(/[^\p{L}\p{N}]+/gu, "");
}

/** Whether a cell's opening words as b lists them, the first 40 characters and `…` where it
 *  holds more (`openingWords`, pmdoc), hold the letters and digits of `stored`. */
function opensAs(stored: string, opening: string): boolean {
  const kept = lettersOf(stored);
  const shown = lettersOf(opening);
  return opening.endsWith("…") ? kept.startsWith(shown) : kept === shown;
}

function misread(name: string, shown: string, stored: string): string {
  return `${name} reads ${JSON.stringify(shown)} on b, not ${JSON.stringify(stored)}`;
}

/** Each block of `tree` that b's blocks do not read back. A block b lists by its id must cover
 *  Markdown holding the same letters and digits as its stored text, where it is a text block; a
 *  table's rows and cells b lists in that table's block, each cell with its opening words; and a
 *  task item, which b lists not at all, must hold its box before its first block's Markdown. */
export function blockFindings(
  tree: DocumentJSON,
  read: BlocksRead,
  markdown: string | undefined
): string[] {
  if ("refused" in read) return [`b refused its blocks read: ${read.refused}`];
  if (markdown === undefined) {
    return ["b answered no live Markdown to read its blocks' text against"];
  }
  const bytes = Buffer.from(markdown, "utf8");
  const listed = new Map(read.blocks.map((block) => [block.id, block]));
  const rows = new Set<string>();
  const cells = new Map<string, string>();
  for (const block of read.blocks) {
    for (const row of block.table?.rows ?? []) {
      rows.add(row.id);
      for (const cell of row.cells ?? []) cells.set(cell.id, cell.text);
    }
  }
  const findingOf = (node: DocumentJSON, id: string): string | undefined => {
    const name = `${node.type} ${id}`;
    // b lists a table's rows and cells in its table's block (`table`), not on their own.
    if (Object.hasOwn(ROWS, node.type)) {
      return rows.has(id) ? undefined : `${name} is in no table of b's blocks`;
    }
    if (Object.hasOwn(CELLS, node.type)) {
      const opening = cells.get(id);
      if (opening === undefined) return `${name} is in no table of b's blocks`;
      return opensAs(textOf(node), opening) ? undefined : misread(name, opening, textOf(node));
    }
    if (node.type === "list_item") {
      const box = boxFinding(node, listed, bytes);
      return box === undefined ? undefined : `${name} ${box}`;
    }
    const block = listed.get(id);
    if (block === undefined) return `${name} is not among b's blocks`;
    if (!isTextBlock(node)) return undefined;
    const span = bytes.subarray(block.from, block.to).toString("utf8");
    const same = lettersOf(decodedReferences(span)) === lettersOf(textOf(node));
    return same ? undefined : misread(name, span, textOf(node));
  };
  const findings: string[] = [];
  const visit = (node: DocumentJSON): void => {
    const id = blockIdOf(node);
    const finding = id === undefined ? undefined : findingOf(node, id);
    if (finding !== undefined) findings.push(finding);
    // A cell's paragraph b lists nowhere: the cell's opening words stand for its text.
    if (Object.hasOwn(CELLS, node.type) || isTextBlock(node)) return;
    for (const child of node.content ?? []) visit(child);
  };
  for (const child of tree.content ?? []) visit(child);
  return findings;
}

/** Why the task item `item` does not read back its box from b's Markdown, or undefined where it
 *  does or holds none: the box is written just before the Markdown of the item's first block,
 *  unless that block is an empty paragraph, which leaves the item plain. An item whose first block
 *  b does not list is named for that block. */
function boxFinding(
  item: DocumentJSON,
  listed: ReadonlyMap<string, ArtifactBlock>,
  bytes: Buffer
): string | undefined {
  const checked = item.attrs?.checked;
  const first = item.content?.[0];
  if (typeof checked !== "boolean" || first === undefined) return undefined;
  if (first.type === "paragraph" && (first.content ?? []).length === 0) return undefined;
  const firstId = blockIdOf(first);
  const block = firstId === undefined ? undefined : listed.get(firstId);
  if (block === undefined) return undefined;
  const before = bytes.subarray(0, block.from).toString("utf8");
  const box = /\[( |x)\] $/u.exec(before.slice(before.lastIndexOf("\n") + 1))?.[1];
  if (box === undefined) return `holds no box on b, not checked=${checked}`;
  return (box === "x") === checked
    ? undefined
    : `reads checked=${box === "x"} on b, not checked=${checked}`;
}

/** Each list item of `tree` with a block ID, with the ID of its first block, the block whose path
 *  through b (`ItemPathRead`) reads the item's own ID back, or undefined where that block has none
 *  or the item holds no block. */
export function listItemBlocks(
  tree: DocumentJSON
): { readonly item: string; readonly block: string | undefined }[] {
  const items: { item: string; block: string | undefined }[] = [];
  const visit = (node: DocumentJSON): void => {
    const item = node.type === "list_item" ? blockIdOf(node) : undefined;
    const first = node.content?.[0];
    if (item !== undefined) items.push({ block: first && blockIdOf(first), item });
    if (!isTextBlock(node)) for (const child of node.content ?? []) visit(child);
  };
  visit(tree);
  return items;
}

/** Each list item of `tree` whose own block ID b does not read back: its first block has no block
 *  ID to read a path by, the path of that block was not read or b refused it, or the node that
 *  path puts directly above that block is not a list item with the item's ID. */
export function itemFindings(tree: DocumentJSON, reads: readonly ItemPathRead[]): string[] {
  return listItemBlocks(tree).flatMap(({ block, item }) => {
    const name = `list_item ${item}`;
    if (block === undefined)
      return [`${name}: its first block has no block ID to read b's path by`];
    const read = reads.find((each) => each.item === item && each.block === block);
    if (read === undefined) return [`${name}: the path of its first block ${block} was not read`];
    if ("refused" in read) return [`${name}: b refused its first block's path: ${read.refused}`];
    const above = read.path.path?.at(-2);
    if (above?.type === "list_item" && above.id === item) return [];
    const found = above === undefined ? "nothing" : `${above.type} ${above.id || "with no ID"}`;
    return [`${name} reads as ${found} above its first block ${block} on b`];
  });
}

/** Each violation of rollback's observations: every close of the room observer on b, with its
 *  code and what the code means where it is one of the document's own, a changed stored state
 *  vector, a stored block b's blocks do not read back (`blockFindings`), a list item whose own
 *  block ID b's block paths do not read back (`itemFindings`), and each line of b's log that
 *  reports a refusal, a deletion, a repair or a failed room (`REPORTED`). */
export function rollbackFindings(evidence: RollbackEvidence): string[] {
  const findings: string[] = [];
  for (const close of evidence.closes) {
    const means = close.code === undefined ? undefined : DOCUMENT_CLOSE_CODES[close.code];
    findings.push(
      `${close.page}: closed ${close.code ?? "with no code"}${means === undefined ? "" : ` (${means})`}`
    );
  }
  if (storedVector(evidence.before) !== storedVector(evidence.after)) {
    findings.push("the stored state vector changed across the rollback");
  }
  findings.push(...blockFindings(evidence.tree, evidence.blocks, evidence.markdown));
  findings.push(...itemFindings(evidence.tree, evidence.paths));
  for (const line of evidence.log) {
    const kind = reportOf(line);
    if (kind !== undefined) findings.push(`b's log reports ${kind}: ${line}`);
  }
  return findings;
}
