import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { type MutationKey, useQuery } from "@tanstack/react-query";
import {
  type ComponentProps,
  Fragment,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import type { WriteBounds } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Ask, AskRead, AskRewriteAnswer } from "../../api/types";
import { ARM_ON_PRESS, firstFocusableIn } from "../../components/focus-place";
import { Timestamp } from "../../components/list/age";
import { UrgencyWord } from "../../components/list/urgency";
import { askUrgency } from "../../components/list/urgency-words";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { Dot, KindBullet } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { TIMING_ACTION } from "../../lib/timing-contract";
import { usePressCapture } from "../../lib/usePressCapture";
import {
  askQuestionProse,
  growingField,
  inlineWarningText,
  pageAvatar,
  pageKindBullet,
  pageKindTag,
  pageStateText,
  primaryButtonDisabled,
  surfaceMutedStrongBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  badgeBlocking,
  card,
  linkHoverText,
  linkText,
  pageInkFill,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButton,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { MentionField } from "../conversation/MentionField";
import { type AskAnswerActions, AskAnswerArea } from "../inbox/AskAnswerArea";
import { askDocumentProject, askUploadOwner, UnsentBox } from "../inbox/AskThread";
import { clarificationFailure } from "../inbox/answer-failure";
import type { OwnedAsk } from "../inbox/ask-name";
import { originalOption } from "../inbox/ask-rewrite";
import { askTurnHolder } from "../inbox/ask-turn";
import { useBlockQuestion } from "../inbox/block-question";
import { RewriteBadge, RewriteBadgeSizes } from "../inbox/RewriteBadge";
import { isIndefinite } from "../inbox/snooze";
import { handOffFocus, useAnswerFormFocus } from "../inbox/useAnswerFormFocus";
import { type AskAnswerForm, useAnswerWords } from "../inbox/useAskAnswerForm";
import { AgentName, useAgentText } from "../refs/AgentName";
import { issueKeyPattern } from "../refs/page-routes";
import { REF_PICKER_ASK_ANSWER_WORDS } from "../refs/ref-picker";
import type { DocumentOwner } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import type { QuoteRef } from "../threads/quote-reply";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { keptNote } from "../writes/useKeyedWrite";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskAsker } from "./AskAsker";
import { AskBlockLink } from "./AskBlockLink";
import { AskCompletionCard, type AskFrame, OrphanedAnchorNotice } from "./AskCompletionCard";
import { AskHeader } from "./AskHeader";
import { AskChoiceRow } from "./AskOptionRow";
import { AskTurnLine } from "./AskTurnLine";
import { AskAgent } from "./ask-agent";
import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_FORM_WORDS,
  ASK_LINE_WORDS,
} from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, ownPart, type TextMarks } from "./ask-text";
import { EarlierApproval } from "./EarlierApproval";
import { type AnswerQuote, useAnswerQuote } from "./useAnswerQuote";
import { useAskCardMenu } from "./useAskCardMenu";
import { useAskCardScope } from "./useAskCardScope";
import { useAskRewrite } from "./useAskRewrite";

/**
 * Each colour the body's own elements draw inside `NoTooltips`, the new issue page's, by the
 * role `main`'s colour has: the question is the ink, what a reader acts on the muted grey, what
 * qualifies it the quiet grey, a link the ink, and a question that changed under the reader the
 * page's warning, its waiting orange; Ask back instead is filled with the ink, as the page's one
 * filled control is, and Cancel is its header control's rule and muted words. Who asked and its
 * popover (`AskAsker`) and whose turn the ask is (`AskTurnLine`) draw by the same rule from
 * tables of their own. What the body's other children draw is theirs: the first line
 * (`AskHeader`), the split button, the answer box and the sends that refuse with a reason
 * (`AskAnswerArea`, `MentionField`, `RefusableButton`), the options, the earlier approval, the
 * anchor, Decline to answer and the record in the palette the host hands them
 * (`AskBodyProps.palette`), the unsent answer's box (`UnsentBox`) in its own, and the card's
 * frame is the card's own (`inbox/AskCard.tsx`).
 *
 * They stand in this table, not beside `main`'s classes, because `theme/text-on-background.test.ts`
 * pairs each text class with the nearest enclosing ground of the same file across both branches
 * of a ternary: a page colour written beside `main`'s would pair `main`'s words with the page's
 * paper and the page's words with `main`'s card. Each pair here is one `theme/classes.ts`
 * registers for the page.
 */
