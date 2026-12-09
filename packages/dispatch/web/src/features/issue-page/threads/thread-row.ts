/** The list row's values (dispatch://INFRA-6935, content ROW-1 to ROW-10 and U5).
 * Names come from the host's `useAgentText`; identities never come from a name. */
import type { Actor, Artifact } from "../../../api/types";
import { isDaemon } from "../../dashboard/useWaitingItems";
import { ASK_KIND_GLYPHS, askKind } from "../../inbox/ask-decision";
import { askUrgency, URGENCY_LABELS } from "../../inbox/ask-urgency";
import { ASK_RESOLUTION_WORDS } from "../../refs/actor";
import { partyOfAddress } from "../../refs/party-mention";
import { THREADS_WORDS } from "../page-words";
import type { ThreadRecord } from "./thread-records";

export interface RowNames {
  readonly author: (actor: Actor) => string;
  readonly project: string;
  /** The target's actor, resolved by `recipientActor` from the already-held registry and the
   *  record's own authors. Without it the row resolves the target from its authors alone
   *  (`targetActor`); a vacant role has none and keeps its existing role-token fallback. */
  readonly recipient?: Actor;
  /** Unknown while the login read is out or failed. */
  readonly reader?: string;
}

export interface RowText {
  readonly kind: string;
  readonly agent: string | undefined;
  /** Each author's name, in the order of their first write. */
  readonly people: readonly string[];
  /** The same authors, deduplicated by kind and id, not by their names. */
  readonly actors: readonly Actor[];
  readonly activity: string;
  readonly state: string | undefined;
  readonly waiting: boolean;
  readonly urgency: string | undefined;
  readonly glyph: string;
  readonly replies: number;
}

/** The daemon keeps its established name, including on records begun by a quoting reply. */
export function nameOf(actor: Actor, names: RowNames): string {
  return isDaemon(actor, names.project)
    ? `${THREADS_WORDS.daemon} · ${names.project}`
    : names.author(actor);
}

/** The actor a message's `target` names (content U1, MSG-1): `listed`, the session the registry
 *  lists at that address, its live session or role holder; else the session an explicit
 *  `session:` address names. Either is the record's own author from `authors`, by reference,
 *  where that session wrote in the thread, so a session the registry no longer lists keeps the
 *  title stamped on its write. A role no listed session holds names no actor: a session that once
 *  held it is not its holder. It reads only what the caller already holds. */
export function targetActor(
  target: string,
  authors: readonly Actor[],
  listed?: string
): Actor | undefined {
  const party = partyOfAddress(target);
  const session = listed ?? (party?.kind === "agent-session" ? party.session : undefined);
  if (session === undefined) return undefined;
  return (
    authors.find((actor) => actor.kind === "session" && actor.id === session) ?? {
      id: session,
      kind: "session",
    }
  );
}

function targetName(target: string, record: ThreadRecord, names: RowNames): string {
  const actor = names.recipient ?? targetActor(target, record.authors);
  if (actor !== undefined) return nameOf(actor, names);
  const party = partyOfAddress(target);
  return party?.kind === "role" ? party.role : nameOf({ id: target, kind: "session" }, names);
}

/** The row reads state from the page's own record; it makes no block read (S8). */
export function threadRow(record: ThreadRecord, names: RowNames): RowText {
  const words = THREADS_WORDS;
  const agent =
    record.kind === "message" && record.root.target !== null
      ? targetName(record.root.target, record, names)
      : undefined;
  const waiting =
    record.kind === "ask" &&
    record.root.state === "open" &&
    names.reader !== undefined &&
    record.waitsOn === names.reader;
  let kind: string;
  let glyph: string;
  let state: string | undefined;
  let urgency: string | undefined;
  switch (record.kind) {
    case "ask": {
      const type = askKind(record.root);
      kind = words.kind_filters[type];
      glyph = ASK_KIND_GLYPHS[type];
      if (record.root.state === "open") {
        state = waiting ? words.row_states.waiting : words.row_states.open;
        urgency = URGENCY_LABELS[askUrgency(record.root.urgency)];
      } else if (record.root.state === "resolved") {
        const resolution = record.root.resolution?.kind;
        state =
          resolution === "declined" || resolution === "retracted" || resolution === "withdrawn"
            ? ASK_RESOLUTION_WORDS[resolution]
            : ASK_RESOLUTION_WORDS.resolved;
      } else if (type === "approval") {
        state = record.root.answer?.selected?.includes("Request changes")
          ? words.row_states.changes
          : words.row_states.approved;
      } else {
        state = words.row_states.answered;
      }
      break;
    }
    case "comment":
      kind = record.onText ? words.kinds.text : words.kinds.comment;
      glyph = record.onText ? "”" : "↩";
      if (record.root.anchor?.block_deleted === true) state = words.row_states.deleted;
      else if (record.root.resolved) state = ASK_RESOLUTION_WORDS.resolved;
      break;
    case "message": {
      const note =
        agent === undefined &&
        record.root.author.kind === "session" &&
        record.root.in_reply_to === null;
      kind =
        agent === undefined
          ? note
            ? words.kind_filters.note
            : words.kinds.message
          : `${words.kinds.message_to} ${agent}`;
      glyph = note ? "⁕" : "↗";
      break;
    }
  }
  // Every author of the record, by kind and id in the order of first write: from a page row in
  // its rows' form, every author of the thread, which the row holds the newest replies of alone
  // (dispatch://INFRA-6935, S9).
  const actors = record.authors;
  return {
    activity: record.lastActivity,
    actors,
    agent,
    glyph,
    kind,
    people: actors.map((actor) => nameOf(actor, names)),
    replies: record.replies.length + record.earlier,
    state,
    urgency,
    waiting,
  };
}

