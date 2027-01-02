import type { Actor } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { readAfterOwnEdit } from "../../api/corrected-post";
import { anyPendingMutation } from "../../api/pending-writes";
import { issueAsksQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { useFocusOrigin } from "../../hooks/useFocusOrigin";
import { pageComposer } from "../../theme/classes";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import {
  type ListedReplies,
  type ListedReply,
  replyParentOf,
} from "../conversation/composer-model";
import { useHeldSend } from "../conversation/held-sends";
import {
  MentionComposer,
  type OutlineAnswers,
  type OutlineKind,
  type OutlineLook,
  type OutlineNames,
} from "../conversation/MentionComposer";
import { type StatementAnchor, sameStatement } from "../conversation/send-request";
import { AskCard } from "../inbox/AskCard";
import { AgentName } from "../refs/AgentName";
import type { RefPickerWords } from "../refs/ref-picker";
import { EVENT_FRESH } from "../refs/reference-queries";
import type { AgentStateWords } from "../refs/SessionName";
import { useMediaQuery } from "../shell/useDialog";
import {
  FOOT_BOX_ATTRIBUTE,
  FOOT_BOX_TEST_ID,
  FOOT_HEIGHT_PROPERTY,
  HEADER_SCROLLS_QUERY,
} from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import {
  type AnswerTarget,
  conversationItem,
  type Landing,
  type OutlineWriter,
  replyItemOf,
  statementTargetOf,
  useOutlineWriter,
} from "./outline-writer";
import { authorText, pageChrome } from "./page-structure";
import {
  ANSWER_LINES,
  BOX_PICKER_LINES,
  BOX_PICKER_NAMES,
  COMPOSER_ANSWER_WORDS,
  CONTROL_LABELS,
  NODE_TYPE_NAMES,
  type NodeType,
} from "./page-words";
import { TAB_STOP_ROW } from "./tree-focus";
import { nodesInOrder } from "./tree-keys";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

const KINDS: readonly OutlineKind[] = [
  {
    kind: "comment",
    label: { sign: "comment", words: CONTROL_LABELS.composer_comment },
  },
  {
    kind: "ask",
    label: { sign: "question", words: CONTROL_LABELS.composer_question },
  },
];

const PLACEHOLDERS = {
  edit: [CONTROL_LABELS.edit_placeholder, CONTROL_LABELS.edit_placeholder_phone],
  issue: [CONTROL_LABELS.issue_placeholder, CONTROL_LABELS.issue_placeholder_phone],
  reply: [CONTROL_LABELS.reply_placeholder, CONTROL_LABELS.reply_placeholder_phone],
  statement: [CONTROL_LABELS.statement_placeholder, CONTROL_LABELS.statement_placeholder_phone],
} as const;

function placeholderOf(target: keyof typeof PLACEHOLDERS, phone: boolean): string {
  const [wide, narrow] = PLACEHOLDERS[target];
  return phone ? narrow : wide;
}

const ANSWERS: OutlineAnswers = {
  changedEdit: COMPOSER_ANSWER_WORDS.changed_edit,
  deletedReply: COMPOSER_ANSWER_WORDS.deleted_reply,
  delivery: COMPOSER_ANSWER_WORDS.delivery,
  elsewhere: COMPOSER_ANSWER_WORDS.elsewhere,
  goneReply: COMPOSER_ANSWER_WORDS.gone_reply,
  keptReply: COMPOSER_ANSWER_WORDS.kept_reply,
  late: COMPOSER_ANSWER_WORDS.late,
  refusals: COMPOSER_ANSWER_WORDS.send_refusals,
  refused: COMPOSER_ANSWER_WORDS.refused,
  stopped: COMPOSER_ANSWER_WORDS.stopped,
  upload: COMPOSER_ANSWER_WORDS.upload,
};

const TARGET_STATE_WORDS: AgentStateWords = {
  labels: {
    "not-running": CONTROL_LABELS.not_running,
    running: CONTROL_LABELS.agent_running,
    unknown: CONTROL_LABELS.unchecked,
    unresponsive: CONTROL_LABELS.unresponsive,
  },
  notes: {
    "not-running": "",
    running: "",
    unknown: "",
    unresponsive: CONTROL_LABELS.agent_unresponsive_note,
  },
  seen: CONTROL_LABELS.agent_seen,
};

const PICKER: RefPickerWords = {
  commentStoppedRole: BOX_PICKER_LINES.stopped_role_kept,
  instruction: BOX_PICKER_LINES.instruction,
  kinds: BOX_PICKER_NAMES.kinds,
  label: BOX_PICKER_NAMES.label,
  marks: TARGET_STATE_WORDS,
  parties: BOX_PICKER_LINES.agents,
  parts: {
    blocks: { control: BOX_PICKER_NAMES.parts.blocks, none: BOX_PICKER_LINES.parts_none.blocks },
    documents: {
      control: BOX_PICKER_NAMES.parts.documents,
      none: BOX_PICKER_LINES.parts_none.documents,
    },
  },
  sessionNames: "shown",
  states: {
    empty: BOX_PICKER_LINES.empty,
    loading: ANSWER_LINES.references_loading,
    unreachable: ANSWER_LINES.references_unreadable,
  },
  stoppedRole: BOX_PICKER_LINES.stopped_role,
};

const NAMES: OutlineNames = {
  field: {
    ask: CONTROL_LABELS.composer_question,
    comment: CONTROL_LABELS.composer_comment,
    edit: CONTROL_LABELS.composer_edit,
  },
  form: CONTROL_LABELS.composer_form,
  targets: CONTROL_LABELS.composer_mentioned,
};

export interface BoxPlace {
  readonly documentOpen: boolean;
  readonly viewOn: boolean;
}

export function useComposerShown({ documentOpen, viewOn }: BoxPlace): boolean {
  const writer = useOutlineWriter();
  const held = useHeldSend(
    writer?.documentQuote.active ? writer.documentQuote.key : writer?.sendKey
  );
  if (writer === undefined) return false;
  return (
    (!viewOn && !documentOpen) ||
    held !== undefined ||
    writer.reply !== null ||
    writer.statement !== undefined ||
    writer.answer?.composing === true ||
    writer.editing !== undefined
  );
}

export function IssueComposer({
  documentOpen,
  isClosed,
  issueKey,
  tree,
  viewOn,
}: BoxPlace & {
  readonly isClosed: boolean;
  readonly issueKey: string;
  readonly tree: TreeNode | undefined;
}): ReactNode {
  const writer = useOutlineWriter();
  const shown = useComposerShown({ documentOpen, viewOn });
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  const section = useRef<HTMLElement | null>(null);
  const queryClient = useQueryClient();
  const sentHere = useLeavingWatch<{ readonly line: HTMLElement }>();
  const watchFromAct = () => {
    const line = section.current;
    if (writer === undefined || line === null) return;
    if (writer.landing !== undefined && sentHere.held() !== undefined) return;
    if (!anyPendingMutation(queryClient, { mutationKey: writer.sendKey })) {
      sentHere.start({ line }, (node) => line.contains(node));
    }
  };
  const sendFocus = () => {
    const watched = sentHere.held();
    return () => watched !== undefined && sentHere.held() === watched;
  };
  const cameFrom = useFocusOrigin("latest");
  const [givenBack, setGivenBack] = useState<{ mayFocus?: () => boolean }>();
  useLayoutEffect(() => {
    const element = section.current;
    if (!shown || element === null) return;
    const root = document.documentElement;
    const publish = () =>
      root.style.setProperty(FOOT_HEIGHT_PROPERTY, `${element.getBoundingClientRect().height}px`);
    publish();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(publish);
    sizes?.observe(element);
    window.addEventListener("resize", publish);
    return () => {
      sizes?.disconnect();
      window.removeEventListener("resize", publish);
      root.style.removeProperty(FOOT_HEIGHT_PROPERTY);
    };
  }, [shown]);
  useEffect(() => {
    if (givenBack === undefined) return;
    const from = cameFrom.from.current;
    cameFrom.from.current = null;
    if (givenBack.mayFocus?.() === false) return;
    const back =
      from?.isConnected === true && from.closest("[hidden]") === null
        ? from
        : [...document.querySelectorAll<HTMLElement>(`[data-issue-page] ${TAB_STOP_ROW}`)].find(
            (row) => row.closest(`aside[${DETAILS_ATTRIBUTE}]`) === null
          );
    back?.focus({ preventScroll: true });
  }, [cameFrom, givenBack]);
  if (writer === undefined) return null;
  const place: LinePlace = {
    atRest: !viewOn && !documentOpen,
    giveBack: (check) => setGivenBack({ mayFocus: check }),
    sendFocus,
    outlineDrawn: !viewOn,
    phone,
  };
  const { documentQuote } = writer;
  const editing = documentQuote.active ? undefined : writer.editing;
  const answer = !documentQuote.active && writer.answer?.composing ? writer.answer : undefined;
  return (
    <section
      aria-label={CONTROL_LABELS.write}
      className={pageComposer.foot}
      data-testid={FOOT_BOX_TEST_ID}
      {...{ [FOOT_BOX_ATTRIBUTE]: "" }}
      hidden={!shown}
      onClickCapture={watchFromAct}
      onFocus={cameFrom.onFocus}
      onKeyDownCapture={watchFromAct}
      ref={section}
      {...authorText}
    >
      {editing === undefined ? null : (
        <EditLine
          key={editing.id}
          editing={editing}
          issueKey={issueKey}
          place={place}
          writer={writer}
        />
      )}
      {answer === undefined ? null : (
        <AnswerLine
          answer={answer}
          isClosed={isClosed}
          key={`${answer.askId}:${answer.replacing?.at ?? ""}`}
          place={place}
          writer={writer}
        />
      )}
      <div data-composer-write="" hidden={editing !== undefined || answer !== undefined}>
        <WriteLine
          isClosed={isClosed}
          issueKey={issueKey}
          key={documentQuote.active ? "document-comment" : "issue-comment"}
          place={place}
          tree={tree}
          writer={writer}
        />
      </div>
    </section>
  );
}

interface LinePlace {
  readonly atRest: boolean;
  readonly giveBack: (mayFocus?: () => boolean) => void;
  readonly sendFocus: () => () => boolean;
  readonly outlineDrawn: boolean;
  readonly phone: boolean;
}

function finish(writer: OutlineWriter, place: LinePlace, landing: Landing): void {
  if (place.outlineDrawn) {
    writer.land(landing);
    writer.clear();
    return;
  }
  writer.clear();
  place.giveBack(landing.mayFocus);
}

function AnswerLine({
  answer,
  isClosed,
  place,
  writer,
}: {
  readonly answer: AnswerTarget;
  readonly isClosed: boolean;
  readonly place: LinePlace;
  readonly writer: OutlineWriter;
}): ReactNode {
  const { askId, focus, replacing } = answer;
  const asks = useQuery({ ...issueAsksQuery(writer.issueKey), ...EVENT_FRESH });
  const ask = asks.data?.find((one) => one.id === askId);
  const line = useRef<HTMLFieldSetElement>(null);
  useLayoutEffect(() => {
    const root = line.current;
    if (root === null || focus === undefined || focus.signal.aborted) return;
    const focusField = () => {
      if (focus.signal.aborted) return;
      const field = root.querySelector<HTMLTextAreaElement>("textarea[data-ask-answer]");
      if (field === null) return;
      focus.abort();
      field.focus({ preventScroll: true });
      field.scrollIntoView({ block: "nearest" });
    };
    const drawsField = new MutationObserver(focusField);
    focus.signal.addEventListener("abort", () => drawsField.disconnect(), { once: true });
    drawsField.observe(root, { childList: true, subtree: true });
    focusField();
    return () => drawsField.disconnect();
  }, [focus]);
  const end = (mayFocus?: () => boolean) => {
    if (line.current === null) return;
    focus?.abort();
    finish(writer, place, { mayFocus, to: "self", under: { id: askId, kind: "ask" } });
  };
  return (
    <fieldset
      className={`${pageComposer.box} ${pageComposer.answering} max-h-[50dvh] overflow-y-auto pr-3`}
      data-composer-answer={askId}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || event.defaultPrevented) return;
        if (event.target instanceof Element && event.target.closest('[aria-modal="true"]') !== null)
          return;
        event.preventDefault();
        event.stopPropagation();
        end();
      }}
      ref={line}
    >
      <legend className="sr-only">{ASK_FORM_WORDS.answer}</legend>
      <div className="flex flex-wrap items-center justify-between gap-x-2">
        <span className="min-w-0 text-sm [overflow-wrap:anywhere]">{ask?.question}</span>
        <Button onClick={() => end()} variant="ghost">
          {ASK_FORM_WORDS.cancel}
        </Button>
      </div>
      {isClosed ? (
        <QueryError message="This issue is closed." />
      ) : ask === undefined ? (
        asks.isPending ? null : (
          <QueryError
            error={asks.error}
            message="Could not load the question."
            onRetry={() => void asks.refetch()}
            retrying={asks.isFetching}
          />
        )
      ) : (
        <AskCard
          ask={ask}
          documentLink={false}
          frame="outline"
          mode={replacing === undefined ? "answer" : "change"}
          onAnswered={() => end(place.sendFocus())}
          onChangeEnd={(focus) => end(() => focus)}
          thread="collapsed"
        />
      )}
    </fieldset>
  );
}