const ON_PAGE = {
  action: `${pageLineBorder} ${pageMutedText}`,
  filled: `${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  ink: pageInkText,
  link: pageInkText,
  prose:
    "[&_p]:my-0 [&_p+p]:mt-2 [&_p:not(:first-child)]:text-sm [&_p:not(:first-child)]:leading-6 [&_p:not(:first-child)]:font-normal [&_p:not(:first-child)]:text-page-muted",
  warning: pageStateText.waiting,
} as const;

/** The names the body's sends know their refusals by, which the answer area is typed over: a
 *  misspelling is then a type error rather than a button whose on-screen reason goes missing
 *  (`inbox/AskAnswerArea.tsx`). */
type AnswerRefusalName = "answer" | "anyway" | "askBack";

/** Whether the form's answer box takes a Quote reply: an open question's, and
 *  an answered one's while the reader changes the answer, while neither its answer nor its
 *  question back is out (`answerOut`, `questionBackOut`). A decision block's, like every other
 *  text inside a document, takes none. The body's own question and options quote into it, and so
 *  do the replies of the thread its caller hands it (`AskBodyProps.quote`, `AskBodyProps.thread`).
 */
export function answerTakesQuote(form: AskAnswerForm, frame: AskFrame): boolean {
  return (
    form.completed === null &&
    form.displayedAsk.state !== "resolved" &&
    frame !== "block" &&
    !form.answerOut &&
    !form.questionBackOut
  );
}

/** The body's answer box, the one part of the body that draws the words typed in it
 *  (`useAnswerWords`): a keystroke draws the box, the lines under it and its sends again, and
 *  nothing else of the body or of the card around it. Its Quote reply is here, since a quote's
 *  placement waits for the render of the box that holds it (`useAnswerQuote`). */
function AnswerBox({
  children,
  quote,
}: {
  /** The answer area, drawn over the words as this render reads them. */
  children: (text: string) => ReactNode;
  quote: Omit<AnswerQuote, "text">;
}): ReactNode {
  const text = useAnswerWords(quote.form.words);
  useAnswerQuote({ ...quote, text });
  return children(text);
}

const BYLINE_BADGE_BOX = "ml-1 flex h-(--byline-box) shrink-0 items-center";

function BylineWriteStatus({ status }: { status: AskBodyStatusLine }): ReactNode {
  const [open, setOpen] = useState(false);
  const description = useId();
  if (status.state === "pending" || status.state === "rewriting") {
    return (
      <span
        aria-label={status.message ?? (status.state === "pending" ? "Pending" : "Rewriting")}
        className="min-w-0 truncate"
        role="status"
        title={status.message}
      >
        {status.message ?? (status.state === "pending" ? "Pending…" : "Rewriting…")}
      </span>
    );
  }
  if (status.state === "failed") {
    const reason = status.message ?? "The write failed.";
    return (
      <span className="relative">
        <button
          aria-describedby={description}
          aria-expanded={open}
          className={`rounded-full border px-2 py-px text-xs leading-4 font-medium ${badgeBlocking.bg} ${badgeBlocking.text}`}
          onClick={() => setOpen(!open)}
          title={reason}
          type="button"
        >
          Write failed
        </button>
        <span
          aria-live="polite"
          className={
            open
              ? `absolute top-full right-0 z-50 block w-64 rounded-lg border p-3 whitespace-normal shadow-lg ${card}`
              : "sr-only"
          }
          id={description}
        >
          {reason}
          {open && status.onRetry !== undefined ? (
            <button className="ml-2 font-medium underline" onClick={status.onRetry} type="button">
              Retry
            </button>
          ) : null}
        </span>
      </span>
    );
  }
  if (status.onToggle === undefined) {
    return <span>{status.state === "original" ? "Original" : "Rewritten"}</span>;
  }
  return (
    <RewriteBadge
      onToggle={status.onToggle}
      rewrite={{ state: "rewritten" }}
      showingOriginal={status.state === "original"}
      toggleKey="w"
    />
  );
}

const BYLINE_ISSUE_KEY = new RegExp(`^${issueKeyPattern}(?:[.,:;!?)]|$)`, "u");

/** The framed card's byline keeps its status cell the same size in every state. */
function AskByline({
  agentNames,
  ask,
  author,
  at,
  recipients,
  markFirstScreen,
  marks,
  onOpenChange,
  open,
  rewrite,
  status,
  thread,
}: {
  agentNames: AgentNames;
  ask: Ask;
  author: Ask["author"];
  at: string;
  recipients: boolean;
  markFirstScreen: boolean;
  marks?: TextMarks;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  rewrite?: ComponentProps<typeof RewriteBadge>;
  status?: AskBodyStatusLine;
  thread: AskRead | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const firstScreen = useTurnFirstScreen();
  const text = useAgentText(author);
  const asker = author === ask.author ? ask : { ...ask, author };
  const title =
    author.kind === "session" ? `${text.author(author)} · ${author.id}` : text.author(author);
  const labelled = (name: ReactNode) => {
    const label = (
      <span
        className="min-w-0 [overflow-wrap:break-word]"
        data-ask-asker-name=""
        title={tooltips ? title : undefined}
      >
        {typeof name === "string" && name.includes("-")
          ? Array.from(name.matchAll(/\s+|\S+/gu), ({ 0: word, index }) =>
              BYLINE_ISSUE_KEY.test(word) ? (
                <span className="inline-block whitespace-pre" key={index}>
                  {word}
                </span>
              ) : (
                word
              )
            )
          : name}
      </span>
    );
    return recipients ? (
      <AskAsker ask={asker} label={label} onOpenChange={onOpenChange} open={open} thread={thread} />
    ) : (
      label
    );
  };
  const named =
    agentNames === "live" ? (
      // The name starts at the avatar's text inset; the state mark takes room after its text.
      <AgentName
        actor={author}
        className="flex min-w-0 max-w-full items-baseline [overflow-wrap:normal] [&>[role=img]]:order-1 [&>[role=img]]:self-center [&>a]:order-2 [&>a]:shrink-0 [&>a]:justify-center"
        control={labelled}
        inline
        kind="control"
      />
    ) : (
      labelled(<AskAgent actor={author} agentNames={agentNames} inline marks={marks} />)
    );
  return (
    <div
      className={`@container/ask-body grid min-h-(--byline-box) min-w-0 items-start gap-x-[8px] text-xs [--byline-box:1.75rem] max-md:[--byline-box:2.25rem] touch-floor:[--byline-box:44px] ${author.id === "" ? "grid-cols-1" : "grid-cols-[20px_minmax(0,1fr)]"} ${tooltips ? textSecondaryOnSurface : pageQuietText}`}
      data-ask-byline=""
      data-quote-skip=""
    >
      {author.id === "" ? null : (
        <span className="flex h-(--byline-box) items-center">
          <span
            aria-hidden="true"
            className={`grid size-[20px] shrink-0 place-items-center text-xs font-semibold ${author.kind === "session" ? "rounded-md" : "rounded-full"} ${tooltips ? `${surfaceMutedStrongBg} ${textSecondaryOnSurface}` : pageAvatar}`}
            data-ask-avatar=""
          >
            {author.kind === "session" && text.label(author).startsWith("session:")
              ? "✦"
              : text.initials(author)}
          </span>
        </span>
      )}
      <span className="flex min-w-0 flex-wrap items-start gap-x-2" data-byline-line="">
        {/* On narrow cards the two-line provenance uses the full row, with status below it. */}
        <span
          className={`inline-grid min-h-(--byline-box) min-w-0 max-w-full items-baseline gap-x-2 @max-[24rem]/ask-body:gap-x-1 ${author.id === "" ? "grid-cols-1" : "grid-cols-[minmax(min-content,1fr)_auto] @max-[20rem]/ask-body:basis-full @max-[20rem]/ask-body:grid-cols-[minmax(0,1fr)]"}`}
          data-byline-provenance=""
        >
          {author.id === "" ? null : (
            <span
              className="min-w-min font-medium [overflow-wrap:normal] @max-[20rem]/ask-body:min-w-0"
              data-byline-name=""
            >
              {named}
            </span>
          )}
          <span className="inline-flex min-w-min items-baseline gap-x-2 whitespace-nowrap @max-[24rem]/ask-body:gap-x-1">
            <span
              className="inline-flex min-h-(--byline-box) items-center @max-[20rem]/ask-body:min-h-0"
              data-byline-asked=""
              {...marks?.pageChrome}
              {...(markFirstScreen ? firstScreen : undefined)}
            >
              {author.id === "" ? null : (
                <span
                  aria-hidden="true"
                  className="mr-2 @max-[24rem]/ask-body:mr-1 @max-[20rem]/ask-body:hidden"
                >
                  ·
                </span>
              )}
              {`${author.id === "" ? "" : " "}${ASK_LINE_WORDS.asked} `}
            </span>
            <span
              className="min-w-min [&>time]:[overflow-wrap:normal]"
              data-byline-time=""
              {...marks?.authorText}
            >
              <Timestamp at={at} shortUnder={tooltips ? "ask-body" : undefined} />
            </span>
          </span>
        </span>
        {/* Reserve the same space for every badge state. */}
        <span className="relative grid w-max shrink-0" data-byline-badge-room="">
          <RewriteBadgeSizes box={BYLINE_BADGE_BOX} />
          <span className={`${BYLINE_BADGE_BOX} absolute inset-0 min-w-0 empty:hidden`}>
            {status !== undefined ? (
              <BylineWriteStatus status={status} />
            ) : rewrite === undefined ? null : (
              <RewriteBadge {...rewrite} />
            )}
          </span>
        </span>
      </span>
    </div>
  );
}

export interface AskBodyProps {
  /** How the body names agents (`ask-agent.tsx`): `live` on today's surfaces and in the Inbox. */
  agentNames: AgentNames;
  /** Whether the options and the answer box stand above the thread the caller hands the body
   *  (`thread`) rather than below it: `composerFirst` of the reader's thread order
   *  (`threads/thread-layout.ts`), which puts a reply box next to the newest message, under the
   *  root in Newest first and at the end in Oldest first. Without a thread it places nothing. */
  answerFirst?: boolean;
  /** The document whose earlier version an orphaned anchor's "View original text" opens. */
  artifactSlug?: string;
  /** The ask as the caller holds it. An Inbox row's carries its document and its issue's
   *  assignee, which no read of the ask does; what the body draws is the form's fresher
   *  `displayedAsk`. */
  ask: OwnedAsk;
  /** A decision block's byline target; null waits for it, undefined draws inline. */
  bylineIn?: HTMLElement | null;
  /** The review state and document supplied by the host. */
  approvalState?: ReactNode;
  approvalAwaits?: boolean;
  documentPanel?: ReactNode;
  /** An approval reading supplies its own question, conversation, document and controls. */
  documentReading?: { content: ReactNode };
  /** A card head already supplies kind and state. */
  framed?: boolean;
  questionTestId?: string;
  /** The card's narrow snooze notice; null and undefined mean it is clear. */
  snoozedUntil?: string | null;
  /** A host write status takes precedence over the body's rewrite status. */
  statusLine?: AskBodyStatusLine;
  /** Explicit head facts, or the ask's own author and creation time when absent. */
  who?: { author: Ask["author"] };
  time?: { createdAt: string };

  /** Whether an approval ask's label also links its document and version
   *  (`AskCardProps.documentLink`). */
  documentLink: boolean;
  /** The ask's form, `useAskAnswerForm`'s answer: every state the body draws is its own. */
  form: AskAnswerForm;
  /** `block`: the body sits inside its decision block, which draws the question and the kind
   *  (`AskCardProps.frame`). */
  frame: AskFrame;
  /** The caller's thread read mark, placed on an answered record when its answer is the newest
   *  write the caller shows (`AskCompletionCard`). */
  markRecord?: DwellRef;
  /** The two marks of a host that divides its own words from an author's (`TextMarks`): with
   *  them each element of the open body that holds the body's own words - a label, a line, a
   *  control, the dot between two parts of a line - wears the mark of those words, which are the
   *  issue page's declared ones (`ask-body-words.ts`), and each value inside one - who asked,
   *  who it waits on, the document, a version, a date - the mark of a value, as the caller's
   *  renderer marks the ask's own texts. The mark stands on each such element and never on a
   *  box that holds several: a reader of the page takes each marked element's words whole, with
   *  its values taken out, and two controls in one marked box read as one word ("Answer" and
   *  "Ask back" as "answerask"). The shared answer box and a refusal under it are the box's and
   *  the server's words, so the form that holds them wears the mark of a value, and the options'
   *  name and each action in it the body's again. Dashboard hands them;
   *  no other host does, so every other surface draws the elements it always drew, with no mark. */
  marks?: TextMarks;
  /** Called once the server has recorded the reader's decline (`DeclineControl`). */
  onAnswered?: (id: string) => void;
  /** The project document that owns an ask whose read lacks `document`
   *  (`AskCardProps.owner`), where a file pasted into the answer goes. */
  owner?: DocumentOwner;
  /** The palette the body's children and its settled record draw in (`AskPalette`): the
   *  options, the earlier approval, the anchor's link and quote, Decline to answer and its
   *  dialog, and the record. The body's own elements take the page's colours inside
   *  `NoTooltips` whatever the host hands (`ON_PAGE`), so today's Dashboard, which is drawn
   *  there, keeps `main`'s children while the new page's Dashboard and Threads' opened record
   *  (`issue-page/threads/ThreadRecord.tsx`, through `DashboardAskBody`) hand `page` and draw
   *  every element of the body in the page's colours (dispatch://INFRA-3940 R13). The other
   *  hosts hand none, so every other surface draws the elements it always drew. */
  palette?: AskPalette;
  /** Where the caller's texts quote to (`threads/quote-reply.ts`): `answer` names the body's
   *  answer box, which takes a quote handed
   *  under that name (`quoteInto`) - of a reply in the open ask's thread the caller hands the body
   *  (`thread`) - as it takes one of its own question and options; `record` is the settled record
   *  as a text of Quote reply, which the caller says a quote of goes into its thread's reply box.
   *  Without it the question and options still quote into the answer box, and the record quotes
   *  nowhere. */
  quote?: { readonly answer: MutationKey; readonly record: QuoteRef };
  /** The caller's renderer of every text of the ask the body draws (R17, `AskText`): the
   *  question, the options' labels and descriptions, and in the record the answer, the earlier
   *  answers, the reason a question was closed and the question's earlier wordings. */
  renderText: AskTextRenderer;
  /** Rewrite's write (`ask-writes.ts`'s `rewriteAsk`): the card's menu and its `r` press it. */
  rewrite: (id: string, bounds: WriteBounds) => Promise<AskRewriteAnswer>;
  /** Whether the body draws, beside the ask's kind on the first line, the words a card leaves
   *  out: the ask's urgency word ("Blocking", "High"), where an urgency so high carries one, and
   *  an approval request's mark. Dashboard sets it, where no card stands around the body. Off,
   *  the body draws neither: the card's coloured edge keeps the urgency, its name says it to a
   *  screen reader, and an approval request's question begins "Approve" and names its document. */
  kindWords: boolean;
  /** The ask's thread, which the caller hands the body to draw while the ask takes an answer
   *  (`AskCard`): its replies, the fold over the earlier ones and, under an answered ask whose
   *  answer the reader changes, its reply box. A thread draws its root first, and an ask's root is
   *  its question, so the body draws the thread under the question's own lines, beside the options
   *  and the answer box, which stand where a reply box would: below them where the reader's
   *  thread order puts a reply box under the root (`answerFirst`, Newest first), above them
   *  where it puts the box at the end (Oldest first). Without it the body draws no thread:
   *  Dashboard's bodies hand none, and the caller of a settled ask's record draws the thread
   *  under the record itself. */
  thread?: ReactNode;
}

export interface AskBodyStatusLine {
  state: "rewriting" | "rewritten" | "original" | "failed" | "pending";
  message?: string;
  onToggle?: () => void;
  onRetry?: () => void;
}
/** Finds a form's first control, including options associated from outside it. */
function firstControlOf(form: HTMLFormElement): HTMLElement | undefined {
  const inside = firstFocusableIn(form, () => true);
  const named =
    form.id === ""
      ? undefined
      : firstFocusableIn(
          form.closest<HTMLElement>("[data-ask-answering]") ?? form.ownerDocument.body,
          (control) => control.getAttribute("form") === form.id
        );
  if (inside === undefined || named === undefined) return inside ?? named;
  return (named.compareDocumentPosition(inside) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
    ? named
    : inside;
}

/**
 * The ask body (dispatch://INFRA-5702/spec#b-r-ask-body): an ask's question, options and answer
 * parts, which every surface draws an ask with, and the settled record in their place once the
 * ask is settled. Its root carries `data-ask-body`; a record carries it inside the element its
 * test id names (`AskCompletionCard`). The root that draws the ask to answer carries
 * `data-ask-answering` too, and a record's root does not: a page's single keys stay off an
 * ask's answering controls where no card stands around them, and keep working on a record's
 * (`inbox/ask-card.ts`).
 *
 * An open ask starts with a bullet in the question's colour, as `NodeRow.tsx` draws a question's
 * bullet, beside the body's header (`AskHeader`): the kind's tag, who asked (whose popover holds
 * the session's copy handles and every session the answer reaches, `AskAsker`), time and rewrite
 * badge, then the state label and copy control. Below 32rem of body, and from 32rem wherever the
 * line cannot hold its parts with the widest state of the rewrite badge (`AskHeader`'s
 * `CardAskHeader`), provenance takes its own line below the kind/state/copy line in every badge
 * state. The question follows across the row's whole width before everything else the body
 * draws. A document's ask block already draws the question and kind, so the body draws neither
 * and no bullet; its narrow header puts state/copy above provenance. The answer box always stands
 * in place under the options, in the ask's one answer area (`AskAnswerArea`), with the card's
 * split button under it: its action is Ask back on an ask that offers options while none is
 * picked, else Answer; its menu offers Ask back where the action answers, Rewrite, Hand this
 * question to…, Decline to answer and Define selected words. The card's keys press these too
 * (`inbox/ask-card-keys.ts`, `ask-body/useAskCardMenu.tsx`).
 *
 * It sends no request of its own until the reader presses or reaches for a control (Rewrite,
 * Define, Show diff, Hand this question to…, the asker's popover), but the read of a decision
 * block's question where the body draws it outside its block (`useBlockQuestion`): it draws from
 * the ask its caller hands it and the form (`useAskAnswerForm`). The open-card host draws its
 * frame and urgency accent; the completed body's record draws its own notch. The caller draws
 * the edit history and references above the body or below it, never between its parts. The body
 * also draws the thread its caller hands it while the ask takes an answer (`AskBodyProps.thread`).
 * The question is that thread's root; the options and answer box stand where its reply box would:
 * above the replies in Newest first (`AskBodyProps.answerFirst`), below them in Oldest first.
 */

export function AskBody({
  agentNames,
  approvalAwaits = true,
  approvalState,
  answerFirst = false,
  artifactSlug,
  ask,
  bylineIn,
  documentPanel,
  documentReading,

  documentLink,
  form,
  frame,
  framed = false,
  kindWords,
  markRecord,
  marks,
  onAnswered,
  owner,
  palette = "main",
  quote,
  renderText,
  questionTestId,
  rewrite,
  snoozedUntil,
  statusLine,
  thread,
  time,
  who,
}: AskBodyProps): ReactNode {
  // Every state the body draws is the form's, which lives as long as the form does: the card
  // draws one body for the form and another for its record, and each draws what the one before it
  // left. The body holds nothing of its own but its handles on the elements it draws.
  const {
    answerFailure,
    answerFieldRef,
    answerOut,
    answerPlaceholder,
    answerRefusal,
    answers,
    askChanged,
    askedBack,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown,
    clarification,
    clarificationRefusal,
    closedByReader,
    completed,
    discardClarification,
    displayedAsk,
    edits,
    formRefusal,
    inInbox,
    isApproval,
    mutation,
    onFormAttached,
    otherSelected,
    questionBackOut,
    questionLabel,
    reasonFieldShownBefore,
    reasonRequired,
    requiresReason,
    refusedWhileOut,
    refusing,
    selectRealOption,
    selected,
    sendAnswer,
    sendClarification,
    setQuestionChoice,
    sharedDraft,
    startChanging,
    submit,
    takeChangeFocus,
    takeChoiceFocus,
    takeFormRefusalFocus,
    toggleOther,
    submitGuard,
    threadQuery,
    unsentAnswer,
    upload,
    words,
  } = form;
  const answerFormId = useId();
  const inBlock = frame === "block";
  // Where a `#id` in the ask's own text resolves: the document the server scopes this ask to -
  // the one its block is on, the one it is anchored to, else its issue's spec (`refs.ScopeOf`) -
  // which the read of the ask names for this reader (`question_document`). Where the read leaves
  // it unnamed, the block's document, where the ask names one, is that scope's first answer, so
  // its map is read with no read of the ask's own (`TextSource.document`).
  const source = askTextSource(displayedAsk);
  // The document the ask was asked on: the Inbox row's `document`, else the caller's `owner`.
  const askOwner = ask.document ?? owner;
  const uploadOwner = askUploadOwner(displayedAsk, askOwner);
  const uploading = upload.pending > 0;
  // `b` has no button to describe why Ask back refuses what the box holds, so it says it under the
  // box through the area's own refusal press, which the area hands this body each render.
  const askBackRefusedRef = useRef<(() => void) | undefined>(undefined);
  const answerPress = usePressCapture();
  // Picking Request changes moves the person straight to the field the server insists on. The
  // form keeps whether the field stood for a reason at the last commit
  // (`reasonFieldShownBefore`), so the field takes the focus as it comes to, and a body drawn
  // again for the form - after its record - moves none. Only the person's own pick moves the
  // focus, so the intent is recorded as the option is picked: a refusal of the form also picks
  // Request changes, in each card of the ask, and leaves the focus where the person pressed
  // (`useAnswerFormFocus`).
  const focusReasonOnShow = useRef(false);
  useEffect(() => {
    if (reasonRequired === reasonFieldShownBefore.current) return;
    reasonFieldShownBefore.current = reasonRequired;
    if (reasonRequired && focusReasonOnShow.current) {
      answerFieldRef.current?.textarea()?.focus();
    }
    focusReasonOnShow.current = false;
  }, [reasonRequired, reasonFieldShownBefore]);
  // Where the focus goes as the form changes under it: off a vanishing form or a control that
  // disables itself under the reader's focus, and back to the pressed control after a refusal of
  // the form (`useAnswerFormFocus`). A close of the reader's own keeps its landing
  // (`closedByReader`); the module doc of `components/focus-place.ts` states the rule.
  const [formRef, trackForm, landFocus] = useAnswerFormFocus({
    closedByReader,
    formRefusal,
    onFormAttached,
    pending: answerOut,
    takeFormRefusalFocus,
  });
  // Detached options leave the DOM before their form. Hand off while the active radio still
  // belongs to the form, using the same destination as a control inside it.
  const trackDetachedOptions = useCallback(
    (options: HTMLFieldSetElement | null) => {
      if (options === null) return;
      return () => {
        const form = formRef.current;
        if (form !== null && options.contains(document.activeElement)) landFocus(form);
      };
    },
    [formRef, landFocus]
  );
  // The change form takes the press's focus once, after its controls enter the page.
  useLayoutEffect(() => {
    const node = formRef.current;
    if (changing && node !== null && takeChangeFocus()) {
      firstControlOf(node)?.focus();
    }
  }, [changing, formRef, takeChangeFocus]);
  const tooltips = useTooltips();
  // Ask back instead takes the focus as it is drawn, once, for the reader's own submit that
  // offered the choice (`takeChoiceFocus`): the choice the form keeps, drawn again later - the ask
  // closed and reopened elsewhere, whether or not the reader acted meanwhile - takes none. React
  // attaches this ref twice to the same button under StrictMode, the same draw, which takes no
  // second landing (`focusedChoice`). Its callback is stable across renders, as the form's
  // callback ref (`useAnswerFormFocus`) is, so a re-render cannot take the focus back from Answer
  // with it anyway while its answer is out, or from another card of the same ask whose box edits
  // the shared draft. The choice leaves the page, and the button with it, once the form stops
  // refusing after the clarification lands; a focus the button still holds then goes where the
  // form's own hand-off puts it (`handOffFocus`), with the landing of the reader's own act where
  // their question back took the button away (`askedBack`); the module doc of
  // `components/focus-place.ts` states the rule.
  const focusedChoice = useRef<HTMLButtonElement | null>(null);
  const focusAskBackInstead = useCallback(
    (button: HTMLButtonElement | null) => {
      if (button === null) return undefined;
      if (focusedChoice.current === button || takeChoiceFocus()) {
        focusedChoice.current = button;
        button.focus();
      }
      return () => {
        const form = formRef.current;
        if (form !== null && document.activeElement === button) {
          handOffFocus(form, askedBack.current);
        }
      };
    },
    [askedBack, formRef, takeChoiceFocus]
  );
  const urgency = askUrgency(displayedAsk.urgency);
  // The urgency word a caller asked for stands beside the kind, where no card's coloured edge
  // keeps it: for an ask so urgent it carries one.
  const drawsUrgencyWord = kindWords && (urgency === "blocking" || urgency === "high");
  const turnHolder = askTurnHolder(displayedAsk, (threadQuery.data?.replies ?? []).at(-1));
  const viewer = useQuery(whoAmIQuery()).data?.login;
  // The root while the body draws an ask to answer: the element the card's actions are kept by
  // (`registerAskCard`), inside the card around it where one stands, which its keys act in.
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  // The asker's chevron opens a popover: the session's handles and whom the answer reaches.
  const [askerOpen, setAskerOpen] = useState(false);
  const canSeeRecipients = completed === null && displayedAsk.state === "open";
  useEffect(() => {
    if (!canSeeRecipients) setAskerOpen(false);
  }, [canSeeRecipients]);
  // The reader's Rewrite, the rewrite the body shows, and which wording it shows.
  const rewriting = useAskRewrite({
    ask: displayedAsk,
    inBlock,
    isApproval,
    questionLabel,
    rewrite,
    root,
  });
  const { original } = rewriting;
  // A decision block's question as its document holds it, with the marks the ask's own plain
  // question leaves out; the body draws it wherever it is not the block itself.
  const blockQuestion = useBlockQuestion(
    inBlock || documentPanel !== undefined ? {} : displayedAsk
  );
  // The split button, and the card's other actions behind its chevron and on the card's keys:
  // Rewrite, Ask back, Hand this question to, Decline to answer and Define.
  const menu = useAskCardMenu({
    askBackRefused: () => askBackRefusedRef.current?.(),
    assignee: ask.issue?.assignee ?? null,
    form,
    formRef,
    marks,
    onDeclined: onAnswered,
    palette,
    rewriting,
    root,
    uploading,
  });
  const keyRoot = useAskCardScope(root, menu.actions, inInbox);

  // Inside `NoTooltips` the actions the body draws itself are the page's (`ON_PAGE`): Ask back
  // instead filled with the ink, and Cancel its header control's rule and muted words. Answer,
  // Answer with it anyway and Ask back are `RefusableButton`s, whose looks are that component's
  // on both sides.
  const filledLook = tooltips
    ? `${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`
    : ON_PAGE.filled;
  /** What Save answer says while it is busy: this body's own send, or an upload the draft is
   *  waiting on, which keeps the label while the picture lands. */
  const answerBusy =
    refusing && answerOut
      ? ASK_FORM_WORDS.saving
      : uploading
        ? ASK_FORM_WORDS.save_answer
        : undefined;
  // Each send refuses the draft as it stands with its reason, as its accessible description and,
  // once the reader presses it or its Ctrl/Cmd+Enter, on a line under the box. Every one of them
  // is held while the form refuses (`held={refusing}`), and its own send in flight and an upload
  // the draft is waiting on hold it by `busy`. Ask back instead is the exception its own comment
  // names.
  const answerActions = ({
    reasonId,
    refusedPress,
  }: AskAnswerActions<AnswerRefusalName>): ReactNode => {
    askBackRefusedRef.current = refusedPress.askBack;
    return choiceShown ? (
      // The pair a question-shaped answer offers is two more sends of this body. Answer with it
      // anyway is held as its siblings are: while its own send is out it says "Answering…"
      // (`busy`), and a write of another send of the form, or a picture the draft is still
      // taking, keeps its label standing and takes the press away. Ask back instead is the body's
      // own button, which a picture still uploading disables; a write of the form holds it with
      // the focus kept (`aria-disabled`), on every page.
      <fieldset aria-label={ASK_FORM_WORDS.question_shaped} className="flex gap-2">
        <button
          aria-disabled={(refusedWhileOut === true && !uploading) || undefined}
          className={`min-h-11 rounded-lg px-3 py-2 text-sm font-semibold ${filledLook}`}
          disabled={uploading}
          onClick={() => {
            if (!refusing) sendClarification();
          }}
          ref={focusAskBackInstead}
          type="button"
          {...marks?.pageChrome}
        >
          {questionBackOut ? ASK_FORM_WORDS.sending : ASK_FORM_WORDS.ask_back_instead}
        </button>
        <RefusableButton
          busy={
            refusing && answerOut
              ? ASK_FORM_WORDS.answering
              : uploading
                ? ASK_FORM_WORDS.answer_anyway
                : undefined
          }
          held={refusing}
          look="secondary"
          onPress={() => sendAnswer(words.read(), answerPress.take())}
          onRefusedPress={refusedPress.anyway}
          refusal={answerRefusal}
          refusalShownBy={reasonId.anyway}
          wordsMark={{
            ...marks?.pageChrome,
            "data-dd-action-name": TIMING_ACTION.askAnswer,
            "data-timing-submit": "",
          }}
        >
          {ASK_FORM_WORDS.answer_anyway}
        </RefusableButton>
      </fieldset>
    ) : changing ? (
      // A change of a recorded answer is saved with Save answer beside Cancel: a Rewrite of an
      // answered ask is refused, and the card's other actions are an open ask's.
      <div className="flex gap-2">
        <RefusableButton
          busy={answerBusy}
          className="min-h-11"
          held={refusing}
          onRefusedPress={refusedPress.answer}
          refusal={answerRefusal}
          refusalShownBy={reasonId.answer}
          type="submit"
          wordsMark={{
            ...marks?.pageChrome,
            "data-dd-action-name": TIMING_ACTION.askAnswer,
            "data-timing-submit": "",
          }}
        >
          {ASK_FORM_WORDS.save_answer}
        </RefusableButton>
        <button
          aria-disabled={refusedWhileOut}
          className={
            tooltips
              ? secondaryButton
              : `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${ON_PAGE.action}`
          }
          onClick={() => {
            if (!refusing) cancelChanging();
          }}
          type="button"
          {...marks?.pageChrome}
        >
          {ASK_FORM_WORDS.cancel}
        </button>
      </div>
    ) : (
      <div className="flex gap-2">
        {menu.splitButton({
          onRefusedPress: menu.asksBack ? refusedPress.askBack : refusedPress.answer,
          reasonId: menu.asksBack ? reasonId.askBack : reasonId.answer,
        })}
      </div>
    );
  };
  /** The body's half of the ask's one answer area (`inbox/AskAnswerArea.tsx`, which the reply box
   *  under an answered ask mounts too): the draft and the field's paste, drop and keys are the
   *  area's, and the box and these submits are the body's, because Answer, Save answer and Ask
   *  back all post through `useAskAnswerForm` rather than as a comment of the box's own, and the
   *  box is the ask's one row of the writing list. While the body refuses, the box is `readOnly`
   *  in place of `disabled`, and takes no paste, drop or Ctrl+Enter. The Inbox's Enter puts the
   *  caret in the box by its `data-ask-answer` (`askAnswer`), as its 1 to 9 find an option by
   *  `data-ask-option` (`Inbox.tsx`). The box grows with its text up to half the window
   *  (`growingField`), so a reason that Dispatch wrote after a form refusal shows whole and Answer
   *  stays on the screen. Below `xl` with a coarse pointer, under the touch floor, it is two of
   *  its lines tall at least, the area's `rows` as the reply box draws them, which `growingField`
   *  gives it. */
  const answerArea = (
    <AnswerBox
      // Quote reply into the answer box: of the question and the options, and of the replies of
      // the thread the caller hands the body (`AskBodyProps.quote`, `AskBodyProps.thread`).
      quote={{
        actionsRef: menu.actionsRef,
        answerFieldRef,
        define: menu.define,
        form,
        name: quote?.answer,
        root,
        takesAnswer: documentPanel === undefined && answerTakesQuote(form, frame),
      }}
    >
      {(answerText) => (
        <AskAnswerArea
          actions={
            framed && isApproval && !approvalAwaits && !menu.asksBack ? () => null : answerActions
          }
          draft={answerText}
          field={(props) => (
            <MentionField
              {...props}
              askAnswer={true}
              className={`font-normal ${growingField}`}
              fieldRef={answerFieldRef}
              issueKey={displayedAsk.issue_key ?? undefined}
              // The box is named for what it holds now: a question back while the action asks
              // one, a reason while Request changes asks for one, an approval's note by its
              // placeholder (Approve's "Note (optional)"), else the answer.
              label={
                menu.asksBack
                  ? ASK_FORM_WORDS.placeholder.ask_back
                  : reasonRequired
                    ? ASK_FORM_WORDS.reason_required
                    : isApproval
                      ? answerPlaceholder
                      : ASK_FORM_WORDS.your_answer
              }
              labelHidden={menu.asksBack || !reasonRequired}
              onKeyDown={props.onKeyDown}
              pickerWords={REF_PICKER_ASK_ANSWER_WORDS}
              placeholder={menu.asksBack ? ASK_FORM_WORDS.placeholder.ask_back : answerPlaceholder}
              project={askDocumentProject(displayedAsk, askOwner)}
              sharedDraft={sharedDraft}
              writing={dispatchWritingBox("ask-answer", "ask-answer")}
            />
          )}
          // Ctrl/Cmd+Enter submits the form, which is Answer's (Save answer's) or Ask back's send.
          keySends={
            choiceShown || (framed && isApproval && !approvalAwaits && !menu.asksBack)
              ? undefined
              : menu.asksBack
                ? "askBack"
                : "answer"
          }
          onDraftChange={(text) => {
            words.set(text);
            setQuestionChoice(false);
          }}
          readOnly={refusedWhileOut === true}
          reasonMark={marks?.pageChrome}
          // Every name the body's buttons know, whichever send is drawn: a reason that is null
          // shows no line, so the ones not drawn cost the body nothing.
          refusals={
            choiceShown
              ? { answer: null, anyway: answerRefusal, askBack: null }
              : changing
                ? { answer: answerRefusal, anyway: null, askBack: null }
                : {
                    answer: menu.asksBack ? null : answerRefusal,
                    anyway: null,
                    // `b` and the menu's Ask back send a question back wherever the action reads
                    // Answer, so the box's Ask back reason stands either way.
                    askBack: clarificationRefusal,
                  }
          }
          // An approval's reason, which its pick asked for, stands under the box while it holds.
          shownAtOnce={reasonRequired && !menu.asksBack ? ["answer"] : []}
          upload={upload}
          uploadDraft={ask.id}
          uploadOwner={uploadOwner}
        />
      )}
    </AnswerBox>
  );

  // A question back a reload ended without Dispatch's verdict, which the form takes up from
  // Pending changes while it is drawn for its ask (`clarification.kept`): not sent, or not
  // confirmed, with Retry under its own key and Discard. It is a comment on the ask, which the ask
  // takes whether or not it has closed since, so the record below the form offers the same.
  const keptClarification =
    clarification.kept === undefined ? null : (
      <KeptWriteNotice
        alert={clarification.kept.alert}
        message={keptNote(
          clarification.kept,
          ASK_FORM_WORDS.stopped.clarification,
          ASK_FORM_WORDS.stopped.clarification_done
        )}
        onDiscard={discardClarification}
        onRetry={clarification.kept.retry}
      />
    );

  const sourceLine = framed ? (
    <AskByline
      agentNames={agentNames}
      ask={displayedAsk}
      at={time?.createdAt ?? displayedAsk.created_at}
      author={who?.author ?? displayedAsk.author}
      markFirstScreen={completed === null}
      marks={marks}
      onOpenChange={setAskerOpen}
      open={askerOpen}
      recipients={canSeeRecipients}
      rewrite={isApproval ? undefined : rewriting.badge}
      status={statusLine}
      thread={threadQuery.data}
    />
  ) : null;
  const byline =
    bylineIn === undefined
      ? sourceLine
      : bylineIn === null
        ? null
        : createPortal(sourceLine, bylineIn);
  const snoozeLine = framed ? (
    <div
      className={`h-5 text-xs md:hidden ${tooltips ? textSecondaryOnSurface : pageMutedText}`}
      data-ask-snooze-room=""
    >
      {snoozedUntil == null ? null : (
        <span data-ask-snoozed="" role="status">
          {isIndefinite(snoozedUntil) ? (
            "Snoozed until you clear it"
          ) : (
            <>
              Snoozed: back <Timestamp at={snoozedUntil} />
            </>
          )}
        </span>
      )}
    </div>
  ) : null;
  if (documentReading !== undefined) {
    return (
      <div
        className="@container/ask-body"
        data-ask-answering=""
        data-ask-body=""
        ref={setRoot}
        tabIndex={root !== null && keyRoot === root ? -1 : undefined}
      >
        {snoozeLine}
        {byline}
        {documentReading.content}
      </div>
    );
  }

  if (completed !== null) {
    return (
      <>
        {snoozeLine}
        {byline}
        <AskCompletionCard
          agentNames={agentNames}
          answers={answers}
          approvalState={approvalState}
          artifactSlug={artifactSlug}
          ask={completed}
          documentLink={documentLink}
          documentPanel={documentPanel}
          edits={edits}
          frame={frame}
          framed={framed}
          markRef={markRecord}
          onChangeAnswer={canChangeAnswer ? startChanging : undefined}
          owner={askOwner}
          palette={palette}
          questionTestId={questionTestId}
          quoteRef={quote?.record}
          renderText={renderText}
        />
        {unsentAnswer === "" ? null : (
          <UnsentBox
            className="mt-3"
            testId="ask-unsent-answer"
            text={unsentAnswer}
            why={ASK_CARD_WORDS.unsent_answer}
          />
        )}
        {answerFailure !== null ? (
          <QueryError
            message={
              // This branch offers no Retry: the question has closed, so an answer the reader
              // stopped is said with what the body shows in place of its form.
              mutation.error instanceof SendStoppedError
                ? stoppedWriteNote(
                    ASK_FORM_WORDS.stopped.answer,
                    ASK_FORM_WORDS.stopped.answer_done,
                    {
                      anew: ASK_FORM_WORDS.stopped.closed,
                      stopped: mutation.error,
                    }
                  )
                : answerFailure.message
            }
          />
        ) : mutation.kept === undefined ? null : (
          <KeptWriteNotice
            alert={mutation.kept.alert}
            className="mt-3"
            message={stoppedWriteNote(
              ASK_FORM_WORDS.stopped.answer,
              ASK_FORM_WORDS.stopped.answer_done,
              {
                anew: ASK_FORM_WORDS.stopped.closed,
                stopped: mutation.kept.refusal,
              }
            )}
            onDiscard={mutation.kept.discard}
          />
        )}
        {keptClarification === null ? null : <div className="mt-3">{keptClarification}</div>}
      </>
    );
  }

  // What leads the first line's end, before who asked and when (`AskHeader`'s first line): an
  // approval request's mark and the urgency word a caller asked for beside the kind, then the kind
  // in the colour `NodeRow.tsx`'s `RowMargin` draws a question's tag in. In a document's ask block
  // the block's frame draws the kind, so nothing leads. Each word of the body's on it, and each dot
  // between two parts, carries the mark of the body's words on its own element
  // (`AskBodyProps.marks`). The dot after the kind is who asked's, which draws it (`AskHeader`), so
  // a who asked that moves to a line of its own takes its dot with it.
  const dot = ownPart(marks, <Dot />);
  const lead = inBlock ? null : (
    <>
      {isApproval && kindWords ? (
        <>
          <span className="shrink-0 font-semibold" {...marks?.pageChrome}>
            {ASK_APPROVAL_WORDS.requested}
          </span>
          {dot}
        </>
      ) : null}
      {!drawsUrgencyWord ? null : (
        <>
          <UrgencyWord urgency={urgency} {...marks?.pageChrome} />
          {dot}
        </>
      )}
      <span className={`shrink-0 font-semibold ${pageKindTag.question}`} {...marks?.pageChrome}>
        {ASK_LINE_WORDS.kind}
      </span>
    </>
  );
  const optionList =
    (displayedAsk.options ?? []).length === 0 ? null : (
      <fieldset
        aria-disabled={refusedWhileOut}
        className="min-w-0 space-y-2"
        onClickCapture={
          framed && !isApproval
            ? (event) => {
                if (inInbox) ARM_ON_PRESS.onClickCapture(event);
                answerPress.onClickCapture(event);
              }
            : undefined
        }
        onKeyDownCapture={
          framed && !isApproval
            ? (event) => {
                if (inInbox) ARM_ON_PRESS.onKeyDownCapture(event);
                answerPress.onKeyDownCapture(event);
              }
            : undefined
        }
        ref={framed && !isApproval ? trackDetachedOptions : undefined}
      >
        <legend className="sr-only" {...marks?.pageChrome}>
          {ASK_FORM_WORDS.options}
        </legend>
        {(displayedAsk.options ?? []).map((option) => (
          <AskChoiceRow
            checked={selected.includes(option.label)}
            form={framed && !isApproval ? answerFormId : undefined}
            hotkey
            key={option.label}
            multiple={displayedAsk.multiple}
            name={`ask-${displayedAsk.id}`}
            onChange={() => {
              if (refusing) return;
              focusReasonOnShow.current = requiresReason(option.label);
              selectRealOption(option.label);
            }}
            option={original === undefined ? option : originalOption(option, original)}
            palette={palette}
            renderText={renderText}
            source={source}
          />
        ))}
        {isApproval ? null : (
          <AskChoiceRow
            checked={otherSelected}
            form={framed ? answerFormId : undefined}
            multiple={displayedAsk.multiple}
            name={`ask-${displayedAsk.id}`}
            onChange={() => {
              if (!refusing) toggleOther();
            }}
            option={{ label: ASK_FORM_WORDS.other }}
            palette={palette}
            renderText={renderText}
            source={source}
          />
        )}
      </fieldset>
    );
  // The options, and under them the answer box. `data-ask-answer-form` is also how the reading
  // column's answer keeper finds the form it holds still (`answer-place.ts`).
  const answerForm = (
    <form
      {...(inInbox ? ARM_ON_PRESS : undefined)}
      className="mt-3 space-y-3"
      data-ask-answer-at={displayedAsk.answer?.at}
      data-ask-answer-form={displayedAsk.id}
      id={answerFormId}
      key="answer"
      onClickCapture={(event) => {
        if (inInbox) ARM_ON_PRESS.onClickCapture(event);
        answerPress.onClickCapture(event);
      }}
      onKeyDownCapture={(event) => {
        if (inInbox) ARM_ON_PRESS.onKeyDownCapture(event);
        answerPress.onKeyDownCapture(event);
      }}
      // While the body refuses a submit sends nothing. While the action asks a question back
      // (`asksBack`), the form's submit sends that question.
      onSubmit={(event) => {
        const press = answerPress.take(event);
        if (refusing || (framed && isApproval && !approvalAwaits && !menu.asksBack)) {
          event.preventDefault();
        } else if (menu.asksBack) {
          event.preventDefault();
          sendClarification();
        } else {
          submit(event, press);
        }
      }}
      ref={trackForm}
      {...marks?.authorText}
    >
      {framed && (!isApproval || !approvalAwaits) ? null : optionList}
      {answerArea}
      {mutation.late === undefined ? null : (
        <LateStatus
          live={mutation.late.live}
          marks={marks?.pageChrome}
          onStop={mutation.stop}
          stopping={mutation.late.stopping}
          text={ASK_FORM_WORDS.stopped.answer_late}
          tone={tooltips ? textSecondaryOnSurface : pageMutedText}
        />
      )}
      {answerFailure !== null ? (
        <QueryError
          message={answerFailure.message}
          onRetry={answerFailure.retryable ? () => submitGuard.retryLast(mutation) : undefined}
          retrying={answerOut}
        />
      ) : mutation.kept === undefined ? null : (
        <KeptWriteNotice
          alert={mutation.kept.alert}
          message={keptNote(
            mutation.kept,
            ASK_FORM_WORDS.stopped.answer,
            ASK_FORM_WORDS.stopped.answer_done
          )}
          onDiscard={mutation.kept.discard}
          onRetry={mutation.kept.retry}
        />
      )}
      {clarification.error === null ? (
        keptClarification
      ) : (
        <QueryError
          message={clarificationFailure(clarification)}
          onRetry={() => submitGuard.retryLast(clarification)}
          retrying={questionBackOut}
        />
      )}
    </form>
  );
  // The caller's thread, in a block of its own beside the form. The block hides while no element
  // in it holds anything (every one `:empty`), as an open ask's thread with no replies holds
  // nothing, so the hidden block leaves no gap where it stands. `data-ask-answer-thread` is how
  // the reading column's answer keeper finds the thread it watches (`answer-place.ts`).
  const threadBlock =
    thread === undefined ? null : (
      <div
        className="mt-3 [&:not(:has(:not(:empty)))]:hidden"
        data-ask-answer-thread=""
        key="thread"
      >
        {thread}
      </div>
    );
  // The question's first paragraph, the decision, in the card's question type, and every
  // paragraph after it a step down (`askQuestionProse`), so the decision reads first.
  const questionClass = `text-[15px] leading-relaxed font-medium ${tooltips ? `${textPrimaryOnSurface} ${askQuestionProse}` : `${ON_PAGE.ink} ${ON_PAGE.prose}`}`;
  const question =
    (inBlock || documentPanel !== undefined) && original === undefined ? null : (
      <div
        className={`min-w-0 basis-full ${questionClass}`}
        data-ask-card-words={inBlock ? undefined : ""}
        data-ask-header={framed && !inBlock ? "" : undefined}
        data-ask-question=""
        data-testid={questionTestId}
      >
        {renderText({
          markdown: original?.body ?? blockQuestion ?? displayedAsk.question,
          source,
          surface: "ask-card-question",
          tree:
            original === undefined && blockQuestion === undefined && !inBlock
              ? displayedAsk.question_tree
              : undefined,
        })}
      </div>
    );
  const about = (
    <>
      <AskAnchorHeader
        ask={displayedAsk}
        inBlock={inBlock}
        marks={marks}
        palette={palette}
        quoteSpacing="roomy"
        tone="surface"
      />
      <OrphanedAnchorNotice
        artifactSlug={artifactSlug}
        ask={displayedAsk}
        marks={marks}
        palette={palette}
      />
      {inBlock ||
      displayedAsk.block_id == null ||
      displayedAsk.block_artifact === undefined ? null : (
        <p
          className={`mt-2 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}
          {...marks?.pageChrome}
        >
          <AskBlockLink ask={displayedAsk} />
        </p>
      )}
    </>
  );
  const detachedOptions =
    framed && !isApproval && optionList !== null ? <div className="mt-3">{optionList}</div> : null;
  const answer = (
    <Fragment key="answer">
      {documentPanel === undefined ? detachedOptions : null}
      {answerForm}
    </Fragment>
  );
  const rest = (
    <>
      {framed ? (
        <>
          {snoozeLine}
          {byline}
          {question}
          <div className="mt-3 empty:hidden" data-ask-about="">
            {about}
          </div>
        </>
      ) : (
        <AskHeader
          agentNames={agentNames}
          ask={displayedAsk}
          control={(name) => (
            <AskAsker
              ask={displayedAsk}
              label={name}
              onOpenChange={setAskerOpen}
              open={askerOpen}
              thread={threadQuery.data}
            />
          )}
          leading={lead}
          marks={marks}
          owner={askOwner}
          place="card"
          rewrite={isApproval ? undefined : rewriting.badge}
        >
          {question}
        </AskHeader>
      )}
      {isApproval && documentLink ? (
        <p className={`mt-1 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}>
          <AskApprovalLink ask={displayedAsk} marks={marks} />
        </p>
      ) : null}
      {approvalState === undefined ? null : (
        <div className="mt-2" data-quote-skip="">
          {approvalState}
        </div>
      )}
      {/* A request to approve again names the approval it follows, under the question (the
          spec's own placement), with the diff from that version behind Show diff; a first
          request carries no earlier approval, and EarlierApproval renders nothing for it. */}
      {displayedAsk.approval === undefined ? null : (
        <EarlierApproval
          agentNames={agentNames}
          approval={displayedAsk.approval}
          marks={marks}
          palette={palette}
        />
      )}
      {documentPanel === undefined ? null : detachedOptions}
      {documentPanel === undefined ? null : <div className="mt-4">{documentPanel}</div>}
      {/* Whose turn it is where it is not the reader's own, and who last handed the question on
          (`AskTurnLine`). The wrapper draws no box; `data-ask-turn-region` is how the reading
          column's answer keeper finds the line, which a question back draws (`answer-place.ts`). */}
      <div className="contents" data-ask-turn-region="">
        <AskTurnLine
          agentNames={agentNames}
          ask={displayedAsk}
          handOn={menu.handOn}
          marks={marks}
          turnHolder={turnHolder}
          viewer={viewer}
        />
      </div>
      {askChanged ? (
        <p
          className={`mt-3 text-sm font-medium ${tooltips ? inlineWarningText : ON_PAGE.warning}`}
          {...marks?.pageChrome}
        >
          {ASK_FORM_WORDS.changed}
        </p>
      ) : null}
      {/* Options and the answer box move together around the thread, without remounting either. */}
      {answerFirst ? [answer, threadBlock] : [threadBlock, answer]}
      {menu.overlays}
    </>
  );

  // The root is the size container the first line reads (`AskHeader`). Every caller draws it
  // as a block as wide as the box it gives the body, so the inline-size containment a container
  // takes - its own content no longer widens it - takes no width from the body. Where no card
  // stands around it (Dashboard's bodies), the root is the card in hand: a press on its own text
  // gives it the focus, as an `AskCard`'s article takes it, so its Enter acts
  // (`askCardLeadKeys`).
  return (
    <div
      className="@container/ask-body"
      data-ask-answering=""
      data-ask-body=""
      ref={setRoot}
      tabIndex={root !== null && keyRoot === root ? -1 : undefined}
    >
      {framed ? null : about}
      {inBlock || framed ? (
        rest
      ) : (
        // The bullet hangs left of the ask's first line, and everything under that line stands at
        // its left edge: an 18 px column, its 7 px dot centred on the first line. The line's words
        // are centred on the copy control's height (`--copy-box`, `AskHeader`), so the bullet's
        // 24 px box stands half of what that height leaves of it under the column's top.
        <div className="flex gap-x-2 [&>[data-ask-bullet]]:mt-[calc((var(--copy-box)_-_1.5rem)/2)]">
          <KindBullet colour={pageKindBullet.question} mark="data-ask-bullet" />
          <div className="min-w-0 flex-1">{rest}</div>
        </div>
      )}
    </div>
  );
}
