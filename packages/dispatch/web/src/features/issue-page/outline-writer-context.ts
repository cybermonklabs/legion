import type { MutationKey } from "@tanstack/react-query";
import { createContext, useContext } from "react";

import type { Actor } from "../../api/types";
import type { ReplyTarget } from "../conversation/composer-model";
import type { StatementAnchor } from "../conversation/send-request";
import type { TreeNode } from "./issue-tree";

/**
 * The writer the issue page's outline and the line at its foot share (`OutlineWriter`), the
 * context that holds it and the hook that reads it (`useOutlineWriter`), with the types the
 * writer is made of. `outline-writer.tsx` holds the writer itself (`OutlineWriterProvider`) and
 * the rules it is built by. This module imports nothing of the tree's model but its types, so a
 * part that reads the writer, as the ask card a row draws does (`AskRowCard.tsx`), which
 * Dashboard draws too, carries none of the tree's model in its imports
 * (`web/scripts/today-chunks.ts`, rule 2).
 */

/**
 * Where the reader writes on the issue page (R16): the one line at the foot
 * of the outline, and what it is written to. With nothing set it writes a new comment on the
 * issue, or a question with the Question chip pressed. A row's Reply - its control, or `r` - sets
 * it to reply to that row, and an open question's Answer - its control, or `a` - opens that
 * question's own card on its row to answer it (`answer`, `AskRowCard.tsx`). The line at the
 * foot sends no answer: the card does. Escape and the line's own control end a reply, not an
 * answer, which another aim or a send clears.
 *
 * The state lives above the outline and the line both, because each sets it and both draw it:
 * a row draws the options the reader picked as picked, and the line names what it replies to.
 */
export interface OutlineWriter {
  /** The open question an Answer, an option or a change of answer set, or undefined for none.
   *  The line at the foot answers no ask and draws nothing of it. Its readers are the question's
   *  own row: the options picked are drawn on it (`NodeRow.tsx`'s `NodeOptions`), and where
   *  Answer or Change answer opened it (`AnswerTarget.opened`) the row draws the ask's card over
   *  them, whose own controls send the answer (`AskRowCard.tsx`). */
  readonly answer: AnswerTarget | undefined;
  /** Opens `node`, an open question, for its answer: the writer's answer is set to it with the
   *  card opened (`AnswerTarget.opened`), keeping whatever options the row has picked, and no
   *  caret is put in the box at the foot. */
  readonly answerNode: (node: TreeNode) => void;
  /** Opens the reader's own answer to `node`, an answered question, for change: the writer's
   *  answer is set to it over the answer it records, with that answer's moment and words
   *  (`AnswerTarget.replacing`, `opened`, and `answer`), which the card saves the change
   *  against. */
  readonly changeAnswer: (node: TreeNode) => void;
  /** Sets the line back to a new comment on the issue. */
  readonly clear: () => void;
  /** Asks the page to take the reader to what a write from the line just landed (`Landing`),
   *  once its read has drawn it: the outline, or the panel's history where the write answered a
   *  turn of a thread the history holds (`HeldLanding.in`), with Details opened for it on a
   *  phone where it is shut (`HeldLanding.opensDetails`). */
  readonly land: (landing: Landing) => void;
  /** Says the part of the page that takes the landing has taken the reader there, or given the
   *  landing up, which ends the ask. */
  readonly landed: () => void;
  /** Where the page is asked to take the reader after a write, and which part of it takes them
   *  there; undefined once it has. */
  readonly landing: HeldLanding | undefined;
  /** Puts the caret in the line, once it is drawn. */
  readonly focus: () => void;
  /** The issue the writer writes on, which is the page's: a row reads the issue's asks by it
   *  to draw a question's card (`AskRowCard.tsx`). */
  readonly issueKey: string;
  /** What the line writes with no reply set: a comment, or a question. */
  readonly kind: WriterKind;
  /** Picks `label` of `node`'s options, or lets it go, in the writer's answer to `node`. */
  readonly pick: (node: TreeNode, label: string) => void;
  // A reply the line sent that Dispatch refused holds the line on it until the reader ends the
  // reply in the line (`clear`), the reader's own move, which takes the refusal off it: the rule
  // `statement` states for a refused send's target, its reply or its statement.
  /** The entry the line replies to; null while it replies to none. */
  readonly reply: ReplyTarget | null;
  /** A held send restored this reply without a new aim by the reader, so mounting takes no focus. */
  readonly replyKept: boolean;
  /** Sets the line to reply to `node` and puts the caret in it. An open question's Reply is a
   *  question back, which hands the turn to whoever asked it; an answered or resolved one's is a
   *  word under it that carries no turn, so a reader can answer the thread they are reading. */
  readonly replyTo: (item: ReplyItem | StatementItem) => void;
  /** The name the line's writes are held under (`held-sends.ts`), so a send that is out, or was
   *  refused, comes back with its draft and its reply whatever unmounts the line. */
  readonly sendKey: MutationKey;
  readonly setKind: (kind: WriterKind) => void;
  readonly setReply: (reply: ReplyTarget | null) => void;
  /** The statement the line comments on (`StatementTarget`), where a Reply on a statement's row,
   *  its control or `r`, aimed it at one (`replyTo`); or, where the line mounted over a send held
   *  under its name that was aimed at one (`SentRequest.statement`) - after the reader left the
   *  issue and came back, or a reload - that send's document, words and row, which are all a held
   *  send keeps of it, so a send from the line lands on that row either way; undefined otherwise.
   *  It never stands beside a reply, an answer or an edit: setting it ends them, and setting any
   *  of them, or `clear`, ends it. One rule holds the line on what a refused send was aimed at: a
   *  send of the line's own that Dispatch refused, held under its name, holds the line on its
   *  target - its reply or its statement - and every other aim puts the line back there instead
   *  (`keptOnReply`, `keptOnStatement`), until the reader ends that target in the line - the
   *  target line's control or Escape, which reach `clear`. That is the reader's own move of the
   *  line's address, which the line's composer carries the refusal with to the issue
   *  (`HeldSends.carry`), its words kept, unless the issue keeps a draft of the reader's own,
   *  which no move writes over: the refusal then stays with its target, which still holds the
   *  line. Once it is carried every aim takes effect again, and a line that mounts again over
   *  that send writes on the issue. */
  readonly statement: StatementTarget | undefined;
  // A send of the line's own that Dispatch refused holds the line on its target through the
  // issue's own Reply too, as through every other aim (`statement`): only `clear`, which the
  // target line's control and Escape reach, lets it go.
  /** Sets the line back to a new comment on the issue and puts the caret in it: the issue's own
   *  Reply, whose reply is a comment on the issue. */
  readonly writeOnIssue: () => void;
  /** Sets the line to edit the reader's own comment `id`, its words `body`, which Save writes
   *  back: the old thread card's Edit, which the comment's facts in the panel now carry. */
  readonly edit: (id: string, body: string) => void;
  /** The comment the line is editing, if it is. */
  readonly editing: { readonly body: string; readonly id: string } | undefined;
}

