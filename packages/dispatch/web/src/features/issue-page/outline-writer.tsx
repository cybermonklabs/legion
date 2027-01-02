import type { Actor, Comment, IssueDetails, MessageDelivery, MessageRead } from "@legion/contracts";
import { type MutationKey, useQuery } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { issueAsksQuery } from "../../api/queries";
import { abortOnReaderAct, useDelayedFocus } from "../../components/reader-acts";
import { compareTimestamps } from "../../lib/timestamps";
import { commentReplyMentions } from "../conversation/composer-draft";
import { issueComposerKey, type ReplyTarget } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import { deliveryMode } from "../conversation/delivery";
import { redirectedReplyTarget, useHeldReplyTo, useHeldSends } from "../conversation/held-sends";
import {
  type SentRequest,
  type StatementAnchor,
  sameStatement,
} from "../conversation/send-request";
import { useUnsentDrafts } from "../conversation/unsent-drafts";
import { type IssueDocumentQuote, useIssueDocumentQuote } from "../conversation/useQuoteIntake";
import { NO_PICK, setAnswerPick, useAnswerPick } from "../inbox/answer-drafts";
import { type AgentText, useCachedAgentText } from "../refs/AgentName";
import { isViewer } from "../refs/actor";
import { buildIssuePath } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-queries";
import { parseNodeReference } from "../refs/routes";
import { wordsOf } from "../refs/tree-fragment";
import { PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { historyHoldsReply, historyIds, issueAsks } from "./agents-only";
import { FOOT_BOX } from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { isStatement } from "./issue-tree";
import { useMarginDrawer } from "./margin-slot";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

export interface OutlineWriter {
  readonly answer: AnswerTarget | undefined;
  readonly answerNode: (node: TreeNode) => void;
  readonly changeAnswer: (node: TreeNode) => void;
  readonly clear: () => void;
  readonly clearPick: (node: TreeNode) => void;
  readonly documentQuote: IssueDocumentQuote;
  readonly land: (landing: Landing) => void;
  readonly landed: () => void;
  readonly landing: HeldLanding | undefined;
  readonly issueKey: string;
  readonly focus: () => void;
  readonly kind: WriterKind;
  readonly pick: (node: TreeNode, label: string) => void;
  readonly reply: ReplyTarget | null;
  readonly replyKept: boolean;
  readonly replyTo: (item: ReplyItem | StatementItem) => void;
  readonly sendKey: MutationKey;
  readonly setKind: (kind: WriterKind) => void;
  readonly setReply: (reply: ReplyTarget | null) => void;
  readonly statement: StatementTarget | undefined;
  readonly takenBack: (askId: string) => void;
  readonly writeOnIssue: () => void;
  readonly edit: (id: string, body: string) => void;
  readonly editing: { readonly body: string; readonly id: string } | undefined;
}

export type WriterKind = "ask" | "comment";

export interface Landing {
  readonly made?: string;
  readonly mayFocus?: () => boolean;
  readonly to: "newest" | "self";
  readonly under:
    | { readonly id: string; readonly kind: "ask" | "comment" | "message" | "statement" }
    | undefined;
}

export interface HeldLanding extends Landing {
  readonly in: "history" | "outline";
  readonly leavesHistory: boolean;
  readonly opensDetails: boolean;
}

export const LANDING_WAIT_MS = 10_000;

export interface LandingSight {
  readonly before: ReadonlySet<string>;
  readonly landing: Landing;
}

export function newOwnNode<T extends { readonly author?: Actor | undefined; readonly id: string }>(
  landing: Landing,
  sight: LandingSight | undefined,
  candidates: readonly T[],
  reader: string | undefined
): { readonly sight: LandingSight } | { readonly made: T | undefined } {
  if (landing.made !== undefined) {
    return { made: candidates.find((candidate) => candidate.id === landing.made) };
  }
  if (sight?.landing !== landing) {
    return { sight: { before: new Set(candidates.map((candidate) => candidate.id)), landing } };
  }
  return {
    made: candidates.find(
      (candidate) => !sight.before.has(candidate.id) && readerWrote(candidate, reader)
    ),
  };
}

export function readerWrote(
  node: { readonly author?: Actor | undefined },
  reader: string | undefined
): boolean {
  return node.author !== undefined && isViewer(node.author, reader);
}

export interface AnswerTarget {
  readonly askId: string;
  readonly composing: boolean;
  readonly focus?: AbortController;
  readonly nodeId: string;
  readonly replacing?: { readonly at: string };
  readonly selected: readonly string[];
}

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

export function takesAnswer(node: Pick<TreeNode, "reference" | "state" | "type">): boolean {
  return node.type === "ask" && node.state === "open" && conversationItem(node) !== undefined;
}

const OutlineWriterContext = createContext<OutlineWriter | undefined>(undefined);

export function useOutlineWriter(): OutlineWriter | undefined {
  return useContext(OutlineWriterContext);
}

const DRAWING_FRAMES = 10;

const COMPOSER_FIELD = `${FOOT_BOX} textarea`;

export function OutlineWriterProvider({
  children,
  issueKey,
  openAsks,
}: {
  children: ReactNode;
  issueKey: string;
  openAsks: IssueDetails["open_asks"];
}): ReactNode {
  const sendKey = useMemo(() => issueComposerKey(issueKey, true), [issueKey]);
  const store = useHeldSends();
  const documentQuote = useIssueDocumentQuote(issueKey, true);
  const openOtherDraft = useCallback(() => {
    if (store.sendingNow(sendKey) || store.sendingNow(documentQuote.key)) return false;
    documentQuote.end();
    return true;
  }, [documentQuote, sendKey, store]);
  const [reply, setReply, replyKept] = useHeldReplyTo(sendKey);
  const unsent = useUnsentDrafts();
  const [kind, setKind] = useState<WriterKind>(() => {
    const keptKind =
      store.get(sendKey)?.request.kind ?? unsent.readAway(composerNameOf(sendKey), null)?.kind;
    return keptKind === "ask" ? "ask" : "comment";
  });
  const [answerTarget, setAnswer] = useState<Omit<AnswerTarget, "selected">>();
  const [answerPick] = useAnswerPick(answerTarget?.askId ?? "");
  const answer = useMemo<AnswerTarget | undefined>(
    () =>
      answerTarget === undefined ? undefined : { ...answerTarget, selected: answerPick.selected },
    [answerPick.selected, answerTarget]
  );
  const [landing, setLanding] = useState<HeldLanding | undefined>(undefined);
  const landed = useCallback(() => setLanding(undefined), []);
  const detailsAct = useRef<AbortController | undefined>(undefined);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `landing` is the trigger: the details act armed with a landing is aborted when another landing replaces it or it ends, and is read from its ref
  useEffect(() => {
    const act = detailsAct.current;
    return () => act?.abort();
  }, [landing]);
  const [editing, setEditing] = useState<{ readonly body: string; readonly id: string }>();
  const [statement, setStatement] = useState<StatementTarget | undefined>(
    () => store.get(sendKey)?.request.statement
  );
  const agentText = useCachedAgentText();
  const drawer = useMarginDrawer();
  const asks = useQuery({ ...issueAsksQuery(issueKey), ...EVENT_FRESH });
  const comments = useQuery({ ...issueCommentsQuery(issueKey), ...EVENT_FRESH });
  const messages = useQuery({ ...issueMessagesQuery(issueKey), ...EVENT_FRESH });
  const land = useCallback(
    (asked: Landing) => {
      detailsAct.current?.abort();
      detailsAct.current = undefined;
      if (asked.mayFocus?.() === false) {
        setLanding(undefined);
        return;
      }
      const { under } = asked;
      const everyAsk = issueAsks(openAsks, asks.data);
      const heldNow =
        under !== undefined && historyIds(comments.data, messages.data, everyAsk).has(under.id);
      const history =
        under !== undefined && asked.to === "newest"
          ? historyHoldsReply(under, comments.data, messages.data, everyAsk)
          : heldNow;
      const opensDetails =
        history && drawer?.open === false && window.matchMedia(PHONE_VIEWPORT_QUERY).matches;
      const act = opensDetails ? abortOnReaderAct() : undefined;
      detailsAct.current = act;
      setLanding({
        ...asked,
        in: history ? "history" : "outline",
        leavesHistory: heldNow && !history,
        mayFocus: act === undefined ? asked.mayFocus : () => !act.signal.aborted,
        opensDetails,
      });
      if (opensDetails) drawer.setOpen(true, "reader");
    },
    [asks.data, comments.data, drawer, messages.data, openAsks]
  );
  const focusFrame = useRef<number | undefined>(undefined);
  const watchFocus = useDelayedFocus();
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
    const landing = watchFocus((into) => into instanceof Element && into.matches(COMPOSER_FIELD));
    const place = (left: number) => {
      focusFrame.current = undefined;
      if (landing.signal.aborted) return;
      const field = [...document.querySelectorAll<HTMLTextAreaElement>(COMPOSER_FIELD)].find(
        (one) => one.closest("[hidden]") === null
      );
      if (field !== undefined) {
        landing.abort();
        field.focus({ preventScroll: true });
        return;
      }
      if (left > 0) focusFrame.current = requestAnimationFrame(() => place(left - 1));
      else landing.abort();
    };
    focusFrame.current = requestAnimationFrame(() => place(DRAWING_FRAMES));
  }, [watchFocus]);
  const replyTo = useCallback(
    (item: ReplyItem | StatementItem) => {
      if (!openOtherDraft()) return;
      const line = { setAnswer, setEditing, setReply, setStatement };
      if (item.kind === "statement") {
        const target = statementTargetOf(item);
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
      const target = replyTargetOf(item, issueKey, comments.data, messages.data, agentText);
      setAnswer(undefined);
      setEditing(undefined);
      setStatement(undefined);
      setReply(redirectedReplyTarget(store, sendKey, target));
      focus();
    },
    [
      agentText,
      comments.data,
      focus,
      issueKey,
      messages.data,
      openOtherDraft,
      sendKey,
      setReply,
      store,
    ]
  );
  const answering = useCallback((node: TreeNode) => {
    const item = conversationItem(node);
    if (item?.kind !== "ask") return undefined;
    return { askId: item.id, nodeId: node.id };
  }, []);
  const answerNode = useCallback(
    (node: TreeNode) => {
      const target = takesAnswer(node) ? answering(node) : undefined;
      if (target === undefined || !openOtherDraft()) return;
      const line = { setAnswer, setEditing, setReply, setStatement };
      if (keptOnTarget(store.get(sendKey)?.request, line)) return;
      setReply(null);
      setEditing(undefined);
      setStatement(undefined);
      setAnswer({
        ...target,
        composing: true,
        focus: watchFocus((into) => into instanceof Element && into.matches(COMPOSER_FIELD)),
      });
    },
    [answering, openOtherDraft, sendKey, setReply, store, watchFocus]
  );
  const changeAnswer = useCallback(
    (node: TreeNode) => {
      const target = answering(node);
      const recorded = (asks.data ?? []).find((ask) => ask.id === target?.askId)?.answer;
      if (target === undefined || recorded == null || !openOtherDraft()) return;
      const line = { setAnswer, setEditing, setReply, setStatement };
      if (keptOnTarget(store.get(sendKey)?.request, line)) return;
      setReply(null);
      setEditing(undefined);
      setStatement(undefined);
      setAnswer({
        ...target,
        composing: true,
        focus: watchFocus((into) => into instanceof Element && into.matches(COMPOSER_FIELD)),
        replacing: { at: recorded.at },
      });
    },
    [answering, asks.data, openOtherDraft, sendKey, setReply, store, watchFocus]
  );
  const pick = useCallback(
    (node: TreeNode, label: string) => {
      const target = takesAnswer(node) ? answering(node) : undefined;
      if (target === undefined || !openOtherDraft()) return;
      const line = { setAnswer, setEditing, setReply, setStatement };
      if (keptOnTarget(store.get(sendKey)?.request, line)) return;
      setReply(null);
      setEditing(undefined);
      setStatement(undefined);
      setAnswerPick(target.askId, (held) => ({
        ...NO_PICK,
        selected: held.selected.includes(label)
          ? held.selected.filter((one) => one !== label)
          : node.multiple === true
            ? [...held.selected, label]
            : [label],
      }));
      setAnswer((held) => (held?.askId === target.askId ? held : { ...target, composing: false }));
    },
    [answering, openOtherDraft, sendKey, setReply, store]
  );
  const clearPick = useCallback((node: TreeNode) => {
    const item = conversationItem(node);
    if (item?.kind === "ask") setAnswerPick(item.id, NO_PICK);
  }, []);
  const takenBack = useCallback((askId: string) => {
    setAnswer((held) => {
      if (held?.askId !== askId) return held;
      const { replacing: _gone, ...open } = held;
      return open;
    });
  }, []);
  const clear = useCallback(() => {
    if (store.sendingNow(sendKey)) return;
    if (documentQuote.active) {
      if (!store.sendingNow(documentQuote.key)) documentQuote.end();
      return;
    }
    setReply(null);
    setAnswer(undefined);
    setEditing(undefined);
    setStatement(undefined);
  }, [documentQuote, sendKey, setReply, store]);
  const writeOnIssue = useCallback(() => {
    if (store.sendingNow(sendKey)) return;
    if (documentQuote.active) {
      focus();
      return;
    }
    const line = { setAnswer, setEditing, setReply, setStatement };
    if (keptOnTarget(store.get(sendKey)?.request, line)) {
      focus();
      return;
    }
    clear();
    focus();
  }, [clear, documentQuote.active, focus, sendKey, setReply, store]);
  const edit = useCallback(
    (id: string, body: string) => {
      if (!openOtherDraft()) return;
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
    [focus, openOtherDraft, sendKey, setReply, store]
  );
  const writer = useMemo<OutlineWriter>(
    () => ({
      answer,
      answerNode,
      changeAnswer,
      clear,
      clearPick,
      documentQuote,
      edit,
      editing,
      focus,
      issueKey,
      kind,
      land,
      landed,
      landing,
      pick,
      reply,
      replyKept,
      replyTo,
      sendKey,
      setKind,
      setReply,
      statement,
      takenBack,
      writeOnIssue,
    }),
    [
      answer,
      answerNode,
      changeAnswer,
      clear,
      clearPick,
      documentQuote,
      edit,
      editing,
      focus,
      issueKey,
      kind,
      land,
      landed,
      landing,
      pick,
      reply,
      replyKept,
      replyTo,
      sendKey,
      setReply,
      statement,
      takenBack,
      writeOnIssue,
    ]
  );
  return <OutlineWriterContext.Provider value={writer}>{children}</OutlineWriterContext.Provider>;
}

interface HeldLine {
  readonly setAnswer: (answer: undefined) => void;
  readonly setEditing: (editing: undefined) => void;
  readonly setReply: (reply: ReplyTarget | null) => void;
  readonly setStatement: (
    next: undefined | ((current: StatementTarget | undefined) => StatementTarget)
  ) => void;
}

function keptOnStatement(
  held: StatementAnchor | undefined,
  line: HeldLine,
  aimed?: StatementTarget
): boolean {
  if (held === undefined) return false;
  line.setReply(null);
  line.setAnswer(undefined);
  line.setEditing(undefined);
  line.setStatement((current) =>
    aimed !== undefined && sameStatement(aimed, held)
      ? aimed
      : current !== undefined && sameStatement(current, held)
        ? current
        : held
  );
  return true;
}

function keptOnReply(held: ReplyTarget | null | undefined, line: HeldLine): boolean {
  if (held === undefined || held === null) return false;
  line.setAnswer(undefined);
  line.setEditing(undefined);
  line.setStatement(undefined);
  line.setReply(held);
  return true;
}

function keptOnTarget(
  held: Pick<SentRequest, "replyTo" | "statement"> | undefined,
  line: HeldLine,
  aimed?: StatementTarget
): boolean {
  return keptOnStatement(held?.statement, line, aimed) || keptOnReply(held?.replyTo, line);
}

export interface ReplyItem {
  readonly author: Actor;
  readonly id: string;
  readonly kind: "ask" | "comment" | "message";
  readonly questionDocument?: string | null;
  readonly text: string;
}

export interface StatementItem extends Pick<TreeNode, "author" | "text" | "tree"> {
  readonly artifact: string;
  readonly id: string;
  readonly kind: "statement";
}

export interface StatementTarget extends StatementAnchor {
  readonly author?: Actor;
  readonly quote: string;
}

export function statementTargetOf(item: StatementItem): StatementTarget {
  return {
    artifact: item.artifact,
    ...(item.author === undefined ? {} : { author: item.author }),
    quote: item.tree === undefined ? item.text : wordsOf(item.tree),
    row: item.id,
  };
}

export function replyItemOf(node: TreeNode): ReplyItem | StatementItem | undefined {
  const statement = statementItemOf(node);
  if (statement !== undefined) return statement;
  const item = conversationItem(node);
  return item === undefined || node.author === undefined || node.deletedAt !== undefined
    ? undefined
    : { ...item, author: node.author, questionDocument: node.source?.document, text: node.text };
}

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

function slugOfBlockNodeId(nodeId: string): string | undefined {
  const cut = nodeId.indexOf("#b-");
  return cut <= 0 || cut + 3 === nodeId.length ? undefined : nodeId.slice(0, cut);
}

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
    questionDocument: item.questionDocument,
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
  const mentions = commentReplyMentions(author, comment?.mentions ?? [], text.author);
  return { ...base, mentions, parentKind: "comment" };
}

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