function storedId(answer: unknown): string | undefined {
  return typeof answer === "object" &&
    answer !== null &&
    "id" in answer &&
    typeof answer.id === "string"
    ? answer.id
    : undefined;
}

interface LineAim {
  readonly author: Actor | undefined;
  readonly kind: NodeType;
  readonly landsOn: Landing["to"];
  readonly placeholder: "reply" | "statement";
  readonly under: NonNullable<Landing["under"]>;
}

function WriteLine({
  isClosed,
  issueKey,
  place,
  tree,
  writer,
}: {
  isClosed: boolean;
  issueKey: string;
  place: LinePlace;
  tree: TreeNode | undefined;
  writer: OutlineWriter;
}): ReactNode {
  const { documentQuote } = writer;
  const reply = documentQuote.active ? null : writer.reply;
  const statement = documentQuote.active ? undefined : writer.statement;
  const comments = useQuery({ ...issueCommentsQuery(issueKey), ...EVENT_FRESH });
  const messages = useQuery({ ...issueMessagesQuery(issueKey), ...EVENT_FRESH });
  const anchor = useMemo(
    () =>
      statement === undefined
        ? undefined
        : { artifact: statement.artifact, quote: statement.quote, row: statement.row },
    [statement]
  );
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const aim: LineAim | undefined =
    reply !== null
      ? {
          author: reply.actor,
          kind: reply.parentKind,
          landsOn: "newest",
          placeholder: "reply",
          under: { id: reply.id, kind: reply.parentKind },
        }
      : statement !== undefined
        ? {
            author: statement.author,
            kind: "requirement",
            landsOn: "self",
            placeholder: "statement",
            under: { id: statement.row, kind: "statement" },
          }
        : undefined;
  const aimed = aim !== undefined;
  const under = aim?.under;
  const writesKinds = !aimed && !isClosed;
  const end = () => {
    if (documentQuote.active) {
      writer.clear();
      place.giveBack();
      return;
    }
    if (!aimed) {
      place.giveBack();
      return;
    }
    if (place.atRest) {
      writer.clear();
      writer.focus();
      return;
    }
    finish(writer, place, { to: "self", under });
  };
  const targets = useMemo(() => (tree === undefined ? undefined : drawnTargets(tree)), [tree]);
  const look: OutlineLook = {
    anchor,
    answers: ANSWERS,
    cancelReply: CONTROL_LABELS.write_on_issue,
    discardDraft: CONTROL_LABELS.discard_draft,
    editing: documentQuote.active ? undefined : writer.editing,
    end,
    kept: { issue: ANSWER_LINES.kept_on_issue, statement: ANSWER_LINES.kept_on_statement },
    kinds: writesKinds ? KINDS : [],
    names: NAMES,
    picker: PICKER,
    placeholder: placeholderOf(aim?.placeholder ?? "issue", place.phone),
    retry: CONTROL_LABELS.retry,
    send: CONTROL_LABELS.send,
    sending: ANSWER_LINES.sending,
    statementTwice: ANSWER_LINES.statement_twice,
    statements:
      targets === undefined
        ? undefined
        : {
            drawn: (kept) => targets.statements.some((one) => sameStatement(one, kept)),
            drop: CONTROL_LABELS.discard_my_draft,
            gone: ANSWER_LINES.kept_statement_gone,
            goneWaits: ANSWER_LINES.kept_statement_gone_waits,
            take: CONTROL_LABELS.use_it_here,
          },
    target:
      aim === undefined ? undefined : (
        <TargetNamed author={aim.author} doing={CONTROL_LABELS.replying_to} kind={aim.kind} />
      ),
    uploadedUnanswered: ANSWER_LINES.uploaded_unanswered,
    uploading: ANSWER_LINES.uploading,
  };
  return (
    <MentionComposer
      box="issue-page-composer"
      closed={isClosed}
      kind={writesKinds && !documentQuote.active ? writer.kind : "comment"}
      listed={targets?.entries}
      mutationKey={documentQuote.active ? documentQuote.key : writer.sendKey}
      onClose={() => {
        if (documentQuote.active) documentQuote.end();
        place.giveBack();
      }}
      onKindChange={(next) => {
        if (documentQuote.active && next !== "ask") return undefined;
        if (documentQuote.active) documentQuote.end();
        if (next === "ask" || next === "comment") writer.setKind(next);
        return undefined;
      }}
      onSent={(answer) =>
        finish(writer, place, {
          made: storedId(answer),
          mayFocus: place.sendFocus(),
          to: aim?.landsOn ?? "newest",
          under,
        })
      }
      outline={look}
      owner={owner}
      quoteVisible={!documentQuote.active || place.atRest}
      replyKept={!documentQuote.active && writer.replyKept}
      replyParent={replyParentOf(reply, comments.data ?? [], messages.data ?? [])}
      replyTo={reply}
    />
  );
}