/** The kinds the line writes in today's model: a comment, and a question, which is an ask. A
 *  statement and a decision written from the line need writes that today's model does not
 *  have, and the line draws no chip that writes nothing. */
export type WriterKind = "ask" | "comment";

/**
 * Where the page takes the reader once a write from the line has landed (R16): the row of what
 * they wrote, its branch unfolded, inside the viewport and focused, so their own new words are
 * never behind a fold and the focus never falls to the page with nothing on it, which would send
 * the next `j` back to the first row - as the prototype's send jumps to the node it made.
 */
export interface Landing {
  readonly mayFocus?: () => boolean;
  /** `newest`: the reader's newest node under `under` - the reply, the comment or the question
   *  they just wrote; `self`: `under`'s own row - the statement a comment on its text was
   *  written on, which draws no row for it, and the comment they edited. */
  readonly to: "newest" | "self";
  /** What the write was made under: the item the line replied to, the statement it commented
   *  on, or the comment it edited; undefined for a write on the issue itself. */
  readonly under:
    | { readonly id: string; readonly kind: "ask" | "comment" | "message" | "statement" }
    | undefined;
}

/**
 * A landing as the writer holds it (`OutlineWriter.landing`): what the line asked for, and which
 * part of the page takes the reader there. `history` where the panel's history draws what the
 * landing goes to (`agents-only.ts`), of which the outline draws no row: the reader's new turn
 * under `under`, in a thread the history holds whoever writes in it (`historyHoldsReply`), or,
 * for a `self` landing, `under` itself, a turn of a thread the history holds. The history takes
 * the reader to that new turn, or back to that turn (`history-landing.ts`), in Details, which the
 * writer opens for it on a phone where it is shut (`opensDetails`). `outline` for every
 * other landing, which the outline takes (`IssueTree.tsx`): among them a reply that takes its
 * thread out of the history, which the outline draws whole, the reply under the turn it answers,
 * once the read that brings the reply answers. It is told once, as the line asks (`land`), by the
 * one rule of which turns the history draws, from the reads the outline and the history draw the
 * conversation from with the reader's new turn among them, so no landing is taken by both of
 * them and none is left by both.
 */