/** The already-read issue names the document. A block ask also carries its document's slug. */
export function rowDocument(
  record: ThreadRecord,
  artifacts: readonly Pick<Artifact, "id" | "name">[]
): string | undefined {
  const block = record.kind === "ask" ? record.root.block_artifact : undefined;
  const id = block?.id ?? (record.kind === "message" ? undefined : record.root.anchor?.artifact_id);
  if (id === undefined) return undefined;
  return artifacts.find((artifact) => artifact.id === id)?.name ?? block?.slug;
}

/** Cut a prefix at a whole word. Only a 16+ character word can be cut inside (U5).
 * Nonbreaking spaces join a reference's mark, key and separator into one uncut token. */
export function cutRowWords(text: string, fits: (candidate: string) => boolean): string {
  if (fits(text)) return text;
  let low = 0;
  let high = text.length;
  while (low < high) {
    const middle = Math.ceil((low + high) / 2);
    if (fits(`${text.slice(0, middle).trimEnd()}…`)) low = middle;
    else high = middle - 1;
  }
  const before = text.slice(0, low);
  const space = before.lastIndexOf(" ");
  const after = text.indexOf(" ", low);
  const word = text.slice(space + 1, after < 0 ? undefined : after);
  const boundary = low === text.length || text[low] === " ";
  const inside = word.length >= 16 && !word.includes("\u00a0");
  let end = boundary || inside ? low : Math.max(0, space);
  // A code point is never cut between its surrogate halves.
  if (end > 0 && /[\uD800-\uDBFF]/u.test(text[end - 1] ?? "")) end -= 1;
  let prefix = text.slice(0, end).trimEnd();
  // A stop already ends a phrase. Do not append a second stop to that word (ROW-6).
  while (/[.,;:]["'”’)\]]*$/u.test(prefix)) {
    prefix = prefix.slice(0, Math.max(0, prefix.lastIndexOf(" "))).trimEnd();
  }
  return `${prefix}…`;
}

/** Fit the first line to two physical lines, without a CSS line clamp or a character limit.
 *  `widthOf` is also told where in `text` the words it measures start, so a caller can count
 *  what it draws at an offset that is no character of the text, as a reference's mark. */
export function cutRowLine(
  text: string,
  room: number,
  widthOf: (words: string, at: number) => number
): string {
  if (room <= 0) return text;
  return cutRowWords(text, (candidate) => {
    // A candidate is `text` or a prefix of it with an ellipsis, and its words joined by single
    // spaces stand where they stand in `text`, so each word's offset is the one before it plus
    // its length and the space.
    let line = "";
    let lineAt = 0;
    let lines = 1;
    let next = 0;
    for (const word of candidate.split(" ")) {
      const wordAt = next;
      next += word.length + 1;
      const joined = line === "" ? word : `${line} ${word}`;
      const joinedAt = line === "" ? wordAt : lineAt;
      if (widthOf(joined, joinedAt) <= room) {
        line = joined;
        lineAt = joinedAt;
        continue;
      }
      if (word.replace(/…$/u, "").length < 16 || word.includes("\u00a0")) {
        lines += 1;
        line = word;
        lineAt = wordAt;
        if (widthOf(word, wordAt) > room) return false;
      } else {
        // Long tokens have the same inner break opportunities as their rendered spans.
        let remaining = word;
        let remainingAt = wordAt;
        let prefix = line === "" ? "" : `${line} `;
        let prefixAt = line === "" ? wordAt : lineAt;
        while (widthOf(`${prefix}${remaining}`, prefixAt) > room) {
          let low = 0;
          let high = remaining.length;
          while (low < high) {
            const middle = Math.ceil((low + high) / 2);
            if (widthOf(`${prefix}${remaining.slice(0, middle)}`, prefixAt) <= room) low = middle;
            else high = middle - 1;
          }
          remaining = remaining.slice(low);
          remainingAt += low;
          prefix = "";
          prefixAt = remainingAt;
          lines += 1;
          if (lines > 2) return false;
        }
        line = `${prefix}${remaining}`;
        lineAt = prefixAt;
      }
      if (lines > 2) return false;
    }
    return true;
  });
}

/** Fit the meta line: the document gives way first, then the author's name, never its first word. */
export function rowMeta(
  name: string,
  document: string | undefined,
  room: number,
  widthOf: (text: string) => number
): { name: string; document: string | undefined } {
  if (room <= 0) return { document, name };
  const where = (value: string) => `${THREADS_WORDS.row_in} ${value}`;
  let shownName = name;
  let shownDocument = document;
  if (document !== undefined && widthOf(name) + widthOf(where(document)) > room) {
    const short = document.length < 16 || document.includes(" ");
    if (!short) {
      shownDocument = cutRowWords(
        document,
        (value) => widthOf(name) + widthOf(where(value)) <= room
      );
    }
    const first = name.split(" ")[0] ?? name;
    const minimum = short ? document : shownDocument;
    shownName = cutRowWords(
      name,
      (value) => widthOf(value) + widthOf(where(minimum ?? "")) <= room
    );
    if (shownName === "…" || widthOf(shownName) < widthOf(first)) {
      shownName = name === first ? first : `${first}…`;
    }
    if (widthOf(shownName) + widthOf(where(shownDocument ?? "")) > room) shownDocument = "…";
  } else if (document === undefined) {
    shownName = cutRowWords(name, (value) => widthOf(value) <= room);
    if (shownName === "…") shownName = `${name.split(" ")[0] ?? name}…`;
  }
  return { document: shownDocument, name: shownName };
}