function drawnTargets(root: TreeNode): {
  readonly entries: ListedReplies;
  readonly statements: readonly StatementAnchor[];
} {
  const entries = new Map<string, ListedReply>();
  const statements: StatementAnchor[] = [];
  for (const node of nodesInOrder(root)) {
    const item = replyItemOf(node);
    if (item?.kind === "statement") {
      statements.push(statementTargetOf(item));
    } else if (item !== undefined) {
      entries.set(item.id, "standing");
    } else if (node.deletedAt !== undefined) {
      const deleted = conversationItem(node);
      if (deleted !== undefined) entries.set(deleted.id, "deleted");
    }
  }
  return { entries, statements };
}

function EditLine({
  editing,
  issueKey,
  place,
  writer,
}: {
  editing: { readonly body: string; readonly id: string };
  issueKey: string;
  place: LinePlace;
  writer: OutlineWriter;
}): ReactNode {
  const queryClient = useQueryClient();
  const comments = useQuery(issueCommentsQuery(issueKey));
  const author = comments.data?.find((one) => one.id === editing.id)?.author;
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const mutationKey = useMemo(
    () => [...writer.sendKey, "edit", editing.id],
    [editing.id, writer.sendKey]
  );
  const back = () =>
    finish(writer, place, { to: "self", under: { id: editing.id, kind: "comment" } });
  const look: OutlineLook = {
    answers: ANSWERS,
    cancelReply: CONTROL_LABELS.write_on_issue,
    discardDraft: CONTROL_LABELS.discard_draft,
    end: back,
    kinds: [],
    names: NAMES,
    picker: PICKER,
    placeholder: placeholderOf("edit", place.phone),
    retry: CONTROL_LABELS.retry,
    send: CONTROL_LABELS.save,
    sending: ANSWER_LINES.saving_field,
    target: <TargetNamed author={author} doing={CONTROL_LABELS.editing} kind="comment" />,
    uploadedUnanswered: ANSWER_LINES.uploaded_unanswered,
    uploading: ANSWER_LINES.uploading,
  };
  return (
    <MentionComposer
      box="issue-page-composer"
      edit={editing}
      mutationKey={mutationKey}
      onClose={back}
      onSent={() =>
        finish(writer, place, {
          mayFocus: place.sendFocus(),
          to: "self",
          under: { id: editing.id, kind: "comment" },
        })
      }
      outline={look}
      owner={owner}
      saveEdit={async (id, save) => {
        const saved = await save();
        await readAfterOwnEdit(queryClient, issueCommentsQuery(issueKey).queryKey, id);
        return saved;
      }}
    />
  );
}

function TargetNamed({
  author,
  doing,
  kind,
}: {
  author: Actor | undefined;
  doing: string;
  kind: NodeType;
}): ReactNode {
  return (
    <>
      <span {...pageChrome}>{doing}</span>{" "}
      {author === undefined ? null : (
        <>
          <b className="font-semibold text-page-ink">
            <AgentName actor={author} author inline stateWords={TARGET_STATE_WORDS} />
          </b>{" "}
          <span aria-hidden="true">{CONTROL_LABELS.target_separator}</span>{" "}
        </>
      )}
      <span {...pageChrome}>{NODE_TYPE_NAMES[kind]}</span>
    </>
  );
}