export interface HeldLanding extends Landing {
  readonly in: "history" | "outline";
  /** Whether the reader's new turn takes `under` out of the history: a `newest` landing whose
   *  reads put `under` in the history, which the reply takes out of it (`historyHoldsReply`), as a
   *  person's reply to an agents' comment thread tied to no text does. The outline draws no row
   *  of `under` until the read that brings the reply answers, so it waits for that row; it ends
   *  at once every other landing under a node it draws no row of, such as one a filter's view
   *  holds no row of (`IssueTree.tsx`). */
  readonly leavesHistory: boolean;
  /** Whether the writer opened Details for it (decision 581): a landing in the history asked for
   *  on a phone while Details, a sheet over the page there, was shut, as a turn's Reply shuts it
   *  so that the line at the foot can take the focus (`history-entries.tsx`). The history is then
   *  drawn from the commit that holds the landing, down to the thread the landing answers however
   *  far under its first entries that stands, and takes it as one asked for while it is drawn, not
   *  as one it finds held as it mounts (`history-landing.ts`'s `useHistoryLanding`). */
  readonly opensDetails: boolean;
}

/** The answer the writer holds (`OutlineWriter.answer`, which says what reads it). */
export interface AnswerTarget {
  /** The ask's own id, which the answer is written to. */
  readonly askId: string;
  /** Whether the ask takes more than one of its options. */
  readonly multiple: boolean;
  /** The question's row in the outline. */
  readonly nodeId: string;
  /** Whether the row draws the ask's card opened on this answer, which is what sends it
   *  (`AskRowCard.tsx`): Answer and Change answer open it, and a press on one of the row's own
   *  options marks the pick and opens none. */
  readonly opened: boolean;
  /** The reader's own answer this one replaces, where it changes an answer rather than giving
   *  the first: its moment (`expected_answer_at`) and its words. */
  readonly replacing?: { readonly at: string; readonly text: string };
  /** The options picked, by their labels, in the order they were picked. */
  readonly selected: readonly string[];
}

/** One item of the conversation the line can reply to: a row of the outline that takes a reply,
 *  or a turn of a thread the panel's history draws. */
export interface ReplyItem {
  readonly author: Actor;
  readonly id: string;
  readonly kind: "ask" | "comment" | "message";
  /** Its words, which the line quotes. */
  readonly text: string;
}

/** A statement of the issue's spec the line can comment on: a `requirement` block of the spec
 *  (`isStatement`), and never one of another document. It is no entry of the conversation, so
 *  what the line writes to it is a comment on the issue anchored to the statement, never a
 *  reply, and its row takes no thread read mark, since `conversationItem` answers none for it. */
export interface StatementItem extends Pick<TreeNode, "author" | "text" | "tree"> {
  /** The document the statement is a block of, by the slug its node id names it by, which the
   *  server's `AnchorInput.artifact` takes as it takes an artifact's id. */
  readonly artifact: string;
  /** The statement's node id, `<slug>#b-<block id>` (`tree-drafts.ts`'s `blockNodeId`): its row,
   *  which a landing names (`Landing.under`, of kind `statement`) and `IssueTree.tsx`'s
   *  `landingParent` finds by node id. A comment anchored to the statement is not drawn under its
   *  row but as a row under the issue, at the outline's end; no margin beside it draws it yet. */
  readonly id: string;
  readonly kind: "statement";
}

/**
 * The statement the line comments on (`OutlineWriter.statement`): the anchor its comment carries,
 * a `StatementAnchor` - the document and the statement's whole words, with no occurrence, so
 * words the document holds twice are refused by the server (`ErrTargetAmbiguous`) rather than
 * anchored to the wrong block, and the statement's row, which a send from the line lands on -
 * and the author of the row a Reply aimed the line from, where that row carries one. The box
 * hands its composer (`MentionComposer`'s `outline.anchor`) the anchor alone, so a held send
 * stores those three fields and never the statement's author, and a line that mounts again over
 * the send takes the statement up with no author and still lands on its row.
 */
export interface StatementTarget extends StatementAnchor {
  /** The author the statement's row names (`TreeNode.author`), which the target line names.
   *  Absent where the row carries none, and where the line took the statement up from a held
   *  send, whose target line names no author. */
  readonly author?: Actor;
  /** The statement's whole words as the server matches a quote against them: `wordsOf` its
   *  reading (`refs/tree-fragment.ts`), else its stored text where its read sent no reading. */
  readonly quote: string;
}

/** The context that holds the writer, which `OutlineWriterProvider` gives. */
export const OutlineWriterContext = createContext<OutlineWriter | undefined>(undefined);

/** The writer the page's outline and its line share; undefined outside an issue page's body. */
export function useOutlineWriter(): OutlineWriter | undefined {
  return useContext(OutlineWriterContext);
}
