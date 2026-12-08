import { type MutationKey, notifyManager, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { issueAsksQuery } from "../../api/queries";
import type {
  Actor,
  Comment,
  CommentRead,
  IssueDetails,
  MessageDelivery,
  MessageRead,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { ReplyTarget } from "../conversation/composer-model";
import { deliveryMode } from "../conversation/delivery";
import { redirectedReplyTarget, useHeldReplyTo, useHeldSends } from "../conversation/held-sends";
import {
  type SentRequest,
  type StatementAnchor,
  sameStatement,
} from "../conversation/send-request";
import { type AgentText, useAgentText } from "../refs/AgentName";
import { isViewer } from "../refs/actor";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import { EVENT_FRESH } from "../refs/reference-target";
import { parseNodeReference } from "../refs/routes";
import { wordsOf } from "../refs/tree-fragment";
import { PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { historyHoldsReply, historyIds, issueAsks } from "./agents-only";
import { FOOT_BOX } from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { isStatement } from "./issue-tree";
import { useMarginDrawer } from "./margin-slot";
import { issueCommentsQuery, issueMessagesOutlineQuery, issueMessagesQuery } from "./useIssueTree";
import { readsWhole, type ViewQueries } from "./view-reads";

/**
 * Where the reader writes on the issue page (R16): the one line at the foot
 * of the outline, and what it is written to. With nothing set it writes a new comment on the
 * issue, or a question with the Question chip pressed. A row's Reply - its control, or `r` - sets
 * it to reply to that row, and an open question's Answer - its control, one of its options, or
 * `a` - sets the writer's answer to that question (`answer`), which the line does not send.
 * Escape and the line's own control end a reply, not an answer, which another aim or a send clears.
 *
 * The state lives above the outline and the line both, because each sets it and both draw it:
 * a row draws the options the reader picked as picked, and the line names what it replies to.
 */
export interface OutlineWriter {
  /** The open question an Answer, an option or a change of answer set, or undefined for none.
   *  No control of the page sends it: the line at the foot answers no ask and draws nothing of
   *  it, and the page draws no ask's own body yet. Its one reader draws the options picked on
   *  the question's row (`NodeRow.tsx`'s `NodeOptions`), until the outline's ask rows move onto
   *  the ask's body. */
  readonly answer: AnswerTarget | undefined;
  /** Sets the answer the writer holds to `node`, an open question (`answer`), and puts no caret
   *  in the box. */
  readonly answerNode: (node: TreeNode) => void;
  /** Sets the answer the writer holds to a change of the reader's own answer to `node`, an
   *  answered question, over the answer it records (`AnswerTarget.replacing`, and `answer`). */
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
  /** What the line writes with no reply set: a comment, or a question. */
  readonly kind: WriterKind;
  /** Picks `label` of `node`'s options, or lets it go, in the writer's answer to `node`. */
  readonly pick: (node: TreeNode, label: string) => void;
  // A reply the line sent that Dispatch refused holds the line on it until the reader ends the
  // reply in the line (`clear`), the reader's own move, which takes the refusal off it: the rule
  // `statement` states for a refused send's target, its reply or its statement.
  /** The entry the line replies to; null while it replies to none. */
  readonly reply: ReplyTarget | null;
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

/** How long a write's landing waits for the read that draws it, in milliseconds: the line's send
 *  has landed and its read is a request away, so a read that has not drawn the write by then is
 *  not going to. The outline then takes the reader to their newest node where it looked
 *  (`IssueTree.tsx`), and the history gives the landing up (`history-landing.ts`). */
export const LANDING_WAIT_MS = 10_000;

/** What a `newest` landing found under what its write was made under as it first looked
 *  (`newOwnNode`): each node there, by its id, and the landing it looked for, so that the next
 *  landing looks afresh. The outline and the history each hold one. */
export interface LandingSight {
  readonly before: ReadonlySet<string>;
  readonly landing: Landing;
}

/**
 * The one rule by which the outline and the history find the reader's new node for a `newest`
 * landing (`IssueTree.tsx`, `history-landing.ts`), among `candidates`: the nodes drawn now under
 * what the write was made under, in their order - a row's children, a thread's turns. The send
 * has landed when the line asks, but the read that draws the write is still out, so at the first
 * look for `landing` - `sight` is of another landing, or none - the answer is the sight to hold:
 * every candidate, whoever wrote it, so that a reader whose login is read only after that look
 * takes none of their earlier nodes there for the new one. At each look after it the answer is
 * the first candidate the reader wrote (`readerWrote`) that the sight does not hold, or none until
 * a read draws one; a new node another author wrote is never it.
 */
export function newOwnNode<T extends { readonly author?: Actor | undefined; readonly id: string }>(
  landing: Landing,
  sight: LandingSight | undefined,
  candidates: readonly T[],
  reader: string | undefined
): { readonly sight: LandingSight } | { readonly made: T | undefined } {
  if (sight?.landing !== landing) {
    return { sight: { before: new Set(candidates.map((candidate) => candidate.id)), landing } };
  }
  return {
    made: candidates.find(
      (candidate) => !sight.before.has(candidate.id) && readerWrote(candidate, reader)
    ),
  };
}

/** Whether the reader wrote `node`: a person signed in as `reader`, in any casing, as the
 *  server matches a login (`isViewer`), whether they wrote it themselves or a session acting
 *  for them did - a write from the line at the foot is theirs either way. */
export function readerWrote(
  node: { readonly author?: Actor | undefined },
  reader: string | undefined
): boolean {
  return node.author !== undefined && isViewer(node.author, reader);
}

/** The answer the writer holds (`OutlineWriter.answer`, which says what reads it). */
export interface AnswerTarget {
  /** The ask's own id, which the answer is written to. */
  readonly askId: string;
  /** Whether the ask takes more than one of its options. */
  readonly multiple: boolean;
  /** The question's row in the outline. */
  readonly nodeId: string;
  /** The reader's own answer this one replaces, where it changes an answer rather than giving
   *  the first: its moment (`expected_answer_at`) and its words. */
  readonly replacing?: { readonly at: string; readonly text: string };
  /** The options picked, by their labels, in the order they were picked. */
  readonly selected: readonly string[];
}

/** One item of the conversation a row of the outline is, by its own id: an ask, a comment or a
 *  message. Undefined for every other row, which takes no reply in today's model. */
export function conversationItem(
  node: Pick<TreeNode, "reference" | "type">
): { readonly id: string; readonly kind: "ask" | "comment" | "message" } | undefined {
  if (node.type !== "ask" && node.type !== "comment" && node.type !== "message") return undefined;
  const route = node.reference === undefined ? undefined : parseNodeReference(node.reference);
  if (route === undefined || !("id" in route)) return undefined;
  return route.kind === "ask" || route.kind === "comment" || route.kind === "message"
    ? { id: route.id, kind: route.kind }
    : undefined;
}

/** Whether `node` carries an Answer, which sets the writer's answer to it: an open question. */
export function takesAnswer(node: Pick<TreeNode, "reference" | "state" | "type">): boolean {
  return node.type === "ask" && node.state === "open" && conversationItem(node) !== undefined;
}

const OutlineWriterContext = createContext<OutlineWriter | undefined>(undefined);

/** The writer the page's outline and its line share; undefined outside an issue page's body. */
export function useOutlineWriter(): OutlineWriter | undefined {
  return useContext(OutlineWriterContext);
}

/** How many frames the caret waits for the line to be drawn: under a filter the line is drawn
 *  only once there is something to write, which is the commit after the target is set. */
const DRAWING_FRAMES = 10;

/** The line's field, wherever the page draws it (`IssueComposer.tsx`). */
const COMPOSER_FIELD = `${FOOT_BOX} textarea`;

/** The reads a writer observes beside its view's tree (`OutlineWriterProvider`'s `view`): the
 *  asks, the comments and the messages as that view reads them (`view-reads.ts`). */
export type WriterView = Pick<ViewQueries, "asks" | "comments" | "messages">;

/** What `useHeldPosts` sends, of the two lists it reads: none unless its caller says so. */
const NOTHING_SENT = { comments: false, outline: false } as const;

/**
 * The posts a reply can answer, as the page holds them (dispatch://INFRA-6679): the issue's whole
 * comments, and the message threads in the two lists that hold them - those the outline draws
 * (`messages?outline=true`), which Conversation reads, and the whole list, which no view reads
 * and Details' opening reads for its history (`IssueHistory.tsx`), whose turns a Reply in the
 * history answers. The page offers a Reply only on a post its view or an earlier act has read, so
 * each is the held post and costs no request: every list is observed under the key it is read
 * by, kept fresh as its reader keeps it (`EVENT_FRESH`), and sent only where `sent` says the
 * caller's view reads it, the whole messages list never. A thread is read off the outline's
 * list where it holds it, the one Conversation keeps fresh, and else off the whole list, which
 * holds the threads the outline leaves out, the daemon's among them. Addressed comments and
 * message threads are also taken from their detail keys, cache-only and only for this issue,
 * so every reply keeps its recipients, root target and delivery mode (`replyTargetOf`).
 */
export function useHeldPosts(
  issueKey: string,
  sent: { readonly comments: boolean; readonly outline: boolean } = NOTHING_SENT
): {
  readonly comments: readonly Comment[] | undefined;
  readonly messages: readonly MessageRead[] | undefined;
} {
  const client = useQueryClient();
  // An addressed comment and an addressed message's thread are read under their own keys
  // (`useIssueTree`'s items: `commentQuery`, `messageThreadQuery`), not the lists below. Those
  // answers are watched without an observer, so nothing here sends or changes their reads, as
  // Pins watches the history's pages (`IssuePins.tsx`). The cache is looked through again only
  // after one of those keys changed, not at every render of the box.
  const details = useMemo(() => {
    let held: readonly {
      readonly answer: CommentRead | MessageRead;
      readonly updatedAt: number;
    }[] = [];
    let changedSince = true;
    const relevant = (key: readonly unknown[]) =>
      (key[0] === "comment" && key.length === 2) ||
      (key[0] === "issue-message" &&
        key[1] === issueKey &&
        key[2] === "thread" &&
        key.length === 4);
    return {
      snapshot: () => {
        if (!changedSince) return held;
        changedSince = false;
        const next = client
          .getQueryCache()
          .findAll({
            predicate: (query) => relevant(query.queryKey) && query.state.data !== undefined,
          })
          .map((query) => ({
            answer: query.state.data as CommentRead | MessageRead,
            updatedAt: query.state.dataUpdatedAt,
          }));
        if (
          held.length !== next.length ||
          next.some(
            (read, at) => read.answer !== held[at]?.answer || read.updatedAt !== held[at]?.updatedAt
          )
        )
          held = next;
        return held;
      },
      subscribe: (onChange: () => void) => {
        // A key may have changed between the render and this subscription.
        changedSince = true;
        const changed = notifyManager.batchCalls(onChange);
        return client.getQueryCache().subscribe((event) => {
          if (
            relevant(event.query.queryKey) &&
            (event.type === "added" || event.type === "updated" || event.type === "removed")
          ) {
            changedSince = true;
            changed();
          }
        });
      },
    };
  }, [client, issueKey]);
  const held = useSyncExternalStore(details.subscribe, details.snapshot);
  const commentsRead = useQuery({
    ...issueCommentsQuery(issueKey),
    ...EVENT_FRESH,
    enabled: sent.comments,
  });
  const outlineRead = useQuery({
    ...issueMessagesOutlineQuery(issueKey),
    ...EVENT_FRESH,
    enabled: sent.outline,
  });
  const wholeRead = useQuery({ ...issueMessagesQuery(issueKey), ...EVENT_FRESH, enabled: false });
  const listedComments = commentsRead.data;
  const outline = outlineRead.data;
  const whole = wholeRead.data;
  const comments = useMemo(() => {
    if (held.length === 0) return listedComments;
    const byId = new Map(
      (listedComments ?? []).map((comment) => [
        comment.id,
        { comment, updatedAt: commentsRead.dataUpdatedAt },
      ])
    );
    let added = false;
    for (const { answer, updatedAt } of held) {
      if (!("comment" in answer)) continue;
      for (const comment of [answer.comment, ...(answer.replies ?? [])]) {
        if (comment.issue_key !== issueKey || (byId.get(comment.id)?.updatedAt ?? -1) > updatedAt)
          continue;
        byId.set(comment.id, { comment, updatedAt });
        added = true;
      }
    }
    return added ? [...byId.values()].map(({ comment }) => comment) : listedComments;
  }, [commentsRead.dataUpdatedAt, held, issueKey, listedComments]);
  const messages = useMemo(() => {
    const drawn = new Set((outline ?? []).map((thread) => thread.message.id));
    const listed =
      whole === undefined || outline === undefined
        ? (outline ?? whole)
        : [...outline, ...whole.filter((thread) => !drawn.has(thread.message.id))];
    if (held.length === 0) return listed;
    const byId = new Map(
      (listed ?? []).map((thread) => [
        thread.message.id,
        {
          thread,
          updatedAt: drawn.has(thread.message.id)
            ? outlineRead.dataUpdatedAt
            : wholeRead.dataUpdatedAt,
        },
      ])
    );
    let added = false;
    for (const { answer, updatedAt } of held) {
      if (
        !("message" in answer) ||
        answer.message.issue_key !== issueKey ||
        (byId.get(answer.message.id)?.updatedAt ?? -1) > updatedAt
      )
        continue;
      byId.set(answer.message.id, { thread: answer, updatedAt });
      added = true;
    }
    return added ? [...byId.values()].map(({ thread }) => thread) : listed;
  }, [held, issueKey, outline, outlineRead.dataUpdatedAt, whole, wholeRead.dataUpdatedAt]);
  return { comments, messages };
}

/** Holds the writer for one issue's body. */
export function OutlineWriterProvider({
  children,
  issueKey,
  openAsks,
  view,
}: {
  children: ReactNode;
  issueKey: string;
  /** The asks the issue read holds open (`IssueDetails.open_asks`), which `land` reads beside
   *  the asks read, as the outline and the history do (`issueAsks`). */
  openAsks: IssueDetails["open_asks"];
  /** The reads of the view the address opens (`view-reads.ts`), which say which of the asks,
   *  the comments and the messages the writer sends: those its view reads whole, and none
   *  other. */
  view: WriterView;
}): ReactNode {
  const sendKey = useMemo<MutationKey>(() => ["issue-composer", issueKey], [issueKey]);
  const store = useHeldSends();
  const [reply, setReply] = useHeldReplyTo(sendKey);
  const [kind, setKind] = useState<WriterKind>(() =>
    store.get(sendKey)?.request.kind === "ask" ? "ask" : "comment"
  );
  const [answer, setAnswer] = useState<AnswerTarget | undefined>(undefined);
  const [landing, setLanding] = useState<HeldLanding | undefined>(undefined);
  const landed = useCallback(() => setLanding(undefined), []);
  // The reader's own comment the line is editing, if it is: its id and its words as they stand.
  const [editing, setEditing] = useState<{ readonly body: string; readonly id: string }>();
  // The statement the line comments on, if it does: set by a Reply on a statement's row, and
  // taken up from the send held under the line's name, as the reply is (`useHeldReplyTo`), so a
  // line that mounts again over a refused comment on a statement names the statement it was
  // written to, sends it there and lands on its row. Ended by every other target the line takes
  // and by `clear`, so no path holds it beside a reply, an answer or an edit.
  const [statement, setStatement] = useState<StatementTarget | undefined>(
    () => store.get(sendKey)?.request.statement
  );
  const agentText = useAgentText();
  const drawer = useMarginDrawer();
  // The reads the outline is drawn from, under the keys its view reads them by and kept fresh as
  // it keeps them (`reference-target.ts`'s `EVENT_FRESH`), so a reply's target costs no request of
  // its own, and a window focus past the app's 30 s `staleTime` reads none of them again. Each is
  // sent where the view reads it whole - the asks on Spec, Decisions and Conversation, the
  // comments and the outline's messages on Conversation - and observed unsent elsewhere, where it
  // holds what Details' opening or an earlier view read (`useHeldPosts`, dispatch://INFRA-6679).
  const asks = useQuery({
    ...issueAsksQuery(issueKey),
    ...EVENT_FRESH,
    enabled: readsWhole(view.asks, issueAsksQuery(issueKey)),
  });
  const { comments, messages } = useHeldPosts(issueKey, {
    comments: readsWhole(view.comments, issueCommentsQuery(issueKey)),
    outline: readsWhole(view.messages, issueMessagesOutlineQuery(issueKey)),
  });
  // Which part of the page takes a landing (`HeldLanding.in`): the history where it draws what
  // the landing goes to, by the rule the outline leaves those threads out by and the history
  // draws them by (`agents-only.ts`), over the same reads under the same keys and the same asks
  // (`issueAsks`), so while the asks read is out or has failed the writer takes the same asks for
  // questions as they do, and lands no turn where neither draws it. A `newest` landing goes to the
  // reader's new turn under `under`, which these reads do not hold yet: it is drawn where the rule
  // puts it once they do (`historyHoldsReply`), so a reply that takes an agents' comment thread
  // out of the history goes to the outline, which draws it under the comment it answers, and says
  // so (`HeldLanding.leavesHistory`), since the outline draws that comment only from the read that
  // brings the reply. A `self` landing goes to `under` itself, where the reads put it now. A
  // landing in the history needs Details drawn, and on a phone Details is a sheet over the page
  // that a turn's Reply shuts so that the line at the foot can take the focus
  // (`history-entries.tsx`): a landing there asked for while Details is shut opens it, by the
  // drawer's own `setOpen`, as `t v` opens it (`details-more.tsx`), and Details draws the history
  // whenever it is open (`DetailsHistory`). Wider than a phone a turn's Reply leaves Details open,
  // and a reader who shut it keeps it shut (decision 581).
  const land = useCallback(
    (asked: Landing) => {
      const { under } = asked;
      const everyAsk = issueAsks(openAsks, asks.data);
      const heldNow = under !== undefined && historyIds(comments, messages, everyAsk).has(under.id);
      const history =
        under !== undefined && asked.to === "newest"
          ? historyHoldsReply(under, comments, messages, everyAsk)
          : heldNow;
      const opensDetails =
        history && drawer?.open === false && window.matchMedia(PHONE_VIEWPORT_QUERY).matches;
      setLanding({
        ...asked,
        in: history ? "history" : "outline",
        leavesHistory: heldNow && !history,
        opensDetails,
      });
      if (opensDetails) drawer.setOpen(true);
    },
    [asks.data, comments, drawer, messages, openAsks]
  );
  // The animation frame `focus()` is waiting on, if any: a new `focus()` cancels the earlier one
  // before scheduling its own, and unmounting the provider cancels it so no frame of an unmounted
  // writer moves the focus.
  const focusFrame = useRef<number | undefined>(undefined);
  useEffect(
    () => () => {
      if (focusFrame.current !== undefined) {
        cancelAnimationFrame(focusFrame.current);
        focusFrame.current = undefined;
      }
    },
    []
  );
  const focus = useCallback(() => {
    if (focusFrame.current !== undefined) cancelAnimationFrame(focusFrame.current);
    // The field that is drawn: the line keeps its write field mounted, hidden, while it edits a
    // comment (`IssueComposer.tsx`), and a hidden field takes no caret.
    const place = (left: number) => {
      focusFrame.current = undefined;
      const field = [...document.querySelectorAll<HTMLTextAreaElement>(COMPOSER_FIELD)].find(
        (one) => one.closest("[hidden]") === null
      );
      if (field !== undefined) {
        field.focus({ preventScroll: true });
        return;
      }
      if (left > 0) focusFrame.current = requestAnimationFrame(() => place(left - 1));
    };
    focusFrame.current = requestAnimationFrame(() => place(DRAWING_FRAMES));
  }, []);
  const replyTo = useCallback(
    (item: ReplyItem | StatementItem) => {
      // While a send of the line's own is out, a Reply is refused: the reply it was sent with is
      // the one the line shows until Dispatch decides it, and the redirect below reads only a
      // send that was refused or none (`held-sends.ts`'s `redirectedReplyTarget`).
      if (store.sendingNow(sendKey)) return;
      // A send Dispatch refused keeps the line on its target, whatever the Reply is on: its
      // statement (`keptOnStatement`), or the entry its reply answers (`keptOnReply`, and
      // `redirectedReplyTarget` below). The caret goes back into the line on that target.
      const line = { setAnswer, setEditing, setReply, setStatement };
      // A statement is no entry of the conversation: the line writes a comment on the issue
      // anchored to the statement's whole words, and holds no reply beside it.
      if (item.kind === "statement") {
        const target = statementTargetOf(item);
        // A reply Dispatch refused is never sent as a comment on the statement instead.
        if (keptOnTarget(store.get(sendKey)?.request, line, target)) {
          focus();
          return;
        }
        setReply(null);
        setAnswer(undefined);
        setEditing(undefined);
        setStatement(target);
        focus();
        return;
      }
      if (keptOnStatement(store.get(sendKey)?.request.statement, line)) {
        focus();
        return;
      }
      const target = replyTargetOf(item, issueKey, comments, messages, agentText);
      setAnswer(undefined);
      setEditing(undefined);
      setStatement(undefined);
      setReply(redirectedReplyTarget(store, sendKey, target));
      focus();
    },
    [agentText, comments, focus, issueKey, messages, sendKey, setReply, store]
  );
  const answering = useCallback((node: TreeNode): AnswerTarget | undefined => {
    const item = conversationItem(node);
    if (item?.kind !== "ask") return undefined;
    return { askId: item.id, multiple: node.multiple === true, nodeId: node.id, selected: [] };
  }, []);
  const answerNode = useCallback(
    (node: TreeNode) => {
      // As a Reply is, every press that sets the line to something else is refused while a send
      // of the line's own is out: the reply it was sent with stays the one the line shows.
      if (store.sendingNow(sendKey)) return;
      const target = takesAnswer(node) ? answering(node) : undefined;
      if (target === undefined) return;
      // A send Dispatch refused keeps the line on its target, and the caret stays where it is.
      const line = { setAnswer, setEditing, setReply, setStatement };
      if (keptOnTarget(store.get(sendKey)?.request, line)) return;
      setReply(null);
      setEditing(undefined);
      setStatement(undefined);
      setAnswer((held) => (held?.askId === target.askId ? held : target));
    },
    [answering, sendKey, setReply, store]
  );
  const changeAnswer = useCallback(
    (node: TreeNode) => {
      if (store.sendingNow(sendKey)) return;
      const target = answering(node);
      const recorded = (asks.data ?? []).find((ask) => ask.id === target?.askId)?.answer;
      if (target === undefined || recorded === null || recorded === undefined) return;
      const line = { setAnswer, setEditing, setReply, setStatement };
      if (keptOnTarget(store.get(sendKey)?.request, line)) return;
      const offered = new Set((node.options ?? []).map((option) => option.label));
      setReply(null);
      setEditing(undefined);
      setStatement(undefined);
      setAnswer({
        ...target,
        replacing: { at: recorded.at, text: recorded.text ?? "" },
        selected: (recorded.selected ?? []).filter((label) => offered.has(label)),
      });
    },
    [answering, asks.data, sendKey, setReply, store]
  );
  const pick = useCallback(
    (node: TreeNode, label: string) => {
      if (store.sendingNow(sendKey)) return;
      const target = takesAnswer(node) ? answering(node) : undefined;
      if (target === undefined) return;
      const line = { setAnswer, setEditing, setReply, setStatement };
      if (keptOnTarget(store.get(sendKey)?.request, line)) return;
      setReply(null);
      setEditing(undefined);
      setStatement(undefined);
      setAnswer((held) => picked(held?.askId === target.askId ? held : target, label));
    },
    [answering, sendKey, setReply, store]
  );
  const clear = useCallback(() => {
    if (store.sendingNow(sendKey)) return;
    // Ending the target in the line is the reader's own move of the line's address, which the
    // line's composer counts (`OutlineLook.end`) and carries a refused send held for that target
    // with (`HeldSends.carry`), so its hold on the line ends (`keptOnStatement`, `keptOnReply`):
    // a send the reader stopped goes on as a new write under a key of its own, saying the first
    // may have been delivered (`SendMovedError`). Where the issue keeps a draft of the reader's
    // own, the composer carries nothing, and the refusal keeps its target. The guard above has
    // run, so a send still out is never moved.
    setReply(null);
    setAnswer(undefined);
    setEditing(undefined);
    setStatement(undefined);
  }, [sendKey, setReply, store]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `setReply` is the setter `useHeldReplyTo` hands back from `useState`, one function for the provider's life, which the rule cannot see through the hook
  const writeOnIssue = useCallback(() => {
    if (store.sendingNow(sendKey)) return;
    const line = { setAnswer, setEditing, setReply, setStatement };
    if (keptOnTarget(store.get(sendKey)?.request, line)) {
      focus();
      return;
    }
    clear();
    focus();
  }, [clear, focus, sendKey, store]);
  const edit = useCallback(
    (id: string, body: string) => {
      if (store.sendingNow(sendKey)) return;
      const line = { setAnswer, setEditing, setReply, setStatement };
      if (keptOnTarget(store.get(sendKey)?.request, line)) {
        focus();
        return;
      }
      setReply(null);
      setAnswer(undefined);
      setStatement(undefined);
      setEditing({ body, id });
      focus();
    },
    [focus, sendKey, setReply, store]
  );
  const writer = useMemo<OutlineWriter>(
    () => ({
      answer,
      answerNode,
      changeAnswer,
      clear,
      edit,
      editing,
      focus,
      kind,
      land,
      landed,
      landing,
      pick,
      reply,
      replyTo,
      sendKey,
      setKind,
      setReply,
      statement,
      writeOnIssue,
    }),
    [
      answer,
      answerNode,
      changeAnswer,
      clear,
      edit,
      editing,
      focus,
      kind,
      land,
      landed,
      landing,
      pick,
      reply,
      replyTo,
      sendKey,
      setReply,
      statement,
      writeOnIssue,
    ]
  );
  return <OutlineWriterContext.Provider value={writer}>{children}</OutlineWriterContext.Provider>;
}

/** `target` with `label` picked, or let go where it was picked: an ask that takes one option
 *  holds the last one picked, and one that takes several holds each in the order picked. */
function picked(target: AnswerTarget, label: string): AnswerTarget {
  const selected = target.selected.includes(label)
    ? target.selected.filter((one) => one !== label)
    : target.multiple
      ? [...target.selected, label]
      : [label];
  return { ...target, selected };
}

/** The writer's own setters, which `keptOnStatement` and `keptOnReply` set the line by. Neither
 *  moves the caret: each aim of the box puts it in the line itself, and an answer's aim puts none
 *  there. */
interface HeldLine {
  readonly setAnswer: (answer: undefined) => void;
  readonly setEditing: (editing: undefined) => void;
  readonly setReply: (reply: ReplyTarget | null) => void;
  readonly setStatement: (
    next: undefined | ((current: StatementTarget | undefined) => StatementTarget)
  ) => void;
}

/**
 * Keeps the line on `held`, the statement of a comment Dispatch refused that is held under the
 * line's name, and says whether it did; `keptOnReply` does the same for a refused reply. Both
 * keep one rule: a refused send of the line holds the line on its target - its reply or its
 * statement - until the reader ends that target in the line (`clear`, which the target line's
 * control and Escape reach), whose composer then carries the refusal to the issue (`statement`).
 * Until then a press that would aim the line elsewhere - a Reply, an Edit, the issue's own Reply,
 * or an Answer, an option or a change of answer, which set the answer the writer holds
 * (`OutlineWriter.answer`) - leaves the line on that target instead, so the refused words are
 * neither replaced by another target's seed nor sent under another target; the box's own aims
 * then put the caret back in the line, and an answer's puts none there. A refusal the same
 * words would meet again (`TARGET_AMBIGUOUS`) holds the line only until the reader lets its
 * target go.
 * A Reply on that same statement, `aimed`, takes its row's whole target. With none held it does
 * nothing. Each caller's `sendingNow` guard runs first, so a send held then was refused. The
 * writer's setters are handed in, so each setter that calls this keeps the dependencies it had.
 */
function keptOnStatement(
  held: StatementAnchor | undefined,
  line: HeldLine,
  aimed?: StatementTarget
): boolean {
  if (held === undefined) return false;
  line.setReply(null);
  line.setAnswer(undefined);
  line.setEditing(undefined);
  // The same statement is the same document and the same words.
  line.setStatement((current) =>
    aimed !== undefined && sameStatement(aimed, held)
      ? aimed
      : current !== undefined && sameStatement(current, held)
        ? current
        : held
  );
  return true;
}

/**
 * Keeps the line on `held`, the reply of a send Dispatch refused that is held under the line's
 * name, and says whether it did, by the rule `keptOnStatement` states: an Edit, a Reply on a
 * statement, the issue's own Reply, an Answer, an option or a change of answer leaves the line
 * on that reply, until the reader ends it in the line (`clear`), whose composer then carries the
 * refusal to the issue. A Reply on another entry is put back on it by `redirectedReplyTarget`.
 * With none held it does nothing. Each caller's `sendingNow` guard runs first, so a send held
 * then was refused.
 */
function keptOnReply(held: ReplyTarget | null | undefined, line: HeldLine): boolean {
  if (held === undefined || held === null) return false;
  line.setAnswer(undefined);
  line.setEditing(undefined);
  line.setStatement(undefined);
  line.setReply(held);
  return true;
}

/** Keeps the line on the target of `held`, the send held under the line's name - its statement
 *  (`keptOnStatement`, which a Reply on that same statement, `aimed`, takes whole) or its reply
 *  (`keptOnReply`) - and says whether it did. Every aim but a Reply on an entry, which
 *  `redirectedReplyTarget` puts back on a refused reply, runs it first, the issue's own Reply
 *  among them, so only the line's own end of the target (`clear`) lets that target go. */
function keptOnTarget(
  held: Pick<SentRequest, "replyTo" | "statement"> | undefined,
  line: HeldLine,
  aimed?: StatementTarget
): boolean {
  return keptOnStatement(held?.statement, line, aimed) || keptOnReply(held?.replyTo, line);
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

/** The statement the line comments on once a Reply on `item`'s row aims it there: the row's
 *  document, its author where it carries one, its whole words as the server matches a quote
 *  against them (`StatementTarget.quote`) and the row itself. The box reads the same rule off
 *  every statement row of the outline, so a draft it keeps for a statement is gone once no row
 *  reads as that statement any more. */
export function statementTargetOf(item: StatementItem): StatementTarget {
  return {
    artifact: item.artifact,
    ...(item.author === undefined ? {} : { author: item.author }),
    quote: item.tree === undefined ? item.text : wordsOf(item.tree),
    row: item.id,
  };
}

/** The item a row of the outline is, where the row takes a reply (R16): an ask in any state, a
 *  comment, a message. Every other row takes none in today's model, and neither does a comment or
 *  a message its author deleted: Dispatch refuses a reply to it (409 `POST_DELETED`, INFRA-1523
 *  R3), and its words are the deleted line, which no reply quotes. */
export function replyItemOf(node: TreeNode): ReplyItem | StatementItem | undefined {
  // A statement takes a Reply too, and is no item of the conversation, so it is read before one.
  const statement = statementItemOf(node);
  if (statement !== undefined) return statement;
  const item = conversationItem(node);
  return item === undefined || node.author === undefined || node.deletedAt !== undefined
    ? undefined
    : { ...item, author: node.author, text: node.text };
}

/** The statement a row of the outline is: a `requirement` block of the issue's spec, which the
 *  row carries as `TreeNode.statement` (`isStatement`), read from its node id
 *  `<slug>#b-<block id>` (`slugOfBlockNodeId`). A `requirement` block of the plan, the
 *  Verification or the decisions document is a block and nothing more (`tree-drafts.ts`'s
 *  `addDocumentBlocks`): it takes no Reply, and no comment is anchored to it from the line.
 *  Undefined for every other row. */
function statementItemOf(node: TreeNode): StatementItem | undefined {
  if (!isStatement(node)) return undefined;
  const artifact = slugOfBlockNodeId(node.id);
  if (artifact === undefined) return undefined;
  return {
    artifact,
    ...(node.author === undefined ? {} : { author: node.author }),
    id: node.id,
    kind: "statement",
    text: node.text,
    ...(node.tree === undefined ? {} : { tree: node.tree }),
  };
}

/** The slug of the document a block node's id names, `<slug>#b-<block id>`, read as
 *  `issue-artifacts.ts`'s `documentOfNode` reads it, with no artifact list: the document by the
 *  slug the server's anchor takes. `undefined` for a node that is no block, and for an id whose
 *  slug or block id is empty. */
function slugOfBlockNodeId(nodeId: string): string | undefined {
  const cut = nodeId.indexOf("#b-");
  return cut <= 0 || cut + 3 === nodeId.length ? undefined : nodeId.slice(0, cut);
}

/**
 * What the line quotes when the reader replies to `item`: its author, its words and the address
 * of its row. A reply to an agent's comment starts with a mention of that agent, and a reply to
 * a person's comment with the mentions that comment made, so the reply reaches whoever the
 * comment did; a reply in a message thread aimed at a session keeps that thread's delivery, read
 * off the threads the page holds (`useHeldPosts`): the outline's, and the whole list Details'
 * opening read, which holds the threads the history draws and the outline leaves out. A
 * session it mentions is named as the page names an author (`AgentText.author`): by its title,
 * the one its write stamped where the registry holds none, and never by its id (part G's R7).
 */
function replyTargetOf(
  item: ReplyItem,
  issueKey: string,
  comments: readonly Comment[] | undefined,
  messages: readonly MessageRead[] | undefined,
  text: Pick<AgentText, "author">
): ReplyTarget {
  const base = {
    actor: item.author,
    excerpt: item.text,
    id: item.id,
    to: buildIssuePath({ id: item.id, key: issueKey, kind: item.kind }),
  };
  if (item.kind === "ask") return { ...base, parentKind: "ask" };
  if (item.kind === "message") {
    const thread = (messages ?? []).find(
      (one) =>
        one.message.id === item.id || (one.replies ?? []).some((reply) => reply.id === item.id)
    );
    const delivery = thread === undefined ? undefined : threadDelivery(thread);
    return {
      ...base,
      parentKind: "message",
      ...(delivery === undefined ? {} : { thread: delivery }),
    };
  }
  const comment = (comments ?? []).find((one) => one.id === item.id);
  const author = comment?.author ?? item.author;
  const targets =
    author.kind === "session"
      ? [`session:${author.id}`]
      : (comment?.mentions ?? []).map((mention) => mention.target);
  const mentions = [...new Set(targets)].map((target) => {
    const sessionId = sessionOfAddress(target);
    const session: Actor =
      author.kind === "session" && author.id === sessionId
        ? author
        : { id: sessionId ?? "", kind: "session" };
    return {
      target,
      title: sessionId === undefined ? target.slice("role:".length) : text.author(session),
    };
  });
  return { ...base, mentions, parentKind: "comment" };
}

/** The delivery a reply into a message thread inherits: the root's target, in the mode of the
 *  thread's most recent attempt, root or reply. A thread aimed at no session has none. */
function threadDelivery(thread: MessageRead): ReplyTarget["thread"] | undefined {
  if (thread.message.target === null) return undefined;
  let last: MessageDelivery | undefined;
  for (const attempt of [
    ...(thread.message.deliveries ?? []),
    ...(thread.replies ?? []).flatMap((reply) => reply.deliveries ?? []),
  ]) {
    if (last === undefined || compareTimestamps(attempt.created_at, last.created_at) >= 0) {
      last = attempt;
    }
  }
  const mode = last === undefined ? undefined : deliveryMode(last.delivery);
  return { delivery: mode ?? "steer", target: thread.message.target };
}
